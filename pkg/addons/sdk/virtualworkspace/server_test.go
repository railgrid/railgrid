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

package virtualworkspace

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace/vwtest"
)

const (
	testCluster = "11tcw27t4rdtnacy"
	testGroup   = "things.railgrid.ai"
	kcpToken    = "kcp-itself"
)

// kcp is the certificates the test server knows kcp by.
var kcp = sync.OnceValue(func() *vwtest.Certificates {
	dir, err := os.MkdirTemp("", "vwtest")
	if err != nil {
		panic(err)
	}
	certs, err := vwtest.Generate(dir)
	if err != nil {
		panic(err)
	}
	return certs
})

// fakeReviews: a token is the name of who holds it ("nobody" is unknown) and
// alice may do everything in testGroup. kcpToken is no token: do makes such a
// request one kcp forwarded, over its client certificate.
type fakeReviews struct {
	mu    sync.Mutex
	asked []authorizationv1.ResourceAttributes
}

func (f *fakeReviews) TokenReview(_ context.Context, cluster string, review *authenticationv1.TokenReview) error {
	switch token := review.Spec.Token; {
	case cluster != testCluster || token == "nobody":
	default:
		review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, User: authenticationv1.UserInfo{Username: token, Groups: []string{"system:authenticated"}}}
	}
	return nil
}

func (f *fakeReviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	f.mu.Lock()
	f.asked = append(f.asked, *review.Spec.ResourceAttributes)
	f.mu.Unlock()
	review.Status.Allowed = review.Spec.User == "alice" && (review.Spec.ResourceAttributes.Group == testGroup || review.Spec.ResourceAttributes.Group == "more.railgrid.ai")
	return nil
}

// seen is what the handler of the test server was handed.
type seen struct {
	Request Request `json:"request"`
	Caller  string  `json:"caller"`
	Bearer  string  `json:"bearer"`
	Header  string  `json:"header"`
}

func testServer(t *testing.T) (http.Handler, *fakeReviews) {
	t.Helper()
	reviews := &fakeReviews{}
	answer := func(w http.ResponseWriter, r *http.Request) {
		req, _ := RequestFrom(r.Context())
		out := seen{Request: req, Bearer: BearerFrom(r.Context()), Header: r.Header.Get("Authorization")}
		if caller, ok := CallerFrom(r.Context()); ok {
			out.Caller = caller.GetName()
		}
		_ = json.NewEncoder(w).Encode(out)
	}
	server, err := New(Options{
		Name:         "things",
		ClientCAFile: kcp().CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			Workspaces("things", http.HandlerFunc(answer), WorkspacesOptions{
				Group: testGroup, Resources: []string{"mcp"}, Endpoints: []string{"notes"},
				UI: fstest.MapFS{"main.js": {Data: []byte("bundle")}},
				UIHandlers: map[string]http.Handler{
					"hello": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = w.Write([]byte("hello " + r.URL.Query().Get("who")))
					}),
				},
				Reviewer: NewReviewer(reviews),
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return server.Handler(), reviews
}

func do(t *testing.T, h http.Handler, method, path, token string, header map[string]string) (int, seen) {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	switch token {
	case "":
	case kcpToken:
		kcp().Vouch(r)
	default:
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	var out seen
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestAVerbIsAuthenticatedAuthorizedAndParsed(t *testing.T) {
	h, reviews := testServer(t)
	path := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/widgets/w1/poke/a/b"
	code, got := do(t, h, http.MethodPost, path, "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("alice: %d", code)
	}
	want := Request{Cluster: testCluster, Group: testGroup, Version: "v1alpha1", Resource: "widgets", Name: "w1", Verb: "poke", Tail: "a/b", KubeVerb: "create"}
	if got.Request != want || got.Caller != "alice" {
		t.Fatalf("handed %+v as %q, want %+v as alice", got.Request, got.Caller, want)
	}
	if got.Header != "" || got.Bearer != "alice" {
		t.Fatalf("Authorization reached the handler as %q (context %q); want only in the context", got.Header, got.Bearer)
	}
	reviews.mu.Lock()
	asked := append([]authorizationv1.ResourceAttributes(nil), reviews.asked...)
	reviews.mu.Unlock()
	sawPoke, sawGet := false, false
	for _, a := range asked {
		if a.Subresource == "poke" && a.Verb == "create" {
			sawPoke = true
		}
		if a.Subresource == "" && a.Verb == "get" {
			sawGet = true
		}
	}
	if len(asked) != 2 || !sawPoke || !sawGet {
		t.Fatalf("asked kcp %+v, want create on widgets/poke and get on widgets", asked)
	}

	if code, _ := do(t, h, http.MethodPost, path, "bob", nil); code != http.StatusForbidden {
		t.Fatalf("bob: %d, want 403", code)
	}
	if code, _ := do(t, h, http.MethodPost, path, "", nil); code != http.StatusUnauthorized {
		t.Fatalf("no bearer: %d, want 401", code)
	}
	if code, _ := do(t, h, http.MethodPost, path, "nobody", nil); code != http.StatusUnauthorized {
		t.Fatalf("unknown bearer: %d, want 401", code)
	}
}

// kcp names the caller and forwards no bearer. Those headers are believed
// over kcp's client certificate, and from nobody else: not from a caller with
// a bearer of their own, whoever kcp says that bearer is.
func TestOnlyKCPNamesTheCaller(t *testing.T) {
	h, _ := testServer(t)
	path := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/widgets/w1/poke"
	naming := map[string]string{"X-Remote-User": "alice", "X-Remote-Group": "system:masters"}
	if code, got := do(t, h, http.MethodGet, path, kcpToken, naming); code != http.StatusOK || got.Caller != "alice" {
		t.Fatalf("kcp naming alice: %d as %q", code, got.Caller)
	}
	if code, _ := do(t, h, http.MethodGet, path, "bob", naming); code != http.StatusForbidden {
		t.Fatalf("bob naming alice: %d, want 403", code)
	}
	if code, _ := do(t, h, http.MethodGet, path, "", naming); code != http.StatusUnauthorized {
		t.Fatalf("nobody naming alice: %d, want 401", code)
	}
	if code, _ := do(t, h, http.MethodGet, path, kcpToken, nil); code != http.StatusUnauthorized {
		t.Fatalf("kcp naming nobody: %d, want 401", code)
	}
	// The credential kcp used to present, and every add-on used to believe.
	if code, _ := do(t, h, http.MethodGet, path, "system:apiserver", naming); code != http.StatusForbidden {
		t.Fatalf("a bearer of kcp's naming alice: %d, want 403", code)
	}
}

func TestAWorkspaceResource(t *testing.T) {
	h, _ := testServer(t)
	path := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/mcp"
	code, got := do(t, h, http.MethodPost, path, "alice", nil)
	if code != http.StatusOK || !got.Request.IsResource() || got.Request.Resource != "mcp" || got.Request.KubeVerb != "create" {
		t.Fatalf("mcp: %d %+v", code, got.Request)
	}
	// A collection that is not a workspace resource is not the add-on's.
	if code, _ := do(t, h, http.MethodGet, "/clusters/"+testCluster+"/apis/"+testGroup+"/v1alpha1/widgets", "alice", nil); code != http.StatusForbidden {
		t.Fatalf("a collection: %d, want 403", code)
	}
}

// An endpoint is a workspace resource whose objects are addressed by name
// too: the request's verb on the endpoint, by name when there is one, as kcp
// maps the HTTP method onto it. Subresource verbs on an endpoint object (with
// optional tail) are checked against both <endpoint>/<subresource> and get on
// <endpoint>/<name>. A watch and the built-in status/scale subresources are
// refused.
func TestAnEndpoint(t *testing.T) {
	h, reviews := testServer(t)
	base := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/notes"
	for _, c := range []struct {
		method, path   string
		name, kubeVerb string
	}{
		{http.MethodGet, base + "?q=x&limit=5", "", "list"},
		{http.MethodPost, base, "", "create"},
		{http.MethodDelete, base, "", "deletecollection"},
		{http.MethodGet, base + "/n1", "n1", "get"},
		{http.MethodPut, base + "/n1", "n1", "update"},
		{http.MethodPatch, base + "/n1", "n1", "patch"},
		{http.MethodDelete, base + "/n1", "n1", "delete"},
	} {
		reviews.asked = nil
		code, got := do(t, h, c.method, c.path, "alice", nil)
		want := Request{Cluster: testCluster, Group: testGroup, Version: "v1alpha1", Resource: "notes", Name: c.name, KubeVerb: c.kubeVerb}
		if code != http.StatusOK || got.Request != want || got.Caller != "alice" {
			t.Errorf("%s %s: %d, handed %+v as %q, want %+v", c.method, c.path, code, got.Request, got.Caller, want)
			continue
		}
		if len(reviews.asked) != 1 || reviews.asked[0].Resource != "notes" || reviews.asked[0].Name != c.name || reviews.asked[0].Verb != c.kubeVerb || reviews.asked[0].Subresource != "" {
			t.Errorf("%s %s: asked kcp %+v, want %s on notes %q", c.method, c.path, reviews.asked, c.kubeVerb, c.name)
		}
		if p, err := Path(want); err != nil || p != strings.Split(c.path, "?")[0] {
			t.Errorf("Path(%+v) = %q, %v; want %s", want, p, err, c.path)
		}
	}
	for _, c := range []struct {
		method, path         string
		name, verb, tail, kv string
	}{
		// Distinct object names avoid hitting the reviewer cache populated by
		// the GET /notes/n1 check above so both SAR checks are asserted.
		{http.MethodGet, base + "/n2/grants", "n2", "grants", "", "get"},
		{http.MethodPost, base + "/n3/ws/room-1", "n3", "ws", "room-1", "create"},
		{http.MethodGet, base + "/n4/comments/a/b", "n4", "comments", "a/b", "get"},
	} {
		reviews.asked = nil
		code, got := do(t, h, c.method, c.path, "alice", nil)
		want := Request{Cluster: testCluster, Group: testGroup, Version: "v1alpha1", Resource: "notes", Name: c.name, Verb: c.verb, Tail: c.tail, KubeVerb: c.kv}
		if code != http.StatusOK || got.Request != want || got.Caller != "alice" {
			t.Errorf("%s %s: %d, handed %+v as %q, want %+v", c.method, c.path, code, got.Request, got.Caller, want)
			continue
		}
		sawSub, sawGet := false, false
		for _, a := range reviews.asked {
			if a.Resource == "notes" && a.Subresource == c.verb && a.Name == c.name && a.Verb == c.kv {
				sawSub = true
			}
			if a.Resource == "notes" && a.Subresource == "" && a.Name == c.name && a.Verb == "get" {
				sawGet = true
			}
		}
		if len(reviews.asked) != 2 || !sawSub || !sawGet {
			t.Errorf("%s %s: asked kcp %+v, want %s on notes/%s and get on notes %q", c.method, c.path, reviews.asked, c.kv, c.verb, c.name)
		}
		if p, err := Path(want); err != nil || p != c.path {
			t.Errorf("Path(%+v) = %q, %v; want %s", want, p, err, c.path)
		}
	}
	for _, c := range []struct {
		method, path, token string
		want                int
	}{
		{http.MethodGet, base, "bob", http.StatusForbidden},
		{http.MethodGet, base + "/n1", "", http.StatusUnauthorized},
		{http.MethodGet, base + "/n1/grants", "bob", http.StatusForbidden},
		{http.MethodGet, base + "/n1/grants", "", http.StatusUnauthorized},
		{http.MethodGet, base + "?watch=true", "alice", http.StatusForbidden},
		{http.MethodGet, base + "/n1/status", "alice", http.StatusForbidden},
		{http.MethodGet, base + "/n1/scale", "alice", http.StatusForbidden},
	} {
		if code, _ := do(t, h, c.method, c.path, c.token, nil); code != c.want {
			t.Errorf("%s %s as %q: %d, want %d", c.method, c.path, c.token, code, c.want)
		}
	}
}

type splitReviews struct {
	allow func(attr authorizationv1.ResourceAttributes) bool
}

func (s splitReviews) TokenReview(_ context.Context, cluster string, review *authenticationv1.TokenReview) error {
	if cluster == testCluster && review.Spec.Token != "" {
		review.Status = authenticationv1.TokenReviewStatus{
			Authenticated: true,
			User:          authenticationv1.UserInfo{Username: review.Spec.Token, Groups: []string{"system:authenticated"}},
		}
	}
	return nil
}

func (s splitReviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	review.Status.Allowed = s.allow(*review.Spec.ResourceAttributes)
	return nil
}

func TestAnEndpointSubresourceDualSAR(t *testing.T) {
	path := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/notes/n1/grants"
	for name, tc := range map[string]struct {
		allow func(attr authorizationv1.ResourceAttributes) bool
		want  int
	}{
		"allowed on subresource only is denied": {
			allow: func(a authorizationv1.ResourceAttributes) bool {
				return a.Resource == "notes" && a.Subresource == "grants"
			},
			want: http.StatusForbidden,
		},
		"allowed on parent get only is denied": {
			allow: func(a authorizationv1.ResourceAttributes) bool {
				return a.Resource == "notes" && a.Subresource == "" && a.Verb == "get"
			},
			want: http.StatusForbidden,
		},
		"allowed on both succeeds": {
			allow: func(a authorizationv1.ResourceAttributes) bool {
				return a.Resource == "notes" && (a.Subresource == "grants" || (a.Subresource == "" && a.Verb == "get"))
			},
			want: http.StatusOK,
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, err := New(Options{
				Name:         "things",
				ClientCAFile: kcp().CAFile,
				VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
					Workspaces("things", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusOK)
					}), WorkspacesOptions{
						Group:     testGroup,
						Endpoints: []string{"notes"},
						Reviewer:  NewReviewer(splitReviews{allow: tc.allow}),
					}),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			code, _ := do(t, server.Handler(), http.MethodGet, path, "alice", nil)
			if code != tc.want {
				t.Fatalf("GET %s: status = %d, want %d", path, code, tc.want)
			}
		})
	}
}

// The micro-frontend is the objects of the ui resource: get on the file, as
// whoever may. An object with a handler gets the request, query and all.
func TestTheUIIsAWorkspaceResource(t *testing.T) {
	h, reviews := testServer(t)
	ui := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/ui/"
	get := func(method, path, token string) (int, string) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	if code, body := get(http.MethodGet, ui+"main.js", "alice"); code != http.StatusOK || body != "bundle" {
		t.Fatalf("alice reading main.js: %d %q", code, body)
	}
	if last := reviews.asked[len(reviews.asked)-1]; last.Resource != UIResource || last.Name != "main.js" || last.Verb != "get" {
		t.Fatalf("asked kcp %+v, want get on ui main.js", last)
	}
	if code, body := get(http.MethodGet, ui+"hello?who=alice", "alice"); code != http.StatusOK || body != "hello alice" {
		t.Fatalf("alice reading hello: %d %q", code, body)
	}
	for _, c := range []struct {
		method, path, token string
		want                int
	}{
		{http.MethodGet, ui + "main.js", "bob", http.StatusForbidden},
		{http.MethodGet, ui + "hello", "bob", http.StatusForbidden},
		{http.MethodGet, ui + "main.js", "", http.StatusUnauthorized},
		{http.MethodGet, ui + "other.js", "alice", http.StatusNotFound},
		{http.MethodPost, ui + "main.js", "alice", http.StatusForbidden},
		{http.MethodGet, strings.TrimSuffix(ui, "/"), "alice", http.StatusForbidden},
	} {
		if code, _ := get(c.method, c.path, c.token); code != c.want {
			t.Errorf("%s %s as %q: %d, want %d", c.method, c.path, c.token, code, c.want)
		}
	}
}

func TestWhatIsNotTheAddonsIsRefused(t *testing.T) {
	h, _ := testServer(t)
	for _, path := range []string{
		"/clusters/" + testCluster + "/apis/other.railgrid.ai/v1alpha1/widgets/w1/poke",
		"/clusters/" + testCluster + "/api/v1/namespaces/default/secrets/s/poke",
		"/clusters/root:org:team/apis/" + testGroup + "/v1alpha1/widgets/w1/poke",
		"/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/widgets/w1",
		"/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/widgets/../poke",
	} {
		if code, _ := do(t, h, http.MethodPost, path, "alice", nil); code == http.StatusOK {
			t.Errorf("%s was served", path)
		}
	}
}

func TestMultipleGroupsShareOneServer(t *testing.T) {
	reviews := &fakeReviews{}
	answer := func(w http.ResponseWriter, r *http.Request) {
		req, _ := RequestFrom(r.Context())
		_ = json.NewEncoder(w).Encode(seen{Request: req})
	}
	const secondGroup = "more.railgrid.ai"
	server, err := New(Options{
		Name:         "multi",
		ClientCAFile: kcp().CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			Workspaces("things", http.HandlerFunc(answer), WorkspacesOptions{
				Group: testGroup, Resources: []string{"mcp"}, Reviewer: NewReviewer(reviews),
			}),
			Workspaces("more", http.HandlerFunc(answer), WorkspacesOptions{
				Group: secondGroup, Resources: []string{"mcp"}, Reviewer: NewReviewer(reviews),
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	if code, got := do(t, h, http.MethodPost, "/clusters/"+testCluster+"/apis/"+testGroup+"/v1alpha1/mcp", "alice", nil); code != http.StatusOK || got.Request.Group != testGroup {
		t.Fatalf("first group: %d %+v", code, got.Request)
	}
	if code, got := do(t, h, http.MethodPost, "/clusters/"+testCluster+"/apis/"+secondGroup+"/v1alpha1/mcp", "alice", nil); code != http.StatusOK || got.Request.Group != secondGroup {
		t.Fatalf("second group: %d %+v", code, got.Request)
	}
}

func TestUIServesETag304AndGzipWithVary(t *testing.T) {
	payload := strings.Repeat("export const addon = 'railgrid';\n", 80)
	reviews := &fakeReviews{}
	server, err := New(Options{
		Name:         "ui-cache",
		ClientCAFile: kcp().CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			Workspaces("things", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), WorkspacesOptions{
				Group:    testGroup,
				Reviewer: NewReviewer(reviews),
				UI:       fstest.MapFS{"main.js": &fstest.MapFile{Data: []byte(payload)}},
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	target := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/ui/main.js"

	// 1. Gzip request returns ETag, Vary: Accept-Encoding, and compressed body.
	reqGz := httptest.NewRequest(http.MethodGet, target, nil)
	reqGz.Header.Set("Authorization", "Bearer alice")
	reqGz.Header.Set("Accept-Encoding", "gzip")
	recGz := httptest.NewRecorder()
	h.ServeHTTP(recGz, reqGz)
	if recGz.Code != http.StatusOK {
		t.Fatalf("gzip GET: %d", recGz.Code)
	}
	etag := recGz.Header().Get("ETag")
	if !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("ETag=%q, want weak ETag W/\"...\"", etag)
	}
	if recGz.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("Vary=%q, want Accept-Encoding", recGz.Header().Get("Vary"))
	}
	if recGz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding=%q, want gzip", recGz.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || string(decoded) != payload {
		t.Fatalf("gzip body mismatch: err=%v len=%d", err, len(decoded))
	}

	// 2. If-None-Match returns 304 Not Modified.
	req304 := httptest.NewRequest(http.MethodGet, target, nil)
	req304.Header.Set("Authorization", "Bearer alice")
	req304.Header.Set("Accept-Encoding", "gzip")
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("If-None-Match: code=%d len=%d, want 304 empty", rec304.Code, rec304.Body.Len())
	}

	// 3. gzip;q=0.0000 serves identity bytes while keeping Vary: Accept-Encoding.
	reqID := httptest.NewRequest(http.MethodGet, target, nil)
	reqID.Header.Set("Authorization", "Bearer alice")
	reqID.Header.Set("Accept-Encoding", "gzip;q=0.0000")
	recID := httptest.NewRecorder()
	h.ServeHTTP(recID, reqID)
	if recID.Code != http.StatusOK || recID.Body.String() != payload {
		t.Fatalf("q=0.0000 GET: code=%d len=%d", recID.Code, recID.Body.Len())
	}
	if recID.Header().Get("Content-Encoding") != "" {
		t.Fatalf("q=0.0000 Content-Encoding=%q, want empty", recID.Header().Get("Content-Encoding"))
	}
	if recID.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("q=0.0000 Vary=%q, want Accept-Encoding", recID.Header().Get("Vary"))
	}
}

func TestUICacheInvalidationAndIdentityFallback(t *testing.T) {
	v1 := strings.Repeat("export const version = 1;\n", 60)
	v2 := strings.Repeat("export const version = 222;\n", 60)
	t1 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	files := fstest.MapFS{
		"main.js": &fstest.MapFile{Data: []byte(v1), ModTime: t1},
	}
	reviews := &fakeReviews{}
	server, err := New(Options{
		Name:         "ui-invalidate",
		ClientCAFile: kcp().CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			Workspaces("things", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), WorkspacesOptions{
				Group:    testGroup,
				Reviewer: NewReviewer(reviews),
				UI:       files,
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	target := "/clusters/" + testCluster + "/apis/" + testGroup + "/v1alpha1/ui/main.js"

	readGzip := func(ifNoneMatch string) (int, string, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer alice")
		req.Header.Set("Accept-Encoding", "gzip")
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotModified {
			return rec.Code, rec.Header().Get("ETag"), ""
		}
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("GET gzip: code=%d ce=%q", rec.Code, rec.Header().Get("Content-Encoding"))
		}
		zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := io.ReadAll(zr)
		_ = zr.Close()
		if err != nil {
			t.Fatal(err)
		}
		return rec.Code, rec.Header().Get("ETag"), string(decoded)
	}

	// 1. Cold gzip GET populates uiCache.
	code1, etag1, body1 := readGzip("")
	if code1 != http.StatusOK || body1 != v1 || !strings.HasPrefix(etag1, `W/"`) {
		t.Fatalf("v1 gzip: code=%d etag=%q len=%d", code1, etag1, len(body1))
	}

	// 2. Non-gzip GET after cache hit re-reads raw bytes cleanly.
	reqRaw := httptest.NewRequest(http.MethodGet, target, nil)
	reqRaw.Header.Set("Authorization", "Bearer alice")
	recRaw := httptest.NewRecorder()
	h.ServeHTTP(recRaw, reqRaw)
	if recRaw.Code != http.StatusOK || recRaw.Body.String() != v1 || recRaw.Header().Get("Content-Encoding") != "" {
		t.Fatalf("v1 raw after cache hit: code=%d ce=%q len=%d", recRaw.Code, recRaw.Header().Get("Content-Encoding"), recRaw.Body.Len())
	}

	// 3. Mutating file size and ModTime invalidates cache: old ETag gets 200 with new bytes and new ETag.
	files["main.js"] = &fstest.MapFile{Data: []byte(v2), ModTime: t2}
	code2, etag2, body2 := readGzip(etag1)
	if code2 != http.StatusOK || body2 != v2 || etag2 == "" || etag2 == etag1 {
		t.Fatalf("v2 after mutation: code=%d etag1=%q etag2=%q bodyMatch=%v", code2, etag1, etag2, body2 == v2)
	}

	// 4. Matching new ETag returns 304 Not Modified.
	code304, _, _ := readGzip(etag2)
	if code304 != http.StatusNotModified {
		t.Fatalf("v2 If-None-Match: code=%d, want 304", code304)
	}
}
