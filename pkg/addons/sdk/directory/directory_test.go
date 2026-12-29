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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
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

func TestCacheDeduplicatesRevalidatesAndEvictsOnAuthError(t *testing.T) {
	var hits atomic.Int32
	var etag atomic.Value
	etag.Store(`W/"v1"`)
	var status atomic.Int32
	status.Store(http.StatusOK)
	var membersMu sync.Mutex
	currentMembers := []Member{
		{UserID: "user-alice", Email: "alice@example.com", DisplayName: "Alice", Role: "admin", RBACIdentity: "railgrid:alice@example.com"},
		{UserID: "user-bob", Email: "bob@example.com", DisplayName: "Bob", Role: "member", RBACIdentity: "railgrid:bob@example.com"},
	}
	var lastINM atomic.Value
	lastINM.Store("")
	gate := make(chan struct{})
	var gateOnce sync.Once
	var blockFirst atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		inm := r.Header.Get("If-None-Match")
		lastINM.Store(inm)
		if blockFirst.Load() && n == 1 {
			<-gate
		}
		if code := int(status.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(metav1.Status{Code: int32(code), Message: "denied"})
			return
		}
		curETag := etag.Load().(string)
		if inm != "" && inm == curETag {
			w.Header().Set("ETag", curETag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		membersMu.Lock()
		snap := append([]Member(nil), currentMembers...)
		membersMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", curETag)
		_ = json.NewEncoder(w).Encode(WorkspaceDirectory{Cluster: "team1", Members: snap})
	}))
	defer srv.Close()

	// Reject apiexport shard URLs in NewCache.
	if _, err := NewCache(&rest.Config{Host: srv.URL + "/services/apiexport/root:x/foo/clusters/team1"}); err == nil {
		t.Fatal("expected NewCache to reject apiexport shard URL")
	}

	var nowMu sync.Mutex
	now := time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
	cache, err := NewCache(
		&rest.Config{Host: srv.URL, BearerToken: "addon-tok"},
		WithCacheTTL(15*time.Second),
		WithClock(func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	client, err := cache.ForCluster("team1")
	if err != nil {
		t.Fatal(err)
	}

	// Singleflight coalescing: 20 concurrent calls -> 1 HTTP request; cancelling one waiter does not cancel peers.
	blockFirst.Store(true)
	var wg sync.WaitGroup
	errCh := make(chan error, 20)
	cancelCtx, cancel := context.WithCancel(context.Background())
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := context.Background()
			if idx == 0 {
				ctx = cancelCtx
			}
			_, callErr := client.List(ctx)
			errCh <- callErr
		}(i)
	}
	time.Sleep(25 * time.Millisecond)
	cancel()
	time.Sleep(15 * time.Millisecond)
	gateOnce.Do(func() { close(gate) })
	wg.Wait()
	close(errCh)
	blockFirst.Store(false)

	var canceled, succeeded int
	for callErr := range errCh {
		if callErr == nil {
			succeeded++
		} else if errors.Is(callErr, context.Canceled) {
			canceled++
		} else {
			t.Fatalf("unexpected concurrent error: %v", callErr)
		}
	}
	if succeeded != 19 || canceled != 1 || hits.Load() != 1 {
		t.Fatalf("singleflight: succeeded=%d canceled=%d hits=%d, want 19/1/1", succeeded, canceled, hits.Load())
	}

	// Cached Get, Lookup*, and Index* all hit the snapshot (0 additional HTTP requests).
	ctx := context.Background()
	if m, err := client.Get(ctx, "user-alice"); err != nil || m.DisplayName != "Alice" {
		t.Fatalf("Get = (%+v, %v)", m, err)
	}
	if m, err := client.LookupByEmail(ctx, "bob@example.com"); err != nil || m.UserID != "user-bob" {
		t.Fatalf("LookupByEmail = (%+v, %v)", m, err)
	}
	if m, err := client.LookupByRBACIdentity(ctx, "RAILGRID:ALICE@EXAMPLE.COM"); err != nil || m.UserID != "user-alice" {
		t.Fatalf("LookupByRBACIdentity = (%+v, %v)", m, err)
	}
	byRBAC, err := client.IndexByRBACIdentity(ctx)
	if err != nil || len(byRBAC) != 2 || byRBAC["railgrid:bob@example.com"].DisplayName != "Bob" {
		t.Fatalf("IndexByRBACIdentity = (%+v, %v)", byRBAC, err)
	}
	byUID, err := client.IndexByUserID(ctx)
	if err != nil || len(byUID) != 2 || byUID["user-alice"].Role != "admin" {
		t.Fatalf("IndexByUserID = (%+v, %v)", byUID, err)
	}
	// Mutating returned slice/map never corrupts cached entry.
	byRBAC["railgrid:alice@example.com"] = Member{UserID: "mutated"}
	if got, err := client.Get(ctx, "user-alice"); err != nil || got.UserID != "user-alice" {
		t.Fatalf("cache mutated: %+v %v", got, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 total hit while cache warm, got %d", hits.Load())
	}

	// Advance past TTL: sends If-None-Match and handles 304 Not Modified.
	nowMu.Lock()
	now = now.Add(16 * time.Second)
	nowMu.Unlock()
	if list, err := client.List(ctx); err != nil || len(list) != 2 {
		t.Fatalf("304 refresh List = (%+v, %v)", list, err)
	}
	if hits.Load() != 2 || lastINM.Load().(string) != `W/"v1"` {
		t.Fatalf("304 refresh hits=%d lastINM=%q", hits.Load(), lastINM.Load().(string))
	}

	// Advance past TTL again with new ETag and updated member list -> 200 OK.
	membersMu.Lock()
	currentMembers = append(currentMembers, Member{UserID: "user-carol", Email: "carol@example.com", DisplayName: "Carol", Role: "member", RBACIdentity: "railgrid:carol@example.com"})
	membersMu.Unlock()
	etag.Store(`W/"v2"`)
	nowMu.Lock()
	now = now.Add(16 * time.Second)
	nowMu.Unlock()
	if list, err := client.List(ctx); err != nil || len(list) != 3 {
		t.Fatalf("200 refresh List = (%+v, %v)", list, err)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected 3 hits after 200 refresh, got %d", hits.Load())
	}

	// 403 evicts cached entry so subsequent calls cannot read stale members.
	status.Store(http.StatusForbidden)
	nowMu.Lock()
	now = now.Add(16 * time.Second)
	nowMu.Unlock()
	if _, err := client.List(ctx); !errors.Is(err, ErrForbidden) {
		t.Fatalf("403 err = %v, want ErrForbidden", err)
	}
	if cache.peek("team1") != nil {
		t.Fatal("expected 403 to evict cached directory entry")
	}
}

func TestResolveCallerBehavior(t *testing.T) {
	var hits atomic.Int32
	var failMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if failMode.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(WorkspaceDirectory{
			Cluster: "team1",
			Members: []Member{
				{UserID: "user-alice", Email: "alice@example.com", DisplayName: "Alice Example", Role: "admin", RBACIdentity: "railgrid:alice@example.com"},
			},
		})
	}))
	defer srv.Close()

	cache, err := NewCache(&rest.Config{Host: srv.URL, BearerToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	client, err := cache.ForCluster("team1")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// ServiceAccount short-circuits without hitting directory.
	sa := &user.DefaultInfo{Name: "system:serviceaccount:default:bot"}
	id, err := client.ResolveCaller(ctx, sa)
	if err != nil || !id.IsServiceAccount || hits.Load() != 0 {
		t.Fatalf("SA ResolveCaller = (%+v, %v) hits=%d", id, err, hits.Load())
	}

	// Complete canonical extras short-circuit without hitting directory.
	full := &user.DefaultInfo{
		Name: "railgrid:alice@example.com",
		Extra: map[string][]string{
			virtualworkspace.ExtraUserID:        {"user-alice"},
			virtualworkspace.ExtraDisplayName:   {"Alice Extra"},
			virtualworkspace.ExtraWorkspaceRole: {"admin"},
		},
	}
	id, err = client.ResolveCaller(ctx, full)
	if err != nil || id.DisplayName != "Alice Extra" || hits.Load() != 0 {
		t.Fatalf("full ResolveCaller = (%+v, %v) hits=%d", id, err, hits.Load())
	}

	// kcp-forwarded OIDC caller (no custom railgrid.ai/* extras) is enriched from cache.
	forwarded := &user.DefaultInfo{Name: "railgrid:alice@example.com"}
	id, err = client.ResolveCaller(ctx, forwarded)
	if err != nil || id.UserID != "user-alice" || id.DisplayName != "Alice Example" || id.Email != "alice@example.com" || id.WorkspaceRole != "admin" {
		t.Fatalf("forwarded ResolveCaller = (%+v, %v)", id, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 directory fetch, got %d", hits.Load())
	}

	// Unknown user degrades cleanly with nil error.
	unknown := &user.DefaultInfo{Name: "railgrid:ghost@example.com"}
	id, err = client.ResolveCaller(ctx, unknown)
	if err != nil || id.Email != "ghost@example.com" || id.DisplayName != "" {
		t.Fatalf("unknown ResolveCaller = (%+v, %v)", id, err)
	}

	// Directory failure returns fallback CallerIdentity alongside the error.
	freshCache, err := NewCache(&rest.Config{Host: srv.URL, BearerToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	freshClient, _ := freshCache.ForCluster("team1")
	failMode.Store(true)
	id, err = freshClient.ResolveCaller(ctx, forwarded)
	if err == nil || id.Email != "alice@example.com" {
		t.Fatalf("failed ResolveCaller = (%+v, %v), want fallback email + error", id, err)
	}
}
