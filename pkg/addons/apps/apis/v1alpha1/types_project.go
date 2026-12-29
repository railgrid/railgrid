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
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	// ProjectFinalizer guards the teardown a deleted Project owns: the
	// infrastructure Instances it provisioned, the claim (or the object) of
	// its code Repository, its working copy, its stored rows and its
	// assistant conversations (controllers/project/teardown.go). Every
	// Project carries it, whoever created it.
	ProjectFinalizer = "apps.ai.railgrid.ai/teardown"

	// ProjectDeleteRepositoryAnnotation opts a project's deletion into also
	// deleting the code Repository the add-on created for it. Deleting a
	// project never destroys the user's code by default: git is the durable
	// copy and outlives the project, so the default is to release the
	// project's claim and leave the repository importable again.
	//
	// It is an annotation and not a spec field because it is a decision about
	// one deletion, not desired state of a living project: whoever deletes the
	// Project stamps it in the same breath, and the finalizer reads it. A
	// value other than "true" means release. An adopted repository is never
	// deleted, whatever it says: the project only borrowed it.
	ProjectDeleteRepositoryAnnotation = "apps.ai.railgrid.ai/delete-repository"

	// ProjectSyncRequestAnnotation asks the development reconciler to sync
	// the working copy into the sandbox now, even when it runs the current
	// revision: sync-development writes a new token, and the reconciler
	// answers in status.development.observedSyncRequest.
	ProjectSyncRequestAnnotation = "apps.ai.railgrid.ai/sync-requested"

	// ProjectPhaseReady marks a Project the reconciler has observed.
	ProjectPhaseReady = "Ready"

	// The conditions of a Project (status.conditions). Ready is the
	// conjunction of the others: a project whose assistant can take a turn.
	ProjectConditionReady            = "Ready"
	ProjectConditionIdentityReady    = "IdentityReady"
	ProjectConditionModelAssigned    = "ModelAssigned"
	ProjectConditionPermissionsReady = "PermissionsReady"

	// The conditions the Project reconciler reports about what a project
	// was created with. They are not part of Ready: a project whose source
	// is still being laid down can take a turn.
	//
	// RepositoryClaimed says whether the project holds its claim on an
	// adopted (imported) Repository.
	ProjectConditionRepositoryClaimed = "RepositoryClaimed"
	// SourceSeeded says whether the working copy holds what the project was
	// created with: the Template's scaffold, or the imported Repository's
	// tree (status.seed).
	ProjectConditionSourceSeeded = "SourceSeeded"
	// DevelopmentSynced says whether the development sandbox runs the
	// working copy's current source revision (status.development).
	ProjectConditionDevelopmentSynced = "DevelopmentSynced"
)

// Project is one Railgrid application: the template its development
// sandbox runs, the repository its source is in, the environments it runs
// in, and the identity it acts as.
//
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=projects,singular=project,scope=Cluster,shortName=proj,categories=railgrid
// +kubebuilder:printcolumn:name="DisplayName",type=string,JSONPath=".spec.displayName"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Model",type=string,JSONPath=".status.model"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Updated",type=date,JSONPath=".status.updatedAt"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
type Project struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ProjectSpec   `json:"spec,omitempty"`
	Status ProjectStatus `json:"status,omitempty"`
}

// ServiceAccount is the project's workload identity, as its status records
// it (sdk/workloadidentity).
func (p *Project) ServiceAccount() (namespace, name string) {
	if p.Status.ServiceAccount == nil {
		return "", ""
	}
	return p.Status.ServiceAccount.Namespace, p.Status.ServiceAccount.Name
}

// SetServiceAccount records the project's workload identity on its status.
func (p *Project) SetServiceAccount(namespace, name string) {
	p.Status.ServiceAccount = &ServiceAccountReference{Namespace: namespace, Name: name}
}

// ProjectSpec is what the project's people ask for.
//
// +kubebuilder:validation:XValidation:rule="!has(self.published) || (!has(self.template) && !has(self.repository))",message="spec.published cannot be combined with spec.template or spec.repository"
type ProjectSpec struct {
	// DisplayName is the human-readable project title.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName"`

	// Description is a short project summary.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Description string `json:"description,omitempty"`

	// Model names the ai.railgrid.ai Model the project's assistant runs on
	// when a session picks none. Empty lets the add-on choose: the Studio's
	// defaultModel, else the workspace's default Model, else the oldest
	// Ready one (status.model).
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Model string `json:"model,omitempty"`

	// Repository is the code Repository the project's source is in.
	// +optional
	Repository *ProjectRepositoryBinding `json:"repository,omitempty"`

	// Template names the infrastructure Template whose Instance is the
	// project's development sandbox. Empty means the project has no
	// development environment yet: one has to be chosen before sync, preview
	// or logs work.
	// +optional
	Template *ProjectTemplateSpec `json:"template,omitempty"`

	// Published configures a lightweight, image-backed production deployment
	// decoupled from a development sandbox (spec.template) and code
	// repository (spec.repository). When set, production runs the declared
	// container image(s) directly on the named infrastructure Template
	// without provisioning a development Instance or code Repository.
	// +optional
	Published *ProjectPublishedSpec `json:"published,omitempty"`

	// Memory is durable context the assistant considers for this project.
	// +optional
	Memory ProjectMemory `json:"memory,omitempty"`

	// Sharing is who may reach the project's preview and its published app.
	// An empty policy is private.
	// +optional
	Sharing ProjectSharingSpec `json:"sharing,omitempty"`

	// Authentication turns on Railgrid sign-in inside the application. It is
	// independent of sharing and never grants membership of anything.
	// +optional
	Authentication ProjectAuthenticationSpec `json:"authentication,omitempty"`

	// Environments are where the project runs, each backed by Instances of
	// other add-ons (bindings). The add-on converges the Instances; the
	// add-on that serves them runs them.
	// +optional
	Environments []ProjectEnvironmentSpec `json:"environments,omitempty"`

	// Embed holds the validated railgrid-embed.json widget manifest captured
	// when the project was last promoted to production.
	// +optional
	Embed *ProjectEmbedSpec `json:"embed,omitempty"`
}

// ProjectEmbedSpec is the validated railgrid-embed.json manifest captured on
// production promotion.
type ProjectEmbedSpec struct {
	// Version is the manifest schema version (1).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1
	Version int32 `json:"version"`

	// ManifestDigest is the canonical SHA-256 digest of the manifest.
	// +kubebuilder:validation:MinLength=71
	// +kubebuilder:validation:MaxLength=71
	// +kubebuilder:validation:Pattern=`^sha256:[a-f0-9]{64}$`
	ManifestDigest string `json:"manifestDigest"`

	// Widgets are the embeddable widget routes declared by the project.
	// +optional
	// +kubebuilder:validation:MaxItems=24
	Widgets []ProjectEmbedWidgetSpec `json:"widgets,omitempty"`
}

// ProjectEmbedWidgetSpec describes one declared embeddable widget route.
type ProjectEmbedWidgetSpec struct {
	// ID is the unique widget identifier within the project manifest.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	ID string `json:"id"`

	// Title is the human-readable widget title shown in insert pickers.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=80
	Title string `json:"title"`

	// Description summarizes what the widget displays or computes.
	// +optional
	// +kubebuilder:validation:MaxLength=240
	Description string `json:"description,omitempty"`

	// Route is the relative /-prefixed route path within the production app.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	Route string `json:"route"`

	// DefaultHeight is either "auto" or a pixel height string in [160, 1200].
	// +optional
	// +kubebuilder:validation:MaxLength=16
	DefaultHeight string `json:"defaultHeight,omitempty"`

	// Props describes the widget's optional typed configuration schema.
	// +optional
	Props *ProjectEmbedPropsSchema `json:"props,omitempty"`
}

// ProjectEmbedPropsSchema is a bounded object schema for widget configuration.
type ProjectEmbedPropsSchema struct {
	// Type is always "object".
	// +kubebuilder:validation:Enum=object
	Type string `json:"type"`

	// AdditionalProperties defaults to false when omitted.
	// +optional
	AdditionalProperties *bool `json:"additionalProperties,omitempty"`

	// Properties lists the declared scalar configuration fields (max 16).
	// +optional
	// +kubebuilder:validation:MaxProperties=16
	Properties map[string]ProjectEmbedPropSchema `json:"properties,omitempty"`
}

// ProjectEmbedPropSchema describes one scalar widget configuration property.
type ProjectEmbedPropSchema struct {
	// Type is one of string, number, integer, or boolean.
	// +kubebuilder:validation:Enum=string;number;integer;boolean
	Type string `json:"type"`

	// +optional
	// +kubebuilder:validation:MaxLength=80
	Title string `json:"title,omitempty"`

	// +optional
	// +kubebuilder:validation:MaxLength=240
	Description string `json:"description,omitempty"`

	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Default *apiextensionsv1.JSON `json:"default,omitempty"`

	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:pruning:PreserveUnknownFields
	Enum []apiextensionsv1.JSON `json:"enum,omitempty"`

	// +optional
	Minimum *string `json:"minimum,omitempty"`

	// +optional
	Maximum *string `json:"maximum,omitempty"`

	// +optional
	// +kubebuilder:validation:Minimum=0
	MinLength *int32 `json:"minLength,omitempty"`

	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxLength *int32 `json:"maxLength,omitempty"`
}

// ProjectAuthenticationSpec is an opt-in capability of the templates that
// support it.
type ProjectAuthenticationSpec struct {
	// Enabled configures Railgrid sign-in in development and production.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
}

// ProjectSharingMode is who may reach a channel.
type ProjectSharingMode string

const (
	ProjectSharingModePrivate ProjectSharingMode = "private"
	ProjectSharingModeShared  ProjectSharingMode = "shared"
	ProjectSharingModePublic  ProjectSharingMode = "public"
)

// ProjectSharingSpec is the sharing policy of each channel.
type ProjectSharingSpec struct {
	// Preview is who may reach the development preview. Private needs a
	// sign-in and access to the workspace; public is anyone with the URL.
	// +optional
	Preview ProjectPreviewSharingPolicy `json:"preview,omitempty"`

	// Publishing is who may reach the published app.
	// +optional
	Publishing ProjectSharingPolicy `json:"publishing,omitempty"`
}

// ProjectPreviewSharingPolicy is the preview's policy.
type ProjectPreviewSharingPolicy struct {
	// Mode is the preview's visibility. Empty means private.
	// +optional
	// +kubebuilder:validation:Enum=private;public
	Mode ProjectSharingMode `json:"mode,omitempty"`
}

// ProjectSharingPolicy is a channel's policy.
type ProjectSharingPolicy struct {
	// Mode is the channel's visibility. Empty means private.
	// +optional
	// +kubebuilder:validation:Enum=private;shared;public
	Mode ProjectSharingMode `json:"mode,omitempty"`
}

// ProjectTemplateSpec names the infrastructure Template of the project's
// development sandbox. Everything else (its inputs, the components file sync
// routes by) is read from the Template itself, so a Template update applies
// without a Project write.
type ProjectTemplateSpec struct {
	// Name is the Template's name in the catalog ("application", say).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// ProjectPublishedSpec describes a pre-built container-image deployment that
// runs directly in production without a development sandbox or code
// repository (for example, installing an organization add-on published to
// GHCR without consuming development instance or repository quota).
//
// +kubebuilder:validation:XValidation:rule="(has(self.image) && size(self.image) > 0) || (has(self.images) && size(self.images) > 0)",message="at least one of spec.published.image or spec.published.images is required"
type ProjectPublishedSpec struct {
	// Template names the infrastructure Template whose production Instance
	// runs the published image(s) (for example, "addon", "addon-database", or
	// "addon-backend").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Template string `json:"template"`

	// Image is the container image reference (digest or tag, for example
	// "ghcr.io/org/my-addon/addon@sha256:..." or
	// "ghcr.io/org/my-addon/addon:v1.0.0") for single-image templates.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Image string `json:"image,omitempty"`

	// Images maps a Template's image input name (for example "image",
	// "apiImage", or "webImage") to its container image reference. When both
	// Image and Images are set, Images takes precedence for any key it names.
	// +optional
	// +kubebuilder:validation:MaxProperties=16
	Images map[string]string `json:"images,omitempty"`

	// ConnectionRef optionally names a validated code Connection used only to
	// mint a registry pull credential for private images during promotion,
	// without creating or claiming a code Repository.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ConnectionRef string `json:"connectionRef,omitempty"`

	// AddonRequest optionally names the production AddonRequest in this
	// workspace to wire into the production Instance's server kubeconfig.
	// Promotion (projects/promote, gated to workspace admins) creates or
	// adopts this request and records approval in status.productionAddon; the
	// reconciler only wires the kubeconfig once status.productionAddon names
	// the same request.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	AddonRequest string `json:"addonRequest,omitempty"`
}

// ProjectRepositoryBinding names the code Repository behind a Project.
type ProjectRepositoryBinding struct {
	// RepositoryRef names the Repository in the same workspace.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	RepositoryRef string `json:"repositoryRef"`

	// Name is the repository's name on the git host.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name,omitempty"`

	// ConnectionRef names the code Connection the Repository is created with.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ConnectionRef string `json:"connectionRef,omitempty"`

	// Adopted marks a binding to a Repository that existed before the
	// project (an import). The reconciler creates the Repository only for a
	// binding that is not adopted, and never deletes an adopted one.
	// +optional
	Adopted bool `json:"adopted,omitempty"`

	// SubPath optionally scopes the project to a subdirectory inside a
	// monorepo (for example, "addons/billing" or "apps/web"). Must be a
	// clean, relative slash-separated path without leading/trailing slashes,
	// backslashes, or "."/".." segments. Empty targets the repository root.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:XValidation:rule="self == '' || (!self.startsWith('/') && !self.endsWith('/') && !self.contains('\\\\') && !self.contains('//') && !self.split('/').exists(s, s == '' || s == '.' || s == '..'))",message="subPath must be a clean relative path without leading/trailing slashes, backslashes, or '.'/'..' segments"
	SubPath string `json:"subPath,omitempty"`
}

// ProjectMemory is the project's memory document.
type ProjectMemory struct {
	// +optional
	Goals []string `json:"goals"`
	// +optional
	Requirements []string `json:"requirements"`
	// +optional
	Constraints []string `json:"constraints"`
}

// ProjectEnvironmentMode is how an environment gets its code.
type ProjectEnvironmentMode string

const (
	// ProjectEnvironmentModeArtifact runs a built image (production).
	ProjectEnvironmentModeArtifact ProjectEnvironmentMode = "artifact"
	// ProjectEnvironmentModeLive runs the working copy (development).
	ProjectEnvironmentModeLive ProjectEnvironmentMode = "live"
)

// ProjectPromotion is how changes reach an environment.
type ProjectPromotion string

const (
	ProjectPromotionManual ProjectPromotion = "manual"
	ProjectPromotionAuto   ProjectPromotion = "auto"
)

// ProjectBindingKind says whether the project owns what a binding names.
type ProjectBindingKind string

const (
	// ProjectBindingKindProviderResource is an object the project owns: the
	// reconciler creates it, converges it and deletes it with the project.
	ProjectBindingKindProviderResource ProjectBindingKind = "providerResource"
	// ProjectBindingKindProviderReference is an object that already exists
	// in the workspace. The project may read it and call the actions it
	// declares, and never creates, changes or deletes it.
	ProjectBindingKindProviderReference ProjectBindingKind = "providerReference"
)

// ProjectProviderActionSpec is one versioned action of another add-on a
// generated application may call through the project. The declaration is an
// allow-list: an action not declared, of another version, or revoked is
// refused before anything is called.
type ProjectProviderActionSpec struct {
	// Name is the action's name (query_table, say).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Version is the action's contract version (v1, say).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	Version string `json:"version"`

	// SchemaDigest is the exact action schema the person granting it
	// reviewed. A grant without one is never accepted.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=71
	// +kubebuilder:validation:MaxLength=71
	// +kubebuilder:validation:Pattern=`^sha256:[a-f0-9]{64}$`
	SchemaDigest string `json:"schemaDigest"`

	// GrantedBy is who granted it, as the server recorded them.
	// +optional
	GrantedBy string `json:"grantedBy,omitempty"`

	// GrantedAt is when the server recorded the grant.
	// +optional
	GrantedAt *metav1.Time `json:"grantedAt,omitempty"`

	// Revoked closes the action and keeps its history.
	// +optional
	Revoked bool `json:"revoked,omitempty"`

	// RevokedBy is who revoked it, as the server recorded them.
	// +optional
	RevokedBy string `json:"revokedBy,omitempty"`

	// RevokedAt is when the server recorded the revocation.
	// +optional
	RevokedAt *metav1.Time `json:"revokedAt,omitempty"`
}

// ProjectEnvironmentSpec is one place the project runs.
type ProjectEnvironmentSpec struct {
	// Name identifies the environment (development, production).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Mode is how the environment gets its code. Empty means artifact.
	// +optional
	Mode ProjectEnvironmentMode `json:"mode,omitempty"`

	// AutoDeploy deploys an artifact environment on every build.
	// +optional
	AutoDeploy bool `json:"autoDeploy,omitempty"`

	// Promotion is how changes move into this environment.
	// +optional
	Promotion ProjectPromotion `json:"promotion,omitempty"`

	// Bindings are what the environment runs on.
	// +optional
	Bindings []ProjectProviderBindingSpec `json:"bindings,omitempty"`
}

// ProjectProviderBindingSpec is one object of another add-on an environment
// runs on or uses.
type ProjectProviderBindingSpec struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Provider names the add-on that serves the object.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Provider string `json:"provider"`

	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=providerResource;providerReference
	Kind ProjectBindingKind `json:"kind"`

	// ResourceRef is the object: its kind, recorded in full when the binding
	// is written, so the reconciler needs nothing else to address it.
	// +optional
	ResourceRef *ProjectProviderResourceReference `json:"resourceRef,omitempty"`

	// Template optionally names the infrastructure Template for this binding's
	// Instance independently of spec.template (for example, a production
	// Instance on a published-image Project with no development sandbox).
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Template string `json:"template,omitempty"`

	// Values are the object's inputs, opaque to this add-on.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Values runtime.RawExtension `json:"values,omitempty"`

	// AllowedActions are the actions of a providerReference the project may
	// call (ProjectProviderActionSpec).
	// +optional
	AllowedActions []ProjectProviderActionSpec `json:"allowedActions,omitempty"`

	// ImagePullSecretRef names the add-on's own Secret in this workspace
	// holding the registry credential the bound Instance pulls its image
	// with. Promotion writes it. The reconciler hands its contents to
	// infrastructure's image-pull-credential verb, which stores its own copy,
	// and names that copy on the Instance: each add-on's Secret claim reaches
	// only the Secrets labelled for it.
	//
	// Unset, the Instance pulls from a public registry.
	// +optional
	ImagePullSecretRef *LocalSecretReference `json:"imagePullSecretRef,omitempty"`
}

// LocalSecretReference names a Secret in the project's own workspace.
type LocalSecretReference struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// ProjectProviderResourceReference addresses an object of another add-on.
type ProjectProviderResourceReference struct {
	Name       string `json:"name,omitempty"`
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Resource   string `json:"resource,omitempty"`
}

// ServiceAccountReference names a ServiceAccount.
type ServiceAccountReference struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// ProjectStatus is what the add-on observed.
type ProjectStatus struct {
	// Phase is Ready once the reconciler has observed the project.
	// +optional
	Phase string `json:"phase,omitempty"`

	// Model is the Model the project's assistant runs on when a session
	// picks none: spec.model, else the one the add-on chose. Empty while
	// the workspace has no usable Model (ModelAssigned says so).
	// +optional
	Model string `json:"model,omitempty"`

	// Conditions say whether the project's assistant can take a turn:
	// IdentityReady, ModelAssigned, PermissionsReady and their conjunction,
	// Ready.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// UpdatedAt is when the reconciler last saw the spec change, whoever
	// changed it. The project list is ordered by it.
	// +optional
	UpdatedAt *metav1.Time `json:"updatedAt,omitempty"`

	// ObservedGeneration is the generation UpdatedAt was stamped for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// ServiceAccount is the project's workload identity: a ServiceAccount in
	// this workspace, owned by the Project. The add-on grants it `use` on the
	// Models the project runs on (PermissionsReady); anything else is RBAC
	// the workspace's people grant it.
	// +optional
	ServiceAccount *ServiceAccountReference `json:"serviceAccount,omitempty"`

	// Environments is the observed state of each environment's bindings.
	// +optional
	Environments []ProjectEnvironmentStatus `json:"environments,omitempty"`

	// Workspace is the ledger of the project's working copy: its monotonic
	// source revision, the paths that differ from the last commit, the
	// RepositoryCommit in flight and the receipt that settles it. It is the
	// add-on's own state about a project it owns, so it is here rather than
	// on the code add-on's objects.
	// +optional
	Workspace *ProjectWorkspaceStatus `json:"workspace,omitempty"`

	// Seed is what the reconciler laid into the working copy the project was
	// created with: a Template's scaffold, or an imported Repository's tree.
	// +optional
	Seed *ProjectSeedStatus `json:"seed,omitempty"`

	// Development is the development sandbox's sync of the working copy, as
	// its reconciler last left it.
	// +optional
	Development *ProjectDevelopmentStatus `json:"development,omitempty"`

	// Build is the CI run of the project's current commit, as the code
	// add-on last reported it. It explains missing images; the images
	// decide whether a release is built.
	// +optional
	Build *ProjectBuildStatus `json:"build,omitempty"`

	// Thumbnail is set while the picture of the preview's revision cannot be
	// taken: the thumbnail reconciler retries a few times, backing off, and
	// then waits for the next revision.
	// +optional
	Thumbnail *ProjectThumbnailStatus `json:"thumbnail,omitempty"`

	// ProductionAddon is the production add-on of a project of an add-on
	// Template: the AddonRequest its first promotion asked for, as the
	// person who promoted, and how far the promotion got wiring it to the
	// production Instance. Later promotions reuse it. The project does not
	// own it: deleting the project leaves the add-on, which other workspaces
	// may have bound.
	// +optional
	ProductionAddon *ProjectProductionAddonStatus `json:"productionAddon,omitempty"`
}

// The conditions of a project's production add-on
// (ProjectProductionAddonStatus), in the order a promotion passes them.
const (
	// ProductionAddonRequested says whether the AddonRequest is there and
	// the hub took it up.
	ProductionAddonRequested = "Requested"
	// ProductionAddonKubeconfigReady says whether the hub has written the
	// add-on server's kubeconfig into this workspace.
	ProductionAddonKubeconfigReady = "KubeconfigReady"
	// ProductionAddonInstanceConfigured says whether the production Instance
	// was given that kubeconfig: until then the reconciler leaves it alone,
	// because an add-on Template refuses production without one.
	ProductionAddonInstanceConfigured = "InstanceConfigured"
)

// ProjectProductionAddonStatus is the project's production add-on, as the
// reconciler last read its AddonRequest.
type ProjectProductionAddonStatus struct {
	// Request is the AddonRequest in this workspace.
	// +kubebuilder:validation:MaxLength=63
	Request string `json:"request"`

	// RequestUID is the incarnation of the AddonRequest the promotion made or
	// adopted.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	RequestUID string `json:"requestUID,omitempty"`

	// DisplayName is the add-on's name in the organization's catalog.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// Author is the username of the person whose promotion asked for it: an
	// author of the add-on, for whom its pages always load.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Author string `json:"author,omitempty"`

	// Addon is the add-on's name, which the hub chose.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Addon string `json:"addon,omitempty"`

	// Phase is the AddonRequest's: Provisioning, Ready or Failed.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Phase string `json:"phase,omitempty"`

	// Message is the AddonRequest's.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message,omitempty"`

	// KubeconfigSecret is the Secret, in this workspace, holding the add-on
	// server's kubeconfig, once the hub has written it.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	KubeconfigSecret string `json:"kubeconfigSecret,omitempty"`

	// PromotedImages records the container image reference(s) approved by
	// the last workspace-admin promotion (projects/promote) for a
	// published-image add-on Project, keyed by Template image input name.
	// The reconciler refuses to roll out a published add-on production
	// Instance whose desired images differ from PromotedImages.
	// +optional
	// +kubebuilder:validation:MaxProperties=16
	PromotedImages map[string]string `json:"promotedImages,omitempty"`

	// Conditions are Requested, KubeconfigReady and InstanceConfigured.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ProjectThumbnailStatus is a thumbnail capture that failed.
type ProjectThumbnailStatus struct {
	// FailedRevision is the preview revision whose picture failed.
	// +optional
	// +kubebuilder:validation:Minimum=0
	FailedRevision int64 `json:"failedRevision,omitempty"`

	// Attempts is how many captures of it failed.
	// +optional
	// +kubebuilder:validation:Minimum=0
	Attempts int32 `json:"attempts,omitempty"`

	// LastError says why the last one failed.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	LastError string `json:"lastError,omitempty"`

	// LastAttemptAt is when it was last tried.
	// +optional
	LastAttemptAt *metav1.Time `json:"lastAttemptAt,omitempty"`
}

// ProjectSeedStatus records what was seeded, so a seed runs once per
// Template and per imported Repository.
type ProjectSeedStatus struct {
	// Template is the Template whose scaffold (or, for an import, build
	// workflow) was seeded, or found not to be needed.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Template string `json:"template,omitempty"`

	// RepositoryUID is the incarnation of the adopted Repository whose tree
	// was imported.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	RepositoryUID string `json:"repositoryUID,omitempty"`

	// CommitSHA is the commit the import loaded.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	CommitSHA string `json:"commitSHA,omitempty"`

	// Importing is an import under way, recorded before the tree is written:
	// a pass that finds the working copy written and this set knows the
	// import landed, though its own record of it did not.
	// +optional
	Importing *ProjectSeedImport `json:"importing,omitempty"`
}

// ProjectSeedImport is the import of one Repository incarnation at one
// commit.
type ProjectSeedImport struct {
	// +kubebuilder:validation:MaxLength=128
	RepositoryUID string `json:"repositoryUID"`
	// +optional
	// +kubebuilder:validation:MaxLength=64
	CommitSHA string `json:"commitSHA,omitempty"`
}

// ProjectDevelopmentStatus is the development sync's own record.
type ProjectDevelopmentStatus struct {
	// Instance is the development Instance synced, by name.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Instance string `json:"instance,omitempty"`

	// InstanceUID is its incarnation: a replaced sandbox is synced again.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	InstanceUID string `json:"instanceUID,omitempty"`

	// SyncedRevision is the working copy's source revision every
	// development component was last synced to.
	// +optional
	// +kubebuilder:validation:Minimum=0
	SyncedRevision int64 `json:"syncedRevision,omitempty"`

	// Components are the per-component offsets between the working copy's
	// revision and the one its development agent numbers: an agent also
	// stamps revisions on syncs from elsewhere. They only grow.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Components []ProjectDevelopmentComponentStatus `json:"components,omitempty"`

	// LastSyncError is why the last sync of the current revision failed;
	// empty once one succeeded.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	LastSyncError string `json:"lastSyncError,omitempty"`

	// LastSyncTime is when a sync last ended, either way.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// RefusedRevision is a revision the sandbox refused for what was sent:
	// it is not sent again until the working copy changes or a sync is asked
	// for.
	// +optional
	// +kubebuilder:validation:Minimum=0
	RefusedRevision int64 `json:"refusedRevision,omitempty"`

	// ObservedSyncRequest is the last sync request
	// (ProjectSyncRequestAnnotation) a sync was run for.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	ObservedSyncRequest string `json:"observedSyncRequest,omitempty"`
}

// ProjectDevelopmentComponentStatus is one development component's revision
// offset.
type ProjectDevelopmentComponentStatus struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// RevisionOffset is added to the working copy's revision to number a
	// sync for this component's agent.
	// +optional
	// +kubebuilder:validation:Minimum=0
	RevisionOffset int64 `json:"revisionOffset,omitempty"`
}

// ProjectBuildStatus is the CI run of one commit, mirrored from the
// RepositoryBuildStatus the reconciler keeps for it.
type ProjectBuildStatus struct {
	// CommitSHA is the commit the run was looked up for.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	CommitSHA string `json:"commitSHA,omitempty"`

	// Workflow is the workflow file the answer is of.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Workflow string `json:"workflow,omitempty"`

	// Request is the RepositoryBuildStatus in flight, empty when none is.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Request string `json:"request,omitempty"`

	// Run is the answer; nil until one arrived.
	// +optional
	Run *ProjectBuildRun `json:"run,omitempty"`

	// Error says why the run could not be read; empty when it was.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Error string `json:"error,omitempty"`

	// ObservedAt is when the answer arrived.
	// +optional
	ObservedAt *metav1.Time `json:"observedAt,omitempty"`

	// RequestedAt is when the run of this commit was first asked for: a run
	// the git host has not registered yet is asked about again until a bound
	// after it.
	// +optional
	RequestedAt *metav1.Time `json:"requestedAt,omitempty"`

	// FailedLookups counts the lookups of this commit that failed in a row,
	// which back off the next one.
	// +optional
	// +kubebuilder:validation:Minimum=0
	FailedLookups int32 `json:"failedLookups,omitempty"`
}

// ProjectBuildRun is what the git host says about a CI run.
type ProjectBuildRun struct {
	Found bool `json:"found"`
	// +optional
	RunID int64 `json:"runID,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	URL string `json:"url,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=64
	HeadSHA string `json:"headSHA,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=64
	Status string `json:"status,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=64
	Conclusion string `json:"conclusion,omitempty"`
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	Jobs []ProjectBuildRunJob `json:"jobs,omitempty"`
}

// ProjectBuildRunJob is one job of a CI run.
type ProjectBuildRunJob struct {
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=64
	Status string `json:"status,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=64
	Conclusion string `json:"conclusion,omitempty"`
	// FailureLog is the end of a failed job's log, bounded.
	// +optional
	// +kubebuilder:validation:MaxLength=16384
	FailureLog string `json:"failureLog,omitempty"`
}

// ProjectWorkspaceStatus is the ledger of one project's working copy. Every
// field is written through the status subresource under optimistic
// concurrency, so two replicas editing the same project converge instead of
// overwriting each other.
type ProjectWorkspaceStatus struct {
	// SourceRevision is the monotonic revision of the working copy, which the
	// development sandbox fences on; it never goes backwards. A working copy
	// never written has none, read as revision 1.
	// +optional
	// +kubebuilder:validation:Minimum=0
	SourceRevision int64 `json:"sourceRevision,omitempty"`

	// SourceMutationID is the source write that owns SourceRevision, so a
	// writer can resolve a lost status write without taking another writer's
	// revision for its own.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	SourceMutationID string `json:"sourceMutationID,omitempty"`

	// LastSourceChange is the session and turn that wrote this revision.
	// +optional
	LastSourceChange *ProjectSourceChange `json:"lastSourceChange,omitempty"`

	// LastPreviewCheckpoint is the source revision last synchronized to every
	// development component.
	// +optional
	LastPreviewCheckpoint *ProjectSourceChange `json:"lastPreviewCheckpoint,omitempty"`

	// SourcePathAttributions keep, for each uncommitted path, the last turn
	// that alone changed it. An entry with no session or turn is a path whose
	// author is unknown or mixed, and is never guessed.
	// +optional
	// +listType=map
	// +listMapKey=path
	// +kubebuilder:validation:MaxItems=1024
	SourcePathAttributions []ProjectSourcePathAttribution `json:"sourcePathAttributions,omitempty"`

	// UncommittedPaths are the working-copy paths that differ from the last
	// commit, sorted. A deletion also has a SourceDeletions entry. A project
	// is at most 500 files, so a whole-tree replacement is at most 1000
	// paths.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=1024
	// +kubebuilder:validation:items:MaxLength=1024
	UncommittedPaths []string `json:"uncommittedPaths,omitempty"`

	// SourceDeletions are removals from the working copy at their source
	// revision. Each stays until both the development sync and git have
	// accounted for it, or the path is written again.
	// +optional
	// +listType=map
	// +listMapKey=path
	// +kubebuilder:validation:MaxItems=1024
	SourceDeletions []ProjectSourceDeletion `json:"sourceDeletions,omitempty"`

	// PendingCommit is a RepositoryCommit the code add-on accepted and has
	// not finished. It is followed by name, never sent again.
	// +optional
	PendingCommit *ProjectPendingCommit `json:"pendingCommit,omitempty"`

	// Settlement is the cleanup a landed commit still owes the ledger,
	// recorded before the dirty set is cleared so a process that dies half
	// way finishes without committing again.
	// +optional
	Settlement *ProjectCommitSettlement `json:"settlement,omitempty"`
}

// ProjectSourceChange attributes a source revision to the turn that wrote it.
type ProjectSourceChange struct {
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ThreadID string `json:"threadID,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxLength=253
	RunID string `json:"runID,omitempty"`
	// +kubebuilder:validation:Minimum=1
	SourceRevision int64 `json:"sourceRevision"`
}

// ProjectSourceDeletion is an intentional removal from the working copy.
type ProjectSourceDeletion struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path"`
	// +kubebuilder:validation:Minimum=1
	SourceRevision int64 `json:"sourceRevision"`
}

// ProjectSourcePathAttribution is the turn that last changed one path. An
// empty ThreadID and RunID mean the path has no single assistant author.
type ProjectSourcePathAttribution struct {
	// Path is a normalized project-relative path.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path"`

	// +optional
	// +kubebuilder:validation:MaxLength=253
	ThreadID string `json:"threadID,omitempty"`

	// +optional
	// +kubebuilder:validation:MaxLength=253
	RunID string `json:"runID,omitempty"`

	// SourceRevision is the revision the path's bytes last changed at.
	// +optional
	// +kubebuilder:validation:Minimum=0
	SourceRevision int64 `json:"sourceRevision,omitempty"`
}

// ProjectPendingCommit is a RepositoryCommit in flight and the working-copy
// content it carried.
type ProjectPendingCommit struct {
	// Name is the RepositoryCommit, once the commit verb returned one.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name,omitempty"`

	// RepositoryRef is the Repository the commit targets.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	RepositoryRef string `json:"repositoryRef,omitempty"`

	// RequestID identifies the commit intent, so it is replayed safely.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	RequestID string `json:"requestID,omitempty"`

	// RepositoryUID pins the Repository's incarnation.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	RepositoryUID string `json:"repositoryUID,omitempty"`

	// BundleRef names the staged commit payload in the code add-on.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	BundleRef string `json:"bundleRef,omitempty"`

	// BundleDigest pins the staged payload's contents.
	// +optional
	// +kubebuilder:validation:MaxLength=96
	BundleDigest string `json:"bundleDigest,omitempty"`

	// ExplicitDeletionsVerified marks a bundle built from SourceDeletions.
	// +optional
	ExplicitDeletionsVerified bool `json:"explicitDeletionsVerified,omitempty"`

	// Message is the commit message, kept across retries.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	Message string `json:"message,omitempty"`

	// Branch is the commit's target branch.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	Branch string `json:"branch,omitempty"`

	// WorkspaceDigest binds Paths to the bytes they had when the commit was
	// sent: settlement clears only a path that still digests the same, so an
	// edit made after the commit left stays dirty.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	WorkspaceDigest string `json:"workspaceDigest,omitempty"`

	// Paths are the paths the commit carried, deletions included.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=1024
	// +kubebuilder:validation:items:MaxLength=1024
	Paths []string `json:"paths,omitempty"`

	// SourceRevision is the revision the commit's bytes were captured at.
	// +optional
	// +kubebuilder:validation:Minimum=0
	SourceRevision int64 `json:"sourceRevision,omitempty"`

	// Attributions group the committed paths by the turn that produced
	// them. A path in none of them has no single author.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=1024
	Attributions []ProjectCommitAttribution `json:"attributions,omitempty"`

	// RequestedAt is when the commit was asked for.
	// +optional
	RequestedAt *metav1.Time `json:"requestedAt,omitempty"`

	// BlockedReason is set while replaying the intent is refused for good,
	// or while its failed RepositoryCommit waits out a retry cooldown.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	BlockedReason string `json:"blockedReason,omitempty"`

	// BlockedMessage says why, for a person.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	BlockedMessage string `json:"blockedMessage,omitempty"`

	// BlockedAt is when the intent became blocked.
	// +optional
	BlockedAt *metav1.Time `json:"blockedAt,omitempty"`

	// RetryToken is the last retry token consumed for this intent, so a
	// stale retry annotation does not wake it again and again.
	// +optional
	// +kubebuilder:validation:MaxLength=160
	RetryToken string `json:"retryToken,omitempty"`
}

// ProjectCommitAttribution is the paths of a pending commit one turn
// produced.
type ProjectCommitAttribution struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ThreadID string `json:"threadID"`

	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	RunID string `json:"runID"`

	// +kubebuilder:validation:MaxItems=1024
	// +kubebuilder:validation:items:MaxLength=1024
	Paths []string `json:"paths"`
}

// ProjectCommitSettlement is the receipt a landed commit leaves behind.
type ProjectCommitSettlement struct {
	// WorkspaceDigest is the digest Paths must still have for the settlement
	// to apply.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	WorkspaceDigest string `json:"workspaceDigest"`

	// Paths are the committed paths to clear from the dirty set.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=1024
	// +kubebuilder:validation:items:MaxLength=1024
	Paths []string `json:"paths,omitempty"`

	// RecordedAt is when the commit was seen to have landed.
	// +optional
	RecordedAt *metav1.Time `json:"recordedAt,omitempty"`
}

// ProjectEnvironmentStatus is one environment as observed.
type ProjectEnvironmentStatus struct {
	Name     string                         `json:"name,omitempty"`
	Mode     ProjectEnvironmentMode         `json:"mode,omitempty"`
	Phase    string                         `json:"phase,omitempty"`
	Bindings []ProjectProviderBindingStatus `json:"bindings,omitempty"`
}

// ProjectProviderBindingStatus is one binding's object as observed.
type ProjectProviderBindingStatus struct {
	Name       string            `json:"name,omitempty"`
	Provider   string            `json:"provider,omitempty"`
	Phase      string            `json:"phase,omitempty"`
	URL        string            `json:"url,omitempty"`
	PreviewURL string            `json:"previewURL,omitempty"`
	Outputs    map[string]string `json:"outputs,omitempty"`
}

// ProjectList is a list of Projects.
//
// +kubebuilder:object:root=true
type ProjectList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Project `json:"items"`
}
