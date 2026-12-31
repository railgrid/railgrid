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

// Package main is the entrypoint for the railgrid-hub server.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"k8s.io/klog/v2"

	agentsmodule "github.com/railgrid/railgrid/pkg/addons/agents/module"
	aimodule "github.com/railgrid/railgrid/pkg/addons/ai/module"
	codemodule "github.com/railgrid/railgrid/pkg/addons/code/module"
	edgesmodule "github.com/railgrid/railgrid/pkg/addons/edges/module"
	inframodule "github.com/railgrid/railgrid/pkg/addons/infrastructure/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
	"github.com/railgrid/railgrid/pkg/hub"
	"github.com/railgrid/railgrid/pkg/hub/notifications"
)

// addonModules are the add-ons this binary carries: the ones --hosted-addons
// can name. An add-on not here runs only on a server of its own.
var addonModules = []module.Module{
	agentsmodule.New(),
	aimodule.New(),
	codemodule.New(),
	// Hosted, edges takes its switches from the environment only
	// (edgesmodule.AllowUnverifiedEnvVar).
	edgesmodule.New(edgesmodule.Options{}),
	inframodule.New(),
}

func main() {
	opts := hub.NewOptions()
	opts.AddonModules = addonModules
	telemetryEnabled := true
	instanceReportEnabled := true

	cmd := &cobra.Command{
		Use:   "railgrid-hub",
		Short: "Railgrid hub server - multi-tenant control plane",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()

			opts.Telemetry.Disabled = !telemetryEnabled
			opts.Telemetry.InstanceReportDisabled = !instanceReportEnabled
			if opts.Notifications.WebhookSecretFile == "" {
				opts.Notifications.WebhookSecret = os.Getenv(notifications.WebhookSecretEnv)
			}

			// Organizations' add-on pages follow --dev-mode unless set.
			if !cmd.Flags().Changed("organization-addon-ui") {
				opts.OrganizationAddonUI = opts.DevMode
			}
			server, err := hub.NewServer(opts)
			if err != nil {
				return fmt.Errorf("failed to create hub server: %w", err)
			}

			return server.Run(ctx)
		},
	}

	cmd.Flags().StringVar(&opts.DataDir, "data-dir", opts.DataDir, "Data directory for state")
	cmd.Flags().StringVar(&opts.ListenAddr, "listen-addr", opts.ListenAddr, "Address of the hub's virtual workspace listener. It is a backend: kcp forwards the hub's /services paths here through its proxy mappings")
	cmd.Flags().StringVar(&opts.BackendURL, "backend-url", "", "Address kcp uses to reach --listen-addr (default: derived from --listen-addr, on loopback when it names no host)")
	cmd.Flags().StringVar(&opts.WebListenAddr, "web-listen-addr", opts.WebListenAddr, "Address of the hub's public listener: the console, and nothing else. --external-url is where it is published")
	cmd.Flags().StringVar(&opts.MetricsListenAddr, "metrics-listen-addr", opts.MetricsListenAddr, "Address of the plain-HTTP Prometheus /metrics listener (controller-runtime reconcile and client metrics, Go runtime); empty disables it")
	cmd.Flags().StringVar(&opts.ExternalKCPKubeconfig, "external-kcp-kubeconfig", "", "Admin kubeconfig for an external kcp. The hub needs kcp: set this or --embedded-kcp")
	cmd.Flags().StringVar(&opts.IDPIssuerURL, "idp-issuer-url", "", "OIDC identity provider issuer URL")
	cmd.Flags().StringVar(&opts.IDPBrowserAuthURL, "idp-browser-auth-url", "", "Optional public OIDC authorization endpoint for browser redirects (token exchange and issuer validation still use --idp-issuer-url)")
	cmd.Flags().BoolVar(&opts.DisableTokenLogin, "disable-token-login", false, "Disable the interactive static-token login (endpoint + portal form); static bearer tokens still authenticate API calls")
	cmd.Flags().StringVar(&opts.IDPClientID, "idp-client-id", "railgrid", "OIDC identity provider client ID")
	cmd.Flags().StringSliceVar(&opts.IDPLinkVerifiedEmailIssuers, "idp-link-verified-email-issuers", nil, "OIDC issuers (comma-separated or repeated) whose not-yet-known identities are linked onto the single existing User with the same email on first sign-in, provided the ID token has email_verified=true. Keeps accounts across an IdP or Dex-connector change. Listing an issuer trusts it to verify email ownership for every connector it fronts. Empty (default): an unknown identity always gets a new User.")
	cmd.Flags().StringVar(&opts.IDPCAFile, "idp-ca-file", "", "PEM-encoded CA bundle for verifying the IdP's TLS cert (required for self-signed/private CAs)")
	cmd.Flags().StringVar(&opts.ServingCertFile, "serving-cert-file", "", "TLS certificate file for HTTPS serving")
	cmd.Flags().StringVar(&opts.ServingKeyFile, "serving-key-file", "", "TLS key file for HTTPS serving")
	cmd.Flags().StringVar(&opts.ExternalURL, "external-url", opts.ExternalURL, "Public address of the console (--web-listen-addr)")
	cmd.Flags().StringVar(&opts.APIURL, "api-url", opts.APIURL, "Public address of kcp's API: its front proxy's, or embedded kcp's. Every /services path is there, the sign-in included: the identity provider redirects back to it, login kubeconfigs point at it, the console calls it across origins (kcp must allow --external-url's origin: embedded kcp does, a front proxy needs --cors-allowed-origins), and add-ons hand it to what dials in from outside")
	cmd.Flags().StringSliceVar(&opts.HostedAddons, "hosted-addons", nil, "Add-ons the hub runs itself (comma-separated or repeated), each mounted at /services/<name> on --listen-addr instead of on a server of its own. Each needs --hosted-addon-kubeconfig, and its EndpointSlice must name <backend URL>/services/<name>")
	cmd.Flags().StringToStringVar(&opts.HostedAddonKubeconfigs, "hosted-addon-kubeconfig", nil, "Per hosted add-on, <name>=<path> of the kubeconfig its init wrote: the identity the add-on acts as (repeated)")
	cmd.Flags().StringVar(&opts.AddonKCPClientCAFile, "addon-kcp-client-ca-file", "", "CA of the client certificate kcp presents to an add-on (kcp's --virtual-resource-endpoint-client-cert-file). Required with --hosted-addons")
	cmd.Flags().StringSliceVar(&opts.CoreAddons, "core-addons", nil, "Names of the core add-ons (comma-separated or repeated): add-ons the platform runs once for every organization. The hub creates a workspace for each at root:railgrid:system:addons:<name> and offers it in every workspace's catalog once the add-on's own init has published its API there")
	cmd.Flags().BoolVar(&opts.DevMode, "dev-mode", false, "Enable dev mode (skip TLS verification for OIDC)")
	cmd.Flags().StringSliceVar(&opts.StaticAuthTokens, "static-auth-token", nil, "Static bearer tokens for access (can be specified multiple times)")
	cmd.Flags().StringSliceVar(&opts.ManagementUsers, "management-users", nil, "Platform managers (comma-separated or repeated): the only callers admitted to the management virtual workspace (/services/management). An entry names one person by their User's name, email or kcp identity (User.spec.rbacIdentity, e.g. railgrid:<email>, or railgrid:static:<uid> for a static token), compared case-insensitively. Empty (default): nobody is a manager.")
	cmd.Flags().StringSliceVar(&opts.TrustedProxyCIDRs, "trusted-proxy-cidrs", nil, "CIDRs of the reverse proxies requests reach the hub through (comma-separated or repeated): kcp or its front-proxy, and whatever fronts that. Only a connection from inside these ranges has its X-Forwarded-For believed when the hub keys its pre-auth rate limits on the client address; unset, every client is throttled as kcp's one address. Loopback is trusted automatically with --embedded-kcp. Never include ranges clients connect from.")

	cmd.Flags().Int32Var(&opts.DefaultOrgsPerUser, "default-orgs-per-user", opts.DefaultOrgsPerUser,
		"How many organizations one user may create; personal organizations do not count, and a platform admin can override it per user in User.spec.quota. Must be positive.")
	cmd.Flags().Int32Var(&opts.FreeOrgsPerUser, "free-orgs-per-user", opts.FreeOrgsPerUser,
		"How many shared organizations on the default metering plan one user may administer at once; a platform admin can override it per user in User.spec.quota. It applies only once the metering platform service is installed.")
	cmd.Flags().Int32Var(&opts.FreeOrgMembers, "free-org-members", opts.FreeOrgMembers,
		"How many distinct users (including pending email invitations) may belong to a shared organization on the default metering plan; 0 disables the cap. It applies only once the metering platform service is installed.")
	cmd.Flags().StringVar(&opts.MeteringDefaultPlan, "metering-default-plan", opts.MeteringDefaultPlan, "The metering Plan a new organization starts on, once the metering platform service is installed. The hub only creates an organization's Entitlement; its plan is changed in metering.")
	cmd.Flags().StringVar(&opts.PortalDevURL, "portal-dev-url", "", "Proxy the console to this URL (e.g. http://localhost:3000 for the Vite dev server); takes precedence over the embedded portal build")
	cmd.Flags().StringSliceVar(&opts.PortalFrameSources, "portal-frame-source", nil, "Additional CSP frame-src source expressions allowed by the portal, e.g. https://*.preview.example.com")
	cmd.Flags().BoolVar(&opts.OrganizationAddonUI, "organization-addon-ui", false, "Let the console open the pages of organizations' own add-ons, which run in the console's document with the signed-in person's access: for their authors, and for a workspace's members once an admin of it approved the exact build. A person in two organizations runs one organization's add-on with access that reaches the other. Default: on with --dev-mode, off otherwise")
	cmd.Flags().BoolVar(&telemetryEnabled, "telemetry", true, "Enable product telemetry and anonymous instance reporting (default: true; tagged releases report anonymously to telemetry.railgrid.ai unless --telemetry-url is set)")
	cmd.Flags().BoolVar(&instanceReportEnabled, "telemetry-instance-report", true, "Send an anonymous daily installation report on tagged releases (requires --telemetry)")
	cmd.Flags().StringVar(&opts.Telemetry.URL, "telemetry-url", "", "URL of your own Umami analytics backend for console usage events (requires --telemetry-website-id)")
	cmd.Flags().StringVar(&opts.Telemetry.WebsiteID, "telemetry-website-id", "", "Website ID in your own Umami analytics backend (requires --telemetry-url)")
	cmd.Flags().StringVar(&opts.Notifications.WebhookURL, "notification-webhook-url", "", "Optional HTTP(S) webhook URL for signed lifecycle events such as member.invited")
	cmd.Flags().StringVar(&opts.Notifications.WebhookSecretFile, "notification-webhook-secret-file", "", "File containing the HMAC signing secret for --notification-webhook-url (or set "+notifications.WebhookSecretEnv+")")

	// Embedded kcp flags
	cmd.Flags().BoolVar(&opts.EmbeddedKCP, "embedded-kcp", opts.EmbeddedKCP, "Run kcp in-process. The hub needs kcp: set this or --external-kcp-kubeconfig")
	cmd.Flags().StringVar(&opts.KCPRootDir, "kcp-root-dir", "", "Root directory for embedded kcp data (default: <data-dir>/kcp)")
	cmd.Flags().IntVar(&opts.KCPEtcdClientPort, "kcp-etcd-client-port", 0, "Embedded etcd client port (default: 2379)")
	cmd.Flags().IntVar(&opts.KCPEtcdPeerPort, "kcp-etcd-peer-port", 0, "Embedded etcd peer port (default: 2380)")
	cmd.Flags().IntVar(&opts.KCPSecurePort, "kcp-secure-port", opts.KCPSecurePort, "Secure port for embedded kcp API server")
	cmd.Flags().StringVar(&opts.KCPBindAddress, "kcp-bind-address", opts.KCPBindAddress, "Bind address for embedded kcp API server (default: 127.0.0.1, use 0.0.0.0 for all interfaces)")
	cmd.Flags().StringVar(&opts.KCPShardExternalURL, "kcp-shard-external-url", opts.KCPShardExternalURL, "URL embedded kcp writes to Shard.spec.externalURL for outside consumers to dial. Defaults to kcp's auto-detected address; override for kind-pod consumers (e.g. https://host.docker.internal:6443).")
	cmd.Flags().StringVar(&opts.KCPShardVirtualWorkspaceURL, "kcp-shard-virtual-workspace-url", opts.KCPShardVirtualWorkspaceURL, "URL embedded kcp writes to Shard.spec.virtualWorkspaceURL, which feeds APIExportEndpointSlice / CachedResourceEndpointSlice endpoint URLs. Usually set to the same value as --kcp-shard-external-url for a single-shard dev setup.")
	cmd.Flags().StringVar(&opts.KCPAdmissionConfigFile, "kcp-admission-config-file", "", "AdmissionConfiguration file for the embedded kcp shard (kcp's --admission-control-config-file); carries the apis.kcp.io/GlobalValidatingWebhook plugin section a platform service enforces limits through")
	cmd.Flags().StringVar(&opts.KCPAuditPolicyFile, "kcp-audit-policy-file", "", "Audit policy file for the embedded kcp shard (kcp's --audit-policy-file); set together with --kcp-audit-webhook-config-file")
	cmd.Flags().StringVar(&opts.KCPAuditWebhookConfigFile, "kcp-audit-webhook-config-file", "", "Audit webhook kubeconfig for the embedded kcp shard (kcp's --audit-webhook-config-file, batch mode); set together with --kcp-audit-policy-file")
	cmd.Flags().StringVar(&opts.KCPBatteriesInclude, "kcp-batteries-include", opts.KCPBatteriesInclude, "Comma-separated list of kcp batteries to include")
	cmd.Flags().StringVar(&opts.KCPTLSCertFile, "kcp-tls-cert-file", "", "TLS certificate file for embedded kcp API server")
	cmd.Flags().StringVar(&opts.KCPAddonClientCertFile, "kcp-addon-client-cert-file", "", "Client certificate embedded kcp presents to an add-on's server when it forwards a request there. An add-on believes who kcp says the request is from only over a connection presenting it (the add-on's *_KCP_CLIENT_CA_FILE is this certificate's CA). Without it no add-on serves what kcp forwards")
	cmd.Flags().StringVar(&opts.KCPAddonClientKeyFile, "kcp-addon-client-key-file", "", "Key file for --kcp-addon-client-cert-file")
	cmd.Flags().StringVar(&opts.KCPAddonCAFile, "kcp-addon-ca-file", "", "CA bundle embedded kcp verifies an add-on server's serving certificate against (default: the system roots)")
	cmd.Flags().StringVar(&opts.KCPTLSKeyFile, "kcp-tls-key-file", "", "TLS key file for embedded kcp API server")
	cmd.Flags().StringVar(&opts.KCPAdminKubeconfigSecret, "kcp-admin-kubeconfig-secret", "", "Secret, [<namespace>/]<name>, of the cluster the hub runs in as a pod that embedded kcp's admin kubeconfig is written to on every start, under the key \"kubeconfig\" (the namespace defaults to the pod's own). The Secret must exist and the pod's service account needs get and update on it. Needs --kcp-admin-kubeconfig-server")
	cmd.Flags().StringVar(&opts.KCPAdminKubeconfigServer, "kcp-admin-kubeconfig-server", "", "Server the kubeconfig in --kcp-admin-kubeconfig-secret names: the https URL other pods reach embedded kcp at, e.g. https://<service>.<namespace>.svc:6443")
	cmd.Flags().StringVar(&opts.KCPAdminKubeconfigCAFile, "kcp-admin-kubeconfig-ca-file", "", "PEM CA bundle the kubeconfig in --kcp-admin-kubeconfig-secret trusts: the CA that signed --kcp-tls-cert-file (default: what kcp's own admin kubeconfig trusts, its serving certificate)")

	cmd.AddCommand(&cobra.Command{
		Use:   "mappings",
		Short: "Print the kcp proxy mappings that mount the hub's virtual workspaces",
		Long: "Print the path mappings, in kcp's --mapping-file / --miniproxy-mapping-file format, that make kcp forward the hub's /services paths and the billing webhook to it. " +
			"Give --backend-url, or --listen-addr to derive it. For a front-proxy, add its proxy_client_cert / proxy_client_key and backend_server_ca to each entry.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := opts.Mappings()
			if err != nil {
				return err
			}
			_, err = os.Stdout.Write(out)
			return err
		},
	})
	cmd.PersistentFlags().AddFlag(cmd.Flags().Lookup("backend-url"))
	cmd.PersistentFlags().AddFlag(cmd.Flags().Lookup("listen-addr"))

	// Add klog flags (provides -v for log verbosity, shared with embedded kcp)
	goFlags := flag.NewFlagSet("", flag.ContinueOnError)
	klog.InitFlags(goFlags)
	cmd.Flags().AddGoFlagSet(goFlags)

	if err := cmd.Execute(); err != nil {
		klog.Fatal(err)
		os.Exit(1)
	}
}
