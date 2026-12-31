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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	// PlatformConditionIdentityReady reports whether the identity provider
	// the platform signs users in with is resolved: the managed Dex is
	// available, or the external issuer's settings hold up as far as the
	// cluster's own API can tell. The operator does not contact an
	// external issuer; the hub does, when it starts.
	PlatformConditionIdentityReady = "IdentityReady"

	// PlatformConditionKCPReady reports whether the hub can be started
	// against kcp. With embedded kcp that is before kcp itself runs: the hub
	// is the process that runs it.
	PlatformConditionKCPReady = "KCPReady"

	// PlatformConditionDatabaseReady reports whether the Postgres the
	// add-ons get their databases from accepts connections as its admin.
	PlatformConditionDatabaseReady = "DatabaseReady"

	// PlatformConditionHubReady reports whether the hub is rolled out at
	// spec.version and, when the operator manages routes, published.
	PlatformConditionHubReady = "HubReady"

	// PlatformConditionMeteringReady reports whether metering
	// (spec.metering) is installed: its workspace exists, its three
	// workloads are rolled out and kcp's shards are configured to call
	// its webhook and audit sink. It is True for a Platform without
	// metering, and it is no part of Ready: metering fails open, so a
	// metering that is not ready holds back neither the add-ons nor the
	// platform services that wait for Ready.
	PlatformConditionMeteringReady = "MeteringReady"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories=railgrid
// +kubebuilder:printcolumn:name="Version",type="string",JSONPath=".spec.version"
// +kubebuilder:printcolumn:name="URL",type="string",JSONPath=".spec.externalURL"
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Reason",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].reason",priority=1
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Platform is one installation of Railgrid: kcp, the hub behind it, the
// identity provider users sign in with and the Postgres its add-ons use. The
// operator runs all of it in the Platform's namespace, owned by the Platform.
type Platform struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PlatformSpec   `json:"spec,omitempty"`
	Status PlatformStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PlatformList is a list of Platforms.
type PlatformList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Platform `json:"items"`
}

// PlatformSpec is the installation an administrator asks for.
//
// +kubebuilder:validation:XValidation:rule="!has(self.kcp.embedded) || !has(self.hub) || !has(self.hub.replicas) || self.hub.replicas <= 1",message="hub.replicas must be 1 with kcp.embedded: the hub runs kcp in-process on one volume"
type PlatformSpec struct {
	// Version is the Railgrid release to run. Every image the operator
	// deploys is tagged with it unless spec.images overrides that image.
	// Empty, the platform runs the operator's own release (its chart's
	// appVersion), so it moves whenever the operator is upgraded.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`
	Version string `json:"version,omitempty"`

	// ImageRegistry is where the images are pulled from: a component's
	// image is <imageRegistry>/railgrid-<component>:<version>.
	//
	// +optional
	// +kubebuilder:default="ghcr.io/railgrid"
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ImageRegistry string `json:"imageRegistry,omitempty"`

	// Images overrides the image of single components with a full image
	// reference, keyed by component: hub, dex, or an add-on's name. It is
	// meant for development; a release is installed with version alone.
	//
	// Two keys name images that are not part of the release. "postgres"
	// is the Postgres image: the managed server's, in place of
	// spec.database.managed.image, and the client the add-ons' databases
	// are created with. "kcp" is the kcp image kcp-operator runs
	// (spec.kcp.operator): it is set on the RootShard, every Shard and the
	// FrontProxy, and must be <repository>:<tag>, which is all kcp-operator
	// takes. Unset, kcp-operator runs the kcp release it supports.
	//
	// +optional
	// +kubebuilder:validation:MaxProperties=32
	Images map[string]string `json:"images,omitempty"`

	// ExternalURL is the public address of the console: the hub's web
	// listener, where people open the platform. The console and nothing
	// else is served there.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://[^/?#]+$`
	ExternalURL string `json:"externalURL"`

	// APIURL is the public address of kcp's API: its front proxy's, or
	// embedded kcp's. Every /services path is there, the sign-in included:
	// the identity provider redirects back to it, the kubeconfigs handed
	// out at login point at it, the console calls it across origins (kcp
	// allows ExternalURL's origin), and the add-ons hand it to what dials
	// in from outside. A different host from ExternalURL's.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://[^/?#]+$`
	APIURL string `json:"apiURL"`

	// KCP says where kcp comes from. Exactly one of its fields is set.
	//
	// +kubebuilder:validation:Required
	KCP PlatformKCP `json:"kcp"`

	// Gateway is the Gateway API Gateway the platform is published through.
	// It is always brought by the administrator: the operator references
	// it and never installs a Gateway or a Gateway controller.
	//
	// +kubebuilder:validation:Required
	Gateway PlatformGateway `json:"gateway"`

	// Identity says how users sign in. Exactly one of its fields is set;
	// unset, the operator runs Dex.
	//
	// +optional
	// +kubebuilder:default={dex: {}}
	Identity PlatformIdentity `json:"identity,omitempty"`

	// Database says which Postgres the add-ons get their databases from.
	// Exactly one of its fields is set; unset, the operator runs one.
	//
	// +optional
	// +kubebuilder:default={managed: {}}
	Database PlatformDatabase `json:"database,omitempty"`

	// Hub configures the hub workload.
	//
	// +optional
	Hub *PlatformHub `json:"hub,omitempty"`

	// Metering installs contrib-metering as the platform's plans, usage,
	// limits and billing service: a platform service the operator runs
	// itself, in the kcp workspace root:railgrid:system:services:metering,
	// and wires into every kcp shard as its global validating webhook and
	// audit backend. Unset, there is no metering: Organizations have no
	// Account, nothing is counted or limited, and nothing is sold.
	//
	// +optional
	Metering *PlatformMetering `json:"metering,omitempty"`
}

// PlatformMetering is the metering installation an administrator asks for.
// The Plans, and the MeteringConfigs that say which resources count, are
// not here: an administrator applies them into metering's workspace with
// the kubeconfig status.metering.kubeconfigSecretRef holds.
type PlatformMetering struct {
	// Image is the contrib-metering image, a full image reference. It is
	// not part of a Railgrid release, so the operator knows no default.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Image string `json:"image"`

	// ImagePullSecrets are the Secrets, in the same namespace, the image is
	// pulled with.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=8
	ImagePullSecrets []LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// DefaultPlan names the Plan a new Organization starts on. It is the
	// controller's default plan and, unless spec.hub.meteringDefaultPlan
	// says otherwise, the hub's. The Plan itself is the administrator's to
	// apply.
	//
	// +optional
	// +kubebuilder:default=free
	// +kubebuilder:validation:MaxLength=63
	DefaultPlan string `json:"defaultPlan,omitempty"`

	// DatabaseSecretRef holds a postgres:// URL the controller keeps the
	// usage ledger in. Unset, the operator provisions a database from
	// spec.database, as it does for an add-on.
	//
	// +optional
	DatabaseSecretRef *SecretKeyReference `json:"databaseSecretRef,omitempty"`

	// Billing turns on selling plans through Stripe. Unset, plans limit
	// and usage is counted, but nothing can be bought: a platform manager
	// moves an Organization between plans.
	//
	// +optional
	Billing *MeteringBilling `json:"billing,omitempty"`

	// AdditionalGroups are API groups, beyond those of the first-party
	// add-ons, whose creates and deletes go through metering's enforcement
	// webhook and whose requests are audited for request cost: the groups
	// of custom add-ons (PlatformAddon spec.custom) that report usage. A
	// group here is metered like a first-party one; which of its kinds
	// count is still said by the MeteringConfigs in metering's workspace.
	// Changing the list rolls the kcp shards, which read it at start.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+$`
	AdditionalGroups []string `json:"additionalGroups,omitempty"`

	// Resources are the controller container's resource requirements. The
	// webhook and the audit sink get the operator's defaults.
	//
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// ExtraArgs are appended to the controller's command line as written.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

// MeteringBilling is Stripe subscription billing: the controller runs with
// the Stripe usage backend and sells the Plans that name a Stripe Price.
type MeteringBilling struct {
	// SecretRef names the Secret, in the same namespace, with the Stripe
	// credentials: a restricted API key under the key apiKey and the
	// webhook destination's signing secret under webhookSecret. The
	// destination's URL is spec.apiURL followed by /services/billing/webhook.
	//
	// +kubebuilder:validation:Required
	SecretRef LocalObjectReference `json:"secretRef"`

	// ReturnURL is where Checkout and the Customer Portal send a user who
	// was given no return address. Unset, spec.externalURL.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	ReturnURL string `json:"returnURL,omitempty"`

	// ResyncInterval is how often every subscription is re-read from
	// Stripe, which repairs a lost webhook event. Unset, the controller's
	// default (6h).
	//
	// +optional
	ResyncInterval *metav1.Duration `json:"resyncInterval,omitempty"`
}

// PlatformKCP is the source of kcp.
//
// +kubebuilder:validation:XValidation:rule="(has(self.embedded) ? 1 : 0) + (has(self.operator) ? 1 : 0) + (has(self.external) ? 1 : 0) == 1",message="exactly one of embedded, operator or external must be set"
type PlatformKCP struct {
	// Embedded runs kcp inside the hub process. The hub is then a
	// StatefulSet of one replica with a volume for kcp's data.
	//
	// +optional
	Embedded *EmbeddedKCP `json:"embedded,omitempty"`

	// Operator has kcp-operator run kcp: the operator creates its
	// RootShard, Shard and FrontProxy objects. kcp-operator must be
	// installed on the cluster.
	//
	// +optional
	Operator *OperatorKCP `json:"operator,omitempty"`

	// External uses a kcp that already runs.
	//
	// +optional
	External *ExternalKCP `json:"external,omitempty"`
}

// EmbeddedKCP configures the kcp the hub runs in-process.
type EmbeddedKCP struct {
	// Storage is the size of the volume kcp's data, its etcd included, is
	// kept on.
	//
	// +optional
	// +kubebuilder:default="20Gi"
	Storage resource.Quantity `json:"storage,omitempty"`

	// StorageClassName is the volume's storage class. Unset, the cluster's
	// default is used.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	StorageClassName *string `json:"storageClassName,omitempty"`
}

// OperatorKCP configures the kcp that kcp-operator runs.
type OperatorKCP struct {
	// Shards is how many shards kcp runs, the root shard included.
	//
	// +optional
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=16
	Shards int32 `json:"shards,omitempty"`

	// Etcd is the etcd kcp stores its data in. The operator does not run
	// one.
	//
	// +kubebuilder:validation:Required
	Etcd KCPEtcd `json:"etcd"`

	// Certificates says where kcp's certificates come from. Unset, the
	// operator creates a self-signed cert-manager Issuer for them.
	//
	// +optional
	Certificates *KCPCertificates `json:"certificates,omitempty"`
}

// KCPCertificates says where the certificates of kcp-operator's kcp come
// from.
type KCPCertificates struct {
	// IssuerRef names the cert-manager issuer kcp-operator starts kcp's
	// PKI from: it issues kcp's certificate authorities. Unset, the
	// operator creates a self-signed Issuer, owned by the Platform, and
	// uses that.
	//
	// +optional
	IssuerRef *KCPIssuerReference `json:"issuerRef,omitempty"`
}

// KCPIssuerReference names a cert-manager Issuer of the Platform's namespace,
// or a ClusterIssuer.
type KCPIssuerReference struct {
	// Group is the issuer's API group.
	//
	// +optional
	// +kubebuilder:default="cert-manager.io"
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Group string `json:"group,omitempty"`

	// Kind is the issuer's kind.
	//
	// +optional
	// +kubebuilder:default=Issuer
	// +kubebuilder:validation:Enum=Issuer;ClusterIssuer
	Kind string `json:"kind,omitempty"`

	// Name is the issuer's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// KCPEtcd names an etcd cluster.
type KCPEtcd struct {
	// Endpoints are the client URLs of the etcd members.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=2048
	// +listType=set
	Endpoints []string `json:"endpoints"`

	// TLSSecretRef names a kubernetes.io/tls Secret with the client
	// certificate kcp presents to etcd, and the CA etcd is verified
	// against under ca.crt. Unset, etcd is reached without client
	// certificates.
	//
	// +optional
	TLSSecretRef *LocalObjectReference `json:"tlsSecretRef,omitempty"`
}

// ExternalKCP names a kcp that already runs.
type ExternalKCP struct {
	// KubeconfigSecretRef holds an admin kubeconfig for that kcp. Its
	// server must be reachable from the cluster's pods.
	//
	// +kubebuilder:validation:Required
	KubeconfigSecretRef SecretKeyReference `json:"kubeconfigSecretRef"`

	// HubURL is the address that kcp reaches the hub at, for a kcp the
	// hub's in-cluster Service name does not resolve from: one outside the
	// cluster. It is what the proxy mappings the operator publishes for
	// that kcp name as their backend, and its host is added to the hub's
	// serving certificate. Whoever sets it routes it to the Service in
	// status.services.hub without terminating TLS. Unset, it is the
	// Service's own address.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://[^/?#]+$`
	HubURL string `json:"hubURL,omitempty"`
}

// PlatformGateway references the Gateway the platform is published through.
//
// +kubebuilder:validation:XValidation:rule="(has(self.manageRoutes) && !self.manageRoutes) || has(self.parentRef)",message="parentRef is required unless manageRoutes is false"
type PlatformGateway struct {
	// ParentRef is the Gateway listener the operator's routes attach to.
	//
	// +optional
	ParentRef *GatewayParentReference `json:"parentRef,omitempty"`

	// ManageRoutes has the operator create the routes that publish the
	// platform on ParentRef. False, it creates none and only reports the
	// Services to route to in status.services.
	//
	// +optional
	// +kubebuilder:default=true
	ManageRoutes *bool `json:"manageRoutes,omitempty"`

	// CASecretRef holds the PEM CA bundle the Gateway's public certificates,
	// the ones spec.externalURL and spec.apiURL answer with, are verified
	// against. It is for the callers of those addresses that do not have
	// the administrator's trust store: the hub and kcp fetching the managed
	// Dex's keys, and the edge agents the edges add-on hands the bundle
	// to. Unset, the certificates are publicly trusted and the system roots
	// are used.
	//
	// +optional
	CASecretRef *SecretKeyReference `json:"caSecretRef,omitempty"`
}

// GatewayParentReference names a Gateway and, optionally, one of its
// listeners.
type GatewayParentReference struct {
	// Name is the Gateway's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Namespace is the Gateway's namespace. Unset, it is the Platform's.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace,omitempty"`

	// SectionName is the listener to attach to. Unset, the routes attach to
	// every listener that admits them.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=253
	SectionName string `json:"sectionName,omitempty"`
}

// PlatformIdentity is how users sign in.
//
// +kubebuilder:validation:XValidation:rule="(has(self.dex) ? 1 : 0) + (has(self.oidc) ? 1 : 0) == 1",message="exactly one of dex or oidc must be set"
type PlatformIdentity struct {
	// Dex has the operator run Dex as the platform's issuer.
	//
	// +optional
	Dex *DexIdentity `json:"dex,omitempty"`

	// OIDC uses an issuer that already runs.
	//
	// +optional
	OIDC *OIDCIdentity `json:"oidc,omitempty"`
}

// DexIdentity configures the Dex the operator runs.
type DexIdentity struct {
	// Connectors are the upstream identity providers, each an entry of
	// Dex's own "connectors" configuration, passed through as written.
	// Credentials do not belong here; put connectors that carry them in
	// ConfigSecretRef.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=32
	Connectors []DexConnector `json:"connectors,omitempty"`

	// ConfigSecretRef holds further connectors: a YAML list in the same
	// form as Connectors, appended to it. It is where a connector with a
	// client secret goes.
	//
	// +optional
	ConfigSecretRef *SecretKeyReference `json:"configSecretRef,omitempty"`

	// Hostname is the public host Dex is served at; its issuer is
	// https://<hostname>/dex. Unset, it is the host of spec.externalURL.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?$`
	Hostname string `json:"hostname,omitempty"`

	// LinkVerifiedEmailIssuers are the issuers whose identities are linked,
	// on first sign-in, onto the one existing user with the same verified
	// email. Listing an issuer trusts it to verify email ownership. With
	// the managed Dex it keeps the users of an issuer the platform signed
	// in with before, or of the Dex itself across a change of connector.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=2048
	LinkVerifiedEmailIssuers []string `json:"linkVerifiedEmailIssuers,omitempty"`
}

// DexConnector is one entry of Dex's "connectors" configuration. The operator
// does not interpret it.
//
// +kubebuilder:pruning:PreserveUnknownFields
// +kubebuilder:validation:Type=object
type DexConnector struct {
	runtime.RawExtension `json:",inline"`
}

// OIDCIdentity names an OIDC issuer that already runs.
type OIDCIdentity struct {
	// IssuerURL is the issuer, as it appears in the tokens' iss claim.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://`
	IssuerURL string `json:"issuerURL"`

	// ClientID is the client the platform is registered as with the issuer.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ClientID string `json:"clientID"`

	// CASecretRef holds the PEM CA bundle the issuer's certificate is
	// verified against. Unset, the system roots are used.
	//
	// +optional
	CASecretRef *SecretKeyReference `json:"caSecretRef,omitempty"`

	// BrowserAuthURL overrides the authorization endpoint browsers are
	// redirected to. Discovery, token exchange and issuer validation keep
	// using IssuerURL.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://`
	BrowserAuthURL string `json:"browserAuthURL,omitempty"`

	// LinkVerifiedEmailIssuers are the issuers whose identities are linked,
	// on first sign-in, onto the one existing user with the same verified
	// email. Listing an issuer trusts it to verify email ownership.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=2048
	LinkVerifiedEmailIssuers []string `json:"linkVerifiedEmailIssuers,omitempty"`
}

// PlatformDatabase is the Postgres the add-ons get their databases from.
//
// +kubebuilder:validation:XValidation:rule="(has(self.managed) ? 1 : 0) + (has(self.external) ? 1 : 0) == 1",message="exactly one of managed or external must be set"
type PlatformDatabase struct {
	// Managed has the operator run Postgres: one replica on one volume. It
	// is not highly available.
	//
	// +optional
	Managed *ManagedDatabase `json:"managed,omitempty"`

	// External uses a Postgres that already runs.
	//
	// +optional
	External *ExternalDatabase `json:"external,omitempty"`
}

// ManagedDatabase configures the Postgres the operator runs.
type ManagedDatabase struct {
	// Storage is the size of the data volume.
	//
	// +optional
	// +kubebuilder:default="20Gi"
	Storage resource.Quantity `json:"storage,omitempty"`

	// StorageClassName is the volume's storage class. Unset, the cluster's
	// default is used.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	StorageClassName *string `json:"storageClassName,omitempty"`

	// Image is the Postgres image.
	//
	// +optional
	// +kubebuilder:default="postgres:17"
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Image string `json:"image,omitempty"`

	// Resources are the Postgres container's resource requirements. Unset,
	// it requests a tenth of a CPU and 256Mi of memory and has no limit.
	//
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`
}

// ExternalDatabase names a Postgres that already runs.
type ExternalDatabase struct {
	// AdminSecretRef holds a postgres:// URL of a role that may create
	// databases and roles. The operator creates one database and one role
	// per add-on with it.
	//
	// +kubebuilder:validation:Required
	AdminSecretRef SecretKeyReference `json:"adminSecretRef"`
}

// PlatformHub configures the hub workload.
type PlatformHub struct {
	// Replicas is how many hub pods run. With embedded kcp it is 1.
	//
	// +optional
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	Replicas *int32 `json:"replicas,omitempty"`

	// Resources are the hub container's resource requirements.
	//
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// ExtraArgs are appended to the hub's command line as written.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	ExtraArgs []string `json:"extraArgs,omitempty"`

	// DefaultOrgsPerUser is how many organizations one user may create.
	// Unset, the hub's own default applies.
	//
	// +optional
	// +kubebuilder:validation:Minimum=1
	DefaultOrgsPerUser *int32 `json:"defaultOrgsPerUser,omitempty"`

	// FreeOrgsPerUser is how many shared organizations on the default
	// metering plan one user may administer at once. It applies only once
	// the metering platform service is installed. Unset, the hub's own
	// default applies.
	//
	// +optional
	// +kubebuilder:validation:Minimum=0
	FreeOrgsPerUser *int32 `json:"freeOrgsPerUser,omitempty"`

	// FreeOrgMembers is how many distinct users (including pending email
	// invitations) may belong to a shared organization on the default
	// metering plan. Setting 0 disables the cap. It applies only once the
	// metering platform service is installed. Unset, the hub's own default
	// applies.
	//
	// +optional
	// +kubebuilder:validation:Minimum=0
	FreeOrgMembers *int32 `json:"freeOrgMembers,omitempty"`

	// MeteringDefaultPlan names the metering Plan a new organization starts
	// on, once the metering platform service is installed. Unset, the hub's
	// own default applies.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	MeteringDefaultPlan string `json:"meteringDefaultPlan,omitempty"`

	// TrustedProxyCIDRs are the address ranges of the reverse proxies
	// requests reach the hub through; only their X-Forwarded-For is
	// believed. Never include ranges clients connect from.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=64
	TrustedProxyCIDRs []string `json:"trustedProxyCIDRs,omitempty"`

	// DisableTokenLogin removes the interactive static-token login.
	//
	// +optional
	DisableTokenLogin bool `json:"disableTokenLogin,omitempty"`

	// ManagementUsers are the platform managers: the only callers the
	// hub's management API admits. An entry names one person by their
	// User's name, their email or their kcp identity (railgrid:<email>).
	// Unset, the managed Dex's local user is the one manager while Dex has
	// it (status.identity.localUserEmail), and otherwise nobody is.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=320
	// +kubebuilder:validation:items:Pattern=`^[^\s,]+$`
	ManagementUsers []string `json:"managementUsers,omitempty"`

	// PortalFrameSources are further sources the portal may show in a
	// frame, each a source expression of the Content-Security-Policy
	// frame-src directive, such as https://*.preview.example.com. Keep it
	// narrow. The API's origin (spec.apiURL) and the application domain of
	// every add-on's RuntimeCluster (https://*.<appBaseDomain>) are allowed
	// without being listed here.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=2048
	// +kubebuilder:validation:items:Pattern=`^[^\s,;]+$`
	PortalFrameSources []string `json:"portalFrameSources,omitempty"`

	// Telemetry configures product telemetry and anonymous daily instance
	// reporting for the hub. Unset, the hub's defaults apply: tagged releases
	// report anonymously to telemetry.railgrid.ai.
	//
	// +optional
	Telemetry *PlatformTelemetry `json:"telemetry,omitempty"`

	// Notifications configures an optional signed outbound HTTP webhook for
	// lifecycle events such as member.invited. Unset, outbound invite
	// notifications are disabled and the portal offers copy-link handoff only.
	//
	// +optional
	Notifications *PlatformNotifications `json:"notifications,omitempty"`
}

// PlatformNotifications configures the hub's signed outbound notification webhook.
type PlatformNotifications struct {
	// WebhookURL is the HTTP(S) endpoint receiving signed event envelopes.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^/?#@\s]+(/[^\s#]*)?$`
	WebhookURL string `json:"webhookURL"`

	// SecretRef names the Secret and key, in the same namespace, holding the
	// HMAC signing secret for X-Railgrid-Signature.
	//
	// +kubebuilder:validation:Required
	SecretRef SecretKeyReference `json:"secretRef"`
}

// PlatformTelemetry configures the hub's product telemetry and instance report.
//
// +kubebuilder:validation:XValidation:rule="(has(self.url) && size(self.url) > 0) == (has(self.websiteID) && size(self.websiteID) > 0)",message="url and websiteID must be set together"
type PlatformTelemetry struct {
	// Enabled turns product telemetry and instance reporting on or off. Unset,
	// telemetry is enabled (--telemetry=true).
	//
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// InstanceReport turns the anonymous daily instance report on or off on
	// tagged releases. Unset, it is enabled (--telemetry-instance-report=true).
	//
	// +optional
	InstanceReport *bool `json:"instanceReport,omitempty"`

	// URL is the base URL of your own Umami backend for console usage events.
	// Must be set together with WebsiteID.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^/?#@\s]+$`
	URL string `json:"url,omitempty"`

	// WebsiteID is the website ID in your own Umami backend. Must be set
	// together with URL.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[^\s]+$`
	WebsiteID string `json:"websiteID,omitempty"`
}

// PlatformStatus is what the operator observed and resolved. Each part below
// conditions has one writer: the sub-reconciler named on it.
type PlatformStatus struct {
	// ObservedGeneration is the generation the conditions describe.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Version is the release the platform last became Ready at.
	//
	// +optional
	Version string `json:"version,omitempty"`

	// Conditions are IdentityReady, KCPReady, DatabaseReady, HubReady and
	// their aggregate, Ready.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// Identity is the issuer in use, whichever mode spec.identity is in.
	// Written by the identity sub-reconciler.
	//
	// +optional
	Identity *PlatformIdentityStatus `json:"identity,omitempty"`

	// KCP is how kcp is reached, whichever mode spec.kcp is in. Written by
	// the kcp sub-reconciler.
	//
	// +optional
	KCP *PlatformKCPStatus `json:"kcp,omitempty"`

	// Database is the Postgres in use, whichever mode spec.database is in.
	// Written by the database sub-reconciler.
	//
	// +optional
	Database *PlatformDatabaseStatus `json:"database,omitempty"`

	// Services are the Services an administrator routes to when
	// spec.gateway.manageRoutes is false. Each entry is written by the
	// sub-reconciler that creates the Service.
	//
	// +optional
	Services *PlatformServicesStatus `json:"services,omitempty"`

	// Metering is the metering installation, written by the metering
	// sub-reconciler. Unset without spec.metering.
	//
	// +optional
	Metering *PlatformMeteringStatus `json:"metering,omitempty"`
}

// PlatformMeteringStatus is where metering is.
type PlatformMeteringStatus struct {
	// WorkspacePath is the path of metering's kcp workspace: where the
	// Plans and MeteringConfigs go.
	//
	// +optional
	WorkspacePath string `json:"workspacePath,omitempty"`

	// KubeconfigSecretRef holds the kubeconfig metering runs with: an
	// administrator of that workspace and nothing else. What an
	// administrator applies into the workspace goes through it.
	//
	// +optional
	KubeconfigSecretRef *SecretKeyReference `json:"kubeconfigSecretRef,omitempty"`
}

// PlatformIdentityStatus is the resolved issuer.
type PlatformIdentityStatus struct {
	// IssuerURL is the issuer, as it appears in the tokens' iss claim.
	//
	// +optional
	IssuerURL string `json:"issuerURL,omitempty"`

	// ClientID is the client the platform signs users in as.
	//
	// +optional
	ClientID string `json:"clientID,omitempty"`

	// CASecretRef holds the PEM CA bundle the issuer's certificate is
	// verified against: spec.identity.oidc.caSecretRef with an external
	// issuer, spec.gateway.caSecretRef with the managed Dex, which is
	// served through the Gateway. Unset, the system roots are used.
	//
	// +optional
	CASecretRef *SecretKeyReference `json:"caSecretRef,omitempty"`

	// BrowserAuthURL is the authorization endpoint browsers are redirected
	// to when it differs from the issuer's own.
	//
	// +optional
	BrowserAuthURL string `json:"browserAuthURL,omitempty"`

	// LinkVerifiedEmailIssuers are the issuers whose identities the hub
	// links onto the existing user with the same verified email: the
	// spec's, of whichever mode spec.identity is in.
	//
	// +optional
	// +listType=set
	LinkVerifiedEmailIssuers []string `json:"linkVerifiedEmailIssuers,omitempty"`

	// LocalUserEmail is the email of the managed Dex's local user. It is
	// set only while that user can sign in: with the managed Dex and no
	// connector configured.
	//
	// +optional
	LocalUserEmail string `json:"localUserEmail,omitempty"`
}

// PlatformKCPStatus is how kcp is reached.
type PlatformKCPStatus struct {
	// AdminKubeconfigSecretRef holds an admin kubeconfig whose server is
	// InternalURL. With embedded kcp the Secret exists only once the hub
	// has started; the Platform's Ready condition covers that.
	//
	// +optional
	AdminKubeconfigSecretRef *SecretKeyReference `json:"adminKubeconfigSecretRef,omitempty"`

	// InternalURL is kcp's address for pods of the cluster.
	//
	// +optional
	InternalURL string `json:"internalURL,omitempty"`

	// ExternalURL is kcp's public address: spec.apiURL.
	//
	// +optional
	ExternalURL string `json:"externalURL,omitempty"`
}

// PlatformDatabaseStatus is the Postgres in use.
type PlatformDatabaseStatus struct {
	// AdminSecretRef holds a postgres:// URL of a role that may create
	// databases and roles.
	//
	// +optional
	AdminSecretRef *SecretKeyReference `json:"adminSecretRef,omitempty"`
}

// PlatformServicesStatus names the Services that serve the platform.
type PlatformServicesStatus struct {
	// FrontProxy is kcp's entry point: what spec.apiURL routes to. Written
	// by the kcp sub-reconciler; with embedded kcp it is the hub's Service,
	// on kcp's port.
	//
	// +optional
	FrontProxy *ServiceReference `json:"frontProxy,omitempty"`

	// Console is the hub's web listener: what spec.externalURL routes to.
	// Written by the hub sub-reconciler.
	//
	// +optional
	Console *ServiceReference `json:"console,omitempty"`

	// Hub is the hub's virtual workspace listener, a backend of kcp and
	// nothing else's. Written by the hub sub-reconciler.
	//
	// +optional
	Hub *ServiceReference `json:"hub,omitempty"`

	// Dex is the managed Dex. Written by the identity sub-reconciler; unset
	// with an external issuer.
	//
	// +optional
	Dex *ServiceReference `json:"dex,omitempty"`
}

// ServiceReference names a port of a Service in the Platform's namespace.
type ServiceReference struct {
	// Name is the Service's name.
	Name string `json:"name"`

	// Port is the Service port.
	Port int32 `json:"port"`
}
