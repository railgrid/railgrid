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

// Package templateinfo is what the apps add-on reads off an infrastructure
// Template: the development components a project's files are routed to and
// run in, the production inputs a release fills, whether the Template's
// URL has an access input the add-on may set, and what the Template declares
// it provides. It reads the Template unstructured, as the add-on, through the
// export's claim on templates.
package templateinfo

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// The kind every Template's Instances are, whatever the Template.
const (
	InstanceAPIVersion = "infrastructure.railgrid.ai/v1alpha1"
	InstanceKind       = "Instance"
	InstanceResource   = "instances"
	templateKind       = "Template"
)

// AddonServingInput is the input the infrastructure add-on stamps a Railgrid
// add-on's serving certificate into. A Template whose schema declares it runs
// an add-on kcp reaches (the infrastructure Instance controller recognises it
// by the same input), whatever the Template is called: the add-on Templates
// are "addon", "addon-database" and "addon-backend", and an operator may add
// others.
const AddonServingInput = "railgridAddonServingSecret"

// DatabaseInput is the object input of a Template that runs a relational
// database of its own for each Instance; its size field picks the storage.
// What a Template provides is its spec.provides, not this input: the input
// is read only for the sizes a request may ask for.
const DatabaseInput = "database"

// ImmutableInputsAnnotation lists, comma separated, the production inputs
// that cannot change once a production Instance exists.
const ImmutableInputsAnnotation = "railgrid.ai/immutable-inputs"

// Component is one development component: where its source is and what runs
// it in the sandbox.
type Component struct {
	// WorkspacePath is the working-copy directory whose files are this
	// component's ("." is the whole working copy).
	WorkspacePath string `json:"workspacePath"`
	// Toolchain is the component's development runtime, from the Template's
	// ${railgrid.devImage.<toolchain>} token ("node"); empty when it declares
	// none.
	Toolchain string `json:"toolchain,omitempty"`
	// StartCommand is what the sandbox runs for the component.
	StartCommand string `json:"startCommand,omitempty"`
	// Port is the named port the component serves on; empty serves nothing.
	Port string `json:"port,omitempty"`
	// ImageInput is the production input the component's built image feeds;
	// empty when it builds no image.
	ImageInput string `json:"imageInput,omitempty"`
}

// Info is what the add-on reads off one Template.
type Info struct {
	Name string
	// ProductionSchema is the Template's production inputs.
	ProductionSchema map[string]any
	// PreviewAccessModes is set when the Template's access input is the
	// platform's private/public one, which the add-on sets from a project's
	// sharing policy.
	PreviewAccessModes []string
	// ImmutableProductionInputs are inputs that cannot change once a
	// production Instance exists, sorted.
	ImmutableProductionInputs []string
	// Components are the development components; empty when the Template
	// declares no development.
	Components map[string]Component
	// BuildWorkflowPath is the repository workflow that builds the
	// production images, when the Template names one.
	BuildWorkflowPath string
	// Addon is a Template whose Instances run a Railgrid add-on: its schema
	// declares AddonServingInput, which is what the infrastructure Instance
	// controller acts on. The infrastructure API refuses a Template whose
	// spec.provides says otherwise (compute AddonServer exactly when the
	// schema declares the input), so Addon and Provides agree.
	Addon bool
	// DatabaseSizes are the sizes the Template's database input takes;
	// empty when it has no such input.
	DatabaseSizes []string
	// Provides is what the Template declares it provides; nil when it
	// declares nothing.
	Provides *Provides
}

// Provides is a Template's spec.provides as the add-on shows it, to people
// in the catalog and to the planning model: each list holds values of the
// infrastructure API's closed vocabularies only, in the vocabulary's order.
// A value outside the vocabulary (a Template that never passed the API's
// validation) is dropped rather than passed on, so nothing but those enums
// reaches a prompt.
type Provides struct {
	Persistence   []infrav1alpha1.PersistenceName   `json:"persistence"`
	Compute       []infrav1alpha1.ComputeName       `json:"compute"`
	UserInterface []infrav1alpha1.UserInterfaceName `json:"userInterface"`
}

// HasCompute reports whether p declares name; a nil p declares nothing.
func (p *Provides) HasCompute(name infrav1alpha1.ComputeName) bool {
	return p != nil && slices.Contains(p.Compute, name)
}

// readProvides reads spec.provides; nil when the Template declares none.
func readProvides(obj *unstructured.Unstructured) *Provides {
	if _, found, _ := unstructured.NestedMap(obj.Object, "spec", "provides"); !found {
		return nil
	}
	return &Provides{
		Persistence:   vocabularyList(obj, "persistence", infrav1alpha1.PersistenceNames),
		Compute:       vocabularyList(obj, "compute", infrav1alpha1.ComputeNames),
		UserInterface: vocabularyList(obj, "userInterface", infrav1alpha1.UserInterfaceNames),
	}
}

// vocabularyList is the names of spec.provides.<field> that vocabulary
// holds, each once, in vocabulary order; never nil, so an empty list is
// shown as one.
func vocabularyList[N ~string](obj *unstructured.Unstructured, field string, vocabulary []N) []N {
	entries, _, _ := unstructured.NestedSlice(obj.Object, "spec", "provides", field)
	declared := map[N]bool{}
	for _, raw := range entries {
		entry, _ := raw.(map[string]any)
		name, _ := entry["name"].(string)
		declared[N(name)] = true
	}
	out := []N{}
	for _, value := range vocabulary {
		if declared[value] {
			out = append(out, value)
		}
	}
	return out
}

// Read reads the Template name as reader sees it.
func Read(ctx context.Context, reader client.Reader, name string) (Info, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Info{}, fmt.Errorf("template name is required")
	}
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(InstanceAPIVersion)
	obj.SetKind(templateKind)
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, obj); err != nil {
		return Info{}, err
	}
	return FromUnstructured(obj)
}

// FromUnstructured reads Info off a Template.
func FromUnstructured(obj *unstructured.Unstructured) (Info, error) {
	if obj == nil {
		return Info{}, fmt.Errorf("template is nil")
	}
	info := Info{Name: obj.GetName(), Provides: readProvides(obj)}
	schema, found, err := unstructured.NestedMap(obj.Object, "spec", "schema")
	if err != nil {
		return Info{}, fmt.Errorf("template %q spec.schema is malformed: %w", info.Name, err)
	}
	if found {
		info.ProductionSchema = schema
		info.PreviewAccessModes = PreviewAccessModes(schema)
		_, info.Addon, _ = unstructured.NestedFieldNoCopy(schema, "properties", AddonServingInput)
		sizes, _, _ := unstructured.NestedSlice(schema, "properties", DatabaseInput, "properties", "size", "enum")
		for _, size := range sizes {
			if s, ok := size.(string); ok {
				info.DatabaseSizes = append(info.DatabaseSizes, s)
			}
		}
	}
	for _, path := range strings.Split(obj.GetAnnotations()[ImmutableInputsAnnotation], ",") {
		if path = strings.TrimSpace(path); path != "" {
			info.ImmutableProductionInputs = append(info.ImmutableProductionInputs, path)
		}
	}
	sort.Strings(info.ImmutableProductionInputs)

	components, found, err := unstructured.NestedMap(obj.Object, "spec", "development", "components")
	if err != nil {
		return Info{}, fmt.Errorf("template %q spec.development is malformed: %w", info.Name, err)
	}
	if found && len(components) > 0 {
		info.Components = make(map[string]Component, len(components))
		for name, raw := range components {
			comp, ok := raw.(map[string]any)
			if !ok {
				return Info{}, fmt.Errorf("template %q development component %q is malformed", info.Name, name)
			}
			workspacePath, _ := comp["workspacePath"].(string)
			if workspacePath = strings.TrimSpace(workspacePath); workspacePath == "" {
				// The Template's own default: the component's directory is
				// its name.
				workspacePath = name
			}
			devImage, _ := comp["devImage"].(string)
			startCommand, _ := comp["startCommand"].(string)
			port, _ := comp["port"].(string)
			imageInput, _ := comp["imageInput"].(string)
			info.Components[name] = Component{
				WorkspacePath: workspacePath,
				Toolchain:     Toolchain(devImage),
				StartCommand:  strings.TrimSpace(startCommand),
				Port:          strings.TrimSpace(port),
				ImageInput:    strings.TrimSpace(imageInput),
			}
		}
	}
	workflowPath, _, _ := unstructured.NestedString(obj.Object, "spec", "development", "build", "workflowPath")
	info.BuildWorkflowPath = strings.TrimSpace(workflowPath)
	return info, nil
}

// SortedComponents is the component names, sorted.
func (i Info) SortedComponents() []string {
	names := make([]string, 0, len(i.Components))
	for name := range i.Components {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ImageComponents returns the Template's declared development components that
// have a non-empty imageInput, sorted by component name.
func (i Info) ImageComponents() []bindings.PublishedComponent {
	var comps []bindings.PublishedComponent
	for _, name := range i.SortedComponents() {
		input := strings.TrimSpace(i.Components[name].ImageInput)
		if input == "" {
			continue
		}
		comps = append(comps, bindings.PublishedComponent{Name: name, ImageInput: input})
	}
	return comps
}

// PublishedComponents returns the image inputs a published-image project feeds:
// the Template's declared development components with an imageInput (sorted by
// component name), or, for a production-only Template without development
// components, matching image inputs from its production schema.
func PublishedComponents(info Info, pub *appsv1alpha1.ProjectPublishedSpec) []bindings.PublishedComponent {
	if comps := info.ImageComponents(); len(comps) > 0 {
		return comps
	}
	props, _ := info.ProductionSchema["properties"].(map[string]any)
	seen := map[string]struct{}{}
	var keys []string
	if pub != nil {
		for k := range pub.Images {
			if k = strings.TrimSpace(k); k != "" {
				if _, ok := seen[k]; !ok {
					seen[k] = struct{}{}
					keys = append(keys, k)
				}
			}
		}
		if strings.TrimSpace(pub.Image) != "" {
			if _, ok := seen[bindings.DefaultPublishedImageInput]; !ok {
				seen[bindings.DefaultPublishedImageInput] = struct{}{}
				keys = append(keys, bindings.DefaultPublishedImageInput)
			}
		}
	}
	sort.Strings(keys)
	var comps []bindings.PublishedComponent
	for _, k := range keys {
		if len(props) > 0 {
			if _, ok := props[k]; !ok {
				continue
			}
		}
		comps = append(comps, bindings.PublishedComponent{Name: k, ImageInput: k})
	}
	return comps
}

// devImageTokenPrefix is the infrastructure add-on's token for a
// platform-managed development image; the Template's schema makes the
// toolchain exactly the token's suffix.
const devImageTokenPrefix = "${railgrid.devImage."

// Toolchain is the toolchain a devImage token names
// ("${railgrid.devImage.node}" is "node"); "" for anything else.
func Toolchain(devImage string) string {
	devImage = strings.TrimSpace(devImage)
	if !strings.HasPrefix(devImage, devImageTokenPrefix) || !strings.HasSuffix(devImage, "}") {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(devImage, devImageTokenPrefix), "}")
}

// PreviewAccessModes is the access modes a Template's production schema
// offers, when its access input is a string enum with both private and
// public; nil otherwise, and the add-on leaves the input alone.
func PreviewAccessModes(schema map[string]any) []string {
	properties, _ := schema["properties"].(map[string]any)
	access, _ := properties[bindings.AccessField].(map[string]any)
	if access["type"] != "string" {
		return nil
	}
	enum, _ := access["enum"].([]any)
	found := map[string]bool{}
	for _, candidate := range enum {
		if value, ok := candidate.(string); ok {
			found[strings.TrimSpace(value)] = true
		}
	}
	if !found[bindings.AccessPrivate] || !found[bindings.AccessPublic] {
		return nil
	}
	return []string{bindings.AccessPrivate, bindings.AccessPublic}
}
