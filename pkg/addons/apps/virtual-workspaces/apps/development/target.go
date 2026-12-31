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

package development

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// Target is a project's development sandbox: the Instance of its Template
// that its development binding names, and the Template's components. Its
// JSON field names are kept stable for the console.
type Target struct {
	EnvironmentName string
	BindingName     string
	Provider        string
	ResourceName    string
	templateName    string

	// Resource, Kind and APIVersion are the Instance's.
	Resource   string `json:"Resource,omitempty"`
	Kind       string `json:"Kind,omitempty"`
	APIVersion string `json:"APIVersion,omitempty"`

	// Components maps each development component to its contract.
	Components map[string]templateinfo.Component `json:"Components,omitempty"`

	// PreviewAccessModes is set when the Template's access input is the
	// platform's, which the project's preview policy sets.
	PreviewAccessModes []string `json:"previewAccessModes,omitempty"`

	// Addon reports whether the Template runs a Railgrid add-on (serving kcp
	// over end-to-end TLS rather than a browser preview).
	Addon bool `json:"addon,omitempty"`
}

// sortedComponents is the component names in a stable order.
func (t Target) sortedComponents() []string {
	names := make([]string, 0, len(t.Components))
	for name := range t.Components {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// componentWorkspacePathSummary renders the component → directory map for
// error messages ("api → api/, web → web/").
func (t Target) componentWorkspacePathSummary() string {
	parts := make([]string, 0, len(t.Components))
	for _, name := range t.sortedComponents() {
		wp := path.Clean(strings.TrimSpace(t.Components[name].WorkspacePath))
		if wp == "." {
			parts = append(parts, name+" → the workspace root")
			continue
		}
		parts = append(parts, name+" → "+wp+"/")
	}
	return strings.Join(parts, ", ")
}

// developmentBinding is the project's development binding, or nil.
func developmentBinding(p *appsv1alpha1.Project) *appsv1alpha1.ProjectProviderBindingSpec {
	if p == nil {
		return nil
	}
	for i := range p.Spec.Environments {
		env := &p.Spec.Environments[i]
		for j := range env.Bindings {
			if bindings.IsDevelopment(env.Name, env.Bindings[j]) && env.Bindings[j].Kind == appsv1alpha1.ProjectBindingKindProviderResource {
				return &env.Bindings[j]
			}
		}
	}
	return nil
}

// developmentInstanceName is the name of the project's development Instance,
// or "" when it has no development binding.
func developmentInstanceName(p *appsv1alpha1.Project) string {
	binding := developmentBinding(p)
	if binding == nil {
		return ""
	}
	values, err := bindings.Values(*binding)
	if err != nil {
		return ""
	}
	return bindings.ResourceName(p, *binding, values)
}

// resolveTarget is the project's development target, with the Template's
// components read live, so a Template update applies without a Project
// write. A project with no Template has no development environment.
func resolveTarget(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (Target, error) {
	if p == nil {
		return Target{}, fmt.Errorf("project is nil")
	}
	if p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" {
		return Target{}, verbs.BadRequest("project has no development template yet — select one first")
	}
	info, err := templateinfo.Read(ctx, reader, p.Spec.Template.Name)
	if err != nil {
		return Target{}, verbs.BadRequest("read project template %q: %v", p.Spec.Template.Name, err)
	}
	// A Template without development components never reaches the sandbox
	// paths: they would mishandle an Instance that is not a sandbox.
	if len(info.Components) == 0 {
		return Target{}, verbs.BadRequest("project template %q no longer declares development components", info.Name)
	}
	name := developmentInstanceName(p)
	if name == "" {
		return Target{}, verbs.BadRequest("project has no development environment yet")
	}
	return Target{
		EnvironmentName:    bindings.DevelopmentEnvironment,
		BindingName:        bindings.DevelopmentBinding,
		Provider:           bindings.DevelopmentProvider,
		Resource:           templateinfo.InstanceResource,
		Kind:               templateinfo.InstanceKind,
		APIVersion:         templateinfo.InstanceAPIVersion,
		ResourceName:       name,
		templateName:       info.Name,
		Components:         info.Components,
		PreviewAccessModes: append([]string(nil), info.PreviewAccessModes...),
		Addon:              info.Addon,
	}, nil
}

// errInstanceReplacing is a development Instance that is being replaced: a
// template switch reuses the name, and the old one may still be visible
// while its finalizers remove the old runtime.
var errInstanceReplacing = errors.New("development instance is being replaced")

// readInstance reads the target's Instance.
func readInstance(ctx context.Context, reader client.Reader, target Target) (*unstructured.Unstructured, error) {
	instance := &unstructured.Unstructured{}
	instance.SetAPIVersion(target.APIVersion)
	instance.SetKind(target.Kind)
	if err := reader.Get(ctx, client.ObjectKey{Name: target.ResourceName}, instance); err != nil {
		return nil, err
	}
	return instance, nil
}

// validateInstance checks the Instance is there, is not on its way out and
// runs the target's Template, so a missing one is a clear 404 rather than an
// error from the far end.
func validateInstance(ctx context.Context, reader client.Reader, target Target) error {
	instance, err := readInstance(ctx, reader, target)
	if err != nil {
		return err
	}
	if instance.GetDeletionTimestamp() != nil {
		return fmt.Errorf("%w: %q is still terminating", errInstanceReplacing, target.ResourceName)
	}
	if target.templateName != "" {
		templateName, _, err := unstructured.NestedString(instance.Object, "spec", "template")
		if err != nil {
			return fmt.Errorf("read development instance %q template: %w", target.ResourceName, err)
		}
		if templateName != "" && templateName != target.templateName {
			return fmt.Errorf("%w: %q is waiting for template %q", errInstanceReplacing, target.ResourceName, target.templateName)
		}
	}
	return nil
}

// runtimeTargetError is what a failure to reach the target is answered with.
func runtimeTargetError(err error) *verbs.Error {
	var verr *verbs.Error
	switch {
	case errors.As(err, &verr):
		return verr
	case errors.Is(err, errOperationTargetChanged):
		return operationConflict()
	default:
		if mapped := verbs.AsError(err); mapped.Status == http.StatusNotFound || mapped.Status == http.StatusForbidden {
			return mapped
		}
		return verbs.Errorf(http.StatusConflict, "RuntimeNotReady", "%s", err.Error())
	}
}
