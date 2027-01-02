/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// The tools of the other add-ons bound in an Agent's workspace.
//
// An add-on with tools exports a resource named mcp: its MCP endpoint in a
// workspace, at /clusters/<cluster>/apis/<group>/<version>/mcp, which kcp
// authorizes like any resource and forwards to the add-on. A turn finds them
// the way the hub's MCP endpoint does (pkg/virtual-workspaces/mcp): the
// workspace's add-on bindings (APIBindings labelled extensions.railgrid.ai/
// addon) name the groups in which each binds an mcp resource, and API
// discovery the version. All of it is asked as the Agent, with a token of its
// ServiceAccount, and every tool call goes with that token too: kcp decides
// each one, so an agent reaches what the workspace's people granted its
// ServiceAccount and nothing else. Its tools are named <add-on>__<tool>.
//
// The agents add-on's own agents.ai.railgrid.ai mcp resource is left out:
// run_agent from inside a turn would be delegation, which agents do not do.
// Its folded apps.ai.railgrid.ai mcp resource IS included with prefix "apps"
// so agents can create and build Railgrid projects.

const (
	// mcpResource is the name of an add-on's MCP endpoint resource.
	mcpResource              = "mcp"
	addonBindingsTTL         = 15 * time.Second
	addonVersionsTTL         = 2 * time.Minute
	addonInstructionsTTL     = 2 * time.Minute
	addonInstructionsFailTTL = 15 * time.Second
	addonInstructionsTimeout = 10 * time.Second
	addonCatalogTTL          = 2 * time.Minute
	addonCatalogForbiddenTTL = 30 * time.Second
	addonSkillsTTL           = 60 * time.Second
	addonSkillsFailTTL       = 15 * time.Second
)

// addonEndpoints reaches kcp anonymously, trusting it as the add-on does;
// every request carries the Agent's bearer.
type addonEndpoints struct {
	base   *url.URL
	client *http.Client
	// anonymous is the add-on's kcp config without its credential.
	anonymous         *rest.Config
	bindingsCache     *utilcache.LRUExpireCache
	versionsCache     *utilcache.LRUExpireCache
	instructionsCache *utilcache.LRUExpireCache
	catalogCache      *utilcache.LRUExpireCache
	skillsCache       *utilcache.LRUExpireCache
	turnSigner        turnauth.Signer
}

type addonCatalogCache struct {
	cache *utilcache.LRUExpireCache
}

func (c addonCatalogCache) Get(key string) (tools.MCPCatalog, bool) {
	v, ok := c.cache.Get(key)
	if !ok {
		return tools.MCPCatalog{}, false
	}
	cat, ok := v.(tools.MCPCatalog)
	return cat, ok
}

func (c addonCatalogCache) Set(key string, catalog tools.MCPCatalog) {
	ttl := addonCatalogTTL
	if catalog.Forbidden {
		ttl = addonCatalogForbiddenTTL
	}
	c.cache.Add(key, catalog, ttl)
}

func (c addonCatalogCache) Delete(key string) {
	c.cache.Remove(key)
}

func (d *addonEndpoints) catalogCacheAdapter() tools.MCPCatalogCache {
	if d.catalogCache == nil {
		return nil
	}
	return addonCatalogCache{cache: d.catalogCache}
}

func tokenCacheKey(bearer string) string {
	sum := sha256.Sum256([]byte(bearer))
	return hex.EncodeToString(sum[:])
}

func newAddonEndpoints(config *rest.Config) (*addonEndpoints, error) {
	anonymous := rest.AnonymousClientConfig(config)
	transport, err := rest.TransportFor(anonymous)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(anonymous.Host)
	if err != nil {
		return nil, err
	}
	// The add-on's kubeconfig addresses its own workspace; a turn addresses
	// the Agent's.
	if i := strings.Index(base.Path, "/clusters/"); i >= 0 {
		base.Path = base.Path[:i]
	}
	base.Path = strings.TrimSuffix(base.Path, "/")
	return &addonEndpoints{
		base:              base,
		client:            &http.Client{Transport: transport, Timeout: 60 * time.Second},
		anonymous:         anonymous,
		bindingsCache:     utilcache.NewLRUExpireCache(512),
		versionsCache:     utilcache.NewLRUExpireCache(1024),
		instructionsCache: utilcache.NewLRUExpireCache(512),
		catalogCache:      utilcache.NewLRUExpireCache(512),
		skillsCache:       utilcache.NewLRUExpireCache(512),
	}, nil
}

// workspace is a config for the cluster, as whoever bearer is.
func (d *addonEndpoints) workspace(cluster, bearer string) *rest.Config {
	cfg := rest.CopyConfig(d.anonymous)
	u := *d.base
	u.Path = d.base.Path + "/clusters/" + cluster
	cfg.Host, cfg.APIPath, cfg.BearerToken = u.String(), "", bearer
	return cfg
}

// workspaceWithToken is a config for the cluster that obtains a fresh bearer
// token from mint on every request via WrapTransport. We use
// tools.RefreshingBearerTransport instead of client-go's
// transport.TokenSourceWrapTransport because oauth2.TokenSource.Token takes
// no context.Context and would lose request-scoped cancellation and deadlines
// on Identities.Mint.
func (d *addonEndpoints) workspaceWithToken(cluster string, mint func(context.Context) (string, time.Time, error)) *rest.Config {
	cfg := d.workspace(cluster, "")
	cfg.BearerTokenFile = ""
	var tokenFn func(context.Context) (string, error)
	if mint != nil {
		tokenFn = func(ctx context.Context) (string, error) {
			token, _, err := mint(ctx)
			return token, err
		}
	}
	prev := cfg.WrapTransport
	cfg.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
		if rt == nil {
			rt = http.DefaultTransport
		}
		if prev != nil {
			rt = prev(rt)
		}
		return &tools.RefreshingBearerTransport{
			Base:        rt,
			Token:       tokenFn,
			ErrorPrefix: "minting workspace bearer token",
		}
	}
	return cfg
}

// agentIdentityPrefix matches controllers.IdentityPrefix ("agent") without
// creating an import cycle between engine and controllers.
const agentIdentityPrefix = "agent"

// turnAssertionParams describes the turn identity encoded into X-Railgrid-Turn-Assertion.
type turnAssertionParams struct {
	signer       turnauth.Signer
	agentSA      string
	turn         assistant.Turn
	visibility   assistant.Visibility
	visibilityFn func(context.Context) (assistant.Visibility, error)
	background   bool
}

// isHumanChatTrigger reports whether trigger represents an interactive human
// chat turn (never RunTriggerAddonEvent or background triggers).
func isHumanChatTrigger(trigger string) bool {
	return trigger == "" || trigger == "chat"
}

func isInteractiveTurnAssertion(p turnAssertionParams) (actor string, ok bool) {
	if p.background || !isHumanChatTrigger(p.turn.Trigger) {
		return "", false
	}
	actor = strings.TrimSpace(p.turn.Actor)
	if actor == "" || actor == "system" || strings.HasPrefix(actor, "system:") {
		return "", false
	}
	return actor, true
}

func agentServiceAccount(agent *agentsv1alpha1.Agent) string {
	if agent == nil {
		return ""
	}
	if agent.UID != "" && strings.TrimSpace(agent.Name) != "" {
		return "system:serviceaccount:" + workloadidentity.Namespace + ":" + workloadidentity.Name(agentIdentityPrefix, agent.Name, agent.UID)
	}
	if agent.Status.ServiceAccount == nil {
		return ""
	}
	name := strings.TrimSpace(agent.Status.ServiceAccount.Name)
	if name == "" {
		return ""
	}
	ns := strings.TrimSpace(agent.Status.ServiceAccount.Namespace)
	if ns == "" {
		ns = workloadidentity.Namespace
	}
	return "system:serviceaccount:" + ns + ":" + name
}

func buildTurnAssertionFn(cluster, audience string, p turnAssertionParams) func(context.Context) (string, error) {
	if p.signer == nil || p.agentSA == "" || p.turn.ID == "" {
		return nil
	}
	claims := turnauth.Claims{
		Audience: audience,
		Subject:  p.agentSA,
		Cluster:  cluster,
		TurnID:   p.turn.ID,
		Mode:     turnauth.ModeAutonomous,
	}
	if actor, interactive := isInteractiveTurnAssertion(p); interactive {
		vis := string(p.visibility)
		if vis != turnauth.VisibilityShared {
			vis = turnauth.VisibilityPrivate
		}
		claims.Mode = turnauth.ModeInteractive
		claims.ActUser = actor
		claims.ActGroups = slices.Clone(p.turn.ActorGroups)
		claims.SessionVisibility = vis
	}
	// Note: signer key caching adds signerKeyCacheTTL (60s) on top of
	// assertion caching (DefaultTTL - refreshLead) + DefaultTTL + ClockSkew;
	// keep signing.previous keys until that full window elapses.
	const refreshLead = 15 * time.Second
	var (
		mu      sync.Mutex
		cached  string
		expires time.Time
		vis     = claims.SessionVisibility
		sf      singleflight.Group
	)
	return func(ctx context.Context) (string, error) {
		if claims.Mode == turnauth.ModeInteractive && p.visibilityFn != nil {
			mu.Lock()
			isPrivate := vis != turnauth.VisibilityShared
			mu.Unlock()
			if isPrivate {
				live, err := p.visibilityFn(ctx)
				if err != nil {
					return "", fmt.Errorf("checking session visibility: %w", err)
				}
				if live == assistant.VisibilityShared {
					mu.Lock()
					if vis != turnauth.VisibilityShared {
						vis = turnauth.VisibilityShared
						cached = ""
						expires = time.Time{}
					}
					mu.Unlock()
				}
			}
		}
		now := time.Now()
		mu.Lock()
		if cached != "" && now.Before(expires) {
			tok := cached
			mu.Unlock()
			return tok, nil
		}
		curVis := vis
		mu.Unlock()

		if err := ctx.Err(); err != nil {
			return "", err
		}
		v, err, _ := sf.Do(curVis, func() (any, error) {
			now := time.Now()
			mu.Lock()
			if cached != "" && vis == curVis && now.Before(expires) {
				tok := cached
				mu.Unlock()
				return tok, nil
			}
			mu.Unlock()

			c := claims
			if c.Mode == turnauth.ModeInteractive {
				c.SessionVisibility = curVis
			}
			signCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			tok, err := p.signer.Sign(signCtx, c)
			if err != nil {
				return "", err
			}
			nextExp := now.Add(turnauth.DefaultTTL - refreshLead)
			mu.Lock()
			if vis == curVis && nextExp.After(expires) {
				cached = tok
				expires = nextExp
			}
			mu.Unlock()
			return tok, nil
		})
		if err != nil {
			return "", err
		}
		return v.(string), nil
	}
}

func (d *addonEndpoints) autonomousAssertionFn(cluster, audience, agentSA string) func(context.Context) (string, error) {
	if d == nil || d.turnSigner == nil || agentSA == "" {
		return nil
	}
	return buildTurnAssertionFn(cluster, audience, turnAssertionParams{
		signer:     d.turnSigner,
		agentSA:    agentSA,
		turn:       assistant.Turn{ID: "catalog-discovery"},
		background: true,
	})
}

func turnAssertionCatalogKey(p turnAssertionParams, vis assistant.Visibility) string {
	if p.signer == nil {
		return ""
	}
	actor, interactive := isInteractiveTurnAssertion(p)
	if !interactive {
		return turnauth.ModeAutonomous
	}
	groups := slices.Clone(p.turn.ActorGroups)
	slices.Sort(groups)
	v := string(vis)
	if v != turnauth.VisibilityShared {
		v = turnauth.VisibilityPrivate
	}
	h := sha256.New()
	_, _ = h.Write([]byte(turnauth.ModeInteractive + "\x00" + actor + "\x00" + v + "\x00"))
	for _, g := range groups {
		_, _ = h.Write([]byte(g + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// sourcesWithTurn is one Source per bound add-on endpoint of the cluster, found
// as the Agent. What cannot be found is a Source that says why, so the turn runs
// on without those tools and the transcript tells. granted says the Agent's
// identity is meant to reach every add-on's endpoint (spec.workspacePermissions not None):
// then one that refuses it is reported too, where otherwise an add-on the
// Agent was not granted is left out in silence, as a person's choice.
func (d *addonEndpoints) sourcesWithTurn(ctx context.Context, cluster string, granted, background bool, token func(context.Context) (string, error), turnSigning []byte, agentUID, turnID string, turnAuth turnAssertionParams, spill tools.OutputSpiller, deferrable bool, eagerGroups []string, skipGroups ...string) []tools.Source {
	bearer, err := token(ctx)
	if err != nil {
		return []tools.Source{failing(fmt.Errorf("the add-ons' tools: minting the agent's token: %w", err))}
	}
	bindings, err := d.bindings(ctx, cluster, bearer)
	if err != nil {
		return []tools.Source{failing(fmt.Errorf("the add-ons' tools: listing the workspace's add-ons as the agent: %w; its ServiceAccount needs list on apis.kcp.io apibindings (workloadidentity.FindAddons)", err))}
	}
	effectiveVis := turnAuth.visibility
	if turnAuth.signer != nil && turnAuth.visibilityFn != nil {
		if _, interactive := isInteractiveTurnAssertion(turnAuth); interactive && effectiveVis != assistant.VisibilityShared {
			live, verr := turnAuth.visibilityFn(ctx)
			if verr != nil {
				return []tools.Source{failing(fmt.Errorf("the add-ons' tools: checking session visibility: %w", verr))}
			}
			effectiveVis = live
		}
	}
	catalogTurnKey := turnAssertionCatalogKey(turnAuth, effectiveVis)
	var out []tools.Source
	for _, b := range bindings {
		if slices.Contains(skipGroups, b.group) {
			continue
		}
		version, err := d.version(ctx, cluster, b.group, bearer)
		if err != nil {
			out = append(out, failing(fmt.Errorf("the %s add-on's tools: %w", b.prefix, err)))
			continue
		}
		assertionFn := buildTurnAssertionFn(cluster, b.group, turnAuth)
		if turnAuth.signer != nil && assertionFn == nil {
			out = append(out, failing(fmt.Errorf("the %s add-on's tools: cannot sign turn assertion: missing agent service account or turn ID", b.prefix)))
			continue
		}
		isDeferrable := deferrable && !slices.Contains(eagerGroups, b.group)
		catalogKey := cluster + "\x00" + b.group + "\x00" + version + "\x00" + tokenCacheKey(bearer)
		if catalogTurnKey != "" {
			catalogKey += "\x00" + catalogTurnKey
		}
		var src tools.Source = tools.MCP{
			Prefix:     b.prefix,
			Endpoint:   tools.WorkspaceMCPEndpoint(d.base.String(), cluster, b.group, version),
			Token:      token,
			HTTPClient: d.client,
			// An add-on the agent may not use is not offered, and that is
			// no failure unless the agent's workspace access says it
			// should be and the add-on is not deferrable: its mcp is
			// otherwise a person's grant, and stale/forbidden deferred dev
			// add-ons should not spam startup notices. Silenced 403s on
			// deferrable add-ons are logged at V(2) in tools.MCP.Open and
			// negatively cached briefly (addonCatalogForbiddenTTL).
			ForbiddenIsNone:     !granted || isDeferrable,
			AllowedSourceGroups: []string{b.group},
			// Pass turn ID, per-addon HMAC turnToken (resolve-turn), and signed
			// Ed25519 turn assertion JWT (X-Railgrid-Turn-Assertion) so bound
			// add-ons can verify interactive human vs. autonomous mode locally.
			NameTurn:      true,
			TurnToken:     ComputeTurnToken(turnSigning, cluster, agentUID, turnID, b.group),
			TurnAssertion: assertionFn,
			SpillOutput:   spill,
			Deferrable:    isDeferrable,
			CatalogCache:  d.catalogCacheAdapter(),
			CatalogKey:    catalogKey,
		}
		if background && b.group == aiv1alpha1.GroupName {
			src = gateAIWriteTools(src)
		}
		out = append(out, src)
	}
	return out
}

// gateAIWriteTools marks every non-read-only tool of the ai.railgrid.ai MCP
// server as ApprovalAlways during unattended/background turns so a webhook or
// scheduled run cannot silently mutate workspace-wide skills, regardless of
// the APIBinding's name/prefix.
func gateAIWriteTools(src tools.Source) tools.Source {
	return tools.SourceFunc(func(ctx context.Context, turn tools.TurnInfo) (tools.Set, error) {
		set, err := src.Open(ctx, turn)
		if err != nil {
			return set, err
		}
		for i := range set.Tools {
			if set.Tools[i].Effect != assistant.ToolRead {
				set.Tools[i].Approval = tools.ApprovalAlways
			}
		}
		return set, nil
	})
}

type cachedAddonInstructions struct {
	lines     []string
	reachable bool
}

// instructions returns whether apps.ai.railgrid.ai is bound, not skipped, and
// reachable with the agent's token, plus the cached MCP initialize instructions
// of all non-skipped bound add-ons in deterministic binding order. Errors are
// logged at V(4) and cached briefly so instruction discovery never stalls turns.
func (d *addonEndpoints) instructions(ctx context.Context, cluster string, granted bool, token func(context.Context) (string, error), agentSA string, skipGroups ...string) (hasApps bool, lines []string) {
	if d.turnSigner != nil && agentSA == "" {
		klog.FromContext(ctx).V(4).Info("Skipping add-on MCP instructions: missing agent service account for turn assertion", "cluster", cluster)
		return false, nil
	}
	bearer, err := token(ctx)
	if err != nil {
		klog.FromContext(ctx).V(4).Info("Skipping add-on MCP instructions: token error", "cluster", cluster, "err", err)
		return false, nil
	}
	bindings, err := d.bindings(ctx, cluster, bearer)
	if err != nil {
		klog.FromContext(ctx).V(4).Info("Skipping add-on MCP instructions: bindings error", "cluster", cluster, "err", err)
		return false, nil
	}
	var active []boundAddon
	for _, b := range bindings {
		if slices.Contains(skipGroups, b.group) {
			continue
		}
		active = append(active, b)
	}
	if len(active) == 0 {
		return false, nil
	}
	perBinding := make([][]string, len(active))
	perReachable := make([]bool, len(active))
	var wg sync.WaitGroup
	for i, b := range active {
		wg.Add(1)
		go func(idx int, b boundAddon) {
			defer wg.Done()
			version, err := d.version(ctx, cluster, b.group, bearer)
			if err != nil {
				klog.FromContext(ctx).V(4).Info("Skipping add-on MCP instructions: version error", "cluster", cluster, "addon", b.prefix, "group", b.group, "err", err)
				return
			}
			cacheKey := cluster + "\x00" + b.group + "\x00" + version + "\x00" + tokenCacheKey(bearer)
			if d.instructionsCache != nil {
				if cached, ok := d.instructionsCache.Get(cacheKey); ok {
					entry := cached.(cachedAddonInstructions)
					perBinding[idx] = append([]string(nil), entry.lines...)
					perReachable[idx] = entry.reachable
					return
				}
			}
			fetchCtx, cancel := context.WithTimeout(ctx, addonInstructionsTimeout)
			defer cancel()
			set, err := (tools.MCP{
				Prefix:          b.prefix,
				Endpoint:        tools.WorkspaceMCPEndpoint(d.base.String(), cluster, b.group, version),
				Token:           func(context.Context) (string, error) { return bearer, nil },
				TurnAssertion:   d.autonomousAssertionFn(cluster, b.group, agentSA),
				HTTPClient:      d.client,
				ForbiddenIsNone: !granted,
				NoRoots:         true,
			}).Open(fetchCtx, tools.TurnInfo{})
			if set.Close != nil {
				_ = set.Close()
			}
			if err != nil {
				klog.FromContext(ctx).V(4).Info("Skipping add-on MCP instructions: open error", "cluster", cluster, "addon", b.prefix, "group", b.group, "err", err)
				if d.instructionsCache != nil && ctx.Err() == nil {
					d.instructionsCache.Add(cacheKey, cachedAddonInstructions{reachable: false}, addonInstructionsFailTTL)
				}
				return
			}
			copied := append([]string(nil), set.Instructions...)
			perBinding[idx] = copied
			perReachable[idx] = true
			if d.instructionsCache != nil && ctx.Err() == nil {
				d.instructionsCache.Add(cacheKey, cachedAddonInstructions{
					lines:     append([]string(nil), copied...),
					reachable: true,
				}, addonInstructionsTTL)
			}
		}(i, b)
	}
	wg.Wait()
	for i, b := range active {
		if b.group == appsv1alpha1.GroupName && perReachable[i] {
			hasApps = true
		}
		lines = append(lines, perBinding[i]...)
	}
	return hasApps, lines
}

// boundAddon is one MCP endpoint of a bound add-on in the workspace.
type boundAddon struct {
	prefix string
	group  string
	// binding is the APIBinding's name: what the add-on's skills are named
	// after ("addon:<binding>/<package>"), as the hub's workspace MCP names
	// them, so a skill has one id wherever the catalog is resolved.
	binding string
}

// bindings lists the workspace's bound add-ons that serve an mcp resource,
// leaving out agents.ai.railgrid.ai's own delegation endpoint while keeping
// the folded apps.ai.railgrid.ai project endpoint under prefix "apps".
func (d *addonEndpoints) bindings(ctx context.Context, cluster, bearer string) ([]boundAddon, error) {
	cacheKey := cluster + "\x00" + tokenCacheKey(bearer)
	if d.bindingsCache != nil {
		if cached, ok := d.bindingsCache.Get(cacheKey); ok {
			return append([]boundAddon(nil), cached.([]boundAddon)...), nil
		}
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Reference struct {
					Export struct {
						Name string `json:"name"`
					} `json:"export"`
				} `json:"reference"`
			} `json:"spec"`
			Status struct {
				Phase          string `json:"phase"`
				BoundResources []struct {
					Group    string `json:"group"`
					Resource string `json:"resource"`
				} `json:"boundResources"`
			} `json:"status"`
		} `json:"items"`
	}
	query := url.Values{"labelSelector": {extensionsv1alpha1.AddonLabel}}
	if err := d.get(ctx, cluster, "apis/apis.kcp.io/v1alpha2/apibindings", query, bearer, &list); err != nil {
		return nil, err
	}
	var out []boundAddon
	for _, item := range list.Items {
		if item.Status.Phase != "Bound" {
			continue
		}
		isSelf := item.Spec.Reference.Export.Name == agentsv1alpha1.APIExportName
		for _, r := range item.Status.BoundResources {
			if r.Resource != mcpResource {
				continue
			}
			if isSelf && r.Group == agentsv1alpha1.GroupName {
				continue
			}
			prefix := item.Metadata.Name
			if isSelf && r.Group == appsv1alpha1.GroupName {
				prefix = appsv1alpha1.Owner
			}
			out = append(out, boundAddon{prefix: prefix, group: r.Group, binding: item.Metadata.Name})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].prefix != out[j].prefix {
			return out[i].prefix < out[j].prefix
		}
		return out[i].group < out[j].group
	})
	if d.bindingsCache != nil && ctx.Err() == nil {
		d.bindingsCache.Add(cacheKey, append([]boundAddon(nil), out...), addonBindingsTTL)
	}
	return out, nil
}

// version is the version kcp serves group at in the cluster.
func (d *addonEndpoints) version(ctx context.Context, cluster, group, bearer string) (string, error) {
	cacheKey := cluster + "\x00" + group + "\x00" + tokenCacheKey(bearer)
	if d.versionsCache != nil {
		if cached, ok := d.versionsCache.Get(cacheKey); ok {
			return cached.(string), nil
		}
	}
	var apiGroup struct {
		PreferredVersion struct {
			Version string `json:"version"`
		} `json:"preferredVersion"`
	}
	if err := d.get(ctx, cluster, "apis/"+group, nil, bearer, &apiGroup); err != nil {
		return "", err
	}
	if apiGroup.PreferredVersion.Version == "" {
		return "", fmt.Errorf("kcp names no version of %s", group)
	}
	if d.versionsCache != nil && ctx.Err() == nil {
		d.versionsCache.Add(cacheKey, apiGroup.PreferredVersion.Version, addonVersionsTTL)
	}
	return apiGroup.PreferredVersion.Version, nil
}

func (d *addonEndpoints) get(ctx context.Context, cluster, path string, query url.Values, bearer string, v any) error {
	u := *d.base
	u.Path = d.base.Path + "/clusters/" + cluster + "/" + path
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("GET %s: kcp answered %s", path, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v)
}
