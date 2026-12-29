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
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// Desired values win, maps merge, and what the serving add-on computed and
// the binding does not mention stays. Neither input changes.
func TestMergeValues(t *testing.T) {
	observed := map[string]any{"fqdn": "a.example", "image": "old", "resources": map[string]any{"cpu": "1", "memory": "1Gi"}}
	desired := map[string]any{"image": "new", "resources": map[string]any{"memory": "2Gi"}}
	got := MergeValues(observed, desired)
	want := map[string]any{"fqdn": "a.example", "image": "new", "resources": map[string]any{"cpu": "1", "memory": "2Gi"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if observed["image"] != "old" || observed["resources"].(map[string]any)["memory"] != "1Gi" {
		t.Errorf("observed was changed: %v", observed)
	}
}

// Live statuses replace existing ones by name and keep their own order, so
// the same pass always writes the same status.
func TestMergeEnvironmentStatuses(t *testing.T) {
	existing := []appsv1alpha1.ProjectEnvironmentStatus{{Name: "staging", Phase: "Ready"}, {Name: "development", Phase: "Pending"}}
	live := []appsv1alpha1.ProjectEnvironmentStatus{{Name: "development", Phase: "Ready"}, {Name: "production"}, {Name: "preview"}}
	for range 20 {
		got := MergeEnvironmentStatuses(existing, live)
		var names []string
		for _, s := range got {
			names = append(names, s.Name+"="+s.Phase)
		}
		if fmt.Sprint(names) != "[staging=Ready development=Ready production= preview=]" {
			t.Fatalf("got %v", names)
		}
	}
}

func TestDesiredNeedsATemplateAndAName(t *testing.T) {
	p := &appsv1alpha1.Project{}
	p.Name, p.UID = "shop", "uid"
	binding := appsv1alpha1.ProjectProviderBindingSpec{Name: "dev", ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances"}}
	if _, _, err := Desired(p, binding); !IsInvalid(err) {
		t.Fatalf("a project with no template: %v", err)
	}
	p.Spec.Template = &appsv1alpha1.ProjectTemplateSpec{Name: "application"}
	binding.Values = runtime.RawExtension{Raw: []byte(`{"size":"small"}`)}
	want, gvr, err := Desired(p, binding)
	if err != nil {
		t.Fatal(err)
	}
	if want.GetName() != "shop-dev" || gvr.Resource != "instances" {
		t.Errorf("name %s, resource %s", want.GetName(), gvr.Resource)
	}
	if size, _, _ := unstructured.NestedString(want.Object, "spec", "values", "size"); size != "small" {
		t.Errorf("values %v", want.Object["spec"])
	}
}

// Sign-in settings come from the Project; a binding that never had them gets
// none while sign-in is off.
func TestWithAuthentication(t *testing.T) {
	p := &appsv1alpha1.Project{}
	p.UID = "uid"
	binding := appsv1alpha1.ProjectProviderBindingSpec{
		Name: "dev", Provider: DevelopmentProvider, Kind: appsv1alpha1.ProjectBindingKindProviderResource,
		ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{Resource: "instances"},
		Values:      runtime.RawExtension{Raw: []byte(`{"railgridAuthAppID":"forged"}`)},
	}
	off, err := WithAuthentication(p, "development", binding)
	if err != nil || string(off.Values.Raw) != `{"railgridAuthAppID":"forged"}` {
		t.Fatalf("sign-in off: %s %v", off.Values.Raw, err)
	}
	p.Spec.Authentication.Enabled = true
	on, err := WithAuthentication(p, "development", binding)
	if err != nil {
		t.Fatal(err)
	}
	values, _ := Values(on)
	if values[AuthAppIDField] != "uid/development" || values[AuthEnabledField] != true {
		t.Errorf("sign-in on: %v", values)
	}
}

func TestSharedProductionRuntimeHelpers(t *testing.T) {
	rawPrivate, _ := runtime.RawExtension{Raw: []byte(`{"access":"private"}`)}, error(nil)
	p := &appsv1alpha1.Project{
		Spec: appsv1alpha1.ProjectSpec{
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: ProductionEnvironment,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name:     ProductionBinding,
					Provider: DevelopmentProvider,
					Kind:     appsv1alpha1.ProjectBindingKindProviderResource,
					ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{
						APIVersion: "infrastructure.railgrid.ai/v1alpha1",
						Kind:       "Instance",
						Resource:   "instances",
						Name:       "shop-prod",
					},
					Values: rawPrivate,
				}},
			}},
		},
	}

	b := FindProductionBinding(p)
	if b == nil || b.Name != ProductionBinding {
		t.Fatalf("expected production binding, got %+v", b)
	}
	if got := ProductionDesiredAccess(p, b); got != AccessPrivate {
		t.Fatalf("expected desired access private from binding values, got %q", got)
	}
	p.Spec.Sharing.Publishing.Mode = appsv1alpha1.ProjectSharingModePublic
	if got := ProductionDesiredAccess(p, b); got != AccessPublic {
		t.Fatalf("expected desired access public from publishing policy, got %q", got)
	}
	if pub, mode := PublishingMode(p, AccessPublic, false); !pub || mode != "public" {
		t.Fatalf("unexpected public PublishingMode: %v %q", pub, mode)
	}
	p.Spec.Sharing.Publishing.Mode = appsv1alpha1.ProjectSharingModePrivate
	if pub, mode := PublishingMode(p, AccessPrivate, false); pub || mode != "private" {
		t.Fatalf("unexpected private PublishingMode: %v %q", pub, mode)
	}
	if pub, mode := PublishingMode(p, AccessPrivate, true); !pub || mode != "restricted" {
		t.Fatalf("unexpected granted PublishingMode: %v %q", pub, mode)
	}

	inst := &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{
			"phase": "Pending",
			"url":   "  https://shop.example.com  ",
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True"},
				map[string]any{"type": ConditionAccessReady, "status": "False", "reason": "GateDown"},
			},
		},
	}}
	if got := ObservedAccess(inst); got != AccessPublic {
		t.Fatalf("expected default observed access public, got %q", got)
	}
	if got := InstanceURL(inst); got != "https://shop.example.com" {
		t.Fatalf("unexpected InstanceURL %q", got)
	}
	if !InstanceReady(inst) {
		t.Fatal("expected InstanceReady true when Ready condition is True")
	}
	if msg, unavailable := AccessUnavailable(inst); !unavailable || msg != "GateDown" {
		t.Fatalf("expected AccessUnavailable (GateDown, true), got (%q, %v)", msg, unavailable)
	}
}
