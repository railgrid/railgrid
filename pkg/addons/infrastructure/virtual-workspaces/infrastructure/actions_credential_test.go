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
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

// testActionsToken is what a ServiceAccount token looks like: three base64url
// segments. It is never to appear in a log, an error or an answer.
const testActionsToken = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJzeXN0ZW06c2VydmljZWFjY291bnQifQ.c2lnbmF0dXJlLXNlY3JldA"

// logSink collects what the verb logs.
type logSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *logSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// actionsCredentialRequest is a POST of input to the verb, logging to sink.
func actionsCredentialRequest(t *testing.T, sink *logSink, input any) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{"input": input})
	if err != nil {
		t.Fatal(err)
	}
	return withLog(stamped(http.MethodPost, verbURL(infrav1alpha1.ActionsCredentialVerb), testUser, bytes.NewReader(body)), sink)
}

func withLog(r *http.Request, sink *logSink) *http.Request {
	logger := funcr.New(func(prefix, args string) {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		sink.buf.WriteString(prefix + " " + args + "\n")
	}, funcr.Options{Verbosity: 10})
	return r.WithContext(klog.NewContext(r.Context(), logger))
}

// actionsCredentialCallers is the add-on seeing the runner Instance, with the
// caller allowed get on it, and update when allowUpdate.
func actionsCredentialCallers(allowUpdate bool) *fakeCallers {
	return pullCredentialCallers(allowUpdate)
}

// runtimeSecretKey is where the verb keeps the runner Instance's token.
func runtimeSecretKey() string {
	return kro.RuntimeNamespace(testWorkspace, runnerInstance(testNamespace).GetNamespace()) + "/" + kro.ActionsCredentialSecretName(testNamespace)
}

type actionsCredentialAnswer struct {
	Result ActionsCredentialResult `json:"result"`
	Error  *verbError              `json:"error"`
}

func decodeActionsCredential(t *testing.T, rec *httptest.ResponseRecorder) actionsCredentialAnswer {
	t.Helper()
	var answer actionsCredentialAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("response is not an envelope: %v: %s", err, rec.Body.String())
	}
	return answer
}

// assertNotLeaked fails when the token is in what the caller got back or in
// what the verb logged.
func assertNotLeaked(t *testing.T, rec *httptest.ResponseRecorder, sink *logSink, token string) {
	t.Helper()
	if strings.Contains(rec.Body.String(), token) {
		t.Errorf("the answer carries the token: %s", rec.Body.String())
	}
	if strings.Contains(sink.String(), token) {
		t.Errorf("the token was logged: %s", sink.String())
	}
}

// A caller who may update the Instance hands over a token: it is kept on the
// runtime cluster, in the Instance's runtime namespace, under the name the
// development overlay mounts, and a new one replaces it in place.
func TestActionsCredentialStoresAndReplaces(t *testing.T) {
	rt := &fakeRuntime{}
	h := newTestHandler(t, actionsCredentialCallers(true), rt)
	sink := &logSink{}
	expires := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second).Format(time.RFC3339)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{"token": testActionsToken, "expiresAt": expires}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if answer := decodeActionsCredential(t, rec); answer.Error != nil || !answer.Result.Stored || answer.Result.ExpiresAt != expires {
		t.Fatalf("answer = %+v", answer)
	}
	secret, ok := rt.secrets[runtimeSecretKey()]
	if !ok {
		t.Fatalf("no Secret %s on the runtime cluster; have %v", runtimeSecretKey(), rt.secrets)
	}
	if string(secret.Data[kro.ActionsCredentialKey]) != testActionsToken || len(secret.Data) != 1 {
		t.Errorf("Secret data has %d keys, token stored = %t", len(secret.Data), string(secret.Data[kro.ActionsCredentialKey]) == testActionsToken)
	}
	if secret.Labels[kro.LabelManagedBy] != kro.ManagedByValue || secret.Labels[kro.LabelTenant] != kro.LabelTenantValue(testWorkspace) {
		t.Errorf("labels = %v", secret.Labels)
	}
	if secret.Annotations[actionsCredentialExpiresAnnotation] != expires {
		t.Errorf("expiry annotation = %q, want %q", secret.Annotations[actionsCredentialExpiresAnnotation], expires)
	}
	assertNotLeaked(t, rec, sink, testActionsToken)

	// A refresh is one more write of the same Secret, not a second Secret.
	refreshed := testActionsToken + "-2"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{"token": refreshed, "expiresAt": expires}))
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status = %d, body %s", rec.Code, rec.Body.String())
	}
	if len(rt.secrets) != 1 || string(rt.secrets[runtimeSecretKey()].Data[kro.ActionsCredentialKey]) != refreshed {
		t.Errorf("after the refresh the runtime holds %d Secrets, the new token stored = %t", len(rt.secrets), string(rt.secrets[runtimeSecretKey()].Data[kro.ActionsCredentialKey]) == refreshed)
	}
	assertNotLeaked(t, rec, sink, refreshed)
}

// An empty input clears the token: the Secret goes, and with it the file.
func TestActionsCredentialClears(t *testing.T) {
	rt := &fakeRuntime{}
	h := newTestHandler(t, actionsCredentialCallers(true), rt)
	sink := &logSink{}
	expires := time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{"token": testActionsToken, "expiresAt": expires}))
	if rec.Code != http.StatusOK {
		t.Fatalf("store status = %d, body %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{}))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear status = %d, body %s", rec.Code, rec.Body.String())
	}
	if answer := decodeActionsCredential(t, rec); answer.Error != nil || answer.Result.Stored {
		t.Fatalf("answer = %+v", answer)
	}
	if _, ok := rt.secrets[runtimeSecretKey()]; ok || rt.deletes != 1 {
		t.Fatalf("the Secret is still there (deletes %d)", rt.deletes)
	}

	// Clearing what is not there is no error: the runtime reports none.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{}))
	if rec.Code != http.StatusOK {
		t.Fatalf("second clear status = %d, body %s", rec.Code, rec.Body.String())
	}
}

// The caller must be able to update the Instance: what its workload runs
// with is a change to it. Without that nothing reaches the runtime.
func TestActionsCredentialNeedsUpdate(t *testing.T) {
	for _, tc := range []struct {
		name        string
		allowUpdate bool
		input       map[string]any
		wantStatus  int
	}{
		{"store with update", true, map[string]any{"token": testActionsToken, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}, http.StatusOK},
		{"store with get only", false, map[string]any{"token": testActionsToken, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}, http.StatusForbidden},
		{"clear with get only", false, map[string]any{}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &fakeRuntime{}
			h := newTestHandler(t, actionsCredentialCallers(tc.allowUpdate), rt)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, actionsCredentialRequest(t, &logSink{}, tc.input))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d, body %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus != http.StatusOK && (rt.puts != 0 || rt.deletes != 0) {
				t.Fatalf("a refused caller reached the runtime: %d puts, %d deletes", rt.puts, rt.deletes)
			}
		})
	}
}

// The review is asked about update on the Instance itself, in the
// workspace the request addressed.
func TestActionsCredentialReviewsUpdateOnTheInstance(t *testing.T) {
	callers := runnerCallers()
	var asked []authorizationv1.ResourceAttributes
	callers.allow = func(a authorizationv1.ResourceAttributes) bool {
		asked = append(asked, a)
		return true
	}
	h := newTestHandler(t, callers, &fakeRuntime{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, actionsCredentialRequest(t, &logSink{}, map[string]any{}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	want := authorizationv1.ResourceAttributes{Group: instancesGVR.Group, Version: instancesGVR.Version, Resource: instancesGVR.Resource, Name: testNamespace, Verb: "update"}
	for _, a := range asked {
		if a == want {
			return
		}
	}
	t.Fatalf("the reviews asked %+v, none is %+v", asked, want)
}

func TestActionsCredentialRejectsBadInput(t *testing.T) {
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for name, input := range map[string]any{
		"null":              nil,
		"a string":          testActionsToken,
		"no expiry":         map[string]any{"token": testActionsToken},
		"bad expiry":        map[string]any{"token": testActionsToken, "expiresAt": "tomorrow"},
		"expired":           map[string]any{"token": testActionsToken, "expiresAt": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)},
		"expiry alone":      map[string]any{"expiresAt": future},
		"unknown field":     map[string]any{"token": testActionsToken, "expiresAt": future, "audience": "x"},
		"space in token":    map[string]any{"token": "Bearer " + testActionsToken, "expiresAt": future},
		"newline in token":  map[string]any{"token": testActionsToken + "\n", "expiresAt": future},
		"token over bound":  map[string]any{"token": strings.Repeat("a", actionsCredentialMaxTokenBytes+1), "expiresAt": future},
		"non-ascii token":   map[string]any{"token": testActionsToken + "é", "expiresAt": future},
		"empty with expiry": map[string]any{"token": "", "expiresAt": future},
	} {
		t.Run(name, func(t *testing.T) {
			rt := &fakeRuntime{}
			sink := &logSink{}
			h := newTestHandler(t, actionsCredentialCallers(true), rt)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, actionsCredentialRequest(t, sink, input))
			answer := decodeActionsCredential(t, rec)
			if rec.Code != http.StatusBadRequest || answer.Error == nil || answer.Error.Code != "invalid_input" {
				t.Fatalf("status %d, answer %+v, want invalid_input", rec.Code, answer)
			}
			if rt.puts != 0 || rt.deletes != 0 {
				t.Fatalf("bad input reached the runtime: %d puts, %d deletes", rt.puts, rt.deletes)
			}
			assertNotLeaked(t, rec, sink, testActionsToken)
		})
	}
}

// The request is bounded before it is read whole.
func TestActionsCredentialBoundsTheRequest(t *testing.T) {
	rt := &fakeRuntime{}
	h := newTestHandler(t, actionsCredentialCallers(true), rt)
	body := `{"input":{"token":"` + strings.Repeat("a", actionsCredentialMaxInputBytes) + `","expiresAt":"2099-01-01T00:00:00Z"}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, stamped(http.MethodPost, verbURL(infrav1alpha1.ActionsCredentialVerb), testUser, strings.NewReader(body)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if rt.puts != 0 {
		t.Fatal("an oversized request reached the runtime")
	}
}

// A failed write says so, retryably, and neither its answer nor the log
// quotes what the runtime said, which could hold what was sent.
func TestActionsCredentialWriteFailureLeaksNothing(t *testing.T) {
	for name, err := range map[string]error{
		"other":             errors.New("the runtime said " + testActionsToken),
		"no namespace yet":  apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, testActionsToken),
		"invalid by server": apierrors.NewBadRequest("data[token]: " + testActionsToken),
	} {
		t.Run(name, func(t *testing.T) {
			rt := &fakeRuntime{putErr: err}
			sink := &logSink{}
			h := newTestHandler(t, actionsCredentialCallers(true), rt)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{"token": testActionsToken, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}))
			answer := decodeActionsCredential(t, rec)
			if rec.Code != http.StatusServiceUnavailable || answer.Error == nil || !answer.Error.Retryable {
				t.Fatalf("status %d, answer %+v, want a retryable failure", rec.Code, answer)
			}
			if !strings.Contains(sink.String(), "actions-credential write failed") {
				t.Errorf("the failure was not logged: %q", sink.String())
			}
			assertNotLeaked(t, rec, sink, testActionsToken)
		})
	}
}

// A component address is not an actions-credential address.
func TestActionsCredentialRefusesComponent(t *testing.T) {
	rt := &fakeRuntime{}
	h := newTestHandler(t, actionsCredentialCallers(true), rt)
	r := stamped(http.MethodPost, componentURL(testWorkspace, testNamespace, "web", infrav1alpha1.ActionsCredentialVerb), testUser, strings.NewReader(`{"input":{}}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest || rt.deletes != 0 {
		t.Fatalf("status = %d (deletes %d), want 400", rec.Code, rt.deletes)
	}
}
