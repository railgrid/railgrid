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
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

const (
	addonSkillURIPrefix         = addon.SkillURIScheme + "://"
	addonSkillOpenTimeout       = 5 * time.Second
	maxAddonSkillWorkers        = 6
	maxAddonSkillURIs           = 256
	maxAddonSkillInspected      = 1024
	maxAddonSkillMDBytes        = skills.DefaultMaxSkillBytes
	maxAddonSkillResourceBytes  = skills.DefaultMaxResourceBytes
	maxAddonSkillAggregateBytes = 4 << 20
	maxAddonSkillHTTPBodyBytes  = 1 << 20
)

// AddonSkillsForAgent returns read-only ScopeSystem skills.Sources of bundled
// skills exposed by bound add-ons that both the Agent's ServiceAccount and
// (when allowGroup is non-nil) the caller may access.
func (a *Adapter) AddonSkillsForAgent(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, allowGroup func(ctx context.Context, group string) (bool, error)) ([]skills.Source, error) {
	if a == nil || a.addons == nil || a.hooks == nil || a.hooks.Identities == nil || agent == nil {
		return nil, nil
	}
	if agent.Spec.Runtime.Type == agentsv1alpha1.RuntimeHarness && agent.Spec.EffectiveWorkspaceAccess() == agentsv1alpha1.WorkspaceAccessNone {
		return nil, nil
	}
	if agent.Status.ServiceAccount == nil || strings.TrimSpace(agent.Status.ServiceAccount.Name) == "" {
		return nil, nil
	}
	bearer, _, err := a.hooks.Identities.Mint(ctx, cluster, agent)
	if err != nil {
		return nil, nil
	}
	return a.addons.skillSources(ctx, cluster, bearer, agentServiceAccount(agent), allowGroup)
}

func (d *addonEndpoints) skillSources(ctx context.Context, cluster, bearer, agentSA string, allowGroup func(ctx context.Context, group string) (bool, error)) ([]skills.Source, error) {
	if d == nil || strings.TrimSpace(bearer) == "" {
		return nil, nil
	}
	if d.turnSigner != nil && agentSA == "" {
		return nil, nil
	}
	bindings, err := d.bindings(ctx, cluster, bearer)
	if err != nil {
		// Expected when the Agent's ServiceAccount has no binding-discovery
		// permission or cannot list APIBindings yet; treat as no bundled skills.
		return nil, nil
	}
	if len(bindings) == 0 {
		return nil, nil
	}
	type addonTarget struct {
		addonName string
		group     string
	}
	var targets []addonTarget
	if allowGroup == nil {
		targets = make([]addonTarget, 0, len(bindings))
		for _, b := range bindings {
			targets = append(targets, addonTarget{addonName: b.binding, group: b.group})
		}
	} else {
		allowed := make([]bool, len(bindings))
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(maxAddonSkillWorkers)
		for i, b := range bindings {
			g.Go(func() error {
				ok, err := allowGroup(gctx, b.group)
				if err != nil {
					return err
				}
				allowed[i] = ok
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return nil, err
		}
		for i, ok := range allowed {
			if ok {
				targets = append(targets, addonTarget{addonName: bindings[i].binding, group: bindings[i].group})
			}
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}

	type cachedAddonSkillSource struct {
		source skills.Source
	}
	type endpointResult struct {
		source skills.Source
	}
	results := make([]endpointResult, len(targets))
	sem := make(chan struct{}, maxAddonSkillWorkers)
	var wg sync.WaitGroup
	tokenHash := tokenCacheKey(bearer)
	for i, target := range targets {
		wg.Add(1)
		go func(idx int, t addonTarget) {
			defer wg.Done()
			cacheKey := cluster + "\x00" + t.addonName + "\x00" + t.group + "\x00" + tokenHash
			if d.skillsCache != nil {
				if cached, ok := d.skillsCache.Get(cacheKey); ok {
					results[idx].source = cached.(cachedAddonSkillSource).source
					return
				}
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			subCtx, cancel := context.WithTimeout(ctx, addonSkillOpenTimeout)
			defer cancel()
			version, err := d.version(subCtx, cluster, t.group, bearer)
			if err != nil {
				src := skills.NewAddonSource(t.addonName, nil, []skills.Warning{{
					Scope:       skills.ScopeAddon,
					PackagePath: t.addonName,
					Code:        "addon_skill_unavailable",
					Message:     fmt.Sprintf("bundled skills from %s could not be resolved", t.addonName),
				}})
				results[idx].source = src
				if d.skillsCache != nil && ctx.Err() == nil && subCtx.Err() == nil {
					d.skillsCache.Add(cacheKey, cachedAddonSkillSource{source: src}, addonSkillsFailTTL)
				}
				return
			}
			endpoint := tools.WorkspaceMCPEndpoint(d.base.String(), cluster, t.group, version)
			files, warnings, unavailable := d.readAddonSkillFiles(subCtx, endpoint, t.addonName, bearer, d.autonomousAssertionFn(cluster, t.group, agentSA))
			var src skills.Source
			if len(files) > 0 || len(warnings) > 0 {
				src = skills.NewAddonSource(t.addonName, files, warnings)
				results[idx].source = src
			}
			if d.skillsCache != nil && ctx.Err() == nil && subCtx.Err() == nil {
				ttl := addonSkillsTTL
				if unavailable {
					ttl = addonSkillsFailTTL
				}
				d.skillsCache.Add(cacheKey, cachedAddonSkillSource{source: src}, ttl)
			}
		}(i, target)
	}
	wg.Wait()

	var sources []skills.Source
	for _, r := range results {
		if r.source != nil {
			sources = append(sources, r.source)
		}
	}
	return sources, nil
}

func (d *addonEndpoints) readAddonSkillFiles(ctx context.Context, endpoint, addonName, bearer string, assertionFn func(context.Context) (string, error)) (map[string][]byte, []skills.Warning, bool) {
	httpClient := &http.Client{}
	if d.client != nil {
		copied := *d.client
		httpClient = &copied
	}
	httpClient.Timeout = 0
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	refused := &forbiddenCheck{base: transportOf(httpClient)}
	limited := &limitedBodyRoundTripper{base: refused, maxBytes: maxAddonSkillHTTPBodyBytes}
	baseRT := http.RoundTripper(limited)
	if assertionFn != nil {
		baseRT = tools.NewTurnAssertionTransport(endpoint, assertionFn, baseRT)
	}
	httpClient.Transport = &bearerRoundTripper{token: bearer, base: baseRT}

	cli := mcp.NewClient(&mcp.Implementation{Name: "railgrid-agents-skills", Version: "v1"}, nil)
	session, err := cli.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		if refused.seen.Load() {
			return nil, nil, false
		}
		return nil, []skills.Warning{{
			Scope:       skills.ScopeAddon,
			PackagePath: addonName,
			Code:        "addon_skill_unavailable",
			Message:     fmt.Sprintf("bundled skills from %s could not be loaded", addonName),
		}}, true
	}
	defer func() { _ = session.Close() }()

	initRes := session.InitializeResult()
	if initRes == nil || initRes.Capabilities == nil || initRes.Capabilities.Resources == nil {
		return nil, nil, false
	}

	var warnings []skills.Warning
	var uris []string
	seen := map[string]bool{}
	inspected := 0
	for res, err := range session.Resources(ctx, nil) {
		if err != nil {
			if refused.seen.Load() {
				return nil, nil, false
			}
			return nil, []skills.Warning{{
				Scope:       skills.ScopeAddon,
				PackagePath: addonName,
				Code:        "addon_skill_unavailable",
				Message:     fmt.Sprintf("bundled skills from %s could not be listed", addonName),
			}}, true
		}
		inspected++
		if inspected > maxAddonSkillInspected {
			warnings = append(warnings, skills.Warning{
				Scope:       skills.ScopeAddon,
				PackagePath: addonName,
				Code:        "addon_skill_limit",
				Message:     fmt.Sprintf("bundled skills from %s reached the resource inspection limit", addonName),
			})
			break
		}
		if res == nil {
			continue
		}
		if _, ok := validAddonSkillRelPath(res.URI); !ok || seen[res.URI] {
			continue
		}
		seen[res.URI] = true
		if len(uris) >= maxAddonSkillURIs {
			warnings = append(warnings, skills.Warning{
				Scope:       skills.ScopeAddon,
				PackagePath: addonName,
				Code:        "addon_skill_limit",
				Message:     fmt.Sprintf("bundled skills from %s reached the resource listing limit", addonName),
			})
			break
		}
		uris = append(uris, res.URI)
	}
	if len(uris) == 0 {
		return nil, warnings, false
	}
	sort.Strings(uris)
	files := make(map[string][]byte, len(uris))
	totalBytes := 0
	for _, uri := range uris {
		rel, ok := validAddonSkillRelPath(uri)
		if !ok {
			continue
		}
		got, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		if err != nil || len(got.Contents) == 0 {
			warnings = append(warnings, skills.Warning{
				Scope:       skills.ScopeAddon,
				PackagePath: addonName,
				Code:        "addon_skill_read_failed",
				Message:     fmt.Sprintf("bundled skill file %q from %s could not be read", rel, addonName),
			})
			continue
		}
		maxFileBytes := maxAddonSkillResourceBytes
		if path.Base(rel) == "SKILL.md" {
			maxFileBytes = maxAddonSkillMDBytes
		}
		var buf strings.Builder
		oversized := false
		for _, c := range got.Contents {
			if c == nil || c.Text == "" {
				continue
			}
			if buf.Len()+len(c.Text) > maxFileBytes {
				oversized = true
				break
			}
			buf.WriteString(c.Text)
		}
		if oversized {
			warnings = append(warnings, skills.Warning{
				Scope:       skills.ScopeAddon,
				PackagePath: addonName,
				Code:        "resource_too_large",
				Message:     fmt.Sprintf("bundled skill file %q from %s exceeds size limit", rel, addonName),
			})
			continue
		}
		if buf.Len() == 0 {
			continue
		}
		if totalBytes+buf.Len() > maxAddonSkillAggregateBytes {
			warnings = append(warnings, skills.Warning{
				Scope:       skills.ScopeAddon,
				PackagePath: addonName,
				Code:        "addon_skill_aggregate_limit",
				Message:     fmt.Sprintf("bundled skills from %s reached the aggregate size limit", addonName),
			})
			break
		}
		totalBytes += buf.Len()
		files[rel] = []byte(buf.String())
	}
	return files, warnings, false
}

func validSkillHost(host string) bool {
	if len(host) == 0 || len(host) > 63 {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if isAlnum {
			continue
		}
		if (c == '-' || c == '.') && i > 0 && i < len(host)-1 {
			continue
		}
		return false
	}
	return true
}

func validAddonSkillRelPath(rawURI string) (string, bool) {
	if !strings.HasPrefix(rawURI, addonSkillURIPrefix) || strings.ContainsAny(rawURI, "?#%\\") {
		return "", false
	}
	for i := 0; i < len(rawURI); i++ {
		if rawURI[i] < 0x20 || rawURI[i] == 0x7f {
			return "", false
		}
	}
	parsed, err := url.Parse(rawURI)
	if err != nil || parsed.Scheme != addon.SkillURIScheme || !validSkillHost(parsed.Host) ||
		parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery || parsed.User != nil {
		return "", false
	}
	rel := strings.TrimPrefix(rawURI, addonSkillURIPrefix+parsed.Host+"/")
	segments := strings.Split(rel, "/")
	if len(segments) < 2 {
		return "", false
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return rel, true
}

type limitedBodyRoundTripper struct {
	base     http.RoundTripper
	maxBytes int64
}

func (l *limitedBodyRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := l.base.RoundTrip(r)
	if err != nil || resp == nil || resp.Body == nil || l.maxBytes <= 0 {
		return resp, err
	}
	resp.Body = &limitedSkillBodyReadCloser{body: resp.Body, remaining: l.maxBytes, limit: l.maxBytes}
	return resp, nil
}

type limitedSkillBodyReadCloser struct {
	body      io.ReadCloser
	remaining int64
	limit     int64
}

func (r *limitedSkillBodyReadCloser) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		var probe [1]byte
		n, err := r.body.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf("upstream add-on skill response exceeded %d byte limit", r.limit)
		}
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.body.Read(p)
	r.remaining -= int64(n)
	return n, err
}

func (r *limitedSkillBodyReadCloser) Close() error {
	return r.body.Close()
}

type forbiddenCheck struct {
	base http.RoundTripper
	seen atomic.Bool
}

func (f *forbiddenCheck) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := f.base.RoundTrip(r)
	if err == nil && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound) {
		f.seen.Store(true)
	}
	return resp, err
}

type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

func (b *bearerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(clone)
}

func transportOf(c *http.Client) http.RoundTripper {
	if c.Transport != nil {
		return c.Transport
	}
	return http.DefaultTransport
}

// agentSkillsSource is a turn's skills: the workspace's catalog
// (skills.Resolve, with the bundled skills of the add-ons the Agent's
// ServiceAccount reaches), found on demand through skills_search and
// skills_read. The prompt carries the Agent's pinned skills and the person's
// selection in full, and a shortlist for the turn's tags; see tools.Skills.
type agentSkillsSource struct {
	reader  client.Reader
	addons  *addonEndpoints
	cluster string
	token   func(context.Context) (string, error)
	agentSA string
	// pinned is the Agent's spec.skills.
	pinned []string
	// selected is the turn's data.skills, what the person picked.
	selected []string
	// agentTags is the Agent's spec.skillTags (session-invariant).
	agentTags []string
	// turnTags is the turn's data.skillTags (turn-scoped).
	turnTags []string
	// withoutTools omits skills_search/skills_read tools, hints, and shortlist.
	withoutTools bool
}

func (s agentSkillsSource) discoverAddonSources(ctx context.Context) []skills.Source {
	if s.addons == nil || s.token == nil {
		return nil
	}
	bearer, err := s.token(ctx)
	if err != nil || bearer == "" {
		return nil
	}
	sources, err := s.addons.skillSources(ctx, s.cluster, bearer, s.agentSA, nil)
	if err != nil {
		return nil
	}
	return sources
}

func (s agentSkillsSource) skillsConfig() tools.Skills {
	return tools.Skills{
		Reader:       s.reader,
		AddonSources: s.discoverAddonSources,
		Pinned:       s.pinned,
		Selected:     s.selected,
		Tags:         s.agentTags,
		TurnTags:     s.turnTags,
		WithoutTools: s.withoutTools,
	}
}

func (s agentSkillsSource) Open(ctx context.Context, info tools.TurnInfo) (tools.Set, error) {
	return s.skillsConfig().Open(ctx, info)
}

func (s agentSkillsSource) OpenPartitioned(ctx context.Context, info tools.TurnInfo) (tools.Set, error) {
	return s.skillsConfig().OpenPartitioned(ctx, info)
}
