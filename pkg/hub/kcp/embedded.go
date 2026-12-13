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

package kcp

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kcp-dev/embeddedetcd"
	genericapiserver "k8s.io/apiserver/pkg/server"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	kcpfeatures "github.com/kcp-dev/kcp/pkg/features"
	"github.com/kcp-dev/kcp/pkg/server"
	serveroptions "github.com/kcp-dev/kcp/pkg/server/options"

	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/util/longrunning"
)

// EmbeddedKCPOptions contains configuration for the embedded kcp server.
type EmbeddedKCPOptions struct {
	RootDir          string
	EtcdClientPort   int // Zero preserves the embedded etcd default.
	EtcdPeerPort     int // Zero preserves the embedded etcd default.
	SecurePort       int
	BindAddress      string
	BatteriesInclude []string

	// TLS certificate/key files for the KCP API server.
	// When set, KCP uses these instead of auto-generating self-signed certs.
	// This is important in Kubernetes where pod IPs change on restart.
	TLSCertFile string
	TLSKeyFile  string

	// ShardExternalURL maps to kcp's --shard-external-url flag. It's the URL
	// kcp publishes into APIExportEndpointSlice.status.endpoints[].url and
	// CachedResourceEndpointSlice.status.endpoints[].url for outside consumers
	// to dial. Empty defaults to the auto-detected external address (for an
	// embedded kcp bound to 127.0.0.1 that's "https://127.0.0.1:6443") which
	// is unreachable from inside a kind pod — set this to
	// "https://host.docker.internal:6443" or similar when other workloads
	// (e.g. the kro multicluster controller) need to dial back.
	ShardExternalURL string

	// ShardVirtualWorkspaceURL maps to kcp's --shard-virtual-workspace-url flag.
	// This is the URL embedded into APIExportEndpointSlice endpoints —
	// `--shard-external-url` only updates Shard.spec.externalURL, but the
	// endpoint URLs are derived from Shard.spec.virtualWorkspaceURL (kcp
	// keeps these split so the VW server can run on a separate host).
	// Same default-and-override semantics as ShardExternalURL — in
	// practice both want the same value for a single-shard embedded
	// dev setup.
	ShardVirtualWorkspaceURL string

	// StaticAuthTokens are bearer tokens that kcp should accept directly
	// via its token-auth-file mechanism. This allows static token users
	// to be authenticated natively by kcp (needed for workspace mounts).
	StaticAuthTokens []string

	// OIDC options for native kcp authentication. When OIDCIssuerURL and
	// OIDCClientID are both set, kcp will verify bearer tokens against the
	// configured issuer and run requests as the resulting OIDC identity.
	//
	// Defaults are tuned to match the proxy/User CRD identity scheme
	// (User.Spec.RBACIdentity = "railgrid:<email>", see pkg/server/auth/handler.go):
	//   UsernameClaim  = "email"
	//   UsernamePrefix = "railgrid:"
	//   GroupsClaim    = "groups"
	//   GroupsPrefix   = "railgrid:"
	// MappingsFile lists path mappings kcp's built-in proxy forwards to other
	// backends, in the front-proxy's --mapping-file format. This is how the
	// hub's virtual workspaces are mounted on kcp's address.
	MappingsFile string

	// CORSAllowedOrigins are the origins a browser may call kcp from, as
	// anchored regular expressions: the console's, which the hub serves on
	// an address of its own. Empty allows none.
	CORSAllowedOrigins []string

	OIDCIssuerURL      string
	OIDCClientID       string
	OIDCCAFile         string
	OIDCUsernameClaim  string
	OIDCUsernamePrefix string
	OIDCGroupsClaim    string
	OIDCGroupsPrefix   string
	// AddonClientCertFile and AddonClientKeyFile are the client certificate
	// kcp presents at the endpoint an add-on advertises, and AddonCAFile the
	// CA it verifies that endpoint against (default: the system roots).
	AddonClientCertFile string
	AddonClientKeyFile  string
	AddonCAFile         string

	// AdmissionConfigFile is kcp's --admission-control-config-file: an
	// apiserver AdmissionConfiguration. It is the one way to configure the
	// global validating webhook, which has no per-workspace object by design.
	AdmissionConfigFile string
	// AuditPolicyFile and AuditWebhookConfigFile are kcp's --audit-policy-file
	// and --audit-webhook-config-file. Both or neither.
	AuditPolicyFile        string
	AuditWebhookConfigFile string
}

// EmbeddedKCP wraps a kcp server that runs in-process.
type EmbeddedKCP struct {
	opts   EmbeddedKCPOptions
	server *server.Server

	// readyCh is closed when kcp is ready to serve requests.
	readyCh chan struct{}
	// adminConfig is the rest.Config for the kcp admin user.
	adminConfig *rest.Config
}

// NewEmbeddedKCP creates a new embedded kcp instance.
func NewEmbeddedKCP(opts EmbeddedKCPOptions) *EmbeddedKCP {
	if opts.RootDir == "" {
		opts.RootDir = ".kcp"
	}
	if opts.SecurePort == 0 {
		opts.SecurePort = 6443
	}
	if len(opts.BatteriesInclude) == 0 {
		opts.BatteriesInclude = []string{"admin", "user"}
	}
	return &EmbeddedKCP{
		opts:    opts,
		readyCh: make(chan struct{}),
	}
}

// Run starts the embedded kcp server and blocks until context is cancelled.
// It returns an error if the server fails to start.
func (e *EmbeddedKCP) Run(ctx context.Context) error {
	logger := klog.FromContext(ctx)
	logger.Info("Starting embedded kcp server", "rootDir", e.opts.RootDir, "securePort", e.opts.SecurePort)

	// An add-on's verbs are custom subresources kcp forwards to the add-on's
	// server. kcp finds where through an object it replicates with the cache
	// APIs; without the gate the verbs answer 404.
	if err := utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", kcpfeatures.CacheAPIs)); err != nil {
		return fmt.Errorf("enabling the CacheAPIs feature gate: %w", err)
	}

	// Create kcp server options.
	kcpOpts := serveroptions.NewOptions(e.opts.RootDir)
	if err := configureEmbeddedEtcd(kcpOpts, e.opts.EtcdClientPort, e.opts.EtcdPeerPort); err != nil {
		return err
	}

	// Configure secure serving.
	kcpOpts.GenericControlPlane.SecureServing.BindPort = e.opts.SecurePort
	if e.opts.BindAddress != "" {
		kcpOpts.GenericControlPlane.SecureServing.BindAddress = net.ParseIP(e.opts.BindAddress)
	}

	kcpOpts.Extra.AdditionalMappingsFile = e.opts.MappingsFile
	kcpOpts.GenericControlPlane.GenericServerRunOptions.CorsAllowedOriginList = e.opts.CORSAllowedOrigins

	// What kcp is to an add-on's server. It forwards requests there and
	// names who they are from; the certificate is how the add-on knows the
	// naming is kcp's.
	kcpOpts.Extra.VirtualResourceEndpointClientCertFile = e.opts.AddonClientCertFile
	kcpOpts.Extra.VirtualResourceEndpointClientKeyFile = e.opts.AddonClientKeyFile
	kcpOpts.Extra.VirtualResourceEndpointCAFile = e.opts.AddonCAFile

	// Use provided TLS cert/key instead of auto-generated ones.
	if e.opts.TLSCertFile != "" && e.opts.TLSKeyFile != "" {
		kcpOpts.GenericControlPlane.SecureServing.ServerCert.CertKey.CertFile = e.opts.TLSCertFile
		kcpOpts.GenericControlPlane.SecureServing.ServerCert.CertKey.KeyFile = e.opts.TLSKeyFile
	}

	// Set the shard external URL kcp publishes into EndpointSlice
	// statuses. See ShardExternalURL doc comment for the kind-pod case.
	// The virtual-workspace URL is set in lockstep because the
	// APIExport / CachedResource EndpointSlice endpoint URLs are
	// derived from Shard.spec.virtualWorkspaceURL, not externalURL.
	if e.opts.ShardExternalURL != "" {
		kcpOpts.Extra.ShardExternalURL = e.opts.ShardExternalURL
	}
	if e.opts.ShardVirtualWorkspaceURL != "" {
		kcpOpts.Extra.ShardVirtualWorkspaceURL = e.opts.ShardVirtualWorkspaceURL
	}

	// Write static token auth file for kcp if static tokens are configured.
	// This lets kcp authenticate static token users natively.
	if len(e.opts.StaticAuthTokens) > 0 {
		if err := os.MkdirAll(e.opts.RootDir, 0700); err != nil {
			return fmt.Errorf("creating kcp root directory: %w", err)
		}
		tokenFilePath := filepath.Join(e.opts.RootDir, "token-auth-file.csv")
		var lines []string
		for _, token := range e.opts.StaticAuthTokens {
			if token == "" {
				continue
			}
			// Same identity the proxy (pkg/server/proxy) gives the User, so
			// the kcp-side username matches its RBAC bindings.
			id := identity.NewStaticToken(token)
			// Format: token,user,uid,"group1,group2"
			lines = append(lines, fmt.Sprintf("%s,%s,%s,\"system:authenticated\"", token, id.RBACIdentity, id.UID))
		}
		if len(lines) > 0 {
			if err := os.WriteFile(tokenFilePath, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
				return fmt.Errorf("writing token auth file: %w", err)
			}
			kcpOpts.GenericControlPlane.Authentication.TokenFile.TokenFile = tokenFilePath
			logger.Info("Static token auth file configured for kcp", "path", tokenFilePath, "tokens", len(lines))
		}
	}

	// Configure OIDC authentication if provided. This lets kcp verify bearer
	// tokens issued by the IdP natively, so the hub proxy can forward user
	// tokens unchanged and have kcp enforce per-user RBAC.
	if e.opts.OIDCIssuerURL != "" && e.opts.OIDCClientID != "" {
		oidcOpts := kcpOpts.GenericControlPlane.Authentication.OIDC
		oidcOpts.IssuerURL = e.opts.OIDCIssuerURL
		oidcOpts.ClientID = e.opts.OIDCClientID
		if e.opts.OIDCUsernameClaim != "" {
			oidcOpts.UsernameClaim = e.opts.OIDCUsernameClaim
		} else {
			oidcOpts.UsernameClaim = "email"
		}
		if e.opts.OIDCUsernamePrefix != "" {
			oidcOpts.UsernamePrefix = e.opts.OIDCUsernamePrefix
		} else {
			oidcOpts.UsernamePrefix = "railgrid:"
		}
		if e.opts.OIDCGroupsClaim != "" {
			oidcOpts.GroupsClaim = e.opts.OIDCGroupsClaim
		} else {
			oidcOpts.GroupsClaim = "groups"
		}
		if e.opts.OIDCGroupsPrefix != "" {
			oidcOpts.GroupsPrefix = e.opts.OIDCGroupsPrefix
		} else {
			oidcOpts.GroupsPrefix = "railgrid:"
		}
		if e.opts.OIDCCAFile != "" {
			oidcOpts.CAFile = e.opts.OIDCCAFile
		}
		logger.Info("OIDC authentication configured for kcp",
			"issuer", e.opts.OIDCIssuerURL,
			"clientID", e.opts.OIDCClientID,
			"usernameClaim", oidcOpts.UsernameClaim,
			"usernamePrefix", oidcOpts.UsernamePrefix)
	}

	if e.opts.AdmissionConfigFile != "" {
		if _, err := os.Stat(e.opts.AdmissionConfigFile); err != nil {
			return fmt.Errorf("kcp admission config file: %w", err)
		}
		kcpOpts.GenericControlPlane.Admission.GenericAdmission.ConfigFile = e.opts.AdmissionConfigFile
		logger.Info("kcp admission configuration file set", "path", e.opts.AdmissionConfigFile)
	}

	// kube's audit webhook defaults to batch mode, which is what a metering
	// sink wants: a request never waits for the sink.
	if (e.opts.AuditPolicyFile == "") != (e.opts.AuditWebhookConfigFile == "") {
		return fmt.Errorf("kcp audit: --kcp-audit-policy-file and --kcp-audit-webhook-config-file must be set together")
	}
	if e.opts.AuditPolicyFile != "" {
		for _, p := range []string{e.opts.AuditPolicyFile, e.opts.AuditWebhookConfigFile} {
			if _, err := os.Stat(p); err != nil {
				return fmt.Errorf("kcp audit file: %w", err)
			}
		}
		kcpOpts.GenericControlPlane.Audit.PolicyFile = e.opts.AuditPolicyFile
		kcpOpts.GenericControlPlane.Audit.WebhookOptions.ConfigFile = e.opts.AuditWebhookConfigFile
		logger.Info("kcp audit webhook configured", "policy", e.opts.AuditPolicyFile, "webhookConfig", e.opts.AuditWebhookConfigFile)
	}

	// Configure batteries.
	kcpOpts.Extra.BatteriesIncluded = e.opts.BatteriesInclude

	// Complete options.
	completedOpts, err := kcpOpts.Complete(ctx, e.opts.RootDir)
	if err != nil {
		return fmt.Errorf("completing kcp options: %w", err)
	}

	// Validate options.
	if errs := completedOpts.Validate(); len(errs) > 0 {
		return fmt.Errorf("validating kcp options: %v", errs)
	}

	logger.Info("Running kcp with batteries", "batteries", strings.Join(completedOpts.Extra.BatteriesIncluded, ","))

	// Create server config.
	serverConfig, err := server.NewConfig(ctx, *completedOpts)
	if err != nil {
		return fmt.Errorf("creating kcp server config: %w", err)
	}

	exemptForwardedVerbs(serverConfig)

	// Complete the config.
	completedConfig, err := serverConfig.Complete()
	if err != nil {
		return fmt.Errorf("completing kcp server config: %w", err)
	}

	// Start embedded etcd if configured.
	if completedConfig.EmbeddedEtcd.Config != nil {
		logger.Info("Starting embedded etcd")
		if err := embeddedetcd.NewServer(completedConfig.EmbeddedEtcd).Run(ctx); err != nil {
			return fmt.Errorf("starting embedded etcd: %w", err)
		}
	}

	// Create the kcp server.
	e.server, err = server.NewServer(completedConfig)
	if err != nil {
		return fmt.Errorf("creating kcp server: %w", err)
	}

	// Add a post-start hook to signal readiness.
	if err := e.server.AddPostStartHook("railgrid-kcp-ready", func(hookContext genericapiserver.PostStartHookContext) error {
		// Wait for kcp phase 1 bootstrap to complete.
		e.server.WaitForPhase1Finished()

		// Load the admin kubeconfig which authenticates as kcp-admin.
		// KCP regenerates this file on each startup with fresh client certs.
		adminKubeconfigPath := filepath.Join(e.opts.RootDir, "admin.kubeconfig")
		adminConfig, err := clientcmd.BuildConfigFromFlags("", adminKubeconfigPath)
		if err != nil {
			logger.Error(err, "Failed to load admin kubeconfig, using loopback")
			e.adminConfig = rest.CopyConfig(hookContext.LoopbackClientConfig)
			e.adminConfig.Host = clusterURL(e.adminConfig.Host, "root")
		} else {
			e.adminConfig = adminConfig
		}

		// kcp writes its admin.kubeconfig using whichever URL it
		// considers external — when --shard-external-url is set (e.g.
		// https://host.docker.internal:6443 for kind-pod consumers),
		// that's the URL baked into the file. But the hub process is
		// in-process with kcp; routing in-process clients out through
		// host.docker.internal is wrong (extra hop, possible DNS
		// resolution failure for non-Docker hosts) and TLS-broken
		// (the apiserver's cert SAN list doesn't include the rewritten
		// hostname). Always force the in-process admin client back to
		// loopback regardless of TLS cert config.
		//
		// We tell client-go to skip server cert verification because
		// kcp's auto-generated cert may not chain through whatever CA
		// the operator passed via --kcp-tls-cert-file. The connection
		// stays trustworthy because it's localhost-only.
		e.adminConfig.Host = clusterURL(fmt.Sprintf("https://localhost:%d", e.opts.SecurePort), "root")
		e.adminConfig.CAData = nil
		e.adminConfig.CAFile = ""
		e.adminConfig.Insecure = true

		logger.Info("kcp server is ready")
		close(e.readyCh)
		return nil
	}); err != nil {
		return fmt.Errorf("adding post-start hook: %w", err)
	}

	// Run the server (blocks until context is cancelled).
	return e.server.Run(ctx)
}

// Ready returns a channel that is closed when kcp is ready to serve requests.
func (e *EmbeddedKCP) Ready() <-chan struct{} {
	return e.readyCh
}

// AdminConfig returns a rest.Config for the kcp admin user.
// This should only be called after Ready() returns.
func (e *EmbeddedKCP) AdminConfig() *rest.Config {
	return e.adminConfig
}

// AdminKubeconfigPath returns the path to the admin kubeconfig file.
func (e *EmbeddedKCP) AdminKubeconfigPath() string {
	return filepath.Join(e.opts.RootDir, "admin.kubeconfig")
}

// configureEmbeddedEtcd validates explicit ports before startup and preserves
// kcp's defaults when the caller leaves either port unset.
func configureEmbeddedEtcd(opts *serveroptions.Options, clientPort, peerPort int) error {
	for name, port := range map[string]int{"client": clientPort, "peer": peerPort} {
		if port < 0 || port > 65535 {
			return fmt.Errorf("embedded etcd %s port must be between 1 and 65535, or 0 for the default", name)
		}
	}
	opts.EmbeddedEtcd.Enabled = true
	if clientPort != 0 {
		opts.EmbeddedEtcd.ClientPort = strconv.Itoa(clientPort)
	}
	if peerPort != 0 {
		opts.EmbeddedEtcd.PeerPort = strconv.Itoa(peerPort)
	}
	return nil
}

// exemptForwardedVerbs keeps kcp from cutting an add-on's verb off at its
// request timeout: a verb may be a terminal session, a stream, or a command
// that runs for minutes. kcp has two handler chains with a deadline of their
// own, both set before the config is completed:
//
//   - the mini-aggregator, the head of the chain a front-door request
//     (/clusters/...) takes, which took its own copy of the generic config in
//     NewConfig;
//   - the virtual-workspace root server, which serves /services/ and so the
//     APIExport virtual workspace an add-on calls another add-on's verb
//     through (sdk/verbcall). Its config is a RecommendedConfig of its own,
//     with the stock check, which knows no add-on verb.
func exemptForwardedVerbs(c *server.Config) {
	if c == nil {
		return
	}
	if c.MiniAggregator != nil {
		c.MiniAggregator.GenericConfig.LongRunningFunc = longrunning.WithForwardedVerbs(c.MiniAggregator.GenericConfig.LongRunningFunc)
	}
	if c.OptionalVirtual != nil && c.OptionalVirtual.Generic != nil {
		c.OptionalVirtual.Generic.LongRunningFunc = longrunning.WithForwardedVerbs(c.OptionalVirtual.Generic.LongRunningFunc)
	}
}
