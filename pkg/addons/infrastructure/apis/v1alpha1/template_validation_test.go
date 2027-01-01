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
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

func devComponent(workspacePath string) TemplateDevelopmentComponent {
	return TemplateDevelopmentComponent{
		WorkspacePath: workspacePath,
		DevImage:      "${railgrid.devImage.node}",
		StartCommand:  "npm run dev",
	}
}

func TestValidateImmutableImageRef(t *testing.T) {
	valid := "ghcr.io/railgrid/railgrid-universal-dev@sha256:" + strings.Repeat("a", 64)
	if err := ValidateImmutableImageRef(valid); err != nil {
		t.Fatalf("valid digest image rejected: %v", err)
	}
	for _, image := range []string{
		"ghcr.io/railgrid/railgrid-universal-dev:latest",
		"ghcr.io/railgrid/railgrid-universal-dev@sha256:" + strings.Repeat("A", 64),
		"ghcr.io/railgrid/railgrid-universal-dev@sha256:" + strings.Repeat("a", 63),
		"",
	} {
		if err := ValidateImmutableImageRef(image); err == nil {
			t.Fatalf("mutable/invalid image %q was accepted", image)
		}
	}
}

func TestValidateDevelopment(t *testing.T) {
	for _, tc := range []struct {
		name    string
		spec    TemplateSpec
		wantErr string // substring; empty means valid
	}{
		{
			name: "no development block is valid",
			spec: TemplateSpec{},
		},
		{
			name: "single root component",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				Build:      &TemplateDevelopmentBuild{WorkflowPath: ".github/workflows/build.yaml"},
			}},
		},
		{
			name: "workflow path yml is valid",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				Build:      &TemplateDevelopmentBuild{WorkflowPath: ".github/workflows/release.yml"},
			}},
		},
		{
			name: "idle timeout below the activity marker's floor is refused",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components:         map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				IdleTimeoutSeconds: 30,
			}},
			wantErr: "idleTimeoutSeconds must be 0 (no limit) or at least 300",
		},
		{
			name: "idle timeout at the floor is valid",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components:         map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				IdleTimeoutSeconds: MinIdleTimeoutSeconds,
			}},
		},
		{
			name: "workflow path is required when build declared",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				Build:      &TemplateDevelopmentBuild{},
			}},
			wantErr: "workflowPath: is required",
		},
		{
			name: "workflow path must be repository relative",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				Build:      &TemplateDevelopmentBuild{WorkflowPath: "/.github/workflows/build.yaml"},
			}},
			wantErr: "directly under .github/workflows",
		},
		{
			name: "workflow path must be directly under workflows",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				Build:      &TemplateDevelopmentBuild{WorkflowPath: ".github/workflows/nested/build.yaml"},
			}},
			wantErr: "directly under .github/workflows",
		},
		{
			name: "workflow path rejects traversal",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				Build:      &TemplateDevelopmentBuild{WorkflowPath: ".github/workflows/../build.yaml"},
			}},
			wantErr: "directly under .github/workflows",
		},
		{
			name: "workflow path requires yaml extension",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"app": devComponent(".")},
				Build:      &TemplateDevelopmentBuild{WorkflowPath: ".github/workflows/build.json"},
			}},
			wantErr: "directly under .github/workflows",
		},
		{
			name: "multi component with distinct paths",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{
					"frontend": devComponent("web"),
					"backend":  devComponent("api"),
				},
			}},
		},
		{
			name: "bad component name",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"Front_End": devComponent("web")},
			}},
			wantErr: "must match",
		},
		{
			name: "absolute workspace path",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"web": devComponent("/web")},
			}},
			wantErr: "must be relative",
		},
		{
			name: "workspace escape",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{"web": devComponent("../web")},
			}},
			wantErr: "escapes the workspace",
		},
		{
			name: "duplicate workspace path",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{
					"a": devComponent("web"),
					"b": devComponent("web/"),
				},
			}},
			wantErr: "duplicates",
		},
		{
			name: "prefix overlap",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{
					"a": devComponent("web"),
					"b": devComponent("web/admin"),
				},
			}},
			wantErr: "is a prefix of",
		},
		{
			name: "root path with siblings",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{
					"a": devComponent("."),
					"b": devComponent("api"),
				},
			}},
			wantErr: "claims the workspace root",
		},
		{
			name: "missing start command",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{
					"web": {WorkspacePath: ".", DevImage: "${railgrid.devImage.node}"},
				},
			}},
			wantErr: "startCommand is required",
		},
		{
			name: "reload rule without command",
			spec: TemplateSpec{Development: &TemplateDevelopment{
				Components: map[string]TemplateDevelopmentComponent{
					"web": {
						WorkspacePath: ".",
						DevImage:      "${railgrid.devImage.node}",
						StartCommand:  "npm run dev",
						Reload: &TemplateDevelopmentReload{Rules: []TemplateDevelopmentReloadRule{
							{Paths: []string{"package.json"}},
						}},
					},
				},
			}},
			wantErr: "command is required",
		},
		{
			name: "data-plane component without development component",
			spec: TemplateSpec{
				Development: &TemplateDevelopment{
					Components: map[string]TemplateDevelopmentComponent{"frontend": devComponent("web")},
				},
				Verbs: &TemplateVerbs{
					Components: map[string]TemplateVerbsComponent{
						"backend": {Endpoints: map[string]TemplateVerbsEndpoint{"sync": {ServicePath: "status.x", Port: "control"}}},
					},
				},
			},
			wantErr: "no matching spec.development.components entry",
		},
		{
			name: "exec requires development component",
			spec: TemplateSpec{
				Verbs: &TemplateVerbs{
					Components: map[string]TemplateVerbsComponent{
						"backend": {Endpoints: map[string]TemplateVerbsEndpoint{"sync": {ServicePath: "status.x", Port: "control"}}, Exec: &TemplateVerbsExec{}},
					},
				},
			},
			wantErr: "exec requires spec.development.components",
		},
		{
			name: "data-plane with neither endpoints nor components",
			spec: TemplateSpec{
				Verbs: &TemplateVerbs{},
			},
			wantErr: "neither endpoints nor components",
		},
		{
			name: "matching data-plane and development components",
			spec: TemplateSpec{
				Development: &TemplateDevelopment{
					Components: map[string]TemplateDevelopmentComponent{"frontend": devComponent("web")},
				},
				Verbs: &TemplateVerbs{
					Endpoints: map[string]TemplateVerbsEndpoint{"runtime-status": {FromStatus: true}},
					Components: map[string]TemplateVerbsComponent{
						"frontend": {Endpoints: map[string]TemplateVerbsEndpoint{"sync": {ServicePath: "status.x", Port: "control"}}},
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.spec.ValidateDevelopment()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateDevelopment() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateDevelopment() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateRailgridAuth(t *testing.T) {
	valid := func() TemplateSpec {
		schema, err := json.Marshal(map[string]any{
			"type": "object",
			"properties": map[string]any{
				RailgridAuthEnabledField:     map[string]any{"type": "boolean", "readOnly": true},
				RailgridAuthAppIDField:       map[string]any{"type": "string", "readOnly": true},
				RailgridAuthEnvironmentField: map[string]any{"type": "string", "readOnly": true},
				RailgridAuthInstanceUIDField: map[string]any{"type": "string", "readOnly": true},
			},
		})
		if err != nil {
			t.Fatalf("marshal test schema: %v", err)
		}
		return TemplateSpec{
			RailgridAuth: &TemplateRailgridAuth{Version: CapabilityRailgridAuthV1},
			Development: &TemplateDevelopment{Components: map[string]TemplateDevelopmentComponent{
				"api": {WorkspacePath: "api", StartCommand: "npm run dev"},
			}},
			Schema: &runtime.RawExtension{Raw: schema},
		}
	}
	for _, tc := range []struct {
		name    string
		mutate  func(*TemplateSpec)
		wantErr string
	}{
		{name: "valid declaration"},
		{name: "omission is unsupported", mutate: func(spec *TemplateSpec) { spec.RailgridAuth = nil }},
		{name: "unsupported version", mutate: func(spec *TemplateSpec) { spec.RailgridAuth.Version = "v2" }, wantErr: "unsupported"},
		{name: "missing api component", mutate: func(spec *TemplateSpec) { spec.Development.Components = nil }, wantErr: "development.components.api"},
		{name: "missing api workspace path", mutate: func(spec *TemplateSpec) {
			component := spec.Development.Components["api"]
			component.WorkspacePath = ""
			spec.Development.Components["api"] = component
		}, wantErr: "api.workspacePath"},
		{name: "workspace escape", mutate: func(spec *TemplateSpec) {
			component := spec.Development.Components["api"]
			component.WorkspacePath = "../api"
			spec.Development.Components["api"] = component
		}, wantErr: "escapes the workspace"},
		{name: "missing flag schema", mutate: func(spec *TemplateSpec) {
			spec.Schema.Raw = []byte(`{"type":"object","properties":{"railgridAuthAppID":{"type":"string"},"railgridAuthEnvironment":{"type":"string"},"railgridAuthInstanceUID":{"type":"string"}}}`)
		}, wantErr: "properties.railgridAuth.type"},
		{name: "wrong flag type", mutate: func(spec *TemplateSpec) {
			spec.Schema.Raw = []byte(`{"type":"object","properties":{"railgridAuth":{"type":"string"},"railgridAuthAppID":{"type":"string"},"railgridAuthEnvironment":{"type":"string"},"railgridAuthInstanceUID":{"type":"string"}}}`)
		}, wantErr: "properties.railgridAuth.type"},
		{name: "mutable flag schema", mutate: func(spec *TemplateSpec) {
			spec.Schema.Raw = []byte(`{"type":"object","properties":{"railgridAuth":{"type":"boolean","readOnly":false},"railgridAuthAppID":{"type":"string","readOnly":true},"railgridAuthEnvironment":{"type":"string","readOnly":true},"railgridAuthInstanceUID":{"type":"string","readOnly":true}}}`)
		}, wantErr: "properties.railgridAuth.readOnly=true"},
		{name: "missing identity field", mutate: func(spec *TemplateSpec) {
			spec.Schema.Raw = []byte(`{"type":"object","properties":{"railgridAuth":{"type":"boolean","readOnly":true},"railgridAuthAppID":{"type":"string","readOnly":true},"railgridAuthEnvironment":{"type":"string","readOnly":true}}}`)
		}, wantErr: "properties.railgridAuthInstanceUID.type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := valid()
			if tc.mutate != nil {
				tc.mutate(&spec)
			}
			err := spec.ValidateRailgridAuth()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateRailgridAuth() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateRailgridAuth() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateProvides(t *testing.T) {
	persistence := func(names ...PersistenceName) []TemplatePersistence {
		out := make([]TemplatePersistence, 0, len(names))
		for _, n := range names {
			out = append(out, TemplatePersistence{Name: n})
		}
		return out
	}
	compute := func(names ...ComputeName) []TemplateCompute {
		out := make([]TemplateCompute, 0, len(names))
		for _, n := range names {
			out = append(out, TemplateCompute{Name: n})
		}
		return out
	}
	ui := func(names ...UserInterfaceName) []TemplateUserInterface {
		out := make([]TemplateUserInterface, 0, len(names))
		for _, n := range names {
			out = append(out, TemplateUserInterface{Name: n})
		}
		return out
	}
	addonSchema := `{"type":"object","properties":{"name":{"type":"string"},"railgridAddonServingSecret":{"type":"string"}}}`
	appSchema := `{"type":"object","properties":{"name":{"type":"string"},"connections":{"type":"object","properties":{"database":{"type":"string"}}}}}`
	addon := func() TemplateSpec {
		return TemplateSpec{
			Exposure: ExposurePublic,
			Schema:   &runtime.RawExtension{Raw: []byte(addonSchema)},
			Provides: &TemplateProvides{
				Persistence:   persistence(PersistenceWorkspaceObjects),
				Compute:       compute(ComputeAddonServer),
				UserInterface: ui(UserInterfaceConsolePages),
			},
		}
	}
	app := func() TemplateSpec {
		return TemplateSpec{
			Exposure: ExposurePublic,
			Schema:   &runtime.RawExtension{Raw: []byte(appSchema)},
			Provides: &TemplateProvides{
				Persistence:   persistence(PersistenceDatabaseConnection),
				Compute:       compute(ComputeWebServer),
				UserInterface: ui(UserInterfaceWebsite),
			},
		}
	}
	for _, tc := range []struct {
		name    string
		spec    func() TemplateSpec
		mutate  func(*TemplateSpec)
		wantErr string
	}{
		{name: "nothing declared", spec: func() TemplateSpec { return TemplateSpec{} }},
		{name: "add-on", spec: addon},
		{name: "app", spec: app},
		{name: "unknown value", spec: app, mutate: func(s *TemplateSpec) {
			s.Provides.Persistence = persistence("Spreadsheet")
		}, wantErr: `"Spreadsheet" is not one of`},
		{name: "empty list", spec: app, mutate: func(s *TemplateSpec) { s.Provides.Compute = nil }, wantErr: "compute must declare at least one"},
		{name: "twice", spec: app, mutate: func(s *TemplateSpec) {
			s.Provides.Compute = compute(ComputeWebServer, ComputeWebServer)
		}, wantErr: "twice"},
		{name: "none with another", spec: app, mutate: func(s *TemplateSpec) {
			s.Provides.Persistence = persistence(PersistenceNone, PersistenceDatabaseConnection)
		}, wantErr: "None cannot be combined"},
		{name: "add-on schema without AddonServer", spec: addon, mutate: func(s *TemplateSpec) {
			s.Provides.Compute = compute(ComputeWebServer)
			s.Provides.UserInterface = ui(UserInterfaceWebsite)
			s.Provides.Persistence = persistence(PersistenceRelationalDatabase)
		}, wantErr: "must include AddonServer"},
		{name: "AddonServer without the serving input", spec: app, mutate: func(s *TemplateSpec) {
			s.Provides.Compute = compute(ComputeAddonServer)
		}, wantErr: "does not declare railgridAddonServingSecret"},
		{name: "add-on without its objects", spec: addon, mutate: func(s *TemplateSpec) {
			s.Provides.Persistence = persistence(PersistenceRelationalDatabase)
		}, wantErr: "must include WorkspaceObjects"},
		{name: "console pages on an app", spec: app, mutate: func(s *TemplateSpec) {
			s.Provides.UserInterface = ui(UserInterfaceConsolePages)
		}, wantErr: "only an add-on has"},
		{name: "objects in the workspace on an app", spec: app, mutate: func(s *TemplateSpec) {
			s.Provides.Persistence = persistence(PersistenceWorkspaceObjects)
		}, wantErr: "only an add-on has"},
		{name: "cache connection without the input", spec: app, mutate: func(s *TemplateSpec) {
			s.Provides.Persistence = persistence(PersistenceCacheConnection)
		}, wantErr: "no connections.cache input"},
		{name: "database connection without the input", spec: addon, mutate: func(s *TemplateSpec) {
			s.Provides.Persistence = persistence(PersistenceWorkspaceObjects, PersistenceDatabaseConnection)
		}, wantErr: "no connections.database input"},
		{name: "website on an internal template", spec: app, mutate: func(s *TemplateSpec) {
			s.Exposure = ExposureInternal
		}, wantErr: "nothing is published"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := tc.spec()
			if tc.mutate != nil {
				tc.mutate(&spec)
			}
			err := spec.ValidateProvides()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateProvides() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateProvides() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateUniversalVerbsRequiresAllowUnsynced(t *testing.T) {
	verbs := func(allowUnsynced bool) *TemplateVerbs {
		return &TemplateVerbs{
			RuntimeNamespacePath: universalRuntimeNamespace,
			TokenSecretPath:      universalControlSecret,
			Endpoints:            map[string]TemplateVerbsEndpoint{"runtime-status": {FromStatus: true}},
			Components: map[string]TemplateVerbsComponent{
				"workspace": {
					Endpoints: map[string]TemplateVerbsEndpoint{
						"workspace": {ServicePath: universalControlService, Port: "control", UpstreamPath: "/workspace", Methods: []string{"GET", "POST"}},
						"sync":      {ServicePath: universalControlService, Port: "control", UpstreamPath: "/sync", Methods: []string{"POST"}},
						"restart":   {ServicePath: universalControlService, Port: "control", UpstreamPath: "/restart", Methods: []string{"POST"}},
						"log":       {ServicePath: universalControlService, Port: "control", UpstreamPath: "/logs", Methods: []string{"GET"}, Stream: true},
						"process":   {ServicePath: universalControlService, Port: "control", UpstreamPath: "/status", Methods: []string{"GET"}},
					},
					Exec: &TemplateVerbsExec{
						MaxTimeoutSeconds: 120,
						MaxOutputBytes:    262144,
						AllowUnsynced:     allowUnsynced,
					},
				},
			},
		}
	}
	if err := validateUniversalVerbs(verbs(true)); err != nil {
		t.Fatalf("validateUniversalVerbs(allowUnsynced=true) = %v, want nil", err)
	}
	if err := validateUniversalVerbs(verbs(false)); err == nil || !strings.Contains(err.Error(), "allowUnsynced=true") {
		t.Fatalf("validateUniversalVerbs(allowUnsynced=false) = %v, want allowUnsynced=true error", err)
	}
}
