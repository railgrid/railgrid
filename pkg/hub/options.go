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
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
	"github.com/railgrid/railgrid/pkg/hub/notifications"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy/quota"
)

// Options holds configuration for the hub server.
type Options struct {
	DataDir string
	// ListenAddr is the hub's virtual workspace listener. It is a backend,
	// not a public address: kcp forwards the hub's virtual workspace paths
	// (tenancy, extensions, management) here through its proxy mappings.
	ListenAddr string
	// BackendURL is the address kcp uses to reach ListenAddr. Empty derives
	// it from ListenAddr, on loopback when that names no host.
	BackendURL string
	// WebListenAddr is the hub's public listener: the console, and nothing
	// else. ExternalURL routes here.
	WebListenAddr string
	// MetricsListenAddr is the plain-HTTP Prometheus /metrics listener:
	// controller-runtime reconcile, workqueue and client metrics of every hub
	// manager plus the Go runtime. Cluster-internal, never the serving port;
	// empty disables it.
	MetricsListenAddr string
	// CoreAddons names the add-ons the platform runs once for every
	// organization. Each gets a workspace at
	// root:railgrid:system:addons:<name>; every team workspace binds the one
	// APIExport its init publishes there.
	CoreAddons []string
	// AddonModules are the add-ons this binary carries and can host: what
	// --hosted-addons may name. Set by the binary, not a flag.
	AddonModules []module.Module
	// HostedAddons names the add-ons the hub runs itself, each mounted on
	// the root API server at /services/<name> next to the hub's own virtual
	// workspaces, instead of on a server of its own. Every one must be in
	// AddonModules and have a kubeconfig in HostedAddonKubeconfigs; the
	// add-on's EndpointSlice names <BackendURL>/services/<name>.
	HostedAddons []string
	// HostedAddonKubeconfigs is, per hosted add-on, the kubeconfig its init
	// wrote: the add-on's own identity in its workspace. A hosted add-on
	// acts as itself, never as the hub.
	HostedAddonKubeconfigs map[string]string
	// AddonKCPClientCAFile is the CA of the client certificate kcp presents
	// when it forwards a request to an add-on (kcp's
	// --virtual-resource-endpoint-client-cert-file). The root API server asks
	// for that certificate, and believes who a hosted add-on's request says
	// it is from only over a connection that presents it. Required with
	// HostedAddons.
	AddonKCPClientCAFile string
	// ExternalKCPKubeconfig is the admin kubeconfig of an external kcp. The
	// hub needs kcp: either this or EmbeddedKCP must be set.
	ExternalKCPKubeconfig string
	IDPIssuerURL          string
	// IDPBrowserAuthURL optionally overrides only the OIDC authorization
	// endpoint placed in browser redirects. Discovery, token exchange, JWKS,
	// and issuer validation continue to use IDPIssuerURL.
	IDPBrowserAuthURL string
	IDPClientID       string
	// IDPLinkVerifiedEmailIssuers lists OIDC issuers whose identities are
	// linked onto the one existing User with the same verified email when
	// they sign in for the first time, instead of getting a new User. It is
	// what keeps accounts intact across an IdP or IdP-connector change (Dex's
	// sub is connector-scoped). Empty disables linking.
	IDPLinkVerifiedEmailIssuers []string
	// DisableTokenLogin removes the interactive static-token login: the
	// token-login route is not registered and the authentication config
	// advertises tokenLogin=false so the portal hides its token form. Static bearer
	// tokens keep authenticating API calls — only the browser login path is
	// disabled.
	DisableTokenLogin bool
	// IDPCAFile is a path to a PEM-encoded CA bundle used to verify the IdP's
	// TLS certificate. Required when IDPIssuerURL is https and uses a cert
	// not signed by a system trust anchor (e.g. the dev Dex deployment).
	IDPCAFile       string
	ServingCertFile string
	ServingKeyFile  string
	// ExternalURL is the console's public address, where WebListenAddr is
	// published.
	ExternalURL string
	// APIURL is kcp's public address: its front proxy's, or embedded kcp's.
	// Every /services path is there, the sign-in included: the identity
	// provider redirects back to it, the kubeconfigs handed out at login
	// point at it, the console calls it across origins, and the add-ons hand
	// it to what dials in from outside.
	APIURL           string
	DevMode          bool
	StaticAuthTokens []string
	// ManagementUsers are the platform managers: the only callers the
	// management virtual workspace admits. An entry names one person by
	// their User's name, email or kcp identity (spec.rbacIdentity). Empty
	// means nobody is a manager.
	ManagementUsers []string

	// TrustedProxyCIDRs lists the address ranges of the reverse proxies that
	// front this hub: kcp (or its front-proxy), which every request arrives
	// through, and whatever fronts that. With embedded kcp loopback is
	// trusted automatically. The
	// pre-authentication rate limiters key their buckets on the client
	// address, and a proxy's X-Forwarded-For is only believed when the
	// connection peer is inside one of these ranges — see proxy.ClientIP.
	//
	// Empty (the default) means proxy headers are ignored and every request is
	// keyed on its connection peer. Never widen it to ranges clients can
	// connect from: any peer inside it can pick its own bucket by sending
	// X-Forwarded-For.
	TrustedProxyCIDRs []string

	// DefaultOrgsPerUser is how many Organizations a User may create;
	// User.spec.quota.organizations overrides it per user. Personal
	// organizations do not count. Must be positive.
	DefaultOrgsPerUser int32

	// FreeOrgsPerUser is how many shared Organizations on MeteringDefaultPlan
	// one User may administer at once: a user gets this many to try for
	// free, and another needs a plan on one of them.
	// User.spec.quota.freeOrganizations overrides it per user. It applies
	// only once the metering platform service is installed.
	FreeOrgsPerUser int32

	// FreeOrgMembers is how many distinct users (including pending email
	// invitations) may belong to a shared Organization on MeteringDefaultPlan.
	// Setting 0 disables the cap. It applies only once the metering platform
	// service is installed.
	FreeOrgMembers int32

	// MeteringDefaultPlan is the metering Plan a new Organization starts on
	// (the Entitlement the hub creates for it names this Plan). It matters
	// only once the metering platform service is installed; the hub never
	// changes an Organization's plan afterwards.
	MeteringDefaultPlan string

	// PortalDevURL, when set, proxies the console to this URL (typically a
	// Vite dev server, e.g. http://localhost:3000). Takes precedence over
	// the embedded portal dist (if built with -tags portal_embed).
	PortalDevURL string
	// PortalFrameSources are additional CSP frame-src source expressions
	// allowed by the portal. Keep this narrow.
	PortalFrameSources []string
	// OrganizationAddonUI lets the console open the pages of organizations'
	// own add-ons. Their micro-frontends run in the console's own document
	// with everything the signed-in person may do, so who runs one is
	// decided per person (pkg/virtual-workspaces/extensions,
	// addonbindingui.go): its authors, and the members of a workspace whose
	// admin approved the exact build. The console holds one session for all
	// of a person's organizations, so a person in two organizations runs
	// one's approved add-on with access that reaches the other: a known,
	// accepted risk, and why this is off unless --dev-mode is set or it is
	// turned on explicitly.
	OrganizationAddonUI bool

	// Embedded kcp options
	EmbeddedKCP         bool   // Enable embedded kcp server
	KCPRootDir          string // Root directory for kcp data (default: <DataDir>/kcp)
	KCPEtcdClientPort   int    // Embedded etcd client port (0 keeps kcp default: 2379)
	KCPEtcdPeerPort     int    // Embedded etcd peer port (0 keeps kcp default: 2380)
	KCPSecurePort       int    // Secure port for kcp API server (default: 6443)
	KCPBindAddress      string // Bind address for kcp API server (default: "127.0.0.1")
	KCPBatteriesInclude string // Comma-separated list of batteries to include (default: "admin,user")
	KCPTLSCertFile      string // TLS certificate file for kcp API server
	// KCPAddonClientCertFile and KCPAddonClientKeyFile are the client
	// certificate embedded kcp presents to an add-on's server, and
	// KCPAddonCAFile the CA it verifies that server against: kcp's
	// --virtual-resource-endpoint-* flags. kcp sends an add-on no other
	// credential, so the certificate is what an add-on knows kcp by.
	KCPAddonClientCertFile string
	KCPAddonClientKeyFile  string
	KCPAddonCAFile         string
	KCPTLSKeyFile          string // TLS key file for kcp API server
	// KCPShardExternalURL is the URL kcp publishes for outside consumers to
	// dial. Empty defaults to kcp's auto-detected external address, which for
	// an embedded kcp bound to 127.0.0.1 is "https://127.0.0.1:6443".
	KCPShardExternalURL string
	// KCPShardVirtualWorkspaceURL is what APIExportEndpointSlice endpoints
	// publish. For a single-shard embedded setup it wants the same value as
	// KCPShardExternalURL.
	KCPShardVirtualWorkspaceURL string
	// KCPAdmissionConfigFile is an apiserver AdmissionConfiguration for the
	// embedded kcp shard (kcp's --admission-control-config-file). Its use is
	// the apis.kcp.io/GlobalValidatingWebhook plugin section: a
	// ValidatingWebhookConfiguration the shard fires in every logical
	// cluster, which is how a platform service enforces limits (metering)
	// without an object in any workspace. An external kcp takes the same
	// flag on its shards.
	KCPAdmissionConfigFile string
	// KCPAuditPolicyFile and KCPAuditWebhookConfigFile are kcp's
	// --audit-policy-file and --audit-webhook-config-file for the embedded
	// shard: the audit backend, in batch mode, that feeds metering's
	// request-cost meter. Both or neither.
	KCPAuditPolicyFile        string
	KCPAuditWebhookConfigFile string
	// KCPAdminKubeconfigSecret names a Secret, [<namespace>/]<name>, of the
	// cluster the hub runs in as a pod. On every start the hub writes
	// embedded kcp's admin kubeconfig to its "kubeconfig" key, for whatever
	// installs add-ons from another pod: kcp keeps that kubeconfig only on
	// the hub's own volume. The Secret must exist; the pod's service account
	// needs get and update on it. Empty publishes nothing.
	KCPAdminKubeconfigSecret string
	// KCPAdminKubeconfigServer is the server the published kubeconfig names:
	// the address other pods reach kcp at. Required with
	// KCPAdminKubeconfigSecret, because the address kcp writes into its own
	// admin kubeconfig is one of this pod only.
	KCPAdminKubeconfigServer string
	// KCPAdminKubeconfigCAFile is a PEM CA bundle the published kubeconfig
	// trusts, the one that signed KCPTLSCertFile. Empty keeps what kcp wrote,
	// which is its serving certificate itself and so stops matching when that
	// is issued again.
	KCPAdminKubeconfigCAFile string

	// Telemetry configures anonymous console usage and daily instance
	// reporting. The zero value is the default: on for tagged releases.
	Telemetry telemetry.Config

	// Notifications configures the optional signed HTTP webhook that receives
	// lifecycle events such as member.invited.
	Notifications notifications.Config
}

// NewOptions returns default Options.
func NewOptions() *Options {
	return &Options{
		DataDir:             "/tmp/railgrid-data",
		ListenAddr:          ":9443",
		WebListenAddr:       ":8443",
		MetricsListenAddr:   ":9090",
		ExternalURL:         "https://localhost:8443",
		APIURL:              "https://localhost:6443",
		KCPSecurePort:       6443,
		KCPBindAddress:      "127.0.0.1",
		KCPBatteriesInclude: "admin,user",

		DefaultOrgsPerUser:  quota.DefaultOrgsPerUser,
		FreeOrgsPerUser:     quota.DefaultFreeOrgsPerUser,
		FreeOrgMembers:      quota.DefaultFreeOrgMembers,
		MeteringDefaultPlan: "free",
	}
}
