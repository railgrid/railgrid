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

// Package integrations is what a Project's integrations mean, with no
// client: which bindings are integrations, the actions a person approved on
// each, the RBAC that follows from them, and how a change to the approvals
// is merged. The reconciler's role (controllers/uses.go), the integrations
// verbs and the assistant's tools agree by using the same code.
//
// An integration is a binding of one of the Project's environments that
// names another add-on's object: a providerReference (an object that exists
// already), or a providerResource the project owns. Its allowedActions are
// the verbs of that add-on, "<resource>/<verb>" custom subresources of the
// object, that a person reviewed and approved; each records the contract
// they reviewed (schemaDigest), who approved it and when. An approved action
// that is not revoked is a rule of the Project's role: its ServiceAccount
// may create "<resource>/<verb>" on that object, by name, and nothing else
// of it. Revoking takes it out of the role; the record stays.
package integrations

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// The verbs on projects.
const (
	// Verb lists, attaches, edits and detaches a project's integrations.
	Verb = "integrations"
	// ActionsVerb calls an approved action of an integration as the project.
	// It is a verb of its own so a person may be allowed to manage a
	// project's integrations without calling through them, or the other way
	// round.
	ActionsVerb = "integration-actions"
)

// DefaultEnvironment is where an integration is attached when the request
// names no environment: the development environment, which the generated
// application runs in while it is built.
const DefaultEnvironment = "development"

// WorkspaceToolsRole is the ClusterRole the hub keeps in every team
// workspace (pkg/hub/kcp.WorkspaceToolsRoleName): a rule for every resource
// and every "<resource>/<verb>" of the add-ons bound there, written from
// their exports. It is the one record in the workspace of which verbs the
// bound add-ons serve, so the action catalog reads it, as the Project.
const WorkspaceToolsRole = "railgrid:workspace-tools"

// ReadCatalog is what the Project's ServiceAccount needs, besides finding
// the bound add-ons (workloadidentity.FindAddons), to read the action
// catalog: get on the workspace's tools role, by name.
var ReadCatalog = workloadidentity.Grant{
	Group: "rbac.authorization.k8s.io", Resource: "clusterroles", Verbs: []string{"get"}, Names: []string{WorkspaceToolsRole},
}

var (
	identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)
	// SchemaDigestRE is the shape of an action's schema digest.
	SchemaDigestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// ValidationError is a request that cannot be served as it is.
type ValidationError struct{ Message string }

func (e *ValidationError) Error() string { return e.Message }

func invalid(format string, args ...any) error {
	return &ValidationError{Message: fmt.Sprintf(format, args...)}
}

// IsValidation reports whether err is a ValidationError.
func IsValidation(err error) bool {
	var v *ValidationError
	return errors.As(err, &v)
}

// ValidateAlias checks an integration's alias, its binding's name.
func ValidateAlias(alias string) error {
	if !identifierRE.MatchString(strings.TrimSpace(alias)) {
		return invalid("integration alias must be 1-63 characters and contain only letters, numbers, '_' or '-'")
	}
	return nil
}

// ParseAction is an action's name and version from "name/version", or from
// a name and the version given apart. Both are identifiers; when both forms
// carry a version they agree.
func ParseAction(action, explicitVersion string) (string, string, error) {
	action, explicitVersion = strings.TrimSpace(action), strings.TrimSpace(explicitVersion)
	if action == "" {
		return "", "", invalid("action is required")
	}
	name, version := action, explicitVersion
	if before, after, found := strings.Cut(action, "/"); found {
		if strings.Contains(after, "/") {
			return "", "", invalid("action must be name/version")
		}
		if version != "" && !strings.EqualFold(version, after) {
			return "", "", invalid("action version does not match action name/version")
		}
		name, version = before, after
	}
	if !identifierRE.MatchString(name) || !identifierRE.MatchString(version) {
		return "", "", invalid("action name and version must be non-empty identifiers")
	}
	return name, version, nil
}

// ActionKey identifies an action of a binding: its name and version.
func ActionKey(name, version string) string {
	name, version = strings.TrimSpace(name), strings.TrimSpace(version)
	if name == "" || version == "" {
		return ""
	}
	return strings.ToLower(name + "/" + version)
}

// Active reports whether an approved action is in force: not revoked, with
// the contract a person reviewed and the record of who approved it.
func Active(a appsv1alpha1.ProjectProviderActionSpec) bool {
	return !a.Revoked && strings.TrimSpace(a.Name) != "" && strings.TrimSpace(a.Version) != "" &&
		SchemaDigestRE.MatchString(strings.TrimSpace(a.SchemaDigest)) &&
		strings.TrimSpace(a.GrantedBy) != "" && a.GrantedAt != nil && !a.GrantedAt.IsZero()
}

// GVR is the resource an integration's object is of.
func GVR(ref *appsv1alpha1.ProjectProviderResourceReference) (schema.GroupVersionResource, error) {
	if ref == nil {
		return schema.GroupVersionResource{}, invalid("resourceRef is required")
	}
	gv, err := schema.ParseGroupVersion(strings.TrimSpace(ref.APIVersion))
	if err != nil || gv.Group == "" || gv.Version == "" {
		return schema.GroupVersionResource{}, invalid("resourceRef.apiVersion must be group/version")
	}
	resource := strings.TrimSpace(ref.Resource)
	if resource == "" || strings.Contains(resource, "/") {
		return schema.GroupVersionResource{}, invalid("resourceRef.resource must be a resource's plural name")
	}
	return gv.WithResource(resource), nil
}

// ValidateRef checks that a reference addresses one object completely.
func ValidateRef(ref *appsv1alpha1.ProjectProviderResourceReference) error {
	if ref == nil {
		return invalid("resourceRef is required")
	}
	if strings.TrimSpace(ref.Name) == "" || strings.TrimSpace(ref.Kind) == "" {
		return invalid("resourceRef must include apiVersion, kind, resource, and name")
	}
	if _, err := GVR(ref); err != nil {
		return err
	}
	return nil
}

// NormalizeRef is ref trimmed, as it is stored.
func NormalizeRef(ref *appsv1alpha1.ProjectProviderResourceReference) *appsv1alpha1.ProjectProviderResourceReference {
	if ref == nil {
		return nil
	}
	return &appsv1alpha1.ProjectProviderResourceReference{
		Name: strings.TrimSpace(ref.Name), APIVersion: strings.TrimSpace(ref.APIVersion),
		Kind: strings.TrimSpace(ref.Kind), Resource: strings.TrimSpace(ref.Resource),
	}
}

// IsIntegration reports whether a binding is one: a providerReference with
// an object, or a providerResource the project owns that a person approved
// actions on.
func IsIntegration(binding appsv1alpha1.ProjectProviderBindingSpec) bool {
	if binding.ResourceRef == nil || strings.TrimSpace(binding.ResourceRef.Name) == "" {
		return false
	}
	switch binding.Kind {
	case appsv1alpha1.ProjectBindingKindProviderReference:
		return true
	case appsv1alpha1.ProjectBindingKindProviderResource:
		return len(binding.AllowedActions) > 0
	}
	return false
}

// Located is one integration and the environment it is in.
type Located struct {
	Environment string
	Binding     appsv1alpha1.ProjectProviderBindingSpec
	// EnvIndex and BindingIndex address it in the Project's spec.
	EnvIndex, BindingIndex int
}

// All is every integration of the project, in spec order.
func All(p *appsv1alpha1.Project) []Located {
	if p == nil {
		return nil
	}
	var out []Located
	for i, env := range p.Spec.Environments {
		for j, binding := range env.Bindings {
			if IsIntegration(binding) {
				out = append(out, Located{Environment: env.Name, Binding: binding, EnvIndex: i, BindingIndex: j})
			}
		}
	}
	return out
}

// ErrNotFound is an alias no integration of the project has.
var ErrNotFound = errors.New("integration not found")

// Find is the project's integration with alias. An alias used in two
// environments is ambiguous, and refused.
func Find(p *appsv1alpha1.Project, alias string) (Located, error) {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return Located{}, invalid("integration alias is required")
	}
	var found *Located
	for _, l := range All(p) {
		if !strings.EqualFold(strings.TrimSpace(l.Binding.Name), alias) {
			continue
		}
		if found != nil {
			return Located{}, invalid("integration alias %q is ambiguous across environments", alias)
		}
		l := l
		found = &l
	}
	if found == nil {
		return Located{}, fmt.Errorf("%w: %q", ErrNotFound, alias)
	}
	return *found, nil
}

// Environment is the project's environment named name, added (live, with
// manual promotion) when there is none.
func Environment(p *appsv1alpha1.Project, name string) *appsv1alpha1.ProjectEnvironmentSpec {
	for i := range p.Spec.Environments {
		if strings.EqualFold(strings.TrimSpace(p.Spec.Environments[i].Name), strings.TrimSpace(name)) {
			return &p.Spec.Environments[i]
		}
	}
	p.Spec.Environments = append(p.Spec.Environments, appsv1alpha1.ProjectEnvironmentSpec{
		Name: name, Mode: appsv1alpha1.ProjectEnvironmentModeLive, Promotion: appsv1alpha1.ProjectPromotionManual,
	})
	return &p.Spec.Environments[len(p.Spec.Environments)-1]
}

// AliasTaken reports whether any binding of the project, in any
// environment, is named alias.
func AliasTaken(p *appsv1alpha1.Project, alias string) bool {
	for _, env := range p.Spec.Environments {
		for _, binding := range env.Bindings {
			if strings.EqualFold(strings.TrimSpace(binding.Name), strings.TrimSpace(alias)) {
				return true
			}
		}
	}
	return false
}

// SameObject reports whether two references address the same object.
func SameObject(a, b *appsv1alpha1.ProjectProviderResourceReference) bool {
	if a == nil || b == nil {
		return false
	}
	ga, errA := GVR(a)
	gb, errB := GVR(b)
	return errA == nil && errB == nil && ga == gb && strings.TrimSpace(a.Name) == strings.TrimSpace(b.Name)
}

// Grants is what the project's approved actions grant its ServiceAccount
// (workloadidentity Options.Uses): create on "<resource>/<verb>" of each
// integration's object, by name, for every action in force whose version is
// the object's, and get on the object, which the serving add-on checks
// before it serves a verb on it. An action of another version, or one revoked, grants
// nothing. With any action in force, the ServiceAccount may also get its
// Project and call its integration-actions verb, which is how the generated
// application calls an action (RAILGRID_ACTIONS_BASE_URL).
func Grants(p *appsv1alpha1.Project) []workloadidentity.Grant {
	var out []workloadidentity.Grant
	for _, l := range All(p) {
		gvr, err := GVR(l.Binding.ResourceRef)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(l.Binding.ResourceRef.Name)
		active := false
		for _, action := range l.Binding.AllowedActions {
			if !Active(action) || !strings.EqualFold(strings.TrimSpace(action.Version), gvr.Version) {
				continue
			}
			active = true
			verb := strings.TrimSpace(action.Name)
			out = append(out, workloadidentity.Grant{
				Group: gvr.Group, Resource: gvr.Resource + "/" + verb, Verbs: []string{"create"}, Names: []string{name},
			})
		}
		if active {
			// The serving add-on's server checks that its caller may get
			// the object a verb is on before it serves the verb.
			out = append(out, workloadidentity.Grant{Group: gvr.Group, Resource: gvr.Resource, Verbs: []string{"get"}, Names: []string{name}})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return append(out,
		workloadidentity.Grant{Group: appsv1alpha1.GroupName, Resource: "projects", Verbs: []string{"get"}, Names: []string{p.Name}},
		workloadidentity.Grant{Group: appsv1alpha1.GroupName, Resource: "projects/" + ActionsVerb, Verbs: []string{"create"}, Names: []string{p.Name}},
	)
}

// HasActiveAction reports whether any integration of the project has an
// action in force: what the application's actions context and token are
// for.
func HasActiveAction(p *appsv1alpha1.Project) bool {
	for _, l := range All(p) {
		for _, a := range l.Binding.AllowedActions {
			if Active(a) {
				return true
			}
		}
	}
	return false
}
