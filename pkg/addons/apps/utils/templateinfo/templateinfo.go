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
// run in, the production inputs a release fills, and whether the Template's
// URL has an access input the add-on may set. It reads the Template
// unstructured, as the add-on, through the export's claim on templates.
package templateinfo

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

// The kind every Template's Instances are, whatever the Template.
const (
	InstanceAPIVersion = "infrastructure.railgrid.ai/v1alpha1"
	InstanceKind       = "Instance"
	InstanceResource   = "instances"
	templateKind       = "Template"
)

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
	info := Info{Name: obj.GetName()}
	schema, found, err := unstructured.NestedMap(obj.Object, "spec", "schema")
	if err != nil {
		return Info{}, fmt.Errorf("template %q spec.schema is malformed: %w", info.Name, err)
	}
	if found {
		info.ProductionSchema = schema
		info.PreviewAccessModes = PreviewAccessModes(schema)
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
