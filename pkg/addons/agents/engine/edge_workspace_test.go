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
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	runnerharness "github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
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

type resolveCall struct {
	workspaceKey string
	folderID     string
	mode         string
	paths        []string
}

type fakeFolderFilesResolver struct {
	calls []resolveCall
	fn    func(ctx context.Context, workspaceKey, folderID, mode string, paths []string) (runner.WorkspaceFileResolveResponse, error)
}

func (f *fakeFolderFilesResolver) FolderFilesResolve(ctx context.Context, workspaceKey, folderID, mode string, paths []string) (runner.WorkspaceFileResolveResponse, error) {
	cp := append([]string(nil), paths...)
	f.calls = append(f.calls, resolveCall{workspaceKey: workspaceKey, folderID: folderID, mode: mode, paths: cp})
	return f.fn(ctx, workspaceKey, folderID, mode, cp)
}

func newResolveTestAdapter(t *testing.T, sessionID string, settings, runtimeState json.RawMessage, resolver folderFilesResolver) (*Adapter, assistant.Scope, assistant.Viewer, *agentsv1alpha1.Agent) {
	t.Helper()
	ctx := t.Context()
	store := assistantmemory.New()
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: "codex", OwnerUID: "agent-uid"}
	viewer := assistant.Viewer{User: "u1"}
	if _, err := store.CreateSession(ctx, assistant.Session{
		Scope:        scope,
		ID:           sessionID,
		CreatedBy:    viewer.User,
		Visibility:   assistant.VisibilityShared,
		Settings:     settings,
		RuntimeState: runtimeState,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	edge := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "edges.railgrid.ai/v1alpha1",
			"kind":       "LinuxServer",
			"metadata":   map[string]any{"name": "dev-server"},
			"spec": map[string]any{
				"folders": []any{
					map[string]any{"id": "primary", "path": "/repos/primary", "allowDirect": true},
					map[string]any{"id": "secondary", "path": "/repos/secondary", "allowDirect": true},
				},
			},
			"status": map[string]any{
				"folders": []any{
					map[string]any{"id": "primary", "path": "/repos/primary", "ready": true, "isGitRepo": true},
					map[string]any{"id": "secondary", "path": "/repos/secondary", "ready": true, "isGitRepo": true},
				},
			},
		},
	}
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "dev-server"},
					Harness: agentsv1alpha1.HarnessCodex,
				},
			},
		},
	}
	c := fakes.Client(edge, agent)
	a := &Adapter{
		store: store,
		hooks: &Hooks{Clusters: fakes.Manager{C: c}},
		sessionFilesResolver: func(context.Context, string, *agentsv1alpha1.Agent) (folderFilesResolver, error) {
			return resolver, nil
		},
	}
	return a, scope, viewer, agent
}

func TestAdapterSessionWorkspaceFilesResolve(t *testing.T) {
	ctx := t.Context()
	settings := json.RawMessage(`{"edgeWorkspace":{"primaryFolderId":"primary","additionalFolderIds":["secondary"],"mode":"worktree"}}`)
	worktreeState := json.RawMessage(`{"harness":{"taskID":"ws-1","folderWorkspace":{"workspaceKey":"ws-1","mode":"worktree","primaryFolderId":"primary","additionalFolders":[{"id":"secondary","mode":"worktree"}]}}}`)

	t.Run("primary matches are excluded from secondary lookup and unmatched inputs fall through", func(t *testing.T) {
		fake := &fakeFolderFilesResolver{
			fn: func(_ context.Context, _ string, folderID, _ string, paths []string) (runner.WorkspaceFileResolveResponse, error) {
				if folderID == "primary" {
					return runner.WorkspaceFileResolveResponse{
						Matches: []runner.WorkspaceFileResolveMatch{
							{Input: "a.go", FolderID: "primary", Path: "a.go"},
						},
					}, nil
				}
				return runner.WorkspaceFileResolveResponse{
					Matches: []runner.WorkspaceFileResolveMatch{
						{Input: "b.go", FolderID: "secondary", Path: "b.go"},
					},
				}, nil
			},
		}
		a, scope, viewer, agent := newResolveTestAdapter(t, "s-merge", settings, worktreeState, fake)
		got, err := a.SessionWorkspaceFilesResolve(ctx, scope, viewer, "c1", agent, "s-merge", []string{"a.go", "b.go", "missing.go"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(fake.calls) != 2 {
			t.Fatalf("expected 2 resolver calls, got %d: %+v", len(fake.calls), fake.calls)
		}
		if fake.calls[0].folderID != "primary" || fake.calls[0].workspaceKey != "ws-1" || !slices.Equal(fake.calls[0].paths, []string{"a.go", "b.go", "missing.go"}) {
			t.Fatalf("unexpected primary call: %+v", fake.calls[0])
		}
		if fake.calls[1].folderID != "secondary" || !slices.Equal(fake.calls[1].paths, []string{"b.go", "missing.go"}) {
			t.Fatalf("expected secondary call without matched a.go, got: %+v", fake.calls[1])
		}
		if len(got.Matches) != 2 || got.Matches[0].FolderID != "primary" || got.Matches[0].Input != "a.go" || got.Matches[1].FolderID != "secondary" || got.Matches[1].Input != "b.go" {
			t.Fatalf("unexpected merged matches: %+v", got.Matches)
		}
	})

	t.Run("primary folder error is returned", func(t *testing.T) {
		wantErr := errors.New("primary runner unavailable")
		fake := &fakeFolderFilesResolver{
			fn: func(context.Context, string, string, string, []string) (runner.WorkspaceFileResolveResponse, error) {
				return runner.WorkspaceFileResolveResponse{}, wantErr
			},
		}
		a, scope, viewer, agent := newResolveTestAdapter(t, "s-primary-err", settings, worktreeState, fake)
		_, err := a.SessionWorkspaceFilesResolve(ctx, scope, viewer, "c1", agent, "s-primary-err", []string{"a.go"})
		if !errors.Is(err, wantErr) {
			t.Fatalf("got err %v, want %v", err, wantErr)
		}
	})

	t.Run("secondary folder error preserves primary matches", func(t *testing.T) {
		fake := &fakeFolderFilesResolver{
			fn: func(_ context.Context, _ string, folderID, _ string, _ []string) (runner.WorkspaceFileResolveResponse, error) {
				if folderID == "primary" {
					return runner.WorkspaceFileResolveResponse{
						Matches: []runner.WorkspaceFileResolveMatch{
							{Input: "a.go", FolderID: "primary", Path: "a.go"},
						},
					}, nil
				}
				return runner.WorkspaceFileResolveResponse{}, errors.New("secondary offline")
			},
		}
		a, scope, viewer, agent := newResolveTestAdapter(t, "s-sec-err", settings, worktreeState, fake)
		got, err := a.SessionWorkspaceFilesResolve(ctx, scope, viewer, "c1", agent, "s-sec-err", []string{"a.go", "b.go"})
		if err != nil {
			t.Fatalf("expected secondary error to be ignored, got %v", err)
		}
		if len(got.Matches) != 1 || got.Matches[0].Input != "a.go" {
			t.Fatalf("expected primary match preserved, got %+v", got.Matches)
		}
	})

	t.Run("blanks, duplicates, and inputs beyond 128 are trimmed", func(t *testing.T) {
		fake := &fakeFolderFilesResolver{
			fn: func(_ context.Context, _ string, _ string, _ string, paths []string) (runner.WorkspaceFileResolveResponse, error) {
				return runner.WorkspaceFileResolveResponse{Matches: []runner.WorkspaceFileResolveMatch{}}, nil
			},
		}
		inputs := make([]string, 0, 145)
		inputs = append(inputs, "", "   ", "file-0.go", "file-0.go")
		for i := range 140 {
			inputs = append(inputs, fmt.Sprintf("file-%d.go", i))
		}
		a, scope, viewer, agent := newResolveTestAdapter(t, "s-cap", settings, worktreeState, fake)
		if _, err := a.SessionWorkspaceFilesResolve(ctx, scope, viewer, "c1", agent, "s-cap", inputs); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(fake.calls) == 0 {
			t.Fatal("expected resolver to be called")
		}
		if gotLen := len(fake.calls[0].paths); gotLen != maxWorkspaceResolveInputs {
			t.Fatalf("expected %d capped paths, got %d", maxWorkspaceResolveInputs, gotLen)
		}
		seen := make(map[string]struct{}, len(fake.calls[0].paths))
		for _, p := range fake.calls[0].paths {
			if strings.TrimSpace(p) == "" {
				t.Fatalf("expected blank input trimmed, got %q", p)
			}
			if _, dup := seen[p]; dup {
				t.Fatalf("expected duplicate input removed, got %q", p)
			}
			seen[p] = struct{}{}
		}
	})

	t.Run("mixed per-folder modes without workspaceKey resolve direct folders only", func(t *testing.T) {
		mixedState := json.RawMessage(`{"harness":{"folderWorkspace":{"mode":"worktree","primaryFolderId":"primary","additionalFolders":[{"id":"secondary","mode":"direct"}]}}}`)
		fake := &fakeFolderFilesResolver{
			fn: func(_ context.Context, wsKey, folderID, mode string, _ []string) (runner.WorkspaceFileResolveResponse, error) {
				if wsKey != "direct" || folderID != "secondary" || mode != "direct" {
					t.Errorf("unexpected call: key=%q folder=%q mode=%q", wsKey, folderID, mode)
				}
				return runner.WorkspaceFileResolveResponse{
					Matches: []runner.WorkspaceFileResolveMatch{
						{Input: "sec.go", FolderID: "secondary", Path: "sec.go"},
					},
				}, nil
			},
		}
		a, scope, viewer, agent := newResolveTestAdapter(t, "s-mixed", settings, mixedState, fake)
		got, err := a.SessionWorkspaceFilesResolve(ctx, scope, viewer, "c1", agent, "s-mixed", []string{"sec.go"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(fake.calls) != 1 || fake.calls[0].folderID != "secondary" || fake.calls[0].workspaceKey != "direct" {
			t.Fatalf("expected only direct secondary folder queried, got %+v", fake.calls)
		}
		if len(got.Matches) != 1 || got.Matches[0].FolderID != "secondary" {
			t.Fatalf("unexpected matches: %+v", got.Matches)
		}
	})

	t.Run("unresolvable folders skip runner call and return empty non-nil matches", func(t *testing.T) {
		unboundState := json.RawMessage(`{"harness":{"folderWorkspace":{"mode":"worktree","primaryFolderId":"primary","additionalFolders":[{"id":"secondary","mode":"worktree"}]}}}`)
		fake := &fakeFolderFilesResolver{
			fn: func(context.Context, string, string, string, []string) (runner.WorkspaceFileResolveResponse, error) {
				t.Fatal("resolver should not be called when no folder is resolvable")
				return runner.WorkspaceFileResolveResponse{}, nil
			},
		}
		a, scope, viewer, agent := newResolveTestAdapter(t, "s-unbound", settings, unboundState, fake)
		got, err := a.SessionWorkspaceFilesResolve(ctx, scope, viewer, "c1", agent, "s-unbound", []string{"a.go"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Matches == nil || len(got.Matches) != 0 {
			t.Fatalf("expected empty non-nil matches, got %#v", got.Matches)
		}
		if len(fake.calls) != 0 {
			t.Fatalf("expected 0 resolver calls, got %d", len(fake.calls))
		}
	})
}

func TestDiscardSessionWorkspaceCreatorAuth(t *testing.T) {
	ctx := t.Context()
	settings := json.RawMessage(`{"edgeWorkspace":{"primaryFolderId":"primary","mode":"direct"}}`)
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", UID: "agent-uid"},
	}
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: "codex", OwnerUID: "agent-uid"}

	tests := []struct {
		name      string
		createdBy string
		caller    string
		wantErr   error
	}{
		{name: "exact creator match", createdBy: "system:serviceaccount:default:factory", caller: "system:serviceaccount:default:factory", wantErr: ErrWorkspaceDirectMode},
		{name: "legacy leading slash creator match", createdBy: "/system:serviceaccount:default:factory", caller: "system:serviceaccount:default:factory", wantErr: ErrWorkspaceDirectMode},
		{name: "non-creator rejected", createdBy: "/system:serviceaccount:default:factory", caller: "system:serviceaccount:default:other", wantErr: ErrWorkspaceForbidden},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := assistantmemory.New()
			if _, err := store.CreateSession(ctx, assistant.Session{
				Scope:      scope,
				ID:         "sess-discard",
				CreatedBy:  tc.createdBy,
				Visibility: assistant.VisibilityShared,
				Settings:   settings,
			}); err != nil {
				t.Fatalf("create session: %v", err)
			}
			a := &Adapter{store: store}
			err := a.DiscardSessionWorkspace(ctx, scope, assistant.Viewer{User: tc.caller}, "c1", agent, "sess-discard")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("DiscardSessionWorkspace error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestEdgeSessionMetaOlderRunnerFallbackAndClamping(t *testing.T) {
	ctx := t.Context()
	const cluster = "c1"
	const edgeName = "dev-box"

	var sessionMetaHandler http.HandlerFunc
	capsPayload := runner.Capabilities{
		ProtocolVersion: runner.ProtocolVersion,
		RunnerID:        "runner-1",
		Version:         "0.1.0",
		Ready:           true,
		Harnesses: []runner.HarnessCapability{{
			Name:    "antigravity",
			Version: "1.6.4",
			Ready:   true,
			ConfigOptions: []runnerharness.ConfigOption{{
				ID:           "mode",
				Name:         "Mode",
				Category:     "mode",
				CurrentValue: "default",
				Options: []runnerharness.ConfigOptionEntry{
					{Value: "default", Name: "Ask"},
					{Value: "acceptEdits", Name: "Accept edits"},
					{Value: "bypassPermissions", Name: "Bypass permissions"},
				},
			}},
			AvailableCommands: []runnerharness.AvailableCommand{
				{Name: "cap-cmd", Description: "From capabilities fallback"},
			},
		}},
	}

	mux := http.NewServeMux()
	base := "/clusters/" + cluster
	edgePath := base + "/apis/edges.railgrid.ai/v1alpha1/linuxservers/" + edgeName
	harnessBase := edgePath + "/harness/antigravity"
	mux.HandleFunc(edgePath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "edges.railgrid.ai/v1alpha1",
			"kind":       "LinuxServer",
			"metadata":   map[string]any{"name": edgeName},
			"status": map[string]any{
				"phase":     "Connected",
				"harnesses": []any{map[string]any{"name": "antigravity", "detected": true, "enabled": true, "ready": true}},
			},
		})
	})
	mux.HandleFunc(harnessBase+"/runner/v1/capabilities", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(capsPayload)
	})
	mux.HandleFunc(harnessBase+"/runner/v1/session-meta", func(w http.ResponseWriter, r *http.Request) {
		sessionMetaHandler(w, r)
	})

	tlsSrv := httptest.NewTLSServer(mux)
	t.Cleanup(tlsSrv.Close)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})

	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agy-bot", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			Autonomy: agentsv1alpha1.AutonomyAsk, // ceiling = acceptEdits
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					Harness: agentsv1alpha1.HarnessAntigravity,
					EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: edgeName},
				},
			},
		},
	}
	adapter, err := New(Options{
		Hooks: &Hooks{Clusters: fakes.Manager{C: fakes.Client(agent)}, Identities: allowAllIdentities{}, Store: storememory.New()},
		Store: assistantmemory.New(),
		KCP: &rest.Config{
			Host:            tlsSrv.URL + "/clusters/root",
			TLSClientConfig: rest.TLSClientConfig{CAData: caPEM},
		},
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatalf("New adapter: %v", err)
	}
	t.Cleanup(adapter.Close)

	// 1. Older runner returns HTTP 404 with JSON runner.Error{Code: "unavailable", Message: "runner route not found"}
	//    which runnerclient decodes as *runner.Error (not *HTTPError). EdgeSessionMeta must fall back to Capabilities()
	//    and clamp configOptions to the agent's autonomy ceiling.
	sessionMetaHandler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(runner.Error{
			Code:      runner.ErrorUnavailable,
			Retryable: false,
			Message:   "runner route not found",
		})
	}
	fallbackRes, err := adapter.EdgeSessionMeta(ctx, cluster, agent, "repo-1")
	if err != nil {
		t.Fatalf("EdgeSessionMeta older-runner fallback failed: %v", err)
	}
	if fallbackRes.Harness != "antigravity" {
		t.Fatalf("fallback harness = %q, want antigravity", fallbackRes.Harness)
	}
	if len(fallbackRes.ConfigOptions) != 1 || len(fallbackRes.ConfigOptions[0].Options) != 2 {
		t.Fatalf("expected clamped fallback configOptions (bypassPermissions removed), got %+v", fallbackRes.ConfigOptions)
	}
	if len(fallbackRes.AvailableCommands) != 1 || fallbackRes.AvailableCommands[0].Name != "cap-cmd" {
		t.Fatalf("expected fallback availableCommands from Capabilities(), got %+v", fallbackRes.AvailableCommands)
	}

	// 2. Upgraded runner returns 200 OK with folder-scoped commands + configOptions (also clamped to agent ceiling).
	sessionMetaHandler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runner.SessionMetaResponse{
			Harness:  "antigravity",
			FolderID: r.URL.Query().Get("folderId"),
			ConfigOptions: []runnerharness.ConfigOption{{
				ID:           "mode",
				Name:         "Mode",
				Category:     "mode",
				CurrentValue: "default",
				Options: []runnerharness.ConfigOptionEntry{
					{Value: "default", Name: "Ask"},
					{Value: "bypassPermissions", Name: "Bypass permissions"},
				},
			}},
			AvailableCommands: []runnerharness.AvailableCommand{
				{Name: "grill-me", Description: "Interview me to align on a plan."},
			},
		})
	}
	liveRes, err := adapter.EdgeSessionMeta(ctx, cluster, agent, "repo-1")
	if err != nil {
		t.Fatalf("EdgeSessionMeta live failed: %v", err)
	}
	if len(liveRes.ConfigOptions) != 1 || len(liveRes.ConfigOptions[0].Options) != 1 || liveRes.ConfigOptions[0].Options[0].Value != "default" {
		t.Fatalf("expected clamped live configOptions, got %+v", liveRes.ConfigOptions)
	}
	if len(liveRes.AvailableCommands) != 1 || liveRes.AvailableCommands[0].Name != "grill-me" {
		t.Fatalf("expected live grill-me command, got %+v", liveRes.AvailableCommands)
	}

	// 3. Upgraded runner returning explicit 404 ErrorNotFound for an unknown folder must propagate, not fall back.
	sessionMetaHandler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(runner.Error{
			Code:      runner.ErrorNotFound,
			Retryable: false,
			Message:   `enrolled folder "missing" not found`,
		})
	}
	if _, err := adapter.EdgeSessionMeta(ctx, cluster, agent, "missing"); err == nil {
		t.Fatal("expected explicit folder not_found error to propagate")
	}
}

func TestEnsureSessionAndSetConfigOptionGuards(t *testing.T) {
	ctx := t.Context()
	const cluster = "c1"
	const edgeName = "dev-box"

	var gotOpenReq runner.OpenSessionRequest
	var getSessionHandler http.HandlerFunc
	mux := http.NewServeMux()
	base := "/clusters/" + cluster
	edgePath := base + "/apis/edges.railgrid.ai/v1alpha1/linuxservers/" + edgeName
	harnessBase := edgePath + "/harness/antigravity"
	mux.HandleFunc(edgePath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "edges.railgrid.ai/v1alpha1",
			"kind":       "LinuxServer",
			"metadata":   map[string]any{"name": edgeName},
			"status": map[string]any{
				"phase":     "Connected",
				"harnesses": []any{map[string]any{"name": "antigravity", "detected": true, "enabled": true, "ready": true}},
			},
		})
	})
	mux.HandleFunc(harnessBase+"/runner/v1/capabilities", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runner.Capabilities{
			ProtocolVersion: runner.ProtocolVersion,
			RunnerID:        "runner-1",
			Ready:           true,
			Verification:    []string{runner.ACPSessionsCapability},
			Harnesses:       []runner.HarnessCapability{{Name: "antigravity", Ready: true}},
		})
	})
	mux.HandleFunc(harnessBase+"/runner/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotOpenReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runner.SessionInfo{
			SessionID:   "ses-ensured",
			CurrentMode: "default",
			Warm:        true,
			ConfigOptions: []runnerharness.ConfigOption{{
				ID:           "mode",
				Category:     "mode",
				CurrentValue: "default",
				Options: []runnerharness.ConfigOptionEntry{
					{Value: "default", Name: "Default"},
					{Value: "bypassPermissions", Name: "Bypass"},
				},
			}},
		})
	})
	mux.HandleFunc(harnessBase+"/runner/v1/sessions/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/config") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(runner.SessionConfigResponse{
				ConfigOptions: []runnerharness.ConfigOption{
					{ID: "model", Category: "model", CurrentValue: "m1"},
					{
						ID:           "mode",
						Category:     "mode",
						CurrentValue: "default",
						Options: []runnerharness.ConfigOptionEntry{
							{Value: "default", Name: "Default"},
							{Value: "bypassPermissions", Name: "Bypass"},
						},
					},
				},
			})
			return
		}
		getSessionHandler(w, r)
	})

	tlsSrv := httptest.NewTLSServer(mux)
	t.Cleanup(tlsSrv.Close)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})

	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agy-bot", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			Autonomy: agentsv1alpha1.AutonomyAsk,
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					Harness: agentsv1alpha1.HarnessAntigravity,
					EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: edgeName},
				},
			},
		},
	}
	store := assistantmemory.New()
	scope := assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: "agy-bot", OwnerUID: "agent-uid"}
	viewer := assistant.Viewer{User: "u1"}
	if _, err := store.CreateSession(ctx, assistant.Session{
		Scope:      scope,
		ID:         "chat-1",
		CreatedBy:  viewer.User,
		Visibility: assistant.VisibilityShared,
	}); err != nil {
		t.Fatal(err)
	}
	adapter, err := New(Options{
		Hooks: &Hooks{Clusters: fakes.Manager{C: fakes.Client(agent)}, Identities: allowAllIdentities{}, Store: storememory.New()},
		Store: store,
		KCP: &rest.Config{
			Host:            tlsSrv.URL + "/clusters/root",
			TLSClientConfig: rest.TLSClientConfig{CAData: caPEM},
		},
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)

	// EnsureSession passes taskKey as WorkspaceID (never "persistent") and clamps options.
	info, err := adapter.EnsureSession(ctx, scope, viewer, cluster, agent, "chat-1")
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	if gotOpenReq.WorkspaceID == "" || gotOpenReq.WorkspaceID == "persistent" {
		t.Fatalf("unexpected OpenSession WorkspaceID = %q", gotOpenReq.WorkspaceID)
	}
	if len(info.ConfigOptions) != 1 || len(info.ConfigOptions[0].Options) != 1 || info.ConfigOptions[0].Options[0].Value != "default" {
		t.Fatalf("EnsureSession did not clamp configOptions: %+v", info.ConfigOptions)
	}

	// Non-404 GetSession error must propagate rather than silently opening a new session.
	getSessionHandler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(runner.Error{Code: runner.ErrorUnavailable, Retryable: true, Message: "runner down"})
	}
	if _, err := adapter.EnsureSession(ctx, scope, viewer, cluster, agent, "chat-1"); err == nil {
		t.Fatal("expected non-404 GetSession error to propagate")
	}

	// Evicted 0-turn existingID must call OpenSession with empty SessionID so the runner keeps HasTurn=false.
	if _, err := store.CreateSession(ctx, assistant.Session{
		Scope:        scope,
		ID:           "chat-evicted",
		CreatedBy:    viewer.User,
		Visibility:   assistant.VisibilityShared,
		RuntimeState: json.RawMessage(`{"harness":{"sessionID":"ses-evicted-0","preOpened":true,"hasTurn":false}}`),
	}); err != nil {
		t.Fatal(err)
	}
	gotOpenReq = runner.OpenSessionRequest{}
	getSessionHandler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(runner.Error{Code: runner.ErrorNotFound, Message: "not found"})
	}
	if _, err := adapter.EnsureSession(ctx, scope, viewer, cluster, agent, "chat-evicted"); err != nil {
		t.Fatalf("EnsureSession evicted 0-turn: %v", err)
	}
	if gotOpenReq.SessionID != "" {
		t.Fatalf("OpenSession SessionID for evicted 0-turn session = %q, want empty", gotOpenReq.SessionID)
	}

	// SetSessionConfigOption rejects model/effort IDs and clamps returned options.
	for _, forbiddenID := range []string{"model", "reasoning_effort", "thought_level"} {
		if _, err := adapter.SetSessionConfigOption(ctx, scope, viewer, cluster, agent, "chat-1", forbiddenID, "x"); err == nil {
			t.Fatalf("expected error for forbidden configID %q", forbiddenID)
		}
	}
	upd, err := adapter.SetSessionConfigOption(ctx, scope, viewer, cluster, agent, "chat-1", "mode", "default")
	if err != nil {
		t.Fatalf("SetSessionConfigOption: %v", err)
	}
	if !upd.AppliedLive || len(upd.ConfigOptions) != 1 || upd.ConfigOptions[0].ID != "mode" || len(upd.ConfigOptions[0].Options) != 1 {
		t.Fatalf("unexpected SetSessionConfigOption result: %+v", upd)
	}
}

func TestHasPromptedHarnessSessionForEdgeRespectsPreOpened(t *testing.T) {
	preOpened := json.RawMessage(`{"harness":{"sessionID":"ses-1","address":"a1","epoch":1,"preOpened":true,"hasTurn":false}}`)
	if hasPromptedHarnessSessionForEdge(preOpened, "a1") {
		t.Fatal("preOpened session with epoch=1 and hasTurn=false must not be treated as prompted")
	}
	prompted := json.RawMessage(`{"harness":{"sessionID":"ses-1","address":"a1","epoch":1,"preOpened":false,"hasTurn":true}}`)
	if !hasPromptedHarnessSessionForEdge(prompted, "a1") {
		t.Fatal("session with hasTurn=true must be treated as prompted")
	}
}
