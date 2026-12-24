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

package workloadidentity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/serviceaccount"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// account is the ServiceAccount the reconciler would have made for owner,
// with the UID kcp gave it.
func account(owner *widget, uid types.UID) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
		Namespace: Namespace,
		Name:      Name(testPrefix, owner.Name, owner.UID),
		UID:       uid,
		Labels:    map[string]string{OwnerLabel: testAddon},
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: widgetGV.String(), Kind: "widget", Name: owner.Name, UID: owner.UID,
		}},
	}}
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// newIdentities mints through tokenAPI, a stand-in for the export's virtual
// workspace: the workspace's client reads the ServiceAccount, the token
// request goes over HTTP.
func newIdentities(t *testing.T, ws *workspace, c *clock) *Identities {
	i := NewIdentities(served{workspace: ws, api: newTokenAPI(t, ws)}, testPrefix)
	i.now = c.Now
	ws.expires.Store(&metav1.Time{Time: c.now.Add(TokenTTL)})
	return i
}

// tokenAPI answers serviceaccounts/token the way the export's virtual
// workspace does: it serves a claimed resource as unstructured, so it reads
// JSON only, and a body without apiVersion and kind is refused with the error
// kcp gave on the live stack. Every request it saw is kept.
type tokenAPI struct {
	*httptest.Server
	mu       sync.Mutex
	requests []tokenCall
	failWith func(w http.ResponseWriter) bool
}

type tokenCall struct {
	path, contentType string
	body              []byte
}

func newTokenAPI(t *testing.T, ws *workspace) *tokenAPI {
	api := &tokenAPI{}
	prefix := "/clusters/" + ws.name + "/api/v1/namespaces/" + Namespace + "/serviceaccounts/"
	api.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		api.mu.Lock()
		api.requests = append(api.requests, tokenCall{path: r.URL.Path, contentType: r.Header.Get("Content-Type"), body: body})
		api.mu.Unlock()

		name, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/token")
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, prefix) || !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		api.mu.Lock()
		fail := api.failWith
		api.mu.Unlock()
		if fail != nil && fail(w) {
			return
		}
		var sent authenticationv1.TokenRequest
		if r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(body, &sent) != nil || sent.Kind != "TokenRequest" || sent.APIVersion != "authentication.k8s.io/v1" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"BadRequest","code":400,`+
				`"message":"the object provided is unrecognized (must be of type TokenRequest): Object 'Kind' is missing in '{\"metadata\":{}}'"}`)
			return
		}
		n := ws.minted.Add(1)
		issued := authenticationv1.TokenRequest{
			TypeMeta:   metav1.TypeMeta{APIVersion: "authentication.k8s.io/v1", Kind: "TokenRequest"},
			ObjectMeta: sent.ObjectMeta,
			Spec:       sent.Spec,
			Status:     authenticationv1.TokenRequestStatus{Token: fmt.Sprintf("%s/%d", name, n), ExpirationTimestamp: *ws.expires.Load()},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(issued)
	}))
	t.Cleanup(api.Close)
	return api
}

func (a *tokenAPI) calls() []tokenCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

// served is the workspace as the multicluster manager hands it out: its
// client, and the config and HTTP client scoped to /clusters/<name> on the
// export's virtual workspace.
type served struct {
	*workspace
	api *tokenAPI
}

func (s served) GetCluster(ctx context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if _, err := s.workspace.GetCluster(ctx, name); err != nil {
		return nil, err
	}
	return servedCluster{engaged: engaged{client: s.client}, host: s.api.URL + "/clusters/" + string(name), http: s.api.Client()}, nil
}

type servedCluster struct {
	engaged
	host string
	http *http.Client
}

func (c servedCluster) GetConfig() *rest.Config     { return &rest.Config{Host: c.host} }
func (c servedCluster) GetHTTPClient() *http.Client { return c.http }

// The token request reaches kcp as JSON a virtual workspace can decode:
// apiVersion, kind, and the expiry asked for. controller-runtime's client sent
// a built-in kind as protobuf, which the export's virtual workspace read as
// {"metadata":{}}; a fake client never showed it.
func TestMintSendsJSONTokenRequest(t *testing.T) {
	owner := newWidget("alpha", "uid-1")
	sa := account(owner, "sa-1")
	ws := newWorkspace(testCluster, owner, sa)
	api := newTokenAPI(t, ws)
	i := NewIdentities(served{workspace: ws, api: api}, testPrefix)
	ws.expires.Store(&metav1.Time{Time: time.Now().Add(TokenTTL)})

	token, _, err := i.Mint(t.Context(), testCluster, owner)
	if err != nil {
		t.Fatal(err)
	}
	if want := sa.Name + "/1"; token != want {
		t.Errorf("token %q, want %q", token, want)
	}
	calls := api.calls()
	if len(calls) != 1 {
		t.Fatalf("%d requests, want one", len(calls))
	}
	call := calls[0]
	if want := "/clusters/" + testCluster + "/api/v1/namespaces/" + Namespace + "/serviceaccounts/" + sa.Name + "/token"; call.path != want {
		t.Errorf("POST %s, want %s", call.path, want)
	}
	if call.contentType != "application/json" {
		t.Errorf("Content-Type %q, want application/json", call.contentType)
	}
	var sent map[string]any
	if err := json.Unmarshal(call.body, &sent); err != nil {
		t.Fatalf("body is not JSON: %v: %q", err, call.body)
	}
	if sent["apiVersion"] != "authentication.k8s.io/v1" || sent["kind"] != "TokenRequest" {
		t.Errorf("sent apiVersion %v, kind %v; want authentication.k8s.io/v1 TokenRequest", sent["apiVersion"], sent["kind"])
	}
	spec, _ := sent["spec"].(map[string]any)
	if got, want := spec["expirationSeconds"], float64(TokenTTL/time.Second); got != want {
		t.Errorf("spec.expirationSeconds = %v, want %v (body %s)", got, want, call.body)
	}
	if aud, ok := spec["audiences"]; ok && aud != nil {
		t.Errorf("spec.audiences = %v, want none: kcp's own", aud)
	}
}

// A refusal from kcp is an error, and nothing is cached.
func TestMintRefused(t *testing.T) {
	owner := newWidget("alpha", "uid-1")
	ws := newWorkspace(testCluster, owner, account(owner, "sa-1"))
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"no"}`)
	}))
	t.Cleanup(api.Close)
	i := NewIdentities(served{workspace: ws, api: &tokenAPI{Server: api}}, testPrefix)
	if _, _, err := i.Mint(t.Context(), testCluster, owner); !apierrors.IsForbidden(err) {
		t.Fatalf("Mint = %v, want the Forbidden kcp answered", err)
	}
	if len(i.tokens) != 0 {
		t.Errorf("%d tokens cached after a refusal", len(i.tokens))
	}
}

// A token is minted for the owner's own ServiceAccount, reused while half
// its life is left, and minted afresh after that.
func TestMintCachesUntilHalfLife(t *testing.T) {
	owner := newWidget("alpha", "uid-1")
	ws := newWorkspace(testCluster, owner, account(owner, "sa-1"))
	c := &clock{now: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	i := newIdentities(t, ws, c)

	first, expires, err := i.Mint(t.Context(), testCluster, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !expires.Equal(c.now.Add(TokenTTL)) || ws.minted.Load() != 1 {
		t.Fatalf("minted %d, expiring %s", ws.minted.Load(), expires)
	}

	c.now = c.now.Add(TokenTTL/2 - time.Second)
	if again, _, err := i.Mint(t.Context(), testCluster, owner); err != nil || again != first || ws.minted.Load() != 1 {
		t.Fatalf("within half its life: %q, %v, %d mints; want the cached token", again, err, ws.minted.Load())
	}

	c.now = c.now.Add(2 * time.Second)
	ws.expires.Store(&metav1.Time{Time: c.now.Add(TokenTTL)})
	fresh, _, err := i.Mint(t.Context(), testCluster, owner)
	if err != nil || fresh == first || ws.minted.Load() != 2 {
		t.Fatalf("past half its life: %q, %v, %d mints; want a new token", fresh, err, ws.minted.Load())
	}

	// Expired tokens do not stay in memory.
	c.now = c.now.Add(2 * TokenTTL)
	ws.expires.Store(&metav1.Time{Time: c.now.Add(TokenTTL)})
	if _, _, err := i.Mint(t.Context(), testCluster, owner); err != nil {
		t.Fatal(err)
	}
	if len(i.tokens) != 1 {
		t.Errorf("%d tokens cached, want only the live one", len(i.tokens))
	}
}

func TestMintFallsBackToLiveCachedTokenOnTransientRefreshError(t *testing.T) {
	owner := newWidget("alpha", "uid-1")
	ws := newWorkspace(testCluster, owner, account(owner, "sa-1"))
	c := &clock{now: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	api := newTokenAPI(t, ws)
	i := NewIdentities(served{workspace: ws, api: api}, testPrefix)
	i.now = c.Now
	ws.expires.Store(&metav1.Time{Time: c.now.Add(TokenTTL)})

	first, firstExp, err := i.Mint(t.Context(), testCluster, owner)
	if err != nil {
		t.Fatal(err)
	}

	writeStatus := func(code int, reason, msg string) func(http.ResponseWriter) bool {
		return func(w http.ResponseWriter) bool {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Reason:   metav1.StatusReason(reason),
				Message:  msg,
				Code:     int32(code),
			})
			return true
		}
	}

	// Past half-life, still valid: transient 503 falls back to the cached token.
	c.now = c.now.Add(TokenTTL/2 + time.Second)
	api.mu.Lock()
	api.failWith = writeStatus(http.StatusServiceUnavailable, string(metav1.StatusReasonServiceUnavailable), "kcp busy")
	api.mu.Unlock()

	got, gotExp, err := i.Mint(t.Context(), testCluster, owner)
	if err != nil || got != first || !gotExp.Equal(firstExp) {
		t.Fatalf("transient 503 during refresh: got=(%q, %s, %v), want (%q, %s, nil)", got, gotExp, err, first, firstExp)
	}

	// Past half-life, still valid: 500 InternalError must NOT fall back (matches dispatch.retryableRead).
	api.mu.Lock()
	api.failWith = writeStatus(http.StatusInternalServerError, string(metav1.StatusReasonInternalError), "internal")
	api.mu.Unlock()

	if _, _, err := i.Mint(t.Context(), testCluster, owner); err == nil || !apierrors.IsInternalError(err) {
		t.Fatalf("500 during refresh: err=%v, want InternalError", err)
	}

	// Past half-life, still valid: 403 Forbidden must NOT fall back.
	api.mu.Lock()
	api.failWith = writeStatus(http.StatusForbidden, string(metav1.StatusReasonForbidden), "denied")
	api.mu.Unlock()

	if _, _, err := i.Mint(t.Context(), testCluster, owner); err == nil || !apierrors.IsForbidden(err) {
		t.Fatalf("403 during refresh: err=%v, want Forbidden", err)
	}

	// Past expiry: transient 503 must NOT return an expired token.
	c.now = firstExp.Add(time.Second)
	api.mu.Lock()
	api.failWith = writeStatus(http.StatusServiceUnavailable, string(metav1.StatusReasonServiceUnavailable), "kcp busy")
	api.mu.Unlock()

	if _, _, err := i.Mint(t.Context(), testCluster, owner); err == nil || !apierrors.IsServiceUnavailable(err) {
		t.Fatalf("503 after expiry: err=%v, want ServiceUnavailable", err)
	}
}

type testTimeoutError struct{ timeout bool }

func (e testTimeoutError) Error() string   { return fmt.Sprintf("net err timeout=%v", e.timeout) }
func (e testTimeoutError) Timeout() bool   { return e.timeout }
func (e testTimeoutError) Temporary() bool { return e.timeout }

func TestIsTransientMintError(t *testing.T) {
	if isTransientMintError(&url.Error{Op: "Post", URL: "https://kcp.example", Err: errors.New("x509: certificate signed by unknown authority")}) {
		t.Fatal("non-timeout *url.Error must not be treated as transient")
	}
	if !isTransientMintError(&url.Error{Op: "Post", URL: "https://kcp.example", Err: testTimeoutError{timeout: true}}) {
		t.Fatal("timeout *url.Error must be treated as transient")
	}
	if isTransientMintError(apierrors.NewInternalError(errors.New("boom"))) {
		t.Fatal("InternalError must not be treated as transient")
	}
	if !isTransientMintError(apierrors.NewServiceUnavailable("busy")) {
		t.Fatal("ServiceUnavailable must be treated as transient")
	}
}

func TestMintCoalescesConcurrentRefreshes(t *testing.T) {
	owner := newWidget("alpha", "uid-1")
	ws := newWorkspace(testCluster, owner, account(owner, "sa-1"))
	c := &clock{now: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	api := newTokenAPI(t, ws)
	i := NewIdentities(served{workspace: ws, api: api}, testPrefix)
	i.now = c.Now
	ws.expires.Store(&metav1.Time{Time: c.now.Add(TokenTTL)})

	first, _, err := i.Mint(t.Context(), testCluster, owner)
	if err != nil {
		t.Fatal(err)
	}

	// Move past half-life so the next Mint triggers a refresh, then block CreateToken.
	c.now = c.now.Add(TokenTTL/2 + time.Second)
	ws.expires.Store(&metav1.Time{Time: c.now.Add(TokenTTL)})
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	api.mu.Lock()
	api.failWith = func(http.ResponseWriter) bool {
		entered <- struct{}{}
		<-release
		return false
	}
	api.mu.Unlock()

	type result struct {
		tok string
		err error
	}
	results := make([]result, 8)
	var wg sync.WaitGroup
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// First caller triggers the singleflight refresh; cancel it while in flight.
	wg.Add(1)
	go func() {
		defer wg.Done()
		tok, _, err := i.Mint(cancelCtx, testCluster, owner)
		results[0] = result{tok: tok, err: err}
	}()
	<-entered

	// Seven sibling callers join the in-flight refresh.
	for idx := 1; idx < len(results); idx++ {
		wg.Add(1)
		go func(j int) {
			defer wg.Done()
			tok, _, err := i.Mint(t.Context(), testCluster, owner)
			results[j] = result{tok: tok, err: err}
		}(idx)
	}
	// Give sibling goroutines a moment to wait on DoChan, cancel caller 0, then release kcp.
	time.Sleep(25 * time.Millisecond)
	cancel()
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if !errors.Is(results[0].err, context.Canceled) {
		t.Fatalf("canceled caller err = %v, want context.Canceled", results[0].err)
	}
	if got := ws.minted.Load(); got != 2 {
		t.Fatalf("minted %d total tokens (1 initial + 1 coalesced refresh expected)", got)
	}
	for idx := 1; idx < len(results); idx++ {
		if results[idx].err != nil || results[idx].tok == "" || results[idx].tok == first {
			t.Fatalf("sibling %d got (%q, %v), want fresh non-%q token", idx, results[idx].tok, results[idx].err, first)
		}
	}
}

// A ServiceAccount deleted and created again under the same name has a new
// UID, and never gets its predecessor's token.
func TestMintKeysOnAccountUID(t *testing.T) {
	owner := newWidget("alpha", "uid-1")
	ws := newWorkspace(testCluster, owner, account(owner, "sa-1"))
	i := newIdentities(t, ws, &clock{now: time.Now()})

	first, _, err := i.Mint(t.Context(), testCluster, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.client.Delete(t.Context(), account(owner, "sa-1")); err != nil {
		t.Fatal(err)
	}
	if err := ws.client.Create(t.Context(), account(owner, "sa-2")); err != nil {
		t.Fatal(err)
	}
	second, _, err := i.Mint(t.Context(), testCluster, owner)
	if err != nil || second == first {
		t.Fatalf("Mint after the ServiceAccount was recreated = %q, %v; want a new token", second, err)
	}
}

// No ServiceAccount, or one that belongs to an earlier incarnation of the
// owner, is ErrNotReady: nothing is minted.
func TestMintNotReady(t *testing.T) {
	previous := newWidget("alpha", "uid-1")
	current := newWidget("alpha", "uid-2")
	stolen := account(previous, "sa-1")
	stolen.Name = Name(testPrefix, "alpha", "uid-2")
	ws := newWorkspace(testCluster, current, stolen)
	i := newIdentities(t, ws, &clock{now: time.Now()})

	for name, owner := range map[string]*widget{"none": newWidget("beta", "uid-3"), "not this incarnation's": current} {
		if _, _, err := i.Mint(t.Context(), testCluster, owner); !errors.Is(err, ErrNotReady) {
			t.Errorf("%s: Mint = %v, want ErrNotReady", name, err)
		}
	}
	if ws.minted.Load() != 0 {
		t.Errorf("%d tokens minted", ws.minted.Load())
	}
}

// CanUse asks kcp about the ServiceAccount, as a token of it would be seen
// in that workspace, for the verb use on the named object.
func TestCanUse(t *testing.T) {
	owner := newWidget("alpha", "uid-1")
	sa := account(owner, "sa-1")
	ws := newWorkspace(testCluster, owner, sa)
	ws.allow = func(spec authorizationv1.SubjectAccessReviewSpec) bool {
		return spec.ResourceAttributes.Name == "opus"
	}
	i := newIdentities(t, ws, &clock{now: time.Now()})
	models := schema.GroupResource{Group: "ai.railgrid.ai", Resource: "models"}

	allowed, err := i.CanUse(t.Context(), testCluster, owner, models, "opus")
	if err != nil || !allowed {
		t.Fatalf("CanUse(opus) = %v, %v", allowed, err)
	}
	spec := <-ws.reviews
	if want := serviceaccount.MakeUsername(Namespace, sa.Name); spec.User != want {
		t.Errorf("reviewed %q, want %q", spec.User, want)
	}
	for _, group := range []string{"system:serviceaccounts", "system:serviceaccounts:" + Namespace, "system:authenticated"} {
		if !slices.Contains(spec.Groups, group) {
			t.Errorf("groups %v lack %s", spec.Groups, group)
		}
	}
	if got := spec.Extra[serviceaccount.ClusterNameKey]; len(got) != 1 || got[0] != testCluster {
		t.Errorf("cluster extra = %v, want the workspace's own", got)
	}
	want := authorizationv1.ResourceAttributes{Verb: "use", Group: "ai.railgrid.ai", Resource: "models", Name: "opus"}
	if *spec.ResourceAttributes != want {
		t.Errorf("reviewed %+v, want %+v", *spec.ResourceAttributes, want)
	}

	if allowed, err := i.CanUse(t.Context(), testCluster, owner, models, "haiku"); err != nil || allowed {
		t.Fatalf("CanUse(haiku) = %v, %v; want refused", allowed, err)
	}
	if _, err := i.CanUse(t.Context(), testCluster, newWidget("beta", "uid-2"), models, "opus"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("CanUse without a ServiceAccount = %v, want ErrNotReady", err)
	}
}

var _ client.Object = &widget{}
