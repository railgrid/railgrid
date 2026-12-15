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

package resources

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// Keys of the Secrets the operator creates.
const (
	// KubeconfigKey holds a kubeconfig: in the kcp admin kubeconfig Secret
	// and in every add-on's server kubeconfig Secret.
	KubeconfigKey = "kubeconfig"

	// DatabaseURLKey holds a postgres:// URL: the admin's in the managed
	// Postgres admin Secret, the add-on's own in its database Secret.
	DatabaseURLKey = "url"

	// PostgresPasswordKey holds the managed Postgres superuser's password,
	// next to DatabaseURLKey in the admin Secret, for the server's own
	// POSTGRES_PASSWORD.
	PostgresPasswordKey = "password"

	// DexConfigKey holds the rendered Dex configuration file.
	DexConfigKey = "config.yaml"

	// DexClientIDKey holds the ID of the OAuth client the platform is
	// registered as with the managed Dex. There is no key for a client
	// secret: the client is public and signs in with PKCE.
	DexClientIDKey = "client-id"

	// TLSCertKey and TLSKeyKey hold a certificate and its key in PEM, as in
	// any kubernetes.io/tls Secret. CACertKey holds the certificate of the
	// internal authority that signed it, in the same Secret and in the CA
	// ConfigMap.
	TLSCertKey = "tls.crt"
	TLSKeyKey  = "tls.key"
	CACertKey  = "ca.crt"

	// MeteringAdminTokenKey holds the bearer token of metering's operator
	// API, in MeteringAdminTokenSecretName.
	MeteringAdminTokenKey = "token"

	// MeteringAdmissionConfigKey, MeteringWebhookConfigKey and
	// MeteringAuditPolicyKey are the files of MeteringShardConfigName's
	// ConfigMap. MeteringAuditKubeconfigKey is the file name the audit
	// backend's kubeconfig is mounted and documented under; the Secret of
	// MeteringShardConfigName stores it under KubeconfigKey, the key
	// kcp-operator's audit webhook expects.
	MeteringAdmissionConfigKey = "admission.yaml"
	MeteringWebhookConfigKey   = "globalwebhook.yaml"
	MeteringAuditPolicyKey     = "audit-policy.yaml"
	MeteringAuditKubeconfigKey = "audit-webhook.kubeconfig"
)

// maxNameLength is the longest name every kind the operator creates accepts:
// a Service's is a DNS label.
const maxNameLength = 63

// HubWorkloadName is the hub's workload: a StatefulSet with embedded kcp, a
// Deployment otherwise.
func HubWorkloadName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "hub")
}

// HubServiceName is the Service in front of the hub's pods.
func HubServiceName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "hub")
}

// HubServiceAccountName is the ServiceAccount the hub's pods run as when the
// hub embeds kcp: it publishes kcp's admin kubeconfig with it. A hub with a
// kcp of its own has no account.
func HubServiceAccountName(platform *operatorv1alpha1.Platform) string {
	return HubWorkloadName(platform)
}

// HubRoleName is the Role that lets HubServiceAccountName write the admin
// kubeconfig Secret, and the RoleBinding that grants it.
func HubRoleName(platform *operatorv1alpha1.Platform) string {
	return HubWorkloadName(platform)
}

// KCPAdminKubeconfigSecretName is the Secret with kcp's admin kubeconfig
// under KubeconfigKey, whichever mode spec.kcp is in. Its server is the
// address pods reach kcp at.
func KCPAdminKubeconfigSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-admin-kubeconfig")
}

// KCPHubMappingsConfigMapName is the ConfigMap that tells the administrator
// of an external kcp what to configure on it: the proxy mappings for the hub,
// the authority of the hub's certificate and the flags kcp runs with.
func KCPHubMappingsConfigMapName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-hub-mappings")
}

// KCPServerCAConfigMapName is the ConfigMap with the authority of the
// certificate kcp-operator's front proxy serves, under CACertKey, for the
// public route's BackendTLSPolicy.
func KCPServerCAConfigMapName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-server-ca")
}

// The objects of kcp-operator and cert-manager that spec.kcp.operator
// creates. kcp-operator derives further names from these without shortening
// them, so the kcp sub-reconciler refuses a Platform whose name is long
// enough for one of them to be cut.

// KCPIssuerName is the self-signed cert-manager Issuer kcp's PKI starts from
// when the spec names none.
func KCPIssuerName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-selfsigned")
}

// KCPRootShardName is the RootShard. kcp-operator calls its Service and
// Deployment <name>-kcp.
func KCPRootShardName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "root")
}

// KCPShardName is the Shard with the given index, counted from 1: the root
// shard is the first of spec.kcp.operator.shards and has no index.
func KCPShardName(platform *operatorv1alpha1.Platform, index int32) string {
	return platformName(platform, fmt.Sprintf("shard-%d", index))
}

// KCPFrontProxyName is the FrontProxy.
func KCPFrontProxyName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp")
}

// KCPFrontProxyServiceName is the Service kcp-operator creates for the
// FrontProxy.
func KCPFrontProxyServiceName(platform *operatorv1alpha1.Platform) string {
	return KCPFrontProxyName(platform) + "-front-proxy"
}

// KCPKubeconfigName is the kcp-operator Kubeconfig object the admin
// kubeconfig comes from.
func KCPKubeconfigName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-admin")
}

// KCPSourceKubeconfigSecretName is the Secret kcp-operator writes that
// kubeconfig to. It is not KCPAdminKubeconfigSecretName, which the rest of
// the operator reads: its server is the public address.
func KCPSourceKubeconfigSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-admin-source")
}

// DexDeploymentName is the managed Dex.
func DexDeploymentName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "dex")
}

// DexServiceName is the Service in front of the managed Dex.
func DexServiceName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "dex")
}

// DexConfigSecretName is the Secret with the Dex configuration the operator
// renders, under DexConfigKey.
func DexConfigSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "dex-config")
}

// DexClientSecretName is the Secret that names the platform's OAuth client
// at the managed Dex, under DexClientIDKey. It holds no client secret.
func DexClientSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "dex-client")
}

// DexLocalUserSecretName is the Secret with the local user the managed Dex
// has while no connector is configured: its email and its password.
func DexLocalUserSecretName(platform *operatorv1alpha1.Platform) string {
	return DexDeploymentName(platform) + "-admin"
}

// DexServiceAccountName is the ServiceAccount the managed Dex's pods run as.
// Dex keeps its state in objects of the namespace, written as this account.
func DexServiceAccountName(platform *operatorv1alpha1.Platform) string {
	return DexDeploymentName(platform)
}

// DexRoleName is the Role that lets DexServiceAccountName keep Dex's state,
// and the RoleBinding that grants it: the two are different kinds and share
// the name.
func DexRoleName(platform *operatorv1alpha1.Platform) string {
	return DexDeploymentName(platform)
}

// PostgresStatefulSetName is the managed Postgres.
func PostgresStatefulSetName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "postgres")
}

// PostgresServiceName is the Service in front of the managed Postgres.
func PostgresServiceName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "postgres")
}

// PostgresAdminSecretName is the Secret with the managed Postgres admin URL
// under DatabaseURLKey and its password under PostgresPasswordKey.
func PostgresAdminSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "postgres-admin")
}

// InternalCASecretName is the Secret with the Platform's internal certificate
// authority: its certificate under TLSCertKey and CACertKey, its key under
// TLSKeyKey. Only the operator reads the key.
func InternalCASecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "internal-ca")
}

// InternalCAConfigMapName is the ConfigMap with the internal authority's
// certificate under CACertKey, for what can only reference a ConfigMap: a
// BackendTLSPolicy, a pod that mounts the bundle.
func InternalCAConfigMapName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "internal-ca-bundle")
}

// HubServingCertSecretName is the Secret with the certificate the hub serves
// with, signed by the internal authority.
func HubServingCertSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "hub-tls")
}

// KCPServingCertSecretName is the Secret with the certificate kcp serves
// with when the hub runs it in-process, signed by the internal authority.
func KCPServingCertSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-tls")
}

// KCPAddonClientCertSecretName is the Secret with the client certificate
// embedded kcp presents to an add-on's server when it forwards a request.
func KCPAddonClientCertSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "kcp-addon-client")
}

// DexServingCertSecretName is the Secret with the certificate the managed
// Dex serves with, signed by the internal authority.
func DexServingCertSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "dex-tls")
}

// MeteringControllerName is metering's controller: its Deployment and the
// Service in front of it (the operator API and portal the hub calls).
func MeteringControllerName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "metering")
}

// MeteringWebhookName is metering's enforcement webhook: its Deployment and
// Service, which every kcp shard calls as its global validating webhook.
func MeteringWebhookName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "metering-webhook")
}

// MeteringAuditName is metering's audit sink: its Deployment and Service,
// every kcp shard's audit webhook backend.
func MeteringAuditName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "metering-audit")
}

// MeteringKubeconfigSecretName is the Secret with the kubeconfig metering
// runs with under KubeconfigKey: an administrator of its workspace, minted
// by the hub for the SystemWorkspace.
func MeteringKubeconfigSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "metering-kubeconfig")
}

// MeteringAdminTokenSecretName is the Secret with the bearer token of the
// controller's operator API under MeteringAdminTokenKey. init publishes the
// same token into metering's workspace, where the hub reads it.
func MeteringAdminTokenSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "metering-admin")
}

// MeteringDatabaseSecretName is the Secret with the controller's postgres://
// URL under DatabaseURLKey, when the operator provisions the database.
func MeteringDatabaseSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "metering-db")
}

// MeteringDatabaseJobName is the Job that creates metering's role and
// database for the inputs that hash to hash, named as AddonDatabaseJobName
// names an add-on's.
func MeteringDatabaseJobName(platform *operatorv1alpha1.Platform, hash string) string {
	if len(hash) > 10 {
		hash = hash[:10]
	}
	return platformName(platform, "metering-db-"+hash)
}

// MeteringWebhookCertSecretName is the Secret with the certificate the
// enforcement webhook serves with, signed by the internal authority, whose
// certificate is the shards' caBundle.
func MeteringWebhookCertSecretName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "metering-webhook-tls")
}

// MeteringShardConfigName is what a kcp shard mounts to call metering: a
// ConfigMap with the AdmissionConfiguration, the
// ValidatingWebhookConfiguration it points at and the audit policy, and a
// Secret of the same name with the audit backend's kubeconfig.
func MeteringShardConfigName(platform *operatorv1alpha1.Platform) string {
	return platformName(platform, "metering-shard")
}

// RouteName is the HTTPRoute that publishes a component of the Platform, and
// the BackendTLSPolicy of that component's Service: the two are different
// kinds and share the name.
func RouteName(platform *operatorv1alpha1.Platform, component string) string {
	return platformName(platform, component)
}

// AddonDeploymentName is the add-on's server.
func AddonDeploymentName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "")
}

// AddonServiceName is the Service in front of the add-on's server: the
// address kcp reaches it at.
func AddonServiceName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "")
}

// AddonKubeconfigSecretName is the Secret with the kubeconfig the add-on's
// init wrote, under KubeconfigKey: the identity its server runs as.
func AddonKubeconfigSecretName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "kubeconfig")
}

// AddonServingCertSecretName is the Secret with the certificate the add-on's
// server serves kcp with.
func AddonServingCertSecretName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "tls")
}

// AddonDatabaseSecretName is the Secret with the URL of the database the
// operator provisioned for the add-on, under DatabaseURLKey.
func AddonDatabaseSecretName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "database")
}

// AddonInitJobName is the Job that runs the add-on's init for the inputs
// that hash to hash. The hash is part of the name so that changed inputs get
// a new Job and unchanged ones find the Job that already ran.
func AddonInitJobName(addon *operatorv1alpha1.PlatformAddon, hash string) string {
	if len(hash) > 10 {
		hash = hash[:10]
	}
	return addonName(addon, "init-"+hash)
}

// AddonAdminKubeconfigSecretName is the Secret with kcp's admin kubeconfig
// addressed at the add-on's workspace, under KubeconfigKey. Only the add-on's
// init Job mounts it.
func AddonAdminKubeconfigSecretName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "admin-kubeconfig")
}

// AddonInitServiceAccountName is the ServiceAccount the add-on's init Job
// runs as.
func AddonInitServiceAccountName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "init")
}

// AddonInitRoleName is the Role that lets AddonInitServiceAccountName write
// the server's kubeconfig Secret, and the RoleBinding that grants it.
func AddonInitRoleName(addon *operatorv1alpha1.PlatformAddon) string {
	return addonName(addon, "init")
}

// AddonDatabaseJobName is the Job that creates the add-on's role and
// database for the inputs that hash to hash, named as AddonInitJobName names
// the init Job.
func AddonDatabaseJobName(addon *operatorv1alpha1.PlatformAddon, hash string) string {
	if len(hash) > 10 {
		hash = hash[:10]
	}
	return addonName(addon, "db-"+hash)
}

// AddonDataClaimName is the volume claim of the add-on's durable data
// directories: <platform>-addon-<name>-data, or -shared-data with
// spec.storage.accessMode ReadWriteMany. A claim's access mode cannot be
// changed, so the two are different claims. It is not owned by the
// PlatformAddon and stays when that is deleted.
func AddonDataClaimName(addon *operatorv1alpha1.PlatformAddon) string {
	if addon.Spec.Storage.Shared() {
		return addonName(addon, "shared-data")
	}
	return addonName(addon, "data")
}

// AddonRouteName is the HTTPRoute that publishes the add-on's public
// listener on the Platform's Gateway.
func AddonRouteName(addon *operatorv1alpha1.PlatformAddon) string {
	return bounded(addon.Spec.PlatformRef.Name + "-" + AddonRouteComponent(addon))
}

// AddonRouteComponent labels that HTTPRoute.
func AddonRouteComponent(addon *operatorv1alpha1.PlatformAddon) string {
	return "addon-" + addon.Name + "-public"
}

// platformName is <platform>-<suffix>.
func platformName(platform *operatorv1alpha1.Platform, suffix string) string {
	return bounded(platform.Name + "-" + suffix)
}

// addonName is <platform>-addon-<add-on>[-<suffix>]. The "addon" segment
// keeps an add-on's objects apart from the Platform's own whatever the
// add-on is called.
func addonName(addon *operatorv1alpha1.PlatformAddon, suffix string) string {
	name := addon.Spec.PlatformRef.Name + "-addon-" + addon.Name
	if suffix != "" {
		name += "-" + suffix
	}
	return bounded(name)
}

// bounded returns name when it fits a DNS label. A longer one is cut and
// ends in a hash of the whole, so two long names that share a prefix stay
// distinct and the result is the same on every call.
func bounded(name string) string {
	if len(name) <= maxNameLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(sum[:])[:8]
	head := name[:maxNameLength-len(suffix)-1]
	for len(head) > 0 && (head[len(head)-1] == '-' || head[len(head)-1] == '.') {
		head = head[:len(head)-1]
	}
	return head + "-" + suffix
}
