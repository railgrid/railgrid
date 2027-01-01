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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	sdkinfra "github.com/railgrid/railgrid/pkg/addons/sdk/infrastructure"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func wrapInfraVW(h http.Handler, cluster, who string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := genericapirequest.WithUser(r.Context(), &user.DefaultInfo{Name: who, Groups: []string{"system:authenticated"}})
		if route, ok := parseVerbPath("/clusters/" + cluster + r.URL.Path); ok {
			ctx = virtualworkspace.WithRequest(ctx, route)
		}
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
}

func contractSandboxTemplate() *infrav1alpha1.TemplateVerbs {
	return &infrav1alpha1.TemplateVerbs{
		RuntimeNamespacePath: "status.runtimeNamespace",
		TokenSecretPath:      "status.controlSecretRef",
		Endpoints: map[string]infrav1alpha1.TemplateVerbsEndpoint{
			"runtime-status": {FromStatus: true},
		},
		Components: map[string]infrav1alpha1.TemplateVerbsComponent{
			"workspace": {
				Endpoints: map[string]infrav1alpha1.TemplateVerbsEndpoint{
					"sync": {
						ServicePath: "status.components.workspace.controlServiceRef",
						Port:        "control", UpstreamPath: "/sync", Methods: []string{http.MethodPost},
					},
					"workspace": {
						ServicePath: "status.components.workspace.controlServiceRef",
						Port:        "control", UpstreamPath: "/workspace", Methods: []string{http.MethodGet, http.MethodPost},
					},
				},
				Exec: &infrav1alpha1.TemplateVerbsExec{
					AllowUnsynced:     true,
					MaxTimeoutSeconds: 120,
					MaxOutputBytes:    262144,
				},
			},
		},
	}
}

func contractSandboxInstance() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "app", "generation": int64(2)},
		"spec":     map[string]any{"template": infrav1alpha1.UniversalCodingSandboxTemplateName},
		"status": map[string]any{
			"railgridNetworkPhase": infrav1alpha1.RailgridNetworkPhaseRuntime,
			"phase":                "Ready",
			"observedGeneration":   int64(2),
			"conditions":           []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)}},
			"runtimeNamespace":     "ws-default",
			"controlSecretRef":     map[string]any{"name": "app-control", "namespace": "ws-default"},
			"components": map[string]any{"workspace": map[string]any{
				"controlServiceRef": map[string]any{"name": "app-workspace-control", "namespace": "ws-default"},
			}},
		},
	}}
}

func TestSDKInfrastructureWireContract(t *testing.T) {
	fastExecRun(t, time.Second)

	const secretStdin = "ephemeral-token-stdin"
	var lastSync sdkinfra.SyncRequest
	var lastWSPath string
	var syncConflict atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = io.WriteString(w, `{"running":true}`)
		case strings.HasSuffix(r.URL.Path, "/sync"):
			if syncConflict.Load() {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":"source revision conflict"}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &lastSync)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"phase":          "synced",
				"changed":        []string{"hello.txt"},
				"restarted":      false,
				"sourceRevision": lastSync.SourceRevision,
				"sourceDigest":   lastSync.SourceDigest,
			})
		case strings.HasSuffix(r.URL.Path, "/workspace/list"):
			lastWSPath = "/workspace/list"
			_, _ = io.WriteString(w, `{"path":".","entries":[{"path":"hello.txt","type":"file","size":5}],"sourceRevision":1,"sourceDigest":"abc"}`)
		case strings.HasSuffix(r.URL.Path, "/workspace/read"):
			lastWSPath = "/workspace/read"
			_, _ = io.WriteString(w, `{"files":[{"path":"hello.txt","content":"hello","bytes":5,"digest":"d1"}],"sourceRevision":1,"sourceDigest":"abc"}`)
		case strings.HasSuffix(r.URL.Path, "/workspace/mutate"):
			lastWSPath = "/workspace/mutate"
			_, _ = io.WriteString(w, `{"phase":"synced","changed":["hello.txt"],"sourceRevision":2,"sourceDigest":"def"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	executor := &scriptedExecutor{
		start: ExecResult{SessionID: "sess-1", RequestID: "req-1", State: "succeeded", Stdout: "ok\n"},
	}
	callers := callersIn(execCluster, contractSandboxInstance())
	h := handlerFor(
		callers,
		&fakeContract{contract: contractSandboxTemplate()},
		&fakeRuntime{host: upstream.URL},
		withExec(executor),
		withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}),
	)
	srv := wrapInfraVW(h, execCluster, testUser)
	t.Cleanup(srv.Close)

	client, err := sdkinfra.NewWithDynamic(&rest.Config{Host: srv.URL}, callers.client)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Unsynced ExecRun with Stdin.
	execRes, err := client.ExecRun(ctx, "app", "workspace", sdkinfra.ExecRequest{
		Argv:  []string{"sh", "-c", "cat"},
		Stdin: secretStdin,
	})
	if err != nil {
		t.Fatalf("ExecRun failed: %v", err)
	}
	if execRes.State != sdkinfra.ExecStateSucceeded || execRes.Stdout != "ok\n" {
		t.Fatalf("ExecRun result = %+v", execRes)
	}
	if !executor.startCall.AllowUnsynced {
		t.Fatal("expected AllowUnsynced=true on unsynced ExecRun")
	}
	if executor.startCall.Request.Stdin != secretStdin {
		t.Fatalf("handler did not forward Stdin to executor")
	}
	if strings.Contains(execRes.Stdout, secretStdin) || strings.Contains(execRes.Stderr, secretStdin) {
		t.Fatal("ExecRun echoed Stdin")
	}

	// Sync with auto ComputeSyncDigest.
	files := []sdkinfra.SyncFile{{Path: "hello.txt", Content: "hello", Encoding: sdkinfra.SyncEncodingUTF8}}
	wantDigest := sdkinfra.ComputeSyncDigest(files)
	syncRes, err := client.Sync(ctx, "app", "workspace", sdkinfra.SyncRequest{Files: files})
	if err != nil {
		t.Fatalf("Sync failed: %v", err)
	}
	if syncRes.Phase != "synced" || syncRes.SourceRevision != 1 || syncRes.SourceDigest != wantDigest {
		t.Fatalf("Sync result = %+v, want digest %s", syncRes, wantDigest)
	}

	// Workspace list, read, mutate.
	listRes, err := client.WorkspaceList(ctx, "app", "workspace", sdkinfra.WorkspaceListRequest{Path: "."})
	if err != nil || len(listRes.Entries) != 1 || lastWSPath != "/workspace/list" {
		t.Fatalf("WorkspaceList = %+v, err=%v, path=%s", listRes, err, lastWSPath)
	}
	readRes, err := client.WorkspaceRead(ctx, "app", "workspace", sdkinfra.WorkspaceReadRequest{Paths: []string{"hello.txt"}})
	if err != nil || len(readRes.Files) != 1 || readRes.Files[0].Content != "hello" || lastWSPath != "/workspace/read" {
		t.Fatalf("WorkspaceRead = %+v, err=%v, path=%s", readRes, err, lastWSPath)
	}
	mutRes, err := client.WorkspaceMutate(ctx, "app", "workspace", sdkinfra.WorkspaceMutateRequest{
		ExpectedRevision: 1,
		ExpectedDigest:   "abc",
		Operations:       []sdkinfra.WorkspaceMutationOp{{Operation: "write", Path: "hello.txt", Content: "world"}},
	})
	if err != nil || mutRes.SourceRevision != 2 || lastWSPath != "/workspace/mutate" {
		t.Fatalf("WorkspaceMutate = %+v, err=%v, path=%s", mutRes, err, lastWSPath)
	}

	// RuntimeStatus.
	status, err := client.RuntimeStatus(ctx, "app")
	if err != nil {
		t.Fatalf("RuntimeStatus failed: %v", err)
	}
	if status["runtimeNamespace"] != "ws-default" {
		t.Fatalf("RuntimeStatus = %+v", status)
	}

	// Verify sync request payload forwarded to upstream matches client expectations.
	if lastSync.SourceRevision != 1 || lastSync.SourceDigest != wantDigest || len(lastSync.Files) != 1 || lastSync.Files[0].Path != "hello.txt" {
		t.Fatalf("upstream sync payload = %+v", lastSync)
	}

	// Upstream 409 Conflict propagates as *sdkinfra.HTTPError with Status 409.
	syncConflict.Store(true)
	_, err = client.Sync(ctx, "app", "workspace", sdkinfra.SyncRequest{Files: files})
	syncConflict.Store(false)
	var syncErr *sdkinfra.HTTPError
	if !errors.As(err, &syncErr) || syncErr.Status != http.StatusConflict {
		t.Fatalf("Sync on upstream 409 error = %v, want *sdkinfra.HTTPError{Status: 409}", err)
	}

	// Missing instance returns *sdkinfra.HTTPError with Status 404 from RuntimeStatus.
	if _, err := client.RuntimeStatus(ctx, "missing"); err == nil {
		t.Fatal("RuntimeStatus(missing) unexpectedly succeeded")
	} else {
		var httpErr *sdkinfra.HTTPError
		if !errors.As(err, &httpErr) || httpErr.Status != http.StatusNotFound {
			t.Fatalf("RuntimeStatus(missing) error = %v, want *sdkinfra.HTTPError{Status: 404}", err)
		}
	}

	// Disallowed unsynced exec (AllowUnsynced: false + no applied source) returns error via SDK client.
	strictContract := contractSandboxTemplate()
	wsComp := strictContract.Components["workspace"]
	wsComp.Exec.AllowUnsynced = false
	strictContract.Components["workspace"] = wsComp
	strictH := handlerFor(
		callers,
		&fakeContract{contract: strictContract},
		&fakeRuntime{host: upstream.URL},
		withExec(executor),
		withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}),
	)
	strictSrv := wrapInfraVW(strictH, execCluster, testUser)
	t.Cleanup(strictSrv.Close)
	strictClient, err := sdkinfra.NewWithDynamic(&rest.Config{Host: strictSrv.URL}, callers.client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strictClient.ExecRun(ctx, "app", "workspace", sdkinfra.ExecRequest{Argv: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "no applied source revision") {
		t.Fatalf("strict ExecRun without applied source error = %v, want no applied source rejection", err)
	}
}
