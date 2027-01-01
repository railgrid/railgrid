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
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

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
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusBadGateway || statusErr.Verb != "log" || !statusErr.NonEnvelope {
		t.Fatalf("got %T (%v), want *HTTPStatusError{Verb:log, Status:502, NonEnvelope:true}", err, err)
	}
}

func TestCallNon2xxEnvelopeWithoutErrorReturnsHTTPStatusError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"kind":"Status","code":401}`))
	}))
	defer server.Close()

	err := Call(t.Context(), &rest.Config{Host: server.URL}, instances, "web", "mint", nil, nil)
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusUnauthorized || statusErr.Verb != "mint" || statusErr.NonEnvelope {
		t.Fatalf("got %T (%v), want *HTTPStatusError{Verb:mint, Status:401, NonEnvelope:false}", err, err)
	}
	if statusErr.Error() != "mint: HTTP 401" {
		t.Fatalf("unexpected error string %q", statusErr.Error())
	}
}

func TestAddressRejectsInvalidNamesAndVerbs(t *testing.T) {
	cfg := &rest.Config{Host: "http://example.invalid"}
	for _, badName := range []string{"", ".", "..", "a/b", `a\b`, "a?x=1", "a#frag", "a\nb", "a\x00b"} {
		if _, _, err := address(cfg, instances, badName, "log"); err == nil {
			t.Errorf("address accepted bad name %q", badName)
		}
	}
	for _, badVerb := range []string{"", "/", "/log", "log/", "a//b", ".", "..", "../secret", "a/../b", "log me", "log\t", "log?x=1", "log#f", `a\b`, "a\x00b"} {
		if _, _, err := address(cfg, instances, "web", badVerb); err == nil {
			t.Errorf("address accepted bad verb %q", badVerb)
		}
	}
	// Multi-segment verbs used by infrastructure (e.g. workspace/list) remain valid.
	if _, endpoint, err := address(cfg, instances, "web", "workspace/list"); err != nil {
		t.Errorf("address rejected workspace/list: %v", err)
	} else if !strings.HasSuffix(endpoint, "/instances/web/workspace/list") {
		t.Errorf("unexpected endpoint %q", endpoint)
	}
}

func TestCallWithOptionsTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(250 * time.Millisecond):
			_, _ = w.Write([]byte(`{"result":{"ok":true}}`))
		case <-r.Context().Done():
		}
	}))
	defer server.Close()

	cfg := &rest.Config{Host: server.URL}
	err := CallWithOptions(t.Context(), cfg, instances, "web", "slow", map[string]any{}, nil, WithTimeout(40*time.Millisecond))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want context.DeadlineExceeded", err)
	}

	// Non-positive timeout relies solely on ctx deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	err = CallWithOptions(ctx, cfg, instances, "web", "slow", map[string]any{}, nil, WithTimeout(0))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WithTimeout(0) got %v, want caller context deadline", err)
	}

	ctxLong, cancelLong := context.WithTimeout(t.Context(), time.Second)
	defer cancelLong()
	var out struct {
		OK bool `json:"ok"`
	}
	if err := CallWithOptions(ctxLong, cfg, instances, "web", "slow", map[string]any{}, &out, WithTimeout(-1*time.Second)); err != nil {
		t.Fatalf("WithTimeout(-1s) failed: %v", err)
	}
	if !out.OK {
		t.Fatalf("expected ok=true, got %+v", out)
	}
}

func TestCallWithOptionsMaxResponseBytes(t *testing.T) {
	large := strings.Repeat("a", MaxResponseBytes+128)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/web/small":
			_, _ = w.Write([]byte(`{"result":{"data":"0123456789abcdef"}}`))
		default:
			_, _ = w.Write([]byte(`{"result":{"data":"` + large + `"}}`))
		}
	}))
	defer server.Close()

	cfg := &rest.Config{Host: server.URL}

	// Smaller cap rejects.
	if err := CallWithOptions(t.Context(), cfg, instances, "web", "small", nil, nil, WithMaxResponseBytes(16)); err == nil || !strings.Contains(err.Error(), "exceeds 16 bytes") {
		t.Fatalf("got %v, want exceeds 16 bytes error", err)
	}

	// Default 1 MiB cap rejects oversized response.
	if err := CallWithOptions(t.Context(), cfg, instances, "web", "big", nil, nil); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("got %v, want exceeds default cap error", err)
	}

	// Non-positive cap falls back to default MaxResponseBytes.
	if err := CallWithOptions(t.Context(), cfg, instances, "web", "big", nil, nil, WithMaxResponseBytes(0)); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("got %v, want exceeds default cap error", err)
	}

	// Higher cap succeeds.
	var out struct {
		Data string `json:"data"`
	}
	if err := CallWithOptions(t.Context(), cfg, instances, "web", "big", nil, &out, WithMaxResponseBytes(int64(len(large)+1024))); err != nil {
		t.Fatalf("big call failed: %v", err)
	}
	if len(out.Data) != len(large) {
		t.Fatalf("got len %d, want %d", len(out.Data), len(large))
	}
}

func TestCallWithOptionsHeader(t *testing.T) {
	var gotAuth, gotIdem, gotCustom, gotContentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotIdem = r.Header.Get("Idempotency-Key")
		gotCustom = r.Header.Get("X-Trace-Id")
		gotContentType = r.Header.Get("Content-Type")
		_, _ = w.Write([]byte(`{"result":{}}`))
	}))
	defer server.Close()

	cfg := &rest.Config{Host: server.URL, BearerToken: "config-token"}
	err := CallWithOptions(
		t.Context(), cfg, instances, "web", "act", map[string]any{}, nil,
		WithHeader("Authorization", "Bearer spoofed"),
		WithHeader("authorization", "Bearer spoofed-lower"),
		WithHeader("Idempotency-Key", "req-123"),
		WithHeader("x-trace-id", "trace-abc"),
		WithHeader("", "ignored"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer config-token" {
		t.Errorf("Authorization = %q, want config bearer", gotAuth)
	}
	if gotIdem != "req-123" {
		t.Errorf("Idempotency-Key = %q, want req-123", gotIdem)
	}
	if gotCustom != "trace-abc" {
		t.Errorf("X-Trace-Id = %q, want trace-abc", gotCustom)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
}
