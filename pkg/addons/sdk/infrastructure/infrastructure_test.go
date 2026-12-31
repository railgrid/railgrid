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
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

const testWidgetCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.dev
spec:
  group: example.dev
  scope: Cluster
  names:
    plural: widgets
    singular: widget
    kind: Widget
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
`

func newFastTestClient(t *testing.T, serverURL string) *Client {
	t.Helper()
	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		Templates: "TemplateList",
		Instances: "InstanceList",
	})
	client, err := NewWithDynamic(&rest.Config{Host: serverURL}, dyn)
	if err != nil {
		t.Fatal(err)
	}
	client.retryAttempts = 4
	client.retryInitial = 5 * time.Millisecond
	client.retryMax = 15 * time.Millisecond
	client.execPollInitial = 5 * time.Millisecond
	client.execPollMax = 15 * time.Millisecond
	return client
}

func TestUseHelpersValidation(t *testing.T) {
	tests := []struct {
		name      string
		use       addon.Use
		want      []string
		forbidden []string
	}{
		{
			name: "templates read",
			use:  UseTemplatesRead(),
			want: []string{"templates"},
			forbidden: []string{
				"instances", "instances/sync", "instances/exec", "instances/workspace",
				"instances/runtime-status", "instances/process", "instances/log", "instances/restart",
			},
		},
		{
			name: "instances exec least privilege",
			use:  UseInstancesExec(),
			want: []string{
				"templates", "instances",
				"instances/exec", "instances/runtime-status", "instances/process",
			},
			forbidden: []string{
				"instances/sync", "instances/workspace", "instances/log", "instances/restart",
			},
		},
		{
			name: "sandbox instances full",
			use:  UseSandboxInstances(),
			want: []string{
				"templates", "instances",
				"instances/sync", "instances/exec", "instances/workspace",
				"instances/runtime-status", "instances/process", "instances/log", "instances/restart",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := addon.Addon{
				Name:    "test-consumer",
				Group:   "example.dev",
				Version: "v1",
				CRDs:    fstest.MapFS{"example.dev_widgets.yaml": {Data: []byte(testWidgetCRD)}},
				Uses:    []addon.Use{tc.use},
			}
			files, err := a.Generate()
			if err != nil {
				t.Fatalf("Generate() failed: %v", err)
			}
			export, err := install.LoadAPIExport(files)
			if err != nil {
				t.Fatalf("LoadAPIExport() failed: %v", err)
			}
			claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
			got := map[string]bool{}
			for _, raw := range claims {
				claim := raw.(map[string]any)
				if claim["group"] == Group {
					got[claim["resource"].(string)] = true
				}
			}
			for _, res := range tc.want {
				if !got[res] {
					t.Errorf("missing claim for %q; got %v", res, got)
				}
			}
			for _, res := range tc.forbidden {
				if got[res] {
					t.Errorf("unexpected claim for %q; got %v", res, got)
				}
			}
		})
	}
}

func TestComputeSyncDigest(t *testing.T) {
	binBytes := []byte{0x00, 0x01, 0xfe, 0xff}
	files := []SyncFile{
		{Path: "dir\\b.bin", Content: base64.StdEncoding.EncodeToString(binBytes), Encoding: SyncEncodingBase64},
		{Path: "./a.txt", Content: "hello"},
	}

	h := sha256.New()
	_, _ = h.Write([]byte("a.txt\x00hello\x00"))
	_, _ = h.Write([]byte("dir/b.bin\x00"))
	_, _ = h.Write(binBytes)
	_, _ = h.Write([]byte{0})
	want := hex.EncodeToString(h.Sum(nil))

	got := ComputeSyncDigest(files)
	if got != want {
		t.Fatalf("ComputeSyncDigest() = %q, want %q", got, want)
	}

	// Order independent.
	reversed := ComputeSyncDigest([]SyncFile{files[1], files[0]})
	if reversed != want {
		t.Fatalf("reversed ComputeSyncDigest() = %q, want %q", reversed, want)
	}

	// Empty slice hashes empty byte sequence.
	emptySum := sha256.Sum256(nil)
	if got := ComputeSyncDigest(nil); got != hex.EncodeToString(emptySum[:]) {
		t.Fatalf("ComputeSyncDigest(nil) = %q, want empty sha256", got)
	}
}

func TestIsTerminalExecState(t *testing.T) {
	terminal := []string{
		ExecStateSucceeded, ExecStateCompleted, ExecStateFailed,
		ExecStateTimedOut, ExecStateCanceled, ExecStateCancelled, ExecStateRejected,
	}
	for _, s := range terminal {
		if !IsTerminalExecState(s) {
			t.Errorf("IsTerminalExecState(%q) = false, want true", s)
		}
	}
	nonTerminal := []string{ExecStateQueued, ExecStateRunning, "", "unknown"}
	for _, s := range nonTerminal {
		if IsTerminalExecState(s) {
			t.Errorf("IsTerminalExecState(%q) = true, want false", s)
		}
	}
}

func TestResourcesAndWaitReady(t *testing.T) {
	scheme := runtime.NewScheme()
	tmplObj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": Group + "/" + Version,
			"kind":       "Template",
			"metadata": map[string]any{
				"name":   TemplateUniversalCodingSandbox,
				"labels": map[string]any{"railgrid.ai/platform-owned": "true"},
			},
			"spec": map[string]any{
				"displayName": "Universal coding sandbox",
				"description": "Sandbox template",
				"category":    "Development",
				"version":     "0.1.0",
				"exposure":    "internal",
				"backend":     "kro",
			},
			"status": map[string]any{
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True", "reason": "Reconciled", "message": "ok"},
				},
			},
		},
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		Templates: "TemplateList",
		Instances: "InstanceList",
	}, tmplObj)

	client, err := NewWithDynamic(&rest.Config{Host: "http://example.invalid"}, dyn)
	if err != nil {
		t.Fatal(err)
	}

	tmpl, err := client.GetTemplate(t.Context(), TemplateUniversalCodingSandbox)
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.DisplayName != "Universal coding sandbox" || !tmpl.Ready || tmpl.Exposure != "internal" {
		t.Fatalf("unexpected template info: %+v", tmpl)
	}
	tmpls, err := client.ListTemplates(t.Context())
	if err != nil || len(tmpls) != 1 {
		t.Fatalf("ListTemplates = %+v, %v", tmpls, err)
	}

	created, err := client.CreateInstance(t.Context(), CreateInstanceInput{
		Name:     "sbx-1",
		Template: TemplateUniversalCodingSandbox,
		Values:   map[string]any{"name": "sbx-1"},
		Lifecycle: &InstanceLifecycle{
			IdleTimeoutSeconds: 600,
			MaxLifetimeSeconds: 3600,
		},
		Labels:      map[string]string{"env": "test"},
		Annotations: map[string]string{"note": "hello"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "sbx-1" || created.Template != TemplateUniversalCodingSandbox || created.Labels["env"] != "test" {
		t.Fatalf("unexpected created instance: %+v", created)
	}
	raw, err := dyn.Resource(Instances).Get(t.Context(), "sbx-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	idle, found, _ := unstructured.NestedInt64(raw.Object, "spec", "lifecycle", "idleTimeoutSeconds")
	if !found || idle != 600 {
		t.Fatalf("expected spec.lifecycle.idleTimeoutSeconds=600, got %v (found=%v)", idle, found)
	}
	maxLife, found, _ := unstructured.NestedInt64(raw.Object, "spec", "lifecycle", "maxLifetimeSeconds")
	if !found || maxLife != 3600 {
		t.Fatalf("expected spec.lifecycle.maxLifetimeSeconds=3600, got %v (found=%v)", maxLife, found)
	}

	// Simulate transition: pending/setup -> ready/runtime.
	go func() {
		time.Sleep(15 * time.Millisecond)
		obj, err := dyn.Resource(Instances).Get(context.Background(), "sbx-1", metav1.GetOptions{})
		if err != nil {
			return
		}
		obj.SetGeneration(2)
		_ = unstructured.SetNestedMap(obj.Object, map[string]any{
			"observedGeneration":   int64(2),
			"phase":                "Ready",
			"railgridNetworkPhase": "setup",
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)},
			},
		}, "status")
		_, _ = dyn.Resource(Instances).UpdateStatus(context.Background(), obj, metav1.UpdateOptions{})

		time.Sleep(20 * time.Millisecond)
		_ = unstructured.SetNestedField(obj.Object, "runtime", "status", "railgridNetworkPhase")
		_, _ = dyn.Resource(Instances).UpdateStatus(context.Background(), obj, metav1.UpdateOptions{})
	}()

	readyInfo, err := client.WaitReady(t.Context(), "sbx-1", 10*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitReady failed: %v", err)
	}
	if !readyInfo.Ready || readyInfo.NetworkPhase != "runtime" {
		t.Fatalf("WaitReady returned %+v", readyInfo)
	}

	list, err := client.ListInstances(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("ListInstances = %+v, %v", list, err)
	}

	// DeleteInstance is idempotent on 404.
	if err := client.DeleteInstance(t.Context(), "sbx-1"); err != nil {
		t.Fatalf("DeleteInstance failed: %v", err)
	}
	if err := client.DeleteInstance(t.Context(), "sbx-1"); err != nil {
		t.Fatalf("second DeleteInstance should be idempotent on 404, got: %v", err)
	}

	// Failed phase returns immediately.
	if _, err := client.CreateInstance(t.Context(), CreateInstanceInput{Name: "sbx-fail", Template: "other"}); err != nil {
		t.Fatal(err)
	}
	failObj, _ := dyn.Resource(Instances).Get(t.Context(), "sbx-fail", metav1.GetOptions{})
	_ = unstructured.SetNestedMap(failObj.Object, map[string]any{
		"phase":   "Failed",
		"message": "bad values",
	}, "status")
	_, _ = dyn.Resource(Instances).UpdateStatus(t.Context(), failObj, metav1.UpdateOptions{})
	if _, err := client.WaitReady(t.Context(), "sbx-fail", 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "bad values") {
		t.Fatalf("expected fast fail with message, got %v", err)
	}

	// Deleting instance fails fast even if status.phase=="Ready".
	delObj, err := client.CreateInstance(t.Context(), CreateInstanceInput{Name: "sbx-del", Template: "other"})
	if err != nil {
		t.Fatal(err)
	}
	_ = delObj
	rawDel, _ := dyn.Resource(Instances).Get(t.Context(), "sbx-del", metav1.GetOptions{})
	now := metav1.Now()
	rawDel.SetGeneration(1)
	rawDel.SetDeletionTimestamp(&now)
	_ = unstructured.SetNestedMap(rawDel.Object, map[string]any{
		"observedGeneration": int64(1),
		"phase":              "Ready",
		"conditions": []any{
			map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
		},
	}, "status")
	_, _ = dyn.Resource(Instances).Update(t.Context(), rawDel, metav1.UpdateOptions{})
	delInfo, err := client.WaitReady(t.Context(), "sbx-del", 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "deleting") || !delInfo.Deleting {
		t.Fatalf("expected fast fail for deleting instance, got info=%+v err=%v", delInfo, err)
	}

	// Missing observedGeneration when generation > 0 fails closed.
	_, _ = client.CreateInstance(t.Context(), CreateInstanceInput{Name: "sbx-no-obs", Template: "other"})
	noObs, _ := dyn.Resource(Instances).Get(t.Context(), "sbx-no-obs", metav1.GetOptions{})
	noObs.SetGeneration(2)
	_ = unstructured.SetNestedMap(noObs.Object, map[string]any{
		"phase": "Ready",
		"conditions": []any{
			map[string]any{"type": "Ready", "status": "True"},
		},
	}, "status")
	_, _ = dyn.Resource(Instances).Update(t.Context(), noObs, metav1.UpdateOptions{})
	noObsInfo, err := client.GetInstance(t.Context(), "sbx-no-obs")
	if err != nil || noObsInfo.ObservedCurrent || noObsInfo.Ready || noObsInfo.Generation != 2 {
		t.Fatalf("expected fail-closed ObservedCurrent=false Ready=false, got %+v err=%v", noObsInfo, err)
	}
	// Empty status.phase does not satisfy WaitReady even if Ready=True.
	_ = unstructured.SetNestedMap(noObs.Object, map[string]any{
		"observedGeneration": int64(2),
		"conditions": []any{
			map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)},
		},
	}, "status")
	_, _ = dyn.Resource(Instances).Update(t.Context(), noObs, metav1.UpdateOptions{})
	shortCtx, shortCancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer shortCancel()
	if _, err := client.WaitReady(shortCtx, "sbx-no-obs", 5*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected WaitReady to reject empty phase, got %v", err)
	}

	// Stale Failed status from an older generation does not abort recovery.
	_, _ = client.CreateInstance(t.Context(), CreateInstanceInput{Name: "sbx-recover", Template: "other"})
	recObj, _ := dyn.Resource(Instances).Get(t.Context(), "sbx-recover", metav1.GetOptions{})
	recObj.SetGeneration(2)
	_ = unstructured.SetNestedMap(recObj.Object, map[string]any{
		"observedGeneration": int64(1),
		"phase":              "Failed",
		"message":            "old gen error",
	}, "status")
	_, _ = dyn.Resource(Instances).Update(t.Context(), recObj, metav1.UpdateOptions{})
	go func() {
		time.Sleep(15 * time.Millisecond)
		cur, err := dyn.Resource(Instances).Get(context.Background(), "sbx-recover", metav1.GetOptions{})
		if err != nil {
			return
		}
		_ = unstructured.SetNestedMap(cur.Object, map[string]any{
			"observedGeneration": int64(2),
			"phase":              "Ready",
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)},
			},
		}, "status")
		_, _ = dyn.Resource(Instances).UpdateStatus(context.Background(), cur, metav1.UpdateOptions{})
	}()
	if recInfo, err := client.WaitReady(t.Context(), "sbx-recover", 5*time.Millisecond); err != nil || !recInfo.ObservedCurrent || recInfo.ObservedGeneration != 2 {
		t.Fatalf("expected recovery past stale Failed, got info=%+v err=%v", recInfo, err)
	}
}

func TestSyncAutoPopulateAndColdBootRetry(t *testing.T) {
	var attempts atomic.Int32
	var seenRevs []uint64
	var seenDigests []string
	var seenPath, seenQuery string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/process" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery
		var req SyncRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		seenRevs = append(seenRevs, req.SourceRevision)
		seenDigests = append(seenDigests, req.SourceDigest)

		n := attempts.Add(1)
		switch n {
		case 1:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("cold boot"))
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("starting"))
		case 3:
			_ = json.NewEncoder(w).Encode(SyncResult{
				Phase:          "Synced",
				Changed:        []string{"main.go"},
				SourceRevision: 5,
				SourceDigest:   req.SourceDigest,
			})
		case 4:
			_ = json.NewEncoder(w).Encode(SyncResult{
				Phase:          "Synced",
				Changed:        []string{"main.go"},
				SourceRevision: req.SourceRevision,
				SourceDigest:   req.SourceDigest,
			})
		default:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte("revision conflict"))
		}
	}))
	defer server.Close()

	client := newFastTestClient(t, server.URL)
	files := []SyncFile{{Path: "main.go", Content: "package main\n"}}
	wantDigest := ComputeSyncDigest(files)

	res, err := client.Sync(t.Context(), "sbx-1", ComponentWorkspace, SyncRequest{Files: files})
	if err != nil {
		t.Fatalf("Sync 1 failed: %v", err)
	}
	if seenPath != "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/sync" || seenQuery != "component=workspace" {
		t.Errorf("unexpected endpoint: %s?%s", seenPath, seenQuery)
	}
	if attempts.Load() != 3 || res.SourceRevision != 5 || res.SourceDigest != wantDigest {
		t.Fatalf("unexpected sync 1: attempts=%d res=%+v", attempts.Load(), res)
	}
	// All retries of call 1 reused revision 1 and the computed digest.
	for i := 0; i < 3; i++ {
		if seenRevs[i] != 1 || seenDigests[i] != wantDigest {
			t.Errorf("attempt %d sent rev=%d digest=%q, want 1/%q", i+1, seenRevs[i], seenDigests[i], wantDigest)
		}
	}

	// Second call advances past the server-returned revision 5 -> 6.
	res2, err := client.Sync(t.Context(), "sbx-1", ComponentWorkspace, SyncRequest{Files: files})
	if err != nil {
		t.Fatalf("Sync 2 failed: %v", err)
	}
	if res2.SourceRevision != 6 || seenRevs[3] != 6 {
		t.Fatalf("expected revision 6 after server returned 5, got sent=%d resp=%d", seenRevs[3], res2.SourceRevision)
	}

	// Non-retryable 409 fails immediately when /process reports no applied revision.
	_, err = client.Sync(t.Context(), "sbx-1", ComponentWorkspace, SyncRequest{Files: files})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusConflict {
		t.Fatalf("expected 409 HTTPError, got %v", err)
	}
	if attempts.Load() != 5 {
		t.Fatalf("expected no retry on 409, total attempts=%d", attempts.Load())
	}
}

func TestSyncRevisionTrackingAcrossMutateAndColdClient(t *testing.T) {
	var serverRev atomic.Uint64
	var processCalls atomic.Int32
	var seenSyncRevs []uint64
	serverRev.Store(4)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/process":
			processCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"sourceRevision": serverRev.Load()})
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/sync":
			var req SyncRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			seenSyncRevs = append(seenSyncRevs, req.SourceRevision)
			if req.SourceRevision <= serverRev.Load() {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte("stale revision"))
				return
			}
			serverRev.Store(req.SourceRevision)
			_ = json.NewEncoder(w).Encode(SyncResult{
				Phase:          "Synced",
				SourceRevision: req.SourceRevision,
				SourceDigest:   req.SourceDigest,
			})
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/workspace/mutate":
			next := serverRev.Add(1)
			_ = json.NewEncoder(w).Encode(WorkspaceMutateResponse{
				Phase:          "Mutated",
				SourceRevision: next,
				SourceDigest:   "dig",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	// Cold client seeds revision floor from /process (4) and sends 5.
	cold := newFastTestClient(t, server.URL)
	res1, err := cold.Sync(t.Context(), "sbx-1", ComponentWorkspace, SyncRequest{Files: []SyncFile{{Path: "a.go", Content: "1"}}})
	if err != nil || res1.SourceRevision != 5 {
		t.Fatalf("cold Sync = %+v, err=%v; want rev 5", res1, err)
	}
	if processCalls.Load() != 1 {
		t.Fatalf("expected 1 /process seed call, got %d", processCalls.Load())
	}

	// WorkspaceMutate bumps server revision to 6; next Sync must record it and send 7.
	mut, err := cold.WorkspaceMutate(t.Context(), "sbx-1", ComponentWorkspace, WorkspaceMutateRequest{
		ExpectedRevision: 5, ExpectedDigest: res1.SourceDigest,
		Operations: []WorkspaceMutationOp{{Operation: "write", Path: "b.go", Content: "2"}},
	})
	if err != nil || mut.SourceRevision != 6 {
		t.Fatalf("WorkspaceMutate = %+v, err=%v", mut, err)
	}
	res2, err := cold.Sync(t.Context(), "sbx-1", ComponentWorkspace, SyncRequest{Files: []SyncFile{{Path: "a.go", Content: "3"}}})
	if err != nil || res2.SourceRevision != 7 {
		t.Fatalf("Sync after WorkspaceMutate = %+v, err=%v; want rev 7", res2, err)
	}

	// Warm client whose cached revision falls behind gets 409, resyncs from /process, and retries once.
	serverRev.Store(10)
	res3, err := cold.Sync(t.Context(), "sbx-1", ComponentWorkspace, SyncRequest{Files: []SyncFile{{Path: "a.go", Content: "4"}}})
	if err != nil || res3.SourceRevision != 11 {
		t.Fatalf("Sync after 409 resync = %+v, err=%v; want rev 11", res3, err)
	}
	wantRevs := []uint64{5, 7, 8, 11}
	if len(seenSyncRevs) != len(wantRevs) {
		t.Fatalf("seenSyncRevs = %v, want %v", seenSyncRevs, wantRevs)
	}
	for i := range wantRevs {
		if seenSyncRevs[i] != wantRevs[i] {
			t.Fatalf("seenSyncRevs[%d] = %d, want %d (all=%v)", i, seenSyncRevs[i], wantRevs[i], seenSyncRevs)
		}
	}
}

func TestExecRunNonTerminalWithoutSessionAndInitialErrorRequestID(t *testing.T) {
	t.Run("non-terminal without sessionID errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(ExecResult{State: ExecStateRunning})
		}))
		defer srv.Close()

		c := newFastTestClient(t, srv.URL)
		res, err := c.ExecRun(t.Context(), "sbx-1", ComponentWorkspace, ExecRequest{Argv: []string{"sleep", "5"}})
		if err == nil || !strings.Contains(err.Error(), "without sessionID") {
			t.Fatalf("expected non-terminal without sessionID error, got res=%+v err=%v", res, err)
		}
		if res.RequestID == "" {
			t.Fatalf("expected RequestID preserved, got %+v", res)
		}
	})

	t.Run("initial error preserves auto-generated RequestID", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("bad exec"))
		}))
		defer srv.Close()

		c := newFastTestClient(t, srv.URL)
		res, err := c.ExecRun(t.Context(), "sbx-1", ComponentWorkspace, ExecRequest{Argv: []string{"bad"}})
		if err == nil {
			t.Fatal("expected error")
		}
		if res.RequestID == "" {
			t.Fatalf("expected auto-generated RequestID preserved on initial error, got %+v", res)
		}
	})

	t.Run("invalid component rejected", func(t *testing.T) {
		c := newFastTestClient(t, "http://example.invalid")
		for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a?x=1", "a b"} {
			if _, err := c.WorkspaceList(t.Context(), "sbx-1", bad, WorkspaceListRequest{}); err == nil {
				t.Errorf("expected error for invalid component %q", bad)
			}
		}
	})
}

func TestExecRunRetryAndLongPollContinuation(t *testing.T) {
	if defaultExecRunTimeout <= 105*time.Second {
		t.Fatalf("defaultExecRunTimeout = %v, must exceed 105s", defaultExecRunTimeout)
	}

	var calls []ExecRequest
	var idempotencyKeys []string
	var step atomic.Int32
	exitZero := int32(0)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ExecRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		calls = append(calls, req)
		idempotencyKeys = append(idempotencyKeys, r.Header.Get("Idempotency-Key"))

		switch step.Add(1) {
		case 1:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("proxy warming up"))
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("agent starting"))
		case 3:
			// Initial run returns non-terminal with sessionID.
			_ = json.NewEncoder(w).Encode(ExecResult{
				SessionID: "sess-abc",
				RequestID: req.RequestID,
				State:     ExecStateRunning,
			})
		case 4:
			// Transient 504 on poll should retry.
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte("poll timeout"))
		case 5:
			// Still queued/running.
			_ = json.NewEncoder(w).Encode(ExecResult{
				SessionID: "sess-abc",
				RequestID: req.RequestID,
				State:     ExecStateRunning,
			})
		default:
			_ = json.NewEncoder(w).Encode(ExecResult{
				SessionID: "sess-abc",
				RequestID: req.RequestID,
				State:     ExecStateSucceeded,
				ExitCode:  &exitZero,
				Stdout:    "done\n",
			})
		}
	}))
	defer server.Close()

	client := newFastTestClient(t, server.URL)
	res, err := client.ExecRun(t.Context(), "sbx-1", ComponentWorkspace, ExecRequest{
		Argv:  []string{"sh", "-c", "cat"},
		Stdin: "super-secret-input",
	})
	if err != nil {
		t.Fatalf("ExecRun failed: %v", err)
	}
	if res.State != ExecStateSucceeded || res.ExitCode == nil || *res.ExitCode != 0 || res.Stdout != "done\n" {
		t.Fatalf("unexpected ExecRun result: %+v", res)
	}
	if len(calls) != 6 {
		t.Fatalf("expected 6 HTTP calls (3 run + 3 poll), got %d", len(calls))
	}
	// All initial run attempts must reuse the exact same Idempotency-Key & RequestID.
	if idempotencyKeys[0] == "" || idempotencyKeys[0] != idempotencyKeys[1] || idempotencyKeys[1] != idempotencyKeys[2] {
		t.Fatalf("run retries did not reuse Idempotency-Key: %v", idempotencyKeys[:3])
	}
	if calls[0].Action != ExecActionRun || calls[0].Stdin != "super-secret-input" {
		t.Errorf("unexpected run request: %+v", calls[0])
	}
	if calls[3].Action != ExecActionPoll || calls[3].SessionID != "sess-abc" {
		t.Errorf("unexpected poll request: %+v", calls[3])
	}
}

func TestExecStartPollCancelAndNoStdinLeak(t *testing.T) {
	var seen []struct {
		action ExecAction
		idem   string
		req    ExecRequest
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ExecRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen = append(seen, struct {
			action ExecAction
			idem   string
			req    ExecRequest
		}{action: req.Action, idem: r.Header.Get("Idempotency-Key"), req: req})
		if req.Action == ExecActionStart && req.Stdin == "leak-check-secret" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("invalid request"))
			return
		}
		_ = json.NewEncoder(w).Encode(ExecResult{SessionID: "s1", RequestID: req.RequestID, State: ExecStateQueued})
	}))
	defer server.Close()

	client := newFastTestClient(t, server.URL)

	// Error must never contain stdin.
	_, err := client.ExecStart(t.Context(), "sbx-1", ComponentWorkspace, ExecRequest{
		Argv:  []string{"cat"},
		Stdin: "leak-check-secret",
	})
	if err == nil || strings.Contains(err.Error(), "leak-check-secret") {
		t.Fatalf("expected error without stdin leak, got %v", err)
	}

	if _, err := client.ExecStart(t.Context(), "sbx-1", ComponentWorkspace, ExecRequest{Argv: []string{"echo", "hi"}}); err != nil {
		t.Fatal(err)
	}
	if seen[1].idem == "" || seen[1].req.RequestID != seen[1].idem {
		t.Errorf("ExecStart should auto-mint matching RequestID and Idempotency-Key: %+v", seen[1])
	}
	if _, err := client.ExecPoll(t.Context(), "sbx-1", ComponentWorkspace, "s1"); err != nil {
		t.Fatal(err)
	}
	if seen[2].action != ExecActionPoll || seen[2].req.SessionID != "s1" {
		t.Errorf("unexpected ExecPoll payload: %+v", seen[2])
	}
	if _, err := client.ExecCancel(t.Context(), "sbx-1", ComponentWorkspace, "", "req-99"); err != nil {
		t.Fatal(err)
	}
	if seen[3].action != ExecActionCancel || seen[3].req.RequestID != "req-99" || seen[3].idem != "req-99" {
		t.Errorf("unexpected ExecCancel payload: %+v", seen[3])
	}
	if _, err := client.ExecCancel(t.Context(), "sbx-1", ComponentWorkspace, "", ""); err == nil {
		t.Error("expected error when both sessionID and requestID are empty")
	}
}

func TestWorkspaceAndRuntimeStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/workspace/list":
			if r.Method != http.MethodPost || r.URL.RawQuery != "component=workspace" {
				t.Errorf("list: %s %s", r.Method, r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(WorkspaceListResponse{
				Path:           ".",
				Entries:        []WorkspaceEntry{{Path: "main.go", Type: "file", Size: 12}},
				SourceRevision: 2,
				SourceDigest:   "abc",
			})
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/workspace/read":
			var req WorkspaceReadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(WorkspaceReadResponse{
				Files: []WorkspaceReadFile{{Path: req.Paths[0], Content: "hi", Bytes: 2, Digest: "def"}},
			})
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/workspace/mutate":
			var req WorkspaceMutateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(WorkspaceMutateResponse{
				Phase:          "Mutated",
				Changed:        []string{req.Operations[0].Path},
				SourceRevision: req.ExpectedRevision + 1,
				SourceDigest:   "ghi",
			})
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-1/runtime-status":
			if r.Method != http.MethodGet || r.URL.RawQuery != "" {
				t.Errorf("runtime-status: %s %q", r.Method, r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"phase": "Ready", "railgridNetworkPhase": "runtime"})
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := newFastTestClient(t, server.URL)

	listResp, err := client.WorkspaceList(t.Context(), "sbx-1", ComponentWorkspace, WorkspaceListRequest{Path: ".", Recursive: true})
	if err != nil || len(listResp.Entries) != 1 || listResp.Entries[0].Path != "main.go" {
		t.Fatalf("WorkspaceList = %+v, %v", listResp, err)
	}
	readResp, err := client.WorkspaceRead(t.Context(), "sbx-1", ComponentWorkspace, WorkspaceReadRequest{Paths: []string{"main.go"}})
	if err != nil || len(readResp.Files) != 1 || readResp.Files[0].Content != "hi" {
		t.Fatalf("WorkspaceRead = %+v, %v", readResp, err)
	}
	mutResp, err := client.WorkspaceMutate(t.Context(), "sbx-1", ComponentWorkspace, WorkspaceMutateRequest{
		ExpectedRevision: 2,
		ExpectedDigest:   "abc",
		Operations:       []WorkspaceMutationOp{{Operation: "write", Path: "main.go", Content: "package main\n"}},
	})
	if err != nil || mutResp.Phase != "Mutated" || mutResp.SourceRevision != 3 {
		t.Fatalf("WorkspaceMutate = %+v, %v", mutResp, err)
	}
	status, err := client.RuntimeStatus(t.Context(), "sbx-1")
	if err != nil || status["phase"] != "Ready" || status["railgridNetworkPhase"] != "runtime" {
		t.Fatalf("RuntimeStatus = %+v, %v", status, err)
	}
}

func TestResponseSizeCap(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"phase":"Synced","changed":["` + strings.Repeat("x", 1024) + `"]}`))
	}))
	defer server.Close()

	client := newFastTestClient(t, server.URL)
	client.maxResponseBytes = 128

	_, err := client.Sync(t.Context(), "sbx-1", ComponentWorkspace, SyncRequest{})
	if err == nil || !strings.Contains(err.Error(), "exceeds 128 bytes") {
		t.Fatalf("expected size cap error, got %v", err)
	}
	_, err = client.RuntimeStatus(t.Context(), "sbx-1")
	if err == nil || !strings.Contains(err.Error(), "exceeds 128 bytes") {
		t.Fatalf("expected size cap error on RuntimeStatus, got %v", err)
	}
}
