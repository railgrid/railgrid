// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package infrastructure

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
)

type fakeHandoffs struct {
	got []string
	err error
}

func (f *fakeHandoffs) Handoff(_ context.Context, cluster, name, appURL, who string) (string, time.Time, error) {
	f.got = []string{cluster, name, appURL, who}
	return "https://console.example.test/services/authentication/apps/handoff?code=one-use", time.Date(2026, 12, 5, 12, 1, 0, 0, time.UTC), f.err
}

// appInstance is an Instance serving its app at its URL with access.
func appInstance(access string) *unstructured.Unstructured {
	instance := runnerInstance(testNamespace)
	_ = unstructured.SetNestedField(instance.Object, "https://shop-1a2b.apps.example.test:10443", "status", "url")
	if access != "" {
		_ = unstructured.SetNestedField(instance.Object, access, "spec", "values", "access")
	}
	return instance
}

func callAccess(t *testing.T, h *Server) (int, AccessResult, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, stamped(http.MethodPost, verbURL(AccessVerb), testUser, strings.NewReader(`{"input":{}}`)))
	var env struct {
		Result AccessResult `json:"result"`
		Error  *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not an envelope: %v: %s", err, rec.Body)
	}
	code := ""
	if env.Error != nil {
		code = env.Error.Code
	}
	return rec.Code, env.Result, code
}

// A private app's caller gets a one-use sign-in, asked of the hub for that
// Instance at its URL, on behalf of the caller kcp let through.
func TestAccessHandsOutASignInToAPrivateApp(t *testing.T) {
	handoffs := &fakeHandoffs{}
	h := newTestHandler(t, callersIn(testWorkspace, appInstance("private")), &fakeRuntime{}, func(s *Server) { s.handoffs = handoffs })
	status, result, code := callAccess(t, h)
	if status != http.StatusOK || code != "" {
		t.Fatalf("access = %d %q", status, code)
	}
	if !result.Private || !strings.Contains(result.URL, "/apps/handoff?code=") || result.ExpiresAt != "2026-12-05T12:01:00Z" {
		t.Fatalf("access answered %+v", result)
	}
	want := []string{testWorkspace, testNamespace, "https://shop-1a2b.apps.example.test:10443", testUser}
	if strings.Join(handoffs.got, " ") != strings.Join(want, " ") {
		t.Fatalf("the hub was asked for %v, want %v", handoffs.got, want)
	}
}

// A public app needs no sign-in: its URL is the answer, and the hub is not
// asked.
func TestAccessToAPublicAppIsItsURL(t *testing.T) {
	for _, access := range []string{"public", ""} {
		handoffs := &fakeHandoffs{}
		h := newTestHandler(t, callersIn(testWorkspace, appInstance(access)), &fakeRuntime{}, func(s *Server) { s.handoffs = handoffs })
		status, result, _ := callAccess(t, h)
		if status != http.StatusOK || result.Private || result.URL != "https://shop-1a2b.apps.example.test:10443" || handoffs.got != nil {
			t.Fatalf("access %q = %d %+v, hub asked %v", access, status, result, handoffs.got)
		}
	}
}

// Without a hub to ask, or a URL to sign in to, there is no sign-in, and the
// caller is told which.
func TestAccessWithoutAHubOrAURL(t *testing.T) {
	h := newTestHandler(t, callersIn(testWorkspace, appInstance("private")), &fakeRuntime{})
	if status, _, code := callAccess(t, h); status != http.StatusInternalServerError || code != "unavailable" {
		t.Fatalf("access with no hub = %d %q", status, code)
	}
	h = newTestHandler(t, callersIn(testWorkspace, appInstance("private")), &fakeRuntime{}, func(s *Server) { s.handoffs = &fakeHandoffs{err: errors.New("the hub answered 403")} })
	if status, _, code := callAccess(t, h); status != http.StatusServiceUnavailable || code != "unavailable" {
		t.Fatalf("access the hub refused = %d %q", status, code)
	}
	h = newTestHandler(t, callersIn(testWorkspace, runnerInstance(testNamespace)), &fakeRuntime{}, func(s *Server) { s.handoffs = &fakeHandoffs{} })
	if status, _, code := callAccess(t, h); status != http.StatusServiceUnavailable || code != "not_served" {
		t.Fatalf("access with no URL = %d %q", status, code)
	}
}

// The hub is asked on kcp's address with the add-on's own credential.
func TestHubHandoffsAsksAsTheAddon(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]string
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = io.WriteString(w, `{"url":"https://console.example.test/services/authentication/apps/handoff?code=c","expiresAt":"2026-12-05T12:01:00Z"}`)
	}))
	defer hub.Close()
	handoffs, err := NewHubHandoffs(&rest.Config{
		Host: hub.URL + "/clusters/root:railgrid:system:addons:infrastructure", BearerToken: "addon-token",
		TLSClientConfig: rest.TLSClientConfig{Insecure: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	url, expires, err := handoffs.Handoff(context.Background(), "c1", "shop", "https://shop.example.test", "alice")
	if err != nil || url == "" || expires.IsZero() {
		t.Fatalf("Handoff = %q %v %v", url, expires, err)
	}
	if gotPath != HubHandoffPath || gotAuth != "Bearer addon-token" || gotBody["cluster"] != "c1" || gotBody["name"] != "shop" || gotBody["user"] != "alice" {
		t.Fatalf("the hub was asked %s with %v", gotPath, gotBody)
	}
}
