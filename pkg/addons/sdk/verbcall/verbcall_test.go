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

package verbcall

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

var instances = schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"}

func TestCall(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"requestID":"x","result":{"secretRef":{"name":"web-pull"}}}`))
	}))
	defer server.Close()

	config := &rest.Config{Host: server.URL + "/services/apiexport/root:x/apps/clusters/abc", BearerToken: "addon-token"}
	var out struct {
		SecretRef struct {
			Name string `json:"name"`
		} `json:"secretRef"`
	}
	if err := Call(t.Context(), config, instances, "web", "image-pull-credential", map[string]any{"dockerConfigJSON": "{}"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := "/services/apiexport/root:x/apps/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/web/image-pull-credential"; gotPath != want {
		t.Errorf("path %s, want %s", gotPath, want)
	}
	if gotAuth != "Bearer addon-token" {
		t.Errorf("authorization %q, want the add-on's bearer", gotAuth)
	}
	if input, ok := gotBody["input"].(map[string]any); !ok || input["dockerConfigJSON"] != "{}" || len(gotBody) != 1 {
		t.Errorf("body %v, want exactly {input: ...}", gotBody)
	}
	if out.SecretRef.Name != "web-pull" {
		t.Errorf("result %+v", out)
	}
}

func TestCallError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"updating this instance is not permitted","retryable":false}}`))
	}))
	defer server.Close()

	err := Call(t.Context(), &rest.Config{Host: server.URL}, instances, "web", "image-pull-credential", map[string]any{}, nil)
	var verbErr *Error
	if !errors.As(err, &verbErr) || verbErr.Code != "forbidden" || verbErr.Status != http.StatusForbidden {
		t.Fatalf("got %v, want the envelope's error", err)
	}
}

// Do sends the request as it is, query and all, and hands the answer back
// unread: a stream is read by the caller for as long as it lasts.
func TestDo(t *testing.T) {
	var gotMethod, gotQuery, gotType, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotQuery, gotType = r.Method, r.URL.RawQuery, r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte("older than the applied revision"))
	}))
	defer server.Close()

	resp, err := Do(t.Context(), &rest.Config{Host: server.URL}, instances, "web", "sync", Request{
		Method: http.MethodPost, Query: url.Values{"component": {"api"}},
		Body: strings.NewReader(`{"files":[]}`), ContentType: "application/json",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusConflict || string(body) != "older than the applied revision" {
		t.Errorf("answer %d %q, want the serving add-on's as it was", resp.StatusCode, body)
	}
	if gotMethod != http.MethodPost || gotQuery != "component=api" || gotType != "application/json" || gotBody != `{"files":[]}` {
		t.Errorf("sent %s ?%s %s %s", gotMethod, gotQuery, gotType, gotBody)
	}

	if _, err := Do(t.Context(), &rest.Config{Host: server.URL}, instances, "web", "log", Request{}); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("an empty method sent %s, want GET", gotMethod)
	}
}

// An answer that is not an envelope says nothing of what it carried.
func TestCallDoesNotEchoTheAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`secret-token-in-a-proxy-error-page`))
	}))
	defer server.Close()

	err := Call(t.Context(), &rest.Config{Host: server.URL}, instances, "web", "log", nil, nil)
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("got %v, want an error that does not carry the body", err)
	}
}
