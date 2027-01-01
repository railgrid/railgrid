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

package release

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/pullcredential"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	shaOld = "1111111111111111111111111111111111111111"
	shaNew = "2222222222222222222222222222222222222222"
)

var (
	codeGV      = codev1alpha1.SchemeGroupVersion
	infraGV     = schema.GroupVersion{Group: "infrastructure.railgrid.ai", Version: "v1alpha1"}
	templateGVK = infraGV.WithKind("Template")
	instanceGVK = infraGV.WithKind("Instance")
)

type fakeWorkspaces struct{ ws verbs.Workspace }

func (f fakeWorkspaces) For(context.Context, string) (verbs.Workspace, error) { return f.ws, nil }

type env struct {
	t      *testing.T
	client client.Client
	table  verbs.Table
	ws     fakeWorkspaces
	mints  atomic.Int32
}

func newEnv(t *testing.T, opts Options, objects ...client.Object) *env {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		templateGVK, instanceGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
		codeGV.WithKind("Repository"), codeGV.WithKind("RepositoryCommit"), codeGV.WithKind("Package"), codeGV.WithKind("Connection"), codeGV.WithKind("RepositoryBuildStatus"),
	} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(objects...).
		WithStatusSubresource(&appsv1alpha1.Project{}).Build()
	e := &env{t: t, client: c}
	// The code add-on's mint verb, as the export's virtual workspace serves it.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/connections/acme/mint-registry-token") {
			http.NotFound(w, r)
			return
		}
		e.mints.Add(1)
		_, _ = w.Write([]byte(`{"result":{"registry":"ghcr.io","username":"x","token":"t","scoped":true}}`))
	}))
	t.Cleanup(server.Close)
	e.table = Table(opts)
	e.ws = fakeWorkspaces{ws: verbs.Workspace{Client: c, Config: &rest.Config{Host: server.URL}}}
	return e
}

func (e *env) do(method, verb string, input any) (int, verbs.Envelope) {
	e.t.Helper()
	var body io.Reader
	if input != nil {
		raw, _ := json.Marshal(map[string]any{"input": input})
		body = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, "/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/"+verb, body)
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: "ws1", Resource: verbs.ProjectsResource, Name: "shop", Verb: verb})
	w := httptest.NewRecorder()
	e.table.Serve(w, r.WithContext(genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})), e.ws)
	var envelope verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		e.t.Fatalf("answer %d %q: %v", w.Code, w.Body.String(), err)
	}
	return w.Code, envelope
}

func (e *env) result(verb string, input, out any) {
	e.t.Helper()
	method := http.MethodGet
	if verb == "promote" {
		method = http.MethodPost
	}
	status, envelope := e.do(method, verb, input)
	if status != http.StatusOK || envelope.Error != nil {
		e.t.Fatalf("%s answered %d %+v", verb, status, envelope.Error)
	}
	if err := json.Unmarshal(envelope.Result, out); err != nil {
		e.t.Fatal(err)
	}
}

func project(connection string) *appsv1alpha1.Project {
	return &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Shop",
			Template:    &appsv1alpha1.ProjectTemplateSpec{Name: "application"},
			Repository:  &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "shop", ConnectionRef: connection},
		},
	}
}

func template() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"schema": map[string]any{"type": "object", "properties": map[string]any{
			"access":   map[string]any{"type": "string", "enum": []any{"private", "public"}},
			"replicas": map[string]any{"type": "integer", "minimum": int64(1)},
			"expose":   map[string]any{"type": "object", "properties": map[string]any{"hostnamePrefix": map[string]any{"type": "string"}}},
		}},
		"development": map[string]any{"components": map[string]any{
			"api":    map[string]any{"workspacePath": "api", "imageInput": "apiImage"},
			"web":    map[string]any{"workspacePath": "web", "imageInput": "webImage"},
			"worker": map[string]any{"workspacePath": "worker"},
		}},
	}}}
	obj.SetGroupVersionKind(templateGVK)
	obj.SetName("application")
	return obj
}

func commit(name, sha, phase string, created time.Time) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "shop", "message": "commit " + name},
		"status": map[string]any{"phase": phase, "commitSHA": sha, "branch": "main"},
	}}
	obj.SetGroupVersionKind(codeGV.WithKind("RepositoryCommit"))
	obj.SetName(name)
	obj.SetLabels(map[string]string{codev1alpha1.LabelRepository: "shop"})
	obj.SetCreationTimestamp(metav1.NewTime(created))
	return obj
}

// pkg is the package of component with a version for each sha.
func pkg(component string, shas ...string) *unstructured.Unstructured {
	var versions []any
	for i, sha := range shas {
		versions = append(versions, map[string]any{"digest": "sha256:" + component + string(rune('a'+i)), "tags": []any{"sha-" + sha, "latest"}})
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "shop"},
		"status": map[string]any{"packageName": "shop/" + component, "imageRepository": "ghcr.io/acme/shop/" + component, "versions": versions},
	}}
	obj.SetGroupVersionKind(codeGV.WithKind("Package"))
	obj.SetName("shop-" + component)
	obj.SetLabels(map[string]string{codev1alpha1.LabelRepository: "shop"})
	return obj
}

func objects(p *appsv1alpha1.Project, extra ...client.Object) []client.Object {
	now := time.Now()
	return append([]client.Object{
		p, template(),
		commit("c-old", shaOld, "Succeeded", now.Add(-2*time.Hour)),
		commit("c-new", shaNew, "Succeeded", now.Add(-time.Hour)),
		commit("c-failed", "", "Failed", now),
		pkg("api", shaNew, shaOld), pkg("web", shaOld),
	}, extra...)
}

// Each completed commit is a release, built when every component has an
// image tagged for it.
func TestReleases(t *testing.T) {
	e := newEnv(t, Options{}, objects(project(""))...)
	var got ReleasesResponse
	e.result("release-list", nil, &got)
	if len(got.Items) != 2 || got.Items[0].CommitSHA != shaNew || got.Items[1].CommitSHA != shaOld {
		t.Fatalf("releases %+v", got.Items)
	}
	newest, old := got.Items[0], got.Items[1]
	if newest.Deployable || newest.ReleaseID != "" || len(newest.Missing) != 1 || newest.Missing[0] != "web" {
		t.Errorf("newest %+v, want web missing", newest)
	}
	if !old.Deployable || old.ReleaseID == "" || old.Live || old.Components[0].Image != "ghcr.io/acme/shop/api@sha256:apib" {
		t.Errorf("old %+v, want deployable", old)
	}
	if old.ReleaseID != ReleaseID("shop", shaOld, old.Components) {
		t.Error("the release ID is not the content identity")
	}
}

// The current commit's build decides; the CI run, as the reconciler
// mirrored it, only explains. The read writes nothing.
func TestPromotion(t *testing.T) {
	p := project("")
	p.Status.Build = &appsv1alpha1.ProjectBuildStatus{CommitSHA: shaNew, Workflow: "build.yaml", Run: &appsv1alpha1.ProjectBuildRun{Found: true, Status: "completed", Conclusion: "success"}}
	e := newEnv(t, Options{}, objects(p)...)
	var got PromotionResponse
	e.result("promotion", nil, &got)
	if got.Promotable || got.Build.Status != "incomplete" || got.Build.CommitSHA != shaNew || got.Instance != "shop-prod" {
		t.Errorf("promotion %+v", got)
	}
	if got.Build.Run == nil || got.Build.Run.Conclusion != "success" || got.ProductionSchema == nil {
		t.Errorf("promotion %+v, want the run and the schema", got)
	}
	if len(got.ImmutableProductionInputs) != 1 || got.ImmutableProductionInputs[0] != hostnamePrefixPath {
		t.Errorf("immutable inputs %v", got.ImmutableProductionInputs)
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(codeGV.WithKind("RepositoryBuildStatusList"))
	if err := e.client.List(t.Context(), list); err != nil || len(list.Items) != 0 {
		t.Errorf("a read asked for a build: %v %d", err, len(list.Items))
	}

	// A run that could not be read is said so, and the images still decide.
	p = project("")
	p.Status.Build = &appsv1alpha1.ProjectBuildStatus{CommitSHA: shaNew, Workflow: "build.yaml", Error: "Build status temporarily unavailable."}
	e = newEnv(t, Options{}, objects(p)...)
	got = PromotionResponse{}
	e.result("promotion", nil, &got)
	if got.Build.Run != nil || got.Build.RunError != "Build status temporarily unavailable." || got.Build.Status != "incomplete" {
		t.Errorf("promotion %+v", got)
	}

	// The run of another commit explains nothing.
	p = project("")
	p.Status.Build = &appsv1alpha1.ProjectBuildStatus{CommitSHA: shaOld, Run: &appsv1alpha1.ProjectBuildRun{Found: true}}
	e = newEnv(t, Options{}, objects(p)...)
	got = PromotionResponse{}
	e.result("promotion", nil, &got)
	if got.Build.Run != nil {
		t.Errorf("the run of another commit: %+v", got.Build.Run)
	}
}

func TestPromote(t *testing.T) {
	e := newEnv(t, Options{}, objects(project("acme"), connection())...)

	// The current commit is not built.
	status, envelope := e.do(http.MethodPost, "promote", PromoteRequest{})
	if status != http.StatusBadRequest || !strings.Contains(envelope.Error.Message, "not ready to promote") {
		t.Fatalf("answered %d %+v", status, envelope.Error)
	}

	// A commit without the release it was offered as.
	old := shaOld
	if status, _ := e.do(http.MethodPost, "promote", PromoteRequest{CommitSHA: &old}); status != http.StatusBadRequest {
		t.Errorf("a commit without a releaseID answered %d", status)
	}
	stale := "sha256:stale"
	if status, _ := e.do(http.MethodPost, "promote", PromoteRequest{CommitSHA: &old, ReleaseID: &stale}); status != http.StatusBadRequest {
		t.Errorf("a stale releaseID answered %d", status)
	}

	var releases ReleasesResponse
	e.result("release-list", nil, &releases)
	id := releases.Items[1].ReleaseID
	var got PromoteResponse
	e.result("promote", PromoteRequest{CommitSHA: &old, ReleaseID: &id, Values: map[string]any{"replicas": 2, "railgridMode": "development", "access": "public"}}, &got)
	if got.Instance != "shop-prod" || got.CommitSHA != shaOld || got.ReleaseID != id || got.RolloutRevision == "" {
		t.Errorf("promoted %+v", got)
	}

	stored := &appsv1alpha1.Project{}
	if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, stored); err != nil {
		t.Fatal(err)
	}
	binding := productionBinding(stored)
	if binding == nil || binding.ResourceRef.Name != "shop-prod" || binding.ImagePullSecretRef == nil || binding.ImagePullSecretRef.Name != "shop-prod-pull-credential" {
		t.Fatalf("production binding %+v", binding)
	}
	secret := &corev1.Secret{}
	if err := e.client.Get(t.Context(), client.ObjectKey{Namespace: pullcredential.Namespace, Name: "shop-prod-pull-credential"}, secret); err != nil {
		t.Errorf("pull credential: %v", err)
	}
	if len(secret.OwnerReferences) != 1 || secret.OwnerReferences[0].UID != "uid-1" {
		t.Errorf("pull credential owners %v", secret.OwnerReferences)
	}
	if e.mints.Load() != 1 {
		t.Errorf("minted %d times", e.mints.Load())
	}

	// It is live now, and a re-promotion may not move the hostname.
	e.result("release-list", nil, &releases)
	if !releases.Items[1].Live {
		t.Errorf("the promoted release is not live")
	}
	status, envelope = e.do(http.MethodPost, "promote", PromoteRequest{CommitSHA: &old, ReleaseID: &id, Values: map[string]any{"expose": map[string]any{"hostnamePrefix": "elsewhere"}}})
	if status != http.StatusBadRequest || !strings.Contains(envelope.Error.Message, "locked after the first deployment") {
		t.Errorf("moving the hostname answered %d %+v", status, envelope.Error)
	}
}

// Uncommitted changes are not promoted over.
func TestPromoteRefusesUncommittedChanges(t *testing.T) {
	p := project("")
	p.Status.Workspace = &appsv1alpha1.ProjectWorkspaceStatus{UncommittedPaths: []string{"api/main.go"}}
	e := newEnv(t, Options{}, objects(p)...)
	status, envelope := e.do(http.MethodPost, "promote", PromoteRequest{})
	if status != http.StatusBadRequest || !strings.Contains(envelope.Error.Message, "uncommitted") {
		t.Errorf("answered %d %+v", status, envelope.Error)
	}
}

func TestProductionValues(t *testing.T) {
	info := mustInfo(t)
	filtered := inputValues(info, map[string]string{"apiImage": "x"}, map[string]any{
		"apiImage": "evil", "name": "evil", "replicas": 3, "expose": map[string]any{"fqdn": "evil", "hostnamePrefix": "shop"},
	})
	if _, ok := filtered["apiImage"]; ok {
		t.Error("an image input was taken from the caller")
	}
	if _, ok := filtered["name"]; ok {
		t.Error("the name was taken from the caller")
	}
	if expose := filtered["expose"].(map[string]any); expose["fqdn"] != nil || expose["hostnamePrefix"] != "shop" {
		t.Errorf("expose %v", expose)
	}
	if err := validateValue(info.ProductionSchema, map[string]any{"replicas": 0.5}, "production settings"); err == nil {
		t.Error("a fractional integer passed")
	}
	if err := validateValue(info.ProductionSchema, map[string]any{"replicas": float64(0)}, "production settings"); err == nil {
		t.Error("a value under the minimum passed")
	}
}

func mustInfo(t *testing.T) templateinfo.Info {
	t.Helper()
	info, err := templateinfo.FromUnstructured(template())
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func connection() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetGroupVersionKind(codeGV.WithKind("Connection"))
	obj.SetName("acme")
	obj.SetUID("conn-uid")
	return obj
}

// A production binding with no access value was public, and stays so.
func TestProductionAccess(t *testing.T) {
	p := project("")
	if productionAccess(p) != bindings.AccessPrivate {
		t.Error("a first deployment is not private")
	}
	upsertProductionBinding(p, appsv1alpha1.ProjectProviderBindingSpec{Name: productionBindingName, Kind: appsv1alpha1.ProjectBindingKindProviderResource})
	if productionAccess(p) != bindings.AccessPublic {
		t.Error("an old binding without access is not kept public")
	}
}

// A Secret of the credential's name the project does not own is never
// written over: the promotion fails.
func TestPromoteRefusesAForeignPullSecret(t *testing.T) {
	foreign := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: pullcredential.Namespace, Name: "shop-prod-pull-credential"}}
	e := newEnv(t, Options{}, objects(project("acme"), connection(), foreign)...)
	var releases ReleasesResponse
	e.result("release-list", nil, &releases)
	old, id := shaOld, releases.Items[1].ReleaseID
	status, envelope := e.do(http.MethodPost, "promote", PromoteRequest{CommitSHA: &old, ReleaseID: &id})
	if status == http.StatusOK || envelope.Error == nil || !strings.Contains(envelope.Error.Message, "not this project's") {
		t.Fatalf("answered %d %+v", status, envelope.Error)
	}
	if e.mints.Load() != 0 {
		t.Errorf("minted %d times for a Secret it may not write", e.mints.Load())
	}
}

func TestPromoteValidatesAndPersistsEmbedManifest(t *testing.T) {
	var manifestBytes []byte
	var manifestFound bool
	e := newEnv(t, Options{
		ReadManifest: func(context.Context, verbs.Call, *appsv1alpha1.Project, string, bool) ([]byte, bool, error) {
			return manifestBytes, manifestFound, nil
		},
	}, objects(project("acme"), connection())...)

	var releases ReleasesResponse
	e.result("release-list", nil, &releases)
	old, id := shaOld, releases.Items[1].ReleaseID

	// Invalid manifest must be rejected with 400 before writing the Project.
	manifestBytes = []byte(`{"version":1,"widgets":[{"id":"bad","title":"Bad","route":"//evil"}]}`)
	manifestFound = true
	status, envelope := e.do(http.MethodPost, "promote", PromoteRequest{CommitSHA: &old, ReleaseID: &id})
	if status != http.StatusBadRequest || envelope.Error == nil || !strings.Contains(envelope.Error.Message, "railgrid-embed.json") {
		t.Fatalf("expected 400 for invalid manifest, got %d %+v", status, envelope.Error)
	}

	// Valid manifest persists Spec.Embed on promote.
	manifestBytes = []byte(`{"version":1,"widgets":[{"id":"margin","title":"Margin Model","route":"/margin","defaultHeight":420}]}`)
	var got PromoteResponse
	e.result("promote", PromoteRequest{CommitSHA: &old, ReleaseID: &id}, &got)

	stored := &appsv1alpha1.Project{}
	if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Embed == nil || len(stored.Spec.Embed.Widgets) != 1 || stored.Spec.Embed.Widgets[0].ID != "margin" {
		t.Fatalf("expected Spec.Embed persisted, got %+v", stored.Spec.Embed)
	}

	// Re-promoting after removing railgrid-embed.json clears Spec.Embed.
	manifestBytes = nil
	manifestFound = false
	e.result("promote", PromoteRequest{CommitSHA: &old, ReleaseID: &id}, &got)
	if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Embed != nil {
		t.Fatalf("expected Spec.Embed cleared when manifest removed, got %+v", stored.Spec.Embed)
	}
}

func TestPromoteReadsManifestFromCommitBeforeWorkspaceFiles(t *testing.T) {
	store := workspace.NewFileStore(t.TempDir())
	scope := workspace.Scope{Cluster: "ws1", ProjectName: "shop", ProjectUID: "uid-1"}
	if _, err := store.WriteFile(t.Context(), scope, workspace.WriteOptions{
		Path:    "railgrid-embed.json",
		Content: `{"version":1,"widgets":[{"id":"uncommitted","title":"Uncommitted","route":"/uncommitted"}]}`,
	}); err != nil {
		t.Fatal(err)
	}

	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(codeGV.WithKind("Repository"))
	repo.SetName("shop")
	repo.SetUID("repo-uid-1")

	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		templateGVK, instanceGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
		codeGV.WithKind("Repository"), codeGV.WithKind("RepositoryCommit"), codeGV.WithKind("Package"), codeGV.WithKind("Connection"), codeGV.WithKind("RepositoryBuildStatus"),
	} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	objs := []client.Object{
		project("acme"),
		template(),
		commit("c-new", shaNew, "Succeeded", time.Now()),
		pkg("api", shaNew),
		pkg("web", shaNew),
		connection(),
		repo,
	}
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(objs...).
		WithStatusSubresource(&appsv1alpha1.Project{}).Build()

	var checkoutRef string
	var checkoutPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/connections/acme/mint-registry-token") {
			_, _ = w.Write([]byte(`{"result":{"registry":"ghcr.io","username":"x","token":"t","scoped":true}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/repositories/shop/checkout") {
			var body struct {
				Input struct {
					Ref   string   `json:"ref"`
					Paths []string `json:"paths"`
				} `json:"input"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			checkoutRef = body.Input.Ref
			checkoutPaths = body.Input.Paths
			_, _ = w.Write([]byte(`{"result":{"files":[{"path":"railgrid-embed.json","encoding":"utf-8","content":"{\"version\":1,\"widgets\":[{\"id\":\"committed\",\"title\":\"Committed\",\"route\":\"/committed\"}]}"}]}}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	e := &env{
		t:      t,
		client: c,
		table:  Table(Options{Files: store}),
		ws:     fakeWorkspaces{ws: verbs.Workspace{Client: c, Config: &rest.Config{Host: server.URL}}},
	}
	var got PromoteResponse
	// Promote without commitSHA (default/latest) still must read committed manifest at check.CommitSHA, not uncommitted Files.
	e.result("promote", PromoteRequest{}, &got)
	if checkoutRef != shaNew {
		t.Fatalf("expected checkout of shaNew %q, got %q", shaNew, checkoutRef)
	}
	if len(checkoutPaths) != 1 || checkoutPaths[0] != "railgrid-embed.json" {
		t.Fatalf("expected checkout paths [railgrid-embed.json], got %+v", checkoutPaths)
	}
	stored := &appsv1alpha1.Project{}
	if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Embed == nil || len(stored.Spec.Embed.Widgets) != 1 || stored.Spec.Embed.Widgets[0].ID != "committed" {
		t.Fatalf("expected committed manifest widget 'committed', got %+v", stored.Spec.Embed)
	}
}

func TestPromoteEmbedManifestResilience(t *testing.T) {
	newPromoteEnv := func(t *testing.T, existing *appsv1alpha1.ProjectEmbedSpec, checkoutHandler http.HandlerFunc) *env {
		t.Helper()
		p := project("acme")
		p.Spec.Embed = existing
		repo := &unstructured.Unstructured{}
		repo.SetGroupVersionKind(codeGV.WithKind("Repository"))
		repo.SetName("shop")
		repo.SetUID("repo-uid-1")
		mapper := meta.NewDefaultRESTMapper(nil)
		for _, gvk := range []schema.GroupVersionKind{
			templateGVK, instanceGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
			codeGV.WithKind("Repository"), codeGV.WithKind("RepositoryCommit"), codeGV.WithKind("Package"), codeGV.WithKind("Connection"), codeGV.WithKind("RepositoryBuildStatus"),
		} {
			mapper.Add(gvk, meta.RESTScopeRoot)
		}
		mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
		c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(
			p, template(), commit("c-new", shaNew, "Succeeded", time.Now()), pkg("api", shaNew), pkg("web", shaNew), connection(), repo,
		).WithStatusSubresource(&appsv1alpha1.Project{}).Build()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/connections/acme/mint-registry-token") {
				_, _ = w.Write([]byte(`{"result":{"registry":"ghcr.io","username":"x","token":"t","scoped":true}}`))
				return
			}
			if strings.HasSuffix(r.URL.Path, "/repositories/shop/checkout") {
				checkoutHandler(w, r)
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(server.Close)
		return &env{
			t:      t,
			client: c,
			table:  Table(Options{}),
			ws:     fakeWorkspaces{ws: verbs.Workspace{Client: c, Config: &rest.Config{Host: server.URL}}},
		}
	}
	prev := &appsv1alpha1.ProjectEmbedSpec{
		Version:        1,
		ManifestDigest: "sha256:prev",
		Widgets:        []appsv1alpha1.ProjectEmbedWidgetSpec{{ID: "kept", Title: "Kept", Route: "/kept"}},
	}

	t.Run("checkout outage preserves existing embed and does not block promote", func(t *testing.T) {
		e := newPromoteEnv(t, prev, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"checkout_unavailable","message":"down","retryable":true}}`))
		})
		var got PromoteResponse
		e.result("promote", PromoteRequest{}, &got)
		stored := &appsv1alpha1.Project{}
		if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, stored); err != nil {
			t.Fatal(err)
		}
		if stored.Spec.Embed == nil || len(stored.Spec.Embed.Widgets) != 1 || stored.Spec.Embed.Widgets[0].ID != "kept" {
			t.Fatalf("expected existing Spec.Embed preserved on checkout outage, got %+v", stored.Spec.Embed)
		}
	})

	t.Run("truncated or capped checkout preserves existing embed", func(t *testing.T) {
		for _, skipped := range []string{"railgrid-embed.json (file-count cap)", "(tree truncated by the host: repository has more entries than the tree API returns)"} {
			e := newPromoteEnv(t, prev, func(w http.ResponseWriter, _ *http.Request) {
				raw, _ := json.Marshal(map[string]any{"result": map[string]any{"files": []any{}, "skipped": []string{skipped}}})
				_, _ = w.Write(raw)
			})
			var got PromoteResponse
			e.result("promote", PromoteRequest{}, &got)
			stored := &appsv1alpha1.Project{}
			if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, stored); err != nil {
				t.Fatal(err)
			}
			if stored.Spec.Embed == nil || len(stored.Spec.Embed.Widgets) != 1 || stored.Spec.Embed.Widgets[0].ID != "kept" {
				t.Fatalf("skipped=%q: expected existing Spec.Embed preserved, got %+v", skipped, stored.Spec.Embed)
			}
		}
	})

	t.Run("oversized manifest in skipped returns 400 validation error", func(t *testing.T) {
		e := newPromoteEnv(t, prev, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"result":{"files":[],"skipped":["railgrid-embed.json (file too large)"]}}`))
		})
		status, envResp := e.do(http.MethodPost, "promote", PromoteRequest{})
		if status != http.StatusBadRequest || envResp.Error == nil || !strings.Contains(envResp.Error.Message, "railgrid-embed.json") {
			t.Fatalf("expected 400 for oversized skipped manifest, got %d %+v", status, envResp.Error)
		}
	})
}
