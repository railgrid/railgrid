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

package directory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

func TestNewValidatesConfigAndCluster(t *testing.T) {
	validCluster := "11tcw27t4rdtnacy"
	for name, tc := range map[string]struct {
		cfg     *rest.Config
		cluster string
		wantURL string
	}{
		"explicit cluster from bare host": {
			cfg:     &rest.Config{Host: "https://api.example.com"},
			cluster: validCluster,
			wantURL: "https://api.example.com/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/" + validCluster + "/directory",
		},
		"inferred cluster from cluster host": {
			cfg:     &rest.Config{Host: "https://api.example.com/clusters/" + validCluster},
			cluster: "",
			wantURL: "https://api.example.com/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/" + validCluster + "/directory",
		},
		"explicit cluster overrides addon workspace host": {
			cfg:     &rest.Config{Host: "https://api.example.com/clusters/root:railgrid:system:addons:agents"},
			cluster: validCluster,
			wantURL: "https://api.example.com/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/" + validCluster + "/directory",
		},
		"apiexport virtual workspace host stripped to kcp root": {
			cfg:     &rest.Config{Host: "https://api.example.com/services/apiexport/root:addons:x/x.example.dev/clusters/" + validCluster},
			cluster: "",
			wantURL: "https://api.example.com/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/workspaces/" + validCluster + "/directory",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := New(tc.cfg, tc.cluster)
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			if c.Endpoint() != tc.wantURL {
				t.Fatalf("Endpoint = %q, want %q", c.Endpoint(), tc.wantURL)
			}
		})
	}

	for name, tc := range map[string]struct {
		cfg     *rest.Config
		cluster string
	}{
		"nil config":      {nil, validCluster},
		"empty host":      {&rest.Config{}, validCluster},
		"invalid scheme":  {&rest.Config{Host: "ftp://api.example.com"}, validCluster},
		"missing cluster": {&rest.Config{Host: "https://api.example.com"}, ""},
		"workspace path":  {&rest.Config{Host: "https://api.example.com"}, "root:org:ws"},
		"path traversal":  {&rest.Config{Host: "https://api.example.com"}, validCluster + "/../other"},
		"slash in id":     {&rest.Config{Host: "https://api.example.com"}, "a/b"},
	} {
		t.Run("reject "+name, func(t *testing.T) {
			if _, err := New(tc.cfg, tc.cluster); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}

func TestNewForWorkspaceValidatesScope(t *testing.T) {
	c, err := NewForWorkspace(&rest.Config{Host: "https://api.example.com/clusters/ignored"}, "org-1", "ws-1")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://api.example.com/services/tenancy/clusters/org-1/apis/tenants.railgrid.ai/v1alpha1/workspaces/ws-1/directory"
	if c.Endpoint() != want {
		t.Fatalf("Endpoint = %q, want %q", c.Endpoint(), want)
	}
	for _, tc := range []struct{ org, ws string }{
		{"", "ws-1"},
		{"org-1", ""},
		{"..", "ws-1"},
		{"org-1", ".."},
		{"org:ws", "ws-1"},
		{"org/1", "ws-1"},
		{"org-1", "ws/1"},
	} {
		if _, err := NewForWorkspace(&rest.Config{Host: "https://api.example.com"}, tc.org, tc.ws); err == nil {
			t.Errorf("NewForWorkspace(%q, %q) succeeded, want error", tc.org, tc.ws)
		}
	}
}

func TestClientReadOperationsAndErrors(t *testing.T) {
	members := []Member{
		{UserID: "user-alice", Email: "alice@example.com", DisplayName: "Alice", Role: "admin", RBACIdentity: "railgrid:alice@example.com"},
		{UserID: "user-bob", Email: "bob@example.com", DisplayName: "Bob", Role: "member", RBACIdentity: "railgrid:bob@example.com"},
		{UserID: "static-user-1234", DisplayName: "railgrid:static:1234", Role: "member", RBACIdentity: "railgrid:static:1234"},
	}

	var methods []string
	var lastAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		lastAuth = r.Header.Get("Authorization")
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(metav1.Status{Code: 401, Message: "sign in first"})
			return
		}
		if r.Header.Get("Authorization") == "Bearer forbidden" {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(metav1.Status{Code: 403, Message: "not a member"})
			return
		}
		if r.Header.Get("Authorization") == "Bearer huge" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(strings.Repeat("x", MaxResponseBytes+10)))
			return
		}
		q := r.URL.Query()
		filtered := make([]Member, 0, len(members))
		for _, m := range members {
			if uid := q.Get("userId"); uid != "" && m.UserID != uid {
				continue
			}
			if email := q.Get("email"); email != "" && !strings.EqualFold(m.Email, email) {
				continue
			}
			if id := q.Get("rbacIdentity"); id != "" && !strings.EqualFold(m.RBACIdentity, id) {
				continue
			}
			filtered = append(filtered, m)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(WorkspaceDirectory{
			Workspace:    "ws-1",
			Organization: "org-1",
			Cluster:      "team1",
			Members:      filtered,
		})
	}))
	defer srv.Close()

	cfg := &rest.Config{Host: srv.URL + "/clusters/team1", BearerToken: "member-token"}
	client, err := New(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	dir, err := client.Directory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dir.Workspace != "ws-1" || dir.Organization != "org-1" || dir.Cluster != "team1" || len(dir.Members) != 3 {
		t.Fatalf("Directory = %+v", dir)
	}
	if lastAuth != "Bearer member-token" {
		t.Fatalf("Authorization = %q", lastAuth)
	}

	got, err := client.Get(ctx, "user-alice")
	if err != nil || got.Email != "alice@example.com" || got.Role != "admin" {
		t.Fatalf("Get(user-alice) = (%+v, %v)", got, err)
	}
	if _, err := client.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(missing) err = %v, want ErrNotFound", err)
	}

	got, err = client.LookupByEmail(ctx, "BOB@EXAMPLE.COM")
	if err != nil || got.UserID != "user-bob" {
		t.Fatalf("LookupByEmail = (%+v, %v)", got, err)
	}
	if _, err := client.LookupByEmail(ctx, "nobody@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LookupByEmail(nobody) err = %v, want ErrNotFound", err)
	}

	got, err = client.LookupByRBACIdentity(ctx, "RAILGRID:STATIC:1234")
	if err != nil || got.UserID != "static-user-1234" {
		t.Fatalf("LookupByRBACIdentity = (%+v, %v)", got, err)
	}

	for _, id := range []string{"user-bob", "bob@example.com", "railgrid:bob@example.com"} {
		found, err := client.Lookup(ctx, id)
		if err != nil || found.UserID != "user-bob" {
			t.Fatalf("Lookup(%q) = (%+v, %v)", id, found, err)
		}
	}
	if _, err := client.Lookup(ctx, "stranger"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup(stranger) err = %v, want ErrNotFound", err)
	}

	// Only GET requests are ever sent.
	for _, m := range methods {
		if m != http.MethodGet {
			t.Fatalf("non-GET method sent: %s", m)
		}
	}

	// 401 -> ErrUnauthorized
	unauthClient, _ := New(&rest.Config{Host: srv.URL}, "team1")
	if _, err := unauthClient.List(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("401 err = %v, want ErrUnauthorized", err)
	}

	// 403 -> ErrForbidden
	forbidClient, _ := New(&rest.Config{Host: srv.URL, BearerToken: "forbidden"}, "team1")
	if _, err := forbidClient.List(ctx); !errors.Is(err, ErrForbidden) {
		t.Fatalf("403 err = %v, want ErrForbidden", err)
	}

	// Oversized payload rejected
	hugeClient, _ := New(&rest.Config{Host: srv.URL, BearerToken: "huge"}, "team1")
	if _, err := hugeClient.List(ctx); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("huge response err = %v, want size limit error", err)
	}
}
