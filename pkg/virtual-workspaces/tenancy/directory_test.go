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

package tenancy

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

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/directory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

func asServiceAccount(sa user.Info, at ...string) context.Context {
	ctx := genericapirequest.WithUser(context.Background(), sa)
	path := PathPrefix + "/apis"
	if len(at) > 0 && at[0] != "" {
		path = PathPrefix + "/clusters/" + at[0] + "/apis"
	}
	_, _, ctx = resource.Resolver(PathPrefix)(ctx, framework.NewPathMatch(path, "", nil))
	return ctx
}

func TestWorkspaceDirectoryReadOnlyAndEffectiveMembers(t *testing.T) {
	e := newEnv(t)
	e.user("alice", func(u *tenancyv1alpha1.User) {
		u.Spec.Name = "Alice Admin"
		u.Spec.DefaultCluster = "secret-default-cluster"
		u.Spec.OIDCProviders = []tenancyv1alpha1.OIDCProvider{{
			Name:         "dex",
			ProviderID:   "sub-alice",
			Email:        "alice@example.com",
			AccessToken:  "super-secret-access-token",
			RefreshToken: "super-secret-refresh-token",
		}}
		limit := int32(99)
		u.Spec.Quota = &tenancyv1alpha1.UserQuota{Organizations: &limit}
		u.Status.PersonalOrg = "secret-personal-org"
	})
	e.user("bob", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Bob Builder" })
	e.user("carol", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Carol Outside" })
	e.user("dave", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Dave OrgOnly" })
	e.user("leaving", func(u *tenancyv1alpha1.User) {
		now := metav1.Now()
		u.DeletionTimestamp = &now
	})
	e.org("o1")
	e.org("o2")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("dave", "o1", "", member)
	e.join("leaving", "o1", "w1", member)
	e.join("carol", "o2", "", admin)
	// Seed a workspace token to verify no token secrets leak.
	_, secretBearer, err := e.ops.CreateWorkspaceToken(context.Background(), "o1", "w1", "ci-bot", "CI", "alice")
	if err != nil {
		t.Fatal(err)
	}

	sub := &workspaceDirectory{mgr: e.mgr}
	if methods := sub.ConnectMethods(); len(methods) != 1 || methods[0] != http.MethodGet {
		t.Fatalf("ConnectMethods = %v, want [GET]", methods)
	}

	getDir := func(ctx context.Context, name, rawQuery string) (WorkspaceDirectory, string, error) {
		t.Helper()
		r := &responder{}
		handler, err := sub.Connect(ctx, name, nil, r)
		if err != nil {
			return WorkspaceDirectory{}, "", err
		}
		target := "/"
		if rawQuery != "" {
			target += "?" + rawQuery
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if r.err != nil {
			return WorkspaceDirectory{}, rec.Body.String(), r.err
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
		}
		var out WorkspaceDirectory
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decoding directory response: %v (body=%s)", err, rec.Body.String())
		}
		return out, rec.Body.String(), nil
	}

	// Workspace member bob reads w1 by cluster ID and sees org-admin alice + member bob
	// (NOT dave who is org-only member, NOT carol in o2, NOT deleting user leaving).
	dir, raw, err := getDir(as("bob"), "cluster-w1", "")
	wantCode(t, err, 0)
	if dir.Workspace != "w1" || dir.Organization != "o1" || dir.Cluster != "cluster-w1" {
		t.Fatalf("unexpected header fields: %+v", dir)
	}
	if len(dir.Members) != 2 ||
		dir.Members[0] != (DirectoryMember{UserID: "alice", Email: "alice@example.com", DisplayName: "Alice Admin", Role: admin, RBACIdentity: identityOf("alice")}) ||
		dir.Members[1] != (DirectoryMember{UserID: "bob", Email: "bob@example.com", DisplayName: "Bob Builder", Role: member, RBACIdentity: identityOf("bob")}) {
		t.Fatalf("unexpected members: %+v", dir.Members)
	}
	// Verify zero leakage of OIDC credentials, tokens, quota, or internal User fields.
	for _, forbidden := range []string{"super-secret-access-token", "super-secret-refresh-token", secretBearer, "secret-default-cluster", "secret-personal-org", "oidcProviders", "quota"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("directory response leaked sensitive string %q: %s", forbidden, raw)
		}
	}

	// Org-scoped addressing works too: GET /clusters/o1/.../workspaces/w1/directory.
	orgScoped, _, err := getDir(as("bob", "o1"), "w1", "")
	wantCode(t, err, 0)
	if len(orgScoped.Members) != 2 {
		t.Fatalf("org-scoped members = %+v", orgScoped.Members)
	}

	// Org admin alice reads w2 (no explicit workspace rows) and sees herself as admin.
	w2Dir, _, err := getDir(as("alice"), "cluster-w2", "")
	wantCode(t, err, 0)
	if len(w2Dir.Members) != 1 || w2Dir.Members[0].UserID != "alice" || w2Dir.Members[0].Role != admin {
		t.Fatalf("w2 members = %+v", w2Dir.Members)
	}

	// Explicit workspace role overrides implied org-admin role (matching WorkspaceRole).
	e.join("alice", "o1", "w2", member)
	w2Override, _, err := getDir(as("alice"), "cluster-w2", "")
	wantCode(t, err, 0)
	if len(w2Override.Members) != 1 || w2Override.Members[0].Role != member {
		t.Fatalf("w2 explicit override = %+v, want alice=member", w2Override.Members)
	}

	// Filters: userId, email (case-insensitive), rbacIdentity (case-insensitive).
	byUID, _, err := getDir(as("bob"), "cluster-w1", "userId=alice")
	wantCode(t, err, 0)
	if len(byUID.Members) != 1 || byUID.Members[0].UserID != "alice" {
		t.Fatalf("userId filter = %+v", byUID.Members)
	}
	byEmail, _, err := getDir(as("bob"), "cluster-w1", "email=BOB@EXAMPLE.COM")
	wantCode(t, err, 0)
	if len(byEmail.Members) != 1 || byEmail.Members[0].UserID != "bob" {
		t.Fatalf("email filter = %+v", byEmail.Members)
	}
	byRBAC, _, err := getDir(as("bob"), "cluster-w1", "rbacIdentity=RAILGRID:ALICE@EXAMPLE.COM")
	wantCode(t, err, 0)
	if len(byRBAC.Members) != 1 || byRBAC.Members[0].UserID != "alice" {
		t.Fatalf("rbacIdentity filter = %+v", byRBAC.Members)
	}

	// Invalid query parameters and non-GET requests are refused.
	_, _, err = getDir(as("bob"), "cluster-w1", "unknown=1")
	wantCode(t, err, http.StatusBadRequest)
	_, _, err = getDir(as("bob"), "cluster-w1", "userId=a&userId=b")
	wantCode(t, err, http.StatusBadRequest)

	handler, err := sub.Connect(as("bob"), "cluster-w1", nil, nil)
	wantCode(t, err, 0)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "/", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", method, rec.Code)
		}
	}

	// Weak ETag & conditional If-None-Match (304 Not Modified) behavior.
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("first GET status = %d, want 200", rec1.Code)
	}
	etag := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("ETag = %q, want weak ETag W/\"...\"", etag)
	}
	if rec1.Header().Get("Cache-Control") != "no-store" || rec1.Header().Get("Vary") != "Authorization" {
		t.Fatalf("headers = Cache-Control:%q Vary:%q", rec1.Header().Get("Cache-Control"), rec1.Header().Get("Vary"))
	}
	for name, inm := range map[string]string{
		"exact weak":    etag,
		"strong form":   strings.TrimPrefix(etag, "W/"),
		"list with hit": `"other", ` + etag,
		"wildcard star": "*",
	} {
		rec304 := httptest.NewRecorder()
		req304 := httptest.NewRequest(http.MethodGet, "/", nil)
		req304.Header.Set("If-None-Match", inm)
		handler.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
			t.Errorf("If-None-Match (%s): status=%d bodyLen=%d, want 304 empty", name, rec304.Code, rec304.Body.Len())
		}
		if rec304.Header().Get("ETag") != etag || rec304.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("If-None-Match (%s): missing ETag/Cache-Control headers: %+v", name, rec304.Header())
		}
	}
	recMiss := httptest.NewRecorder()
	reqMiss := httptest.NewRequest(http.MethodGet, "/", nil)
	reqMiss.Header.Set("If-None-Match", `W/"deadbeef"`)
	handler.ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusOK || recMiss.Body.Len() == 0 {
		t.Fatalf("mismatched If-None-Match: status=%d bodyLen=%d, want 200 non-empty", recMiss.Code, recMiss.Body.Len())
	}

	// Changing workspace membership changes the ETag.
	e.join("carol", "o1", "w1", member)
	recChanged := httptest.NewRecorder()
	reqChanged := httptest.NewRequest(http.MethodGet, "/", nil)
	reqChanged.Header.Set("If-None-Match", etag)
	handler.ServeHTTP(recChanged, reqChanged)
	if recChanged.Code != http.StatusOK || recChanged.Header().Get("ETag") == etag {
		t.Fatalf("changed directory: status=%d newETag=%q oldETag=%q", recChanged.Code, recChanged.Header().Get("ETag"), etag)
	}
}

func TestWorkspaceDirectoryCachesUserMetadataSnapshot(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	e.mgr.now = func() time.Time { return now }
	e.mgr.userCacheTTL = 10 * time.Second

	e.user("alice", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Alice" })
	e.user("bob", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Bob" })
	e.org("o1")
	e.workspace("o1", "w1")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "w1", member)

	sub := &workspaceDirectory{mgr: e.mgr}
	h, err := sub.Connect(as("bob"), "cluster-w1", nil, nil)
	wantCode(t, err, 0)
	e.client.ClearActions()

	countUserLists := func() int {
		n := 0
		for _, a := range e.client.Actions() {
			if a.GetVerb() == "list" && a.GetResource().Resource == "users" {
				n++
			}
		}
		return n
	}

	call := func() {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	}

	call()
	call()
	call()
	if got := countUserLists(); got != 1 {
		t.Fatalf("repeated calls within TTL issued %d Users().List calls, want 1", got)
	}

	// Explicit invalidation refreshes immediately.
	e.mgr.invalidateUserIndex()
	call()
	if got := countUserLists(); got != 2 {
		t.Fatalf("after invalidateUserIndex, Users().List count = %d, want 2", got)
	}

	// Advancing past TTL refreshes again.
	now = now.Add(11 * time.Second)
	call()
	if got := countUserLists(); got != 3 {
		t.Fatalf("after TTL expiry, Users().List count = %d, want 3", got)
	}
}

func TestWorkspaceDirectoryWarmCacheResolvesNewUsersAndNegativeCachesOrphans(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	e.mgr.now = func() time.Time { return now }
	e.mgr.userCacheTTL = 10 * time.Second

	e.user("alice", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Alice" })
	e.user("bob", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Bob" })
	e.org("o1")
	e.workspace("o1", "w1")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "w1", member)

	sub := &workspaceDirectory{mgr: e.mgr}
	h, err := sub.Connect(as("bob"), "cluster-w1", nil, nil)
	wantCode(t, err, 0)
	e.client.ClearActions()

	fetch := func() WorkspaceDirectory {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		var out WorkspaceDirectory
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	countActions := func(verb, resource string) int {
		n := 0
		for _, a := range e.client.Actions() {
			if a.GetVerb() == verb && a.GetResource().Resource == resource {
				n++
			}
		}
		return n
	}

	// Warm the snapshot.
	if got := len(fetch().Members); got != 2 {
		t.Fatalf("initial members = %d, want 2", got)
	}
	if got := countActions("list", "users"); got != 1 {
		t.Fatalf("initial Users().List count = %d, want 1", got)
	}

	// Create a brand-new user + membership without InviteEmailAnnotation while cache is warm.
	e.user("carol", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Carol New" })
	e.join("carol", "o1", "w1", member)
	// Also create a genuine orphan membership with no User CR.
	e.join("ghost", "o1", "w1", member)

	got1 := fetch()
	names := make([]string, 0, len(got1.Members))
	for _, m := range got1.Members {
		names = append(names, m.UserID)
	}
	if strings.Join(names, ",") != "alice,bob,carol" {
		t.Fatalf("warm cache members = %v, want [alice bob carol]", names)
	}
	if listCount, getCount := countActions("list", "users"), countActions("get", "users"); listCount != 1 || getCount != 2 {
		t.Fatalf("after miss resolution: list=%d get=%d, want 1/2", listCount, getCount)
	}

	// Repeated read within TTL reuses both the positive overlay (carol) and negative cache (ghost).
	got2 := fetch()
	if len(got2.Members) != 3 {
		t.Fatalf("second warm read members = %d, want 3", len(got2.Members))
	}
	if listCount, getCount := countActions("list", "users"), countActions("get", "users"); listCount != 1 || getCount != 2 {
		t.Fatalf("repeated warm read triggered RPCs: list=%d get=%d, want 1/2", listCount, getCount)
	}
}

func TestWorkspaceDirectorySingleflightAndCancelIsolation(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	e.mgr.now = func() time.Time { return now }
	e.mgr.userCacheTTL = 10 * time.Second

	e.user("alice", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Alice" })
	e.org("o1")
	e.workspace("o1", "w1")
	e.join("alice", "o1", "", admin)

	var lists atomic.Int32
	entered := make(chan struct{})
	var enteredOnce sync.Once
	release := make(chan struct{})
	var releaseOnce sync.Once
	e.client.PrependReactor("list", "users", func(ktesting.Action) (bool, runtime.Object, error) {
		lists.Add(1)
		enteredOnce.Do(func() { close(entered) })
		<-release
		return false, nil, nil
	})

	const callers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, callers)
	cancelCtx, cancel := context.WithCancel(context.Background())
	for i := range callers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := context.Background()
			if idx == 0 {
				ctx = cancelCtx
			}
			_, callErr := e.mgr.cachedUserMetaSnapshot(ctx)
			errCh <- callErr
		}(i)
	}
	<-entered
	cancel()
	time.Sleep(15 * time.Millisecond)
	releaseOnce.Do(func() { close(release) })
	wg.Wait()
	close(errCh)

	var canceled, succeeded int
	for callErr := range errCh {
		switch {
		case callErr == nil:
			succeeded++
		case errors.Is(callErr, context.Canceled):
			canceled++
		default:
			t.Fatalf("unexpected error: %v", callErr)
		}
	}
	if lists.Load() != 1 || succeeded != callers-1 || canceled != 1 {
		t.Fatalf("singleflight: lists=%d succeeded=%d canceled=%d, want 1/%d/1", lists.Load(), succeeded, canceled, callers-1)
	}
}

func TestWorkspaceDirectoryTTLZeroSkipsRedundantOrphanGetAndSingleflightHardening(t *testing.T) {
	// 1. userCacheTTL == 0 skips redundant Users().Get for orphans after a live Users().List.
	e0 := newEnv(t)
	e0.mgr.userCacheTTL = 0
	e0.user("alice", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Alice" })
	e0.org("o1")
	e0.workspace("o1", "w1")
	e0.join("alice", "o1", "", admin)
	e0.join("ghost", "o1", "w1", member)
	sub0 := &workspaceDirectory{mgr: e0.mgr}
	h0, err := sub0.Connect(as("alice"), "cluster-w1", nil, nil)
	wantCode(t, err, 0)
	e0.client.ClearActions()

	rec := httptest.NewRecorder()
	h0.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var lists, gets int
	for _, a := range e0.client.Actions() {
		if a.GetResource().Resource == "users" {
			switch a.GetVerb() {
			case "list":
				lists++
			case "get":
				gets++
			}
		}
	}
	if lists != 1 || gets != 0 {
		t.Fatalf("TTL=0 orphan read: list=%d get=%d, want 1/0", lists, gets)
	}

	// 2. Concurrent misses for the same new user coalesce into a single Users().Get.
	snap := newUserMetaSnapshot(&tenancyv1alpha1.UserList{}, time.Now().Add(time.Minute), true)
	var missGets atomic.Int32
	missEntered := make(chan struct{})
	var missOnce sync.Once
	missRelease := make(chan struct{})
	var wg sync.WaitGroup
	const missCallers = 6
	for range missCallers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			meta, active, callErr := snap.resolveCachedUser(context.Background(), func(context.Context, string) (*tenancyv1alpha1.User, error) {
				missGets.Add(1)
				missOnce.Do(func() { close(missEntered) })
				<-missRelease
				return &tenancyv1alpha1.User{Spec: tenancyv1alpha1.UserSpec{Name: "Carol"}}, nil
			}, "carol")
			if callErr != nil || !active || meta.DisplayName != "Carol" {
				t.Errorf("resolveCachedUser = (%+v, %v, %v)", meta, active, callErr)
			}
		}()
	}
	<-missEntered
	time.Sleep(15 * time.Millisecond)
	close(missRelease)
	wg.Wait()
	if got := missGets.Load(); got != 1 {
		t.Fatalf("concurrent miss gets = %d, want 1", got)
	}

	// 3. invalidateUserIndex() during an in-flight Users().List starts a new generation flight.
	// Use a thin client wrapper instead of PrependReactor because client-go's
	// fake.Fake holds a mutex across reactor callbacks.
	e := newEnv(t)
	e.mgr.userCacheTTL = 10 * time.Second

	var flight atomic.Int32
	firstEntered := make(chan struct{})
	firstRelease := make(chan struct{})
	e.mgr.client = interceptListUsersClient{
		TenantsV1alpha1Interface: e.client.TenantsV1alpha1(),
		list: func(context.Context, metav1.ListOptions) (*tenancyv1alpha1.UserList, error) {
			n := flight.Add(1)
			if n == 1 {
				close(firstEntered)
				<-firstRelease
				return &tenancyv1alpha1.UserList{
					Items: []tenancyv1alpha1.User{
						{ObjectMeta: metav1.ObjectMeta{Name: "alice"}, Spec: tenancyv1alpha1.UserSpec{Name: "Alice"}},
					},
				}, nil
			}
			return &tenancyv1alpha1.UserList{
				Items: []tenancyv1alpha1.User{
					{ObjectMeta: metav1.ObjectMeta{Name: "alice"}, Spec: tenancyv1alpha1.UserSpec{Name: "Alice"}},
					{ObjectMeta: metav1.ObjectMeta{Name: "bob"}, Spec: tenancyv1alpha1.UserSpec{Name: "Bob"}},
				},
			}, nil
		},
	}

	done1 := make(chan error, 1)
	go func() {
		_, callErr := e.mgr.cachedUserMetaSnapshot(context.Background())
		done1 <- callErr
	}()
	<-firstEntered
	e.mgr.invalidateUserIndex()

	snap2, err2 := e.mgr.cachedUserMetaSnapshot(context.Background())
	close(firstRelease)
	if err1 := <-done1; err1 != nil {
		t.Fatalf("first flight err = %v", err1)
	}
	if err2 != nil {
		t.Fatalf("second flight err = %v", err2)
	}
	if flight.Load() != 2 {
		t.Fatalf("expected post-invalidation caller to trigger 2nd Users().List, got %d", flight.Load())
	}
	if _, ok := snap2.active["bob"]; !ok {
		t.Fatalf("expected fresh generation snapshot to contain bob, got %+v", snap2.active)
	}
}

type interceptListUsersClient struct {
	tenancyclient.TenantsV1alpha1Interface
	list func(context.Context, metav1.ListOptions) (*tenancyv1alpha1.UserList, error)
}

func (c interceptListUsersClient) Users() tenancyclient.UserInterface {
	return interceptUsersInterface{UserInterface: c.TenantsV1alpha1Interface.Users(), list: c.list}
}

type interceptUsersInterface struct {
	tenancyclient.UserInterface
	list func(context.Context, metav1.ListOptions) (*tenancyv1alpha1.UserList, error)
}

func (u interceptUsersInterface) List(ctx context.Context, opts metav1.ListOptions) (*tenancyv1alpha1.UserList, error) {
	return u.list(ctx, opts)
}

func TestWorkspaceDirectoryStrictScopingAndRBAC(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"alice", "bob", "carol"} {
		e.user(u)
	}
	e.org("o1")
	e.org("o2")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.workspace("o1", "addon-abc")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("carol", "o2", "", admin)

	sub := &workspaceDirectory{mgr: e.mgr}

	// Unauthenticated / anonymous / no-User callers get 401.
	for name, ctx := range map[string]context.Context{
		"no user":    context.Background(),
		"anonymous":  genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: user.Anonymous}),
		"no account": as("stranger"),
	} {
		_, err := sub.Connect(ctx, "cluster-w1", nil, nil)
		t.Run(name, func(t *testing.T) { wantCode(t, err, http.StatusUnauthorized) })
	}

	// Invalid scopes / cluster IDs get 400.
	_, err := sub.Connect(as("bob", "o1:w1"), "w1", nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = sub.Connect(as("bob"), "root:org:ws", nil, nil)
	wantCode(t, err, http.StatusBadRequest)

	// Non-members & cross-workspace human requests get 403 (never 404 on unknown cluster IDs).
	_, err = sub.Connect(as("bob"), "cluster-w2", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("bob", "o1"), "w2", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("carol"), "cluster-w1", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("carol", "o1"), "w1", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("carol"), "nonexistentcluster", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	// Org admin on org-scoped missing workspace gets 404.
	_, err = sub.Connect(as("alice", "o1"), "missing", nil, nil)
	wantCode(t, err, http.StatusNotFound)

	// ServiceAccount callers: strictly authorized per workspace via AuthorizeWorkspaceDirectory.
	boundAddonSA := &user.DefaultInfo{
		Name:  "system:serviceaccount:default:agents",
		Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"agentscluster"}},
	}
	unboundAddonSA := &user.DefaultInfo{
		Name:  "system:serviceaccount:default:other",
		Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"othercluster"}},
	}
	wsLocalSA := &user.DefaultInfo{
		Name:  "system:serviceaccount:default:ci-token",
		Extra: map[string][]string{"authentication.kcp.io/cluster-name": {"cluster-w1"}},
	}

	e.ops.directoryAuth = func(_ context.Context, orgUUID, wsUUID, clusterName string, caller user.Info) (bool, error) {
		if orgUUID == "o1" && wsUUID == "w1" && clusterName == "cluster-w1" {
			return caller.GetName() == boundAddonSA.Name || caller.GetName() == wsLocalSA.Name, nil
		}
		return false, nil
	}

	// Bound add-on and workspace-local SA succeed for w1.
	for _, sa := range []user.Info{boundAddonSA, wsLocalSA} {
		h, err := sub.Connect(asServiceAccount(sa), "cluster-w1", nil, nil)
		wantCode(t, err, 0)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s on w1: status = %d", sa.GetName(), rec.Code)
		}
	}

	// Bound add-on for w1 is DENIED on w2; unbound add-on is DENIED on w1; addon workspace is DENIED.
	_, err = sub.Connect(asServiceAccount(boundAddonSA), "cluster-w2", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(asServiceAccount(wsLocalSA), "cluster-w2", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(asServiceAccount(unboundAddonSA), "cluster-w1", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(asServiceAccount(boundAddonSA), "cluster-addon-abc", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(asServiceAccount(boundAddonSA, "o1"), "missing", nil, nil)
	wantCode(t, err, http.StatusForbidden)

	// Authorizer error fails closed with 503 and does not leak internal details.
	e.ops.directoryAuth = func(context.Context, string, string, string, user.Info) (bool, error) {
		return false, errors.New("internal kcp dial 10.0.0.9 failed")
	}
	_, err = sub.Connect(asServiceAccount(boundAddonSA), "cluster-w1", nil, nil)
	wantCode(t, err, http.StatusServiceUnavailable)
	if strings.Contains(err.Error(), "10.0.0.9") {
		t.Fatalf("503 error leaked internal details: %v", err)
	}
}

// End-to-end integration test: pkg/addons/sdk/directory.Client talking directly
// to tenancy's workspaceDirectory handler over HTTP.
func TestDirectorySDKClientWithTenancyHandler(t *testing.T) {
	e := newEnv(t)
	e.user("alice", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Alice" })
	e.user("bob", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Bob" })
	e.org("o1")
	e.workspace("o1", "w1")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "w1", member)

	sub := &workspaceDirectory{mgr: e.mgr}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		_, _, ctx = resource.Resolver(PathPrefix)(ctx, framework.NewPathMatch(r.URL.Path, "", nil))
		switch r.Header.Get("Authorization") {
		case "Bearer bob":
			ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: identityOf("bob")})
		case "Bearer stranger":
			ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: identityOf("stranger")})
		}
		// Extract workspaces/<name>/directory segment.
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 2 || parts[len(parts)-1] != DirectorySubresource {
			http.NotFound(w, r)
			return
		}
		name := parts[len(parts)-2]
		handler, err := sub.Connect(ctx, name, nil, nil)
		if err != nil {
			status := metav1.Status{Code: http.StatusInternalServerError, Message: err.Error()}
			if se, ok := err.(interface{ Status() metav1.Status }); ok {
				status = se.Status()
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(int(status.Code))
			_ = json.NewEncoder(w).Encode(status)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	client, err := directory.New(&rest.Config{Host: srv.URL + "/clusters/cluster-w1", BearerToken: "bob"}, "")
	if err != nil {
		t.Fatal(err)
	}
	members, err := client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members[0].UserID != "alice" || members[1].UserID != "bob" {
		t.Fatalf("List = %+v", members)
	}
	alice, err := client.LookupByEmail(context.Background(), "alice@example.com")
	if err != nil || alice.DisplayName != "Alice" || alice.Role != admin {
		t.Fatalf("LookupByEmail = (%+v, %v)", alice, err)
	}
	if _, err := client.Get(context.Background(), "nobody"); !errors.Is(err, directory.ErrNotFound) {
		t.Fatalf("Get(nobody) err = %v, want ErrNotFound", err)
	}

	// Verify callerWithWorkspaceRole attaches canonical extras cleanly.
	req, err := resource.Begin(as("bob", "o1:w1"), e.client.TenantsV1alpha1())
	if err != nil {
		t.Fatal(err)
	}
	enriched := callerWithWorkspaceRole(req, "o1", "w1")
	id := virtualworkspace.CallerIdentityFrom(enriched)
	if id.UserID != "bob" || id.Email != "bob@example.com" || id.DisplayName != "Bob" || id.WorkspaceRole != member {
		t.Fatalf("callerWithWorkspaceRole = %+v", id)
	}

	// Unauthenticated client gets ErrUnauthorized.
	anonClient, _ := directory.New(&rest.Config{Host: srv.URL}, "cluster-w1")
	if _, err := anonClient.List(context.Background()); !errors.Is(err, directory.ErrUnauthorized) {
		t.Fatalf("anon err = %v, want ErrUnauthorized", err)
	}
}

func TestWorkspaceDirectorySkipsOrphansAndRejectsAddonOrUnreadyWorkspaces(t *testing.T) {
	e := newEnv(t)
	e.user("alice", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Alice" })
	e.org("o1")
	e.workspace("o1", "w1")
	e.workspace("o1", "addon-dev")
	e.workspace("o1", "w-prov", func(ws *tenancyv1alpha1.Workspace) {
		ws.Status = tenancyv1alpha1.WorkspaceStatus{Phase: tenancyv1alpha1.WorkspacePhaseProvisioning}
	})
	e.join("alice", "o1", "", admin)
	// Orphan membership whose User CR no longer exists (and has no InviteEmailAnnotation).
	e.join("ghost-deleted-user", "o1", "w1", member)
	// Pending email invitation without a User CR yet (MUST still appear).
	inviteUser := tenancyv1alpha1.InvitedUserName("invitee@example.com")
	if _, err := e.client.TenantsV1alpha1().Memberships().Create(context.Background(), &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:        tenancyv1alpha1.MembershipName("o1", "w1", inviteUser),
			Labels:      tenancyv1alpha1.MembershipLabels("o1", "w1", inviteUser),
			Annotations: map[string]string{tenancyv1alpha1.InviteEmailAnnotation: "invitee@example.com"},
		},
		Spec: tenancyv1alpha1.MembershipSpec{
			User:         inviteUser,
			Organization: "o1",
			Workspace:    "w1",
			Scope:        tenancyv1alpha1.MembershipScopeWorkspace,
			Role:         member,
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	sub := &workspaceDirectory{mgr: e.mgr}

	// Orphan ghost membership is omitted; real member + pending invitation remain.
	h, err := sub.Connect(as("alice"), "cluster-w1", nil, nil)
	wantCode(t, err, 0)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	var out WorkspaceDirectory
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.Body.String(), `"invited"`) {
		t.Fatalf("directory response leaked internal invited field: %s", rec.Body.String())
	}
	if len(out.Members) != 2 {
		t.Fatalf("expected 2 members (alice + pending invitee, no ghost), got %+v", out.Members)
	}
	for _, m := range out.Members {
		if m.UserID == "ghost-deleted-user" {
			t.Fatalf("orphan membership leaked as ghost entry: %+v", m)
		}
	}

	// Human member (org admin) rejected consistently on add-on and non-Ready workspaces.
	_, err = sub.Connect(as("alice", "o1"), "addon-dev", nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = sub.Connect(as("alice"), "cluster-addon-dev", nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = sub.Connect(as("alice", "o1"), "w-prov", nil, nil)
	wantCode(t, err, http.StatusConflict)

	// Non-member still receives 403 Forbidden (cannot probe add-on or provisioning state).
	e.user("outsider")
	_, err = sub.Connect(as("outsider", "o1"), "addon-dev", nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = sub.Connect(as("outsider", "o1"), "w-prov", nil, nil)
	wantCode(t, err, http.StatusForbidden)
}

func TestWorkspaceByClusterCachesPositiveAndNegativeLookups(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	e.mgr.now = func() time.Time { return now }
	e.mgr.clusterCacheTTL = 10 * time.Second

	e.user("alice")
	e.org("o1")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.join("alice", "o1", "", admin)

	sub := &workspaceDirectory{mgr: e.mgr}
	e.client.ClearActions()

	countWorkspaceLists := func() int {
		n := 0
		for _, a := range e.client.Actions() {
			if a.GetVerb() == "list" && a.GetResource().Resource == "workspaces" {
				n++
			}
		}
		return n
	}

	// First lookup lists workspaces once and populates the snapshot.
	if _, err := sub.Connect(as("alice"), "cluster-w1", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := countWorkspaceLists(); got != 1 {
		t.Fatalf("after first lookup, Workspaces().List count = %d, want 1", got)
	}

	// Subsequent lookups for another valid cluster AND distinct bogus cluster IDs hit cache (0 new lists).
	if _, err := sub.Connect(as("alice"), "cluster-w2", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, bogus := range []string{"bogus-1", "bogus-2", "bogus-3", "bogus-4", "bogus-5"} {
		_, err := sub.Connect(as("alice"), bogus, nil, nil)
		wantCode(t, err, http.StatusForbidden)
	}
	if got := countWorkspaceLists(); got != 1 {
		t.Fatalf("after cached valid + bogus cluster spray, Workspaces().List count = %d, want 1", got)
	}

	// Add a new workspace and advance clock past TTL: snapshot refreshes and sees cluster-w3.
	e.workspace("o1", "w3")
	now = now.Add(11 * time.Second)
	if _, err := sub.Connect(as("alice"), "cluster-w3", nil, nil); err != nil {
		t.Fatalf("post-TTL lookup of cluster-w3 failed: %v", err)
	}
	if got := countWorkspaceLists(); got != 2 {
		t.Fatalf("after TTL refresh, Workspaces().List count = %d, want 2", got)
	}
}
