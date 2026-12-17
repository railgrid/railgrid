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

// Package mcp is the MCP virtual workspace: one Model Context Protocol
// endpoint per workspace, serving the tools of every add-on bound in it.
// Mounted on kcp's address under PathPrefix:
//
//	POST /services/mcp/clusters/<cluster>/mcp
//
// An add-on with tools exports a resource named mcp with virtual storage: its
// own MCP endpoint, at /clusters/<cluster>/apis/<group>/<version>/mcp, which
// kcp authorizes like any resource and forwards to the add-on. This virtual
// workspace finds those endpoints through the workspace's add-on bindings and
// folds them into one server, each tool named <add-on>__<tool>.
//
// Everything here is done as the caller, through kcp, with the bearer the
// request came with: the hub lists the bindings as the caller, kcp refuses a
// caller with no access to the workspace right there, and every tool call
// reaches its add-on with the caller's own credential, so kcp decides each
// one. The hub never authenticates the caller itself and uses no credential
// of its own on this path, which is what lets a workspace ServiceAccount's
// token work here exactly as a person's does.
//
// The server is built fresh for every request and holds no session, so a
// client's requests may land on any replica; what was discovered about the
// add-ons is remembered for a short while per caller and workspace.
package mcp

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/version"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
)

const (
	// Name is the virtual workspace's name in the root API server.
	Name = "mcp"
	// PathPrefix is where it is mounted on kcp's address.
	PathPrefix = "/services/mcp"
	// Endpoint is the last segment of a workspace's endpoint, and the name of
	// the resource an add-on exports to take part.
	Endpoint = "mcp"

	// DefaultDiscoveryTTL is how long what was discovered about a workspace's
	// add-ons is served to one caller before it is discovered again.
	DefaultDiscoveryTTL = 30 * time.Second
	// discoveryTimeout bounds asking one add-on what it serves.
	discoveryTimeout = 15 * time.Second
)

// Options configures the virtual workspace.
type Options struct {
	// KCP is how kcp is reached: its address and how to trust it. Any
	// credential in it is dropped; every request carries the caller's.
	KCP *rest.Config
	// DiscoveryTTL is how long one caller's view of a workspace's add-ons is
	// kept. Zero means DefaultDiscoveryTTL; negative disables the cache.
	DiscoveryTTL time.Duration
}

// Path is the MCP endpoint of one workspace, relative to kcp.
func Path(cluster string) string {
	return PathPrefix + "/clusters/" + cluster + "/" + Endpoint
}

// NamedVirtualWorkspace returns the MCP virtual workspace for the root API
// server. It admits every caller: kcp is asked about each of them, with
// their own credential, before anything is served.
func NamedVirtualWorkspace(opts Options) (rootapiserver.NamedVirtualWorkspace, error) {
	h, err := New(opts)
	if err != nil {
		return rootapiserver.NamedVirtualWorkspace{}, err
	}
	return builder.Handler(Name, PathPrefix, h, builder.AllowAll), nil
}

// implementation is what the endpoint says it is on initialize.
var implementation = &mcpsdk.Implementation{Name: "railgrid", Title: "Railgrid", Version: version.Version}

// Handler serves the endpoints of every workspace.
type Handler struct {
	kcp       *url.URL
	transport http.RoundTripper
	ttl       time.Duration
	// discovered remembers a caller's view of a workspace (see federation).
	discovered *utilcache.LRUExpireCache
	// versions remembers the served version of an API group in a workspace,
	// which changes only when an add-on is upgraded.
	versions *utilcache.LRUExpireCache
	// skills remembers the skill files a caller read from a workspace's
	// add-ons (see addonSkillSources).
	skills *skillCache
	// maxBodyBytes overrides maxFederatedHTTPBodyBytes in tests when positive.
	maxBodyBytes int64
	logger       klog.Logger
}

// New builds the handler.
func New(opts Options) (*Handler, error) {
	if opts.KCP == nil {
		return nil, errNoKCP
	}
	anonymous := rest.AnonymousClientConfig(opts.KCP)
	transport, err := rest.TransportFor(anonymous)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(anonymous.Host)
	if err != nil {
		return nil, err
	}
	// A kcp config often addresses one cluster already; the endpoint names
	// its own.
	if i := strings.Index(base.Path, "/clusters/"); i >= 0 {
		base.Path = base.Path[:i]
	}
	base.Path = strings.TrimSuffix(base.Path, "/")
	ttl := opts.DiscoveryTTL
	if ttl == 0 {
		ttl = DefaultDiscoveryTTL
	}
	return &Handler{
		kcp: base, transport: transport, ttl: ttl,
		discovered:   utilcache.NewLRUExpireCache(4096),
		versions:     utilcache.NewLRUExpireCache(4096),
		skills:       newSkillCache(maxSkillCacheBytes),
		maxBodyBytes: maxFederatedHTTPBodyBytes,
		logger:       klog.Background().WithName("mcp"),
	}, nil
}

// parse reads the cluster out of /services/mcp/clusters/<cluster>/mcp. The
// path is taken as sent: anything else is not an endpoint.
func parse(path string) (cluster string, ok bool) {
	cluster, tail, ok := parsePath(path)
	return cluster, ok && tail == Endpoint
}

// parsePath reads the cluster and the last segment out of
// /services/mcp/clusters/<cluster>/<tail>: the MCP endpoint (mcp) or the
// skill catalog beside it (skills).
func parsePath(path string) (cluster, tail string, ok bool) {
	rest, found := strings.CutPrefix(path, PathPrefix+"/clusters/")
	if !found {
		return "", "", false
	}
	cluster, tail, found = strings.Cut(rest, "/")
	if !found || (tail != Endpoint && tail != SkillsEndpoint) || !isClusterID(cluster) {
		return "", "", false
	}
	return cluster, tail, true
}

// isClusterID reports whether s can be a kcp logical cluster name. A
// workspace path (root:org:team) is not one.
func isClusterID(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '-' && i > 0 && i < len(s)-1:
		default:
			return false
		}
	}
	return true
}

// bearerKey holds the bearer WithBearer kept.
type bearerKey struct{}

// WithBearer keeps the bearer of a request to this virtual workspace in the
// request's context. It goes outside the API server's handler chain, whose
// authentication filter removes the Authorization header once it has decided
// who the caller is; this virtual workspace does not use that decision, it
// hands the bearer on to kcp.
func WithBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if builder.HasPathPrefix(r.URL.Path, PathPrefix) {
			if token := bearerToken(r); token != "" {
				r = r.WithContext(context.WithValue(r.Context(), bearerKey{}, token))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// requestBearer is the request's bearer: what WithBearer kept, or the header
// itself for a request that did not pass through the API server's chain.
func requestBearer(r *http.Request) string {
	if token, _ := r.Context().Value(bearerKey{}).(string); token != "" {
		return token
	}
	return bearerToken(r)
}

// bearerToken is the request's bearer, or "".
func bearerToken(r *http.Request) string {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// ServeHTTP serves one MCP request on one workspace's endpoint, or the
// workspace's skill catalog beside it.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cluster, tail, ok := parsePath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if tail == SkillsEndpoint {
		h.serveSkills(w, r, cluster)
		return
	}
	token := requestBearer(r)
	if token == "" {
		unauthorized(w, "a bearer token is required")
		return
	}
	caller := h.caller(cluster, token)
	fed, err := h.federation(r.Context(), caller)
	if err != nil {
		h.logger.V(2).Info("MCP endpoint refused", "cluster", cluster, "err", err.Error())
		writeError(w, err)
		return
	}
	srv := fed.server(caller)
	handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{
		Stateless: true,
		// The guard against DNS rebinding is for servers on a developer's
		// loopback; this one is reached through kcp under the platform's
		// public name.
		DisableLocalhostProtection: true,
	})
	handler.ServeHTTP(w, r)
}

// unauthorized answers a request kcp does not know the bearer of, or that
// has none, the way the MCP authorization specification asks: with what is
// needed.
func unauthorized(w http.ResponseWriter, reason string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="railgrid"`)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, reason, http.StatusUnauthorized)
}
