// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package actions

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kuser "k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/snapshotstore"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// The one tenant workspace the fixtures know, as a kcp logical-cluster ID, and
// the caller kcp stamps on a granted request.
const (
	testCluster = "tenant-id"
	testUser    = "alice@railgrid.test"
)

var testListKinds = map[schema.GroupVersionResource]string{
	repositories: "RepositoryList",
	connections:  "ConnectionList",
	{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositorycommits"}: "RepositoryCommitList",
	{Group: "", Version: "v1", Resource: "secrets"}:                                 "SecretList",
}

// kubePath is the one grammar an action is reached on: the custom-subresource
// path a kcp shard forwards.
func kubePath(cluster, resource, name, verb string) string {
	return "/clusters/" + cluster + "/apis/" + repositories.Group + "/" + repositories.Version + "/" + resource + "/" + name + "/" + verb
}

// actionRequest builds a request the way the add-on's server hands one to
// this handler: the parsed route and the authenticated caller in its context.
// No bearer travels: a verb never has one. An empty user leaves the caller
// out, which only a request that bypassed the server can look like.
func actionRequest(method, path string, body io.Reader, user string) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.Header.Set("Content-Type", "application/json")
	ctx := r.Context()
	if user != "" {
		ctx = genericapirequest.WithUser(ctx, &kuser.DefaultInfo{Name: user, Groups: []string{kuser.AllAuthenticated}})
	}
	if req, ok := parseKubePath(path); ok {
		req.KubeVerb = map[string]string{http.MethodPost: "create", http.MethodGet: "get"}[method]
		ctx = virtualworkspace.WithRequest(ctx, req)
	}
	return r.WithContext(ctx)
}

// parseKubePath is the route of a kubePath.
func parseKubePath(path string) (virtualworkspace.Request, bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 8 || parts[0] != "clusters" || parts[2] != "apis" {
		return virtualworkspace.Request{}, false
	}
	return virtualworkspace.Request{
		Cluster: parts[1], Group: parts[3], Version: parts[4], Resource: parts[5], Name: parts[6], Verb: parts[7],
		Tail: strings.Join(parts[8:], "/"),
	}, true
}

// fakeWorkspaces is the one workspace the fixtures know, testCluster, as the
// add-on sees it through its export's virtual workspace. Any other workspace
// is not engaged.
type fakeWorkspaces struct {
	client *dynamicfake.FakeDynamicClient
}

func (f *fakeWorkspaces) For(_ context.Context, cluster string) (dynamic.Interface, error) {
	if cluster != testCluster {
		return nil, fmt.Errorf("workspace %s is not engaged", cluster)
	}
	return f.client, nil
}

// newWorkspaces is the add-on's view of testCluster holding objects.
func newWorkspaces(objects ...*unstructured.Unstructured) *fakeWorkspaces {
	return newWorkspacesWithKinds(testListKinds, objects...)
}

func newWorkspacesWithKinds(kinds map[schema.GroupVersionResource]string, objects ...*unstructured.Unstructured) *fakeWorkspaces {
	var initial []runtime.Object
	for _, object := range objects {
		initial = append(initial, object.DeepCopy())
	}
	return &fakeWorkspaces{client: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, initial...)}
}

// providerClient is the client the server acts through in testCluster, for
// asserting what the add-on did and did not read or write.
func providerClient(_ *testing.T, workspaces *fakeWorkspaces) *dynamicfake.FakeDynamicClient {
	return workspaces.client
}

func readSecrets(client *dynamicfake.FakeDynamicClient) bool {
	for _, action := range client.Actions() {
		if action.GetResource().Resource == "secrets" {
			return true
		}
	}
	return false
}

type backendFixture struct {
	backend.GitBackend
	backend.Collaboration
	calls int
	t     *testing.T
}

func (f *backendFixture) Name() string { return "github" }
func (f *backendFixture) BranchHead(_ context.Context, conn *api.Connection, cred backend.Credential, repo *api.Repository, branch string) (string, error) {
	f.calls++
	if conn.Name != "git" || cred.Token != "provider-secret" || repo.Name != "product" || branch != "main" {
		f.t.Fatal("backend received wrong binding")
	}
	return "1111111111111111111111111111111111111111", nil
}
func (f *backendFixture) ListBranches(_ context.Context, conn *api.Connection, cred backend.Credential, repo *api.Repository, page int) (*backend.BranchPage, error) {
	f.calls++
	if conn.Name != "git" || cred.Token != "provider-secret" || repo.Name != "product" || page != 0 {
		f.t.Fatal("branch listing lost repository binding")
	}
	return &backend.BranchPage{Branches: []string{"main", "release/v1"}}, nil
}

func actionObject(t *testing.T, value any) *unstructured.Unstructured {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	obj := &unstructured.Unstructured{}
	if json.Unmarshal(data, &obj.Object) != nil {
		t.Fatal("bad fixture")
	}
	return obj
}

func testRepository() *api.Repository {
	return &api.Repository{TypeMeta: metav1.TypeMeta{APIVersion: "code.railgrid.ai/v1alpha1", Kind: "Repository"}, ObjectMeta: metav1.ObjectMeta{Name: "product", UID: "repo-uid"}, Spec: api.RepositorySpec{ConnectionRef: "git", Name: "product"}, Status: api.RepositoryStatus{RepoID: "123", CloneURL: "https://github.com/example/product.git"}}
}

func testConnection() *api.Connection {
	return &api.Connection{TypeMeta: metav1.TypeMeta{APIVersion: "code.railgrid.ai/v1alpha1", Kind: "Connection"}, ObjectMeta: metav1.ObjectMeta{Name: "git", UID: "conn-uid"}, Spec: api.ConnectionSpec{Provider: api.ProviderGitHub, Type: api.CredentialTypePAT, Owner: "example", SecretRef: api.LocalSecretReference{Name: "git-key"}}, Status: api.ConnectionStatus{Login: "example"}}
}

func testSecret() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "git-key", "namespace": "default"}, "data": map[string]any{"token": base64.StdEncoding.EncodeToString([]byte("provider-secret"))}}}
}

func TestRepositoryActionAuthorityAndReplacementFences(t *testing.T) {
	for _, action := range []string{"branch-head", "branch-list"} {
		t.Run(action, func(t *testing.T) { testRepositoryActionAuthority(t, action) })
	}
}

// Who may use the verb was decided before it arrives (sdk/virtualworkspace);
// everything here acts as the add-on. The input pins what the caller saw
// (UIDs, owner/name) against what the add-on read: a replaced Repository or
// Connection, or a slug that no longer matches, is refused before the
// credential Secret is ever opened.
func testRepositoryActionAuthority(t *testing.T, actionName string) {
	for _, kind := range []string{"allowed", "repository replaced", "connection replaced", "spec changed"} {
		t.Run(kind, func(t *testing.T) {
			succeeds := kind == "allowed"
			repo, conn := testRepository(), testConnection()
			if kind == "repository replaced" {
				repo.UID = "new-repo"
			}
			if kind == "connection replaced" {
				conn.UID = "new-conn"
			}
			if kind == "spec changed" {
				repo.Spec.Name = "other"
			}
			callers := newWorkspaces(actionObject(t, repo), actionObject(t, conn), testSecret())
			backendFake := &backendFixture{t: t}
			registry := backend.NewRegistry()
			if err := registry.Register(backendFake); err != nil {
				t.Fatal(err)
			}
			server := New(callers, registry)
			body := []byte(`{"input":{"repository":"example/product","repositoryUID":"repo-uid","connectionUID":"conn-uid","branch":"main"}}`)
			request := actionRequest(http.MethodPost, kubePath(testCluster, "repositories", "product", actionName), bytes.NewReader(body), testUser)
			request.Header.Set("X-Request-ID", "sdk-request")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			var envelope Envelope
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.RequestID != "sdk-request" || envelope.Provider != "code" || envelope.Action != actionName || envelope.ActionVersion != "v1" || envelope.ResourceRef.Name != "product" || envelope.ResourceRef.Kind != "Repository" || envelope.ResourceRef.Resource != "repositories" || envelope.ResourceRef.APIVersion != "code.railgrid.ai/v1alpha1" {
				t.Fatalf("invalid wire identity: %+v", envelope)
			}
			if succeeds {
				expected := `{"head":"1111111111111111111111111111111111111111"}`
				if actionName == "branch-list" {
					expected = `{"branches":["main","release/v1"],"nextPage":0}`
				}
				if string(envelope.Result) != expected || envelope.Error != nil {
					t.Fatalf("invalid result: %+v", envelope)
				}
			} else if envelope.Error == nil || envelope.Error.Message == "" || len(envelope.Result) != 0 {
				t.Fatalf("invalid failure: %+v", envelope)
			}
			provider := providerClient(t, callers)
			switch {
			case succeeds:
				if response.Code != 200 || backendFake.calls != 1 {
					t.Fatalf("status=%d calls=%d body=%s", response.Code, backendFake.calls, response.Body.String())
				}
			default:
				if response.Code != 403 || backendFake.calls != 0 {
					t.Fatalf("replaced binding status=%d calls=%d", response.Code, backendFake.calls)
				}
			}
			if !succeeds && readSecrets(provider) {
				t.Fatal("a changed binding reached credential lookup")
			}
		})
	}
}

// A request that did not come through the add-on's server carries no route
// and addresses nothing, whatever its URL says.
func TestActionWithoutParsedRouteIsRefused(t *testing.T) {
	server := admissionServer(t, true)
	request := httptest.NewRequest(http.MethodPost, kubePath(testCluster, "repositories", "product", "branch-head"), strings.NewReader(`{"input":{}}`))
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("no route: status=%d, want 400", response.Code)
	}
}

func TestActionRejectsMalformedInputBeforeAuthority(t *testing.T) {
	server := admissionServer(t, true)
	for _, body := range []string{`{"input":{"unknown":true}}`, `{} {}`, `{`} {
		request := actionRequest(http.MethodPost, kubePath(testCluster, "repositories", "product", "branch-head"), bytes.NewBufferString(body), testUser)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != 400 {
			t.Fatalf("malformed input status=%d", response.Code)
		}
	}
}

// A connection-bound action acts on the Connection, which kcp authorized the
// caller to get, not on any Repository that uses it. What comes back is a
// pull credential for the connection's registry — never the Connection's own
// Secret contents under some other name.
func TestConnectionActionMintsAPullCredential(t *testing.T) {
	registry := backend.NewRegistry()
	if err := registry.Register(&backendFixture{t: t}); err != nil {
		t.Fatal(err)
	}
	granted := New(newWorkspaces(actionObject(t, testRepository()), actionObject(t, testConnection()), testSecret()), registry)
	path := kubePath(testCluster, "connections", "git", MintRegistryToken)
	body := `{"input":{"connectionUID":"conn-uid"}}`
	recorder := httptest.NewRecorder()
	granted.ServeHTTP(recorder, actionRequest(http.MethodPost, path, strings.NewReader(body), testUser))
	if recorder.Code != http.StatusOK {
		t.Fatalf("granted mint: got %d, body %s", recorder.Code, recorder.Body.String())
	}
	var envelope struct {
		Result RegistryTokenOutput `json:"result"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v (body %s)", err, recorder.Body.String())
	}
	if envelope.Result.Registry != "ghcr.io" || envelope.Result.Username != "example" || envelope.Result.Token == "" {
		t.Fatalf("registry credential = %#v", envelope.Result)
	}
	// A PAT cannot be narrowed by any GitHub API, so the action says so
	// rather than implying a least-privilege token it did not issue.
	if envelope.Result.Scoped {
		t.Fatal("a PAT-backed credential was reported as scoped")
	}
}

type listerFixture struct {
	*backendFixture
	err error
}

func (f *listerFixture) ListRepositories(_ context.Context, _ *api.Connection, cred backend.Credential, after string) (*backend.AvailableRepositoryList, error) {
	if cred.Token != "provider-secret" {
		f.t.Errorf("listed with credential %q", cred.Token)
	}
	if f.err != nil {
		return nil, f.err
	}
	list := &backend.AvailableRepositoryList{Items: []backend.AvailableRepository{{Owner: "acme", Name: "page" + after, Private: true}}}
	if after == "" {
		list.Metadata.Continue = "2"
	}
	return list, nil
}

// repository-list answers what the Connection reaches, page by page, and never
// the credential it asked with.
func TestRepositoryListAnswersWhatTheConnectionReaches(t *testing.T) {
	call := func(f *listerFixture, verb, body string) (int, string) {
		registry := backend.NewRegistry()
		if err := registry.Register(f); err != nil {
			t.Fatal(err)
		}
		server := New(newWorkspaces(actionObject(t, testConnection()), testSecret()), registry)
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, actionRequest(http.MethodPost, kubePath(testCluster, "connections", "git", verb), strings.NewReader(body), testUser))
		if strings.Contains(recorder.Body.String(), "provider-secret") {
			t.Fatal("the answer holds the credential")
		}
		return recorder.Code, recorder.Body.String()
	}
	lister := &listerFixture{backendFixture: &backendFixture{t: t}}
	for body, want := range map[string]string{
		`{"input":{"connectionUID":"conn-uid"}}`:                `{"metadata":{"continue":"2"},"items":[{"owner":"acme","name":"page","private":true}]}`,
		`{"input":{"connectionUID":"conn-uid","continue":"2"}}`: `{"metadata":{},"items":[{"owner":"acme","name":"page2","private":true}]}`,
	} {
		if status, got := call(lister, RepositoryList, body); status != http.StatusOK || !strings.Contains(got, want) {
			t.Errorf("%s = %d %s", body, status, got)
		}
	}
	for name, refused := range map[string]struct {
		verb, body string
		status     int
	}{
		"another connection's uid": {RepositoryList, `{"input":{"connectionUID":"old-uid"}}`, http.StatusForbidden},
		"an unknown member":        {RepositoryList, `{"input":{"connectionUID":"conn-uid","owner":"acme"}}`, http.StatusBadRequest},
		"a continue for a mint":    {MintRegistryToken, `{"input":{"connectionUID":"conn-uid","continue":"2"}}`, http.StatusBadRequest},
	} {
		if status, got := call(lister, refused.verb, refused.body); status != refused.status {
			t.Errorf("%s = %d %s, want %d", name, status, got, refused.status)
		}
	}
	limited := &listerFixture{backendFixture: lister.backendFixture, err: &backend.RateLimitError{Err: errors.New("slow down")}}
	if status, got := call(limited, RepositoryList, `{"input":{"connectionUID":"conn-uid"}}`); status != http.StatusBadGateway || !strings.Contains(got, `"repositories_unavailable"`) || !strings.Contains(got, `"retryable":true`) {
		t.Errorf("rate limited = %d %s", status, got)
	}
	// A backend that cannot list says so.
	registry := backend.NewRegistry()
	if err := registry.Register(&backendFixture{t: t}); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	New(newWorkspaces(actionObject(t, testConnection()), testSecret()), registry).ServeHTTP(recorder, actionRequest(http.MethodPost, kubePath(testCluster, "connections", "git", RepositoryList), strings.NewReader(`{"input":{"connectionUID":"conn-uid"}}`), testUser))
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Errorf("a backend that cannot list = %d", recorder.Code)
	}
}

type pushErrorPublisher struct {
	*backendFixture
	pushErr error
}

func (p *pushErrorPublisher) VerifySnapshot(context.Context, *api.Connection, backend.Credential, *api.Repository, backend.Snapshot) error {
	return nil
}

func (p *pushErrorPublisher) PublishSnapshot(context.Context, *api.Connection, backend.Credential, *api.Repository, backend.Snapshot, string, string) error {
	return p.pushErr
}

func TestPublishSnapshotSurfacesPushForbiddenAndPushRejected(t *testing.T) {
	store, err := snapshotstore.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	caller := &kuser.DefaultInfo{Name: testUser}
	cases := []struct {
		name       string
		pushErr    error
		wantStatus int
		wantCode   string
		wantSubstr string
	}{
		{
			name:       "forbidden",
			pushErr:    fmt.Errorf("%w: connection credential cannot push to example/product", backend.ErrPushForbidden),
			wantStatus: http.StatusForbidden,
			wantCode:   "push_forbidden",
			wantSubstr: "cannot push to example/product",
		},
		{
			name:       "rejected",
			pushErr:    fmt.Errorf("%w: GH013 ruleset violation", backend.ErrPushRejected),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "push_rejected",
			wantSubstr: "GH013 ruleset violation",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			registry := backend.NewRegistry()
			if err := registry.Register(&pushErrorPublisher{backendFixture: &backendFixture{t: t}, pushErr: tc.pushErr}); err != nil {
				t.Fatal(err)
			}
			server := New(newWorkspaces(actionObject(t, testRepository()), actionObject(t, testConnection()), testSecret()), registry)
			server.Snapshots = store
			staged, err := server.stage(context.Background(), caller, testCluster, Input{
				RepositoryUID: "repo-uid",
				ConnectionUID: "conn-uid",
				Snapshot:      &backend.Snapshot{BaseCommit: "base", Commit: "commit", Tree: "tree", Bundle: []byte("bundle")},
			})
			if err != nil {
				t.Fatal(err)
			}
			ref := staged.(map[string]any)["bundleRef"].(string)
			payload := fmt.Sprintf(`{"input":{"repository":"example/product","repositoryUID":"repo-uid","connectionUID":"conn-uid","branch":"agents/run-1","bundleRef":%q}}`, ref)
			rec := httptest.NewRecorder()
			req := actionRequest(http.MethodPost, kubePath(testCluster, "repositories", "product", "publish-snapshot"), strings.NewReader(payload), testUser)
			server.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var env Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if env.Error == nil || env.Error.Code != tc.wantCode || env.Error.Retryable || !strings.Contains(env.Error.Message, tc.wantSubstr) {
				t.Fatalf("unexpected error envelope: %+v", env.Error)
			}
		})
	}
}

func TestRedactErrorForLogScrubsTokenVariants(t *testing.T) {
	token := "ghp_a+b/c=123"
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	rawErr := errors.New("failed https://x-access-token:" + token + "@github.com escaped=" + url.QueryEscape(token) + " auth=" + basic)
	scrubbed := redactErrorForLog(rawErr, token).Error()
	for _, secret := range []string{token, url.QueryEscape(token), basic} {
		if strings.Contains(scrubbed, secret) {
			t.Fatalf("scrubbed log error leaked secret %q: %q", secret, scrubbed)
		}
	}
	if strings.Count(scrubbed, "[REDACTED]") != 3 {
		t.Fatalf("expected 3 redactions, got: %q", scrubbed)
	}
}
