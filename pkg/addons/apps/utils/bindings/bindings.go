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

// Package bindings is what a Project's bindings mean, with no client: the
// object each one asks for, how it is merged with what the serving add-on
// wrote, and how its status is read back. The Project reconciler converges
// with it, and the verbs that write bindings (set-template, promote) agree
// with the reconciler by using the same code.
package bindings

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// ProjectLabel attributes an Instance to its Project.
const ProjectLabel = "apps.ai.railgrid.ai/project"

// TemplateLabel attributes an Instance to its Template, the same label the
// infrastructure add-on groups Instances by.
const TemplateLabel = "railgrid.ai/template"

// Development is the binding of a project's development sandbox: binding
// DevelopmentBinding of environment DevelopmentEnvironment, served by
// DevelopmentProvider. The sandbox is an infrastructure Instance of the
// project's Template that the add-on owns.
const (
	DevelopmentEnvironment = "development"
	DevelopmentBinding     = "dev"
	DevelopmentProvider    = appsv1alpha1.Owner
)

// IsDevelopment reports whether binding is the development sandbox's.
func IsDevelopment(environment string, binding appsv1alpha1.ProjectProviderBindingSpec) bool {
	return strings.TrimSpace(environment) == DevelopmentEnvironment &&
		strings.TrimSpace(binding.Name) == DevelopmentBinding &&
		strings.TrimSpace(binding.Provider) == DevelopmentProvider
}

// SecretFilesField is a Template's secret-file slots: each names a Secret
// of the workspace the infrastructure add-on mounts into the Instance.
const SecretFilesField = "secretFiles"

// SetDevelopmentSecretFile names secret in the slot of p's development
// binding's secret files. It reports whether that changed p, and fails when
// p has no development binding.
func SetDevelopmentSecretFile(p *appsv1alpha1.Project, slot, secret string) (bool, error) {
	for i := range p.Spec.Environments {
		env := &p.Spec.Environments[i]
		for j := range env.Bindings {
			binding := &env.Bindings[j]
			if !IsDevelopment(env.Name, *binding) || binding.Kind != appsv1alpha1.ProjectBindingKindProviderResource {
				continue
			}
			values, err := Values(*binding)
			if err != nil {
				return false, err
			}
			files, _ := values[SecretFilesField].(map[string]any)
			if files == nil {
				files = map[string]any{}
			}
			if current, _ := files[slot].(string); current == secret {
				return false, nil
			}
			files[slot] = secret
			values[SecretFilesField] = files
			updated, err := withValues(*binding, values)
			if err != nil {
				return false, err
			}
			*binding = updated
			return true, nil
		}
	}
	return false, fmt.Errorf("project %s has no development sandbox", p.Name)
}

// DevelopmentSecretFile is the Secret named in the slot of p's development
// binding's secret files; empty when none is.
func DevelopmentSecretFile(p *appsv1alpha1.Project, slot string) string {
	for _, env := range p.Spec.Environments {
		for _, binding := range env.Bindings {
			if !IsDevelopment(env.Name, binding) {
				continue
			}
			values, err := Values(binding)
			if err != nil {
				return ""
			}
			files, _ := values[SecretFilesField].(map[string]any)
			secret, _ := files[slot].(string)
			return secret
		}
	}
	return ""
}

const (
	// AccessField is the Template input that decides who reaches an
	// Instance's URL. Templates that expose a URL declare it; templates that
	// expose none do not, so its absence is normal.
	AccessField = "access"
	// AccessPublic is anyone with the link.
	AccessPublic = "public"
	// AccessPrivate needs a sign-in and a grant on the Instance. The
	// workspace's people have one, so a private preview stays open to them.
	AccessPrivate = "private"
)

// NormalizePreviewSharingMode turns an empty or shared preview policy into
// private. An unknown value is returned as it is, for validation to refuse
// rather than to widen.
func NormalizePreviewSharingMode(mode appsv1alpha1.ProjectSharingMode) appsv1alpha1.ProjectSharingMode {
	switch mode {
	case appsv1alpha1.ProjectSharingModePublic:
		return appsv1alpha1.ProjectSharingModePublic
	case "", appsv1alpha1.ProjectSharingModePrivate, appsv1alpha1.ProjectSharingModeShared:
		return appsv1alpha1.ProjectSharingModePrivate
	default:
		return mode
	}
}

// PreviewAccess is the Project's preview policy as the Template's access
// input. Unset is private: a preview is work in progress, so exposing it has
// to be asked for.
func PreviewAccess(p *appsv1alpha1.Project) string {
	if p != nil && p.Spec.Sharing.Preview.Mode == appsv1alpha1.ProjectSharingModePublic {
		return AccessPublic
	}
	return AccessPrivate
}

// Production is the binding of a project's production deployment: binding
// ProductionBinding of environment ProductionEnvironment, which a promotion
// writes (virtual-workspaces/apps/release).
const (
	ProductionEnvironment = "production"
	ProductionBinding     = "prod"
)

// IsProduction reports whether binding is the production deployment's.
func IsProduction(environment string, binding appsv1alpha1.ProjectProviderBindingSpec) bool {
	return strings.TrimSpace(environment) == ProductionEnvironment &&
		strings.TrimSpace(binding.Name) == ProductionBinding &&
		strings.TrimSpace(binding.Provider) == DevelopmentProvider
}

// PublishingAccess is the Project's publishing policy as the Template's
// access input: public for public, private for shared and private. ok is
// false when no policy was set: the production binding's own access, which
// a first promotion writes private, stands.
func PublishingAccess(p *appsv1alpha1.Project) (access string, ok bool) {
	if p == nil {
		return "", false
	}
	switch p.Spec.Sharing.Publishing.Mode {
	case appsv1alpha1.ProjectSharingModePublic:
		return AccessPublic, true
	case appsv1alpha1.ProjectSharingModeShared, appsv1alpha1.ProjectSharingModePrivate:
		return AccessPrivate, true
	}
	return "", false
}

// WithAccess sets the access input of binding to access. It is applied on
// every pass rather than written once, so a binding written before the
// policy, or an Instance edited by hand, converges to the policy.
func WithAccess(binding appsv1alpha1.ProjectProviderBindingSpec, access string) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	values, err := Values(binding)
	if err != nil {
		return binding, err
	}
	values[AccessField] = access
	return withValues(binding, values)
}

// DropUnsupportedAccess removes the access input from desired when the
// observed Instance has none: its Template declares no such input and its
// structural schema prunes it, so asking for it would be drift forever.
func DropUnsupportedAccess(observed, desired map[string]any) {
	if _, ok := desired[AccessField]; !ok {
		return
	}
	if _, ok := observed[AccessField]; !ok {
		delete(desired, AccessField)
	}
}

// The inputs of Railgrid sign-in in the application, which the add-on
// derives from the Project and never takes from a binding.
const (
	AuthEnabledField     = "railgridAuth"
	AuthAppIDField       = "railgridAuthAppID"
	AuthEnvironmentField = "railgridAuthEnvironment"
	// authInstanceUIDField is infrastructure's own input, never a binding's.
	authInstanceUIDField = "railgridAuthInstanceUID"
)

// WithAuthentication sets the sign-in inputs of one of the add-on's own
// bindings from the Project: on, the application's identity (the Project's
// UID and the environment) and the environment; or nothing, when sign-in is
// off and the binding never had it.
func WithAuthentication(p *appsv1alpha1.Project, environment string, binding appsv1alpha1.ProjectProviderBindingSpec) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	if p == nil || binding.Provider != DevelopmentProvider || binding.Kind != appsv1alpha1.ProjectBindingKindProviderResource || binding.ResourceRef == nil {
		return binding, nil
	}
	values, err := Values(binding)
	if err != nil {
		return binding, err
	}
	_, hadInstanceUID := values[authInstanceUIDField]
	delete(values, authInstanceUIDField)
	_, configured := values[AuthEnabledField]
	switch {
	case !p.Spec.Authentication.Enabled && !configured && !hadInstanceUID:
		return binding, nil
	case !p.Spec.Authentication.Enabled && !configured:
		return withValues(binding, values)
	case p.Spec.Authentication.Enabled && (strings.TrimSpace(string(p.UID)) == "" || strings.TrimSpace(environment) == ""):
		return binding, fmt.Errorf("railgrid sign-in needs a stored Project and an environment")
	}
	values[AuthEnabledField] = p.Spec.Authentication.Enabled
	values[AuthAppIDField] = string(p.UID) + "/" + environment
	values[AuthEnvironmentField] = environment
	return withValues(binding, values)
}

func withValues(binding appsv1alpha1.ProjectProviderBindingSpec, values map[string]any) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	raw, err := json.Marshal(values)
	if err != nil {
		return binding, fmt.Errorf("binding %q values: %w", binding.Name, err)
	}
	binding.Values.Raw = raw
	return binding, nil
}

// GVR is the resource a binding's object is of.
func GVR(ref *appsv1alpha1.ProjectProviderResourceReference) (schema.GroupVersionResource, error) {
	if ref == nil {
		return schema.GroupVersionResource{}, fmt.Errorf("resourceRef is required")
	}
	gv, err := schema.ParseGroupVersion(strings.TrimSpace(ref.APIVersion))
	if err != nil {
		return schema.GroupVersionResource{}, err
	}
	resource := strings.TrimSpace(ref.Resource)
	if resource == "" {
		return schema.GroupVersionResource{}, fmt.Errorf("resourceRef.resource is required")
	}
	return gv.WithResource(resource), nil
}

// Values decodes a binding's values.
func Values(binding appsv1alpha1.ProjectProviderBindingSpec) (map[string]any, error) {
	values := map[string]any{}
	if len(binding.Values.Raw) == 0 {
		return values, nil
	}
	if err := json.Unmarshal(binding.Values.Raw, &values); err != nil {
		return nil, fmt.Errorf("binding %q values: %w", binding.Name, err)
	}
	return values, nil
}

// MergeValues lays desired over observed without erasing what the serving
// add-on computed: maps merge recursively, anything else desired replaces
// what is there. Neither input is changed.
func MergeValues(observed, desired map[string]any) map[string]any {
	merged := make(map[string]any, len(observed)+len(desired))
	for key, value := range observed {
		merged[key] = runtime.DeepCopyJSONValue(value)
	}
	mergeInto(merged, desired)
	return merged
}

func mergeInto(dst, desired map[string]any) {
	for key, value := range desired {
		desiredMap, ok := value.(map[string]any)
		if !ok {
			dst[key] = runtime.DeepCopyJSONValue(value)
			continue
		}
		observedMap, _ := dst[key].(map[string]any)
		merged := make(map[string]any, len(observedMap)+len(desiredMap))
		for k, v := range observedMap {
			merged[k] = runtime.DeepCopyJSONValue(v)
		}
		mergeInto(merged, desiredMap)
		dst[key] = merged
	}
}

// ResourceName is the name of a binding's object: resourceRef.name, else the
// "name" value, else "<project>-<binding>".
func ResourceName(p *appsv1alpha1.Project, binding appsv1alpha1.ProjectProviderBindingSpec, values map[string]any) string {
	if binding.ResourceRef != nil && strings.TrimSpace(binding.ResourceRef.Name) != "" {
		return strings.TrimSpace(binding.ResourceRef.Name)
	}
	if name, ok := values["name"].(string); ok && strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	if p == nil || strings.TrimSpace(p.Name) == "" || strings.TrimSpace(binding.Name) == "" {
		return ""
	}
	return strings.TrimSpace(p.Name) + "-" + strings.TrimSpace(binding.Name)
}

// OwnerRef makes the Project the controller of an object, so kcp's garbage
// collector deletes it with the Project even if the finalizer never ran.
func OwnerRef(p *appsv1alpha1.Project) *metav1.OwnerReference {
	if p == nil || p.UID == "" || strings.TrimSpace(p.Name) == "" {
		return nil
	}
	controller := true
	return &metav1.OwnerReference{
		APIVersion: appsv1alpha1.SchemeGroupVersion.String(),
		Kind:       "Project",
		Name:       p.Name,
		UID:        p.UID,
		Controller: &controller,
	}
}

// InvalidError is a binding whose object cannot be described at all (no
// resourceRef, values that do not decode, no name): only a spec change helps.
type InvalidError struct{ Err error }

func (e *InvalidError) Error() string { return e.Err.Error() }
func (e *InvalidError) Unwrap() error { return e.Err }

// IsInvalid reports whether err is an InvalidError.
func IsInvalid(err error) bool {
	var invalid *InvalidError
	return errors.As(err, &invalid)
}

// Desired is the object a binding asks for: an Instance of the Project's
// Template with the binding's values, labelled for the Project and owned by
// it, and the resource it is of. The pull-secret reference is not part of
// it: it names infrastructure's copy of the credential, which only the
// hand-over learns (controllers/project/pullcredential.go).
func Desired(p *appsv1alpha1.Project, binding appsv1alpha1.ProjectProviderBindingSpec) (*unstructured.Unstructured, schema.GroupVersionResource, error) {
	gvr, err := GVR(binding.ResourceRef)
	if err != nil {
		return nil, gvr, &InvalidError{Err: err}
	}
	values, err := Values(binding)
	if err != nil {
		return nil, gvr, &InvalidError{Err: err}
	}
	name := ResourceName(p, binding, values)
	if name == "" {
		return nil, gvr, &InvalidError{Err: fmt.Errorf("binding %q has no object name", binding.Name)}
	}
	template := strings.TrimSpace(binding.Template)
	if template == "" && p != nil && p.Spec.Template != nil {
		template = strings.TrimSpace(p.Spec.Template.Name)
	}
	if template == "" && p != nil && p.Spec.Published != nil {
		template = strings.TrimSpace(p.Spec.Published.Template)
	}
	if template == "" {
		return nil, gvr, &InvalidError{Err: fmt.Errorf("binding %q: the project names no template, and an Instance needs one", binding.Name)}
	}
	want := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": binding.ResourceRef.APIVersion,
		"kind":       binding.ResourceRef.Kind,
		"metadata": map[string]any{
			"name":   name,
			"labels": map[string]any{ProjectLabel: p.Name, TemplateLabel: template},
		},
		"spec": map[string]any{
			"template": template,
			"values":   maps.Clone(values),
		},
	}}
	if owner := OwnerRef(p); owner != nil {
		want.SetOwnerReferences([]metav1.OwnerReference{*owner})
	}
	return want, gvr, nil
}

// Phase reads an object's phase: status.phase, else its Ready condition,
// else state ACTIVE. Empty when it has published none.
func Phase(obj *unstructured.Unstructured) string {
	if obj == nil {
		return ""
	}
	if phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase"); strings.TrimSpace(phase) != "" {
		return strings.TrimSpace(phase)
	}
	if status, ok := ConditionStatus(obj, "Ready"); ok {
		if strings.EqualFold(status, "True") {
			return "Ready"
		}
		return "Pending"
	}
	if state, _, _ := unstructured.NestedString(obj.Object, "status", "state"); strings.EqualFold(strings.TrimSpace(state), "ACTIVE") {
		return "Ready"
	}
	return ""
}

// ConditionStatus is the status of an object's condition of conditionType.
func ConditionStatus(obj *unstructured.Unstructured, conditionType string) (string, bool) {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok || condition["type"] != conditionType {
			continue
		}
		status, _ := condition["status"].(string)
		return strings.TrimSpace(status), strings.TrimSpace(status) != ""
	}
	return "", false
}

// StatusOf is a binding's status from its object; nil is an object not
// there yet, Pending.
func StatusOf(binding appsv1alpha1.ProjectProviderBindingSpec, obj *unstructured.Unstructured) appsv1alpha1.ProjectProviderBindingStatus {
	status := appsv1alpha1.ProjectProviderBindingStatus{Name: binding.Name, Provider: binding.Provider}
	if obj == nil {
		status.Phase = "Pending"
		return status
	}
	status.Phase = Phase(obj)
	status.PreviewURL, _, _ = unstructured.NestedString(obj.Object, "status", "previewURL")
	status.URL, _, _ = unstructured.NestedString(obj.Object, "status", "url")
	if outputs, ok := nestedStringMap(obj.Object, "status", "outputs"); ok {
		status.Outputs = outputs
	}
	return status
}

// InvalidStatus is the status of a binding whose object cannot be described,
// with why.
func InvalidStatus(binding appsv1alpha1.ProjectProviderBindingSpec, err error) appsv1alpha1.ProjectProviderBindingStatus {
	return ErrorStatus(binding, "Invalid", err)
}

// ErrorStatus is the status of a binding that failed with phase and why.
func ErrorStatus(binding appsv1alpha1.ProjectProviderBindingSpec, phase string, err error) appsv1alpha1.ProjectProviderBindingStatus {
	return appsv1alpha1.ProjectProviderBindingStatus{
		Name:     binding.Name,
		Provider: binding.Provider,
		Phase:    phase,
		Outputs:  map[string]string{"error": err.Error()},
	}
}

// FoldEnvironment is an environment's status from its bindings': the
// environment's phase is the first binding's that has one.
func FoldEnvironment(env appsv1alpha1.ProjectEnvironmentSpec, bindings []appsv1alpha1.ProjectProviderBindingStatus) appsv1alpha1.ProjectEnvironmentStatus {
	status := appsv1alpha1.ProjectEnvironmentStatus{Name: env.Name, Mode: env.Mode, Bindings: bindings}
	for _, binding := range bindings {
		if binding.Phase != "" {
			status.Phase = binding.Phase
			break
		}
	}
	return status
}

// MergeEnvironmentStatuses lays live over existing by name, keeping the
// entries (and order) live does not cover.
func MergeEnvironmentStatuses(existing, live []appsv1alpha1.ProjectEnvironmentStatus) []appsv1alpha1.ProjectEnvironmentStatus {
	byName := map[string]appsv1alpha1.ProjectEnvironmentStatus{}
	var order []string
	for _, status := range live {
		if _, seen := byName[status.Name]; !seen {
			order = append(order, status.Name)
		}
		byName[status.Name] = status
	}
	out := make([]appsv1alpha1.ProjectEnvironmentStatus, 0, len(existing)+len(byName))
	for _, status := range existing {
		if liveStatus, ok := byName[status.Name]; ok {
			out = append(out, liveStatus)
			delete(byName, status.Name)
			continue
		}
		out = append(out, status)
	}
	for _, name := range order {
		if status, ok := byName[name]; ok {
			out = append(out, status)
		}
	}
	return out
}

// nestedStringMap reads a map of strings, tolerating a map[string]any.
func nestedStringMap(obj map[string]any, fields ...string) (map[string]string, bool) {
	values, ok, _ := unstructured.NestedMap(obj, fields...)
	if !ok {
		return nil, false
	}
	out := map[string]string{}
	for key, value := range values {
		if s, ok := value.(string); ok {
			out[key] = s
		}
	}
	return out, len(out) > 0
}
