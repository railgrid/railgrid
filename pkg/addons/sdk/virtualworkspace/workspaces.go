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

package virtualworkspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/kcp-dev/logicalcluster/v3"
	"github.com/kcp-dev/virtual-workspace-framework/framework"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/handler"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	genericapiserver "k8s.io/apiserver/pkg/server"

	"github.com/railgrid/railgrid/pkg/internal/uiassets"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

// WorkspacesOptions configures the Workspaces virtual workspace.
type WorkspacesOptions struct {
	// Group is the add-on's API group. A request for any other group is
	// refused.
	Group string
	// Resources are the add-on's workspace resources: entries of its
	// APIExport with virtual storage that belong to the workspace rather than
	// to one object (mcp). A request for a collection that is not one of
	// them is refused.
	Resources []string
	// Endpoints are the add-on's backend endpoints: workspace resources like
	// Resources, whose objects are addressed by name too, as kcp forwards
	// them: GET, POST, PUT, PATCH and DELETE on
	// .../<group>/<version>/<endpoint> and .../<endpoint>/<name>. A
	// subresource of one (<endpoint>/<name>/<more>) and a watch are refused:
	// kcp forwards only the subresources an export declares, and status and
	// scale, which an endpoint has none of.
	Endpoints []string
	// UI is the add-on's micro-frontend. Set, the files at its root are
	// served as the objects of the workspace resource UIResource, which the
	// APIExport has to serve like mcp: GET .../<group>/<version>/ui/main.js.
	// The hub reads them that way from the add-on's own workspace, which
	// binds the export for it (install.Bootstrap).
	UI fs.FS
	// UIHandlers serve objects of UIResource that are not files: a GET or HEAD
	// of ui/<name> goes to UIHandlers[name], query and all. They are as public
	// as the files: the console reaches them on its own origin, through the
	// hub, which reads them as itself (the GitHub sign-in's start and
	// callback, which a browser navigates to with no credential). A name here
	// shadows a file of the same name.
	UIHandlers map[string]http.Handler
	// UIRoutes serve named dynamic objects of UIResource with explicit HTTP
	// method allowlists (subset of GET, HEAD, POST) and request body limits for
	// POST requests. A name here shadows a file of the same name and takes
	// precedence over UIHandlers if both name the same route.
	UIRoutes map[string]UIRoute
	// Reviewer asks kcp who a caller is and what they may do.
	Reviewer *Reviewer
	// Ready reports whether the add-on can serve; nil is always ready.
	Ready func() error
	// PathPrefix is where the add-on is mounted on its server, such as
	// /services/ai: kcp forwards to <EndpointSlice URL>/clusters/<cluster>,
	// and the EndpointSlice URL carries the prefix. Empty mounts it at the
	// root, which is how an add-on with a server of its own is reached.
	// Set, it starts with / and does not end with one.
	PathPrefix string
}

const (
	// UIResource is the workspace resource an add-on's micro-frontend is
	// served as: each object one file, named by the file's name.
	UIResource = "ui"
	// PublicRouteHeader is stamped by the hub's /public/ ingress proxy to mark
	// requests that may ONLY invoke declared dynamic UI routes and must never
	// fall back to serving static UI.Files.
	PublicRouteHeader = "X-Railgrid-Public-Route"
	// ClientIPHeader carries the hub-resolved end-user client IP over
	// kcp-vouched mTLS requests for per-route UIRoute rate limiting.
	ClientIPHeader = "X-Railgrid-Client-IP"
	// DefaultUIRouteMaxBodyBytes is the default POST body ceiling (1 MiB)
	// enforced on UIRoutes that accept POST when MaxBodyBytes is unset.
	DefaultUIRouteMaxBodyBytes int64 = 1 << 20
	// MaxUIRouteBodyBytes is the hard ceiling (4 MiB) enforced on UIRoutes
	// that accept POST.
	MaxUIRouteBodyBytes int64 = 4 << 20

	// RateLimitClassDefault, RateLimitClassStrict, and RateLimitClassWebhook
	// select per-route token-bucket profiles enforced on UIRoutes.
	RateLimitClassDefault = "default"
	RateLimitClassStrict  = "strict"
	RateLimitClassWebhook = "webhook"

	strictRouteInterval  = time.Second
	strictRouteBurst     = 5
	defaultRouteInterval = 200 * time.Millisecond
	defaultRouteBurst    = 30
	webhookRouteInterval = 50 * time.Millisecond
	webhookRouteBurst    = 100
)

// ValidPathSegment reports whether s is a single clean, non-traversal URL path
// segment suitable for naming a dynamic UI route or handler.
func ValidPathSegment(s string) bool {
	return s != "" && len(s) <= 253 && s != "." && s != ".." &&
		!strings.Contains(s, "/") &&
		path.Clean("/"+s) == "/"+s &&
		url.PathEscape(s) == s
}

// UIRoute configures a named dynamic object of UIResource served by a handler.
type UIRoute struct {
	// Handler serves requests to ui/<name>.
	Handler http.Handler
	// Methods lists the permitted HTTP methods (subset of GET, HEAD, POST).
	// Empty defaults to GET and HEAD.
	Methods []string
	// MaxBodyBytes caps the request body size via http.MaxBytesReader when
	// POST is permitted. Non-positive defaults to DefaultUIRouteMaxBodyBytes
	// (1 MiB); values above MaxUIRouteBodyBytes (4 MiB) are clamped.
	MaxBodyBytes int64
	// RateLimitClass records the route's rate-limit profile metadata.
	RateLimitClass string
}

// Workspaces is the virtual workspace kcp forwards an add-on's verbs and
// workspace resources to, at
//
//	/clusters/<cluster>/apis/<group>/<version>/<resource>/<name>/<verb>[/<tail>]
//	/clusters/<cluster>/apis/<group>/<version>/<resource>
//	/clusters/<cluster>/apis/<group>/<version>/<endpoint>[/<name>]
//	/clusters/<cluster>/apis/<group>/<version>/ui/<file>
//
// kcp forwards a virtual storage entry of an APIExport to
// <EndpointSlice URL>/clusters/<cluster>/..., so this is the whole path the
// add-on's server is reached at by kcp.
//
// The framework strips /clusters/<cluster>, keeps the cluster in the request's
// context, authenticates the caller in that workspace and authorizes the
// request (see Authorize) before h runs. h reads what it serves with
// RequestFrom and who asked with genericapirequest.UserFrom.
func Workspaces(name string, h http.Handler, opts WorkspacesOptions) rootapiserver.NamedVirtualWorkspace {
	resources, endpoints := map[string]bool{}, map[string]bool{}
	for _, r := range opts.Resources {
		resources[r] = true
	}
	for _, e := range opts.Endpoints {
		endpoints[e] = true
	}
	uiRoutes := make(map[string]compiledUIRoute, len(opts.UIHandlers)+len(opts.UIRoutes))
	for routeName, handlerFn := range opts.UIHandlers {
		if handlerFn == nil {
			continue
		}
		uiRoutes[routeName] = compileUIRoute(UIRoute{
			Handler: handlerFn,
			Methods: []string{http.MethodGet, http.MethodHead},
		}, false)
	}
	for routeName, route := range opts.UIRoutes {
		if route.Handler == nil {
			continue
		}
		uiRoutes[routeName] = compileUIRoute(route, true)
	}
	w := &workspaces{group: opts.Group, resources: resources, endpoints: endpoints, ui: opts.UI, uiRoutes: uiRoutes, reviewer: opts.Reviewer, prefix: opts.PathPrefix}
	ready := opts.Ready
	if ready == nil {
		ready = func() error { return nil }
	}
	return rootapiserver.NamedVirtualWorkspace{
		Name:     name,
		Patterns: []string{opts.PathPrefix + "/clusters/{" + framework.ClusterWildcard + "}"},
		VirtualWorkspace: &handler.VirtualWorkspace{
			RootPathResolver: framework.RootPathResolverFunc(w.resolveRootPath),
			Authorizer:       w,
			ReadyChecker:     framework.ReadyFunc(ready),
			HandlerFactory: func(genericapiserver.CompletedConfig) (http.Handler, error) {
				return w.serve(h), nil
			},
		},
	}
}

type workspaces struct {
	group     string
	resources map[string]bool
	endpoints map[string]bool
	ui        fs.FS
	uiRoutes  map[string]compiledUIRoute
	uiCache   sync.Map
	reviewer  *Reviewer
	prefix    string
}

type compiledUIRoute struct {
	handler        http.Handler
	allowGet       bool
	allowHead      bool
	allowPost      bool
	allowHeader    string
	maxBodyBytes   int64
	rateLimitClass string
	limiter        *ratelimit.IPRateLimiter
}

func rateLimitProfile(class string) (time.Duration, int) {
	switch class {
	case "", RateLimitClassDefault:
		return defaultRouteInterval, defaultRouteBurst
	case RateLimitClassStrict:
		return strictRouteInterval, strictRouteBurst
	case RateLimitClassWebhook:
		return webhookRouteInterval, webhookRouteBurst
	default:
		// Unknown class fails safe to the strictest profile.
		return strictRouteInterval, strictRouteBurst
	}
}

func uiRouteClientKey(r *http.Request) string {
	// Only trust X-Railgrid-Client-IP on kcp-vouched mTLS requests (which
	// carry a verified peer certificate and no bearer token; server.go rejects
	// unvouched requests without a bearer). Direct bearer callers cannot spoof
	// buckets via headers and are keyed on their peer address.
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 && BearerFrom(r.Context()) == "" {
		if raw := strings.TrimSpace(r.Header.Get(ClientIPHeader)); raw != "" {
			if addr, err := netip.ParseAddr(raw); err == nil {
				return addr.Unmap().String()
			}
		}
	}
	return ratelimit.ClientIP(r, nil)
}

func compileUIRoute(route UIRoute, enforceRateLimit bool) compiledUIRoute {
	compiled := compiledUIRoute{
		handler:        route.Handler,
		rateLimitClass: route.RateLimitClass,
	}
	if enforceRateLimit {
		interval, burst := rateLimitProfile(route.RateLimitClass)
		compiled.limiter = ratelimit.NewIPRateLimiter(interval, burst)
	}
	if len(route.Methods) == 0 {
		compiled.allowGet = true
		compiled.allowHead = true
	} else {
		for _, method := range route.Methods {
			switch method {
			case http.MethodGet:
				compiled.allowGet = true
			case http.MethodHead:
				compiled.allowHead = true
			case http.MethodPost:
				compiled.allowPost = true
			}
		}
	}
	allowed := make([]string, 0, 3)
	if compiled.allowGet {
		allowed = append(allowed, http.MethodGet)
	}
	if compiled.allowHead {
		allowed = append(allowed, http.MethodHead)
	}
	if compiled.allowPost {
		allowed = append(allowed, http.MethodPost)
		maxBody := route.MaxBodyBytes
		if maxBody <= 0 {
			maxBody = DefaultUIRouteMaxBodyBytes
		}
		if maxBody > MaxUIRouteBodyBytes {
			maxBody = MaxUIRouteBodyBytes
		}
		compiled.maxBodyBytes = maxBody
	}
	compiled.allowHeader = strings.Join(allowed, ", ")
	return compiled
}

func (r compiledUIRoute) allowsMethod(method string) bool {
	switch method {
	case http.MethodGet:
		return r.allowGet
	case http.MethodHead:
		return r.allowHead
	case http.MethodPost:
		return r.allowPost
	default:
		return false
	}
}

type cachedUIFile struct {
	modTime     time.Time
	size        int64
	etag        string
	contentType string
	gz          []byte
}

// servesUI reports whether the add-on has a micro-frontend to serve.
func (w *workspaces) servesUI() bool { return w.ui != nil || len(w.uiRoutes) > 0 }

// reviewerKey marks a request as one for Workspaces, and holds the Reviewer
// that authenticates it.
type reviewerKey struct{}

// IsWorkspacesRequest reports whether the request ctx belongs to was
// resolved to an add-on's Workspaces: one kcp forwards, whose caller is
// named by the X-Remote-* headers. A server that hosts add-ons next to
// virtual workspaces of its own authenticates and authorizes these, and only
// these, the way an add-on's own server does (see WithWorkspaces).
func IsWorkspacesRequest(ctx context.Context) bool {
	_, ok := ctx.Value(reviewerKey{}).(*Reviewer)
	return ok
}

var clusterIDPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// IsClusterID reports whether s can be a kcp logical cluster name. A
// workspace path (root:org:team) is not one.
func IsClusterID(s string) bool { return clusterIDPattern.MatchString(s) }

// resolveRootPath accepts /clusters/<cluster>/apis/<group>/... (or any
// /clusters/<cluster>/apis/... when Group is empty) and strips
// /clusters/<cluster>, so the request is a kube API request to the rest of
// the chain while letting multiple Workspaces with distinct API groups share
// one server. For all workspaces (/clusters/*) it accepts discovery of the
// group alone (resolveDiscovery).
func (w *workspaces) resolveRootPath(ctx context.Context, match framework.PathMatch) (bool, string, context.Context) {
	rest, ok := strings.CutPrefix(match.Path, w.prefix+"/clusters/")
	if !ok {
		return false, "", ctx
	}
	cluster, tail, ok := strings.Cut(rest, "/")
	if ok && cluster == allClusters {
		return w.resolveDiscovery(ctx, tail)
	}
	if !ok || !IsClusterID(cluster) {
		return false, "", ctx
	}
	if w.group != "" {
		if !strings.HasPrefix(tail, "apis/"+w.group+"/") {
			return false, "", ctx
		}
	} else if !strings.HasPrefix(tail, "apis/") {
		return false, "", ctx
	}
	ctx = genericapirequest.WithCluster(ctx, genericapirequest.Cluster{Name: logicalcluster.Name(cluster)})
	ctx = context.WithValue(ctx, reviewerKey{}, w.reviewer)
	return true, w.prefix + "/clusters/" + cluster, ctx
}

// Authorize decides whether the caller may make the request, by asking kcp
// in the request's workspace:
//
//   - a verb, {resource}/{verb} on a named object: the request's Kubernetes
//     verb on that subresource, and get on the object itself, since a verb is
//     a way to reach the object;
//   - a workspace resource: the request's Kubernetes verb on the resource;
//   - an endpoint, or one object of it: the request's Kubernetes verb on the
//     endpoint, by that name when there is one; a watch, and anything below
//     one of its objects, is not served;
//   - a file of the micro-frontend: get on that object of UIResource.
//
// Discovery for all workspaces (resolveDiscovery) is anyone's to read.
// Anything else is not the add-on's to serve and is refused.
func (w *workspaces) Authorize(ctx context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
	if _, ok := discoveryVersion(ctx); ok {
		if a.GetVerb() != "get" || a.IsResourceRequest() {
			return authorizer.DecisionDeny, "not served by this add-on", nil
		}
		return authorizer.DecisionAllow, "", nil
	}
	cluster := genericapirequest.ClusterFrom(ctx)
	who := a.GetUser()
	if cluster == nil || cluster.Name.Empty() || who == nil || !a.IsResourceRequest() || a.GetAPIGroup() != w.group {
		return authorizer.DecisionDeny, "not an API of this add-on", nil
	}
	var checks []authorizationv1.ResourceAttributes
	switch {
	case a.GetName() != "" && a.GetSubresource() != "" && !w.endpoints[a.GetResource()] && a.GetResource() != UIResource:
		checks = []authorizationv1.ResourceAttributes{
			{Group: a.GetAPIGroup(), Version: a.GetAPIVersion(), Resource: a.GetResource(), Subresource: a.GetSubresource(), Name: a.GetName(), Verb: a.GetVerb()},
			{Group: a.GetAPIGroup(), Version: a.GetAPIVersion(), Resource: a.GetResource(), Name: a.GetName(), Verb: "get"},
		}
	case a.GetName() == "" && a.GetSubresource() == "" && w.resources[a.GetResource()]:
		checks = []authorizationv1.ResourceAttributes{
			{Group: a.GetAPIGroup(), Version: a.GetAPIVersion(), Resource: a.GetResource(), Verb: a.GetVerb()},
		}
	case a.GetSubresource() == "" && w.endpoints[a.GetResource()] && a.GetVerb() != "watch":
		checks = []authorizationv1.ResourceAttributes{
			{Group: a.GetAPIGroup(), Version: a.GetAPIVersion(), Resource: a.GetResource(), Name: a.GetName(), Verb: a.GetVerb()},
		}
	case w.servesUI() && a.GetResource() == UIResource && a.GetName() != "" && a.GetSubresource() == "":
		switch a.GetVerb() {
		case "get":
			checks = []authorizationv1.ResourceAttributes{
				{Group: a.GetAPIGroup(), Version: a.GetAPIVersion(), Resource: UIResource, Name: a.GetName(), Verb: "get"},
			}
		case "create":
			if _, ok := w.uiRoutes[a.GetName()]; !ok {
				return authorizer.DecisionDeny, "not served by this add-on", nil
			}
			checks = []authorizationv1.ResourceAttributes{
				{Group: a.GetAPIGroup(), Version: a.GetAPIVersion(), Resource: UIResource, Name: a.GetName(), Verb: "create"},
			}
		default:
			return authorizer.DecisionDeny, "not served by this add-on", nil
		}
	default:
		return authorizer.DecisionDeny, "not served by this add-on", nil
	}
	if len(checks) == 1 {
		allowed, err := w.reviewer.Allowed(ctx, cluster.Name.String(), who, checks[0])
		if err != nil {
			return authorizer.DecisionNoOpinion, "", err
		}
		if !allowed {
			return authorizer.DecisionDeny, denyReason(who, checks[0]), nil
		}
		return authorizer.DecisionAllow, "", nil
	}

	type checkResult struct {
		allowed bool
		err     error
	}
	results := make([]checkResult, len(checks))
	var wg sync.WaitGroup
	wg.Add(len(checks))
	for i, attrs := range checks {
		go func(i int, attrs authorizationv1.ResourceAttributes) {
			defer wg.Done()
			allowed, err := w.reviewer.Allowed(ctx, cluster.Name.String(), who, attrs)
			results[i] = checkResult{allowed: allowed, err: err}
		}(i, attrs)
	}
	wg.Wait()
	for i, res := range results {
		if res.err != nil {
			return authorizer.DecisionNoOpinion, "", res.err
		}
		if !res.allowed {
			return authorizer.DecisionDeny, denyReason(who, checks[i]), nil
		}
	}
	return authorizer.DecisionAllow, "", nil
}

// denyReason formats the denial reason for a rejected SubjectAccessReview check.
func denyReason(who user.Info, attrs authorizationv1.ResourceAttributes) string {
	what := attrs.Resource
	if attrs.Subresource != "" {
		what += "/" + attrs.Subresource
	}
	return fmt.Sprintf("%s cannot %s %s %s", who.GetName(), attrs.Verb, what, attrs.Name)
}

// ConditionsAwareAuthorize returns Authorize's decision: this authorizer has
// no conditions.
func (w *workspaces) ConditionsAwareAuthorize(ctx context.Context, a authorizer.Attributes) authorizer.ConditionsAwareDecision {
	return authorizer.ConditionsAwareDecisionFromParts(w.Authorize(ctx, a))
}

// EvaluateConditions fails closed: this authorizer has no conditions.
func (w *workspaces) EvaluateConditions(context.Context, authorizer.ConditionsAwareDecision, authorizer.ConditionsData) (authorizer.Decision, string, error) {
	return authorizer.DecisionDeny, "", authorizer.ErrorConditionEvaluationNotSupported
}

// Request is what a request to Workspaces addresses.
type Request struct {
	// Cluster is the kcp logical cluster of the workspace.
	Cluster  string
	Group    string
	Version  string
	Resource string
	// Name is the object a verb is on, or the object of an endpoint a
	// request names; empty for a workspace resource and an endpoint's
	// collection.
	Name string
	// Verb is the add-on's verb (the subresource); empty for a workspace
	// resource.
	Verb string
	// Tail is what follows the verb, without a leading slash.
	Tail string
	// KubeVerb is the request's Kubernetes verb, as RBAC grants it.
	KubeVerb string
}

// IsResource reports whether the request addresses a workspace resource
// rather than a verb on one object.
func (r Request) IsResource() bool { return r.Name == "" && r.Verb == "" }

type requestKey struct{}

// RequestFrom is the Request a handler of Workspaces serves.
func RequestFrom(ctx context.Context) (Request, bool) {
	r, ok := ctx.Value(requestKey{}).(Request)
	return r, ok
}

// WithRequest puts a Request into ctx, for tests of a handler of Workspaces.
func WithRequest(ctx context.Context, r Request) context.Context {
	return context.WithValue(ctx, requestKey{}, r)
}

// CallerFrom is who made the request, as the chain authenticated them.
func CallerFrom(ctx context.Context) (user.Info, bool) {
	return genericapirequest.UserFrom(ctx)
}

// WithCaller puts a verified caller user.Info into ctx, for tests of a handler
// of Workspaces.
func WithCaller(ctx context.Context, who user.Info) context.Context {
	return genericapirequest.WithUser(ctx, who)
}

// serve turns the chain's view of the request into a Request for h. The path
// is the one the caller sent: a segment that is empty, "." or "..", or that
// arrived percent-encoded, is refused rather than reinterpreted.
func (w *workspaces) serve(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if version, ok := discoveryVersion(r.Context()); ok {
			w.serveDiscovery(rw, version)
			return
		}
		info, ok := genericapirequest.RequestInfoFrom(r.Context())
		cluster := genericapirequest.ClusterFrom(r.Context())
		if !ok || cluster == nil || !info.IsResourceRequest || r.URL.RawPath != "" {
			http.Error(rw, "not a request of this add-on", http.StatusBadRequest)
			return
		}
		for _, part := range info.Parts {
			if !validSegment(part) {
				http.Error(rw, "not a request of this add-on", http.StatusBadRequest)
				return
			}
		}
		req := Request{
			Cluster: cluster.Name.String(), Group: info.APIGroup, Version: info.APIVersion,
			Resource: info.Resource, Name: info.Name, Verb: info.Subresource, KubeVerb: info.Verb,
		}
		if len(info.Parts) > 3 {
			req.Tail = strings.Join(info.Parts[3:], "/")
		}
		if w.servesUI() && info.Namespace == "" && req.Group == w.group && req.Resource == UIResource && req.Name != "" && req.Verb == "" {
			if route, ok := w.uiRoutes[req.Name]; ok {
				if !route.allowsMethod(r.Method) {
					if route.allowHeader != "" {
						rw.Header().Set("Allow", route.allowHeader)
					}
					http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				if route.limiter != nil && !route.limiter.Allow(uiRouteClientKey(r)) {
					rw.Header().Set("Cache-Control", "no-store")
					rw.Header().Set("X-Robots-Tag", "noindex, nofollow")
					rw.Header().Set("Retry-After", "1")
					http.Error(rw, "too many requests", http.StatusTooManyRequests)
					return
				}
				reqWithCtx := r.WithContext(WithRequest(r.Context(), req))
				if r.Method == http.MethodPost {
					if r.ContentLength > route.maxBodyBytes {
						http.Error(rw, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
						return
					}
					if reqWithCtx.Body != nil {
						reqWithCtx.Body = http.MaxBytesReader(rw, reqWithCtx.Body, route.maxBodyBytes)
					}
				}
				route.handler.ServeHTTP(rw, reqWithCtx)
				return
			}
			// Requests originating from /public/ must ONLY invoke declared
			// dynamic routes and never fall back to static UI.Files.
			if strings.EqualFold(strings.TrimSpace(r.Header.Get(PublicRouteHeader)), "true") {
				http.NotFound(rw, r)
				return
			}
			if w.ui == nil {
				http.NotFound(rw, r)
				return
			}
			w.serveFile(rw, r, req.Name)
			return
		}
		// An endpoint's object is a name without a verb; anywhere else a name
		// comes with the verb on it.
		endpoint := w.endpoints[req.Resource] && req.Verb == "" && req.Tail == ""
		if info.Namespace != "" || req.Group != w.group || (!endpoint && (req.Name == "") != (req.Verb == "")) {
			http.NotFound(rw, r)
			return
		}
		h.ServeHTTP(rw, r.WithContext(WithRequest(r.Context(), req)))
	})
}

// serveFile serves the file name at the root of w.ui: the same for every
// caller, so it may be cached anywhere, but revalidated each time since a
// rebuilt bundle keeps its name.
func (w *workspaces) serveFile(rw http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		rw.Header().Set("Allow", "GET, HEAD")
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	info, err := fs.Stat(w.ui, name)
	if err != nil || info.IsDir() {
		http.NotFound(rw, r)
		return
	}
	var entry cachedUIFile
	var raw []byte
	if cached, ok := w.uiCache.Load(name); ok {
		c := cached.(cachedUIFile)
		if c.size == info.Size() && c.modTime.Equal(info.ModTime()) {
			entry = c
		}
	}
	if entry.etag == "" {
		raw, err = fs.ReadFile(w.ui, name)
		if err != nil {
			http.NotFound(rw, r)
			return
		}
		sum := sha256.Sum256(raw)
		contentType := uiassets.ContentType(name)
		if contentType == "" {
			contentType = http.DetectContentType(raw)
		}
		var gz []byte
		if uiassets.IsCompressible(name) {
			gz = uiassets.GzipBytes(raw, uiassets.MinGzipBytes)
		}
		entry = cachedUIFile{
			modTime:     info.ModTime(),
			size:        info.Size(),
			etag:        fmt.Sprintf("W/%q", hex.EncodeToString(sum[:16])),
			contentType: contentType,
			gz:          gz,
		}
		w.uiCache.Store(name, entry)
	}
	rw.Header().Set("Cache-Control", "no-cache")
	rw.Header().Set("ETag", entry.etag)
	rw.Header().Set("Vary", "Accept-Encoding")
	if entry.contentType != "" {
		rw.Header().Set("Content-Type", entry.contentType)
	}
	if len(entry.gz) > 0 && r.Method == http.MethodGet && r.Header.Get("Range") == "" && uiassets.AcceptsGzip(r) {
		rw.Header().Set("Content-Encoding", "gzip")
		http.ServeContent(rw, r, name, entry.modTime, bytes.NewReader(entry.gz))
		return
	}
	if raw == nil {
		raw, err = fs.ReadFile(w.ui, name)
		if err != nil {
			http.NotFound(rw, r)
			return
		}
	}
	http.ServeContent(rw, r, name, entry.modTime, bytes.NewReader(raw))
}

func validSegment(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 253 {
		return false
	}
	return url.PathEscape(s) == s
}

// Path is the path of a verb, or with no Name and Verb of a workspace
// resource, or with a Name and no Verb of one object of an endpoint, relative
// to kcp: what a caller sends, and what kcp forwards.
func Path(r Request) (string, error) {
	if !IsClusterID(r.Cluster) || !validSegment(r.Group) || !validSegment(r.Version) || !validSegment(r.Resource) {
		return "", fmt.Errorf("invalid request %+v", r)
	}
	base := strings.Join([]string{"", "clusters", r.Cluster, "apis", r.Group, r.Version, r.Resource}, "/")
	if r.Verb == "" {
		if r.Tail != "" || (r.Name != "" && !validSegment(r.Name)) {
			return "", fmt.Errorf("invalid request %+v", r)
		}
		if r.Name != "" {
			return base + "/" + r.Name, nil
		}
		return base, nil
	}
	if !validSegment(r.Name) || !validSegment(r.Verb) {
		return "", fmt.Errorf("invalid request %+v", r)
	}
	path := base + "/" + r.Name + "/" + r.Verb
	if r.Tail != "" {
		for _, segment := range strings.Split(r.Tail, "/") {
			if !validSegment(segment) {
				return "", fmt.Errorf("invalid request %+v", r)
			}
		}
		path += "/" + r.Tail
	}
	return path, nil
}
