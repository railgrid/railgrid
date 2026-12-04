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

// Package hub implements the railgrid hub server.
package hub

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	oidc "github.com/coreos/go-oidc"
	"github.com/gorilla/mux"
	"github.com/railgrid/provider-sdk/apiexportprovider"
	"github.com/railgrid/provider-sdk/metrics"
	"github.com/railgrid/provider-sdk/providerrelay"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	authorizationv1client "k8s.io/client-go/kubernetes/typed/authorization/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/apiurl"
	"github.com/railgrid/railgrid/pkg/browsersession"
	railgridclient "github.com/railgrid/railgrid/pkg/client"
	"github.com/railgrid/railgrid/pkg/hub/actionproof"
	"github.com/railgrid/railgrid/pkg/hub/admin"
	"github.com/railgrid/railgrid/pkg/hub/appauth"
	"github.com/railgrid/railgrid/pkg/hub/bootstrap"
	"github.com/railgrid/railgrid/pkg/hub/controllers/mcpserver"
	"github.com/railgrid/railgrid/pkg/hub/controllers/membershipindex"
	"github.com/railgrid/railgrid/pkg/hub/controllers/organization"
	"github.com/railgrid/railgrid/pkg/hub/controllers/softdelete"
	"github.com/railgrid/railgrid/pkg/hub/hubaccess"
	"github.com/railgrid/railgrid/pkg/hub/identity"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
	"github.com/railgrid/railgrid/pkg/hub/mcpaggregate"
	"github.com/railgrid/railgrid/pkg/hub/metering"
	"github.com/railgrid/railgrid/pkg/hub/providerclaims"
	"github.com/railgrid/railgrid/pkg/hub/providerinstall"
	"github.com/railgrid/railgrid/pkg/hub/providers"
	"github.com/railgrid/railgrid/pkg/hub/quota"
	"github.com/railgrid/railgrid/pkg/hub/restapi"
	"github.com/railgrid/railgrid/pkg/hub/serviceaccounts"
	"github.com/railgrid/railgrid/pkg/hub/sharedstore"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
	"github.com/railgrid/railgrid/pkg/hub/tenant"
	"github.com/railgrid/railgrid/pkg/hub/workloadidentity"
	"github.com/railgrid/railgrid/pkg/hub/workspaceseeds"
	"github.com/railgrid/railgrid/pkg/kcppaths"
	"github.com/railgrid/railgrid/pkg/server/auth"
	"github.com/railgrid/railgrid/pkg/server/proxy"
	pkgversion "github.com/railgrid/railgrid/pkg/version"

	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
)

const (
	// controllerLeaseName is the Lease every hub replica campaigns for before
	// running the singleton (write-side) controllers. One lease covers all of
	// them: they are started and stopped as a unit, so splitting the lock per
	// manager would only add failure modes.
	controllerLeaseName = "railgrid-hub-controllers"

	// sharedStoreGCInterval is how often the leader reclaims expired session
	// and authorization-code records. Readers already refuse expired entries,
	// so this cadence only affects storage, never correctness.
	sharedStoreGCInterval = 10 * time.Minute

	// mcpVerifyBurst is how many uncached aggregate-MCP bearer verifications
	// one client address may start before the bucket (refilled one per second)
	// throttles it. Verified bearers are cached and never counted, and
	// providers such as app-studio call the aggregate for many users from one
	// pod address, so this is deliberately looser than token-login.
	mcpVerifyBurst = 60
)

// Server is the railgrid hub server orchestrator.
type Server struct {
	opts *Options
}

// NewServer creates a new hub server.
func NewServer(opts *Options) (*Server, error) {
	if opts == nil {
		return nil, fmt.Errorf("options must not be nil")
	}
	return &Server{opts: opts}, nil
}

// Run starts the hub server and blocks until the context is cancelled.
func (s *Server) Run(ctx context.Context) error {
	logger := klog.FromContext(ctx)
	logger.Info("Starting railgrid hub server",
		"listenAddr", s.opts.ListenAddr,
		"embeddedKCP", s.opts.EmbeddedKCP,
	)
	// Prometheus metrics for every manager in this process, on their own
	// cluster-internal listener (never the serving port).
	go metrics.Serve(ctx, s.opts.MetricsListenAddr)
	delegationMode, err := providers.ParseDelegationMode(s.opts.ProviderDelegatedTokens)
	if err != nil {
		return err
	}
	// Reverse proxies whose X-Forwarded-For the pre-auth rate limiters may
	// believe. Empty means every request is keyed on its connection peer; a
	// hub behind a proxy then throttles all clients as one address, which is
	// the safe way to be misconfigured (see proxy.ClientIP).
	trustedProxies, err := proxy.ParseTrustedProxyCIDRs(s.opts.TrustedProxyCIDRs)
	if err != nil {
		return fmt.Errorf("--trusted-proxy-cidrs: %w", err)
	}
	// Telemetry (docs/telemetry.md). A released hub reports anonymously to
	// the built-in destination unless --telemetry=false; --telemetry-url
	// sends the portal's events to the operator's own backend instead. A
	// development build has no built-in destination at all.
	telemetryConfig := telemetry.Config{
		Disabled:               !s.opts.Telemetry,
		InstanceReportDisabled: !s.opts.TelemetryInstanceReport,
		URL:                    s.opts.TelemetryURL,
		WebsiteID:              s.opts.TelemetryWebsiteID,
		Version:                pkgversion.Version,
	}
	if err := telemetryConfig.Validate(); err != nil {
		return err
	}
	if u, err := url.Parse(s.opts.HubExternalURL); err == nil {
		telemetryConfig.Hostname = u.Hostname()
	}
	consoleTelemetry, consoleTelemetryOn := telemetryConfig.Console()
	instanceTelemetry, instanceTelemetryOn := telemetryConfig.Instances()
	// The built-in destination identifies the installation by a hash of a
	// kcp UID, resolved after bootstrap. Without it (a hub with no kcp, or
	// a failed lookup) nothing is sent there.
	var telemetryInstanceID string
	if consoleTelemetry.Anonymous {
		consoleTelemetryOn = false
	}
	builtinTelemetry := consoleTelemetry.Anonymous || instanceTelemetryOn
	instanceTelemetryOn = false
	if len(trustedProxies) > 0 {
		logger.Info("Trusting X-Forwarded-For from proxies", "cidrs", trustedProxies)
	} else {
		logger.Info("No --trusted-proxy-cidrs configured; rate limits key on the connection peer and ignore proxy headers")
	}

	var kcpConfig *rest.Config
	var bootstrapper *kcp.Bootstrapper
	var providerInstaller *providerinstall.Installer
	// workspaceNotifier, set when metering is configured, records the hub's
	// own child workspace creates and deletes on the Organization for the
	// (leader-only) metering organization reconciler to pick up.
	var workspaceNotifier *metering.WorkspaceNotifier
	var embeddedKCP *kcp.EmbeddedKCP
	providerRelayDelegate := &delegatingHandler{}
	var providerRelayErrCh <-chan error
	// meteringDiscovery is set once kcp is up and --metering-workspace is
	// configured; the admin proxy and the organization reconciler share it.
	var meteringDiscovery *metering.Discovery
	// meteringStore is the kcp-admin client into the metering workspace, set
	// with discovery; nil when metering is not configured.
	var meteringStore dynamic.Interface

	// kcpErrCh receives errors from the embedded kcp server goroutine.
	kcpErrCh := make(chan error, 1)

	// Start embedded kcp if enabled.
	if s.opts.EmbeddedKCP {
		kcpRootDir := s.opts.KCPRootDir
		if kcpRootDir == "" {
			kcpRootDir = filepath.Join(s.opts.DataDir, "kcp")
		}

		batteries := []string{"admin", "user"}
		if s.opts.KCPBatteriesInclude != "" {
			batteries = strings.Split(s.opts.KCPBatteriesInclude, ",")
		}

		// NOTE: do not default ShardVirtualWorkspaceURL to HubExternalURL, however
		// tempting the "one public address" story is. Shard.spec.virtualWorkspaceURL
		// is a SINGLE global value feeding every APIExportEndpointSlice, and the
		// hub's own multicluster managers are consumers of it — they dial those
		// endpoints in-process with kcp's CA and kcp's admin token. Pointing them
		// at the hub makes them fail the TLS handshake against the hub's own
		// serving cert ("remote error: tls: unknown certificate"), which silently
		// freezes the provider registry: the catalog informer never syncs, so the
		// portal keeps serving whatever recipe it last saw.
		//
		// Making the relay reachable therefore needs a way to keep the hub's own
		// controllers on a kcp-direct URL, which this field cannot express.
		// See docs/byo-providers.md.
		embeddedKCP = kcp.NewEmbeddedKCP(kcp.EmbeddedKCPOptions{
			ProviderRelayTransport: func(next http.RoundTripper) http.RoundTripper {
				return providers.EmbeddedRelayTransport(next, providerRelayDelegate)
			},
			RootDir:                  kcpRootDir,
			SecurePort:               s.opts.KCPSecurePort,
			EtcdClientPort:           s.opts.KCPEtcdClientPort,
			EtcdPeerPort:             s.opts.KCPEtcdPeerPort,
			BindAddress:              s.opts.KCPBindAddress,
			BatteriesInclude:         batteries,
			TLSCertFile:              s.opts.KCPTLSCertFile,
			TLSKeyFile:               s.opts.KCPTLSKeyFile,
			ShardExternalURL:         s.opts.KCPShardExternalURL,
			ShardVirtualWorkspaceURL: s.opts.KCPShardVirtualWorkspaceURL,
			StaticAuthTokens:         s.opts.StaticAuthTokens,
			// Wire OIDC into kcp so it can authenticate user tokens forwarded
			// by the proxy natively. The default username mapping (sub →
			// "railgrid:<sub>") matches User.Spec.RBACIdentity issued by the auth
			// handler, so existing workspace RBAC bindings keep working.
			OIDCIssuerURL: s.opts.IDPIssuerURL,
			OIDCClientID:  s.opts.IDPClientID,
			OIDCCAFile:    s.opts.IDPCAFile,

			AdmissionConfigFile:    s.opts.KCPAdmissionConfigFile,
			AuditPolicyFile:        s.opts.KCPAuditPolicyFile,
			AuditWebhookConfigFile: s.opts.KCPAuditWebhookConfigFile,
		})

		// Start kcp in a goroutine. It will block until context is cancelled
		// or an error occurs.
		go func() {
			if err := embeddedKCP.Run(ctx); err != nil {
				logger.Error(err, "Embedded kcp server failed")
				kcpErrCh <- err
			}
		}()

		// Wait for kcp to be ready or fail.
		logger.Info("Waiting for embedded kcp to be ready...")
		select {
		case <-embeddedKCP.Ready():
			logger.Info("Embedded kcp is ready")
		case err := <-kcpErrCh:
			return fmt.Errorf("embedded kcp failed to start: %w", err)
		case <-ctx.Done():
			return ctx.Err()
		}

		// Use the loopback admin config from embedded kcp. This uses
		// in-process transport and is immune to TLS cert/CA mismatches.
		kcpConfig = embeddedKCP.AdminConfig()
		if kcpConfig == nil {
			// Fall back to loading from file.
			var err error
			kcpConfig, err = clientcmd.BuildConfigFromFlags("", embeddedKCP.AdminKubeconfigPath())
			if err != nil {
				return fmt.Errorf("loading embedded kcp admin kubeconfig: %w", err)
			}
		}
	} else if s.opts.ExternalKCPKubeconfig != "" {
		// Use external kcp.
		var err error
		kcpConfig, err = clientcmd.BuildConfigFromFlags("", s.opts.ExternalKCPKubeconfig)
		if err != nil {
			return fmt.Errorf("building kcp rest config: %w", err)
		}
	}

	// 1. Build rest.Config for the base cluster (used for CRDs when no kcp).
	// If kcp is configured (embedded or external), use its config directly.
	var config *rest.Config
	if kcpConfig != nil {
		config = kcpConfig
	} else {
		var err error
		config, err = s.buildRestConfig()
		if err != nil {
			return fmt.Errorf("building rest config: %w", err)
		}
	}

	// Start the HTTP server early so that the liveness probe (/healthz) can
	// succeed during CRD and kcp bootstrap. We use a delegating handler that
	// initially serves only the health endpoints; once full initialization is
	// complete the handler is swapped to the real router + optional kcp proxy.
	delegate := &delegatingHandler{}
	earlyMux := http.NewServeMux()
	earlyMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"status":"ok","bootstrapping":true}`)
	})
	earlyMux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		// Return 503 until bootstrap completes so the readiness gate works
		// correctly, while the liveness gate remains satisfied.
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprint(w, "bootstrapping")
	})
	delegate.set(earlyMux)

	earlyHTTPServer := &http.Server{
		Addr:              s.opts.ListenAddr,
		Handler:           delegate,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Channel to receive HTTP server errors.
	httpErrCh := make(chan error, 1)

	// Shutdown handler - triggered by context cancellation or kcp failure.
	// We capture earlyHTTPServer in the closure; once the server object is
	// replaced below the same pointer is used because we never reassign it.
	go func() {
		select {
		case <-ctx.Done():
			logger.Info("Shutting down HTTP server (context cancelled)")
		case err := <-kcpErrCh:
			logger.Error(err, "Embedded kcp server failed, shutting down hub")
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := earlyHTTPServer.Shutdown(shutdownCtx); err != nil {
			logger.Error(err, "HTTP server shutdown error")
		}
	}()

	// Start HTTP server in a goroutine.
	go func() {
		var err error
		if s.opts.ServingCertFile != "" && s.opts.ServingKeyFile != "" {
			logger.Info("Hub server starting (early/bootstrap) with TLS", "addr", s.opts.ListenAddr)
			err = earlyHTTPServer.ListenAndServeTLS(s.opts.ServingCertFile, s.opts.ServingKeyFile)
		} else {
			logger.Info("Hub server starting (early/bootstrap) without TLS", "addr", s.opts.ListenAddr)
			err = earlyHTTPServer.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			httpErrCh <- err
		}
		close(httpErrCh)
	}()

	// 2. Bootstrap CRDs
	logger.Info("Installing CRDs")
	if err := runStartupStepWithRetry(ctx, startupRetryPolicy{
		Name:      "install CRDs",
		Interval:  5 * time.Second,
		Timeout:   10 * time.Minute,
		Retryable: isRetriableKCPBootstrapError,
	}, func(ctx context.Context) error {
		return bootstrap.InstallCRDs(ctx, config)
	}); err != nil {
		return fmt.Errorf("installing CRDs: %w", err)
	}

	// 3. Create dynamic client (used by controllers for railgrid resources)
	dynamicClient, err := dynamic.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("creating dynamic client: %w", err)
	}

	// Default KubernetesMCP/LinuxMCP objects used to be created here; both
	// CRDs have been removed in favor of the aggregate MCPServer endpoint.
	// kcp bootstrap creates the per-tenant default MCPServer instead (see
	// pkg/hub/kcp/bootstrap.go EnsureDefaultMCPServer).

	railgridClient := railgridclient.NewFromDynamic(dynamicClient)

	// 4. kcp bootstrap (if kcp is configured - either embedded or external)
	// userClient is a railgrid client targeting the workspace where User CRDs live.
	// Defaults to the base railgridClient; overridden to root:railgrid:users when kcp is configured.
	userClient := railgridClient
	if kcpConfig != nil {
		bootstrapper = kcp.NewBootstrapper(kcpConfig)
		// Retry for the same reason InstallCRDs does: sibling replicas bootstrap
		// the same idempotent objects concurrently, so a lost write race is a
		// transient condition, not a fatal one.
		if err := runStartupStepWithRetry(ctx, startupRetryPolicy{
			Name:      "bootstrap kcp",
			Interval:  5 * time.Second,
			Timeout:   10 * time.Minute,
			Retryable: isRetriableKCPBootstrapError,
		}, bootstrapper.Bootstrap); err != nil {
			return fmt.Errorf("bootstrapping kcp: %w", err)
		}
		logger.Info("kcp bootstrap complete")

		// The generated PermissionClaimPolicy (config/kcp/permissionclaimpolicy.yaml)
		// is the kcp-side expression of the provider manifests'
		// spec.requires[]. kcp-dev/kcp#4385 is unmerged, so this
		// is a no-op — one info log — on every kcp that does not serve
		// admin.kcp.io, which is today's.
		if err := installPermissionClaimPolicy(ctx, kcpConfig); err != nil {
			return fmt.Errorf("installing PermissionClaimPolicy: %w", err)
		}

		// The legacy per-tenant BackfillDefaultMCPs walk (which iterated
		// root:railgrid:tenants) was removed when the new multi-org model
		// retired tenant workspaces. The organization bootstrap controller
		// now seeds the "default" MCPServer inside each personal Org's
		// default child Workspace and re-runs idempotently on every
		// reconcile.

		// Create user client targeting root:railgrid:users workspace.
		userDynamic, err := dynamic.NewForConfig(bootstrapper.UsersConfig())
		if err != nil {
			return fmt.Errorf("creating user dynamic client: %w", err)
		}
		userClient = railgridclient.NewFromDynamic(userDynamic)

		if builtinTelemetry {
			lc, err := userDynamic.Resource(telemetryInstanceSeedGVR).Get(ctx, "cluster", metav1.GetOptions{})
			if err != nil {
				logger.Error(err, "Resolving the anonymous instance ID failed; telemetry to the built-in destination is off for this run")
			} else {
				telemetryInstanceID = telemetry.InstanceID(string(lc.GetUID()))
				// The host the backend records is the instance ID too:
				// the hub's real hostname never goes to Railgrid.
				consoleTelemetry.Hostname = telemetryInstanceID
				instanceTelemetry.Hostname = telemetryInstanceID
				consoleTelemetryOn = consoleTelemetryOn || consoleTelemetry.Anonymous
				_, instanceTelemetryOn = telemetryConfig.Instances()
			}
		}

		// The hub creates and deletes child workspaces on whichever replica
		// serves the request or runs the cascade, but reconciles metering
		// membership on the leader only. The REST create and the soft-delete
		// cascade record each change on the Organization, which that
		// reconciler watches, so the membership report follows at once from
		// any replica. The organization bootstrap controller is left out on
		// purpose: it writes the Organization's status in the same reconcile,
		// and a stamp there would make that write conflict.
		if s.opts.MeteringWorkspace != "" {
			workspaceNotifier = metering.NewWorkspaceNotifier(userDynamic, logger.WithName("metering-workspaces"))
		}
	}

	// One process-wide store backs the host-only portal cookie, app-access SSO,
	// and static-token login. Credentials remain in the existing auth/proxy
	// paths; this store contains only bounded opaque handles and user metadata.
	//
	// A cookie is minted by whichever replica served the login and resolved by
	// whichever replica the load balancer picks next, so once kcp is available
	// the records go into a shared kcp-backed store. Only a hub with no kcp at
	// all — which cannot be scaled anyway — falls back to process-local memory.
	var (
		browserSessionStore        *browsersession.Store
		previewBrowserSessionStore *browsersession.Store
		appCodeStore               *sharedstore.AppCodeStore
		previewAppCodeStore        *sharedstore.AppCodeStore
		actionProofUses            actionproof.UseStore
		sharedStores               []*sharedstore.Store
	)
	if kcpConfig != nil {
		sessionBackend, err := sharedstore.NewSessionBackend(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace)
		if err != nil {
			return fmt.Errorf("creating shared browser-session store: %w", err)
		}
		appCodeStore, err = sharedstore.NewAppCodeStore(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace)
		if err != nil {
			return fmt.Errorf("creating shared app-code store: %w", err)
		}
		previewSessionBackend, err := sharedstore.NewPreviewSessionBackend(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace)
		if err != nil {
			return fmt.Errorf("creating isolated preview-session store: %w", err)
		}
		previewAppCodeStore, err = sharedstore.NewPreviewAppCodeStore(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace)
		if err != nil {
			return fmt.Errorf("creating isolated preview app-code store: %w", err)
		}
		proofUseStore, err := sharedstore.New(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace, sharedstore.ActionProofUseKind)
		if err != nil {
			return fmt.Errorf("creating shared action-proof redemption store: %w", err)
		}
		actionProofUses = sharedstore.NewActionProofUseStore(proofUseStore)
		browserSessionStore = browsersession.New(browsersession.Config{Backend: sessionBackend})
		previewBrowserSessionStore = browsersession.New(browsersession.Config{Backend: previewSessionBackend})
		sharedStores = append(sharedStores,
			sessionBackend.Store(), appCodeStore.Store(),
			previewSessionBackend.Store(), previewAppCodeStore.Store(), proofUseStore,
		)
		logger.Info("Browser sessions and app-access codes are shared across replicas",
			"workspace", kcppaths.SystemControllers, "namespace", kcp.HubSystemNamespace)
	} else {
		browserSessionStore = browsersession.New(browsersession.Config{})
		logger.Info("Browser sessions are process-local (no kcp configured); do not run more than one hub replica")
	}

	// Create HTTP mux
	router := mux.NewRouter()
	var identityUserLookup *appauth.IdentityUserLookupHandler
	var appAccessGrantHandler *appauth.AppAccessGrantHandler

	// Auth routes (OIDC)
	var authHandler *auth.Handler
	if s.opts.IDPIssuerURL != "" {
		oidcConfig := auth.DefaultOIDCConfig()
		oidcConfig.IssuerURL = s.opts.IDPIssuerURL
		oidcConfig.BrowserAuthURL = s.opts.IDPBrowserAuthURL
		oidcConfig.ClientID = s.opts.IDPClientID
		oidcConfig.LinkVerifiedEmailIssuers = s.opts.IDPLinkVerifiedEmailIssuers
		oidcConfig.RedirectURL = s.opts.HubExternalURL + apiurl.PathAuthCallback

		authHandler, err = auth.NewHandler(ctx, oidcConfig, userClient, bootstrapper, s.opts.HubExternalURL, s.opts.DevMode)
		if err != nil {
			return fmt.Errorf("creating auth handler: %w", err)
		}
		authHandler.SetBrowserSessionStore(browserSessionStore)
		authHandler.SetTrustedProxies(trustedProxies)
		if kcpConfig != nil {
			deviceStore, err := sharedstore.New(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace, "railgrid-device-login")
			if err != nil {
				return fmt.Errorf("creating shared device login store: %w", err)
			}
			authHandler.SetDeviceLoginStore(deviceStore)
			sharedStores = append(sharedStores, deviceStore)
		}
		// Auth routes registered below on the main router with /api/ prefix.
		authHandler.RegisterRoutes(router)
		logger.Info("OIDC auth routes registered", "issuer", s.opts.IDPIssuerURL)
	}

	// NOTE: edge connectivity (agent-proxy / edges-proxy tunnel termination, the
	// per-edge/aggregate MCP, and the Edge API) has been extracted out of the hub
	// core into the standalone edges-connectivity provider (and the edges-*
	// thin providers). The hub no longer terminates tunnels or mounts any
	// edge-specific virtual workspace; edge traffic now flows through the generic
	// provider backend proxy below (/services/providers/edges-connectivity/*).

	// Provider extension proxies (Phase 1A — see docs/providers.md).
	// The proxies key off an in-memory registry that the catalog controller
	// (wired below alongside other multicluster controllers) keeps in sync
	// with ProviderCatalogEntry resources.
	providerRegistry := providers.NewRegistry()
	// Provider data-plane verbs and actions are kcp custom subresources on
	// each provider's APIExport, reached through the kcp front door
	// (/clusters/{id}/apis/...) and authorized by kcp RBAC; the backend proxy
	// below carries only the classes that are not kcp API traffic (MCP,
	// OAuth, webhooks, the agent tunnel, health), so no hub-side verb or
	// action router exists.
	// Keep the UI proxy reference around so we can install the portal SPA as
	// its fallback once the portal handler is built later in this function.
	// Without that fallback, a hard refresh of /ui/providers/{name} would
	// hit this proxy and serve the provider's raw HTML, losing the portal
	// chrome (nav, header, etc.).
	uiProxy := providers.NewUIProxy(providerRegistry, logger)
	router.PathPrefix(apiurl.PathPrefixProvidersUI + "/").Handler(uiProxy)
	// backendProxy is held so we can install the TenantResolver below
	// once kcpProxy + userClient are wired. Until then the proxy still
	// works — it just forwards without injecting X-Railgrid-User /
	// X-Railgrid-Tenant, which is the Phase 1A behaviour.
	backendProxy := providers.NewBackendProxy(providerRegistry, logger)
	router.PathPrefix(apiurl.PathPrefixProvidersProxy + "/").Handler(backendProxy)
	// Held so the optional tenant middleware can be installed below, once the
	// auth stack exists. Without it the catalog is global-only; with it, an Org's
	// own providers are folded in for callers who present a verified Org.
	providerListHandler := providers.NewListHandler(providerRegistry)
	router.Handle(providers.PathListProviders, providerListHandler).Methods("GET")
	// Bundle grants for org-owned providers: the portal cannot load an
	// org's bundle with an anonymous <script src>, so it asks here, as the
	// user, for a short-lived grant the UI proxy redeems over the edge
	// (pkg/hub/providers/ui_grant.go). Registered ahead of the heartbeat
	// PathPrefix route below, which would otherwise claim every POST under
	// /api/providers/. Configured with the auth stack further down.
	providerUIGrantHandler := providers.NewUIGrantHandler(providerRegistry, uiProxy, logger)
	providerListHandler.SetUIGrantHandler(providerUIGrantHandler)
	router.Handle(providers.PathProviderUIGrant, providerUIGrantHandler).Methods("POST")
	if kcpConfig != nil {
		providerBootstrap, err := providers.NewOrgProviderBootstrapHandler(kcpConfig, providerRegistry, s.ProviderRelayBaseURL())
		if err != nil {
			return fmt.Errorf("organization provider bootstrap: %w", err)
		}
		router.Handle("/api/providers/{name}/bootstrap", providerBootstrap).Methods("POST")
	}
	// Heartbeat endpoint matches /api/providers/{name}/heartbeat. The
	// parsing happens inside the handler; gorilla/mux just needs the prefix.
	// A heartbeat lands on exactly one replica but every replica routes provider
	// traffic, so the recorder persists it to CatalogEntry.status and the catalog
	// watch fans it back out. Without that, replicas that never saw the beat
	// would time a healthy provider out and start refusing to proxy to it.
	//
	// The endpoint sits on the root router with no auth middleware, so the
	// handler verifies the bearer itself: it must be the provider's own
	// service-account token, checked by TokenReview in the provider's
	// workspace, and a beat that does not verify is rejected.
	// The soft-delete window is one number shared by the reconciler (when
	// the cascade runs), the tenant REST undelete handlers (when a restore
	// is refused) and the admin area (what it shows and restores). Validate
	// it once here so every consumer below can trust it.
	if s.opts.SoftDeleteGracePeriod <= 0 {
		return fmt.Errorf("--soft-delete-grace-period must be positive, got %s", s.opts.SoftDeleteGracePeriod)
	}
	if s.opts.DefaultOrgsPerUser <= 0 {
		return fmt.Errorf("--default-orgs-per-user must be positive, got %d", s.opts.DefaultOrgsPerUser)
	}
	if s.opts.FreeOrgsPerUser < 0 {
		return fmt.Errorf("--free-orgs-per-user must be zero or positive, got %d", s.opts.FreeOrgsPerUser)
	}
	var (
		heartbeatRecorder      providers.HeartbeatRecorder
		heartbeatAuthenticator providers.HeartbeatAuthenticator
	)
	// billing is the metering billing seam. It stays nil without kcp or
	// metering, and the webhook route registered after this block then
	// answers 503, so a delivery never falls through to a 404.
	var billing *metering.Billing
	if kcpConfig != nil {
		heartbeatRecorder, err = providers.NewCatalogHeartbeatRecorder(kcpConfig, providerRegistry)
		if err != nil {
			return fmt.Errorf("creating provider heartbeat recorder: %w", err)
		}
		heartbeatAuthenticator, err = providers.NewTokenReviewHeartbeatAuthenticator(kcpConfig, providerRegistry)
		if err != nil {
			return fmt.Errorf("creating provider heartbeat authenticator: %w", err)
		}
	} else {
		logger.Info("no kcp configured; provider heartbeats cannot be authenticated and will be rejected")
	}
	router.PathPrefix(providers.PathProviderHeartbeat + "/").Handler(providers.NewHeartbeatHandler(providerRegistry, heartbeatRecorder, heartbeatAuthenticator, logger)).Methods("POST")
	// Background sweeper marks providers stale when heartbeats stop. Every
	// replica runs one: it only reads timestamps the registry already holds, so
	// all replicas reach the same verdict without coordinating.
	go providers.RunSweeper(ctx, providerRegistry, logger)

	// Aggregate MCP endpoint — a base-layer hub capability, always on. It
	// federates every Ready provider's own /mcp endpoint into one per-tenant
	// aggregate MCP server. Mounted unconditionally: an empty (but valid) MCP
	// server when nothing is registered, never edge-dependent. Providers —
	// including the edges provider — federate in the same way. See
	// pkg/hub/mcpaggregate.
	// mcpProviderEnumerator returns the Ready, MCP-exposing providers visible
	// to one VERIFIED caller. Shared by the aggregate endpoint (federates their
	// tools per request) and the MCPServer status controller.
	//
	// Security: the enumerator is scoped by the tenant the bearer verifier
	// resolved from the request's cluster (never by client headers), and lists
	// reg.ListForOrg(thatOrg) — platform providers plus that Org's own, with an
	// org copy shadowing the platform provider of the same name. So one Org's
	// providers never appear to, or receive requests from, another Org's
	// callers, and `<provider>__<tool>` cannot collide across Orgs. Platform
	// providers are still dialled directly with the caller's bearer. An
	// org-owned provider is reached only through backendProxy.OrgProviderRoute
	// — the same edge hop and delegated-token swap /services/providers/{name}
	// uses — so it never receives the caller's bearer; when no delegated token
	// can be minted (ServiceAccount bearer, org-scope cluster, no issuer) the
	// provider is skipped for that request. See
	// pkg/hub/mcpaggregate/enumerator.go.
	mcpProviderEnumerator := mcpaggregate.RegistryEnumerator(providerRegistry, backendProxy, logger)
	// Every aggregate request is verified against the tenant cluster named in
	// its path before anything is federated: a TokenReview must prove the
	// bearer is that MCPServer's own ServiceAccount, or (wired below once the
	// kcp proxy exists) a hub user who is a member of that tenant. Uncached
	// verifications share the token-login limiter's per-address bucket;
	// dev mode skips it for the same reason token-login does.
	mcpVerifier := mcpaggregate.NewVerifier(func(cluster string) *rest.Config {
		if kcpConfig == nil {
			return nil
		}
		cfg := rest.CopyConfig(kcpConfig)
		cfg.Host = apiurl.KCPClusterURL(kcpConfig.Host, cluster)
		return cfg
	})
	var mcpRateLimiter mcpaggregate.RateLimiter
	if !s.opts.DevMode {
		mcpRateLimiter = proxy.NewIPRateLimiter(time.Second, mcpVerifyBurst)
	}
	mcpAggregate := mcpaggregate.New(mcpaggregate.Options{
		ExternalURL: s.opts.HubExternalURL,
		Logger:      logger,
		Providers:   mcpProviderEnumerator,
		Verifier:    mcpVerifier,
		RateLimiter: mcpRateLimiter,
		ClientIP: func(r *http.Request) string {
			return proxy.ClientIP(r, trustedProxies)
		},
	})
	router.PathPrefix(apiurl.PathPrefixMCPServer + "/").Handler(
		http.StripPrefix(apiurl.PathPrefixMCPServer, mcpAggregate))

	// Health check — includes OIDC config when enabled so the portal can
	// perform token refresh directly against the OIDC provider.
	router.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		oidcEnabled := authHandler != nil
		// tokenLogin tells the portal whether the interactive token form is
		// worth rendering; bearer-token API auth is independent of it.
		tokenLogin := len(s.opts.StaticAuthTokens) > 0 && !s.opts.DisableTokenLogin
		// telemetry is the portal's only signal to start reporting; a hub
		// with telemetry off answers false and the portal sends nothing.
		if oidcEnabled {
			_, _ = fmt.Fprintf(w, `{"status":"ok","oidc":true,"tokenLogin":%t,"telemetry":%t,"issuerUrl":%q,"clientId":%q}`, tokenLogin, consoleTelemetryOn, s.opts.IDPIssuerURL, s.opts.IDPClientID)
		} else {
			_, _ = fmt.Fprintf(w, `{"status":"ok","oidc":false,"tokenLogin":%t,"telemetry":%t}`, tokenLogin, consoleTelemetryOn)
		}
	})
	router.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "ok")
	})
	// Version endpoint — used by the portal to detect when an edge agent is
	// running an older build than the hub and to render upgrade instructions.
	router.HandleFunc(apiurl.PathVersion, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"version":%q,"gitCommit":%q,"buildDate":%q}`,
			pkgversion.Version, pkgversion.GitCommit, pkgversion.BuildDate)
	})

	// kcp API proxy: catch-all that forwards authenticated kubectl requests to kcp.
	var kcpProxy *proxy.KCPProxy
	var kcpAPIHandler http.Handler
	if kcpConfig != nil && (authHandler != nil || len(s.opts.StaticAuthTokens) > 0) {
		var verifier *oidc.IDTokenVerifier
		if authHandler != nil {
			verifier = authHandler.Verifier()
		}
		var err error
		kcpProxy, err = proxy.NewKCPProxy(kcpConfig, verifier, userClient, s.opts.StaticAuthTokens, s.opts.HubExternalURL, s.opts.DevMode)
		if err != nil {
			return fmt.Errorf("creating kcp proxy: %w", err)
		}
		logger.Info("kcp API proxy enabled")
		if len(s.opts.StaticAuthTokens) > 0 {
			// Best-effort: strip token text that older hubs wrote into
			// static-token Users' email and display name. Login rewrites a
			// User too; this covers tokens nobody uses after the upgrade.
			go func() {
				if err := runStartupStepWithRetry(ctx, startupRetryPolicy{
					Name:      "remove token text from static-token users",
					Interval:  5 * time.Second,
					Timeout:   5 * time.Minute,
					Retryable: isRetriableKCPBootstrapError,
				}, kcpProxy.ScrubStaticTokenUsers); err != nil {
					logger.Error(err, "Failed to remove token text from static-token users; they are rewritten on next login")
				}
			}()
		}
		kcpProxy.SetBrowserSessionStore(browserSessionStore)
		kcpAPIHandler = kcpProxy
		kcpProxy.SetTrustedProxies(trustedProxies)
		authRateLimit := authHandler.RateLimitMiddleware()
		if authHandler != nil {
			authHandler.SetBrowserIdentityResolver(kcpProxy.BrowserIdentity)
		} else {
			// Static-token-only hubs still expose the same bootstrap/logout
			// contract even though no OIDC Handler exists.
			sessionHandler := auth.NewBrowserSessionHandler(browserSessionStore, kcpProxy.BrowserIdentity)
			sessionHandler.SetTrustedProxies(trustedProxies)
			sessionHandler.RegisterBrowserSessionRoutes(router)
			authRateLimit = sessionHandler.RateLimitMiddleware()
		}

		// Published-app login-time authorization: one shared-session check and
		// one SubjectAccessReview per private-app sign-in, then the app's
		// access proxy keeps its own bounded session. The hub is never on the
		// published apps' per-request path (public apps never call it at all).
		//
		// Deliberately auth-mode agnostic: the shared browser session is
		// issued by BOTH the OIDC callback and static-token login, so
		// private apps work identically on Dex/OIDC hubs and token-only
		// hubs — an unauthenticated visitor bounces through /login?next=…,
		// signs in with whichever mode the hub offers, and the authorize
		// continuation completes.
		// Registered whenever the hub can reach kcp — not gated on any
		// apps domain: redirects are pinned per sign-in to the host
		// stamped on the instance being authorized, so apps published under a
		// BYO provider's own zone (or a fully customer-owned domain) work on
		// hubs that configure no platform apps zone at all.
		if kcpConfig != nil {
			identityMembershipLookup := tenant.MembershipLookupFunc(func(ctx context.Context, userName string) (*tenancyv1alpha1.UserMembershipIndex, error) {
				return userClient.UserMembershipIndices().Get(ctx, userName, metav1.GetOptions{})
			})
			sarFactory := func(clusterID string) (authorizationv1client.SubjectAccessReviewInterface, error) {
				cfg := rest.CopyConfig(kcpConfig)
				cfg.Host = apiurl.KCPClusterURL(cfg.Host, clusterID)
				clientset, err := kubernetes.NewForConfig(cfg)
				if err != nil {
					return nil, err
				}
				return clientset.AuthorizationV1().SubjectAccessReviews(), nil
			}
			instanceHost, err := appauth.NewKCPInstanceHostResolver(kcpConfig)
			if err != nil {
				return fmt.Errorf("creating published-app host resolver: %w", err)
			}
			identityAppResolver, err := appauth.NewKCPIdentityAppResolver(kcpConfig)
			if err != nil {
				return fmt.Errorf("creating Railgrid Auth instance resolver: %w", err)
			}
			identityWorkspaceMember, err := appauth.NewKCPIdentityWorkspaceMemberResolver(kcpConfig, identityMembershipLookup)
			if err != nil {
				return fmt.Errorf("creating Railgrid Auth membership resolver: %w", err)
			}
			accountLookup := appauth.IdentityAccountLookup(func(ctx context.Context, userName string) (appauth.IdentityAccount, error) {
				user, err := userClient.Users().Get(ctx, userName, metav1.GetOptions{})
				if err != nil {
					return appauth.IdentityAccount{}, err
				}
				return appauth.IdentityAccount{
					User: user.Name, Email: user.Spec.Email, RBACIdentity: user.Spec.RBACIdentity,
					Deleted: user.Status.DeletionRequestedAt != nil || !user.DeletionTimestamp.IsZero(),
				}, nil
			})
			identityUserLookup, err = appauth.NewIdentityUserLookupHandler(appauth.IdentityUserLookupConfig{
				SARClient:        sarFactory,
				IdentityApp:      identityAppResolver,
				WorkspaceCluster: bootstrapper.GetChildWorkspaceClusterName,
				AccountLookup:    accountLookup,
			})
			if err != nil {
				return fmt.Errorf("creating Railgrid Auth existing-account resolver: %w", err)
			}
			appAccessGrantHandler, err = appauth.NewKCPAppAccessGrantHandler(kcpConfig, appauth.AppAccessGrantHandlerConfig{
				SARClient:        sarFactory,
				IdentityApp:      identityAppResolver,
				WorkspaceCluster: bootstrapper.GetChildWorkspaceClusterName,
				AccountLookup:    accountLookup,
				Memberships:      identityMembershipLookup,
			})
			if err != nil {
				return fmt.Errorf("creating App Studio app-access grant broker: %w", err)
			}
			// App access tokens (programmatic access to private apps) are sealed
			// with a subkey HKDF-derived from the hub's cross-replica secret in
			// root:railgrid:system:controllers, so any replica verifies them.
			appTokenKeys, err := serviceaccounts.NewKCPProofKeySource(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace)
			if err != nil {
				return fmt.Errorf("creating app-access token key source: %w", err)
			}
			appIdentityKeys, err := serviceaccounts.NewKCPAppIdentityKeyRing(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace)
			if err != nil {
				return fmt.Errorf("creating Railgrid Auth key ring: %w", err)
			}
			appAuthCfg := appauth.Config{
				PreviewIdentity:         appauth.NewKCPPreviewIdentityResolver(kcpConfig),
				Sessions:                browserSessionStore,
				PreviewSessions:         previewBrowserSessionStore,
				PreviewCodes:            previewAppCodeStore,
				SARClient:               sarFactory,
				InstanceHost:            instanceHost,
				IdentityApp:             identityAppResolver,
				IdentityAccountLookup:   accountLookup,
				IdentityWorkspaceMember: identityWorkspaceMember,
				IdentityKeys: func(ctx context.Context) (appauth.IdentityKeySnapshot, error) {
					stored, err := appIdentityKeys.Snapshot(ctx)
					if err != nil {
						return appauth.IdentityKeySnapshot{}, err
					}
					keys := make([]ed25519.PublicKey, 0, len(stored.PublicKeys))
					for _, key := range stored.PublicKeys {
						keys = append(keys, key.Key)
					}
					return appauth.IdentityKeySnapshot{SigningKey: stored.SigningKey, SubjectKey: stored.SubjectKey, PublicKeys: keys}, nil
				},
				// POST /auth/apps/token authenticates hub bearers with the same
				// validator that mints browser sessions from a bearer.
				BearerIdentity:      kcpProxy.BrowserIdentity,
				IdentityUnavailable: proxy.ErrUserRecordUnavailable,
				TokenKey:            appTokenKeys.DelegatedProofKey,
				ClientIP:            func(r *http.Request) string { return proxy.ClientIP(r, trustedProxies) },
			}
			if err := configureAppIdentityIssuer(&appAuthCfg, s.opts.HubExternalURL); err != nil {
				logger.Error(err, "Railgrid Auth disabled: hub external URL is not usable as an HTTPS issuer")
			}
			if appCodeStore != nil {
				// authorize and exchange are separate requests that a scaled hub
				// serves from different replicas; the shared store makes the code
				// redeemable exactly once, wherever it lands.
				appAuthCfg.Codes = appCodeStore
			}
			appAuth, err := appauth.New(appAuthCfg)
			if err != nil {
				return fmt.Errorf("creating published-app auth handler: %w", err)
			}
			appAuth.RegisterRoutes(router, authRateLimit)
			logger.Info("published-app auth routes registered")
		}

		// Register static token login endpoint if static tokens are configured
		// and interactive token login is not disabled (bearer API auth is
		// unaffected either way). Use HandleTokenLoginRateLimited to protect
		// against brute force attacks.
		if len(s.opts.StaticAuthTokens) > 0 && !s.opts.DisableTokenLogin {
			router.HandleFunc(apiurl.PathAuthTokenLogin, kcpProxy.HandleTokenLoginRateLimited).Methods("POST")
			logger.Info("Static token login endpoint registered at " + apiurl.PathAuthTokenLogin)
		}

		// REST API surface for Org / Workspace / Membership CRUD
		// (roadmap step 10), plus the ServiceAccount endpoints from
		// step 9. Mounts under /api/ behind two middlewares:
		//
		//   - /api/orgs                 → UserOnlyMiddleware (list / create)
		//   - /api/users                → UserOnlyMiddleware (self-service)
		//   - /api/orgs/{org}/…         → full tenant.Middleware
		if bootstrapper != nil {
			userResolver := tenant.UserResolverFunc(func(r *http.Request) (string, error) {
				name, err := kcpProxy.IdentifyUser(r)
				if err != nil {
					if errors.Is(err, proxy.ErrIdentifyNoBearer) {
						return "", tenant.ErrUserNotResolved
					}
					// The credential was accepted but the User record could not
					// be read. Middleware that only needs to know the caller is
					// legitimate can still serve them; anything acting AS the
					// user must not.
					if errors.Is(err, proxy.ErrUserRecordUnavailable) {
						return "", fmt.Errorf("%w: %w", tenant.ErrUserRecordUnavailable, err)
					}
					return "", err
				}
				return name, nil
			})
			membershipLookup := tenant.MembershipLookupFunc(func(ctx context.Context, userName string) (*tenancyv1alpha1.UserMembershipIndex, error) {
				return userClient.UserMembershipIndices().Get(ctx, userName, metav1.GetOptions{})
			})
			// Let hub users (CLI `railgrid mcp`, e2e) reach the aggregate MCP
			// endpoint with their own bearer, gated on tenant membership.
			mcpVerifier.SetUserIdentity(kcpProxy.IdentifyUser, membershipLookup.GetUserMembershipIndex)

			// GET /api/providers: human callers have optional Org selection.
			// Workload callers require online verification in a concrete tenant
			// (middleware installed below after the proof keys are available).
			// The catalog
			// describes what this deployment runs, so it is not enumerable
			// anonymously; the Org is optional because the portal fetches it
			// before one is selected, and an Org only takes effect once the
			// caller's membership in it is verified.

			// Wire the backend-proxy tenant resolver. With this in place
			// every authenticated request to /services/providers/{name}/*
			// arrives at the provider with X-Railgrid-User and X-Railgrid-Tenant
			// populated, so providers (e.g. infrastructure) can scope
			// per-tenant work without re-parsing the bearer token.
			// Anonymous requests pass through with the headers stripped.
			// See pkg/hub/provider_tenant_resolver.go for the concrete
			// resolver (lives here to avoid a providers→proxy→kcp→providers
			// import cycle).
			// The delegated-identity proof key. Both ends of delegation need
			// it: the issuer signs the tuple onto the minted ServiceAccount,
			// the resolver refuses any delegated account that cannot present
			// the same MAC. It lives beside the hub's other cross-replica
			// state in root:railgrid:system:controllers, so every replica
			// verifies what any replica minted.
			delegatedProofKeys, err := serviceaccounts.NewKCPProofKeySource(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace)
			if err != nil {
				return fmt.Errorf("creating delegated-identity proof key source: %w", err)
			}
			catalogWorkloads := &kcpTenantResolver{workloadConfig: bootstrapper, proofKeys: delegatedProofKeys}
			providerRelay := &providers.ProviderRelay{Registry: providerRegistry, Proxy: backendProxy, Keys: delegatedProofKeys, Authorize: providerRelayAuthorization(kcpConfig), Discovery: providerRelayDiscovery(kcpConfig)}
			providerRelayDelegate.set(providerRelay)
			router.HandleFunc(providerrelay.PublicKeyPath, providerRelay.PublicKey).Methods("GET")
			providerRelayErrCh, err = s.startProviderRelay(ctx, providerRelay)
			if err != nil {
				return fmt.Errorf("start organization provider relay: %w", err)
			}
			catalogOwners, err := identity.NewDynamicOwnerProbe(kcpConfig)
			if err != nil {
				return fmt.Errorf("creating Project catalog owner probe: %w", err)
			}
			catalogScopedIdentity := &providerCatalogScopedIdentityResolver{
				workspaces: bootstrapper,
				records:    userClient.ScopedIdentities(),
				owners:     catalogOwners,
				clusterID:  newClusterIDResolver(kcpConfig),
			}
			actionProofBridge := newProviderActionProofBridge(kcpConfig, delegatedProofKeys, providerRegistry, kcpProxy.BrowserIdentity, membershipLookup)
			lookupMentionAccount := func(ctx context.Context, name string) (*tenancyv1alpha1.User, error) {
				return userClient.Users().Get(ctx, name, metav1.GetOptions{})
			}
			actionProofBridge.mentionUser = lookupMentionAccount
			actionProofVerifier := actionProofBridge.verifier()
			kcpAPIHandler = actionProofBridge.wrap(kcpProxy)
			providerListHandler.SetMiddleware(providerCatalogMiddleware(
				tenant.OptionalOrgMiddleware(userResolver, membershipLookup),
				providerCatalogWorkloadVerifier(catalogWorkloads.resolveWorkloadServiceAccount, catalogScopedIdentity),
				actionProofVerifier.Verify,
			))
			router.Handle("/api/providers/{provider}/resources/{resource}", &providerResourceDiscovery{
				verify: actionProofVerifier.Verify, registry: providerRegistry,
				bound: actionProofBridge.bound, client: actionProofResourceClient(kcpConfig),
			}).Methods(http.MethodGet)
			// A provider holding a delegated token in place of the caller's
			// bearer may call only the hub REST capabilities its catalog entry
			// declares (spec.hub.access) and the tenant accepted for it
			// (ProviderAccessGrant) — see pkg/hub/hubaccess. The gate admits
			// such a call and marks it; the tenant middleware then resolves it
			// to the person the token stands for, whose own role still applies.
			hubAccessGrants := hubaccess.NewStore(userClient)
			hubAccessGate := &hubaccess.Gate{
				ActionProof:     actionProofVerifier,
				ActionProofUses: actionProofUses,
				Human:           userResolver,
				Verify:          catalogWorkloads.verifyHubAccessCaller,
				Providers:       providerRegistry,
				Grants:          hubAccessGrants,
				PlatformDefault: s.opts.ProviderHubAccessPlatformDefault,
			}
			router.Handle(hubaccess.DocumentsMentionContextPath, hubAccessGate.DocumentsMentionContext(membershipLookup, lookupMentionAccount)).Methods(http.MethodGet)
			router.Handle(hubaccess.DocumentsPageAccessContextPath, hubAccessGate.DocumentsPageAccessContext(membershipLookup, lookupMentionAccount)).Methods(http.MethodGet)
			membershipResolver := hubaccess.DelegatedUserResolver(userResolver)
			providerTenantResolver := newKCPTenantResolver(kcpProxy, userClient, bootstrapper, delegatedProofKeys, kcpConfig)
			backendProxy.SetTenantResolver(providerTenantResolver)
			// The UI proxy serves an org-owned bundle only against a grant the
			// portal obtained as the user. Minting and redemption share the
			// cross-replica secret and the delegated issuer with the backend
			// proxy, so the tenant's cluster sees the same delegated identity
			// for an asset fetch as for an API call.
			providerUIGrantHandler.SetTenantResolver(providerTenantResolver)
			uiProxy.SetUIGrantKeys(delegatedProofKeys)
			// Redemption asks kcp whether the user may still enter the
			// workspace, the same review kcp applies on /clusters/{id}.
			uiProxy.SetUIGrantAuthorizer(func(ctx context.Context, user, org, workspace string) bool {
				cluster, err := bootstrapper.GetChildWorkspaceClusterName(ctx, org, workspace)
				return err == nil && providerTenantResolver.AuthorizeCluster(ctx, user, cluster)
			})
			uiProxy.SetDelegatedTokenIssuer(serviceaccounts.NewManager(bootstrapper, delegatedProofKeys))
			// Inject X-Railgrid-Cluster (the resolved tenant's logical-cluster
			// ID) so providers can address per-workspace surfaces that key on
			// the ID — notably the kcp proxy at /clusters/{id}.
			backendProxy.SetClusterResolver(newClusterIDResolver(kcpConfig))
			backendProxy.SetBoundCopyResolver(newProviderBoundCopyResolver(kcpConfig, providerRegistry))
			backendProxy.SetAgentIngressResolver(newProviderAgentIngressResolver(kcpConfig))
			// The one data-plane hop the hub still makes on a caller's behalf
			// — an org-owned provider's backend behind its edge — goes through
			// kcp like every other verb, at the edges provider's
			// services/{name}/proxy custom subresource, authenticated as the
			// hub (pkg/hub/providers/proxy_edge.go).
			if kcpFrontDoor, err := url.Parse(kcpConfig.Host); err != nil {
				return fmt.Errorf("parsing kcp host %q for the provider edge hop: %w", kcpConfig.Host, err)
			} else if kcpTransport, err := rest.TransportFor(kcpConfig); err != nil {
				return fmt.Errorf("building the kcp transport for the provider edge hop: %w", err)
			} else {
				backendProxy.SetKCPFrontDoor(kcpFrontDoor, kcpTransport)
				// An org-owned provider's UI bundle is fetched over the same
				// hop (pkg/hub/providers/ui_grant.go).
				uiProxy.SetKCPFrontDoor(kcpFrontDoor, kcpTransport)
			}
			// Org-owned providers never see the caller's hub bearer: the
			// proxy swaps it for a short-lived ServiceAccount token minted in
			// the caller's workspace (pkg/hub/serviceaccounts
			// delegated_user_token.go). Without this the org path refuses.
			backendProxy.SetDelegatedTokenIssuer(serviceaccounts.NewManager(bootstrapper, delegatedProofKeys))
			// Platform providers follow --provider-delegated-tokens: off keeps
			// forwarding the caller's bearer, platform/all swap it for the
			// same delegated token (pkg/hub/providers/proxy_delegation.go).
			backendProxy.SetDelegationPolicy(providers.DelegationPolicy{
				Mode:    delegationMode,
				Exclude: s.opts.ProviderDelegatedTokensExclude,
			})
			logger.Info("provider delegated tokens", "mode", delegationMode, "exclude", s.opts.ProviderDelegatedTokensExclude)

			// Step 10: Org / Workspace / Membership / User REST
			// O-5: the organization caps. The free-organizations cap is
			// switched on below, once metering discovery exists to say whether
			// a deployment is there.
			apiMgr := restapi.NewManager(userClient, bootstrapper).
				WithSoftDeleteGracePeriod(s.opts.SoftDeleteGracePeriod).
				WithOrgCaps(quota.Caps{Organizations: s.opts.DefaultOrgsPerUser, FreeOrganizations: s.opts.FreeOrgsPerUser})
			if workspaceNotifier != nil {
				apiMgr.WithWorkspaceObserver(workspaceNotifier.Notify)
			}
			// Provider registry powers POST /api/orgs/{org}/workspaces/{ws}/providers/{name}/enable
			// (server-side APIBinding create — see pkg/hub/restapi/providers_enable.go).
			apiMgr.WithProviderRegistry(providerRegistry)
			apiMgr.WithHubAccessGrants(hubAccessGrants, s.opts.ProviderHubAccessPlatformDefault)
			// Org-owned ("bring your own") providers: the Bootstrapper builds
			// the Org's provider workspaces, the Provisioner mints the
			// workspace-scoped install credential. Both need kcp, so this is
			// inside the same kcp-gated branch as the rest of the REST surface.
			apiMgr.WithOrgProviders(bootstrapper, providers.NewProvisioner(kcpConfig, s.providerProvisionerOptions()...))
			apiMgr.WithOrgProviderAvailability(s.orgProviderRuntimeAvailable)
			providerInstaller = providerinstall.New(kcpConfig, bootstrapper, s.opts.HubExternalURL, s.opts.DevMode)
			apiMgr.WithProviderInstaller(providerInstaller)
			var telemetryRelay *telemetry.Relay
			// Per-workspace kubeconfig download — OIDC mode emits an exec
			// credential plugin entry (railgrid get-token), static-token mode
			// embeds the caller's bearer token. Either way the cluster URL
			// is HubExternalURL + /clusters/<clusterName>.
			kcCfg := restapi.KubeconfigConfig{
				HubExternalURL: s.opts.HubExternalURL,
				DevMode:        s.opts.DevMode,
			}
			if authHandler != nil {
				kcCfg.OIDCIssuerURL = s.opts.IDPIssuerURL
				kcCfg.OIDCClientID = s.opts.IDPClientID
			}
			apiMgr.WithKubeconfig(kcCfg)
			apiHandler := restapi.NewHandler(apiMgr)
			apiHandler.SetProviderUIGrantHandler(providerUIGrantHandler)

			// Product telemetry relay (docs/telemetry.md). None of this
			// exists when telemetry is off: no route, no recorder, no
			// outbound call.
			if consoleTelemetryOn {
				telemetryRelay = telemetry.NewRelay(telemetry.NewUmamiSink(consoleTelemetry), func(r *http.Request) string {
					return proxy.ClientIP(r, trustedProxies)
				})
				if consoleTelemetry.Anonymous {
					telemetryRelay.Anonymous(telemetryInstanceID)
				}
				go telemetryRelay.Run(ctx)
				apiHandler.SetTelemetry(telemetryRelay)
				// The sign-in page reports before there is a session, so
				// this one route takes no credentials. It accepts only the
				// sign-in page's own events and is limited per address:
				// a burst of 30, refilled one every two seconds. Registered
				// ahead of the /api subrouters so their auth does not claim it.
				publicTelemetry := proxy.NewIPRateLimiter(2*time.Second, 30)
				router.Handle("/api/telemetry/public", telemetryRelay.PublicHandler(publicTelemetry.Allow)).Methods(http.MethodPost)
				logger.Info("Console telemetry enabled; --telemetry=false turns it off, see docs/telemetry.md",
					"url", consoleTelemetry.URL, "anonymous", consoleTelemetry.Anonymous)
			}

			// User-only routes (no Org context required)
			userOnlySub := router.PathPrefix("/api").Subrouter()
			userOnlySub.Use(tenant.UserOnlyMiddleware(userResolver))
			apiHandler.RegisterUserOnly(userOnlySub)
			// Everything else the portal reports comes from signed-in callers
			// only, so the relay cannot be used as an open proxy to the
			// analytics backend.
			if telemetryRelay != nil {
				userOnlySub.Handle("/telemetry/events", telemetryRelay).Methods(http.MethodPost)
			}

			// Full tenant-context routes (Org admin / member, optionally Workspace)
			tenantSub := router.PathPrefix("/api/orgs").Subrouter()
			tenantSub.Use(hubAccessGate.Middleware)
			tenantSub.Use(tenant.Middleware(membershipResolver, membershipLookup))
			apiHandler.RegisterTenantScoped(tenantSub)
			if identityUserLookup != nil {
				identityUserLookup.Register(tenantSub)
			}
			if appAccessGrantHandler != nil {
				appAccessGrantHandler.Register(tenantSub)
			}

			// Step 9: ServiceAccount routes hang off the same
			// tenant-scoped subrouter.
			saMgr := serviceaccounts.NewManager(bootstrapper)
			saHandler := serviceaccounts.NewHandler(saMgr)
			saHandler.Register(tenantSub)

			// Production provider-action runtimes exchange an Infrastructure-owned
			// bootstrap attestation for a short-lived, audience-bound Railgrid token.
			// The attestor resolves the provider's declared virtual workspace from
			// the catalog; the service-account manager owns deterministic identity
			// and scoped RBAC in the tenant workspace.
			workloadAttestor := workloadidentity.NewHTTPAttestor(workloadidentity.HTTPAttestorOptions{
				Registry: providerRegistry,
			})
			// §10: ONE identity service. Both the pod-attested App Studio
			// workload exchange and every provider-asserted identity go
			// through pkg/hub/identity, which records a ScopedIdentity in
			// root:railgrid:system:tenants, materializes the ServiceAccount
			// and its policy-checked RBAC through the single minter in
			// pkg/hub/serviceaccounts, and garbage-collects on the owner.
			identityClients, err := serviceaccounts.NewClusterClientFactory(kcpConfig, apiurl.KCPClusterURL)
			if err != nil {
				return fmt.Errorf("creating scoped identity workspace clients: %w", err)
			}
			identityOwners, err := identity.NewDynamicOwnerProbe(kcpConfig)
			if err != nil {
				return fmt.Errorf("creating scoped identity owner probe: %w", err)
			}
			identityBindings, err := identity.NewAPIBindingChecker(kcpConfig, providerRegistry)
			if err != nil {
				return fmt.Errorf("creating scoped identity binding checker: %w", err)
			}
			identityService := identity.New(identity.Options{
				Records: userClient.ScopedIdentities(),
				Clients: identityClients,
				Policy:  identity.NewPolicy(identity.NewWorkspaceRegistryCatalog(providerRegistry, identityBindings), identityBindings),
				Owners:  identityOwners,
			})
			projectScopeResolver := workloadidentity.NewKCPProjectScopeResolver(bootstrapper)
			// The sweep is what collects an identity whose holder stopped
			// refreshing, and it also re-derives workload grants from the current
			// Project so revoked integrations lose RBAC without waiting for a pod
			// token refresh. Every replica runs one; each action is idempotent.
			go identity.NewReconciler(identity.ReconcilerOptions{
				Service:        identityService,
				WorkloadScopes: projectScopeResolver,
				Logger:         logger.WithName("scoped-identity"),
			}).Start(ctx)
			// Scoped provider identity requests authenticate against the exact
			// registered copy bound by their target workspace. Unscoped legacy
			// platform operations retain the heartbeat authenticator.
			providerIdentityAttestor, err := identity.NewBoundProviderAttestor(kcpConfig, providerRegistry, heartbeatAuthenticator)
			if err != nil {
				return fmt.Errorf("creating provider identity attestor: %w", err)
			}
			restapi.NewIdentityHandler(
				identityService,
				providerIdentityAttestor,
				logger.WithName("scoped-identity"),
			).Register(router)

			workloadHandler := workloadidentity.New(workloadidentity.Options{
				Attestor:      workloadAttestor,
				Issuer:        identityService,
				ScopeResolver: projectScopeResolver,
				Logger:        logger,
			})
			router.Handle(workloadidentity.PathExchange, workloadHandler).Methods(http.MethodPost)

			logger.Info("REST routes registered (Org/Workspace/Membership/User + ServiceAccount)")

			// Metering is a standalone deployment discovered through kcp, not
			// a provider: the hub learns where it is from the endpoints it
			// publishes in its workspace, gives every organization its billing
			// objects there, and lets the admin area read it.
			if s.opts.MeteringWorkspace != "" {
				d, err := metering.NewDiscovery(kcpConfig, s.opts.MeteringWorkspace, logger)
				if err != nil {
					logger.Error(err, "Metering discovery not started")
				} else {
					meteringDiscovery = d
					// The first look happens before the routes serve, so a
					// restart does not start with an answer nobody has given.
					meteringDiscovery.Refresh(ctx)
					go meteringDiscovery.Run(ctx)
					logger.Info("Metering discovery enabled", "workspace", s.opts.MeteringWorkspace, "defaultPlan", s.opts.MeteringDefaultPlan)
					// The free-organizations cap applies while a metering
					// deployment is discovered: without one there are no
					// allowances to multiply, and a hub whose metering
					// workspace is configured but empty caps nothing. Until
					// discovery has a definite answer the cap applies: a
					// hub that cannot reach kcp for a moment must not hand
					// out free organizations it would otherwise refuse.
					apiMgr.WithFreePlan(s.opts.MeteringDefaultPlan, func() bool {
						installed, known := meteringDiscovery.Installed()
						return installed || !known
					})
					// The admin plan route checks the plan it is handed
					// exists in the metering workspace; the free cap reads
					// each organization's plan from its Entitlement; the
					// organization billing routes read it and forward the
					// hosted flows.
					if store, err := metering.MeteringClient(kcpConfig, s.opts.MeteringWorkspace); err != nil {
						logger.Error(err, "Creating metering workspace client failed; plan assignment and billing are unavailable")
					} else {
						meteringStore = store
						apiMgr.WithOrgPlanSource(metering.EntitlementPlan(meteringDiscovery, store, logger.WithName("metering")))
						billing = metering.NewBilling(meteringDiscovery, store, logger.WithName("billing"))
						apiMgr.WithBilling(billing, s.opts.HubExternalURL)
					}
				}
			}
			// Platform-admin surface (/api/admin/*, portal /bonkers). Only
			// wired when --admin-users is set; gated so only allowlisted
			// identities pass. Onboards providers (workspace + SA + kubeconfig)
			// and surfaces users / orgs / providers / root identities.
			if len(s.opts.AdminUsers) > 0 {
				adminSet := buildAdminSet(logger, s.opts.AdminUsers)
				adminResolver := admin.UserResolverFunc(func(r *http.Request) (string, error) {
					return kcpProxy.IdentifyUser(r)
				})
				adminChecker := admin.AdminCheckerFunc(func(ctx context.Context, userName string) bool {
					if _, ok := adminSet[strings.ToLower(userName)]; ok {
						return true
					}
					u, err := userClient.Users().Get(ctx, userName, metav1.GetOptions{})
					if err != nil {
						return false
					}
					if _, ok := adminSet[strings.ToLower(u.Spec.Email)]; ok {
						return true
					}
					if _, ok := adminSet[strings.ToLower(u.Spec.RBACIdentity)]; ok {
						return true
					}
					return false
				})
				adminSvc := admin.NewService(kcpConfig, s.opts.HubExternalURL, s.opts.HubInternalURL, s.providerProvisionerOptions()...)
				adminSub := router.PathPrefix("/api/admin").Subrouter()
				adminSub.Use(admin.Middleware(adminResolver, adminChecker))
				adminHandler := admin.NewHandler(adminSvc, userClient, providerRegistry).
					WithSoftDeleteGracePeriod(s.opts.SoftDeleteGracePeriod)
				if meteringStore != nil {
					adminHandler.WithPlanLookup(metering.PlanExists(meteringDiscovery, meteringStore)).
						WithArchivedPlanLookup(metering.PlanIsArchived(meteringStore)).
						WithPlanAssignment(metering.AssignPlan(meteringDiscovery, meteringStore, logger.WithName("metering-admin"))).
						WithPlanReset(metering.ResetPlan(meteringDiscovery, meteringStore, s.opts.MeteringDefaultPlan, logger.WithName("metering-admin"))).
						WithDefaultPlanValidation(metering.ValidateDefaultPlan(meteringStore, s.opts.MeteringDefaultPlan))
				}
				adminHandler.Register(adminSub)
				// The admin area reads metering through this proxy.
				if meteringDiscovery != nil {
					h := metering.NewHandler(meteringDiscovery)
					// Plan and entitlement edits are written straight into
					// the metering workspace as kcp-admin.
					if c, err := metering.MeteringClient(kcpConfig, s.opts.MeteringWorkspace); err != nil {
						logger.Error(err, "Metering admin writes disabled")
					} else {
						h.WithWriter(metering.NewWriter(c, s.opts.MeteringDefaultPlan, admin.UserFromContext, logger.WithName("metering-admin")))
					}
					h.Register(adminSub)
				}
				// The fleet-wide provider-claims migration is the twin of the
				// per-workspace Enable flow, so it lives with it in restapi and
				// only borrows this subrouter's admin gate. See
				// pkg/hub/restapi/admin_provider_claims.go.
				apiHandler.RegisterAdmin(adminSub)
				logger.Info("Admin routes registered at /api/admin/* (gated by --admin-users)")
			}
		}
	}
	// The billing provider's webhook is served on every hub, kcp or not;
	// without metering the relay is nil and answers 503.
	registerBillingWebhook(router, billing)

	// 7. Create and start multicluster controllers (when kcp is configured)
	if kcpConfig != nil {
		// Initialize controller-runtime logger (bridges to klog).
		ctrl.SetLogger(klog.NewKlogr())

		scheme := NewScheme()

		// The multicluster providers watch APIExportEndpointSlices that live in
		// root:railgrid:system:controllers. Route through the front-proxy: it
		// resolves the workspace path and forwards to whichever shard hosts it
		// (multi-shard safe), and the shards accept the front-proxy client cert
		// for the shard-direct virtual-workspace endpoints advertised in
		// APIExportEndpointSlice.status.endpoints.
		providersConfig := rest.CopyConfig(kcpConfig)
		providersConfig.Host = apiurl.KCPClusterURL(providersConfig.Host, kcppaths.SystemControllers)

		// NOTE: the core.railgrid.ai merged-APIExport multicluster manager hosted
		// only edge reconcilers (scheduler / status / edge lifecycle-RBAC-mount-
		// token / mcpserver). All of those moved into the edges-connectivity and
		// edges-* providers, so the hub no longer runs a core.railgrid.ai manager.
		// Only the provider-catalog manager (below) remains.

		// Provider-catalog reconciler runs against a SECOND multicluster
		// manager bound to the providers.railgrid.ai APIExport. That
		// APIExport is intentionally absent from core.railgrid.ai (see
		// hack/gen-core-apiexport) so tenants cannot see or create catalog
		// entries. The hub binds it once in root:railgrid:providers (during
		// kcp bootstrap, ensureProvidersSelfBinding) and reconciles there.
		providersExportProvider, err := apiexportprovider.New(providersConfig, "providers.railgrid.ai", apiexportprovider.Options{Scheme: scheme})
		if err != nil {
			return fmt.Errorf("creating providers.railgrid.ai multicluster provider: %w", err)
		}
		providersMgr, err := mcmanager.New(providersConfig, providersExportProvider, manager.Options{
			Scheme:  scheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
		})
		if err != nil {
			return fmt.Errorf("creating providers multicluster manager: %w", err)
		}
		// The catalog controller maintains the registry and resolves workspace
		// cluster IDs for the Enable flow. The separate leader-only Provider
		// reconciler below provisions workspaces and credential Secrets;
		// each provider's init applies its schemas and APIExport.
		catalogReconciler, err := providers.SetupCatalogWithManager(providersMgr, providerRegistry, kcpConfig, providers.CatalogReconcilerOptions{
			HubExternalURL: s.opts.HubExternalURL,
			HubInternalURL: s.opts.HubInternalURL,
			// Org-owned providers are reached over their edge tunnel. The
			// adapter lives here because this is the only place that imports
			// both packages: pkg/hub/kcp deliberately does not depend on
			// pkg/hub/providers, so the two EdgeRoute types are mirrored rather
			// than shared, exactly as ProviderClaim is.
			EdgeRoutes: edgeRouteResolver{bootstrapper},
			// The catalog reconciler sweeps rotated-out provider credentials
			// once their grace period lapses, so it needs the same Provisioner
			// configuration as the paths that mint them.
			Provisioner: s.providerProvisionerOptions(),
		})
		if err != nil {
			return fmt.Errorf("setting up provider catalog controller: %w", err)
		}
		// A provider bundle can change behind spec.serving.ui.url without its version
		// changing (any image rebuild at the same chart version), and until the
		// next reconcile notices, the pin the portal holds refuses the bundle in
		// every browser. The UI proxy is the only component that sees the bytes
		// the browser gets, so it corrects the pin from what it actually served.
		uiProxy.SetMainJSIntegrityObserver(catalogReconciler)
		go func() {
			logger.Info("Starting providers multicluster manager")
			if err := providersMgr.Start(ctx); err != nil {
				logger.Error(err, "Providers multicluster manager failed")
			}
		}()

		// Everything below writes: it provisions workspaces, mints identities,
		// seeds organizations, and purges soft-deleted objects. Running it on
		// every replica of a scaled hub would mean N reconcilers racing on the
		// same objects, so it is gated behind a single lease.
		//
		// The catalog manager above is deliberately NOT gated: the registry it
		// maintains is request-path state, and a non-leader with an empty
		// routing table would 404 every provider request it served.
		// The anonymous instance report (docs/telemetry.md): one event a
		// day saying this installation exists. Leader-only, so a scaled hub
		// is still one report.
		var instanceReporter *telemetry.Reporter
		if instanceTelemetryOn {
			instanceReporter = telemetry.NewReporter(telemetry.NewUmamiSink(instanceTelemetry), telemetryInstanceID, pkgversion.Version,
				func(ctx context.Context) telemetry.Report {
					return s.telemetryReport(ctx, userClient, providerRegistry)
				})
			logger.Info("Anonymous instance report enabled; --telemetry-instance-report=false or --telemetry=false turns it off, see docs/telemetry.md",
				"url", instanceTelemetry.URL, "instanceID", telemetryInstanceID)
		}
		startLeaderOnlyControllers := func(ctx context.Context) {
			logger.Info("Elected leader; starting singleton controllers")
			if instanceReporter != nil {
				go instanceReporter.Run(ctx)
			}

			// MCPServer reconciler: MCPServer is a built-in, core-hosted provider —
			// its CRD is distributed to tenants via core.railgrid.ai, so we re-introduce
			// a core.railgrid.ai multicluster manager (removed in the edge extraction)
			// to run it. It provisions each server's identity across all tenant
			// workspaces. The aggregate serving lives in pkg/hub/mcpaggregate.
			coreExportProvider, err := apiexportprovider.New(providersConfig, "core.railgrid.ai", apiexportprovider.Options{Scheme: scheme})
			if err != nil {
				logger.Error(err, "Creating core.railgrid.ai multicluster provider failed")
				return
			}
			coreMgr, err := mcmanager.New(providersConfig, coreExportProvider, manager.Options{
				Controller: leaderelection.ControllerOptions(),
				Scheme:     scheme,
				Metrics:    metricsserver.Options{BindAddress: "0"},
			})
			if err != nil {
				logger.Error(err, "Creating core multicluster manager failed")
				return
			}
			if err := mcpserver.SetupWithManager(coreMgr, kcpConfig, s.opts.HubExternalURL, mcpProviderEnumerator, providerRegistry); err != nil {
				logger.Error(err, "Setting up mcpserver controller failed")
				return
			}
			// Binding-claims reconciler: keeps every tenant APIBinding's accepted
			// permission claims in step with the bound export. core.railgrid.ai
			// claims apis.kcp.io/apibindings, so this manager's virtual workspace
			// serves every tenant binding, and a CatalogEntry whose spec.requires
			// changed fans out through the registry's listener. Replaces the
			// per-rollout `claims/reaccept` call providers used to depend on.
			if err := providerclaims.SetupWithManager(coreMgr, &coreExportProvider.Clusters, bootstrapper, providerRegistry, hubaccess.NewStore(userClient)); err != nil {
				logger.Error(err, "Setting up provider binding-claims controller failed")
				return
			}

			// Provider provisioning reconciler: the declarative replacement for
			// the former admin "onboard" call. Provisions each provider's
			// sub-workspace + ServiceAccount + kubeconfig Secret, then binds the
			// CatalogEntry export into the sub-workspace so the provider
			// self-registers. Provider lives in its OWN APIExport
			// (admin.railgrid.ai), bound ONLY in root:railgrid:providers (so
			// a provider cannot create Provider objects from its own sub-workspace),
			// hence a separate multicluster manager bound to the admin export.
			adminExportProvider, err := apiexportprovider.New(providersConfig, "admin.railgrid.ai", apiexportprovider.Options{Scheme: scheme})
			if err != nil {
				logger.Error(err, "Creating admin.railgrid.ai multicluster provider failed")
				return
			}
			adminMgr, err := mcmanager.New(providersConfig, adminExportProvider, manager.Options{
				Controller: leaderelection.ControllerOptions(),
				Scheme:     scheme,
				Metrics:    metricsserver.Options{BindAddress: "0"},
			})
			if err != nil {
				logger.Error(err, "Creating admin multicluster manager failed")
				return
			}
			if err := providers.SetupProviderWithManager(adminMgr, kcpConfig, providers.CatalogReconcilerOptions{
				HubExternalURL: s.opts.HubExternalURL,
				HubInternalURL: s.opts.HubInternalURL,
				Provisioner:    s.providerProvisionerOptions(),
			}); err != nil {
				logger.Error(err, "Setting up provider provisioning controller failed")
				return
			}
			// Platform services that are not providers get their workspace under
			// root:railgrid:system the same declarative way, from a
			// SystemWorkspace object.
			if err := providers.SetupSystemWorkspaceWithManager(adminMgr, kcpConfig, providers.CatalogReconcilerOptions{
				HubExternalURL: s.opts.HubExternalURL,
				HubInternalURL: s.opts.HubInternalURL,
				Provisioner:    s.providerProvisionerOptions(),
			}); err != nil {
				logger.Error(err, "Setting up system workspace provisioning controller failed")
				return
			}
			// Every platform provider workspace gets a binding to metering's
			// provider export, so the provider can emit UsageRecords; gated on
			// metering being discovered, a no-op until then.
			if meteringDiscovery != nil {
				if err := metering.SetupProviderReconciler(adminMgr, metering.ProviderOptions{
					Discovery:  meteringDiscovery,
					Workspaces: metering.WorkspaceClients(kcpConfig),
					Logger:     logger.WithName("metering-provider-binding"),
				}); err != nil {
					logger.Error(err, "Setting up metering provider binding controller failed")
					return
				}
			}

			// Workspace seeds: backend functionality every tenant workspace gets
			// without an Enable step. The admin manager serves the WorkspaceSeed
			// objects; the core manager engages every tenant workspace and is
			// where each one is brought to the accepted seeds.
			seedStore := workspaceseeds.NewStore()
			if err := workspaceseeds.SetupSeedsWithManager(adminMgr, seedStore); err != nil {
				logger.Error(err, "Setting up workspace seed controller failed")
				return
			}
			if err := workspaceseeds.SetupWorkspacesWithManager(coreMgr, &coreExportProvider.Clusters, bootstrapper, seedStore); err != nil {
				logger.Error(err, "Setting up workspace seed apply controller failed")
				return
			}

			// Organization bootstrap controller — runs against root:railgrid:users
			// where the User and (companion) Organization CRs live. This is a
			// single-cluster controller-runtime manager, separate from the
			// multicluster managers above which serve the kcp-tenant fleet.
			orgMgr, err := organization.NewManager(bootstrapper.UsersConfig(), scheme)
			if err != nil {
				logger.Error(err, "Creating organization manager failed")
				return
			}
			if err := organization.SetupWithManager(orgMgr, bootstrapper); err != nil {
				logger.Error(err, "Setting up organization bootstrap controller failed")
				return
			}
			// Installer cleanup watches organization/provider Workspaces and the
			// selected Edge's Jobs and Pods. It runs under the same leader term,
			// so completed attempts are reclaimed without any browser polling.
			if providerInstaller != nil {
				if err := providerinstall.SetupCleanupController(orgMgr, providerInstaller); err != nil {
					logger.Error(err, "Setting up provider installation cleanup failed")
					return
				}
			}
			// Every organization gets its own billing objects in the metering
			// workspace (Account, Entitlement on spec.plan or the default
			// plan, MembershipReport); nothing happens until metering is
			// discovered.
			if meteringDiscovery != nil {
				meteringClient, err := metering.MeteringClient(kcpConfig, s.opts.MeteringWorkspace)
				if err != nil {
					logger.Error(err, "Creating metering workspace client failed")
					return
				}
				if err := metering.SetupOrganizationReconciler(orgMgr, metering.OrganizationOptions{
					Discovery:   meteringDiscovery,
					Metering:    meteringClient,
					Workspaces:  metering.WorkspaceClients(kcpConfig),
					DefaultPlan: s.opts.MeteringDefaultPlan,
					Logger:      logger.WithName("metering-organization"),
				}); err != nil {
					logger.Error(err, "Setting up metering organization controller failed")
					return
				}
			}

			// Soft-delete reconciler — roadmap step 8 (docs/organizations.md
			// O-8 + O-13). Separate manager from the bootstrap one so a
			// soft-delete crash doesn't take the bootstrap workqueue down.
			softdeleteMgr, err := softdelete.NewManager(bootstrapper.UsersConfig(), scheme)
			if err != nil {
				logger.Error(err, "Creating soft-delete manager failed")
				return
			}
			var softdeleteOpts []softdelete.Option
			if workspaceNotifier != nil {
				softdeleteOpts = append(softdeleteOpts, softdelete.WithWorkspaceObserver(workspaceNotifier.Notify))
			}
			if err := softdelete.SetupWithManager(softdeleteMgr, bootstrapper, s.opts.SoftDeleteGracePeriod, softdeleteOpts...); err != nil {
				logger.Error(err, "Setting up soft-delete reconciler failed")
				return
			}

			// Membership-index invariant reconciler — heals UMIs where a
			// workspace-scope row has no org-scope row (the stranded-user
			// state: granted a workspace they can never navigate to because
			// the org switcher only lists org-scope rows). The REST layer
			// writes both rows on the happy path; this converges everything
			// else — crashes between the dual writes, rows written by older
			// hubs, drift. Own manager for the same isolation reason as
			// soft-delete.
			umiMgr, err := membershipindex.NewManager(bootstrapper.UsersConfig(), scheme)
			if err != nil {
				logger.Error(err, "Creating membership-index manager failed")
				return
			}
			if err := membershipindex.SetupWithManager(umiMgr, bootstrapper); err != nil {
				logger.Error(err, "Setting up membership-index reconciler failed")
				return
			}

			// Expired sessions and authorization codes are already refused on
			// read; this only reclaims their storage, so one sweeper is enough.
			if len(sharedStores) > 0 {
				go sharedstore.RunGC(ctx, sharedStoreGCInterval, sharedStores...)
			}

			managers := map[string]interface{ Start(context.Context) error }{
				"core multicluster (mcpserver)": coreMgr,
				"admin multicluster":            adminMgr,
				"organization bootstrap":        orgMgr,
				"soft-delete":                   softdeleteMgr,
				"membership-index invariants":   umiMgr,
			}
			if appAccessGrantHandler != nil {
				// Reads never migrate grants. A separate leader-only catalog
				// manager discovers each Infrastructure export and replays its
				// managed Instances through an idempotent migration reconciler.
				// Keep this optional manager's setup failures independent of
				// the core and tenancy controllers above.
				migrationMgr, err := newAppAccessGrantMigrationManager(ctx, providersConfig, kcpConfig, scheme, appAccessGrantHandler)
				if err != nil {
					logger.Error(err, "App-access grant migration controller unavailable")
				} else {
					managers["app-access grant migration"] = migrationMgr
				}
			}
			var wg sync.WaitGroup
			for name, mgr := range managers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					logger.Info("Starting manager", "manager", name)
					if err := mgr.Start(ctx); err != nil {
						logger.Error(err, "Manager failed", "manager", name)
					}
				}()
			}
			// Block until leadership ends so the lease is not released while
			// these managers are still draining.
			wg.Wait()
		}

		leaseConfig := rest.CopyConfig(kcpConfig)
		leaseConfig.Host = apiurl.KCPClusterURL(leaseConfig.Host, kcppaths.SystemControllers)
		go func() {
			if err := leaderelection.Run(ctx, leaderelection.Options{
				Config:    leaseConfig,
				Namespace: kcp.HubSystemNamespace,
				Name:      controllerLeaseName,
			}, startLeaderOnlyControllers); err != nil {
				logger.Error(err, "Controller leader election failed; singleton controllers are not running")
			}
		}()
	}

	// Portal: serve Vue.js SPA under /ui. Two modes:
	//   1. --portal-dev-url set → reverse-proxy /ui/* to the Vite dev server
	//      (hot reload, no rebuild); takes precedence over embedded dist.
	//   2. Built with -tags portal_embed → serve embedded portal/dist via the
	//      SPA handler returned by registerPortalRoutes.
	// Static asset mux routes are only registered for the embedded mode; in dev
	// proxy mode the proxy handles everything under /ui/.
	var portalSPA http.Handler
	portalAvailable := false
	if s.opts.PortalDevURL != "" {
		devTarget, err := url.Parse(s.opts.PortalDevURL)
		if err != nil {
			return fmt.Errorf("parsing --portal-dev-url: %w", err)
		}
		devProxy := &httputil.ReverseProxy{
			Director: func(req *http.Request) {
				req.URL.Scheme = devTarget.Scheme
				req.URL.Host = devTarget.Host
				req.Host = devTarget.Host
				// Forward paths unchanged — Vite is configured with
				// base=/ui/ so it already expects /ui/*.
			},
		}
		portalSPA = WithPortalSecurityHeaders(devProxy, s.opts.PortalFrameSources...)
		portalAvailable = true
		logger.Info("Portal dev proxy enabled", "target", s.opts.PortalDevURL)
	} else if h, portalErr := registerPortalRoutes(router, s.opts.PortalFrameSources...); portalErr != nil {
		logger.Info("Portal not available", "reason", portalErr.Error())
	} else {
		portalSPA = h
		portalAvailable = true
		logger.Info("Portal routes registered at /ui/")
	}

	// Redirect / → /ui/ when portal is available, otherwise it's a 404.
	if portalAvailable {
		portalSPA = normalizePortalRoot(portalSPA)
		router.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/ui/", http.StatusFound)
		})
		// Now that the portal handler exists, wire it into the UI proxy so
		// hard refreshes of /ui/providers/{name}/<spa-route> fall through to
		// the SPA instead of being served by the provider's raw HTTP server.
		uiProxy.SetFallback(portalSPA)
	}

	// 8. Swap the HTTP server handler from the early bootstrap mux to the full
	// router now that initialisation is complete.
	// Routing order:
	//   1. Explicit mux routes (auth, services, healthz, assets, favicon)
	//   2. kcpProxy for API paths (/clusters/, /apis/, /api/)
	//   3. Portal SPA catch-all (if embedded)
	//   4. 404
	fullHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 1. Explicit routes.
		var match mux.RouteMatch
		matched := router.Match(r, &match)
		if matched && match.MatchErr == nil {
			router.ServeHTTP(w, r)
			return
		}
		// 2. kcp API paths — forwarded to kcp byte-for-byte; kcp
		//    authenticates the bearer and authorizes with its own RBAC.
		//  - /clusters/<cluster>/...          user kubeconfig / kubectl-ws
		//  - /api, /apis and anything under them, which kcp answers itself
		//  - /services/apiexport/...          APIExport virtual workspace, so a
		//    provider running outside the platform can watch its own export.
		//    Reached only after the explicit routes above declined it, so the
		//    hub's own /services/ handlers keep precedence.
		if kcpProxy != nil {
			if isKCPAPIPath(r.URL.Path) {
				kcpAPIHandler.ServeHTTP(w, r)
				return
			}
		}
		// 3. Portal SPA — only for /ui/ paths.
		if portalSPA != nil && (r.URL.Path == "/ui" || strings.HasPrefix(r.URL.Path, "/ui/")) {
			portalSPA.ServeHTTP(w, r)
			return
		}
		// 4. Nothing matched.
		http.NotFound(w, r)
	})
	delegate.set(fullHandler)
	logger.Info("Full HTTP handler installed; server is ready")

	// Wait for either HTTP server error, kcp error, or context cancellation.
	select {
	case err := <-httpErrCh:
		if err != nil {
			return fmt.Errorf("HTTP server error: %w", err)
		}
	case err := <-kcpErrCh:
		return fmt.Errorf("embedded kcp server failed: %w", err)
	case err := <-providerRelayErrCh:
		if err != nil {
			return fmt.Errorf("provider relay failed: %w", err)
		}
	case <-ctx.Done():
		// Wait for HTTP server to finish shutting down.
		<-httpErrCh
	}

	return nil
}

// providerProvisionerOptions is the one place the hub's provider-credential
// policy is turned into Provisioner options. Every path that creates a provider
// ServiceAccount — admin onboarding, the Provider reconciler, org-owned
// registration — and the catalog reconciler that sweeps rotated credentials go
// through it, so they cannot disagree about which role a provider is bound to.
// telemetryInstanceSeedGVR is the kcp LogicalCluster, whose UID in the users
// workspace seeds the anonymous instance ID (telemetry.InstanceID).
var telemetryInstanceSeedGVR = schema.GroupVersionResource{Group: "core.kcp.io", Version: "v1alpha1", Resource: "logicalclusters"}

// telemetryReport gathers what the anonymous instance report carries. What it
// cannot read it leaves unknown: the report matters more than its labels.
func (s *Server) telemetryReport(ctx context.Context, users *railgridclient.Client, registry *providers.Registry) telemetry.Report {
	report := telemetry.Report{KCP: "external", Organizations: -1, Users: -1}
	if s.opts.EmbeddedKCP {
		report.KCP = "embedded"
	}
	switch oidc, static := s.opts.IDPIssuerURL != "", len(s.opts.StaticAuthTokens) > 0; {
	case oidc && static:
		report.Auth = "oidc+static"
	case oidc:
		report.Auth = "oidc"
	case static:
		report.Auth = "static"
	}
	if list, err := users.Users().List(ctx, metav1.ListOptions{}); err == nil {
		report.Users = len(list.Items)
	}
	if list, err := users.Organizations().List(ctx, metav1.ListOptions{}); err == nil {
		report.Organizations = 0
		for i := range list.Items {
			// A personal organization is its user, counted above.
			if !list.Items[i].Spec.Personal {
				report.Organizations++
			}
		}
	}
	for _, p := range registry.List() {
		if p.OrgUUID == "" {
			report.Providers = append(report.Providers, p.Name)
		}
	}
	return report
}

func (s *Server) providerProvisionerOptions() []providers.ProvisionerOption {
	return []providers.ProvisionerOption{
		providers.WithWorkspaceClusterAdmin(s.opts.ProviderWorkspaceClusterAdmin),
		providers.WithProviderKubeconfigTLS(s.opts.ProviderCAFile, s.opts.DevMode),
	}
}

func (s *Server) buildRestConfig() (*rest.Config, error) {
	if s.opts.Kubeconfig != "" {
		return clientcmd.BuildConfigFromFlags("", s.opts.Kubeconfig)
	}
	if s.opts.ExternalKCPKubeconfig != "" {
		return clientcmd.BuildConfigFromFlags("", s.opts.ExternalKCPKubeconfig)
	}
	// Try in-cluster config
	config, err := rest.InClusterConfig()
	if err != nil {
		// Fall back to default kubeconfig
		loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
		configOverrides := &clientcmd.ConfigOverrides{}
		kubeConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, configOverrides)
		return kubeConfig.ClientConfig()
	}
	return config, nil
}

// delegatingHandler is a thread-safe HTTP handler that delegates to an inner
// handler. The inner handler can be swapped atomically (set) to allow the HTTP
// server to start serving basic health probes before the full handler stack is
// ready, and then upgrade seamlessly once initialisation completes.
type delegatingHandler struct {
	mu      sync.RWMutex
	current http.Handler
}

func (d *delegatingHandler) set(h http.Handler) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.current = h
}

func (d *delegatingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.RLock()
	h := d.current
	d.mu.RUnlock()
	if h == nil {
		http.Error(w, "server initialising", http.StatusServiceUnavailable)
		return
	}
	h.ServeHTTP(w, r)
}

// KubernetesMCP + LinuxMCP default-creation helpers were removed when
// the dedicated per-kind CRDs were collapsed into the MCPServer
// aggregate. Per-tenant default MCPServer creation lives in
// pkg/hub/kcp/bootstrap.go (EnsureDefaultMCPServer).

// buildAdminSet normalizes --admin-users into the lower-cased set the admin
// checker matches User names, emails and RBAC identities against.
func buildAdminSet(logger klog.Logger, entries []string) map[string]struct{} {
	adminSet := make(map[string]struct{}, len(entries))
	for _, a := range entries {
		a = strings.ToLower(strings.TrimSpace(a))
		// An empty entry (e.g. a trailing comma) would match every User
		// without an email, which includes every static-token user.
		if a == "" {
			continue
		}
		// The retired form embeds the token, so the entry itself is
		// deliberately not logged.
		if strings.HasPrefix(a, "static-") && strings.HasSuffix(a, "@railgrid.local") {
			logger.Error(nil, "--admin-users entry uses the retired static-token email form (static-<token>@railgrid.local) and matches no user; use the token's RBAC identity (railgrid:static:<hash>) instead")
		}
		adminSet[a] = struct{}{}
	}
	return adminSet
}

// isKCPAPIPath reports whether path is a kcp API request the hub relays
// unchanged. The bare /api and /apis discovery roots count: client-go's REST
// mapper lists API groups from them before any resource request, so a provider
// controller behind the hub cannot start without them.
func isKCPAPIPath(path string) bool {
	return path == "/api" || path == "/apis" ||
		strings.HasPrefix(path, "/clusters/") ||
		strings.HasPrefix(path, "/apis/") ||
		strings.HasPrefix(path, "/api/") ||
		strings.HasPrefix(path, apiurl.PathPrefixAPIExportVW+"/")
}

// installPermissionClaimPolicy builds the discovery and dynamic clients the
// PermissionClaimPolicy apply needs and hands them to the bootstrap package.
//
// The target workspace is NOT settled (kcp-dev/kcp#4385 keeps the object in a
// shard-local system workspace reached through the admin virtual workspace), so
// the config comes from bootstrap.PermissionClaimPolicyTargetConfig — the one
// documented place that decision has to be made once the API exists.
func installPermissionClaimPolicy(ctx context.Context, kcpConfig *rest.Config) error {
	config := bootstrap.PermissionClaimPolicyTargetConfig(kcpConfig)
	if config == nil {
		return nil
	}
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return fmt.Errorf("creating discovery client: %w", err)
	}
	dynamicClient, err := dynamic.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("creating dynamic client: %w", err)
	}
	return bootstrap.InstallPermissionClaimPolicy(ctx, discoveryClient, dynamicClient)
}
