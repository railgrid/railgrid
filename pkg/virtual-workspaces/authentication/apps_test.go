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

package authentication

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
)

const (
	testCluster      = "1qi2ip8m609hl73p"
	testApp          = "shop-dev"
	testHost         = "shop-dev-1a2b.apps.example.test"
	testCallback     = "https://" + testHost + ":10443" + AppCallbackPath
	testAddonPath    = "root:railgrid:system:addons:infrastructure"
	testAddonCluster = "32t7fd5k6ddpkag0"
)

// fakeKCP answers like kcp would: tokens are people, a ServiceAccount of the
// add-on and one of another workspace; access is a set of people.
type fakeKCP struct {
	mu       sync.Mutex
	access   map[string]bool // user -> may get instances/access
	reviews  []authorizationv1.ResourceAttributes
	hosts    map[string]string // instance -> host
	failHost bool
	// members may get the Instance itself (apps_identity_test.go).
	members map[string]bool
	// identities are the Instances' Railgrid Auth (apps_identity_test.go).
	identities map[string]IdentityApp
}

func (f *fakeKCP) Authenticate(_ context.Context, _ string, token string) (user.Info, error) {
	switch token {
	case "alice-token":
		return &user.DefaultInfo{Name: "railgrid:alice@example.com", Groups: []string{"system:authenticated"}}, nil
	case "bob-token":
		return &user.DefaultInfo{Name: "railgrid:bob@example.com", Groups: []string{"system:authenticated"}}, nil
	case "carol-token":
		return &user.DefaultInfo{Name: "railgrid:carol@example.com", Groups: []string{"system:authenticated"}}, nil
	case "addon-token":
		return &user.DefaultInfo{Name: "system:serviceaccount:default:infrastructure", Extra: map[string][]string{clusterNameExtra: {testAddonCluster}}}, nil
	case "foreign-sa-token":
		return &user.DefaultInfo{Name: "system:serviceaccount:default:infrastructure", Extra: map[string][]string{clusterNameExtra: {testCluster}}}, nil
	}
	return nil, nil
}

func (f *fakeKCP) Allowed(_ context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reviews = append(f.reviews, attrs)
	if attrs.Subresource == "" {
		return cluster == testCluster && f.members[who.GetName()], nil
	}
	return cluster == testCluster && f.access[who.GetName()], nil
}

func (f *fakeKCP) AppIdentity(_ context.Context, cluster, name string) (IdentityApp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failHost {
		return IdentityApp{}, context.DeadlineExceeded
	}
	app, ok := f.identities[name]
	if !ok || cluster != testCluster {
		return IdentityApp{}, ErrNoApp
	}
	return app, nil
}

func (f *fakeKCP) AppHost(_ context.Context, cluster, name string) (string, error) {
	if f.failHost {
		return "", context.DeadlineExceeded
	}
	host, ok := f.hosts[name]
	if !ok || cluster != testCluster {
		return "", ErrNoApp
	}
	return host, nil
}

func (f *fakeKCP) ClusterName(_ context.Context, path string) (string, error) {
	if path != testAddonPath {
		return "", ErrNoApp
	}
	return testAddonCluster, nil
}

type appTest struct {
	t      *testing.T
	kcp    *fakeKCP
	access *AppAccess
	now    time.Time
	router *mux.Router
}

func newAppTest(t *testing.T) *appTest {
	at := &appTest{
		t:   t,
		kcp: &fakeKCP{access: map[string]bool{"railgrid:alice@example.com": true}, hosts: map[string]string{testApp: testHost}},
		now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
	}
	at.access = NewAppAccess(AppAccessOptions{
		KCP: at.kcp, ExternalURL: "https://console.example.test", HandoffIssuer: testAddonPath,
		// What handoff sessions are sealed with.
		IdentityKeys: &staticKeys{keys: testKeySet()},
		Now:          func() time.Time { return at.now },
	})
	at.router = mux.NewRouter()
	at.access.RegisterRoutes(at.router)
	return at
}

func (at *appTest) do(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	WithBearer(at.router).ServeHTTP(w, r)
	return w
}

func signInQuery(mutate func(url.Values)) url.Values {
	q := url.Values{
		"cluster": {testCluster}, "group": {AppGroup}, "resource": {AppResource}, "name": {testApp},
		"redirect_uri": {testCallback}, "state": {"state-123"},
	}
	if mutate != nil {
		mutate(q)
	}
	return q
}

func (at *appTest) grant(token string, q url.Values) *httptest.ResponseRecorder {
	body := map[string]string{}
	for key := range q {
		body[key] = q.Get(key)
	}
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, PathAppGrant, strings.NewReader(string(raw)))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return at.do(r)
}

func (at *appTest) exchange(code, host string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(exchangeRequest{Code: code, Host: host, Cluster: testCluster, Group: AppGroup, Resource: AppResource, Name: testApp})
	return at.do(httptest.NewRequest(http.MethodPost, PathAppExchange, strings.NewReader(string(raw))))
}

// codeFrom is the code a location sends to the callback, which must carry the
// gate's state.
func (at *appTest) codeFrom(location string) string {
	at.t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		at.t.Fatal(err)
	}
	if u.Scheme+"://"+u.Host+u.Path != testCallback || u.Query().Get("state") != "state-123" || u.Query().Get("code") == "" {
		at.t.Fatalf("the browser is sent to %q, want the gate's callback with a code and its state", location)
	}
	return u.Query().Get("code")
}

// A browser with no session is sent to the console's page, which has the
// person's session, with the request as it came; signed in there, the person
// is sent back to the gate with a code the gate can spend once.
func TestNoSessionSignsInThenBack(t *testing.T) {
	at := newAppTest(t)
	q := signInQuery(nil)
	w := at.do(httptest.NewRequest(http.MethodGet, PathAppAuthorize+"?"+q.Encode(), nil))
	if w.Code != http.StatusFound {
		t.Fatalf("authorize = %d, want a redirect", w.Code)
	}
	location, _ := url.Parse(w.Header().Get("Location"))
	if location.Path != PortalAppAccessPath || location.Query().Encode() != q.Encode() {
		t.Fatalf("authorize sends the browser to %s, want the console's page with the request", location)
	}

	// The console's page, before its person signed in: told to sign in.
	if w := at.grant("", q); w.Code != http.StatusUnauthorized {
		t.Fatalf("grant without a bearer = %d, want 401", w.Code)
	}
	if w := at.grant("unknown-token", q); w.Code != http.StatusUnauthorized {
		t.Fatalf("grant with a bearer kcp does not know = %d, want 401", w.Code)
	}

	w = at.grant("alice-token", q)
	if w.Code != http.StatusOK {
		t.Fatalf("grant = %d %s, want 200", w.Code, w.Body)
	}
	var answer struct{ Location string }
	_ = json.Unmarshal(w.Body.Bytes(), &answer)
	code := at.codeFrom(answer.Location)
	if len(at.kcp.reviews) != 1 || at.kcp.reviews[0] != (authorizationv1.ResourceAttributes{Verb: "get", Group: AppGroup, Resource: AppResource, Subresource: "access", Name: testApp}) {
		t.Fatalf("kcp was asked %+v, want get on instances/access of the app", at.kcp.reviews)
	}

	w = at.exchange(code, testHost+":10443")
	if w.Code != http.StatusOK {
		t.Fatalf("exchange = %d, want 200", w.Code)
	}
	var exchanged exchangeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &exchanged)
	if !exchanged.Allowed || exchanged.UserID != "railgrid:alice@example.com" || exchanged.SessionTTLSeconds != int64(sessionTTL/time.Second) {
		t.Fatalf("exchange answered %+v", exchanged)
	}

	// Replayed: the gate signs the browser in again.
	if w := at.exchange(code, testHost+":10443"); w.Code != http.StatusGone {
		t.Fatalf("a replayed code = %d, want 410", w.Code)
	}
}

// A person kcp does not let see the app gets a 403 with who they are, never a
// code and never a redirect to sign in again.
func TestSessionWithoutAccessIsForbidden(t *testing.T) {
	at := newAppTest(t)
	w := at.grant("bob-token", signInQuery(nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("grant for a person without access = %d, want 403", w.Code)
	}
	var answer map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &answer)
	if answer["error"] != "forbidden" || answer["user"] != "railgrid:bob@example.com" || answer["location"] != "" {
		t.Fatalf("grant answered %v", answer)
	}
	if len(at.access.codes) != 0 {
		t.Fatal("a code was minted for a person without access")
	}
}

// A code goes only to the host the Instance serves its app on: a callback on
// any other host, path or scheme is refused, and so is an Instance with no
// app.
func TestReturnURLMustBeTheInstancesHost(t *testing.T) {
	at := newAppTest(t)
	for _, tc := range []struct {
		name   string
		mutate func(url.Values)
		// malformed is refused on sight, before anyone is asked: the
		// others need the Instance read.
		malformed bool
	}{
		{"another host", func(q url.Values) { q.Set("redirect_uri", "https://evil.example.test"+AppCallbackPath) }, false},
		{"a sibling app", func(q url.Values) { q.Set("redirect_uri", "https://other-1a2b.apps.example.test"+AppCallbackPath) }, false},
		{"a lookalike", func(q url.Values) { q.Set("redirect_uri", "https://"+testHost+".evil.test"+AppCallbackPath) }, false},
		{"no such instance", func(q url.Values) { q.Set("name", "missing") }, false},
		{"plain http", func(q url.Values) { q.Set("redirect_uri", "http://"+testHost+AppCallbackPath) }, true},
		{"another path", func(q url.Values) { q.Set("redirect_uri", "https://"+testHost+"/elsewhere") }, true},
		{"a query", func(q url.Values) { q.Set("redirect_uri", testCallback+"?next=https://evil.example.test") }, true},
		{"userinfo", func(q url.Values) { q.Set("redirect_uri", "https://evil@"+testHost+AppCallbackPath) }, true},
		{"another resource", func(q url.Values) { q.Set("resource", "templates") }, true},
		{"a malformed state", func(q url.Values) { q.Set("state", "a b") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := at.grant("alice-token", signInQuery(tc.mutate)); w.Code != http.StatusBadRequest {
				t.Fatalf("grant = %d %s, want 400", w.Code, w.Body)
			}
			if !tc.malformed {
				return
			}
			if w := at.do(httptest.NewRequest(http.MethodGet, PathAppAuthorize+"?"+signInQuery(tc.mutate).Encode(), nil)); w.Code != http.StatusBadRequest {
				t.Fatalf("authorize = %d, want 400", w.Code)
			}
		})
	}
	if len(at.access.codes) != 0 {
		t.Fatal("a code was minted for a refused return URL")
	}
}

// A code is spent once, lives codeTTL, and is good only for the app and host
// it was minted for.
func TestExpiredOrReplayedCodeIsRefused(t *testing.T) {
	at := newAppTest(t)
	mint := func() string {
		w := at.grant("alice-token", signInQuery(nil))
		var answer struct{ Location string }
		_ = json.Unmarshal(w.Body.Bytes(), &answer)
		return at.codeFrom(answer.Location)
	}

	code := mint()
	at.now = at.now.Add(codeTTL + time.Second)
	if w := at.exchange(code, testHost+":10443"); w.Code != http.StatusGone {
		t.Fatalf("an expired code = %d, want 410", w.Code)
	}

	code = mint()
	if w := at.exchange(code, "other-1a2b.apps.example.test:10443"); w.Code != http.StatusGone {
		t.Fatalf("a code exchanged for another host = %d, want 410", w.Code)
	}
	// Refused once, spent: the right host cannot use it after.
	if w := at.exchange(code, testHost+":10443"); w.Code != http.StatusGone {
		t.Fatalf("a code exchanged after a refusal = %d, want 410", w.Code)
	}

	raw, _ := json.Marshal(exchangeRequest{Code: mint(), Host: testHost + ":10443", Cluster: testCluster, Group: AppGroup, Resource: AppResource, Name: "another-app"})
	if w := at.do(httptest.NewRequest(http.MethodPost, PathAppExchange, strings.NewReader(string(raw)))); w.Code != http.StatusGone {
		t.Fatalf("a code exchanged for another app = %d, want 410", w.Code)
	}
}

// The add-on that runs the Instances mints a handoff; the browser opening it
// holds a cookie for that one app, which authorize honours without the
// console's session. The URL is spent once.
func TestHandoffSignsABrowserInToOneApp(t *testing.T) {
	at := newAppTest(t)
	mint := func(token string, body handoffRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, PathAppHandoff, strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer "+token)
		return at.do(r)
	}
	body := handoffRequest{Cluster: testCluster, Name: testApp, URL: "https://" + testHost + ":10443/", User: "system:serviceaccount:default:apps"}

	for token, want := range map[string]int{"": http.StatusUnauthorized, "alice-token": http.StatusForbidden, "foreign-sa-token": http.StatusForbidden} {
		if w := mint(token, body); w.Code != want {
			t.Fatalf("a handoff asked for with %q = %d, want %d", token, w.Code, want)
		}
	}
	if w := mint("addon-token", handoffRequest{Cluster: testCluster, Name: testApp, URL: "https://evil.example.test/"}); w.Code != http.StatusBadRequest {
		t.Fatalf("a handoff to another host = %d, want 400", w.Code)
	}

	w := mint("addon-token", body)
	if w.Code != http.StatusOK {
		t.Fatalf("handoff = %d %s", w.Code, w.Body)
	}
	var minted struct{ URL string }
	_ = json.Unmarshal(w.Body.Bytes(), &minted)
	handoff, _ := url.Parse(minted.URL)
	if handoff.Scheme+"://"+handoff.Host+handoff.Path != "https://console.example.test"+PathAppHandoff {
		t.Fatalf("the handoff URL is %s", minted.URL)
	}

	w = at.do(httptest.NewRequest(http.MethodGet, handoff.RequestURI(), nil))
	if w.Code != http.StatusFound || w.Header().Get("Location") != body.URL {
		t.Fatalf("opening the handoff = %d to %q, want the app", w.Code, w.Header().Get("Location"))
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].Path != RootAppPathPrefix+"/" {
		t.Fatalf("the handoff set %+v", cookies)
	}
	if w := at.do(httptest.NewRequest(http.MethodGet, handoff.RequestURI(), nil)); w.Code != http.StatusGone {
		t.Fatalf("opening the handoff twice = %d, want 410", w.Code)
	}

	// Verify the cookie is accepted at the root authorize path served by
	// WithRootAppPaths, which the access-proxy gate redirects browsers to.
	rootReq := httptest.NewRequest(http.MethodGet, RootAppPathPrefix+"/authorize?"+signInQuery(nil).Encode(), nil)
	rootReq.AddCookie(cookies[0])
	rootRes := httptest.NewRecorder()
	WithRootAppPaths(at.router).ServeHTTP(rootRes, rootReq)
	if rootRes.Code != http.StatusFound || !strings.HasPrefix(rootRes.Header().Get("Location"), testCallback+"?") {
		t.Fatalf("root authorize with handoff cookie = %d to %q, want callback redirect", rootRes.Code, rootRes.Header().Get("Location"))
	}

	authorize := func(q url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, PathAppAuthorize+"?"+q.Encode(), nil)
		r.AddCookie(cookies[0])
		return at.do(r)
	}
	w = authorize(signInQuery(nil))
	code := at.codeFrom(w.Header().Get("Location"))
	if w := at.exchange(code, testHost+":10443"); w.Code != http.StatusOK {
		t.Fatalf("exchanging the handoff's code = %d", w.Code)
	}

	// For another app the cookie is nothing: that one goes to the console.
	at.kcp.hosts["other"] = "other-1a2b.apps.example.test"
	w = authorize(signInQuery(func(q url.Values) {
		q.Set("name", "other")
		q.Set("redirect_uri", "https://other-1a2b.apps.example.test"+AppCallbackPath)
	}))
	if location, _ := url.Parse(w.Header().Get("Location")); location.Path != PortalAppAccessPath {
		t.Fatalf("a handoff for one app signed the browser in to another: %s", w.Header().Get("Location"))
	}
}

func TestAppHost(t *testing.T) {
	for _, tc := range []struct {
		object map[string]any
		want   string
	}{
		{map[string]any{"spec": map[string]any{"values": map[string]any{"expose": map[string]any{"fqdn": testHost}}}}, testHost},
		{map[string]any{"status": map[string]any{"url": "https://" + testHost + ":10443"}}, testHost},
		{map[string]any{}, ""},
	} {
		got, err := appHost(&unstructured.Unstructured{Object: tc.object})
		if got != tc.want || (tc.want == "") != (err == ErrNoApp) {
			t.Errorf("appHost(%v) = %q, %v; want %q", tc.object, got, err, tc.want)
		}
	}
}
