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
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	pkgversion "github.com/railgrid/railgrid/pkg/version"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	"github.com/railgrid/railgrid/pkg/hub/controllers/addonrequest"
	"github.com/railgrid/railgrid/pkg/hub/controllers/addonrequirements"
	"github.com/railgrid/railgrid/pkg/hub/controllers/addonroles"
	managementctrl "github.com/railgrid/railgrid/pkg/hub/controllers/management"
	"github.com/railgrid/railgrid/pkg/hub/controllers/membershipindex"
	meteringctrl "github.com/railgrid/railgrid/pkg/hub/controllers/metering"
	"github.com/railgrid/railgrid/pkg/hub/controllers/organization"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
	"github.com/railgrid/railgrid/pkg/hub/metering"
	"github.com/railgrid/railgrid/pkg/hub/notifications"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
	"github.com/railgrid/railgrid/pkg/util/sharedstore"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/authentication"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/extensions"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/management"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/mcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/portal"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy"
)

const (
	// controllerLeaseName is the Lease every hub replica campaigns for before
	// running the singleton (write-side) controllers. One lease covers all of
	// them: they are started and stopped as a unit, so splitting the lock per
	// manager would only add failure modes.
	controllerLeaseName = "railgrid-hub-controllers"
)

// Server is the railgrid hub server orchestrator.
type Server struct {
	opts *Options
	// billing is the seam to the metering platform service's billing.
	billing *metering.Billing
	// clientIP resolves the caller's address from trusted proxy headers.
	clientIP func(*http.Request) string
	// servingCertMu serializes self-signed cert generation shared by
	// runRootAPIServer and runWebServer when no serving cert flags are set.
	servingCertMu sync.Mutex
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
		"version", pkgversion.Version, "gitCommit", pkgversion.GitCommit, "buildDate", pkgversion.BuildDate,
		"listenAddr", s.opts.ListenAddr,
		"webListenAddr", s.opts.WebListenAddr,
		"externalURL", s.opts.ExternalURL,
		"apiURL", s.opts.APIURL,
		"embeddedKCP", s.opts.EmbeddedKCP,
	)
	if !s.opts.EmbeddedKCP && s.opts.ExternalKCPKubeconfig == "" {
		return fmt.Errorf("the hub needs kcp: set --embedded-kcp or --external-kcp-kubeconfig")
	}
	if s.opts.DefaultOrgsPerUser <= 0 {
		return fmt.Errorf("--default-orgs-per-user must be positive, got %d", s.opts.DefaultOrgsPerUser)
	}
	if s.opts.FreeOrgsPerUser < 0 {
		return fmt.Errorf("--free-orgs-per-user must be zero or positive, got %d", s.opts.FreeOrgsPerUser)
	}
	if s.opts.FreeOrgMembers < 0 {
		return fmt.Errorf("--free-org-members must be zero or positive, got %d", s.opts.FreeOrgMembers)
	}
	if len(s.opts.StaticAuthTokens) == 0 && s.opts.IDPIssuerURL == "" {
		return fmt.Errorf("the hub needs an authentication method: set --idp-issuer-url or --static-auth-token")
	}
	consoleOrigin, err := originOf(s.opts.ExternalURL)
	if err != nil {
		return fmt.Errorf("--external-url: %w", err)
	}
	if _, err := originOf(s.opts.APIURL); err != nil {
		return fmt.Errorf("--api-url: %w", err)
	}
	if err := s.opts.validateAdminKubeconfigOptions(); err != nil {
		return err
	}
	if err := s.opts.Telemetry.Validate(); err != nil {
		return err
	}
	notifier, err := notifications.NewDispatcher(s.opts.Notifications, nil)
	if err != nil {
		return fmt.Errorf("configuring notifications webhook: %w", err)
	}
	// Reverse proxies whose X-Forwarded-For the pre-auth rate limiters may
	// believe. Empty means every request is keyed on its connection peer; a
	// hub behind a proxy then throttles all clients as one address, which is
	// the safe way to be misconfigured (see proxy.ClientIP).
	trustedProxies, err := ratelimit.ParseTrustedProxyCIDRs(s.opts.TrustedProxyCIDRs)
	if err != nil {
		return fmt.Errorf("--trusted-proxy-cidrs: %w", err)
	}
	if s.opts.EmbeddedKCP {
		// Embedded kcp forwards to the hub over loopback.
		trustedProxies = append(trustedProxies, netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"))
	}
	if len(trustedProxies) > 0 {
		logger.Info("Trusting X-Forwarded-For from proxies", "cidrs", trustedProxies)
	} else {
		logger.Info("No --trusted-proxy-cidrs configured; rate limits key on the connection peer and ignore proxy headers")
	}
	s.clientIP = func(r *http.Request) string { return ratelimit.ClientIP(r, trustedProxies) }

	// Prometheus metrics for every manager in this process, on their own
	// cluster-internal listener (never the serving port).
	go serveMetrics(ctx, s.opts.MetricsListenAddr)

	backendURL, err := s.opts.backendURL()
	if err != nil {
		return err
	}

	// kcpErrCh receives errors from the embedded kcp server goroutine.
	kcpErrCh := make(chan error, 1)

	var kcpConfig *rest.Config
	// kcpShardsCA is the certificate authority kcp's shards serve with, from
	// the kubeconfig the hub reaches kcp through. Add-on servers get it in
	// their kubeconfig: they watch their APIExport at each shard's own
	// address. Empty when that kubeconfig names none.
	var kcpShardsCA []byte
	if s.opts.EmbeddedKCP {
		kcpRootDir := s.opts.KCPRootDir
		if kcpRootDir == "" {
			kcpRootDir = filepath.Join(s.opts.DataDir, "kcp")
		}
		batteries := []string{"admin", "user"}
		if s.opts.KCPBatteriesInclude != "" {
			batteries = strings.Split(s.opts.KCPBatteriesInclude, ",")
		}
		// kcp is the API: its built-in proxy forwards the hub's virtual
		// workspace paths to this process, and the console, served on the
		// hub's own address, calls it across origins.
		mappingsFile := filepath.Join(kcpRootDir, "hub-mappings.yaml")
		if err := writeMappings(mappingsFile, backendURL); err != nil {
			return fmt.Errorf("writing kcp proxy mappings: %w", err)
		}
		embeddedKCP := kcp.NewEmbeddedKCP(kcp.EmbeddedKCPOptions{
			MappingsFile:             mappingsFile,
			CORSAllowedOrigins:       []string{"^" + regexp.QuoteMeta(consoleOrigin) + "$"},
			RootDir:                  kcpRootDir,
			SecurePort:               s.opts.KCPSecurePort,
			EtcdClientPort:           s.opts.KCPEtcdClientPort,
			EtcdPeerPort:             s.opts.KCPEtcdPeerPort,
			BindAddress:              s.opts.KCPBindAddress,
			BatteriesInclude:         batteries,
			TLSCertFile:              s.opts.KCPTLSCertFile,
			AddonClientCertFile:      s.opts.KCPAddonClientCertFile,
			AddonClientKeyFile:       s.opts.KCPAddonClientKeyFile,
			AddonCAFile:              s.opts.KCPAddonCAFile,
			TLSKeyFile:               s.opts.KCPTLSKeyFile,
			ShardExternalURL:         s.opts.KCPShardExternalURL,
			ShardVirtualWorkspaceURL: s.opts.KCPShardVirtualWorkspaceURL,
			AdmissionConfigFile:      s.opts.KCPAdmissionConfigFile,
			AuditPolicyFile:          s.opts.KCPAuditPolicyFile,
			AuditWebhookConfigFile:   s.opts.KCPAuditWebhookConfigFile,
			StaticAuthTokens:         s.opts.StaticAuthTokens,
			// Wire OIDC into kcp so it authenticates the user tokens the proxy
			// forwards. The default username mapping matches
			// User.Spec.RBACIdentity issued by the auth handler, so workspace
			// RBAC bindings apply.
			OIDCIssuerURL: s.opts.IDPIssuerURL,
			OIDCClientID:  s.opts.IDPClientID,
			OIDCCAFile:    s.opts.IDPCAFile,
		})

		go func() {
			if err := embeddedKCP.Run(ctx); err != nil {
				logger.Error(err, "Embedded kcp server failed")
				kcpErrCh <- err
			}
		}()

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
			kcpConfig, err = clientcmd.BuildConfigFromFlags("", embeddedKCP.AdminKubeconfigPath())
			if err != nil {
				return fmt.Errorf("loading embedded kcp admin kubeconfig: %w", err)
			}
		}
		if err := s.publishAdminKubeconfig(ctx, embeddedKCP.AdminKubeconfigPath()); err != nil {
			return err
		}
		// The loopback config has no certificate authority, and kcp's own
		// admin kubeconfig names its serving certificate in place of one:
		// pinned, it stops verifying once the certificate is re-issued. The
		// CA that signed it (--kcp-admin-kubeconfig-ca-file, which the
		// operator gives) is preferred.
		if s.opts.KCPAdminKubeconfigCAFile != "" {
			if kcpShardsCA, err = os.ReadFile(s.opts.KCPAdminKubeconfigCAFile); err != nil {
				return fmt.Errorf("--kcp-admin-kubeconfig-ca-file: %w", err)
			}
		} else {
			adminConfig, err := clientcmd.BuildConfigFromFlags("", embeddedKCP.AdminKubeconfigPath())
			if err != nil {
				return fmt.Errorf("loading embedded kcp admin kubeconfig: %w", err)
			}
			if kcpShardsCA, err = servingCA(adminConfig); err != nil {
				return fmt.Errorf("reading embedded kcp's certificate authority: %w", err)
			}
		}
	} else {
		kcpConfig, err = clientcmd.BuildConfigFromFlags("", s.opts.ExternalKCPKubeconfig)
		if err != nil {
			return fmt.Errorf("building kcp rest config: %w", err)
		}
		if kcpShardsCA, err = servingCA(kcpConfig); err != nil {
			return fmt.Errorf("reading kcp's certificate authority: %w", err)
		}
		logger.Info("External kcp must forward the hub's virtual workspaces (see `railgrid-hub mappings`) and allow the console's origin (--cors-allowed-origins)",
			"paths", virtualWorkspacePrefixes, "backend", backendURL, "consoleOrigin", consoleOrigin)
	}

	// Bootstrap the kcp workspace hierarchy, the platform APIExports and the
	// WorkspaceTypes. Retried: sibling replicas bootstrap the same idempotent
	// objects concurrently, so a lost write race is transient, not fatal.
	bootstrapper := kcp.NewBootstrapper(kcpConfig, s.opts.CoreAddons)
	if err := runStartupStepWithRetry(ctx, startupRetryPolicy{
		Name:      "bootstrap kcp",
		Interval:  5 * time.Second,
		Timeout:   10 * time.Minute,
		Retryable: isRetriableKCPBootstrapError,
	}, bootstrapper.Bootstrap); err != nil {
		return fmt.Errorf("bootstrapping kcp: %w", err)
	}

	// User, Organization and UserMembershipIndex objects live in
	// root:railgrid:system:tenants.
	tenancyClientset, err := versioned.NewForConfig(bootstrapper.UsersConfig())
	if err != nil {
		return fmt.Errorf("creating tenancy client: %w", err)
	}
	userClient := tenancyClientset.TenantsV1alpha1()

	// Railgrid Auth's keys live in the hub's own workspace, shared by every
	// replica.
	identityKeys, err := authentication.NewKCPIdentityKeys(bootstrapper.ControllersConfig())
	if err != nil {
		return fmt.Errorf("creating the app identity key store: %w", err)
	}
	var (
		deviceStore     *sharedstore.Store
		authDeviceStore authentication.DeviceStore
	)
	if s.opts.IDPIssuerURL != "" {
		deviceStore, err = sharedstore.New(bootstrapper.ControllersConfig(), kcp.HubSystemNamespace, "railgrid-device-login")
		if err != nil {
			return fmt.Errorf("creating shared device login store: %w", err)
		}
		authDeviceStore = deviceStore
	}
	// The hub's keys (Railgrid Auth's, and the one Tokens are marked with)
	// are created here, before anything reads them: the first replica to
	// start writes fresh keys and every other one finds them. The leader
	// makes one that is deleted later again (addonroles.Options.Keys).
	hubKeys := map[string]func(context.Context) error{
		authentication.IdentityKeysSecretName: identityKeys.Ensure,
		kcp.TokenMarkKeySecret:                bootstrapper.EnsureTokenMarkKey,
		kcp.AddonUIKeySecret:                  bootstrapper.EnsureAddonUIKey,
		kcp.InviteKeySecret:                   bootstrapper.EnsureInviteKey,
	}
	if err := runStartupStepWithRetry(ctx, startupRetryPolicy{
		Name:      "ensure the hub's keys",
		Interval:  5 * time.Second,
		Timeout:   5 * time.Minute,
		Retryable: isRetriableKCPBootstrapError,
	}, func(ctx context.Context) error {
		for _, ensure := range hubKeys {
			if err := ensure(ctx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("ensuring the hub's keys: %w", err)
	}

	// Telemetry: console relay (optional) and daily anonymous instance report
	// (tagged releases only).
	telemetryCfg := s.opts.Telemetry
	telemetryCfg.Version = pkgversion.Version
	if extURL, parseErr := url.Parse(s.opts.ExternalURL); parseErr == nil {
		telemetryCfg.Hostname = extURL.Hostname()
	}
	consoleDest, consoleEnabled := telemetryCfg.Console()
	instancesDest, instancesEnabled := telemetryCfg.Instances()
	var instanceID string
	if (consoleEnabled && consoleDest.Anonymous) || instancesEnabled {
		var seed string
		if seedErr := runStartupStepWithRetry(ctx, startupRetryPolicy{
			Name:      "read installation seed for anonymous telemetry",
			Interval:  2 * time.Second,
			Timeout:   30 * time.Second,
			Retryable: isRetriableKCPBootstrapError,
		}, func(ctx context.Context) error {
			var err error
			seed, err = bootstrapper.InstanceSeed(ctx)
			return err
		}); seedErr != nil {
			logger.Info("Could not read installation seed for anonymous telemetry", "err", seedErr.Error())
		} else {
			instanceID = telemetry.InstanceID(seed)
			if consoleDest.Anonymous {
				consoleDest.Hostname = instanceID
			}
			instancesDest.Hostname = instanceID
		}
	}
	var (
		telemetryRelay *telemetry.Relay
		recorder       telemetry.Recorder
	)
	if consoleEnabled && (!consoleDest.Anonymous || instanceID != "") {
		telemetryRelay = telemetry.NewRelay(telemetry.NewUmamiSink(consoleDest), s.clientIP)
		if consoleDest.Anonymous {
			telemetryRelay.Anonymous(instanceID)
		}
		go telemetryRelay.Run(ctx)
		recorder = telemetryRelay
		logger.Info("Console telemetry enabled", "url", consoleDest.URL, "anonymous", consoleDest.Anonymous)
	}

	// Notifications: optional signed outbound webhook for lifecycle events
	// such as member.invited. Wait for the bounded shutdown drain before exiting.
	notifierCtx, cancelNotifier := context.WithCancel(ctx)
	var notifierDone chan struct{}
	if notifier != nil {
		notifierDone = make(chan struct{})
		go func() {
			defer close(notifierDone)
			notifier.Run(notifierCtx)
		}()
		logger.Info("Notification webhook enabled", "url", s.opts.Notifications.SanitizedURL())
	}
	defer func() {
		cancelNotifier()
		if notifierDone != nil {
			<-notifierDone
		}
	}()

	// Authentication virtual workspace: login.
	authVW, err := authentication.New(ctx, authentication.Options{
		ExternalURL: s.opts.ExternalURL,
		APIURL:      s.opts.APIURL,
		OIDC: authentication.OIDCConfig{
			IssuerURL:                s.opts.IDPIssuerURL,
			BrowserAuthURL:           s.opts.IDPBrowserAuthURL,
			ClientID:                 s.opts.IDPClientID,
			LinkVerifiedEmailIssuers: s.opts.IDPLinkVerifiedEmailIssuers,
		},
		StaticTokens:        s.opts.StaticAuthTokens,
		DisableTokenLogin:   s.opts.DisableTokenLogin,
		TrustedProxies:      trustedProxies,
		DevMode:             s.opts.DevMode,
		DeviceStore:         authDeviceStore,
		Telemetry:           recorder,
		InviteKey:           bootstrapper.InviteKey,
		InviteEmailDelivery: notifier.Enabled(),
		// A person signed in to the console signed in to a private app; the
		// infrastructure add-on, which runs the apps, asks for its browser
		// sign-ins.
		Apps: authentication.NewAppAccess(authentication.AppAccessOptions{
			KCP:           authentication.NewKCPApps(kcpConfig),
			ExternalURL:   s.opts.APIURL,
			ConsoleURL:    s.opts.ExternalURL,
			HandoffIssuer: appHandoffIssuer(s.opts.CoreAddons),
			// An app's own sign-in of its users (Railgrid Auth).
			IdentityIssuer:   authentication.IdentityIssuer(s.opts.APIURL),
			IdentityKeys:     identityKeys,
			IdentityAccounts: authentication.TenancyIdentityAccounts(userClient),
		}),
	}, userClient)
	if err != nil {
		return fmt.Errorf("creating authentication virtual workspace: %w", err)
	}
	// Tenancy virtual workspace: Organizations, Workspaces, Memberships and
	// Users as resources.
	// The metering platform service's workspace. It is there only once a
	// platform manager has installed metering; everything that uses this
	// client checks.
	meteringClient, err := dynamic.NewForConfig(bootstrapper.MeteringConfig())
	if err != nil {
		return fmt.Errorf("creating metering client: %w", err)
	}
	// Billing: an organization's plan, limits and usage as its members see
	// them, the payment provider's hosted pages, and its webhook.
	s.billing = metering.NewBilling(metering.NewDiscovery(meteringClient), meteringClient, logger.WithName("billing"))
	tenancyManager := tenancy.NewManager(userClient, bootstrapper).
		WithOrgsPerUser(s.opts.DefaultOrgsPerUser).
		WithFreeOrganizations(s.opts.FreeOrgsPerUser, s.opts.MeteringDefaultPlan, meteringctrl.NewPlans(meteringClient)).
		WithFreeOrgMembers(s.opts.FreeOrgMembers).
		WithBilling(s.billing, s.opts.ExternalURL).
		WithTelemetry(recorder).
		WithInvites(s.opts.ExternalURL, bootstrapper.InviteKey, notifier).
		WithKubeconfig(kubeconfig.Options{
			ExternalURL:   s.opts.APIURL,
			DevMode:       s.opts.DevMode,
			OIDCIssuerURL: s.opts.IDPIssuerURL,
			OIDCClientID:  s.opts.IDPClientID,
			OIDCScopes:    authentication.DefaultOIDCConfig().Scopes,
		})

	// Extensions virtual workspace: add-on requests, the add-on catalog and
	// binding an add-on into a workspace.
	extensionsManager := extensions.NewManager(userClient, bootstrapper).WithTelemetry(recorder)
	// Organizations' own add-ons' pages, when the platform allows them: the
	// extensions virtual workspace decides who runs one and hands out the
	// address, the portal virtual workspace serves it.
	var organizationAddons *portal.OrganizationAddons
	var publicHandlerUI portal.OrganizationAddonUI
	if s.opts.OrganizationAddonUI {
		organizationAddons = portal.NewOrganizationAddons(bootstrapper.OrganizationAddonUI, bootstrapper.AddonUIKey)
		publicHandlerUI = organizationPublicHandlerUI(bootstrapper.OrganizationAddonUI, bootstrapper.IsDevelopmentAddon)
		extensionsManager.WithAddonUI(organizationAddons)
	}

	// MCP virtual workspace: one endpoint per workspace with the tools of
	// its add-ons, every request made to kcp as the caller.
	mcpVW, err := mcp.NamedVirtualWorkspace(mcp.Options{KCP: bootstrapper.AnonymousConfig()})
	if err != nil {
		return fmt.Errorf("creating the MCP virtual workspace: %w", err)
	}

	// The virtual workspaces kcp forwards to the hub: every /services path.
	virtualWorkspaces := []rootapiserver.NamedVirtualWorkspace{
		authVW.NamedVirtualWorkspace(),
		tenancy.NamedVirtualWorkspace(tenancyManager),
		extensions.NamedVirtualWorkspace(extensionsManager),
		mcpVW,
	}
	if telemetryRelay != nil {
		publicLimiter := ratelimit.NewIPRateLimiter(time.Second, 20)
		virtualWorkspaces = append(virtualWorkspaces, telemetryRelay.NamedVirtualWorkspace(publicLimiter.Allow))
	}
	// Management virtual workspace: the platform-wide view, for the platform
	// managers only.
	managementClientset, err := versioned.NewForConfig(bootstrapper.ManagementConfig())
	if err != nil {
		return fmt.Errorf("creating the management client: %w", err)
	}
	virtualWorkspaces = append(virtualWorkspaces, management.NamedVirtualWorkspaces(
		management.New(management.Options{Users: s.opts.ManagementUsers}, userClient, bootstrapper, tenancyManager).
			WithPlatformServices(managementClientset.ManagementV1alpha1(), bootstrapper).
			WithBilling(s.billing))...)
	// The add-ons the hub hosts, each at /services/<name> and acting as
	// itself: kcp forwards their verbs here because their EndpointSlices say
	// so, not through the front proxy's mappings.
	hosted, err := s.startHostedAddons(ctx)
	if err != nil {
		return err
	}
	virtualWorkspaces = append(virtualWorkspaces, hosted.virtualWorkspaces...)
	// The web console, at the root of the hub's public address.
	// publicLookupLimiter enforces a pure per-IP DoS floor on uncached/unknown
	// target lookups before touching kcp or PublicHandlerLimiter. Once a target
	// resolves, publicLimiter is keyed by (clientIP, org/addon) and sits above
	// the webhook route class ceiling (20 req/s, burst 100) so one busy tenant
	// on a shared webhook IP cannot exhaust another tenant's budget while
	// per-route RateLimitClass enforcement in the add-on's virtual workspace
	// governs strict/default/webhook limits.
	var web http.Handler
	shareLimiter := ratelimit.NewIPRateLimiter(time.Second/2, 30)
	publicLookupLimiter := ratelimit.NewIPRateLimiter(time.Second/10, 60)
	publicLimiter := ratelimit.NewIPRateLimiter(time.Second/20, 120)
	if console, err := portal.New(portal.Options{
		DevURL:               s.opts.PortalDevURL,
		APIURL:               s.opts.APIURL,
		FrameSources:         s.opts.PortalFrameSources,
		AddonUI:              bootstrapper.CoreAddonUI,
		OrganizationAddons:   organizationAddons,
		PublicHandlerUI:      publicHandlerUI,
		ShareTokenLimiter:    shareLimiter.Allow,
		PublicLookupLimiter:  publicLookupLimiter.Allow,
		PublicHandlerLimiter: publicLimiter.Allow,
		ClientIP:             s.clientIP,
	}); err != nil {
		logger.Info("Portal not available", "reason", err.Error())
	} else {
		web = console
	}

	// Controllers. Everything here writes: it seeds organizations, grants
	// workspace access, and cleans up after deleted objects. Running it on every
	// replica of a scaled hub would mean N reconcilers racing on the same
	// objects, so it is gated behind a single lease.
	ctrl.SetLogger(klog.NewKlogr())
	scheme := NewScheme()
	startLeaderOnlyControllers := func(ctx context.Context) {
		logger.Info("Elected leader; starting singleton controllers")

		// Organizations: Users (personal organization, account deletion),
		// Organizations (kcp workspace, bootstrap, deletion) and Workspaces
		// (kcp workspace, the members' role bindings in it, deletion).
		orgMgr, err := organization.NewManager(bootstrapper.UsersConfig(), scheme)
		if err != nil {
			logger.Error(err, "Creating organization manager failed")
			return
		}
		if err := organization.SetupWithManager(orgMgr, bootstrapper, organization.Options{
			Kubeconfig: kubeconfig.Options{ExternalURL: s.opts.APIURL, DevMode: s.opts.DevMode, ShardsCAData: kcpShardsCA},
		}); err != nil {
			logger.Error(err, "Setting up organization bootstrap controller failed")
			return
		}

		// Membership index: every User's UserMembershipIndex, projected from
		// their Memberships, and the pending User an invitation names.
		umiMgr, err := membershipindex.NewManager(bootstrapper.UsersConfig(), scheme)
		if err != nil {
			logger.Error(err, "Creating membership-index manager failed")
			return
		}
		if err := membershipindex.SetupWithManager(umiMgr); err != nil {
			logger.Error(err, "Setting up membership-index reconciler failed")
			return
		}

		// Workspace roles: what the hub keeps in each workspace of an
		// organization (roles, binding claims, seeds, Tokens), reconciled per
		// workspace from its APIBindings, the APIExports of the add-ons it
		// binds and its Token ServiceAccounts, watched through the
		// hub.railgrid.ai export.
		rolesMgr, err := addonroles.New(bootstrapper, addonroles.Options{
			Hub:        bootstrapper.ControllersConfig(),
			Management: bootstrapper.ManagementConfig(),
			Keys:       hubKeys,
		})
		if err != nil {
			logger.Error(err, "Creating add-on roles controller failed")
			return
		}

		// Add-on requests: an add-on asked for from inside a team workspace
		// (AddonRequest), made for its author under the extensions API's
		// rules, watched through the hub.railgrid.ai export.
		requestsMgr, err := addonrequest.New(extensionsManager, bootstrapper, addonrequest.Options{
			Hub:     bootstrapper.ControllersConfig(),
			Tenants: bootstrapper.UsersConfig(),
		})
		if err != nil {
			logger.Error(err, "Creating add-on requests controller failed")
			return
		}

		// Add-on requirements: the exports of the add-ons an add-on requires,
		// bound in its workspace, watched through its Addon.
		requirementsMgr, err := addonrequirements.New(bootstrapper, bootstrapper.ControllersConfig())
		if err != nil {
			logger.Error(err, "Creating add-on requirements controller failed")
			return
		}

		// Metering: every Organization's Account, Entitlement and
		// MembershipReport in the metering platform service's workspace.
		// It rides the organization manager, which watches Organizations.
		if err := meteringctrl.SetupWithManager(orgMgr, meteringctrl.Options{
			Metering:    meteringClient,
			Members:     bootstrapper,
			DefaultPlan: s.opts.MeteringDefaultPlan,
		}); err != nil {
			logger.Error(err, "Setting up metering controller failed")
			return
		}

		// Management: the workspaces of platform services (SystemWorkspace)
		// and what every team workspace gets (WorkspaceSeed).
		managementMgr, err := managementctrl.NewManager(bootstrapper.ManagementConfig(), scheme)
		if err != nil {
			logger.Error(err, "Creating management manager failed")
			return
		}
		if err := managementctrl.SetupWithManager(managementMgr, bootstrapper, managementctrl.Options{
			Kubeconfig: kubeconfig.Options{ExternalURL: s.opts.APIURL, DevMode: s.opts.DevMode},
			Seeds:      rolesMgr,
		}); err != nil {
			logger.Error(err, "Setting up management controllers failed")
			return
		}
		// Metering for add-ons: the binding that lets every core add-on
		// report usage. It rides the management manager, which watches the
		// SystemWorkspace metering is installed as.
		if err := meteringctrl.SetupAddonBindings(managementMgr, meteringctrl.AddonBindingOptions{
			Metering: meteringClient,
			Addons:   bootstrapper.CoreAddonConfigs(),
		}); err != nil {
			logger.Error(err, "Setting up metering add-on bindings failed")
			return
		}

		managers := map[string]interface{ Start(context.Context) error }{
			"organizations":               orgMgr,
			"membership-index invariants": umiMgr,
			"add-on roles":                rolesMgr,
			"add-on requests":             requestsMgr,
			"add-on requirements":         requirementsMgr,
			"management":                  managementMgr,
		}
		var wg sync.WaitGroup
		if instancesEnabled && instanceID != "" {
			logger.Info("Anonymous instance report enabled", "url", instancesDest.URL)
			reporter := telemetry.NewReporter(telemetry.NewUmamiSink(instancesDest), instanceID, pkgversion.Version, func(ctx context.Context) telemetry.Report {
				kcpMode := "external"
				if s.opts.EmbeddedKCP {
					kcpMode = "embedded"
				}
				authMode := ""
				switch {
				case s.opts.IDPIssuerURL != "" && len(s.opts.StaticAuthTokens) > 0:
					authMode = "oidc+static"
				case s.opts.IDPIssuerURL != "":
					authMode = "oidc"
				case len(s.opts.StaticAuthTokens) > 0:
					authMode = "static"
				}
				orgsCount := -1
				if orgs, listErr := userClient.Organizations().List(ctx, metav1.ListOptions{}); listErr == nil {
					orgsCount = 0
					for _, org := range orgs.Items {
						if !org.Spec.Personal {
							orgsCount++
						}
					}
				}
				usersCount := -1
				if users, listErr := userClient.Users().List(ctx, metav1.ListOptions{}); listErr == nil {
					usersCount = len(users.Items)
				}
				return telemetry.Report{
					KCP:           kcpMode,
					Auth:          authMode,
					Organizations: orgsCount,
					Users:         usersCount,
					Addons:        s.opts.CoreAddons,
				}
			})
			wg.Add(1)
			go func() {
				defer wg.Done()
				reporter.Run(ctx)
			}()
		}
		if deviceStore != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sharedstore.RunGC(ctx, 5*time.Minute, deviceStore)
			}()
		}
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
	go func() {
		if err := leaderelection.Run(ctx, leaderelection.Options{
			Config:    bootstrapper.ControllersConfig(),
			Namespace: kcp.HubSystemNamespace,
			Name:      controllerLeaseName,
		}, startLeaderOnlyControllers); err != nil {
			logger.Error(err, "Controller leader election failed; singleton controllers are not running")
		}
	}()

	// Two listeners: the root API server hosts the virtual workspaces, which
	// kcp forwards its /services paths to; the public one serves the console.
	serverErrCh := make(chan error, 2)
	go func() {
		if err := s.runRootAPIServer(ctx, bootstrapper.ControllersConfig(), userClient, virtualWorkspaces, hosted); err != nil {
			serverErrCh <- fmt.Errorf("virtual workspace server: %w", err)
			return
		}
		serverErrCh <- nil
	}()
	go func() {
		if err := s.runWebServer(ctx, webHandler(s.opts.APIURL, pkgversion.Version, telemetryRelay != nil, web)); err != nil {
			serverErrCh <- fmt.Errorf("public listener: %w", err)
			return
		}
		serverErrCh <- nil
	}()
	logger.Info("Virtual workspaces are being served", "paths", virtualWorkspacePrefixes, "apiURL", s.opts.APIURL)
	logger.Info("The console is being served", "externalURL", s.opts.ExternalURL)

	select {
	case err := <-serverErrCh:
		if err != nil {
			return err
		}
	case err := <-kcpErrCh:
		return fmt.Errorf("embedded kcp server failed: %w", err)
	case <-ctx.Done():
	}
	return nil
}

// originOf is the origin of an absolute https (or http) URL with a host and
// nothing else: what a public address is.
func originOf(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("%q is not an https://host[:port] address", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// appHandoffIssuer is the workspace of the add-on that runs private apps and
// may ask for a browser sign-in to one: the infrastructure core add-on's,
// when the hub runs it.
func appHandoffIssuer(coreAddons []string) string {
	if slices.Contains(coreAddons, "infrastructure") {
		return kcp.CoreAddonPath("infrastructure")
	}
	return ""
}

// serveMetrics serves controller-runtime's Prometheus registry (reconcile,
// workqueue and client metrics, plus the Go runtime) on addr until ctx ends.
// An empty addr disables it.
func serveMetrics(ctx context.Context, addr string) {
	if addr == "" {
		return
	}
	logger := klog.FromContext(ctx)
	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", promhttp.HandlerFor(ctrlmetrics.Registry, promhttp.HandlerOpts{}))
	server := &http.Server{Addr: addr, Handler: metricsMux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error(err, "Metrics listener failed", "addr", addr)
	}
}

// servingCA is the certificate authority config verifies its server
// against: inline, or read from its file. nil when it names none (the
// system roots, or verification skipped).
func servingCA(config *rest.Config) ([]byte, error) {
	if len(config.CAData) > 0 {
		return config.CAData, nil
	}
	if config.CAFile == "" {
		return nil, nil
	}
	return os.ReadFile(config.CAFile)
}

// organizationPublicHandlerUI resolves an organization add-on's UI endpoint
// for /public/<org>/<addon>/<handler>, refusing development sandbox add-ons so
// unreviewed dev builds are never exposed on the public internet.
func organizationPublicHandlerUI(
	resolve portal.OrganizationAddonUI,
	isDev func(ctx context.Context, orgUUID, name string) (bool, error),
) portal.OrganizationAddonUI {
	return func(ctx context.Context, orgUUID, name string) (*portal.AddonUIFiles, error) {
		dev, err := isDev(ctx, orgUUID, name)
		if err != nil {
			return nil, err
		}
		if dev {
			return nil, nil
		}
		return resolve(ctx, orgUUID, name)
	}
}
