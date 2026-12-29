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

package hub

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	openapinamer "k8s.io/apiserver/pkg/endpoints/openapi"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/openapi"

	frameworkoptions "github.com/kcp-dev/virtual-workspace-framework/pkg/options"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apiserver/pkg/apis/apiserver"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/authenticatorfactory"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/endpoints/responsewriter"
	genericapiserver "k8s.io/apiserver/pkg/server"
	"k8s.io/apiserver/pkg/server/dynamiccertificates"
	genericfilters "k8s.io/apiserver/pkg/server/filters"
	genericoptions "k8s.io/apiserver/pkg/server/options"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/metering"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/authentication"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/mcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

// requestTimeout bounds one request. It is above the Kubernetes default of a
// minute because creating an organization and the first login wait for the
// bootstrap controller.
const requestTimeout = 2 * time.Minute

// runRootAPIServer serves the virtual workspaces from a kcp virtual-workspace
// root API server on Options.ListenAddr until ctx ends. kcpConfig is used to
// ask kcp who a caller is. kcp forwards every /services path here; the
// console is not one of them, it is the hub's own public listener
// (webserver.go).
func (s *Server) runRootAPIServer(ctx context.Context, kcpConfig *rest.Config, userClient tenancyclient.TenantsV1alpha1Interface, virtualWorkspaces []rootapiserver.NamedVirtualWorkspace, hosted hostedAddons) error {
	scheme := runtime.NewScheme()
	metav1.AddToGroupVersion(scheme, schema.GroupVersion{Group: "", Version: "v1"})
	recommended := genericapiserver.NewRecommendedConfig(serializer.NewCodecFactory(scheme))
	recommended.RequestTimeout = requestTimeout
	// The console, on Options.ExternalURL, calls these across origins.
	// kcp-operator's front proxy answers its preflights and marks the
	// responses itself, for every path it forwards, and a second set of the
	// same headers from here would be refused by the browser; embedded kcp's
	// built-in proxy does not, so with embedded kcp this server does.
	if s.opts.EmbeddedKCP {
		consoleOrigin, err := originOf(s.opts.ExternalURL)
		if err != nil {
			return fmt.Errorf("--external-url: %w", err)
		}
		recommended.CorsAllowedOriginList = []string{"^" + regexp.QuoteMeta(consoleOrigin) + "$"}
	}

	// An API server will not install a resource group without OpenAPI models
	// for its kinds. The resource-style virtual workspaces inherit this.
	if err := tenancyv1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	if err := extensionsv1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	namer := openapinamer.NewDefinitionNamer(scheme)
	recommended.OpenAPIConfig = genericapiserver.DefaultOpenAPIConfig(openapi.GetOpenAPIDefinitions, namer)
	recommended.OpenAPIConfig.Info.Title = "Railgrid"
	recommended.OpenAPIV3Config = genericapiserver.DefaultOpenAPIV3Config(openapi.GetOpenAPIDefinitions, namer)
	recommended.OpenAPIV3Config.Info.Title = "Railgrid"

	serving, err := s.secureServingOptions()
	if err != nil {
		return err
	}
	if err := serving.ApplyTo(&recommended.SecureServing, &recommended.LoopbackClientConfig); err != nil {
		return fmt.Errorf("configuring serving: %w", err)
	}
	if len(hosted.prefixes) > 0 {
		// kcp's client certificate is how a hosted add-on knows a request
		// came from kcp. Asked for, not required: the hub's own callers
		// present none, and the authenticator decides what one is worth.
		clientCA, err := dynamiccertificates.NewDynamicCAContentFromFile("kcp-addon-client", s.opts.AddonKCPClientCAFile)
		if err != nil {
			return fmt.Errorf("--addon-kcp-client-ca-file: %w", err)
		}
		recommended.SecureServing.ClientCA = clientCA
	}

	own, err := requestAuthenticator(kcpConfig, userClient)
	if err != nil {
		return err
	}
	// A hosted add-on's request is authenticated as on the add-on's own
	// server, by kcp's certificate and the caller kcp names; the hub's own
	// as before. Which is which is decided by the path alone, before this.
	recommended.Authentication.Authenticator, err = virtualworkspace.HostedAuthentication(own, s.opts.AddonKCPClientCAFile, nil)
	if err != nil {
		return err
	}
	// An add-on's verbs bound themselves: a tunnel, a stream or a tool call
	// lasts as long as it needs, as on the add-on's own server.
	recommended.LongRunningFunc = func(r *http.Request, info *genericapirequest.RequestInfo) bool {
		return hosted.servesHostedAddon(r) || longRunning(r, info)
	}
	recommended.ReadyzChecks = append(recommended.ReadyzChecks, hosted.readyChecks...)

	config, err := rootapiserver.NewConfig(recommended)
	if err != nil {
		return err
	}
	registered := func() []rootapiserver.NamedVirtualWorkspace { return config.Extra.VirtualWorkspaces }
	if err := frameworkoptions.NewAuthorization().ApplyTo(&recommended.Config, registered); err != nil {
		return err
	}
	// kcp passes Impersonate-* headers through to the hub, and the virtual
	// workspaces' authorizers would grant them to anyone they serve.
	recommended.Authorization.Authorizer = virtualworkspace.RefuseImpersonation(recommended.Authorization.Authorizer)
	// A hosted add-on's caller arrives with the groups kcp names, so no
	// group (system:masters included) gets through without the add-on
	// asking kcp, as on its own server.
	recommended.Authorization.Authorizer = virtualworkspace.HostedAuthorization(recommended.Authorization.Authorizer, registered)
	if err := frameworkoptions.NewAdmission().ApplyTo(&recommended.Config, registered); err != nil {
		return err
	}
	config.Extra.VirtualWorkspaces = virtualWorkspaces

	server, err := rootapiserver.NewServer(config.Complete(), genericapiserver.NewEmptyDelegate())
	if err != nil {
		return fmt.Errorf("creating the virtual workspace root API server: %w", err)
	}
	// The MCP virtual workspace hands the caller's bearer on to kcp, and app
	// access reviews it itself; the chain's authentication filter would have
	// removed it.
	// The payment provider's webhook is relayed to metering, which verifies
	// the provider's signature: there is no caller for kcp to authenticate.
	server.GenericAPIServer.Handler.FullHandlerChain = metering.WithWebhook(s.billing,
		withoutAnonymousHTTP2Close(telemetry.WithRequest(s.clientIP, mcp.WithBearer(authentication.WithBearer(
			hosted.withoutOrigin(server.GenericAPIServer.Handler.FullHandlerChain))))))
	return server.GenericAPIServer.PrepareRun().RunWithContext(ctx)
}

// watchRequests is the stock check: a watch is long-running.
var watchRequests = genericfilters.BasicLongRunningRequestCheck(sets.NewString("watch"), sets.NewString())

// longRunning decides which requests requestTimeout does not bound, route by
// route: a watch, and a workspace's MCP endpoint, whose tool calls stream
// their answer for as long as the add-on serving them takes and whose GET a
// client holds open for notifications. Everything else under /services keeps
// the deadline.
func longRunning(r *http.Request, info *genericapirequest.RequestInfo) bool {
	return watchRequests(r, info) || mcp.IsEndpoint(r.URL.Path)
}

// secureServingOptions turns Options.ListenAddr and the serving certificate
// flags into the root API server's listener. Without a certificate it serves
// a self-signed one kept under the data directory: kcp's built-in proxy does
// not verify its backends, and a front-proxy deployment configures a real one.
func (s *Server) secureServingOptions() (*genericoptions.SecureServingOptionsWithLoopback, error) {
	host, portText, err := net.SplitHostPort(s.opts.ListenAddr)
	if err != nil {
		return nil, fmt.Errorf("--listen-addr %q: %w", s.opts.ListenAddr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, fmt.Errorf("--listen-addr %q: %w", s.opts.ListenAddr, err)
	}
	serving := genericoptions.NewSecureServingOptions().WithLoopback()
	serving.BindPort = port
	if host != "" {
		serving.BindAddress = net.ParseIP(host)
		if serving.BindAddress == nil {
			return nil, fmt.Errorf("--listen-addr %q: host must be an IP address", s.opts.ListenAddr)
		}
	}
	if err := s.configureServingCert(serving.SecureServingOptions); err != nil {
		return nil, err
	}
	return serving, nil
}

// isAnonymousVirtualWorkspacePath reports whether path targets a virtual
// workspace that does not authenticate callers with kcp TokenReviews here:
// the sign-in, which people reach before they have a credential, and the
// MCP endpoints, which relay the caller's bearer. kcp's front proxy forwards
// every hub path without authenticating the caller (its
// --unauthenticated-paths), these and the ones requestAuthenticator checks
// alike: authenticated there, a request would arrive without the bearer.
func isAnonymousVirtualWorkspacePath(path string) bool {
	return builder.HasPathPrefix(path, authentication.PathPrefix) ||
		builder.HasPathPrefix(path, mcp.PathPrefix) ||
		path == telemetry.PathPublic
}

type stripConnectionCloseWriter struct {
	http.ResponseWriter
}

func (w *stripConnectionCloseWriter) strip() {
	if w.Header().Get("Connection") == "close" {
		w.Header().Del("Connection")
	}
}

func (w *stripConnectionCloseWriter) WriteHeader(statusCode int) {
	w.strip()
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *stripConnectionCloseWriter) Write(p []byte) (int, error) {
	w.strip()
	return w.ResponseWriter.Write(p)
}

func (w *stripConnectionCloseWriter) Flush() {
	w.strip()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *stripConnectionCloseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// withoutAnonymousHTTP2Close clears the "Connection: close" header that
// apiserver's UnauthenticatedHTTP2DOSMitigation filter adds for anonymous
// HTTP/2 requests on the virtual workspaces that are intentionally
// unauthenticated at the kcp token layer (portal, authentication, mcp).
// Leaving it set makes x/net/http2 emit GOAWAY (LastStreamID=1) on every
// request from kcp's proxy to this internal root API server, causing 502s
// when concurrent browser requests share the connection.
func withoutAnonymousHTTP2Close(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || !isAnonymousVirtualWorkspacePath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		sw := &stripConnectionCloseWriter{ResponseWriter: w}
		next.ServeHTTP(responsewriter.WrapForHTTP1Or2(sw), r)
		sw.strip()
	})
}

// requestAuthenticator identifies callers by asking kcp: a bearer token is
// checked with a TokenReview, so the hub accepts exactly the credentials kcp
// does and holds none of its own. A request without a credential is anonymous.
// The bearer has to reach the hub: embedded kcp's proxy forwards the hub's
// paths as they came, and a front proxy must be told not to authenticate
// them (--unauthenticated-paths), since an API server's authentication
// filter deletes the Authorization header once it has decided who the
// caller is.
//
// The authentication virtual workspace is for people who have no credential
// yet, so a token sent to it is not checked at all. That keeps
// the static-token login behind its own rate limiter instead of turning every
// guess into a TokenReview. The MCP virtual workspace relays the caller's
// bearer to kcp on every request and acts on kcp's answer, so a token sent to
// it is not checked here either: kcp checks it, in the workspace it is for,
// which is also what lets a workspace ServiceAccount's token work there.
func requestAuthenticator(kcpConfig *rest.Config, users tenancyclient.TenantsV1alpha1Interface) (authenticator.Request, error) {
	client, err := kubernetes.NewForConfig(kcpConfig)
	if err != nil {
		return nil, fmt.Errorf("creating the kcp token review client: %w", err)
	}
	delegating, _, err := authenticatorfactory.DelegatingAuthenticatorConfig{
		Anonymous:                &apiserver.AnonymousAuthConfig{Enabled: true},
		TokenAccessReviewClient:  client.AuthenticationV1(),
		TokenAccessReviewTimeout: 10 * time.Second,
		WebhookRetryBackoff:      genericoptions.DefaultAuthWebhookRetryBackoff(),
		CacheTTL:                 10 * time.Second,
	}.New()
	if err != nil {
		return nil, fmt.Errorf("creating the request authenticator: %w", err)
	}
	enriched := enrichAuthenticatedUser(delegating, users)
	anonymous := &authenticator.Response{User: &user.DefaultInfo{Name: user.Anonymous, Groups: []string{user.AllUnauthenticated}}}
	return authenticator.RequestFunc(func(r *http.Request) (*authenticator.Response, bool, error) {
		if isAnonymousVirtualWorkspacePath(r.URL.Path) {
			return anonymous, true, nil
		}
		return enriched.AuthenticateRequest(r)
	}), nil
}

// userEnrichCacheTTL matches delegatingauthenticator's CacheTTL so canonical
// identity enrichment adds no per-request kcp API amplification on warm tokens.
const (
	userEnrichCacheTTL  = 10 * time.Second
	userEnrichCacheSize = 4096
)

// enrichAuthenticatedUser wraps a verified authenticator (TokenReview) and
// attaches canonical Railgrid identity extras (railgrid.ai/user-id,
// railgrid.ai/email, railgrid.ai/display-name, and railgrid.ai/workspace-role
// when a workspace scope is resolved on the request) from the authoritative
// User and UserMembershipIndex records, cached for userEnrichCacheTTL in a
// bounded LRU cache. It wraps the result in *resource.AuthenticatedUser so
// resource.Begin reuses the resolved identity without repeating live kcp RPCs.
//
// It never reads or trusts client HTTP headers, never fabricates extras for
// anonymous callers or ServiceAccounts, and fails safely (leaving the verified
// TokenReview user intact) if an account lookup misses or errors.
func enrichAuthenticatedUser(base authenticator.Request, users tenancyclient.TenantsV1alpha1Interface) authenticator.Request {
	return enrichAuthenticatedUserWithTTL(base, users, userEnrichCacheTTL)
}

func enrichAuthenticatedUserWithTTL(base authenticator.Request, users tenancyclient.TenantsV1alpha1Interface, ttl time.Duration) authenticator.Request {
	if users == nil {
		return base
	}
	userCache := utilcache.NewLRUExpireCache(userEnrichCacheSize)
	indexCache := utilcache.NewLRUExpireCache(userEnrichCacheSize)

	lookupUser := func(ctx context.Context, rbacIdentity string) (*tenancyv1alpha1.User, bool) {
		key := strings.ToLower(rbacIdentity)
		if ttl > 0 {
			if cached, ok := userCache.Get(key); ok {
				return cached.(*tenancyv1alpha1.User).DeepCopy(), true
			}
		}
		found, err := identity.FindUserByRBACIdentity(ctx, users, rbacIdentity)
		if err != nil || found == nil || found.DeletionTimestamp != nil {
			return nil, false
		}
		if ttl > 0 {
			userCache.Add(key, found.DeepCopy(), ttl)
		}
		return found, true
	}

	lookupIndex := func(ctx context.Context, userName string) ([]tenancyv1alpha1.MembershipIndexEntry, bool) {
		if ttl > 0 {
			if cached, ok := indexCache.Get(userName); ok {
				return slices.Clone(cached.([]tenancyv1alpha1.MembershipIndexEntry)), true
			}
		}
		idx, err := users.UserMembershipIndices().Get(ctx, userName, metav1.GetOptions{})
		var entries []tenancyv1alpha1.MembershipIndexEntry
		switch {
		case err == nil:
			entries = slices.Clone(idx.Spec.Entries)
		case apierrors.IsNotFound(err):
			entries = nil
		default:
			return nil, false
		}
		if ttl > 0 {
			indexCache.Add(userName, slices.Clone(entries), ttl)
		}
		return entries, true
	}

	return authenticator.RequestFunc(func(r *http.Request) (*authenticator.Response, bool, error) {
		resp, ok, err := base.AuthenticateRequest(r)
		if err != nil || !ok || resp == nil || resp.User == nil {
			return resp, ok, err
		}
		who := resp.User
		if who.GetName() == "" || who.GetName() == user.Anonymous || virtualworkspace.IsServiceAccount(who) {
			return resp, true, nil
		}
		ctx := r.Context()
		found, ok := lookupUser(ctx, who.GetName())
		if !ok {
			return resp, true, nil
		}
		var (
			wsRole  string
			rows    []tenancyv1alpha1.MembershipIndexEntry
			hasRows bool
		)
		if scope := resource.ScopeFrom(ctx); scope.Org != "" && scope.Workspace != "" {
			if entries, ok := lookupIndex(ctx, found.Name); ok {
				rows = entries
				hasRows = true
				wsRole = (&resource.Request{Rows: entries}).WorkspaceRole(scope.Org, scope.Workspace)
			}
		}
		out := *resp
		enriched := authentication.EnrichUserInfo(who, found, wsRole)
		if wrapped := resource.NewAuthenticatedUser(enriched, found, rows, hasRows); wrapped != nil {
			out.User = wrapped
		} else {
			out.User = enriched
		}
		return &out, true, nil
	})
}
