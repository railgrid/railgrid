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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// Template is the platform-owned catalog entry for one provisionable
// thing — a Redis cache, a Postgres database, a packaged application.
// Operators apply Templates to the provider workspace
// (root:railgrid:providers:infrastructure). The Template controller
// reacts by:
//
//  1. Materializing the per-template CRD declared in spec.instanceCRD
//     (e.g. redis.infrastructure.railgrid.ai) into the cluster's
//     CRD set, with OpenAPI validation derived from spec.schema.
//  2. Adding that CRD to APIExport.spec.schemas so tenants who
//     APIBind to the infrastructure provider can see and create
//     instances.
//  3. Calling Backend.SetupTemplate on the backend named in
//     spec.backend. The backend does whatever backend-specific
//     bookkeeping it needs (the kro backend authors an RGD; future
//     terraform / cloud backends stage modules / validate credentials).
//
// Tenants discover Templates read-only via a CachedResource (PR B);
// instances are CRs of the per-template CRD (PR C). The Template CR
// itself is never tenant-facing as authorable input — it's the
// platform's source of truth.
//
// +crd
// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid,shortName=tmpl
// +kubebuilder:printcolumn:name="Display",type=string,JSONPath=`.spec.displayName`
// +kubebuilder:printcolumn:name="Backend",type=string,JSONPath=`.spec.backend`
// +kubebuilder:printcolumn:name="Kind",type=string,JSONPath=`.spec.instanceCRD.kind`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Template struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   TemplateSpec   `json:"spec"`
	Status TemplateStatus `json:"status,omitempty"`
}

// TemplateList is the standard k8s list wrapper.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type TemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Template `json:"items"`
}

// TemplateSpec is the desired state.
type TemplateSpec struct {
	// DisplayName is the human-readable name surfaced in the portal
	// catalog. Empty falls back to metadata.name.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// Description is one to three sentences shown beneath the
	// display name in catalog cards.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Description string `json:"description,omitempty"`

	// Category groups templates in the catalog (e.g. "Databases",
	// "Workloads", "Storage"). Empty puts the template under an
	// "Other" bucket.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	Category string `json:"category,omitempty"`

	// Version pins the Template definition's revision. Required by
	// the per-template CRD's served version selection and by
	// instance-create-time consistency checks.
	// +required
	// +kubebuilder:validation:Pattern=`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`
	// +kubebuilder:validation:MaxLength=64
	Version string `json:"version"`

	// RailgridAuth declares that this Template implements the versioned
	// Railgrid Auth integration contract. The controller validates the
	// declaration against the development component, values schema, and
	// backend graph before publishing the corresponding status capability.
	// This declaration describes integration wiring; application authorization
	// remains the application's responsibility.
	// +optional
	RailgridAuth *TemplateRailgridAuth `json:"railgridAuth,omitempty"`

	// IconURL is an optional asset URL the portal shows on catalog
	// cards. Falls back to a generic icon when empty.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	IconURL string `json:"iconURL,omitempty"`

	// Exposure declares whether instances of this template are reachable from
	// outside the platform. It is a statement ABOUT the resource graph, not a
	// switch that changes it — the graph still has to carry (or not carry) the
	// HTTPRoute. Declaring it lets every caller stop guessing: the portal and
	// the MCP tools can say "this has no URL" instead of surfacing an empty
	// status field, and an agent stops polling status.url forever for an
	// instance that will never have one.
	//
	// The API server defaults it to "internal", which is the safe reading: a
	// template that never said it publishes anything is assumed not to. Because
	// the default is stamped at admission, readers see a concrete value and
	// never need to interpret an empty field.
	// +optional
	// +kubebuilder:default=internal
	// +kubebuilder:validation:Enum=internal;optional;public
	Exposure TemplateExposure `json:"exposure,omitempty"`

	// Provides declares, in closed vocabularies, what an Instance of this
	// Template (and a project built on it) has: where it keeps its data, what
	// runs, and what a person opens. Like Exposure it is a statement about
	// the resource graph, not a switch: the graph still has to carry what it
	// says, which ValidateProvides checks against the schema and the seed
	// Templates' tests check against their graphs. Catalog readers (App
	// Studio's planner, the New-project catalog) read it instead of guessing
	// from inputs or prose. Every value is an enum, so what it shows a model
	// cannot carry instructions; there is no free text here on purpose.
	// A Template that omits it describes nothing, and readers assume nothing.
	// +optional
	Provides *TemplateProvides `json:"provides,omitempty"`

	// Backend names the registered backend implementation that
	// reconciles instances of this template. The Template controller
	// validates the backend is registered at admission time
	// (PR A scope: validation lives in the controller; future PR
	// moves it to a webhook). Today only "kro" and "stub" are
	// expected; the seam supports terraform, cloud, etc.
	// +required
	// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9-]*$`
	// +kubebuilder:validation:MaxLength=64
	Backend string `json:"backend"`

	// InstanceCRD declares the per-template CRD the platform
	// publishes for tenants to author instances against. Must be in
	// group infrastructure.railgrid.ai; the resource (lowercase
	// plural) and kind (CamelCase singular) are operator-chosen but
	// must be unique across all Templates.
	// +required
	InstanceCRD TemplateInstanceCRD `json:"instanceCRD"`

	// Schema is the JSON Schema applied to the per-template CRD's
	// spec field. Stored as raw JSON because importing
	// apiextensions/v1.JSONSchemaProps directly trips controller-gen
	// on the upstream type's recursive shape; the Template controller
	// parses this back into JSONSchemaProps when it builds the CRD's
	// spec.versions[].schema.openAPIV3Schema.properties.spec.
	//
	// Expected content is the standard subset of OpenAPI v3 (type,
	// properties, required, enum, default, description, minimum,
	// maximum, pattern). The controller rejects Templates whose
	// Schema fails to parse.
	// +required
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:XPreserveUnknownFields
	Schema *runtime.RawExtension `json:"schema"`

	// BackendConfig is opaque to the platform; only the named
	// backend interprets it. For "kro" it's a resource graph
	// (equivalent to an RGD's resources + statusMapping); for a
	// hypothetical "terraform" backend it would be a module ref and
	// variable mapping. Stored as raw JSON to keep the API surface
	// stable as backends evolve.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:XPreserveUnknownFields
	BackendConfig *runtime.RawExtension `json:"backendConfig,omitempty"`

	// SampleValues is an optional example input payload the portal pre-fills
	// the provision form with, so a user can provision a working instance in
	// one click and tweak from there. Keyed by the schema's top-level property
	// names (nested objects allowed). Opaque to the controller; surfaced to the
	// portal as spec.sampleValues. Stored as raw JSON.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:XPreserveUnknownFields
	SampleValues *runtime.RawExtension `json:"sampleValues,omitempty"`

	// Agent is operational guidance for AI agents that discover this template
	// via MCP — what it provisions, when to choose it, prerequisites, and where
	// its outputs (URL, DB connection Secret, …) land. It complements the
	// human-facing displayName/description (which target the portal UI) and is
	// not rendered in the form.
	// +optional
	Agent *TemplateAgent `json:"agent,omitempty"`

	// View is optional presentation metadata that tells the portal how to render
	// this template's instances — extra columns in the instance-list table and
	// grouped, typed fields on the instance detail page — instead of the default
	// raw-JSON dump. Authored by the template owner so each template controls its
	// own UX. Field values are dot-paths or ${…}-interpolated strings resolved
	// against the instance's spec/status/meta (see the portal's view resolver).
	// Stored as raw JSON (preserve-unknown-fields) and surfaced to the portal as
	// spec.view; opaque to the controller. Shape:
	//
	//	columns:                         # extra instance-list columns
	//	  - header: Endpoint
	//	    value: "https://${spec.expose.fqdn}"
	//	    type: link                   # text | link | badge | code
	//	detail:                          # detail-page field groups
	//	  - title: Access
	//	    fields:
	//	      - label: URL
	//	        value: "https://${status.url}"
	//	        type: link
	//	      - label: Region
	//	        path: spec.region
	//
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:XPreserveUnknownFields
	View *runtime.RawExtension `json:"view,omitempty"`

	// Verbs optionally declares the live data-plane verbs this template's
	// instances expose — log streaming, a service proxy, sync/restart control —
	// and how each resolves to a runtime Service/Secret/port from the instance's
	// status. The infrastructure provider serves these as subresources on the
	// instance (e.g. sandboxrunners/<name>/log) so consumers reach a workload's
	// data plane without holding a credential to the runtime cluster themselves.
	// Empty means the template's instances expose no data plane.
	// +optional
	Verbs *TemplateVerbs `json:"verbs,omitempty"`

	// Development optionally declares how instances of this template run in
	// development mode: which graph components can be hot-swapped to
	// platform-managed dev images with a hot-reload agent, where each
	// component's source lives in the project workspace, and how each reloads.
	// A template with a Development block can have instances provisioned with
	// railgridMode: development (the platform-reserved instance spec field the
	// Template controller injects); templates without one are
	// production-only.
	// +optional
	Development *TemplateDevelopment `json:"development,omitempty"`
}

// Platform-reserved instance spec field the Template controller injects into
// every per-template CRD. Tenants set it to development only when the
// Template declares a Development block (the injected enum enforces this).
const (
	// UniversalCodingSandboxTemplateName identifies the platform-owned coding
	// sandbox. It is deliberately a well-known catalog name so every seed,
	// controller, and data-plane admission path can enforce the same feature
	// gate without trusting tenant-provided labels.
	UniversalCodingSandboxTemplateName = "universal-coding-sandbox"

	// BackendKRO identifies the KRO resource graph backend.
	BackendKRO = "kro"

	// RailgridModeField is the reserved instance spec property name. Templates
	// MUST NOT declare it in spec.schema themselves.
	RailgridModeField = "railgridMode"
	// RailgridModeProduction runs the graph exactly as declared.
	RailgridModeProduction = "production"
	// RailgridModeDevelopment hot-swaps the declared development components to
	// platform-managed dev images with the dev agent.
	RailgridModeDevelopment = "development"

	// Provider Actions fields are reserved instance spec properties used by the
	// Apps development runtime. The BaseURL is the trusted
	// cluster-qualified projects/{project}/integration-actions endpoint; the SDK
	// appends only the saved integration alias. The Template controller injects them into
	// tenant-facing per-template CRDs/APIResourceSchemas, while the Apps add-on owns
	// their values and the dev overlay supplies empty defaults when no action
	// grant is present. Templates MUST NOT declare these fields in spec.schema.
	// None is a credential: the token arrives through ActionsCredentialVerb.
	RailgridActionsBaseURLField     = "railgridActionsBaseURL"
	RailgridActionsTenantPathField  = "railgridActionsTenantPath"
	RailgridActionsOrgField         = "railgridActionsOrg"
	RailgridActionsWorkspaceField   = "railgridActionsWorkspace"
	RailgridActionsProjectField     = "railgridActionsProject"
	RailgridActionsProjectUIDField  = "railgridActionsProjectUID"
	RailgridActionsEnvironmentField = "railgridActionsEnvironment"
	RailgridActionsInstanceField    = "railgridActionsInstance"
	// RailgridActionsCABundleField carries an optional public PEM CA bundle from
	// the Apps add-on into development-mode runtime pods. It is intentionally a
	// reserved instance field: templates must not author trust material, and
	// production-mode instances never receive it in their tenant schema.
	RailgridActionsCABundleField = "railgridActionsCABundle"

	// RailgridAuthInstanceUIDField is the platform-owned identity binding for a
	// Railgrid Auth session. The Instance controller stamps the tenant-visible
	// Instance UID into template values; it must never be derived from the
	// materialized runtime CR, which can be recreated independently.
	RailgridAuthEnabledField     = "railgridAuth"
	RailgridAuthAppIDField       = "railgridAuthAppID"
	RailgridAuthEnvironmentField = "railgridAuthEnvironment"
	RailgridAuthInstanceUIDField = "railgridAuthInstanceUID"

	// RailgridNetworkPhaseField is a platform-reserved development value. The
	// Instance controller holds a new sandbox in setup until its runtime graph
	// is Ready, then switches it to runtime. Templates use it only to select
	// an explicit setup egress policy; tenants cannot choose the phase.
	RailgridNetworkPhaseField = "railgridNetworkPhase"
	// RailgridDevAgentImageField is a platform-reserved development value:
	// the dev agent image a development sandbox runs, pinned by the Instance
	// controller when the sandbox is first made, so a platform upgrade does
	// not restart every sandbox (RailgridDevImageField likewise for each
	// toolchain image). Tenants cannot set it.
	RailgridDevAgentImageField = "railgridDevAgentImage"
	// RailgridDevImageFieldPrefix begins the reserved field of each
	// development toolchain image: railgridDevImage<Toolchain>.
	RailgridDevImageFieldPrefix = "railgridDevImage"
	// RailgridStorageClassNameField is a platform-reserved value: the
	// storage class of the Instance's volume claims that name none, pinned
	// by the Instance controller when the Instance is first made, because a
	// claim's class cannot change. Empty leaves the claims to the runtime
	// cluster's default. Tenants cannot set it.
	RailgridStorageClassNameField = "railgridStorageClassName"
	// RailgridNetworkPhaseStatusField is the controller-owned status mirror of
	// RailgridNetworkPhaseField. Tenant spec values are never authoritative for
	// execution readiness.
	RailgridNetworkPhaseStatusField = "railgridNetworkPhase"
	RailgridNetworkPhaseSetup       = "setup"
	RailgridNetworkPhaseRuntime     = "runtime"

	// SecretFilesField is the reserved values object whose properties are a
	// template's secret-file slots: each names a Secret in the workspace's
	// credentials namespace (only those the export's claim reaches, labelled
	// for this add-on), which the Instance controller copies beside the
	// workload as "<instance>-file-<slot>" for the template to mount.
	SecretFilesField = "secretFiles"
	// RailgridAddonServingSecretField is the platform-stamped name of the
	// runtime Secret holding the serving certificate of an Instance that
	// serves a Railgrid add-on to kcp. A template that declares it gets one:
	// a certificate for the Instance's exposed hostname, signed by the CA kcp
	// trusts for add-on endpoints, and the CA of kcp's client certificate.
	RailgridAddonServingSecretField = "railgridAddonServingSecret"
	// RailgridLastActivityAnnotation is written to a runtime Instance by the
	// provider data plane after caller authorization. It is deliberately not
	// stored in tenant-visible Instance status.
	RailgridLastActivityAnnotation = "railgrid.ai/last-activity"

	// RailgridInstanceClusterAnnotation, RailgridInstanceNamespaceAnnotation
	// and RailgridInstanceNameAnnotation are stamped on every runtime CR by
	// the Instance controller and record the tenant Instance that owns it:
	// the logical cluster (kcp workspace) name, the Instance's namespace
	// (empty for the cluster-scoped kind) and its name. The tenant label on
	// the same object (railgrid.ai/tenant) is a hash and cannot be inverted,
	// so the runtime-cluster watch maps events back to the Instance through
	// these annotations instead.
	RailgridInstanceClusterAnnotation   = "railgrid.ai/instance-cluster"
	RailgridInstanceNamespaceAnnotation = "railgrid.ai/instance-namespace"
	RailgridInstanceNameAnnotation      = "railgrid.ai/instance-name"

	// RailgridStorageClassAnnotation records, on a runtime CR made while the
	// platform had a default storage class, the class the Instance is
	// pinned to (RailgridStorageClassNameField). It is the record the pin is
	// read back from: the API server prunes the spec field while kro's CRD
	// for the kind does not have it yet, and never an annotation.
	RailgridStorageClassAnnotation = "railgrid.ai/storage-class"
)

// TemplateDevelopment is the development-mode contract for a template's
// instances. The backend synthesizes the dev overlay from it mechanically at
// RGD build time — template authors write this block, never a second graph.
type TemplateDevelopment struct {
	// ProviderActions controls whether the development pod receives the
	// short-lived setup token used by the optional Provider Actions bridge.
	// It defaults to true for backwards compatibility with existing
	// development templates. A coding-only sandbox should set it to false so
	// none of its containers receive a projected ServiceAccount token.
	// +optional
	ProviderActions *bool `json:"providerActions,omitempty"`

	// MaxLifetimeSeconds is the hard wall-clock lifetime for a development
	// instance. Zero disables the limit; platform sandbox templates set a
	// finite value so abandoned runs are deleted by the Instance controller
	// and their runtime resources pass through normal finalizer cleanup.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=604800
	MaxLifetimeSeconds int64 `json:"maxLifetimeSeconds,omitempty"`

	// IdleTimeoutSeconds is the maximum period without an authorized data-plane
	// request before a development instance is deleted. Zero disables the
	// limit. Activity is recorded on the runtime CR by the provider's runtime
	// credential, never by the workload pod or caller. A limit shorter than
	// MinIdleTimeoutSeconds would expire an instance between two recordings.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=604800
	// +kubebuilder:validation:XValidation:rule="self == 0 || self >= 300",message="idleTimeoutSeconds is 0 or at least 300"
	IdleTimeoutSeconds int64 `json:"idleTimeoutSeconds,omitempty"`

	// Build optionally declares the repository-owned GitHub Actions workflow
	// that builds this template's production images. The Apps add-on observes and
	// dispatches this workflow; it never authors or rewrites it. Absence means
	// the template declares no CI workflow.
	// +optional
	Build *TemplateDevelopmentBuild `json:"build,omitempty"`

	// Components maps a component name to its development behavior. Each key
	// MUST name a workload resource the template's graph emits (by the
	// backend's component→resource naming convention, e.g. "frontend" names
	// the graph resource with id "frontend"). Components not listed here run
	// exactly as declared in production mode — a dev sandbox keeps its real
	// database. Keys must match ^[a-z][a-z0-9-]*$.
	//
	// ONE NAME RULE (see TemplateDevelopmentComponent.WorkspacePath): a
	// component's directory must be its own name, so agents, sync routing,
	// and data-plane verbs all address it by one word.
	// +required
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:XValidation:rule="self.all(k, !has(self[k].workspacePath) || self[k].workspacePath == k || self[k].workspacePath == '.')",message="workspacePath must equal the component name (or \".\" for a single root component)"
	Components map[string]TemplateDevelopmentComponent `json:"components"`

	// Scaffold optionally names starter code for a fresh project built on
	// this template. Its layout MUST match the components' workspacePaths and
	// it SHOULD ship CI workflows that build each component's production
	// image, with the owned workflow declared by Build. Consumed by the Apps
	// add-on at project bootstrap; opaque to the infrastructure provider.
	// +optional
	Scaffold *TemplateDevelopmentScaffold `json:"scaffold,omitempty"`
}

// TemplateDevelopmentBuild identifies repository-owned CI for projects based
// on a template.
type TemplateDevelopmentBuild struct {
	// WorkflowPath is a repository-relative GitHub Actions workflow path. It
	// must live directly under .github/workflows and end in .yml or .yaml.
	// +required
	// +kubebuilder:validation:Pattern=`^\.github/workflows/[^/]+\.ya?ml$`
	// +kubebuilder:validation:MaxLength=256
	WorkflowPath string `json:"workflowPath"`
}

// TemplateDevelopmentComponent describes one hot-swappable component of the
// graph in development mode.
type TemplateDevelopmentComponent struct {
	// WorkspacePath is the project workspace / repository subdirectory whose
	// files belong to this component. Builders route file sync by these
	// prefixes, and the scaffold follows this layout.
	//
	// ONE NAME RULE: it MUST equal the component's own key (the map key is
	// the component name), so a component is never addressed by two
	// different words. Divergence caused repeated bugs — sync routing and
	// log/restart calls that named the directory instead of the component —
	// so the map-level CEL rule on Components rejects it. The single
	// exception is "." for a template whose one component owns the whole
	// workspace root. Omitting it defaults to the component name.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	WorkspacePath string `json:"workspacePath,omitempty"`

	// DevImage is the platform-managed toolchain image the component's
	// workload runs in development mode, in place of the user-supplied
	// production image. MUST be a ${railgrid.devImage.<toolchain>} token — the
	// backend resolves it from provider configuration; tenants never choose
	// dev images.
	// +required
	// +kubebuilder:validation:Pattern=`^\$\{railgrid\.devImage\.[a-z][a-z0-9-]*\}$`
	// +kubebuilder:validation:MaxLength=128
	DevImage string `json:"devImage"`

	// WorkingDir is where the component's workspace PVC is mounted and its
	// dev process runs. Defaults to /workspace.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	WorkingDir string `json:"workingDir,omitempty"`

	// StartCommand launches the component's dev process (hot reload is the
	// process's own job — vite, uvicorn --reload, air). The dev agent wraps
	// and supervises it.
	// +required
	// +kubebuilder:validation:MaxLength=4096
	StartCommand string `json:"startCommand"`

	// Port is the named container port (from the production workload) the
	// dev process serves on. The overlay keeps the production Service and
	// route wiring pointed at it. Empty means the component serves no
	// traffic (e.g. a worker).
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Port string `json:"port,omitempty"`

	// ImageInput names the production schema input this component's built
	// image feeds when the project is launched (e.g. "frontendImage" for the
	// frontend component, "image" for a single-component template). It is the
	// link between a development component and the production image field that
	// runs it: the Apps add-on builds one OCI image per component (build context =
	// WorkspacePath) and, on launch, sets each named input to that component's
	// built digest before provisioning the instance with railgridMode:
	// production. Empty means the component produces no launchable image (e.g.
	// a worker developed in-cluster but not yet promotable). Must match a
	// top-level property of the template's production schema.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-zA-Z][a-zA-Z0-9]*$`
	ImageInput string `json:"imageInput,omitempty"`

	// Reload declares the component's reload procedure, executed by the dev
	// agent on file sync. Empty means strategy "process" with no rules.
	// +optional
	Reload *TemplateDevelopmentReload `json:"reload,omitempty"`
}

// TemplateDevelopmentReload is the declared reload procedure for one
// component: what the dev agent does after files change.
type TemplateDevelopmentReload struct {
	// Strategy is the baseline action after a sync: "process" restarts the
	// supervised dev process (default; a no-op for servers that hot-reload
	// themselves — the agent only restarts when a rule fires or the process
	// died), "container" restarts the whole container (the escape hatch for
	// toolchains that cannot reload in place).
	// +optional
	// +kubebuilder:validation:Enum=process;container
	Strategy string `json:"strategy,omitempty"`

	// Rules name path patterns that require a command BEFORE the process
	// (re)starts — dependency installs, code generation. Evaluated in order;
	// every matching rule's command runs.
	// +optional
	Rules []TemplateDevelopmentReloadRule `json:"rules,omitempty"`
}

// TemplateDevelopmentReloadRule pairs changed-path patterns with the command
// the dev agent must run before restarting the process.
type TemplateDevelopmentReloadRule struct {
	// Paths are glob patterns, relative to the component's workingDir, that
	// trigger this rule (e.g. "package.json", "requirements*.txt").
	// +required
	// +kubebuilder:validation:MinItems=1
	Paths []string `json:"paths"`

	// Command runs in the component's workingDir before the process restart.
	// +required
	// +kubebuilder:validation:MaxLength=4096
	Command string `json:"command"`
}

// TemplateDevelopmentScaffold names the starter-code repository for projects
// built on this template.
type TemplateDevelopmentScaffold struct {
	// Repository is the git URL of the scaffold.
	// +required
	// +kubebuilder:validation:MaxLength=2048
	Repository string `json:"repository"`

	// Ref pins a branch or tag. Empty means the repository default branch.
	// The add-on Templates the platform ships write ${railgrid.scaffold.<flavour>},
	// which the infrastructure add-on resolves when it seeds them: to the
	// flavour's tag of its own release, or to the flavour's branch in a
	// build that is not a release (utils/catalog/scaffold.go).
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Ref string `json:"ref,omitempty"`
}

// TemplateExposure classifies how instances of a template are reachable.
type TemplateExposure string

const (
	// ExposureInternal means instances are reachable only from inside the
	// platform — in practice, through the template's verbs, which
	// authorize per caller. There is no hostname and no status.url; anything
	// looking for one is looking for something that does not exist.
	ExposureInternal TemplateExposure = "internal"

	// ExposureOptional means the graph carries exposure resources behind an
	// includeWhen, so a given instance may or may not be published depending on
	// its own spec. Callers must read the instance, not the template, to know.
	ExposureOptional TemplateExposure = "optional"

	// ExposurePublic means every instance is published on a hostname. The
	// template is responsible for its own auth gate — the platform does not
	// add one.
	ExposurePublic TemplateExposure = "public"
)

// ExposureClass returns the template's exposure class. The CRD defaults the
// field to "internal" at admission, so API-served objects always carry a
// value; this helper covers Templates that never passed through the API
// server (embedded seed YAML parsed directly, tests), where treating an
// unset field as public would be the wrong way to be wrong.
func (s TemplateSpec) ExposureClass() TemplateExposure {
	if s.Exposure == "" {
		return ExposureInternal
	}
	return s.Exposure
}

// Publishable reports whether an instance of this template may have a public
// URL — either always (public) or depending on its spec (optional).
func (s TemplateSpec) Publishable() bool {
	return s.ExposureClass() != ExposureInternal
}

// TemplateProvides is what an Instance of a Template has, in three closed
// vocabularies. Each is a list because a Template can have several of a
// kind (an add-on keeps objects in the workspace and rows in its own
// database); a list that holds None holds nothing else. Entries are structs
// with a name, as Template.status.capabilities are, so a value can gain
// metadata later without changing the list's shape.
type TemplateProvides struct {
	// Persistence is where an Instance keeps its data.
	// +required
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:XValidation:rule="!self.exists(p, p.name == 'None') || self.size() == 1",message="None cannot be combined with another persistence"
	Persistence []TemplatePersistence `json:"persistence"`

	// Compute is what runs in an Instance.
	// +required
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=8
	Compute []TemplateCompute `json:"compute"`

	// UserInterface is what a person opens.
	// +required
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=4
	// +kubebuilder:validation:XValidation:rule="!self.exists(u, u.name == 'None') || self.size() == 1",message="None cannot be combined with another user interface"
	UserInterface []TemplateUserInterface `json:"userInterface"`
}

// TemplatePersistence is one place an Instance keeps its data.
type TemplatePersistence struct {
	// Name is the kind of persistence.
	// +required
	Name PersistenceName `json:"name"`
}

// PersistenceName is the closed vocabulary of TemplateProvides.Persistence.
// +kubebuilder:validation:Enum=WorkspaceObjects;RelationalDatabase;DatabaseConnection;Cache;CacheConnection;Files;None
type PersistenceName string

const (
	// PersistenceWorkspaceObjects is state kept as objects of the add-on's own
	// kinds (KRM), stored by kcp in each workspace that uses it: listed,
	// watched and authorized like any object, with nothing to run or back up
	// beside the platform. Every add-on has it.
	PersistenceWorkspaceObjects PersistenceName = "WorkspaceObjects"
	// PersistenceRelationalDatabase is a PostgreSQL of the Instance's own, in
	// its graph on a persistent volume, wired to its server; deleting the
	// Instance deletes the data.
	PersistenceRelationalDatabase PersistenceName = "RelationalDatabase"
	// PersistenceDatabaseConnection is relational data kept in a PostgreSQL
	// that a separate database Instance of the workspace runs, connected
	// through the connections.database input (DATABASE_URL). The database
	// outlives this Instance and can be shared.
	PersistenceDatabaseConnection PersistenceName = "DatabaseConnection"
	// PersistenceCache is an in-memory key-value store (Redis) of the
	// Instance's own; its data does not survive a restart.
	PersistenceCache PersistenceName = "Cache"
	// PersistenceCacheConnection is a key-value cache that a separate
	// redis-cache Instance of the workspace runs, connected through the
	// connections.cache input (REDIS_URL).
	PersistenceCacheConnection PersistenceName = "CacheConnection"
	// PersistenceFiles is files on a volume the Instance keeps across
	// restarts, when they are what the Instance is for (a coding workspace's
	// working copy). The working copy every development sandbox has is not
	// this.
	PersistenceFiles PersistenceName = "Files"
	// PersistenceNone keeps nothing across a restart.
	PersistenceNone PersistenceName = "None"
)

// TemplateCompute is one kind of process an Instance runs.
type TemplateCompute struct {
	// Name is the kind of compute.
	// +required
	Name ComputeName `json:"name"`
}

// ComputeName is the closed vocabulary of TemplateProvides.Compute.
// +kubebuilder:validation:Enum=WebServer;BackendTier;AddonServer;AddonEndpoints;BackgroundReconciler;Worker;ScheduledJob;PackagedService;Sandbox
type ComputeName string

const (
	// ComputeWebServer is a web process serving the app's pages on its URL.
	// Without BackendTier it is the whole app: pages and server logic in one
	// process.
	ComputeWebServer ComputeName = "WebServer"
	// ComputeBackendTier is a backend service of its own beside the web
	// process, which calls it; it is deployed and scaled as its own tier and
	// never exposed by itself.
	ComputeBackendTier ComputeName = "BackendTier"
	// ComputeAddonServer is one add-on server built with the add-on SDK and
	// reached through kcp: verbs on the add-on's kinds, assistant (MCP)
	// tools, and reconcilers that keep each object's status.
	ComputeAddonServer ComputeName = "AddonServer"
	// ComputeAddonEndpoints is backend endpoints of the add-on (the add-on
	// SDK's Endpoints), served through the platform and called by its pages:
	// answers that span many objects, read from the add-on's own data.
	ComputeAddonEndpoints ComputeName = "AddonEndpoints"
	// ComputeBackgroundReconciler is reconcilers that do work of their own
	// when the add-on's objects change: derive data into its database, plan,
	// sync. Keeping an object's status is AddonServer's, not this.
	ComputeBackgroundReconciler ComputeName = "BackgroundReconciler"
	// ComputeWorker is a long-running process with no URL: a queue consumer,
	// a bot, a poller.
	ComputeWorker ComputeName = "Worker"
	// ComputeScheduledJob is a container that runs on a schedule and exits.
	ComputeScheduledJob ComputeName = "ScheduledJob"
	// ComputePackagedService is ready-made software the Template runs as it
	// is (PostgreSQL, Redis, a headless browser, a search engine), with no
	// code of a project's own.
	ComputePackagedService ComputeName = "PackagedService"
	// ComputeSandbox is a private workspace that runs commands on source
	// synced into it and serves nothing of its own.
	ComputeSandbox ComputeName = "Sandbox"
)

// TemplateUserInterface is one thing a person opens.
type TemplateUserInterface struct {
	// Name is the kind of user interface.
	// +required
	Name UserInterfaceName `json:"name"`
}

// UserInterfaceName is the closed vocabulary of
// TemplateProvides.UserInterface.
// +kubebuilder:validation:Enum=ConsolePages;Website;None
type UserInterfaceName string

const (
	// UserInterfaceConsolePages is pages inside the platform's console,
	// served by the add-on to the members of the workspaces that use it.
	UserInterfaceConsolePages UserInterfaceName = "ConsolePages"
	// UserInterfaceWebsite is a website of the Instance's own on its own URL;
	// Exposure says whether it is always published or when the Instance
	// asks.
	UserInterfaceWebsite UserInterfaceName = "Website"
	// UserInterfaceNone is no pages: the Instance is used through its verbs,
	// its connection Secret or the data plane.
	UserInterfaceNone UserInterfaceName = "None"
)

// PersistenceNames, ComputeNames and UserInterfaceNames are the closed
// vocabularies in the order they are documented, which is also the order
// readers present them in.
var (
	PersistenceNames = []PersistenceName{
		PersistenceWorkspaceObjects, PersistenceRelationalDatabase, PersistenceDatabaseConnection,
		PersistenceCache, PersistenceCacheConnection, PersistenceFiles, PersistenceNone,
	}
	ComputeNames = []ComputeName{
		ComputeWebServer, ComputeBackendTier, ComputeAddonServer, ComputeAddonEndpoints,
		ComputeBackgroundReconciler, ComputeWorker, ComputeScheduledJob, ComputePackagedService, ComputeSandbox,
	}
	UserInterfaceNames = []UserInterfaceName{UserInterfaceConsolePages, UserInterfaceWebsite, UserInterfaceNone}
)

// HasPersistence reports whether p declares name; a nil p declares nothing.
func (p *TemplateProvides) HasPersistence(name PersistenceName) bool {
	if p == nil {
		return false
	}
	for _, e := range p.Persistence {
		if e.Name == name {
			return true
		}
	}
	return false
}

// HasCompute reports whether p declares name; a nil p declares nothing.
func (p *TemplateProvides) HasCompute(name ComputeName) bool {
	if p == nil {
		return false
	}
	for _, e := range p.Compute {
		if e.Name == name {
			return true
		}
	}
	return false
}

// HasUserInterface reports whether p declares name; a nil p declares
// nothing.
func (p *TemplateProvides) HasUserInterface(name UserInterfaceName) bool {
	if p == nil {
		return false
	}
	for _, e := range p.UserInterface {
		if e.Name == name {
			return true
		}
	}
	return false
}

// TemplateVerbs is the declarative contract for an instance's live data
// plane. The provider resolves every Service and Secret reference from the
// instance status and confines them to the instance's backend-owned runtime
// namespace (RuntimeNamespacePath), so a forged or mutated instance status
// cannot redirect a proxy to an arbitrary Service or Secret elsewhere in the
// runtime cluster.
type TemplateVerbs struct {
	// RuntimeNamespacePath is the status dot-path to the namespace the backend
	// owns for this instance (e.g. "status.runtimeNamespace"). Every Service and
	// Secret a data-plane verb resolves to MUST live in this namespace; the
	// resolver rejects refs that point elsewhere. Required when any endpoint
	// proxies to the runtime cluster (i.e. anything but a FromStatus endpoint).
	// +optional
	// +kubebuilder:validation:MaxLength=256
	RuntimeNamespacePath string `json:"runtimeNamespacePath,omitempty"`

	// TokenSecretPath is an optional status dot-path to a {name, namespace}
	// object naming the Secret whose "token" key the provider injects as the
	// X-Sandbox-Control-Token header on upstream requests (the per-instance
	// control token). Empty means no token header is added. The named Secret is
	// confined to RuntimeNamespacePath like every other ref.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	TokenSecretPath string `json:"tokenSecretPath,omitempty"`

	// Endpoints maps an instance-level verb name — the subresource the
	// provider serves, e.g. "log", "proxy", "sync", "restart", "status" — to
	// how it resolves. At least one of Endpoints and Components must be
	// non-empty when Verbs is set.
	// +optional
	Endpoints map[string]TemplateVerbsEndpoint `json:"endpoints,omitempty"`

	// Components maps a component name to that component's own verb set,
	// served as …/<resource>/<name>/<verb>?component=<component>. Used by
	// multi-tier templates so a caller can sync the backend and restart the
	// frontend independently. Component names should match the template's
	// spec.development components where both are declared. Every endpoint
	// resolves and is namespace-confined exactly like an instance-level one.
	// +optional
	Components map[string]TemplateVerbsComponent `json:"components,omitempty"`
}

// TemplateVerbsComponent is one component's verb set. Endpoint
// resolution is identical to instance-level endpoints — servicePath is an
// absolute status dot-path (per-component Services land under
// status.components.<name>.* by backend convention, but any status path
// inside the runtime namespace is valid).
type TemplateVerbsComponent struct {
	// Endpoints maps a verb name to how it resolves for this component.
	// +required
	// +kubebuilder:validation:MinProperties=1
	Endpoints map[string]TemplateVerbsEndpoint `json:"endpoints"`

	// Exec declares the bounded, non-interactive command capability for this
	// component. Exec is deliberately separate from Endpoints: endpoint
	// Upgrade is an HTTP proxy feature and must never implicitly grant command
	// execution or Kubernetes SPDY exec access.
	// +optional
	Exec *TemplateVerbsExec `json:"exec,omitempty"`
}

// TemplateVerbsExec describes the server-enforced ceilings for a
// component command execution request. The provider applies its own hard
// upper bounds when it serves the contract; within them a Template sets what
// its toolchain needs.
type TemplateVerbsExec struct {
	// MaxTimeoutSeconds is the maximum wall-clock duration for one command.
	// Zero uses the provider default (120). Values above the provider maximum
	// (600) are rejected when the Template contract is resolved.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=600
	MaxTimeoutSeconds int32 `json:"maxTimeoutSeconds,omitempty"`

	// MaxOutputBytes is the combined stdout/stderr response ceiling. Zero uses
	// the provider default. Values above the provider maximum are rejected.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=262144
	MaxOutputBytes int32 `json:"maxOutputBytes,omitempty"`

	// AllowUnsynced allows callers that omit both sourceRevision and sourceDigest
	// to run commands against the component workspace even before any /sync has
	// applied a manifest. Callers that explicitly pass sourceRevision or
	// sourceDigest still enforce the strict manifest fence.
	// +optional
	AllowUnsynced bool `json:"allowUnsynced,omitempty"`
}

// TemplateVerbsEndpoint describes one data-plane verb: either a value served
// straight from the instance status (FromStatus), or a reverse proxy to a
// Service in the instance's runtime namespace.
type TemplateVerbsEndpoint struct {
	// FromStatus serves this verb from the instance CR status with no runtime
	// hop (e.g. a "status" verb that just returns status). When true, the proxy
	// fields below are ignored.
	// +optional
	FromStatus bool `json:"fromStatus,omitempty"`

	// ServicePath is the status dot-path to a {name, namespace} object naming the
	// Service to proxy to (e.g. "status.controlServiceRef"). When the ref omits a
	// namespace it defaults to RuntimeNamespacePath; a namespace that differs
	// from RuntimeNamespacePath is rejected. Required unless FromStatus.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	ServicePath string `json:"servicePath,omitempty"`

	// Port is the Service port name to target (e.g. "control", "preview").
	// Required unless FromStatus.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Port string `json:"port,omitempty"`

	// UpstreamPath is prepended to the caller-supplied path when composing the
	// service-proxy URL (e.g. "/logs"). Defaults to "/". Ignored when FromStatus.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	UpstreamPath string `json:"upstreamPath,omitempty"`

	// Methods is the allowed HTTP method allowlist for this verb. Empty allows
	// GET only. Ignored when FromStatus.
	// +optional
	Methods []string `json:"methods,omitempty"`

	// Stream marks a long-lived response (e.g. log follow) so the provider
	// disables response buffering and request timeouts. Ignored when FromStatus.
	// +optional
	Stream bool `json:"stream,omitempty"`

	// Upgrade allows HTTP connection upgrades (WebSocket / SPDY exec /
	// port-forward) through this verb's proxy. Ignored when FromStatus.
	// +optional
	Upgrade bool `json:"upgrade,omitempty"`
}

// TemplateAgent is machine-facing guidance for LLM agents operating this
// template through MCP. All fields are natural language aimed at an agent, not
// the portal UI.
type TemplateAgent struct {
	// Usage is markdown guidance for an agent: what this template provisions,
	// when to choose it, how the result is exposed (URLs/ingress/auth), and how
	// to operate it after provisioning. The primary, free-form field; the
	// structured fields below call out the most actionable specifics.
	// +optional
	// +kubebuilder:validation:MaxLength=8192
	Usage string `json:"usage,omitempty"`

	// Prerequisites the caller must satisfy BEFORE provisioning — e.g. a
	// cloud-credentials Secret in the tenant's default namespace carrying
	// specific keys. One human-readable requirement per entry.
	// +optional
	Prerequisites []string `json:"prerequisites,omitempty"`

	// Outputs describe where the provisioned instance's results land so an agent
	// can discover and wire them — e.g. "status.url: public app URL",
	// "Secret <name>-db-credentials key 'uri': postgres:// connection string".
	// One output per entry.
	// +optional
	Outputs []string `json:"outputs,omitempty"`
}

// TemplateInstanceCRD identifies the per-template CRD the platform
// projects. All four fields are required so the controller can both
// register the CRD (group + version + resource + kind) and reference
// it from APIExport.spec.schemas (resource.group).
type TemplateInstanceCRD struct {
	// Group MUST be infrastructure.railgrid.ai. Pinned here so
	// every per-template CRD lives under the same namespace and the
	// portal can render them uniformly.
	// +required
	// +kubebuilder:validation:Pattern=`^infrastructure\.railgrid\.ai$`
	Group string `json:"group"`

	// Version of the per-template CRD's served + storage schema.
	// Templates can ship multiple Versions (a future Template can
	// extend a previous one's set); the controller updates the CRD's
	// spec.versions list rather than overwriting on conflict.
	// +required
	// +kubebuilder:validation:Pattern=`^v[0-9]+((alpha|beta)[0-9]+)?$`
	Version string `json:"version"`

	// Resource is the lowercase plural the apiserver routes on
	// (kubectl get <resource>). Must be unique across all Templates
	// in the provider workspace.
	// +required
	// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9]*$`
	// +kubebuilder:validation:MaxLength=64
	Resource string `json:"resource"`

	// Kind is the CamelCase singular tenants use in apiVersion + kind.
	// +required
	// +kubebuilder:validation:Pattern=`^[A-Z][A-Za-z0-9]*$`
	// +kubebuilder:validation:MaxLength=64
	Kind string `json:"kind"`
}

// TemplateRailgridAuth declares the Railgrid Auth integration contract
// supported by this Template.
type TemplateRailgridAuth struct {
	// Version selects the integration contract. Omission does not imply
	// support; only versions explicitly declared here may be published as a
	// Template capability.
	// +required
	// +kubebuilder:validation:Enum=v1
	Version string `json:"version"`
}

// TemplateStatus is the observed state.
type TemplateStatus struct {
	// ObservedGeneration mirrors metadata.generation last reconciled.
	// Drives the standard "is the status fresh?" check.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Capabilities are contracts the Infrastructure controller has validated
	// against this Template's current desired state. Consumers may rely on a
	// capability only while ObservedGeneration and the Ready condition are
	// current for metadata.generation. A Template manifest cannot assert these
	// values; only the controller writes them.
	// +optional
	// +listType=map
	// +listMapKey=name
	Capabilities []TemplateCapability `json:"capabilities,omitempty"`

	// Backend reflects what the backend reported from its
	// SetupTemplate call. Empty until first reconcile.
	// +optional
	Backend TemplateBackendStatus `json:"backend,omitempty"`

	// Conditions follows the standard Kubernetes conditions pattern.
	// The aggregate Ready condition is True iff schema validation and
	// the backend both succeed.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// TemplateCapability is a versioned contract the Infrastructure controller
// proved for a Template. The capability is absent when its desired contract is
// invalid or its status is stale.
type TemplateCapability struct {
	// Name identifies the behavior contract.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`

	// Version identifies the compatible semantics of the contract, independent
	// of the Template's own release version.
	// +required
	// +kubebuilder:validation:Pattern=`^v[1-9][0-9]*$`
	// +kubebuilder:validation:MaxLength=32
	Version string `json:"version"`
}

// Stable wire identifiers for capabilities written to Template.status.
const (
	CapabilityMCPBrowserSessionIsolation   = "mcp.browser-session-isolation"
	CapabilityMCPBrowserSessionIsolationV1 = "v1"
	CapabilityRailgridAuth                 = "railgrid-auth"
	CapabilityRailgridAuthV1               = "v1"
)

// TemplateBackendStatus is what the named backend reported. The
// platform mirrors the returned struct here verbatim — no
// interpretation. The backend's own log/metrics surface is the
// source of truth for failure context.
type TemplateBackendStatus struct {
	// Name echoes spec.backend so consumers don't have to cross-
	// reference. Helpful if a Template's backend changes mid-life.
	// +optional
	Name string `json:"name,omitempty"`
	// Ready is the backend's headline status; matches BackendTemplateStatus.Ready
	// from the Go interface.
	// +optional
	Ready bool `json:"ready,omitempty"`
	// Message carries human-readable detail when Ready is false.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Message string `json:"message,omitempty"`
}

// Standard condition types the controller emits.
const (
	// ConditionReady is the aggregate "this Template is fully
	// reconciled, tenants can use it" condition.
	ConditionReady = "Ready"
	// ConditionSchemaValid reports whether spec.schema compiles into the
	// effective values contract (parses, structural, no reserved-field
	// claims) that the instance controller holds Instances to.
	ConditionSchemaValid = "SchemaValid"
	// ConditionBackendReady mirrors Backend.SetupTemplate's result.
	ConditionBackendReady = "BackendReady"
)

// Standard reason strings paired with the condition types above.
const (
	ReasonReconciling           = "Reconciling"
	ReasonReady                 = "Ready"
	ReasonInvalidSpec           = "InvalidSpec"
	ReasonInvalidRailgridAuth   = "InvalidRailgridAuth"
	ReasonBackendNotFound       = "BackendNotFound"
	ReasonBackendError          = "BackendError"
	ReasonCodingSandboxDisabled = "CodingSandboxDisabled"
)

// FinalizerTemplateReconcile is the standard finalizer the Template
// controller adds. Cleanup on delete: (1) backend.TeardownTemplate,
// (2) drop finalizer.
const FinalizerTemplateReconcile = "templates.infrastructure.railgrid.ai/reconcile"
