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

package development

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers/project"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	devsandbox "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
)

const testCluster = "ws1"

type workspace struct{ client client.Client }

func (w *workspace) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if name != testCluster {
		return nil, fmt.Errorf("workspace %s has not bound the add-on", name)
	}
	return engaged{client: w.client}, nil
}

type engaged struct {
	cluster.Cluster
	client client.Client
}

func (e engaged) GetClient() client.Client { return e.client }
func (e engaged) GetConfig() *rest.Config  { return &rest.Config{} }

// syncer is the sandbox, as the reconciler reaches it.
type syncer struct {
	calls  int
	answer devsandbox.Synced
	err    error
}

func (s *syncer) Sync(_ context.Context, _ string, _ client.Client, _ *rest.Config, p *appsv1alpha1.Project) (devsandbox.Synced, error) {
	s.calls++
	out := s.answer
	if out.Revision == 0 {
		out.Revision = uint64(p.Status.Workspace.SourceRevision)
	}
	return out, s.err
}

func newProject(t *testing.T, revision int64) *appsv1alpha1.Project {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"railgridMode": "development"})
	return &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1", Generation: 1},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Shop",
			Template:    &appsv1alpha1.ProjectTemplateSpec{Name: "application"},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: bindings.DevelopmentEnvironment,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name: bindings.DevelopmentBinding, Provider: bindings.DevelopmentProvider, Kind: appsv1alpha1.ProjectBindingKindProviderResource,
					ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{Name: "shop-dev", APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances"},
					Values:      runtime.RawExtension{Raw: raw},
				}},
			}},
		},
		Status: appsv1alpha1.ProjectStatus{Workspace: &appsv1alpha1.ProjectWorkspaceStatus{SourceRevision: revision}},
	}
}

func template() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1", "kind": "Template",
		"metadata": map[string]any{"name": "application"},
		"spec":     map[string]any{"development": map[string]any{"components": map[string]any{"web": map[string]any{"workspacePath": "web"}}}},
	}}
}

func instance(uid string) *unstructured.Unstructured {
	inst := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1", "kind": "Instance",
		"metadata": map[string]any{"name": "shop-dev", "uid": uid, "labels": map[string]any{bindings.ProjectLabel: "shop"}},
		"spec":     map[string]any{"template": "application"},
	}}
	return inst
}

func setup(t *testing.T, objects ...client.Object) (*workspace, *syncer, *Reconciler) {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{project.InstanceGVK, project.InstanceGVK.GroupVersion().WithKind("Template"), appsv1alpha1.SchemeGroupVersion.WithKind("Project")} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	w := &workspace{client: fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(objects...).
		WithStatusSubresource(&appsv1alpha1.Project{}).Build()}
	s := &syncer{}
	return w, s, &Reconciler{Syncer: s, clusters: w}
}

func (w *workspace) reconcile(t *testing.T, r *Reconciler) (reconcile.Result, error) {
	t.Helper()
	return r.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "shop"}}})
}

func (w *workspace) project(t *testing.T) *appsv1alpha1.Project {
	t.Helper()
	p := &appsv1alpha1.Project{}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: "shop"}, p); err != nil {
		t.Fatal(err)
	}
	return p
}

// The ledger's revision is synced into the sandbox once, and what the sync
// left behind (the revision, the sandbox's incarnation, the offsets) is the
// Project's status.
func TestReconcileSyncsTheRevision(t *testing.T) {
	w, s, r := setup(t, newProject(t, 3), template(), instance("inst-1"))
	s.answer = devsandbox.Synced{Instance: "shop-dev", InstanceUID: "inst-1", Offsets: map[string]uint64{"web": 2}}
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	dev := w.project(t).Status.Development
	if dev == nil || dev.SyncedRevision != 3 || dev.InstanceUID != "inst-1" || len(dev.Components) != 1 || dev.Components[0].RevisionOffset != 2 {
		t.Fatalf("status.development %+v", dev)
	}
	synced := meta.FindStatusCondition(w.project(t).Status.Conditions, appsv1alpha1.ProjectConditionDevelopmentSynced)
	if synced == nil || synced.Status != metav1.ConditionTrue {
		t.Errorf("DevelopmentSynced %+v", synced)
	}
	// Synced: nothing to do.
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 {
		t.Errorf("%d syncs, want one", s.calls)
	}
	// A new incarnation of the sandbox is synced again.
	inst := instance("inst-2")
	if err := w.client.Delete(t.Context(), instance("inst-1")); err != nil {
		t.Fatal(err)
	}
	if err := w.client.Create(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	s.answer.InstanceUID = "inst-2"
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != 2 || w.project(t).Status.Development.InstanceUID != "inst-2" {
		t.Errorf("%d syncs, development %+v", s.calls, w.project(t).Status.Development)
	}
}

// A sandbox that is not there yet is waited for on its Instance's events.
func TestReconcileWaitsForTheSandbox(t *testing.T) {
	w, s, r := setup(t, newProject(t, 3), template())
	result, err := w.reconcile(t, r)
	if err != nil || result.RequeueAfter != 0 {
		t.Fatalf("result %+v, %v", result, err)
	}
	if s.calls != 0 {
		t.Errorf("synced a sandbox that is not there")
	}
	synced := meta.FindStatusCondition(w.project(t).Status.Conditions, appsv1alpha1.ProjectConditionDevelopmentSynced)
	if synced == nil || synced.Reason != reasonProvisioning {
		t.Errorf("DevelopmentSynced %+v", synced)
	}
}

// A failed sync is recorded; a refusal waits for the next change, anything
// else is retried.
func TestReconcileRecordsAFailedSync(t *testing.T) {
	w, s, r := setup(t, newProject(t, 3), template(), instance("inst-1"))
	s.answer = devsandbox.Synced{Instance: "shop-dev", InstanceUID: "inst-1"}
	s.err = errors.New("the agent crashed")
	if _, err := w.reconcile(t, r); err == nil {
		t.Fatal("a failed sync was not retried")
	}
	dev := w.project(t).Status.Development
	if dev == nil || dev.LastSyncError == "" || dev.SyncedRevision != 0 {
		t.Errorf("status.development %+v", dev)
	}
	// Then it lands: the error goes.
	s.err = nil
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if dev := w.project(t).Status.Development; dev.LastSyncError != "" || dev.SyncedRevision != 3 {
		t.Errorf("status.development %+v", dev)
	}
}

// A project never written, or with no Template, has nothing to sync.
func TestReconcileSkips(t *testing.T) {
	w, s, r := setup(t, newProject(t, 0), template(), instance("inst-1"))
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != 0 || w.project(t).Status.Development != nil {
		t.Errorf("a working copy never written was synced")
	}
}

func TestMergeOffsetsNeverLowers(t *testing.T) {
	got := mergeOffsets([]appsv1alpha1.ProjectDevelopmentComponentStatus{{Name: "api", RevisionOffset: 5}}, map[string]uint64{"api": 2, "web": 1})
	if len(got) != 2 || got[0].Name != "api" || got[0].RevisionOffset != 5 || got[1].RevisionOffset != 1 {
		t.Errorf("merged %+v", got)
	}
}

// A sync that failed before reaching the sandbox keeps the recorded offsets;
// a refused revision is not sent again until the working copy changes or a
// sync is asked for, and an asked-for sync is answered in status.
func TestReconcileKeepsOffsetsAndRefusals(t *testing.T) {
	p := newProject(t, 3)
	p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Instance: "shop-dev", InstanceUID: "inst-1", SyncedRevision: 2,
		Components: []appsv1alpha1.ProjectDevelopmentComponentStatus{{Name: "web", RevisionOffset: 4}}}
	w, s, r := setup(t, p, template(), instance("inst-1"))
	s.err = devsandbox.ErrRevisionChanged
	if _, err := w.reconcile(t, r); !errors.Is(err, devsandbox.ErrRevisionChanged) {
		t.Fatalf("expected ErrRevisionChanged for backoff retry, got %v", err)
	}
	if dev := w.project(t).Status.Development; dev.InstanceUID != "inst-1" || len(dev.Components) != 1 || dev.Components[0].RevisionOffset != 4 || dev.LastSyncError != "" {
		t.Fatalf("an early ErrRevisionChanged failure mutated status.development: %+v", dev)
	}

	s.err = fmt.Errorf("component web: %w", devsandbox.ErrRefused)
	s.answer = devsandbox.Synced{Instance: "shop-dev", InstanceUID: "inst-1"}
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if dev := w.project(t).Status.Development; dev.RefusedRevision != 3 {
		t.Fatalf("status.development %+v", dev)
	}
	calls := s.calls
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != calls {
		t.Fatal("a refused revision was sent again")
	}

	current := w.project(t)
	current.Annotations = map[string]string{appsv1alpha1.ProjectSyncRequestAnnotation: "token-1"}
	if err := w.client.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	s.err = nil
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if dev := w.project(t).Status.Development; s.calls != calls+1 || dev.ObservedSyncRequest != "token-1" || dev.SyncedRevision != 3 || dev.RefusedRevision != 0 {
		t.Errorf("%d syncs, status.development %+v", s.calls, dev)
	}
}

// A project whose Template is not in the catalog can have no sandbox: it is
// reported, and nothing is retried until it changes. A read that fails is
// retried, not reported as no sandbox.
func TestReconcileTellsNoSandboxFromAFailedRead(t *testing.T) {
	w, s, r := setup(t, newProject(t, 3))
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	synced := meta.FindStatusCondition(w.project(t).Status.Conditions, appsv1alpha1.ProjectConditionDevelopmentSynced)
	if synced == nil || synced.Reason != reasonNoSandbox || s.calls != 0 {
		t.Errorf("DevelopmentSynced %+v", synced)
	}

	failing := &workspace{client: interceptor.NewClient(w.client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == "Template" {
				return errors.New("the export's virtual workspace is restarting")
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})}
	r.clusters = failing
	if _, err := failing.reconcile(t, r); err == nil {
		t.Error("a failed read was not retried")
	}
}

func TestSourceWorkspaceFanOutAndRevisionAdvance(t *testing.T) {
	web := newProject(t, 2)
	web.Name = "web"
	web.UID = "uid-web"
	web.Spec.SourceWorkspaceRef = "sws-mono-main"
	web.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{
		RepositoryRef: "mono",
		Branch:        "main",
		Path:          "apps/web",
		IncludePaths:  []string{"packages/ui/**"},
	}

	admin := newProject(t, 2)
	admin.Name = "admin"
	admin.UID = "uid-admin"
	admin.Spec.SourceWorkspaceRef = "sws-mono-main"
	admin.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{
		RepositoryRef: "mono",
		Branch:        "main",
		Path:          "apps/admin",
		IncludePaths:  []string{"packages/ui/**"},
	}

	api := newProject(t, 2)
	api.Name = "api"
	api.UID = "uid-api"
	api.Spec.SourceWorkspaceRef = "sws-mono-main"
	api.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{
		RepositoryRef: "mono",
		Branch:        "main",
		Path:          "apps/api",
	}

	web.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Instance: "shop-dev", InstanceUID: "inst-1", SyncedRevision: 4}
	admin.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Instance: "admin-dev", InstanceUID: "inst-2", SyncedRevision: 4}
	api.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Instance: "api-dev", InstanceUID: "inst-3", SyncedRevision: 4}

	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-mono-main", UID: "sws-uid-1"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main"},
		Status: appsv1alpha1.SourceWorkspaceStatus{
			SourceRevision:   5,
			AttachedProjects: []string{"web", "admin", "api"},
			LastChangedPaths: []string{"packages/ui/src/Button.tsx"},
		},
	}

	w, _, _ := setup(t, web, admin, api, sw, template(), instance("inst-1"))
	reqs := projectsAffectedBySourceWorkspace(t.Context(), w.client, sw)
	var got []string
	for _, r := range reqs {
		got = append(got, r.Name)
	}
	if len(got) != 2 || (got[0] != "web" && got[1] != "web") || (got[0] != "admin" && got[1] != "admin") {
		t.Fatalf("shared includePath fan-out got %v, want [web admin]", got)
	}

	// Root lockfile affects ALL attached projects (including api).
	sw.Status.LastChangedPaths = []string{"pnpm-lock.yaml"}
	reqs = projectsAffectedBySourceWorkspace(t.Context(), w.client, sw)
	if len(reqs) != 3 {
		t.Fatalf("root lockfile fan-out got %d projects, want 3", len(reqs))
	}

	// Subpath-only edit in apps/web affects only web.
	sw.Status.LastChangedPaths = []string{"apps/web/src/App.tsx"}
	reqs = projectsAffectedBySourceWorkspace(t.Context(), w.client, sw)
	if len(reqs) != 1 || reqs[0].Name != "web" {
		t.Fatalf("apps/web fan-out got %+v, want [web]", reqs)
	}

	// Reconcile picks up SourceWorkspace.Status.SourceRevision even when
	// Project.Status.Workspace.SourceRevision is unchanged.
	web.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Instance: "shop-dev", InstanceUID: "inst-1", SyncedRevision: 2}
	w2, s2, r2 := setup(t, web, sw, template(), instance("inst-1"))
	s2.answer = devsandbox.Synced{Revision: 5, Instance: "shop-dev", InstanceUID: "inst-1"}
	if _, err := r2.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "web"}}}); err != nil {
		t.Fatal(err)
	}
	if s2.calls != 1 {
		t.Fatalf("expected Reconcile to sync on SourceWorkspace revision advance, got %d calls", s2.calls)
	}
	updated := &appsv1alpha1.Project{}
	if err := w2.client.Get(t.Context(), types.NamespacedName{Name: "web"}, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Development.SyncedRevision != 5 {
		t.Fatalf("expected SyncedRevision=5, got %d", updated.Status.Development.SyncedRevision)
	}

	// Skipped revisions (SourceRevision > SyncedRevision+1) bypass LastChangedPaths filtering.
	sw.Status.SourceRevision = 10
	sw.Status.LastChangedPaths = []string{"apps/api/main.go"}
	w3, _, _ := setup(t, updated, admin, api, sw, template(), instance("inst-1"))
	reqs = projectsAffectedBySourceWorkspace(t.Context(), w3.client, sw)
	if len(reqs) != 3 {
		t.Fatalf("expected skipped revisions to bypass LastChangedPaths filter and enqueue all 3 projects, got %d", len(reqs))
	}

	// When SourceWorkspaceRef is explicitly set to sws-A, stale AttachedProjects on sws-B must not match.
	webOther := web.DeepCopy()
	webOther.Spec.SourceWorkspaceRef = "sws-other"
	if projectMatchesSourceWorkspace(webOther, sw, map[string]bool{"web": true}, nil) {
		t.Fatal("expected projectMatchesSourceWorkspace to ignore AttachedProjects when SourceWorkspaceRef points elsewhere")
	}

	// Empty Branch hashes default branch ("main" / repo.status.defaultBranch), not "HEAD".
	emptyBranchProj := newProject(t, 2)
	emptyBranchProj.Name = "empty-br"
	emptyBranchProj.Spec.SourceWorkspaceRef = ""
	emptyBranchProj.Spec.Repository = &appsv1alpha1.ProjectRepositoryBinding{
		RepositoryRef: "mono",
		Branch:        "",
		Path:          "apps/web",
	}
	mainSWName := appsv1alpha1.SourceWorkspaceName("mono", "main")
	mainSW := &appsv1alpha1.SourceWorkspace{ObjectMeta: metav1.ObjectMeta{Name: mainSWName}, Spec: appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "main"}}
	headSW := &appsv1alpha1.SourceWorkspace{ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.SourceWorkspaceName("mono", "")}, Spec: appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono"}}
	if !projectMatchesSourceWorkspace(emptyBranchProj, mainSW, nil, nil) {
		t.Fatalf("expected empty branch project to match default 'main' SourceWorkspace %s", mainSWName)
	}
	if projectMatchesSourceWorkspace(emptyBranchProj, headSW, nil, nil) {
		t.Fatal("empty branch project must not match SourceWorkspace hashed with 'HEAD'")
	}
	masterRepo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1",
		"kind":       "Repository",
		"metadata":   map[string]any{"name": "mono"},
		"status":     map[string]any{"defaultBranch": "master"},
	}}
	masterSW := &appsv1alpha1.SourceWorkspace{ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.SourceWorkspaceName("mono", "master")}, Spec: appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "mono", Branch: "master"}}
	if !projectMatchesSourceWorkspace(emptyBranchProj, masterSW, nil, masterRepo) {
		t.Fatal("expected empty branch project to match repo status.defaultBranch 'master' SourceWorkspace")
	}
}

func TestReconcileResyncsOnSpecChange(t *testing.T) {
	p := newProject(t, 3)
	p.Spec.Development = &appsv1alpha1.ProjectDevelopmentSpec{StartCommand: "npm run dev"}
	w, s, r := setup(t, p, template(), instance("inst-1"))
	s.answer = devsandbox.Synced{Instance: "shop-dev", InstanceUID: "inst-1", Revision: 3}
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 {
		t.Fatalf("expected 1 initial sync, got %d", s.calls)
	}
	// Unchanged spec & revision: no sync.
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 {
		t.Fatalf("expected no re-sync on unchanged spec, got %d", s.calls)
	}
	// Modify Spec.Development.StartCommand without bumping SourceRevision: must re-sync!
	cur := w.project(t)
	cur.Spec.Development.StartCommand = "pnpm --filter web dev"
	if err := w.client.Update(t.Context(), cur); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != 2 {
		t.Fatalf("expected re-sync after Spec.Development change, got %d", s.calls)
	}

	// After a controller restart while RefusedRevision == revision (SyncedRevision == 0),
	// bumping Generation via a spec fix must unblock the refused revision.
	refusedProj := newProject(t, 3)
	refusedProj.Name = "shop"
	refusedProj.Generation = 2
	refusedProj.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{
		Instance:        "shop-dev",
		InstanceUID:     "inst-1",
		SyncedRevision:  0,
		RefusedRevision: 3,
	}
	meta.SetStatusCondition(&refusedProj.Status.Conditions, metav1.Condition{
		Type:               appsv1alpha1.ProjectConditionDevelopmentSynced,
		Status:             metav1.ConditionFalse,
		Reason:             reasonRefused,
		ObservedGeneration: 1,
	})
	w2, s2, r2 := setup(t, refusedProj, template(), instance("inst-1"))
	s2.answer = devsandbox.Synced{Instance: "shop-dev", InstanceUID: "inst-1", Revision: 3}
	if _, err := w2.reconcile(t, r2); err != nil {
		t.Fatal(err)
	}
	if s2.calls != 1 {
		t.Fatalf("expected fresh reconciler to unblock RefusedRevision when ObservedGeneration < Generation, got %d calls", s2.calls)
	}
}

func TestDevelopmentSpecDigestIncludesSourceWorkspaceRef(t *testing.T) {
	p1 := newProject(t, 3)
	p1.Spec.SourceWorkspaceRef = "sws-alpha"
	p2 := p1.DeepCopy()
	p2.Spec.SourceWorkspaceRef = "sws-beta"
	if developmentSpecDigest(p1) == developmentSpecDigest(p2) {
		t.Fatal("expected developmentSpecDigest to change when SourceWorkspaceRef changes")
	}

	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-beta", UID: "sws-uid-beta"},
		Status:     appsv1alpha1.SourceWorkspaceStatus{SourceRevision: 1},
	}
	w, s, r := setup(t, p1, sw, template(), instance("inst-1"))
	s.answer = devsandbox.Synced{Instance: "shop-dev", InstanceUID: "inst-1", Revision: 3}
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 {
		t.Fatalf("expected 1 initial sync, got %d", s.calls)
	}
	cur := w.project(t)
	cur.Spec.SourceWorkspaceRef = "sws-beta"
	if err := w.client.Update(t.Context(), cur); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcile(t, r); err != nil {
		t.Fatal(err)
	}
	if s.calls != 2 {
		t.Fatalf("expected resync after SourceWorkspaceRef switch to lower revision, got %d calls", s.calls)
	}
}

func TestSourceWorkspacePredicateFiltersTimestampTicks(t *testing.T) {
	pred := sourceWorkspacePredicate()
	base := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-mono", Generation: 1},
		Status: appsv1alpha1.SourceWorkspaceStatus{
			SourceRevision:   4,
			AttachedProjects: []string{"web"},
			LastChangedPaths: []string{"apps/web/index.ts"},
		},
	}
	tickOnly := base.DeepCopy()
	now := metav1.Now()
	tickOnly.Status.LastSyncTime = &now
	if pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: tickOnly}) {
		t.Fatal("expected timestamp-only SourceWorkspace status tick to be filtered out")
	}

	revBump := base.DeepCopy()
	revBump.Status.SourceRevision = 5
	if !pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: revBump}) {
		t.Fatal("expected SourceRevision advance to pass predicate")
	}

	attachChange := base.DeepCopy()
	attachChange.Status.AttachedProjects = []string{"web", "api"}
	if !pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: attachChange}) {
		t.Fatal("expected AttachedProjects change to pass predicate")
	}

	pathChange := base.DeepCopy()
	pathChange.Status.LastChangedPaths = []string{"packages/ui/Button.tsx"}
	if !pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: pathChange}) {
		t.Fatal("expected LastChangedPaths change to pass predicate")
	}
}

func TestPartialRevisionChangedPreservesOffsetsAndInstanceUID(t *testing.T) {
	p := newProject(t, 5)
	p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{
		Instance:       "shop-dev",
		InstanceUID:    "inst-1",
		SyncedRevision: 2,
	}
	w, s, r := setup(t, p, template(), instance("inst-1"))
	s.answer = devsandbox.Synced{
		Instance:    "shop-dev",
		InstanceUID: "inst-1",
		Offsets:     map[string]uint64{"api": 7},
	}
	s.err = fmt.Errorf("component web failed: %w", devsandbox.ErrRevisionChanged)
	if _, err := w.reconcile(t, r); !errors.Is(err, devsandbox.ErrRevisionChanged) {
		t.Fatalf("expected ErrRevisionChanged, got %v", err)
	}
	dev := w.project(t).Status.Development
	if dev == nil || dev.InstanceUID != "inst-1" || len(dev.Components) != 1 || dev.Components[0].Name != "api" || dev.Components[0].RevisionOffset != 7 {
		t.Fatalf("expected partial offsets/instanceUID preserved, got %+v", dev)
	}
	if dev.LastSyncError != "" || dev.SyncedRevision != 2 {
		t.Fatalf("expected LastSyncError empty and SyncedRevision unchanged, got %+v", dev)
	}
}
