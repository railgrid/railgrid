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

package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// Templates reads the catalog: the Template an Instance names in
// spec.template, never one a request field picks.
type Templates interface {
	// DataPlane is the Template's spec.dataPlane, the contract its verbs
	// resolve against: nil when it declares none, an error when there is no
	// such Template.
	DataPlane(ctx context.Context, template string) (*infrav1alpha1.TemplateDataPlane, error)
	// Development is the Template's spec.development component of that
	// name. Exec reads its image and working directory from there, so a
	// caller cannot pick either.
	Development(ctx context.Context, template, component string) (*infrav1alpha1.TemplateDevelopmentComponent, error)
}

var templateGVR = schema.GroupVersionResource{
	Group:    infrav1alpha1.GroupName,
	Version:  infrav1alpha1.Version,
	Resource: "templates",
}

// templates reads Templates in the add-on's own workspace, as the add-on.
// They are the add-on's, so its credential is the right one; the caller's
// access was decided on the Instance. Nothing is cached: the set is tiny and
// a stale contract would mis-route a verb.
type templates struct {
	client dynamic.NamespaceableResourceInterface
}

// NewTemplates reads the catalog through client, which addresses the
// add-on's own workspace.
func NewTemplates(client dynamic.Interface) Templates {
	return templates{client: client.Resource(templateGVR)}
}

func (g templates) DataPlane(ctx context.Context, templateName string) (*infrav1alpha1.TemplateDataPlane, error) {
	tmpl, err := g.templateByName(ctx, templateName)
	if err != nil {
		return nil, err
	}
	return dataPlaneFromTemplate(tmpl)
}

func (g templates) Development(ctx context.Context, templateName, component string) (*infrav1alpha1.TemplateDevelopmentComponent, error) {
	component = strings.TrimSpace(component)
	if component == "" {
		return nil, fmt.Errorf("component is required")
	}
	tmpl, err := g.templateByName(ctx, templateName)
	if err != nil {
		return nil, err
	}
	raw, found, err := unstructured.NestedMap(tmpl.Object, "spec", "development", "components", component)
	if err != nil {
		return nil, fmt.Errorf("template %q development component %q is malformed: %w", tmpl.GetName(), component, err)
	}
	if !found || len(raw) == 0 {
		return nil, fmt.Errorf("template %q has no development component %q", tmpl.GetName(), component)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("template %q development component %q re-encode: %w", tmpl.GetName(), component, err)
	}
	var development infrav1alpha1.TemplateDevelopmentComponent
	if err := json.Unmarshal(encoded, &development); err != nil {
		return nil, fmt.Errorf("template %q development component %q decode: %w", tmpl.GetName(), component, err)
	}
	return &development, nil
}

func (g templates) templateByName(ctx context.Context, name string) (*unstructured.Unstructured, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("instance names no template")
	}
	tmpl, err := g.client.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading template %q: %w", name, err)
	}
	return tmpl, nil
}

// dataPlaneFromTemplate extracts and decodes spec.dataPlane from a Template's
// unstructured form. Returns (nil, nil) when the template declares no data
// plane.
func dataPlaneFromTemplate(tmpl *unstructured.Unstructured) (*infrav1alpha1.TemplateDataPlane, error) {
	raw, found, err := unstructured.NestedMap(tmpl.Object, "spec", "dataPlane")
	if err != nil {
		return nil, fmt.Errorf("template %q spec.dataPlane is malformed: %w", tmpl.GetName(), err)
	}
	if !found || len(raw) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("template %q spec.dataPlane re-encode: %w", tmpl.GetName(), err)
	}
	var contract infrav1alpha1.TemplateDataPlane
	if err := json.Unmarshal(encoded, &contract); err != nil {
		return nil, fmt.Errorf("template %q spec.dataPlane decode: %w", tmpl.GetName(), err)
	}
	return &contract, nil
}
