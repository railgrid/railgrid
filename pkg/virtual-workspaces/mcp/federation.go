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

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

var errNoKCP = errors.New("mcp: Options.KCP is required")

// statusError is kcp's answer to a request made as the caller, carried to the
// endpoint's own answer: kcp's refusal is the endpoint's.
type statusError struct {
	status int
	what   string
}

func (e *statusError) Error() string { return fmt.Sprintf("%s: %s", e.what, http.StatusText(e.status)) }

// writeError answers a request federation could not begin.
func writeError(w http.ResponseWriter, err error) {
	var se *statusError
	if errors.As(err, &se) {
		switch se.status {
		case http.StatusUnauthorized:
			unauthorized(w, "kcp does not accept this bearer token")
		case http.StatusForbidden, http.StatusNotFound:
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "you have no access to this workspace", se.status)
		default:
			http.Error(w, "kcp answered "+http.StatusText(se.status), http.StatusBadGateway)
		}
		return
	}
	http.Error(w, "reaching kcp failed", http.StatusBadGateway)
}

// caller is one request's way into kcp: the workspace it addresses, with the
// bearer it came with.
type caller struct {
	h       *Handler
	cluster string
	token   string
	client  *http.Client
}

type bodyLimitKey struct{}

func withBodyLimitTracker(ctx context.Context) (context.Context, *atomic.Bool) {
	var hit atomic.Bool
	return context.WithValue(ctx, bodyLimitKey{}, &hit), &hit
}

func (c *caller) maxBodyBytes() int64 {
	if c.h != nil && c.h.maxBodyBytes > 0 {
		return c.h.maxBodyBytes
	}
	return maxFederatedHTTPBodyBytes
}

func (c *caller) callerLimitErr(hit *atomic.Bool, err error) error {
	if hit != nil && hit.Load() {
		return fmt.Errorf("upstream add-on response exceeded %d byte limit", c.maxBodyBytes())
	}
	return err
}

func (h *Handler) caller(cluster, token string) *caller {
	c := &caller{h: h, cluster: cluster, token: token}
	limited := &limitedFederatedBodyRoundTripper{base: h.transport, maxBytes: c.maxBodyBytes()}
	c.client = &http.Client{
		Transport:     bearerTransport{token: token, base: limited},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c
}

type limitedFederatedBodyRoundTripper struct {
	base     http.RoundTripper
	maxBytes int64
}

func (l *limitedFederatedBodyRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := l.base.RoundTrip(r)
	if err != nil || resp == nil || resp.Body == nil || l.maxBytes <= 0 {
		return resp, err
	}
	hit, _ := r.Context().Value(bodyLimitKey{}).(*atomic.Bool)
	resp.Body = &limitedFederatedBodyReadCloser{body: resp.Body, remaining: l.maxBytes, limit: l.maxBytes, hit: hit}
	return resp, nil
}

type limitedFederatedBodyReadCloser struct {
	body      io.ReadCloser
	remaining int64
	limit     int64
	hit       *atomic.Bool
}

func (r *limitedFederatedBodyReadCloser) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		var probe [1]byte
		n, err := r.body.Read(probe[:])
		if n > 0 {
			if r.hit != nil {
				r.hit.Store(true)
			}
			return 0, fmt.Errorf("upstream add-on response exceeded %d byte limit", r.limit)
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

func (r *limitedFederatedBodyReadCloser) Close() error {
	return r.body.Close()
}

// bearerTransport sends every request with one bearer.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(r)
}

// url is an absolute kcp URL for a path below the caller's cluster.
func (c *caller) url(path string, query url.Values) string {
	u := *c.h.kcp
	u.Path = c.h.kcp.Path + "/clusters/" + c.cluster + "/" + strings.TrimPrefix(path, "/")
	u.RawQuery = query.Encode()
	return u.String()
}

// get reads one kube path in the caller's cluster into v.
func (c *caller) get(ctx context.Context, path string, query url.Values, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(path, query), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return &statusError{status: resp.StatusCode, what: "GET " + path}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v)
}

// binding is what the endpoint reads off one add-on binding of the
// workspace.
type binding struct {
	// Addon is the add-on's name, which is also the binding's.
	Addon  string
	Export string
	Bound  bool
	// Groups are the API groups in which the add-on exports an mcp resource:
	// where its MCP endpoints are. Usually one or none.
	Groups []string
}

// bindings lists the workspace's add-on bindings as the caller. kcp's refusal
// is the endpoint's: a caller with no access to the workspace stops here.
func (c *caller) bindings(ctx context.Context) ([]binding, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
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
	if err := c.get(ctx, "apis/apis.kcp.io/v1alpha2/apibindings", query, &list); err != nil {
		return nil, err
	}
	out := make([]binding, 0, len(list.Items))
	for _, item := range list.Items {
		b := binding{Addon: item.Metadata.Name, Export: item.Spec.Reference.Export.Name, Bound: item.Status.Phase == "Bound"}
		for _, r := range item.Status.BoundResources {
			if r.Resource == Endpoint {
				b.Groups = append(b.Groups, r.Group)
			}
		}
		sort.Strings(b.Groups)
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Addon < out[j].Addon })
	return out, nil
}

// version is the version kcp serves group at in the caller's cluster.
func (c *caller) version(ctx context.Context, group string) (string, error) {
	key := c.cluster + "\x00" + group
	if cached, ok := c.h.versions.Get(key); ok {
		return cached.(string), nil
	}
	var apiGroup struct {
		PreferredVersion struct {
			Version string `json:"version"`
		} `json:"preferredVersion"`
	}
	if err := c.get(ctx, "apis/"+group, nil, &apiGroup); err != nil {
		return "", err
	}
	if apiGroup.PreferredVersion.Version == "" {
		return "", fmt.Errorf("kcp names no version for %s", group)
	}
	c.h.versions.Add(key, apiGroup.PreferredVersion.Version, c.h.ttl*2)
	return apiGroup.PreferredVersion.Version, nil
}

// endpoint is one add-on's MCP endpoint in the caller's cluster, relative to
// kcp.
func (c *caller) endpoint(group, version string) string {
	return "/clusters/" + c.cluster + "/apis/" + group + "/" + version + "/" + Endpoint
}

// session opens an MCP session on one add-on endpoint, as the caller.
func (c *caller) session(ctx context.Context, endpoint string) (*mcpsdk.ClientSession, error) {
	u := *c.h.kcp
	u.Path = c.h.kcp.Path + endpoint
	transport := &mcpsdk.StreamableClientTransport{Endpoint: u.String(), HTTPClient: c.client, MaxRetries: -1}
	return mcpsdk.NewClient(implementation, nil).Connect(ctx, transport, nil)
}

// call calls one tool of one add-on, as the caller. The add-on's endpoint is
// stateless, so a session is for one call.
func (c *caller) call(ctx context.Context, endpoint, tool string, arguments json.RawMessage) (*mcpsdk.CallToolResult, error) {
	ctx, hit := withBodyLimitTracker(ctx)
	session, err := c.session(ctx, endpoint)
	if err != nil {
		return nil, fmt.Errorf("connecting to the add-on: %w", c.callerLimitErr(hit, err))
	}
	defer session.Close() //nolint:errcheck
	params := &mcpsdk.CallToolParams{Name: tool}
	if len(arguments) > 0 {
		params.Arguments = arguments
	}
	res, err := session.CallTool(ctx, params)
	if err != nil {
		return nil, c.callerLimitErr(hit, err)
	}
	return res, nil
}

const (
	skillURIPrefix                 = "railgrid+skill://"
	maxFederatedAddonSkills        = 256
	maxFederatedInspectedResources = 1024
	maxFederatedHTTPBodyBytes      = 8 << 20
)

func validSkillHostLabel(host string) bool {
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

func parseFederatedSkillURI(rawURI string) (string, bool) {
	if !strings.HasPrefix(rawURI, skillURIPrefix) || strings.ContainsAny(rawURI, "?#%\\") {
		return "", false
	}
	for _, r := range rawURI {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	u, err := url.Parse(rawURI)
	if err != nil || u.Scheme != "railgrid+skill" || !validSkillHostLabel(u.Host) || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.User != nil {
		return "", false
	}
	rel := strings.TrimPrefix(rawURI, skillURIPrefix+u.Host+"/")
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return "", false
	}
	parts := strings.Split(rel, "/")
	if len(parts) < 2 {
		return "", false
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "\\") {
			return "", false
		}
	}
	return rel, true
}

// addon is one add-on as the endpoint federates it.
type addon struct {
	Name   string `json:"name"`
	Export string `json:"export,omitempty"`
	// Endpoint is the add-on's MCP endpoint relative to kcp, or "" for an
	// add-on with none. When an add-on exports multiple MCP groups, Endpoints
	// retains every distinct endpoint while Endpoint keeps the first one.
	Endpoint  string   `json:"endpoint,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	// Error says why the add-on's tools are missing, when they are.
	Error        string `json:"error,omitempty"`
	ToolCount    int    `json:"tools"`
	instructions string
	tools        []*mcpsdk.Tool
	// skillFiles are the skill files the add-on bundles (its
	// railgrid+skill:// resources), which the workspace's catalog reads.
	skillFiles []skillFile
}

// federation is a caller's view of a workspace's add-ons: what each serves.
type federation struct {
	cluster string
	addons  []*addon
}

// federation is the caller's view of the workspace, remembered for a while:
// the add-ons bound in it, and the tools and instructions of each one that
// has an MCP endpoint. The bindings are listed again for every view, so a
// caller kcp refuses now is refused now.
func (h *Handler) federation(ctx context.Context, c *caller) (*federation, error) {
	sum := sha256.Sum256([]byte(c.token + "\x00" + c.cluster))
	key := hex.EncodeToString(sum[:])
	if h.ttl > 0 {
		if cached, ok := h.discovered.Get(key); ok {
			return cached.(*federation), nil
		}
	}
	bindings, err := c.bindings(ctx)
	if err != nil {
		return nil, err
	}
	fed := &federation{cluster: c.cluster}
	for _, b := range bindings {
		for _, group := range b.Groups {
			fed.addons = append(fed.addons, &addon{Name: b.Addon, Export: b.Export, Endpoint: group})
		}
		if len(b.Groups) == 0 {
			fed.addons = append(fed.addons, &addon{Name: b.Addon, Export: b.Export})
		}
	}
	// Each add-on is asked in parallel: a slow one delays the view, not the
	// others, and a broken one is reported and skipped.
	var wg sync.WaitGroup
	for _, a := range fed.addons {
		if a.Endpoint == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
			defer cancel()
			if err := h.discover(ctx, c, a); err != nil {
				h.logger.V(2).Info("an add-on's MCP endpoint is unavailable", "cluster", c.cluster, "addon", a.Name, "err", err.Error())
				a.Error = err.Error()
				a.tools = nil
				a.skillFiles = nil
				a.instructions = ""
			}
		}()
	}
	wg.Wait()
	if h.ttl > 0 {
		h.discovered.Add(key, fed, h.ttl)
	}
	return fed, nil
}

// discover asks one add-on's endpoint what it serves. a.Endpoint holds the
// group on the way in and the endpoint path on the way out.
func (h *Handler) discover(ctx context.Context, c *caller, a *addon) error {
	ctx, hit := withBodyLimitTracker(ctx)
	group := a.Endpoint
	version, err := c.version(ctx, group)
	if err != nil {
		a.Endpoint = ""
		return fmt.Errorf("the version of %s: %w", group, c.callerLimitErr(hit, err))
	}
	a.Endpoint = c.endpoint(group, version)
	session, err := c.session(ctx, a.Endpoint)
	if err != nil {
		return fmt.Errorf("connecting: %w", c.callerLimitErr(hit, err))
	}
	defer session.Close() //nolint:errcheck
	var hasResourcesCap bool
	if result := session.InitializeResult(); result != nil {
		a.instructions = strings.TrimSpace(result.Instructions)
		if result.Capabilities != nil && result.Capabilities.Resources != nil {
			hasResourcesCap = true
		}
	}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("listing tools: %w", c.callerLimitErr(hit, err))
		}
		if tool == nil {
			continue
		}
		a.tools = append(a.tools, tool)
	}
	if hasResourcesCap {
		inspected := 0
		seen := map[string]bool{}
		for res, err := range session.Resources(ctx, nil) {
			if err != nil {
				h.logger.V(2).Info("add-on skill resources unavailable", "cluster", c.cluster, "addon", a.Name, "err", err.Error())
				a.skillFiles = nil
				break
			}
			inspected++
			if inspected > maxFederatedInspectedResources {
				break
			}
			if res == nil {
				continue
			}
			rel, ok := parseFederatedSkillURI(res.URI)
			if !ok || seen[rel] {
				continue
			}
			seen[rel] = true
			if len(a.skillFiles) >= maxFederatedAddonSkills {
				break
			}
			a.skillFiles = append(a.skillFiles, skillFile{rel: rel, uri: res.URI})
		}
		sort.Slice(a.skillFiles, func(i, j int) bool { return a.skillFiles[i].rel < a.skillFiles[j].rel })
	}
	a.ToolCount = len(a.tools)
	return nil
}

// toolSeparator joins an add-on's name and a tool's: the add-on is what a
// client sees first in every name.
const toolSeparator = "__"

// server is a fresh MCP server of the caller's view, for one request.
func (fed *federation) server(c *caller) *mcpsdk.Server {
	srv := mcpsdk.NewServer(implementation, &mcpsdk.ServerOptions{Instructions: fed.instructions()})
	for _, a := range fed.addons {
		for _, tool := range a.tools {
			endpoint, name := a.Endpoint, tool.Name
			srv.AddTool(&mcpsdk.Tool{
				Name: a.Name + toolSeparator + name, Title: tool.Title, Description: tool.Description,
				Annotations: tool.Annotations, InputSchema: tool.InputSchema, OutputSchema: tool.OutputSchema, Meta: tool.Meta,
			}, func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
				return c.call(ctx, endpoint, name, req.Params.Arguments)
			})
		}
	}
	fed.addSkillTools(srv, c)
	srv.AddResource(&mcpsdk.Resource{
		URI: workspaceResourceURI, Name: "workspace", Title: "This workspace", MIMEType: "application/json",
		Description: "The workspace this endpoint serves: its kcp cluster, the add-ons bound in it, and which of them contribute tools.",
	}, fed.workspaceResource)
	return srv
}

// instructions seeds a client with what this endpoint is, and each add-on's
// own instructions after it.
func (fed *federation) instructions() string {
	var b strings.Builder
	fmt.Fprintf(&b, "This is railgrid workspace %s. Its tools come from the add-ons bound in the workspace; each tool's name is the add-on's name, two underscores, then the tool's own name. "+
		"The resource railgrid://workspace lists the add-ons. "+
		"Before creating or redesigning content, call skills_search (optionally with tags) to find the workspace's skills that apply, and skills_read to load one.", fed.cluster)
	for _, a := range fed.addons {
		if a.instructions == "" {
			continue
		}
		fmt.Fprintf(&b, "\n\n## %s\n%s", a.Name, a.instructions)
	}
	return b.String()
}

// workspaceResourceURI names the one resource the endpoint has of its own.
const workspaceResourceURI = "railgrid://workspace"

// workspaceResource describes the workspace and its add-ons, deduplicating
// multi-group APIExports so each bound add-on appears once while retaining
// every distinct group endpoint and attributing partial errors per endpoint.
func (fed *federation) workspaceResource(context.Context, *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
	groupCount := make(map[string]int, len(fed.addons))
	for _, a := range fed.addons {
		if a.Endpoint != "" {
			groupCount[a.Name]++
		}
	}

	type mergedAddon struct {
		entry         *addon
		seenEndpoints map[string]struct{}
		seenErrors    map[string]struct{}
		errors        []string
	}
	byName := make(map[string]*mergedAddon, len(fed.addons))
	order := make([]*mergedAddon, 0, len(fed.addons))

	for _, a := range fed.addons {
		state, seen := byName[a.Name]
		if !seen {
			copyEntry := *a
			copyEntry.Endpoint = ""
			copyEntry.Endpoints = nil
			copyEntry.Error = ""
			state = &mergedAddon{
				entry:         &copyEntry,
				seenEndpoints: make(map[string]struct{}),
				seenErrors:    make(map[string]struct{}),
			}
			byName[a.Name] = state
			order = append(order, state)
		} else {
			state.entry.ToolCount += a.ToolCount
		}

		if a.Endpoint != "" {
			if _, ok := state.seenEndpoints[a.Endpoint]; !ok {
				state.seenEndpoints[a.Endpoint] = struct{}{}
				if state.entry.Endpoint == "" {
					state.entry.Endpoint = a.Endpoint
				}
				state.entry.Endpoints = append(state.entry.Endpoints, a.Endpoint)
			}
		}

		if a.Error != "" {
			msg := a.Error
			if groupCount[a.Name] > 1 && a.Endpoint != "" && !strings.Contains(msg, a.Endpoint) {
				msg = a.Endpoint + ": " + msg
			}
			if _, ok := state.seenErrors[msg]; !ok {
				state.seenErrors[msg] = struct{}{}
				state.errors = append(state.errors, msg)
			}
		}
	}

	addons := make([]*addon, 0, len(order))
	for _, state := range order {
		if len(state.entry.Endpoints) <= 1 {
			state.entry.Endpoints = nil
		}
		if len(state.errors) > 0 {
			state.entry.Error = strings.Join(state.errors, "; ")
		}
		addons = append(addons, state.entry)
	}

	raw, err := json.MarshalIndent(struct {
		Cluster string   `json:"cluster"`
		Addons  []*addon `json:"addons"`
	}{Cluster: fed.cluster, Addons: addons}, "", "  ")
	if err != nil {
		return nil, err
	}
	return &mcpsdk.ReadResourceResult{Contents: []*mcpsdk.ResourceContents{{URI: workspaceResourceURI, MIMEType: "application/json", Text: string(raw)}}}, nil
}
