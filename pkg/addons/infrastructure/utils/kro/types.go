// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package kro is the provider-side client for a central kro (Kube
// Resource Orchestrator) cluster. The provider lists kro's
// ResourceGraphDefinitions (RGDs) to populate the template catalog,
// and creates instances of the dynamically-generated CRDs each RGD
// owns when a tenant provisions a template.
//
// kro upstream: https://github.com/kro-run/kro. The RGD's spec.schema
// uses kro's "SimpleSchema" DSL — a flat `field: type` map with
// optional `| required=true | default=…` qualifiers — NOT JSON-schema.
// schema.go converts SimpleSchema to a JSON-schema-shaped object so
// the portal's DynamicForm can render inputs without learning kro's
// DSL.
package kro

import (
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Template is a portal-shaped view of a kro ResourceGraphDefinition.
// Hides the kro-internal fields the UI does not need and exposes the
// JSON-schema-shaped InputsSchema the DynamicForm consumes.
type Template struct {
	// Name is the RGD's metadata.name; it doubles as the template
	// identifier callers reference when provisioning an instance.
	Name string `json:"name"`
	// UID is the object's identity, kept off the wire: MCP tools attach it
	// as source provenance (_meta.railgrid.sources), not as output.
	UID string `json:"-"`
	// DisplayName, Description, Category, Cloud are pulled from the
	// RGD's labels/annotations (see railgrid.ai/* convention in
	// docs/credentials.md). Empty strings are valid — the UI falls
	// back to Name and the "Other" category.
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Category    string `json:"category,omitempty"`
	Cloud       string `json:"cloud,omitempty"`
	// Version is read from the railgrid.ai/template-version label.
	// Required when provisioning so we never silently provision
	// against a different RGD generation than the user previewed.
	Version string `json:"version,omitempty"`
	// IconURL is an optional asset URL stored in the
	// railgrid.ai/icon-url annotation. The portal falls back to a
	// generic icon when empty.
	IconURL string `json:"iconURL,omitempty"`
	// Exposure says whether instances of this template are reachable from
	// outside the platform: "internal" (never — reached through the data
	// plane), "optional" (depends on the instance's own spec) or "public"
	// (always). Read it before looking for a URL: an internal instance has
	// none, and polling status.url for one is an infinite wait.
	Exposure string `json:"exposure,omitempty"`
	// Backend identifies which provisioning engine handles this
	// template — currently always "kro" (this provider's only
	// implementation) but exposed in the API now so a future
	// dispatch layer can route to "terraform", "cloud", etc. without
	// breaking the wire format. The UI ignores it today; treat it as
	// internal metadata until the multi-backend story lands.
	Backend string `json:"backend,omitempty"`
	// InstanceGVR is the GroupVersionResource of the dynamically-
	// generated CRD this RGD installs in the central kro cluster.
	// Derived from RGD.spec.schema.{group,version,kind} on read.
	InstanceGVR schema.GroupVersionResource `json:"-"`
	// InstanceKind is the Kind of the generated CRD, surfaced so the
	// portal can render "Provisioning a Postgres…" style copy
	// without re-deriving it.
	InstanceKind string `json:"kind"`
	// InputsSchema is a JSON-schema-shaped object describing the
	// fields accepted under spec on an instance. Derived from the
	// template's CRD schema by the MCP catalog. Top-level keys:
	// type ("object"), properties (per-field), required ([]string).
	InputsSchema map[string]any `json:"inputsSchema"`
	// SampleValues is an optional example payload provided by the RGD
	// author via the railgrid.ai/sample-values annotation. The
	// portal uses it to seed the form so users see a working example.
	SampleValues map[string]any `json:"sampleValues,omitempty"`
	// Agent is operational guidance for AI agents that discover this
	// template via MCP (what it does, prerequisites, where outputs land).
	// Read from the Template's spec.agent; nil when not provided.
	Agent *TemplateAgent `json:"agent,omitempty"`
	// Development is the template's development-mode contract, read from
	// spec.development. Non-nil means instances can be provisioned with
	// railgridMode "development": image inputs are ignored, each component runs
	// a platform dev server with hot reload, and source reaches it via the
	// dev_sync tool routed by each component's workspacePath. nil means the
	// template has no development mode.
	Development *TemplateDevelopment `json:"development,omitempty"`
	// ImmutableInputs are value dot-paths this template declares as not
	// updatable on a live instance (e.g. "database.version" — a Postgres
	// major upgrade is not an in-place operation), read from the
	// railgrid.ai/immutable-inputs annotation (comma-separated). The
	// platform's own always-immutable set (name, railgridMode, platform-stamped
	// fields) applies on top and is not listed here.
	ImmutableInputs []string `json:"immutableInputs,omitempty"`
	// View is optional presentation metadata that drives how the portal
	// renders this template's instances (extra list columns + grouped
	// detail fields). Read from the railgrid.ai/view annotation on the
	// RGD (the Template CRD carries the equivalent under spec.view, which
	// the portal reads directly over the kcp proxy). nil falls back to the
	// default raw-values rendering.
	View *TemplateView `json:"view,omitempty"`
}

// TemplateView is presentation metadata: how the portal should render
// instances of this template. All field values are dot-paths or
// ${…}-interpolated strings resolved against an instance's spec/status/
// meta — opaque to the provider, interpreted by the portal's view resolver.
type TemplateView struct {
	// Columns are extra instance-list table columns, in addition to the
	// built-in Name/Status/Age. Empty leaves the table at its defaults.
	Columns []ViewColumn `json:"columns,omitempty"`
	// Detail are the field groups shown on the instance detail page in
	// place of the raw-JSON values dump. Empty keeps the raw dump.
	Detail []ViewGroup `json:"detail,omitempty"`
}

// ViewColumn is one extra column in the instance-list table.
type ViewColumn struct {
	// Header is the column heading.
	Header string `json:"header"`
	// Path is a dot-path into the instance (e.g. spec.expose.fqdn). An
	// unqualified first segment is resolved against spec. Mutually
	// exclusive with Value.
	Path string `json:"path,omitempty"`
	// Value is a ${…}-interpolated string (e.g. "https://${spec.fqdn}").
	Value string `json:"value,omitempty"`
	// Type selects the renderer: text (default), link, badge, or code.
	Type string `json:"type,omitempty"`
	// Href is an optional explicit link target template for type=link;
	// defaults to the resolved Value/Path.
	Href string `json:"href,omitempty"`
}

// ViewGroup is a titled group of fields on the detail page.
type ViewGroup struct {
	Title  string      `json:"title,omitempty"`
	Fields []ViewField `json:"fields,omitempty"`
}

// ViewField is one label/value row inside a ViewGroup. The value is
// resolved the same way as a ViewColumn.
type ViewField struct {
	Label string `json:"label"`
	Path  string `json:"path,omitempty"`
	Value string `json:"value,omitempty"`
	Type  string `json:"type,omitempty"`
	Href  string `json:"href,omitempty"`
}

// TemplateAgent is machine-facing guidance surfaced to LLM agents over MCP.
// Mirrors apis/v1alpha1.TemplateAgent (this is the read-side DTO).
type TemplateAgent struct {
	// Usage is markdown guidance: what the template provisions, when to use it,
	// how it's exposed, and how to operate the result.
	Usage string `json:"usage,omitempty"`
	// Prerequisites the caller must satisfy before provisioning.
	Prerequisites []string `json:"prerequisites,omitempty"`
	// Outputs describe where the instance's results land (URL, DB Secret, …).
	Outputs []string `json:"outputs,omitempty"`
}

// TemplateDevelopment is the MCP-facing projection of a Template's
// spec.development block: what an agent needs to drive the dev loop AND to
// write source the sandbox can actually execute — which components exist,
// which workspace directory each syncs from, and which toolchain runs it.
//
// The toolchain and start command are deliberately exposed. Withholding them
// (they were once treated as provider-internal alongside the resolved image
// references) left agents choosing a language with no evidence about the
// runtime, which produced components the sandbox could not start. The resolved
// dev image references and reload rules do stay internal — those are
// deployment details an agent cannot act on.
type TemplateDevelopment struct {
	// Components maps each development component name to its contract.
	Components map[string]TemplateDevelopmentComponent `json:"components"`
}

// TemplateDevelopmentComponent is one hot-swappable component's dev contract.
type TemplateDevelopmentComponent struct {
	// WorkspacePath is the source directory dev_sync routes to this
	// component ("." = the whole workspace). Files outside every component's
	// directory never reach the development sandbox.
	WorkspacePath string `json:"workspacePath"`

	// Toolchain is the ONLY runtime installed in this component's development
	// sandbox image (e.g. "node"), from the template's
	// ${railgrid.devImage.<toolchain>} token. Source written in another language
	// cannot run in the sandbox regardless of correctness. Empty when the
	// template declares no parseable devImage.
	Toolchain string `json:"toolchain,omitempty"`

	// StartCommand is exactly what the sandbox executes for this component
	// (e.g. "npm run dev || npm start") — the ground truth for what the source
	// must provide, such as a package.json with a matching script.
	StartCommand string `json:"startCommand,omitempty"`

	// Port is the named container port the dev process serves on. Empty means
	// the component serves no traffic (e.g. a worker).
	Port string `json:"port,omitempty"`
}

// Instance is a portal-shaped view of a kro RGD instance CR in the
// central cluster. Fields are populated from
// .metadata + .spec + a small set of well-known status fields kro
// writes onto every instance (Conditions, Children).
type Instance struct {
	Name string `json:"name"`
	// UID is the object's identity, kept off the wire: MCP tools attach it
	// as source provenance (_meta.railgrid.sources), not as output.
	UID        string              `json:"-"`
	Namespace  string              `json:"namespace"`
	Template   string              `json:"template"`
	Phase      string              `json:"phase"`
	Message    string              `json:"message,omitempty"`
	Conditions []InstanceCondition `json:"conditions,omitempty"`
	Children   []InstanceChild     `json:"children,omitempty"`
	Values     map[string]any      `json:"values,omitempty"`
	// Status carries the instance's computed status fields (everything
	// under .status except the conditions/children arrays already promoted
	// above). Surfaces controller-computed outputs — a provisioned URL,
	// FQDN, secret name — so a template's View can reference status.* the
	// same way it references spec.* (the user's input values).
	Status    map[string]any `json:"status,omitempty"`
	CreatedAt time.Time      `json:"createdAt"`
}

// InstanceCondition mirrors metav1.Condition with a JSON-shape the
// portal can render directly.
type InstanceCondition struct {
	Type    string    `json:"type"`
	Status  string    `json:"status"`
	Reason  string    `json:"reason,omitempty"`
	Message string    `json:"message,omitempty"`
	Time    time.Time `json:"time,omitempty"`
}

// InstanceChild is one of the child resources kro materialized for an
// instance. Kept thin: surface enough that the user can recognize
// "what got created", not enough to be an SDK in disguise.
type InstanceChild struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace,omitempty"`
	Phase      string `json:"phase,omitempty"`
}

// CreateInstanceRequest is the broker payload: a template reference
// plus the values the user filled into the DynamicForm.
type CreateInstanceRequest struct {
	TemplateName    string         `json:"templateName"`
	TemplateVersion string         `json:"templateVersion"`
	Name            string         `json:"name"`
	Values          map[string]any `json:"values"`
}

// RGD label/annotation contract — platform admins publishing templates
// MUST follow this when they ship RGDs into the central kro cluster.
// Documented for end users in docs/credentials.md.
const (
	// LabelExpose gates RGD visibility. Only RGDs labeled
	// "true" appear in the catalog. Lets admins stage drafts.
	LabelExpose = "railgrid.ai/expose"
	// LabelTemplateName is the catalog-stable slug. Defaults to
	// RGD metadata.name; override when the kro name has to change but
	// you want consumers' bookmarks to keep working.
	LabelTemplateName = "railgrid.ai/template-name"
	// LabelTemplateVersion pins a semver to the RGD revision. Required
	// when provisioning so a chart bump doesn't silently change
	// what gets provisioned.
	LabelTemplateVersion = "railgrid.ai/template-version"
	// LabelCategory lets the catalog UI render filter chips.
	LabelCategory = "railgrid.ai/category"
	// LabelCloud is the target cloud (aws/gcp/azure/k8s/...) — used
	// for credential schema validation and filtering.
	LabelCloud = "railgrid.ai/cloud"

	AnnotationDisplayName  = "railgrid.ai/display-name"
	AnnotationDescription  = "railgrid.ai/description"
	AnnotationIconURL      = "railgrid.ai/icon-url"
	AnnotationSampleValues = "railgrid.ai/sample-values"
	// AnnotationView is the JSON-encoded TemplateView the portal uses to
	// render instances of this template. See TemplateView for the shape.
	AnnotationView = "railgrid.ai/view"

	// LabelTenant is set on every instance CR + the credentials Secret
	// the provider creates on the user's behalf, so list operations
	// can be scoped per-tenant via a label selector. The value is the
	// tenant kcp workspace path (e.g. root:railgrid:orgs:{uuid}).
	LabelTenant = "railgrid.ai/tenant"
	// LabelUser records the User CR name of the human who provisioned
	// the instance. Audit-only — never used for authz.
	LabelUser = "railgrid.ai/user"
	// LabelTemplate records which template (by Name) produced the
	// instance, so reverse-lookups don't require parsing the CR's
	// APIVersion/Kind back into a template name.
	LabelTemplate = "railgrid.ai/template"
	// LabelManagedBy is set on the per-tenant namespace and any
	// helper resources the provider creates in central kro.
	LabelManagedBy     = "railgrid.ai/managed-by"
	ManagedByValue     = "infrastructure-provider"
	ManagedByNamespace = "railgrid-tenants"
)

// RGDGroupVersionResource is the kro upstream RGD type expressed as a plain
// GVR. The provider reads RGDs via the dynamic client so we don't take a
// runtime dependency on the kro Go module.
var RGDGroupVersionResource = schema.GroupVersionResource{
	Group:    "kro.run",
	Version:  "v1alpha1",
	Resource: "resourcegraphdefinitions",
}
