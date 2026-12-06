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
	"context"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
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

// storedActionsSecret is the tenant Secret the verb keeps the runner
// Instance's token in; nil when there is none.
func storedActionsSecret(t *testing.T, callers *fakeCallers) *unstructured.Unstructured {
	t.Helper()
	secret, err := callers.client.Resource(tenantSecretsGVR).Namespace(infrav1alpha1.CredentialsNamespace).
		Get(context.Background(), infrav1alpha1.ActionsCredentialSecretName(testNamespace), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("get actions credential Secret: %v", err)
	}
	return secret
}

// secretWrites counts the Secret writes the add-on made in the workspace.
func secretWrites(callers *fakeCallers) int {
	n := 0
	for _, action := range callers.client.(*dynamicfake.FakeDynamicClient).Actions() {
		switch action.GetVerb() {
		case "create", "update", "delete", "patch":
			if action.GetResource().Resource == tenantSecretsGVR.Resource {
				n++
			}
		}
	}
	return n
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

// A caller who may update the Instance hands over a token: it is kept as the
// add-on's own Secret in the workspace, owned by the Instance, and a new one
// replaces it in place. Nothing is written on the runtime cluster: the
// instance controller bridges the Secret there.
func TestActionsCredentialStoresAndReplaces(t *testing.T) {
	callers := actionsCredentialCallers(true)
	h := newTestHandler(t, callers, &fakeRuntime{})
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
	secret := storedActionsSecret(t, callers)
	if secret == nil {
		t.Fatal("no actions credential Secret in the workspace")
	}
	if got, _, _ := unstructured.NestedStringMap(secret.Object, "stringData"); got[kro.ActionsCredentialKey] != testActionsToken || len(got) != 1 {
		t.Errorf("Secret data has %d keys, token stored = %t", len(got), got[kro.ActionsCredentialKey] == testActionsToken)
	}
	if got := secret.GetLabels()[infrav1alpha1.OwnerLabel]; got != infrav1alpha1.Owner {
		t.Errorf("owner label = %q, want %s", got, infrav1alpha1.Owner)
	}
	if owners := secret.GetOwnerReferences(); len(owners) != 1 || owners[0].Kind != "Instance" || owners[0].Name != testNamespace {
		t.Errorf("ownerReferences = %+v, want the Instance", owners)
	}
	if got := secret.GetAnnotations()[actionsCredentialExpiresAnnotation]; got != expires {
		t.Errorf("expiry annotation = %q, want %q", got, expires)
	}
	assertNotLeaked(t, rec, sink, testActionsToken)

	// A refresh is one more write of the same Secret, not a second Secret.
	refreshed := testActionsToken + "-2"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{"token": refreshed, "expiresAt": expires}))
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status = %d, body %s", rec.Code, rec.Body.String())
	}
	got, _, _ := unstructured.NestedStringMap(storedActionsSecret(t, callers).Object, "stringData")
	if got[kro.ActionsCredentialKey] != refreshed {
		t.Errorf("after the refresh the new token stored = %t", got[kro.ActionsCredentialKey] == refreshed)
	}
	list, err := callers.client.Resource(tenantSecretsGVR).Namespace(infrav1alpha1.CredentialsNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("Secrets after refresh = %d (err %v), want 1", len(list.Items), err)
	}
	assertNotLeaked(t, rec, sink, refreshed)
}

// An empty input clears the token: the Secret loses it, and the controller
// takes the runtime copy (and with it the file) away.
func TestActionsCredentialClears(t *testing.T) {
	callers := actionsCredentialCallers(true)
	h := newTestHandler(t, callers, &fakeRuntime{})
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
	// The export claims no delete on secrets: the clear is an update that
	// drops the token, which the controller reads as "withdraw".
	cleared := storedActionsSecret(t, callers)
	if cleared == nil {
		t.Fatal("the Secret was deleted; the claim grants no delete")
	}
	for _, field := range []string{"data", "stringData"} {
		if got, _, _ := unstructured.NestedMap(cleared.Object, field); len(got) != 0 {
			t.Fatalf("cleared Secret still has %s keys %d", field, len(got))
		}
	}
	if len(cleared.GetAnnotations()) != 0 {
		t.Errorf("cleared Secret keeps annotations %v", cleared.GetAnnotations())
	}
	if cleared.GetLabels()[infrav1alpha1.OwnerLabel] != infrav1alpha1.Owner || len(cleared.GetOwnerReferences()) != 1 {
		t.Errorf("cleared Secret lost its owner label or ownerReference: %v %v", cleared.GetLabels(), cleared.GetOwnerReferences())
	}
	for _, action := range callers.client.(*dynamicfake.FakeDynamicClient).Actions() {
		if action.GetVerb() == "delete" {
			t.Fatalf("the clear used %s, which the claim does not grant", action.GetVerb())
		}
	}

	// Clearing again, or what was never there, writes nothing.
	writes := secretWrites(callers)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{}))
	if rec.Code != http.StatusOK || secretWrites(callers) != writes {
		t.Fatalf("second clear status = %d, writes %d -> %d", rec.Code, writes, secretWrites(callers))
	}
	fresh := actionsCredentialCallers(true)
	rec = httptest.NewRecorder()
	newTestHandler(t, fresh, &fakeRuntime{}).ServeHTTP(rec, actionsCredentialRequest(t, sink, map[string]any{}))
	if rec.Code != http.StatusOK || secretWrites(fresh) != 0 {
		t.Fatalf("clear of nothing: status %d, writes %d", rec.Code, secretWrites(fresh))
	}
}

// The caller must be able to update the Instance: what its workload runs
// with is a change to it. Without that nothing is written.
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
			callers := actionsCredentialCallers(tc.allowUpdate)
			h := newTestHandler(t, callers, &fakeRuntime{})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, actionsCredentialRequest(t, &logSink{}, tc.input))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d, body %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus != http.StatusOK && secretWrites(callers) != 0 {
				t.Fatalf("a refused caller wrote %d Secrets", secretWrites(callers))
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
			callers := actionsCredentialCallers(true)
			sink := &logSink{}
			h := newTestHandler(t, callers, &fakeRuntime{})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, actionsCredentialRequest(t, sink, input))
			answer := decodeActionsCredential(t, rec)
			if rec.Code != http.StatusBadRequest || answer.Error == nil || answer.Error.Code != "invalid_input" {
				t.Fatalf("status %d, answer %+v, want invalid_input", rec.Code, answer)
			}
			if n := secretWrites(callers); n != 0 {
				t.Fatalf("bad input wrote %d Secrets", n)
			}
			assertNotLeaked(t, rec, sink, testActionsToken)
		})
	}
}

// The request is bounded before it is read whole.
func TestActionsCredentialBoundsTheRequest(t *testing.T) {
	callers := actionsCredentialCallers(true)
	h := newTestHandler(t, callers, &fakeRuntime{})
	body := `{"input":{"token":"` + strings.Repeat("a", actionsCredentialMaxInputBytes) + `","expiresAt":"2099-01-01T00:00:00Z"}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, stamped(http.MethodPost, verbURL(infrav1alpha1.ActionsCredentialVerb), testUser, strings.NewReader(body)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if secretWrites(callers) != 0 {
		t.Fatal("an oversized request was written")
	}
}

// A failed write says so, retryably, and neither its answer nor the log
// quotes what the API server said, which could hold what was sent.
func TestActionsCredentialWriteFailureLeaksNothing(t *testing.T) {
	for name, err := range map[string]error{
		"other":             errors.New("the server said " + testActionsToken),
		"forbidden":         apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, testActionsToken, errors.New(testActionsToken)),
		"invalid by server": apierrors.NewBadRequest("data[token]: " + testActionsToken),
	} {
		t.Run(name, func(t *testing.T) {
			callers := actionsCredentialCallers(true)
			callers.client.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, err
			})
			sink := &logSink{}
			h := newTestHandler(t, callers, &fakeRuntime{})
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
	callers := actionsCredentialCallers(true)
	h := newTestHandler(t, callers, &fakeRuntime{})
	r := stamped(http.MethodPost, componentURL(testWorkspace, testNamespace, "web", infrav1alpha1.ActionsCredentialVerb), testUser, strings.NewReader(`{"input":{}}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest || secretWrites(callers) != 0 {
		t.Fatalf("status = %d (writes %d), want 400", rec.Code, secretWrites(callers))
	}
}
