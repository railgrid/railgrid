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
)

const (
	// BoundAnnotation is set to "true" on an Addon served by the extensions
	// virtual workspace when the workspace it was read through has bound it.
	BoundAnnotation = "extensions.railgrid.ai/bound"

	// AddonLabel marks the kcp APIBinding a workspace holds for an add-on
	// with that add-on's name.
	AddonLabel = "extensions.railgrid.ai/addon"

	// LogoMaxLength is the maximum byte length of AddonSpec.Logo, matching
	// the kubebuilder MaxLength marker on AddonSpec.Logo.
	LogoMaxLength = 131072

	// LogoPattern is the validation regex for AddonSpec.Logo, matching the
	// kubebuilder Pattern marker on AddonSpec.Logo.
	LogoPattern = `^data:image/(png|jpeg|webp|svg\+xml);base64,[A-Za-z0-9+/=]+$`
)

// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="DisplayName",type="string",JSONPath=".spec.displayName"
// +kubebuilder:printcolumn:name="Export",type="string",JSONPath=".spec.export.name"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Addon is an add-on's contract with the workspaces that use it: how it is
// presented, and which APIExport binding it brings. It lives in the add-on
// workspace next to that APIExport and is edited by the add-on's authors.
//
// The hub creates it together with the add-on workspace; there is one per
// add-on workspace, named after it. An Addon is offered to the workspaces of
// its organization once the APIExport it names exists.
type Addon struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              AddonSpec `json:"spec,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AddonList is a list of Addons.
type AddonList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Addon `json:"items"`
}

// AddonSpec is the contract.
type AddonSpec struct {
	// DisplayName is the add-on's name in the catalog.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName"`

	// Description says what the add-on does, in a sentence or two.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description,omitempty"`

	// Logo is the add-on's logo as a data: URI holding a PNG, JPEG, WebP or
	// SVG image. It is inline so that showing a catalog never fetches from
	// an address the add-on's author chose.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=131072
	// +kubebuilder:validation:Pattern=`^data:image/(png|jpeg|webp|svg\+xml);base64,[A-Za-z0-9+/=]+$`
	Logo string `json:"logo,omitempty"`

	// DocsURL links to the add-on's documentation.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://`
	DocsURL string `json:"docsURL,omitempty"`

	// Release is the version of the add-on build that published this spec:
	// what the platform's managers see it run. The add-on SDK writes its
	// binary's version here as the build stamped it, a release tag
	// ("v0.4.6") or not ("v0.4.6-3-gabc123-dirty", "local"); unset, the
	// build carries no version (the SDK's default, "dev").
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Release string `json:"release,omitempty"`

	// Export is the APIExport a workspace binds to use the add-on. It must
	// be in the same workspace as the Addon. Unset, the add-on is a draft
	// and is not offered.
	//
	// +optional
	Export *AddonExport `json:"export,omitempty"`

	// UI is the add-on's part of the portal. Unset, the add-on has none and
	// is used through its API alone.
	//
	// It runs as trusted code in the portal, with the signed-in user's
	// access. A core add-on's is loaded for everyone. An organization's own
	// is loaded only where the platform allows it (the hub's
	// --organization-addon-ui), for its authors, and for the members of a
	// workspace whose admin approved the build (AddonBinding spec.ui).
	//
	// +optional
	UI *AddonUI `json:"ui,omitempty"`

	// Requires names the add-ons this one builds on: it reads or calls
	// their APIs, as itself, in the workspaces that bind it. A workspace
	// binds it only where every non-optional one of them is bound, and unbinds
	// none of those while it is bound; optional requirements are used when
	// present and skipped gracefully when absent.
	//
	// Its APIExport claims what it uses of theirs; init binds each of them
	// in the add-on's own workspace, which is where those claims learn the
	// identity of the APIExport they name.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Requires []AddonRequirement `json:"requires,omitempty"`
}

// AddonRequirement names an add-on as the required one's organization knows
// it: a core add-on by its name, another of the organization's own by its
// workspace's.
type AddonRequirement struct {
	// Name is the required add-on's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Optional marks this requirement as an optional capability: workspaces
	// may bind and unbind the add-on independently of this capability, and
	// init/hub tolerate its absence when it is not installed on the platform.
	//
	// +optional
	Optional bool `json:"optional,omitempty"`
}

// AddonUI says which API of the add-on's export serves its micro-frontend: a
// single script, main.js, that defines the custom element
// <railgrid-addon-{name}>. Each file is an object of the export's "ui"
// resource in Group and Version, read with a GET like any other:
//
//	/clusters/<add-on workspace>/apis/<group>/<version>/ui/main.js
//
// The add-on's workspace binds its own export for that. The portal loads
// the files from its own origin, which the hub reads from kcp: a core
// add-on's at /addons/{name}/, an organization's main.js
// alone at the address its AddonBinding's status.ui.script names.
//
// The element's name is the one the console's <script> element carries in
// its data-railgrid-element attribute, which the script reads from
// document.currentScript while it runs: it is <railgrid-addon-{name}> for a
// core add-on, and one per build for an organization's.
type AddonUI struct {
	// Group is the API group the export serves "ui" in.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Group string `json:"group"`
	// Version is the version of Group the export serves "ui" in.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Version string `json:"version"`

	// Section places the add-on in the console's workspace navigation ("work" or
	// "workspace"). When unset, core add-ons appear under workspace and
	// organization add-ons appear under work.
	//
	// +optional
	Section AddonUISection `json:"section,omitempty"`

	// ResourceRoutes say which of the add-on's pages shows one object of a
	// resource, so the portal can link an object an assistant names in a
	// reply (a resource citation) to the page that shows it.
	//
	// +optional
	// +listType=map
	// +listMapKey=resource
	// +kubebuilder:validation:MaxItems=32
	ResourceRoutes []AddonResourceRoute `json:"resourceRoutes,omitempty"`

	// Pages are the add-on's sections: the pages a person goes to by name
	// (its models, its repositories). The portal's navigation lists them
	// below the add-on, in this order. Unset, the navigation shows the
	// add-on alone, which opens its first page.
	//
	// +optional
	// +listType=map
	// +listMapKey=path
	// +kubebuilder:validation:MaxItems=12
	Pages []AddonPage `json:"pages,omitempty"`

	// Dock says the add-on has a dock: the console mounts its element over
	// every page of a workspace that has bound it, outside the page it shows,
	// so the element stays across navigation (a launcher, floating windows).
	// The element tells the two apart by the dock field of its context.
	//
	// +optional
	Dock bool `json:"dock,omitempty"`
}

// AddonUISection selects which section of the workspace navigation shows an add-on.
//
// +kubebuilder:validation:Enum=work;workspace
type AddonUISection string

const (
	// AddonUISectionWork places the add-on in the WORK navigation section.
	AddonUISectionWork AddonUISection = "work"
	// AddonUISectionWorkspace places the add-on in the WORKSPACE navigation section.
	AddonUISectionWorkspace AddonUISection = "workspace"
)

// AddonPage is one section of an add-on's pages, as the portal's navigation
// names it.
type AddonPage struct {
	// DisplayName is the section's name in the navigation.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	DisplayName string `json:"displayName"`
	// Path is the section's page below the add-on's own: "models". Every
	// page whose path starts with it belongs to the section.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_~-][A-Za-z0-9._~-]*(/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)*$`
	Path string `json:"path"`
	// FullBleed marks this section (and its nested sub-paths) as expecting
	// full-bleed viewport layout before the add-on bundle mounts, so the
	// console renders a neutral workbench skeleton instead of flashing
	// standard padded page chrome. Setting FullBleed on Pages[0] also applies
	// to the add-on root path (""), which opens the first page by convention.
	//
	// +optional
	FullBleed bool `json:"fullBleed,omitempty"`
}

// AddonResourceRoute is the page of one cluster-scoped resource of the
// export, in the route's Group and Version (defaulting to the UI's).
type AddonResourceRoute struct {
	// Group is the resource's API group. Unset, it is AddonUI.Group.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	Group string `json:"group,omitempty"`
	// Version is the resource's API version. Unset, it is AddonUI.Version.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Version string `json:"version,omitempty"`
	// Resource is the resource's plural name, as in its URL.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Resource string `json:"resource"`
	// PathTemplate is the page below the add-on's own, with {name} standing
	// for the object's name: "agents/{name}/config". Unset, it is
	// "<resource>/{name}".
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_~{}-][A-Za-z0-9._~{}-]*(/[A-Za-z0-9_~{}-][A-Za-z0-9._~{}-]*)*$`
	// +kubebuilder:validation:XValidation:rule="self.contains('{name}')",message="pathTemplate must contain {name}"
	PathTemplate string `json:"pathTemplate,omitempty"`
	// FullBleed marks resource detail pages matching this route as expecting
	// full-bleed viewport layout before the add-on bundle mounts. Because
	// {name} matches any single path segment, non-full-bleed sibling routes
	// under the same prefix (for example "<resource>/new") should use a
	// distinct top-level path or declare an explicit non-FullBleed AddonPage
	// entry, which takes precedence.
	//
	// +optional
	FullBleed bool `json:"fullBleed,omitempty"`
}

// AddonExport names an APIExport in the Addon's own workspace.
type AddonExport struct {
	// Name is the APIExport's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}
