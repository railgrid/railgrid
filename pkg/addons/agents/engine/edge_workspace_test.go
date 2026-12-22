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

package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestEdgeWorkspaceFromSettingsIsolationFromSidebarFolder(t *testing.T) {
	sidebarOnly := json.RawMessage(`{"folder":"My Chats"}`)
	if _, ok := EdgeWorkspaceFromSettings(sidebarOnly); ok {
		t.Fatal("sidebar settings.folder must never be treated as edgeWorkspace")
	}
	bound := json.RawMessage(`{"folder":"My Chats","edgeWorkspace":{"primaryFolderId":"railgrid","additionalFolderIds":["providers"],"mode":"worktree"}}`)
	got, ok := EdgeWorkspaceFromSettings(bound)
	if !ok {
		t.Fatal("expected edgeWorkspace to parse")
	}
	if got.PrimaryFolderID != "railgrid" || len(got.AdditionalFolderIDs) != 1 || got.AdditionalFolderIDs[0] != "providers" || got.Mode != "worktree" {
		t.Fatalf("unexpected parsed setting: %+v", got)
	}
}

func TestResolveEdgeFolderWorkspaceFromObject(t *testing.T) {
	edge := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "edges.railgrid.ai/v1alpha1",
			"kind":       "LinuxServer",
			"metadata":   map[string]any{"name": "dev-server"},
			"spec": map[string]any{
				"folders": []any{
					map[string]any{"id": "railgrid", "displayName": "Railgrid", "path": "/repos/railgrid", "allowDirect": true},
					map[string]any{"id": "providers", "displayName": "Providers", "path": "/repos/providers", "allowDirect": false},
					map[string]any{"id": "blocked", "path": "/etc"},
				},
				"folderSets": []any{
					map[string]any{
						"id":                  "full-stack",
						"displayName":         "Full Stack",
						"primaryFolderId":     "railgrid",
						"additionalFolderIds": []any{"providers"},
					},
				},
			},
			"status": map[string]any{
				"folders": []any{
					map[string]any{"id": "railgrid", "path": "/repos/railgrid", "ready": true, "isGitRepo": true, "allowDirect": true, "defaultMode": "worktree"},
					map[string]any{"id": "providers", "path": "/repos/providers", "ready": true, "isGitRepo": true, "allowDirect": false, "defaultMode": "worktree"},
					map[string]any{"id": "blocked", "path": "/etc", "ready": false, "reason": "outside allowed roots"},
				},
			},
		},
	}

	// Folder set expands cleanly.
	req, prompt, err := resolveEdgeFolderWorkspaceFromObject("dev-server", edge, &EdgeWorkspaceSetting{FolderSetID: "full-stack"})
	if err != nil {
		t.Fatalf("expected folder set to resolve: %v", err)
	}
	if req.PrimaryFolderID != "railgrid" || len(req.AdditionalFolderIDs) != 1 || req.AdditionalFolderIDs[0] != "providers" || req.Mode != "worktree" {
		t.Fatalf("unexpected request: %+v", req)
	}
	if !strings.Contains(prompt, "Do NOT scaffold") || !strings.Contains(prompt, `"Railgrid" (railgrid)`) || !strings.Contains(prompt, `"Providers" (providers)`) {
		t.Fatalf("unexpected prompt: %s", prompt)
	}
	if !strings.Contains(prompt, "repository-relative paths") || !strings.Contains(prompt, "file:// URLs") {
		t.Fatalf("expected repo-relative path guidance in prompt: %s", prompt)
	}

	// Direct mode refused when sibling disallows direct.
	if _, _, err := resolveEdgeFolderWorkspaceFromObject("dev-server", edge, &EdgeWorkspaceSetting{
		PrimaryFolderID:     "railgrid",
		AdditionalFolderIDs: []string{"providers"},
		Mode:                "direct",
	}); err == nil {
		t.Fatal("expected direct mode denied when sibling allowDirect=false")
	}

	// Blocked folder fails with host reason.
	if _, _, err := resolveEdgeFolderWorkspaceFromObject("dev-server", edge, &EdgeWorkspaceSetting{
		PrimaryFolderID: "blocked",
	}); err == nil || !strings.Contains(err.Error(), "outside allowed roots") {
		t.Fatalf("expected blocked folder error with host reason, got %v", err)
	}

	// Unenrolled folder (absent from spec.folders) is denied even if status exists.
	if _, _, err := resolveEdgeFolderWorkspaceFromObject("dev-server", edge, &EdgeWorkspaceSetting{
		PrimaryFolderID: "unenrolled",
	}); err == nil || !strings.Contains(err.Error(), "not enrolled") {
		t.Fatalf("expected unenrolled folder error, got %v", err)
	}
}
