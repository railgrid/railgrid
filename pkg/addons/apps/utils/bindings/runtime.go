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

package bindings

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// ConditionAccessReady is infrastructure's condition reporting whether the
// access gate can serve the access mode asked for.
const ConditionAccessReady = "AccessReady"

// FindBinding returns the provider-resource binding with the given environment
// and binding name, or nil when absent.
func FindBinding(p *appsv1alpha1.Project, environment, bindingName string) *appsv1alpha1.ProjectProviderBindingSpec {
	if p == nil {
		return nil
	}
	for i := range p.Spec.Environments {
		env := &p.Spec.Environments[i]
		if strings.TrimSpace(env.Name) != environment {
			continue
		}
		for j := range env.Bindings {
			b := &env.Bindings[j]
			if strings.TrimSpace(b.Name) == bindingName && b.Kind == appsv1alpha1.ProjectBindingKindProviderResource && b.ResourceRef != nil {
				return b
			}
		}
	}
	return nil
}

// FindProductionBinding returns the Project's production provider-resource
// binding, or nil when the project has not been promoted.
func FindProductionBinding(p *appsv1alpha1.Project) *appsv1alpha1.ProjectProviderBindingSpec {
	return FindBinding(p, ProductionEnvironment, ProductionBinding)
}

// ProductionDesiredAccess returns the access mode the production Instance is
// asked for, matching what the Project reconciler lays on.
func ProductionDesiredAccess(p *appsv1alpha1.Project, b *appsv1alpha1.ProjectProviderBindingSpec) string {
	if access, ok := PublishingAccess(p); ok {
		return access
	}
	if b != nil {
		values, _ := Values(*b)
		if access, _ := values[AccessField].(string); access == AccessPrivate {
			return AccessPrivate
		}
	}
	return AccessPublic
}

// ObservedAccess reads spec.values.access from an Instance, defaulting to
// AccessPublic when absent or empty.
func ObservedAccess(instance *unstructured.Unstructured) string {
	if instance == nil {
		return AccessPublic
	}
	observed, found, _ := unstructured.NestedString(instance.Object, "spec", "values", AccessField)
	if !found || observed == "" {
		return AccessPublic
	}
	return observed
}

// AccessUnavailable reads the AccessReady condition and returns its message
// (or reason) with true when the gate cannot serve the requested access.
func AccessUnavailable(instance *unstructured.Unstructured) (string, bool) {
	if instance == nil {
		return "", false
	}
	conditions, _, _ := unstructured.NestedSlice(instance.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok || cond["type"] != ConditionAccessReady || cond["status"] != "False" {
			continue
		}
		message, _ := cond["message"].(string)
		if message = strings.TrimSpace(message); message == "" {
			message, _ = cond["reason"].(string)
		}
		return message, true
	}
	return "", false
}

// PublishingMode reports whether the production app is published and its
// publishing mode label ("public", "restricted", or "private").
func PublishingMode(p *appsv1alpha1.Project, desiredAccess string, hasGrants bool) (published bool, mode string) {
	if desiredAccess == AccessPublic {
		return true, "public"
	}
	if p != nil {
		switch p.Spec.Sharing.Publishing.Mode {
		case appsv1alpha1.ProjectSharingModeShared, appsv1alpha1.ProjectSharingModePublic:
			return true, "restricted"
		}
	}
	if hasGrants {
		return true, "restricted"
	}
	return false, "private"
}

// InstanceReady reports whether an Instance reports Ready via its Ready
// condition (falling back to status.phase == "Ready").
func InstanceReady(instance *unstructured.Unstructured) bool {
	if instance == nil {
		return false
	}
	if status, ok := ConditionStatus(instance, "Ready"); ok {
		return strings.EqualFold(status, "True")
	}
	return strings.EqualFold(Phase(instance), "Ready")
}

// InstanceURL reads the trimmed status.url from an Instance.
func InstanceURL(instance *unstructured.Unstructured) string {
	if instance == nil {
		return ""
	}
	raw, _, _ := unstructured.NestedString(instance.Object, "status", "url")
	return strings.TrimSpace(raw)
}
