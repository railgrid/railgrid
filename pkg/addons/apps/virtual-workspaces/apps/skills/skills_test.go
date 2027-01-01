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

package skills

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/builtinskills"
	"github.com/railgrid/railgrid/pkg/addons/ai/sharedskills"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const testCluster = "ws1"

var skillGVK = aiv1alpha1.SchemeGroupVersion.WithKind("Skill")

// reviewer allows what allow names, "<verb> <skill>".
type reviewer struct {
	allow  map[string]bool
	asked  []string
	failed bool
}

func (r *reviewer) Allowed(_ context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	if cluster != testCluster || who.GetName() != "alice" || attrs.Group != "ai.railgrid.ai" || attrs.Resource != "skills" {
		return false, errors.New("unexpected review")
	}
	r.asked = append(r.asked, attrs.Verb+" "+attrs.Name)
	if r.failed {
		return false, errors.New("kcp is away")
	}
	return r.allow[attrs.Verb+" "+attrs.Name], nil
}

type fixture struct {
	t        *testing.T
	client   client.Client
	files    *workspace.FileStore
	reviewer *reviewer
	table    verbs.Table
}

func (f *fixture) For(_ context.Context, cluster string) (verbs.Workspace, error) {
	if cluster != testCluster {
		return verbs.Workspace{}, errors.New("not bound")
	}
	return verbs.Workspace{Client: f.client}, nil
}

func newFixture(t *testing.T, objects ...client.Object) *fixture {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		skillGVK, aiv1alpha1.SchemeGroupVersion.WithKind("SharedSkill"), aiv1alpha1.SchemeGroupVersion.WithKind("SkillSettings"),
		appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
	} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	// The platform's skills, as `ai init` seeds them and a bound workspace
	// reads them.
	shared, err := sharedskills.Load(builtinskills.FS)
	if err != nil {
		t.Fatal(err)
	}
	for i := range shared {
		object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&shared[i])
		if err != nil {
			t.Fatal(err)
		}
		objects = append(objects, &unstructured.Unstructured{Object: object})
	}
	project := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-shop"}, Spec: appsv1alpha1.ProjectSpec{DisplayName: "Shop"}}
	f := &fixture{
		t: t,
		client: fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).
			WithObjects(append(objects, project)...).WithStatusSubresource(&appsv1alpha1.Project{}).Build(),
		files:    workspace.NewFileStore(t.TempDir()),
		reviewer: &reviewer{allow: map[string]bool{}},
	}
	f.files.RequireContextLedger()
	f.table = New(Options{Files: f.files, Reviewer: f.reviewer}).Table()
	return f
}

func existing(t *testing.T, name, document string) *unstructured.Unstructured {
	t.Helper()
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"document": document}}}
	obj.SetGroupVersionKind(skillGVK)
	obj.SetName(name)
	return obj
}

// call serves verb on the project shop, tail after it.
func (f *fixture) call(method, verb, tail, query string, input any) *httptest.ResponseRecorder {
	f.t.Helper()
	var body string
	if input != nil {
		raw, _ := json.Marshal(map[string]any{"input": input})
		body = string(raw)
	}
	target := "/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/" + verb
	if tail != "" {
		target += "/" + tail
	}
	if query != "" {
		target += "?" + query
	}
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: testCluster, Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version,
		Resource: verbs.ProjectsResource, Name: "shop", Verb: verb, Tail: tail,
	})
	w := httptest.NewRecorder()
	f.table.Serve(w, r.WithContext(genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})), f)
	return w
}

func result(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	var env verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("answer %d %q: %v", w.Code, w.Body.String(), err)
	}
	if w.Code != http.StatusOK || env.Error != nil {
		t.Fatalf("answer %d %+v", w.Code, env.Error)
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			t.Fatalf("result %s: %v", env.Result, err)
		}
	}
}

// failure checks the answer is an error with status.
func failure(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	var env verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error == nil || w.Code != status {
		t.Fatalf("answer %d %q, want %d with an error", w.Code, w.Body.String(), status)
	}
}

func (f *fixture) list() map[string]skillView {
	f.t.Helper()
	var out listView
	result(f.t, f.call(http.MethodGet, "skill-list", "", "", nil), &out)
	if out.CatalogDigest == "" {
		f.t.Error("the catalog has no digest")
	}
	views := map[string]skillView{}
	for _, view := range out.Skills {
		views[view.ID] = view
	}
	return views
}

func (f *fixture) skill(name string) *aiv1alpha1.Skill {
	f.t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(skillGVK)
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: name}, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		f.t.Fatal(err)
	}
	skill := &aiv1alpha1.Skill{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, skill); err != nil {
		f.t.Fatal(err)
	}
	return skill
}

func (f *fixture) uncommitted() []string {
	f.t.Helper()
	p := &appsv1alpha1.Project{}
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: "shop"}, p); err != nil {
		f.t.Fatal(err)
	}
	if p.Status.Workspace == nil {
		return nil
	}
	return p.Status.Workspace.UncommittedPaths
}

// The catalog is the platform's skills, on, and the workspace's Skills, off
// until the project turns one on.
func TestCatalog(t *testing.T) {
	f := newFixture(t, existing(t, "deploy", "---\nname: deploy\ndescription: Ship it\n---\nsteps"))
	got := f.list()
	for id, enabled := range map[string]bool{"system:grill-me": true, "system:railgrid-auth": true, "workspace:deploy": false} {
		view, ok := got[id]
		if !ok || view.Enabled != enabled || view.Editable != strings.HasPrefix(id, "workspace:") {
			t.Errorf("%s: %+v (listed %v), want enabled %v", id, view, ok, enabled)
		}
	}
	if len(got["system:railgrid-auth"].Resources) == 0 {
		t.Error("the bundled railgrid-auth skill lists no resources")
	}

	var detail detailView
	result(t, f.call(http.MethodGet, "skill-detail", "", "id="+url.QueryEscape("system:railgrid-auth"), nil), &detail)
	if detail.Instructions == "" || len(detail.Resources) == 0 || detail.Resources[0].Content != "" {
		t.Errorf("detail %+v, want instructions and resources without contents", detail)
	}
	failure(t, f.call(http.MethodGet, "skill-detail", "", "id=railgrid-auth", nil), http.StatusNotFound)
	failure(t, f.call(http.MethodGet, "skill-detail", "", "", nil), http.StatusBadRequest)
}

func notes() map[string]any {
	return map[string]any{
		"packageName": "notes", "name": "notes", "description": "Keep notes",
		"instructions": "Write notes.", "resources": []map[string]any{{"path": "docs/style.md", "content": "Be brief."}},
	}
}

// Creating a skill writes a Skill as the add-on, once the caller may, and
// turns it on for the project in its working copy.
func TestCreate(t *testing.T) {
	f := newFixture(t)
	failure(t, f.call(http.MethodPost, "skills-create", "", "", notes()), http.StatusForbidden)
	if f.skill("notes") != nil {
		t.Fatal("a Skill was written for a caller who may not")
	}
	f.reviewer.allow["create notes"] = true

	var detail detailView
	result(t, f.call(http.MethodPost, "skills-create", "", "", notes()), &detail)
	if detail.ID != "workspace:notes" || !detail.Enabled || !detail.Editable || detail.Instructions != "Write notes." ||
		len(detail.Resources) != 1 || detail.Resources[0].Content != "Be brief." {
		t.Errorf("detail %+v", detail)
	}
	skill := f.skill("notes")
	if skill == nil || !strings.Contains(skill.Spec.Document, "name: notes") || len(skill.Spec.Resources) != 1 || skill.Spec.Resources[0].Name != "docs/style.md" {
		t.Fatalf("Skill %+v", skill)
	}
	if !slices.Contains(f.uncommitted(), MetadataPath) {
		t.Errorf("uncommitted %v, want the activations", f.uncommitted())
	}
	failure(t, f.call(http.MethodPost, "skills-create", "", "", notes()), http.StatusConflict)

	bad := notes()
	bad["packageName"] = "Not/A_Name"
	failure(t, f.call(http.MethodPost, "skills-create", "", "", bad), http.StatusBadRequest)
	bad = notes()
	bad["resources"] = []map[string]any{{"path": "../escape", "content": "x"}}
	failure(t, f.call(http.MethodPost, "skills-create", "", "", bad), http.StatusBadRequest)

	f.reviewer.failed = true
	other := notes()
	other["packageName"] = "other"
	failure(t, f.call(http.MethodPost, "skills-create", "", "", other), http.StatusServiceUnavailable)
}

// An export imports as it was, under another name.
func TestExportAndImport(t *testing.T) {
	f := newFixture(t)
	f.reviewer.allow["create notes"], f.reviewer.allow["create copy"] = true, true
	result(t, f.call(http.MethodPost, "skills-create", "", "", notes()), nil)

	var export exportView
	result(t, f.call(http.MethodGet, "skill-export", "notes", "", nil), &export)
	if export.Format != exportFormat || export.Filename != "notes.json" || len(export.Files) != 2 || export.Files[0].Path != "SKILL.md" {
		t.Fatalf("export %+v", export)
	}
	files := []map[string]any{}
	for _, file := range export.Files {
		files = append(files, map[string]any{"path": file.Path, "content": file.Content})
	}
	var detail detailView
	result(t, f.call(http.MethodPost, "skills-import", "", "", map[string]any{"packageName": "copy", "format": export.Format, "files": files}), &detail)
	// Two workspace skills are named notes now: each one's ID is its Skill's.
	if detail.ID != "workspace:copy" || detail.PackagePath != "copy" || detail.Name != "notes" || detail.Instructions != "Write notes." || len(detail.Resources) != 1 || !detail.Enabled {
		t.Errorf("imported %+v", detail)
	}
	failure(t, f.call(http.MethodPost, "skills-import", "", "", map[string]any{"packageName": "x", "files": []map[string]any{{"path": "a.md", "content": "a"}}}), http.StatusBadRequest)
	failure(t, f.call(http.MethodGet, "skill-export", "system-x", "", nil), http.StatusNotFound)
}

// An update and a delete name the content they were read at; the project
// keeps using what it updated.
func TestUpdateAndDelete(t *testing.T) {
	f := newFixture(t)
	f.reviewer.allow["create notes"] = true
	var created detailView
	result(t, f.call(http.MethodPost, "skills-create", "", "", notes()), &created)

	update := notes()
	update["instructions"] = "Write shorter notes."
	update["resources"] = []map[string]any{}
	update["expectedDigest"] = "sha256:stale"
	failure(t, f.call(http.MethodPut, "skill", "notes", "", update), http.StatusConflict)
	update["expectedDigest"] = created.Digest
	failure(t, f.call(http.MethodPut, "skill", "notes", "", update), http.StatusForbidden)
	f.reviewer.allow["update notes"] = true
	failure(t, f.call(http.MethodPut, "skill", "other", "", update), http.StatusBadRequest)
	var updated detailView
	result(t, f.call(http.MethodPut, "skill", "notes", "", update), &updated)
	if updated.Instructions != "Write shorter notes." || len(updated.Resources) != 0 || !updated.Enabled {
		t.Errorf("updated %+v, want the new content, still on", updated)
	}
	var read detailView
	result(t, f.call(http.MethodGet, "skill", "notes", "", nil), &read)
	if read.Digest != updated.Digest {
		t.Errorf("read %s, updated %s", read.Digest, updated.Digest)
	}

	failure(t, f.call(http.MethodDelete, "skill", "notes", "", nil), http.StatusBadRequest)
	failure(t, f.call(http.MethodDelete, "skill", "notes", "expectedDigest="+url.QueryEscape(created.Digest), nil), http.StatusConflict)
	failure(t, f.call(http.MethodDelete, "skill", "notes", "expectedDigest="+url.QueryEscape(read.Digest), nil), http.StatusForbidden)
	f.reviewer.allow["delete notes"] = true
	result(t, f.call(http.MethodDelete, "skill", "notes", "expectedDigest="+url.QueryEscape(read.Digest), nil), nil)
	if f.skill("notes") != nil {
		t.Error("the Skill is still there")
	}
	if _, listed := f.list()["workspace:notes"]; listed {
		t.Error("the deleted skill is still listed")
	}
	failure(t, f.call(http.MethodGet, "skill", "notes", "", nil), http.StatusNotFound)
}

// A project turns a bundled skill off and a workspace one on, for the content
// it has; a Skill changed since is off again.
func TestActivation(t *testing.T) {
	f := newFixture(t, existing(t, "deploy", "---\nname: deploy\ndescription: Ship it\n---\nsteps"))
	var detail detailView
	result(t, f.call(http.MethodPost, "skills-activation", "", "", map[string]any{"id": "system:grill-me", "enabled": false}), &detail)
	if detail.Enabled || detail.ID != "system:grill-me" {
		t.Errorf("bundled %+v", detail)
	}
	result(t, f.call(http.MethodPost, "skills-activation", "", "", map[string]any{"id": "workspace:deploy", "enabled": true}), &detail)
	if !detail.Enabled {
		t.Errorf("workspace %+v", detail)
	}
	got := f.list()
	if got["system:grill-me"].Enabled || !got["workspace:deploy"].Enabled || !got["system:railgrid-auth"].Enabled {
		t.Errorf("catalog %+v", got)
	}
	failure(t, f.call(http.MethodPost, "skills-activation", "", "", map[string]any{"id": "deploy", "enabled": true}), http.StatusForbidden)

	// Someone changes the Skill: the project stops using it until it turns
	// it on again.
	changed := existing(t, "deploy", "---\nname: deploy\ndescription: Ship it\n---\nother steps")
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(skillGVK)
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: "deploy"}, current); err != nil {
		t.Fatal(err)
	}
	changed.SetResourceVersion(current.GetResourceVersion())
	if err := f.client.Update(context.Background(), changed); err != nil {
		t.Fatal(err)
	}
	if f.list()["workspace:deploy"].Enabled {
		t.Error("a changed Skill is still on")
	}
}

// Without the working copies the catalog lists, and nothing changes it.
func TestWithoutWorkingCopies(t *testing.T) {
	f := newFixture(t, existing(t, "deploy", "---\nname: deploy\ndescription: Ship it\n---\nsteps"))
	f.table = New(Options{}).Table()
	if got := f.list(); !got["system:grill-me"].Enabled || got["workspace:deploy"].Enabled {
		t.Errorf("catalog %+v", got)
	}
	failure(t, f.call(http.MethodPost, "skills-create", "", "", notes()), http.StatusNotImplemented)
	failure(t, f.call(http.MethodPost, "skills-activation", "", "", map[string]any{"id": "workspace:deploy", "enabled": true}), http.StatusNotImplemented)
}
