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
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// componentNameRE constrains development / data-plane component names. They
// become the component query parameter of a verb (…/<verb>?component=<name>)
// and, by the backend convention, graph resource ids — so they stay strict
// DNS-label-ish.
var componentNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// immutableImageRefRE accepts a complete container image reference pinned by
// a sha256 digest. Tags (including tag@digest combinations) are intentionally
// not enough for the coding sandbox because it executes tenant source.
var immutableImageRefRE = regexp.MustCompile(`^[^@\s]+@sha256:[a-f0-9]{64}$`)

// ValidateImmutableImageRef validates the image reference used for
// platform-owned tenant-code execution. Keeping this in the API package lets
// chart/operator admission and backend setup share one exact rule.
func ValidateImmutableImageRef(image string) error {
	image = strings.TrimSpace(image)
	if !immutableImageRefRE.MatchString(image) {
		return fmt.Errorf("image %q must be pinned by an immutable sha256 digest (name@sha256:<64 lowercase hex digits>)", image)
	}
	return nil
}

// ValidateDevelopment checks the structural rules on spec.development and its
// relationship to spec.verbs that kubebuilder markers cannot express: map
// key shapes, workspacePath sanity (relative, inside the workspace, no
// duplicates), and data-plane component naming. Returns nil when the spec
// declares no development block AND no data-plane components.
func (s *TemplateSpec) ValidateDevelopment() error {
	if s.Verbs != nil {
		if len(s.Verbs.Endpoints) == 0 && len(s.Verbs.Components) == 0 {
			return fmt.Errorf("spec.verbs declares neither endpoints nor components")
		}
		for name := range s.Verbs.Components {
			if !componentNameRE.MatchString(name) {
				return fmt.Errorf("spec.verbs.components key %q must match %s", name, componentNameRE)
			}
			if s.Verbs.Components[name].Exec != nil && s.Development == nil {
				return fmt.Errorf("spec.verbs.components[%s].exec requires spec.development.components", name)
			}
		}
	}

	if s.Development == nil {
		return nil
	}
	if s.Development.MaxLifetimeSeconds < 0 || s.Development.MaxLifetimeSeconds > 604800 {
		return fmt.Errorf("spec.development.maxLifetimeSeconds must be between 0 and 604800")
	}
	if s.Development.IdleTimeoutSeconds < 0 || s.Development.IdleTimeoutSeconds > 604800 {
		return fmt.Errorf("spec.development.idleTimeoutSeconds must be between 0 and 604800")
	}
	if s.Development.IdleTimeoutSeconds != 0 && s.Development.IdleTimeoutSeconds < MinIdleTimeoutSeconds {
		return fmt.Errorf("spec.development.idleTimeoutSeconds must be 0 (no limit) or at least %d", MinIdleTimeoutSeconds)
	}
	if len(s.Development.Components) == 0 {
		return fmt.Errorf("spec.development.components must declare at least one component")
	}
	if s.Development.Build != nil {
		if err := validateDevelopmentWorkflowPath(s.Development.Build.WorkflowPath); err != nil {
			return fmt.Errorf("spec.development.build.workflowPath: %w", err)
		}
	}

	seenPaths := map[string]string{}
	for name, comp := range s.Development.Components {
		if !componentNameRE.MatchString(name) {
			return fmt.Errorf("spec.development.components key %q must match %s", name, componentNameRE)
		}
		wp, err := normalizeWorkspacePath(comp.WorkspacePath)
		if err != nil {
			return fmt.Errorf("spec.development.components[%s].workspacePath: %w", name, err)
		}
		if prev, dup := seenPaths[wp]; dup {
			return fmt.Errorf("spec.development.components[%s].workspacePath %q duplicates component %q", name, comp.WorkspacePath, prev)
		}
		seenPaths[wp] = name
		if strings.TrimSpace(comp.StartCommand) == "" {
			return fmt.Errorf("spec.development.components[%s].startCommand is required", name)
		}
		if comp.Reload != nil {
			for i, rule := range comp.Reload.Rules {
				if len(rule.Paths) == 0 {
					return fmt.Errorf("spec.development.components[%s].reload.rules[%d].paths is required", name, i)
				}
				if strings.TrimSpace(rule.Command) == "" {
					return fmt.Errorf("spec.development.components[%s].reload.rules[%d].command is required", name, i)
				}
			}
		}
	}

	// Sync routing needs no path to be a prefix of another — a file under
	// "web/admin" must belong to exactly one component. "." claims the whole
	// workspace and is only valid for a single-component template.
	for a, an := range seenPaths {
		if a == "." && len(seenPaths) > 1 {
			return fmt.Errorf("spec.development.components[%s].workspacePath %q claims the workspace root but other components are declared", an, a)
		}
		for b, bn := range seenPaths {
			if a == b || a == "." || b == "." {
				continue
			}
			if strings.HasPrefix(b+"/", a+"/") {
				return fmt.Errorf("spec.development.components[%s].workspacePath %q is a prefix of component %q path %q", an, a, bn, b)
			}
		}
	}

	// Data-plane components, when both are declared, must be a subset of the
	// development components (plus the routed-tier instance-level verbs) so
	// the sync router and the verb URLs agree on names.
	if s.Verbs != nil {
		for name := range s.Verbs.Components {
			if _, ok := s.Development.Components[name]; !ok {
				return fmt.Errorf("spec.verbs.components[%s] has no matching spec.development.components entry", name)
			}
		}
	}

	return nil
}

// ValidateRailgridAuth checks the explicitly declared Railgrid Auth
// integration contract. It describes the shape the Apps add-on can configure and
// the API component it can develop; it does not prove that application code
// enforces authorization for protected data.
func (s *TemplateSpec) ValidateRailgridAuth() error {
	if s.RailgridAuth == nil {
		return nil
	}
	if s.RailgridAuth.Version != CapabilityRailgridAuthV1 {
		return fmt.Errorf("spec.railgridAuth.version %q is unsupported; supported version is %q", s.RailgridAuth.Version, CapabilityRailgridAuthV1)
	}
	if s.Development == nil {
		return fmt.Errorf("spec.railgridAuth requires spec.development.components.api")
	}
	apiComponent, ok := s.Development.Components["api"]
	if !ok {
		return fmt.Errorf("spec.railgridAuth requires spec.development.components.api")
	}
	if strings.TrimSpace(apiComponent.WorkspacePath) == "" {
		return fmt.Errorf("spec.railgridAuth requires spec.development.components.api.workspacePath")
	}
	if _, err := normalizeWorkspacePath(apiComponent.WorkspacePath); err != nil {
		return fmt.Errorf("spec.railgridAuth development api workspacePath: %w", err)
	}

	if s.Schema == nil {
		return fmt.Errorf("spec.railgridAuth requires spec.schema properties")
	}
	raw := s.Schema.Raw
	if len(raw) == 0 && s.Schema.Object != nil {
		var err error
		raw, err = json.Marshal(s.Schema.Object)
		if err != nil {
			return fmt.Errorf("spec.railgridAuth decode spec.schema: %w", err)
		}
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return fmt.Errorf("spec.railgridAuth decode spec.schema: %w", err)
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("spec.railgridAuth requires spec.schema.properties")
	}
	for _, field := range []struct{ name, wantType string }{
		{name: RailgridAuthEnabledField, wantType: "boolean"},
		{name: RailgridAuthAppIDField, wantType: "string"},
		{name: RailgridAuthEnvironmentField, wantType: "string"},
		{name: RailgridAuthInstanceUIDField, wantType: "string"},
	} {
		property, ok := properties[field.name].(map[string]any)
		if !ok || property["type"] != field.wantType {
			return fmt.Errorf("spec.railgridAuth requires spec.schema.properties.%s.type=%q", field.name, field.wantType)
		}
		if property["readOnly"] != true {
			return fmt.Errorf("spec.railgridAuth requires spec.schema.properties.%s.readOnly=true", field.name)
		}
	}
	return nil
}

// ValidateProvides checks spec.provides: every value of its closed
// vocabularies, none twice, None alone, and the values the schema can prove
// held to it. An add-on is what the Instance controller makes of a schema
// that declares RailgridAddonServingSecretField, so AddonServer is declared
// exactly when the schema has that input, and the add-on-only values only
// with it: the declaration and the mechanism cannot disagree. A connection is
// an input, so declaring one requires it. Returns nil when nothing is
// declared.
func (s *TemplateSpec) ValidateProvides() error {
	p := s.Provides
	if p == nil {
		return nil
	}
	if err := validateVocabulary("persistence", p.Persistence, func(e TemplatePersistence) PersistenceName { return e.Name }, PersistenceNames, PersistenceNone); err != nil {
		return err
	}
	if err := validateVocabulary("compute", p.Compute, func(e TemplateCompute) ComputeName { return e.Name }, ComputeNames, ""); err != nil {
		return err
	}
	if err := validateVocabulary("userInterface", p.UserInterface, func(e TemplateUserInterface) UserInterfaceName { return e.Name }, UserInterfaceNames, UserInterfaceNone); err != nil {
		return err
	}

	properties, err := s.schemaProperties()
	if err != nil {
		return fmt.Errorf("spec.provides: %w", err)
	}
	_, servesAddon := properties[RailgridAddonServingSecretField]
	addonServer := p.HasCompute(ComputeAddonServer)
	switch {
	case servesAddon && !addonServer:
		return fmt.Errorf("spec.provides.compute must include %s: spec.schema declares %s, so Instances run an add-on", ComputeAddonServer, RailgridAddonServingSecretField)
	case addonServer && !servesAddon:
		return fmt.Errorf("spec.provides.compute declares %s but spec.schema does not declare %s, without which no Instance serves an add-on", ComputeAddonServer, RailgridAddonServingSecretField)
	}
	if addonServer && !p.HasPersistence(PersistenceWorkspaceObjects) {
		return fmt.Errorf("spec.provides.persistence must include %s: every add-on keeps its state as objects of its kinds", PersistenceWorkspaceObjects)
	}
	if !addonServer {
		addonOnly := map[string]bool{
			string(PersistenceWorkspaceObjects): p.HasPersistence(PersistenceWorkspaceObjects),
			string(ComputeAddonEndpoints):       p.HasCompute(ComputeAddonEndpoints),
			string(ComputeBackgroundReconciler): p.HasCompute(ComputeBackgroundReconciler),
			string(UserInterfaceConsolePages):   p.HasUserInterface(UserInterfaceConsolePages),
		}
		for value, declared := range addonOnly {
			if declared {
				return fmt.Errorf("spec.provides declares %s, which only an add-on has (compute %s)", value, ComputeAddonServer)
			}
		}
	}

	connections, _ := properties["connections"].(map[string]any)
	connected, _ := connections["properties"].(map[string]any)
	for name, input := range map[PersistenceName]string{PersistenceDatabaseConnection: "database", PersistenceCacheConnection: "cache"} {
		if _, ok := connected[input]; p.HasPersistence(name) && !ok {
			return fmt.Errorf("spec.provides.persistence declares %s but spec.schema has no connections.%s input", name, input)
		}
	}
	if p.HasUserInterface(UserInterfaceWebsite) && !s.Publishable() {
		return fmt.Errorf("spec.provides.userInterface declares %s but spec.exposure is %s: nothing is published to open", UserInterfaceWebsite, s.ExposureClass())
	}
	return nil
}

// validateVocabulary checks one list of spec.provides against its closed
// vocabulary: non-empty, known values only, each once, and none (when the
// vocabulary has one) alone.
func validateVocabulary[N ~string, E any](field string, entries []E, name func(E) N, known []N, none N) error {
	if len(entries) == 0 {
		return fmt.Errorf("spec.provides.%s must declare at least one value", field)
	}
	seen := map[N]bool{}
	for _, e := range entries {
		value := name(e)
		if !slices.Contains(known, value) {
			return fmt.Errorf("spec.provides.%s value %q is not one of the vocabulary's", field, value)
		}
		if seen[value] {
			return fmt.Errorf("spec.provides.%s declares %q twice", field, value)
		}
		seen[value] = true
	}
	if none != "" && seen[none] && len(entries) > 1 {
		return fmt.Errorf("spec.provides.%s: %s cannot be combined with another value", field, none)
	}
	return nil
}

// schemaProperties is spec.schema's top-level properties; nil when the
// schema declares none.
func (s *TemplateSpec) schemaProperties() (map[string]any, error) {
	if s.Schema == nil {
		return nil, nil
	}
	raw := s.Schema.Raw
	if len(raw) == 0 && s.Schema.Object != nil {
		var err error
		if raw, err = json.Marshal(s.Schema.Object); err != nil {
			return nil, fmt.Errorf("decode spec.schema: %w", err)
		}
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, fmt.Errorf("decode spec.schema: %w", err)
	}
	properties, _ := schema["properties"].(map[string]any)
	return properties, nil
}

var developmentWorkflowPathRE = regexp.MustCompile(`^\.github/workflows/[^/]+\.ya?ml$`)

func validateDevelopmentWorkflowPath(workflowPath string) error {
	workflowPath = strings.TrimSpace(workflowPath)
	if workflowPath == "" {
		return fmt.Errorf("is required")
	}
	if !developmentWorkflowPathRE.MatchString(workflowPath) || path.Clean(workflowPath) != workflowPath {
		return fmt.Errorf("%q must name a repository-relative .yml or .yaml file directly under .github/workflows", workflowPath)
	}
	return nil
}

// normalizeWorkspacePath cleans and validates a component workspace path:
// relative, confined to the workspace, "." allowed for the root.
func normalizeWorkspacePath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", fmt.Errorf("must not be empty")
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%q must be relative", p)
	}
	clean := path.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%q escapes the workspace", p)
	}
	return clean, nil
}

// MinIdleTimeoutSeconds is the shortest idle timeout a development Template
// may declare. The data plane writes an Instance's activity marker at most
// every 30 seconds per runtime object, and a missed write is best-effort, so
// an idle timeout must stay well clear of that or an actively used sandbox
// could be reaped between two markers.
const MinIdleTimeoutSeconds = 300
