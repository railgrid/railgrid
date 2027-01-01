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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

type fakeDevelopment struct {
	component *infrav1alpha1.TemplateDevelopmentComponent
	err       error
}

func (f *fakeDevelopment) Development(context.Context, string, string) (*infrav1alpha1.TemplateDevelopmentComponent, error) {
	if f == nil {
		return &infrav1alpha1.TemplateDevelopmentComponent{}, nil
	}
	return f.component, f.err
}

type fakeExecutor struct {
	startCall  ExecCall
	pollCall   ExecCall
	cancelCall ExecCall
	result     ExecResult
	err        error
}

func (f *fakeExecutor) Start(_ context.Context, call ExecCall) (ExecResult, error) {
	f.startCall = call
	return f.result, f.err
}
func (f *fakeExecutor) Poll(_ context.Context, call ExecCall) (ExecResult, error) {
	f.pollCall = call
	return f.result, f.err
}
func (f *fakeExecutor) Cancel(_ context.Context, call ExecCall) (ExecResult, error) {
	f.cancelCall = call
	return f.result, f.err
}

func execContract() *infrav1alpha1.TemplateVerbs {
	return &infrav1alpha1.TemplateVerbs{
		RuntimeNamespacePath: "status.runtimeNamespace",
		TokenSecretPath:      "status.controlSecretRef",
		Components: map[string]infrav1alpha1.TemplateVerbsComponent{
			"backend": {
				Endpoints: map[string]infrav1alpha1.TemplateVerbsEndpoint{
					"sync": {
						ServicePath: "status.components.backend.controlServiceRef",
						Port:        "control", UpstreamPath: "/sync", Methods: []string{http.MethodPost},
					},
				},
				Exec: &infrav1alpha1.TemplateVerbsExec{
					MaxTimeoutSeconds: 30,
					MaxOutputBytes:    8,
				},
			},
		},
	}
}

func execRequest(t *testing.T, action ExecAction) *http.Request {
	t.Helper()
	body := ExecRequest{
		Action:         action,
		SessionID:      "session-1",
		SourceRevision: 1,
		SourceDigest:   "sha256:source",
		Argv:           []string{"go", "test", "./..."},
	}
	if action == ExecActionStart {
		body.SessionID = ""
		body.RequestID = "run-1"
	} else {
		body.SourceRevision = 0
		body.SourceDigest = ""
		body.Argv = nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := execRequestAt(t, "", string(raw))
	r.Header.Set("Idempotency-Key", "run-1")
	return r
}

// execRequestAt is the exec verb on the backend component of the fixture
// instance, as it reaches the handler through the add-on.s server: kube path with
// the component as a query parameter, the stamped caller and the parsed route
// in the context. suffix is appended to the path (a tail exec must refuse).
func execRequestAt(t *testing.T, suffix, body string) *http.Request {
	t.Helper()
	target := componentURL(execCluster, "app", "backend", "exec")
	if suffix != "" {
		path, query, _ := strings.Cut(target, "?")
		target = path + suffix + "?" + query
	}
	return stamped(http.MethodPost, target, testUser, strings.NewReader(body))
}

// execCluster is the logical cluster the exec fixtures live in; the instance's
// runtime namespace is the one the provider derives from it.
const execCluster = "ws"

func newExecHandlerFor(t *testing.T, instance *unstructured.Unstructured, executor *fakeExecutor, development *fakeDevelopment) *Server {
	t.Helper()
	return handlerFor(
		callersIn(execCluster, instance),
		&fakeContract{contract: execContract()},
		&fakeRuntime{},
		withExec(executor),
		withDevelopment(development),
	)
}

func newExecHandler(t *testing.T, executor *fakeExecutor, development *fakeDevelopment) *Server {
	t.Helper()
	return newExecHandlerFor(t, execInstance(), executor, development)
}

func execInstance() *unstructured.Unstructured {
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
			"components": map[string]any{"backend": map[string]any{
				"controlServiceRef": map[string]any{"name": "app-backend-control", "namespace": "ws-default"},
			}},
		},
	}}
}

func TestHandlerExecDeniesSetupPhaseBeforeExecutor(t *testing.T) {
	executor := &fakeExecutor{}
	instance := execInstance()
	status := instance.Object["status"].(map[string]any)
	status[infrav1alpha1.RailgridNetworkPhaseStatusField] = infrav1alpha1.RailgridNetworkPhaseSetup
	status["conditions"] = []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)}}
	status["phase"] = "Ready"
	h := newExecHandlerFor(t, instance, executor, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %q", rec.Code, rec.Body.String())
	}
	if executor.startCall.Request.Action != "" {
		t.Fatalf("executor was called for setup-phase Instance: %+v", executor.startCall)
	}
}

func TestHandlerExecDeniesRuntimePhaseUntilInstanceReady(t *testing.T) {
	instance := execInstance()
	instance.Object["status"].(map[string]any)["conditions"] = []any{map[string]any{"type": "Ready", "status": "False"}}
	instance.Object["status"].(map[string]any)["phase"] = "Pending"
	h := newExecHandlerFor(t, instance, &fakeExecutor{}, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %q", rec.Code, rec.Body.String())
	}
}

func TestHandlerExecIgnoresTamperedTenantSpecPhase(t *testing.T) {
	instance := execInstance()
	status := instance.Object["status"].(map[string]any)
	status[infrav1alpha1.RailgridNetworkPhaseStatusField] = infrav1alpha1.RailgridNetworkPhaseSetup
	status["conditions"] = []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)}}
	status["phase"] = "Ready"
	instance.Object["spec"].(map[string]any)["values"] = map[string]any{
		infrav1alpha1.RailgridNetworkPhaseField: infrav1alpha1.RailgridNetworkPhaseRuntime,
	}
	h := newExecHandlerFor(t, instance, &fakeExecutor{}, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 despite forged tenant spec phase; body %q", rec.Code, rec.Body.String())
	}
}

func TestHandlerExecDeniesStaleReadyMirrorDuringRuntimeConvergence(t *testing.T) {
	instance := execInstance()
	status := instance.Object["status"].(map[string]any)
	status[infrav1alpha1.RailgridNetworkPhaseStatusField] = infrav1alpha1.RailgridNetworkPhaseRuntime
	status["phase"] = "Ready"
	status["observedGeneration"] = int64(2)
	status["conditions"] = []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}
	instance.Object["spec"].(map[string]any)["values"] = map[string]any{
		infrav1alpha1.RailgridNetworkPhaseField: infrav1alpha1.RailgridNetworkPhaseRuntime,
	}
	h := newExecHandlerFor(t, instance, &fakeExecutor{}, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want stale Ready mirror denied; body %q", rec.Code, rec.Body.String())
	}
}

func TestHandlerExecDeniesStaleTenantStatusGeneration(t *testing.T) {
	instance := execInstance()
	status := instance.Object["status"].(map[string]any)
	status["observedGeneration"] = int64(1)
	status["conditions"] = []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}
	h := newExecHandlerFor(t, instance, &fakeExecutor{}, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want stale tenant status denied; body %q", rec.Code, rec.Body.String())
	}
}

func TestHandlerExecPreservesOrdinaryDevelopmentCompatibility(t *testing.T) {
	instance := execInstance()
	instance.Object["spec"].(map[string]any)["template"] = "ordinary-development"
	instance.Object["status"].(map[string]any)[infrav1alpha1.RailgridNetworkPhaseStatusField] = infrav1alpha1.RailgridNetworkPhaseSetup
	h := newExecHandlerFor(t, instance, &fakeExecutor{result: ExecResult{SessionID: "session-1", State: "running"}}, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want ordinary development exec compatibility; body %q", rec.Code, rec.Body.String())
	}
}

func TestHandlerExecAllowsReadyRuntimeAndPassesPlatformDevelopment(t *testing.T) {
	executor := &fakeExecutor{result: ExecResult{SessionID: "session-1", State: "running", Stdout: "123456789"}}
	development := &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{WorkingDir: "/workspace/backend"}}
	h := newExecHandler(t, executor, development)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	if executor.startCall.WorkingDir != "/workspace/backend" {
		t.Fatalf("executor working dir = %q", executor.startCall.WorkingDir)
	}
	if executor.startCall.IdempotencyKey != "run-1" || executor.startCall.Request.RequestID != "run-1" {
		t.Fatalf("idempotency = %q / %q", executor.startCall.IdempotencyKey, executor.startCall.Request.RequestID)
	}
	// The run is keyed on the caller kcp stamped and the addressed
	// component, both taken from the gated request and never from a body.
	if executor.startCall.CallerKey != execCallerKey(&user.DefaultInfo{Name: testUser}) || executor.startCall.Component != "backend" {
		t.Fatalf("exec call context = callerKey %q component %q", executor.startCall.CallerKey, executor.startCall.Component)
	}
	if !strings.Contains(rec.Body.String(), `"truncated":true`) {
		t.Fatalf("result was not bounded: %s", rec.Body.String())
	}
}

func TestHandlerExecRecordsActivityAfterAuthorization(t *testing.T) {
	rt := &activityRuntime{fakeRuntime: &fakeRuntime{}}
	h := handlerFor(callersIn(execCluster, execInstance()), &fakeContract{contract: execContract()},
		rt,
		withExec(&fakeExecutor{result: ExecResult{SessionID: "session-1", State: "running"}}),
		withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}),
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	if rt.calls != 1 {
		t.Fatalf("activity calls = %d, want 1", rt.calls)
	}
}

func TestHandlerExecPollAndCancelDispatch(t *testing.T) {
	executor := &fakeExecutor{result: ExecResult{SessionID: "session-1", State: "canceled"}}
	h := newExecHandler(t, executor, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})
	for _, action := range []ExecAction{ExecActionPoll, ExecActionCancel} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, execRequest(t, action))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body %q", action, rec.Code, rec.Body.String())
		}
	}
	if executor.pollCall.Request.Action != ExecActionPoll || executor.cancelCall.Request.Action != ExecActionCancel {
		t.Fatalf("dispatch actions = %q / %q", executor.pollCall.Request.Action, executor.cancelCall.Request.Action)
	}
}

func TestResolveExecWorkdirPreservesEmptyForAppDirDefault(t *testing.T) {
	got, err := resolveExecWorkdir("", "/workspace")
	if err != nil || got != "" {
		t.Fatalf("resolveExecWorkdir(\"\", \"/workspace\") = (%q, %v), want (\"\", nil)", got, err)
	}
	got, err = resolveExecWorkdir(".", "/workspace")
	if err != nil || got != "." {
		t.Fatalf("resolveExecWorkdir(\".\", \"/workspace\") = (%q, %v), want (\".\", nil)", got, err)
	}
	got, err = resolveExecWorkdir("packages/ui", "/workspace")
	if err != nil || got != "packages/ui" {
		t.Fatalf("resolveExecWorkdir(\"packages/ui\", \"/workspace\") = (%q, %v), want (\"packages/ui\", nil)", got, err)
	}
	if _, err := resolveExecWorkdir("../escape", "/workspace"); err == nil {
		t.Fatal("expected escaping workdir error")
	}
}

func TestHandlerExecReturnsTypedSynchronousInvalidWorkdir(t *testing.T) {
	for _, workdir := range []string{"../escape", "bad\x00path", strings.Repeat("x", execMaxWorkdirBytes+1)} {
		t.Run(workdir, func(t *testing.T) {
			executor := &fakeExecutor{}
			h := newExecHandler(t, executor, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})
			body, err := json.Marshal(ExecRequest{
				Action: ExecActionStart, RequestID: "run-1", SourceRevision: 1,
				SourceDigest: testSourceDigest, Argv: []string{"true"}, Workdir: workdir,
			})
			if err != nil {
				t.Fatal(err)
			}
			rec := postExec(t, h, string(body), "run-1")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%q", rec.Code, rec.Body.String())
			}
			var rejection execRejectionResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &rejection); err != nil {
				t.Fatalf("decode typed rejection %q: %v", rec.Body.String(), err)
			}
			if rejection.RejectionCode != ExecRejectionInvalidWorkdir || !strings.Contains(rejection.Error, "workdir") {
				t.Fatalf("rejection = %+v, want typed code and diagnostic", rejection)
			}
			if executor.startCall.Request.Action != "" {
				t.Fatalf("executor received a rejected workdir request: %+v", executor.startCall)
			}
		})
	}
}

func TestHandlerExecPassesThroughPersistedWorkdirRejectionReceipt(t *testing.T) {
	executor := &fakeExecutor{result: ExecResult{
		SessionID: "session-1", RequestID: "run-1", State: "failed",
		RejectionCode: ExecRejectionInvalidWorkdir, Stderr: "invalid execution workdir: missing directory",
	}}
	h := newExecHandler(t, executor, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionPoll))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 terminal receipt; body=%q", rec.Code, rec.Body.String())
	}
	result := decodeExecResult(t, rec)
	if result.State != "failed" || result.RejectionCode != ExecRejectionInvalidWorkdir || result.ExitCode != nil {
		t.Fatalf("result = %+v, want failed typed pre-start receipt without exit code", result)
	}
}

func TestHandlerExecRejectsMissingIdempotencyAndTail(t *testing.T) {
	h := newExecHandler(t, &fakeExecutor{}, &fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}})
	r := execRequest(t, ExecActionStart)
	r.Header.Del("Idempotency-Key")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing key status = %d, want 400", rec.Code)
	}
	r = execRequestAt(t, "/tail", `{"action":"start","requestID":"run-1","sourceRevision":1,"sourceDigest":"sha256:source","argv":["true"]}`)
	r.Header.Set("Idempotency-Key", "run-1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("tail status = %d, want 400", rec.Code)
	}
}

// A provider that could not build an executor must refuse exec outright
// rather than answer as though the command had run.
func TestHandlerExecRequiresExecutor(t *testing.T) {
	h := handlerFor(callersIn(execCluster, execInstance()), &fakeContract{contract: execContract()},
		&fakeRuntime{},
		withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}),
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, execRequest(t, ExecActionStart))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestDecodeExecRequestRequiresSourceRevision(t *testing.T) {
	body, err := json.Marshal(ExecRequest{Action: ExecActionStart, RequestID: "key", Argv: []string{"true"}, SourceDigest: "sha"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
	r.Header.Set("Idempotency-Key", "key")
	w := httptest.NewRecorder()
	if _, _, err := decodeExecRequest(w, r, &infrav1alpha1.TemplateVerbsExec{}); err == nil || !strings.Contains(err.Error(), "sourceRevision is required") {
		t.Fatalf("decodeExecRequest error = %v, want missing sourceRevision", err)
	}
}

func TestDecodeExecRequestRejectsRetiredSourceSnapshot(t *testing.T) {
	body := `{"action":"start","requestID":"key","sourceRevision":1,"sourceDigest":"sha","argv":["true"],"files":[]}`
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Idempotency-Key", "key")
	w := httptest.NewRecorder()
	if _, _, err := decodeExecRequest(w, r, &infrav1alpha1.TemplateVerbsExec{}); err == nil || !strings.Contains(err.Error(), `unknown field "files"`) {
		t.Fatalf("decodeExecRequest error = %v, want retired files field rejection", err)
	}
}

// scriptedExecutor returns a fixed start result and then walks a list of poll
// results, repeating the last one once the script is exhausted.
type scriptedExecutor struct {
	start     ExecResult
	polls     []ExecResult
	startCall ExecCall
	pollCalls []ExecCall
}

func (s *scriptedExecutor) Start(_ context.Context, call ExecCall) (ExecResult, error) {
	s.startCall = call
	return s.start, nil
}

func (s *scriptedExecutor) Poll(_ context.Context, call ExecCall) (ExecResult, error) {
	s.pollCalls = append(s.pollCalls, call)
	if len(s.polls) == 0 {
		return s.start, nil
	}
	index := min(len(s.pollCalls)-1, len(s.polls)-1)
	return s.polls[index], nil
}

func (s *scriptedExecutor) Cancel(context.Context, ExecCall) (ExecResult, error) {
	return ExecResult{}, errors.New("unexpected cancel")
}

// fastExecRun shortens the run poll cadence and wait budget for a test.
func fastExecRun(t *testing.T, budget time.Duration) {
	t.Helper()
	initial, maxDelay, waitBudget := execRunPollInitial, execRunPollMax, execRunWaitBudget
	execRunPollInitial, execRunPollMax = time.Millisecond, 2*time.Millisecond
	execRunWaitBudget = func(int32) time.Duration { return budget }
	t.Cleanup(func() { execRunPollInitial, execRunPollMax, execRunWaitBudget = initial, maxDelay, waitBudget })
}

func newScriptedExecHandler(executor Executor, rt *fakeRuntime) *Server {
	return handlerFor(callersIn(execCluster, execInstance()), &fakeContract{contract: execContract()}, rt,
		withExec(executor),
		withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}))
}

func postExec(t *testing.T, h *Server, body, idempotencyKey string) *httptest.ResponseRecorder {
	t.Helper()
	r := execRequestAt(t, "", body)
	if idempotencyKey != "" {
		r.Header.Set("Idempotency-Key", idempotencyKey)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func decodeExecResult(t *testing.T, rec *httptest.ResponseRecorder) ExecResult {
	t.Helper()
	var result ExecResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode exec result %q: %v", rec.Body.String(), err)
	}
	return result
}

const testSourceDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"

func TestHandlerExecRunPollsUntilTerminal(t *testing.T) {
	fastExecRun(t, 5*time.Second)
	exitCode := int32(3)
	executor := &scriptedExecutor{
		start: ExecResult{SessionID: "session-1", RequestID: "run-1", State: "queued"},
		polls: []ExecResult{
			{SessionID: "session-1", RequestID: "run-1", State: "running"},
			{SessionID: "session-1", RequestID: "run-1", State: "running"},
			{SessionID: "session-1", RequestID: "run-1", State: "failed", ExitCode: &exitCode, Stdout: "out", Stderr: "err"},
		},
	}
	h := newScriptedExecHandler(executor, &fakeRuntime{})
	rec := postExec(t, h, `{"action":"run","argv":["go","test"],"sourceRevision":5,"sourceDigest":"`+testSourceDigest+`"}`, "run-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	got := decodeExecResult(t, rec)
	if got.State != "failed" || got.ExitCode == nil || *got.ExitCode != 3 || got.SessionID != "session-1" {
		t.Fatalf("run result = %+v, want terminal failed result with exit code 3", got)
	}
	if got.SourceRevision != 5 || got.SourceDigest != testSourceDigest {
		t.Fatalf("run result source = %d/%q, want the executed revision", got.SourceRevision, got.SourceDigest)
	}
	if executor.startCall.Request.Action != ExecActionStart || executor.startCall.IdempotencyKey != "run-1" {
		t.Fatalf("start call = action %q key %q, want start with the caller key", executor.startCall.Request.Action, executor.startCall.IdempotencyKey)
	}
	if len(executor.pollCalls) != 3 {
		t.Fatalf("poll calls = %d, want 3", len(executor.pollCalls))
	}
	for _, call := range executor.pollCalls {
		if call.Request.Action != ExecActionPoll || call.Request.SessionID != "session-1" || call.Request.RequestID != "run-1" || len(call.Request.Argv) != 0 {
			t.Fatalf("poll request = %+v, want a session-bound poll", call.Request)
		}
	}
}

func TestHandlerExecRunReturnsRunningSessionAtWaitBudget(t *testing.T) {
	fastExecRun(t, 20*time.Millisecond)
	executor := &scriptedExecutor{
		start: ExecResult{SessionID: "session-1", State: "queued"},
		polls: []ExecResult{{State: "running", Stdout: "partial"}},
	}
	h := newScriptedExecHandler(executor, &fakeRuntime{})
	rec := postExec(t, h, `{"action":"run","argv":["sleep","60"],"sourceRevision":1,"sourceDigest":"`+testSourceDigest+`"}`, "run-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	got := decodeExecResult(t, rec)
	if got.State != "running" || got.SessionID != "session-1" || got.RequestID != "run-1" {
		t.Fatalf("run result at wait budget = %+v, want the running session so the caller can poll", got)
	}
	if len(executor.pollCalls) == 0 {
		t.Fatal("run never polled before the wait budget expired")
	}
}

func TestExecRunWaitBudgetAddsSlackAndStaysBelowProxyTimeouts(t *testing.T) {
	if got := execRunWaitBudget(30); got != 40*time.Second {
		t.Fatalf("budget(30s) = %s, want 40s", got)
	}
	if got := execRunWaitBudget(ExecMaxTimeoutSeconds); got != execRunMaxWait {
		t.Fatalf("budget(%ds) = %s, want cap %s", ExecMaxTimeoutSeconds, got, execRunMaxWait)
	}
}

func TestHandlerExecRunGeneratesIdempotencyKeyButStartRequiresOne(t *testing.T) {
	fastExecRun(t, time.Second)
	executor := &scriptedExecutor{start: ExecResult{SessionID: "session-1", State: "succeeded"}}
	h := newScriptedExecHandler(executor, &fakeRuntime{})
	body := `{"action":"%s","argv":["true"],"sourceRevision":1,"sourceDigest":"` + testSourceDigest + `"}`

	rec := postExec(t, h, fmt.Sprintf(body, ExecActionRun), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("run without key status = %d, body %q", rec.Code, rec.Body.String())
	}
	key := executor.startCall.IdempotencyKey
	if len(key) != 32 || strings.Trim(key, "0123456789abcdef") != "" || executor.startCall.Request.RequestID != key {
		t.Fatalf("generated key = %q / requestID %q, want a 128-bit hex key used as requestID", key, executor.startCall.Request.RequestID)
	}
	if got := decodeExecResult(t, rec); got.RequestID != key {
		t.Fatalf("run result requestID = %q, want generated key %q", got.RequestID, key)
	}
	if len(executor.pollCalls) != 0 {
		t.Fatalf("terminal start was polled %d times", len(executor.pollCalls))
	}

	executor.startCall = ExecCall{}
	rec = postExec(t, h, fmt.Sprintf(body, ExecActionStart), "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Idempotency-Key is required") {
		t.Fatalf("start without key status = %d body %q, want 400", rec.Code, rec.Body.String())
	}
	if executor.startCall.Request.Action != "" {
		t.Fatal("start without key reached the executor")
	}
}

// statusUpstream serves the dev agent /status through the fake runtime and
// records what the provider sent.
func statusUpstream(t *testing.T, status int, body string) (*fakeRuntime, *string, *string) {
	t.Helper()
	var gotPath, gotToken string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotToken = r.Header.Get(controlTokenHeader)
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(upstream.Close)
	return &fakeRuntime{host: upstream.URL, token: "control-token"}, &gotPath, &gotToken
}

func TestHandlerExecDefaultsSourceToAppliedComponentRevision(t *testing.T) {
	fastExecRun(t, time.Second)
	for _, action := range []ExecAction{ExecActionStart, ExecActionRun} {
		t.Run(string(action), func(t *testing.T) {
			rt, gotPath, gotToken := statusUpstream(t, http.StatusOK, `{"running":true,"sourceRevision":4,"sourceDigest":"`+testSourceDigest+`"}`)
			executor := &scriptedExecutor{start: ExecResult{SessionID: "session-1", State: "succeeded"}}
			h := newScriptedExecHandler(executor, rt)
			rec := postExec(t, h, `{"action":"`+string(action)+`","argv":["true"]}`, "run-1")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
			}
			if want := "/api/v1/namespaces/ws-default/services/app-backend-control:control/proxy/status"; *gotPath != want {
				t.Fatalf("status path = %q, want %q", *gotPath, want)
			}
			if *gotToken != "control-token" {
				t.Fatalf("status control token = %q", *gotToken)
			}
			if executor.startCall.Request.SourceRevision != 4 || executor.startCall.Request.SourceDigest != testSourceDigest {
				t.Fatalf("executor source = %d/%q, want applied revision", executor.startCall.Request.SourceRevision, executor.startCall.Request.SourceDigest)
			}
			if got := decodeExecResult(t, rec); got.SourceRevision != 4 || got.SourceDigest != testSourceDigest {
				t.Fatalf("result source = %d/%q, want applied revision", got.SourceRevision, got.SourceDigest)
			}
		})
	}
}

func TestHandlerExecWithoutAppliedRevisionTellsCallerToSync(t *testing.T) {
	rt, _, _ := statusUpstream(t, http.StatusOK, `{"running":true}`)
	executor := &scriptedExecutor{}
	h := newScriptedExecHandler(executor, rt)
	rec := postExec(t, h, `{"action":"start","argv":["true"]}`, "run-1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body %q, want 400", rec.Code, rec.Body.String())
	}
	for _, want := range []string{"sourceRevision is required for start", "sync"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("body %q missing %q", rec.Body.String(), want)
		}
	}
	if executor.startCall.Request.Action != "" {
		t.Fatal("executor was called without an applied revision")
	}
}

func TestHandlerExecSurfacesComponentStatusFailure(t *testing.T) {
	rt, _, _ := statusUpstream(t, http.StatusBadGateway, "runtime supervisor unavailable")
	executor := &scriptedExecutor{}
	h := newScriptedExecHandler(executor, rt)
	rec := postExec(t, h, `{"action":"run","argv":["true"]}`, "")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "runtime supervisor unavailable") {
		t.Fatalf("status = %d body %q, want 502 with the status failure", rec.Code, rec.Body.String())
	}
	if executor.startCall.Request.Action != "" {
		t.Fatal("executor was called after status resolution failed")
	}
}

func TestDecodeExecRequestSourceEvidenceMustBeWholeOrOmitted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "both omitted", body: `{"action":"start","argv":["true"]}`},
		{name: "run both omitted", body: `{"action":"run","argv":["true"]}`},
		{name: "revision only", body: `{"action":"start","argv":["true"],"sourceRevision":2}`, wantErr: "sourceDigest is required"},
		{name: "digest only", body: `{"action":"run","argv":["true"],"sourceDigest":"sha"}`, wantErr: "sourceRevision is required"},
		{name: "run rejects sessionID", body: `{"action":"run","argv":["true"],"sessionID":"s"}`, wantErr: "sessionID is not accepted for run"},
		{name: "run needs argv", body: `{"action":"run"}`, wantErr: "run argv must contain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			r.Header.Set("Idempotency-Key", "key")
			_, _, err := decodeExecRequest(httptest.NewRecorder(), r, &infrav1alpha1.TemplateVerbsExec{})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("decodeExecRequest error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("decodeExecRequest error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestDecodeExecRequestRunUsesRequestIDAsKey(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"action":"run","requestID":"body-key","argv":["true"]}`))
	req, key, err := decodeExecRequest(httptest.NewRecorder(), r, &infrav1alpha1.TemplateVerbsExec{})
	if err != nil {
		t.Fatal(err)
	}
	if key != "body-key" || req.RequestID != "body-key" {
		t.Fatalf("key/requestID = %q/%q, want body requestID", key, req.RequestID)
	}
}

func TestDecodeExecRequestCancelByRequestID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		header  string
		wantID  string
		wantKey string
		wantErr string
	}{
		{name: "body request ID", body: `{"action":"cancel","requestID":"request-1"}`, wantID: "request-1", wantKey: "request-1"},
		{name: "matching header", body: `{"action":"cancel","requestID":"request-1"}`, header: "request-1", wantID: "request-1", wantKey: "request-1"},
		{name: "legacy session ID", body: `{"action":"cancel","sessionID":"session-1"}`},
		{name: "missing target", body: `{"action":"cancel"}`, wantErr: "sessionID or requestID is required"},
		{name: "mismatched key", body: `{"action":"cancel","requestID":"request-1"}`, header: "request-2", wantErr: "requestID must match Idempotency-Key"},
		{name: "poll still requires session ID", body: `{"action":"poll","requestID":"request-1"}`, wantErr: "sessionID is required for poll"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			if tc.header != "" {
				r.Header.Set("Idempotency-Key", tc.header)
			}
			request, key, err := decodeExecRequest(httptest.NewRecorder(), r, &infrav1alpha1.TemplateVerbsExec{})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("decodeExecRequest error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeExecRequest error = %v", err)
			}
			if request.RequestID != tc.wantID || key != tc.wantKey {
				t.Fatalf("requestID/key = %q/%q, want %q/%q", request.RequestID, key, tc.wantID, tc.wantKey)
			}
		})
	}
}

func execContractWithAllowUnsynced() *infrav1alpha1.TemplateVerbs {
	contract := execContract()
	comp := contract.Components["backend"]
	comp.Exec.AllowUnsynced = true
	contract.Components["backend"] = comp
	return contract
}

func TestHandlerExecAllowUnsyncedBehavior(t *testing.T) {
	fastExecRun(t, time.Second)

	t.Run("no applied source dispatches unsynced for start and run", func(t *testing.T) {
		for _, action := range []ExecAction{ExecActionStart, ExecActionRun} {
			t.Run(string(action), func(t *testing.T) {
				rt, _, _ := statusUpstream(t, http.StatusOK, `{"running":true}`)
				executor := &scriptedExecutor{start: ExecResult{SessionID: "session-1", State: "succeeded"}}
				h := handlerFor(callersIn(execCluster, execInstance()), &fakeContract{contract: execContractWithAllowUnsynced()}, rt,
					withExec(executor),
					withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}))
				rec := postExec(t, h, `{"action":"`+string(action)+`","argv":["true"]}`, "run-1")
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d body %q, want 200", rec.Code, rec.Body.String())
				}
				if !executor.startCall.AllowUnsynced || executor.startCall.Request.SourceRevision != 0 || executor.startCall.Request.SourceDigest != "" {
					t.Fatalf("startCall = allowUnsynced:%v rev:%d digest:%q, want unsynced with zero source",
						executor.startCall.AllowUnsynced, executor.startCall.Request.SourceRevision, executor.startCall.Request.SourceDigest)
				}
				got := decodeExecResult(t, rec)
				if got.SourceRevision != 0 || got.SourceDigest != "" {
					t.Fatalf("result source = %d/%q, want empty for unsynced exec", got.SourceRevision, got.SourceDigest)
				}
			})
		}
	})

	t.Run("applied source after sync still stamps revision and disables unsynced flag", func(t *testing.T) {
		rt, _, _ := statusUpstream(t, http.StatusOK, `{"running":true,"sourceRevision":7,"sourceDigest":"`+testSourceDigest+`"}`)
		executor := &scriptedExecutor{start: ExecResult{SessionID: "session-1", State: "succeeded"}}
		h := handlerFor(callersIn(execCluster, execInstance()), &fakeContract{contract: execContractWithAllowUnsynced()}, rt,
			withExec(executor),
			withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}))
		rec := postExec(t, h, `{"action":"start","argv":["true"]}`, "run-1")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body %q, want 200", rec.Code, rec.Body.String())
		}
		if executor.startCall.AllowUnsynced || executor.startCall.Request.SourceRevision != 7 || executor.startCall.Request.SourceDigest != testSourceDigest {
			t.Fatalf("startCall = allowUnsynced:%v rev:%d digest:%q, want strict applied revision",
				executor.startCall.AllowUnsynced, executor.startCall.Request.SourceRevision, executor.startCall.Request.SourceDigest)
		}
	})

	t.Run("explicit source keeps strict fence even when allowUnsynced is true", func(t *testing.T) {
		executor := &scriptedExecutor{start: ExecResult{SessionID: "session-1", State: "succeeded"}}
		h := handlerFor(callersIn(execCluster, execInstance()), &fakeContract{contract: execContractWithAllowUnsynced()}, &fakeRuntime{},
			withExec(executor),
			withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}))
		rec := postExec(t, h, `{"action":"start","argv":["true"],"sourceRevision":3,"sourceDigest":"`+testSourceDigest+`"}`, "run-1")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body %q, want 200", rec.Code, rec.Body.String())
		}
		if executor.startCall.AllowUnsynced || executor.startCall.Request.SourceRevision != 3 {
			t.Fatalf("startCall = allowUnsynced:%v rev:%d, want strict explicit revision",
				executor.startCall.AllowUnsynced, executor.startCall.Request.SourceRevision)
		}
	})

	t.Run("explicit allowUnsynced false rejects when component reports no applied source", func(t *testing.T) {
		for _, action := range []ExecAction{ExecActionStart, ExecActionRun} {
			t.Run(string(action), func(t *testing.T) {
				rt, _, _ := statusUpstream(t, http.StatusOK, `{"running":true}`)
				contract := execContract()
				comp := contract.Components["backend"]
				comp.Exec.AllowUnsynced = false
				contract.Components["backend"] = comp
				executor := &scriptedExecutor{start: ExecResult{SessionID: "session-1", State: "succeeded"}}
				h := handlerFor(callersIn(execCluster, execInstance()), &fakeContract{contract: contract}, rt,
					withExec(executor),
					withDevelopment(&fakeDevelopment{component: &infrav1alpha1.TemplateDevelopmentComponent{}}))
				rec := postExec(t, h, `{"action":"`+string(action)+`","argv":["true"]}`, "run-1")
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d body %q, want 400", rec.Code, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), "no applied source revision") {
					t.Fatalf("body = %q, want actionable no applied source message", rec.Body.String())
				}
				if executor.startCall.Request.Action != "" {
					t.Fatalf("executor unexpectedly started: %+v", executor.startCall)
				}
			})
		}
	})

	t.Run("caller cannot spoof allowUnsynced in JSON body", func(t *testing.T) {
		h := newScriptedExecHandler(&scriptedExecutor{}, &fakeRuntime{})
		rec := postExec(t, h, `{"action":"start","argv":["true"],"allowUnsynced":true}`, "run-1")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `unknown field "allowUnsynced"`) {
			t.Fatalf("status = %d body %q, want 400 rejecting unknown field", rec.Code, rec.Body.String())
		}
	})
}

func TestHandlerExecStdinValidationAndNoEcho(t *testing.T) {
	fastExecRun(t, time.Second)
	secret := "super-secret-stdin-token-value-12345"

	t.Run("forwards stdin and never echoes in result JSON", func(t *testing.T) {
		executor := &scriptedExecutor{start: ExecResult{SessionID: "session-1", RequestID: "run-1", State: "succeeded"}}
		h := newScriptedExecHandler(executor, &fakeRuntime{})
		body, _ := json.Marshal(ExecRequest{
			Action: ExecActionRun, RequestID: "run-1", Argv: []string{"true"},
			SourceRevision: 1, SourceDigest: testSourceDigest, Stdin: secret,
		})
		rec := postExec(t, h, string(body), "run-1")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body %q, want 200", rec.Code, rec.Body.String())
		}
		if executor.startCall.Request.Stdin != secret {
			t.Fatalf("executor did not receive stdin")
		}
		if strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), `"stdin"`) {
			t.Fatalf("response JSON leaked stdin: %s", rec.Body.String())
		}
	})

	t.Run("accepts exact 64KiB stdin boundary", func(t *testing.T) {
		executor := &scriptedExecutor{start: ExecResult{SessionID: "session-1", State: "succeeded"}}
		h := newScriptedExecHandler(executor, &fakeRuntime{})
		body, _ := json.Marshal(ExecRequest{
			Action: ExecActionStart, RequestID: "run-1", Argv: []string{"true"},
			SourceRevision: 1, SourceDigest: testSourceDigest, Stdin: strings.Repeat("a", ExecMaxStdinBytes),
		})
		rec := postExec(t, h, string(body), "run-1")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body %q, want 200", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects oversized stdin without echoing it", func(t *testing.T) {
		oversized := secret + strings.Repeat("x", ExecMaxStdinBytes)
		executor := &scriptedExecutor{}
		h := newScriptedExecHandler(executor, &fakeRuntime{})
		body, _ := json.Marshal(ExecRequest{
			Action: ExecActionStart, RequestID: "run-1", Argv: []string{"true"},
			SourceRevision: 1, SourceDigest: testSourceDigest, Stdin: oversized,
		})
		rec := postExec(t, h, string(body), "run-1")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d body %q, want 400", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("error body leaked stdin content: %s", rec.Body.String())
		}
		if executor.startCall.Request.Action != "" {
			t.Fatal("oversized stdin reached executor")
		}
	})

	t.Run("rejects stdin on poll and cancel", func(t *testing.T) {
		for _, action := range []ExecAction{ExecActionPoll, ExecActionCancel} {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"action":"`+string(action)+`","sessionID":"s1","stdin":"x"}`))
			if _, _, err := decodeExecRequest(httptest.NewRecorder(), r, &infrav1alpha1.TemplateVerbsExec{}); err == nil {
				t.Fatalf("%s accepted stdin", action)
			}
		}
	})
}
