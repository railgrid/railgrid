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

package addon

import (
	"context"
	"errors"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/dbprovision"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// TestFinalizerIsAddedFirst checks that the finalizer is persisted before the
// first Job, the first thing that reaches kcp, is created.
func TestFinalizerIsAddedFirst(t *testing.T) {
	addon := testAddon("edges")
	addon.Finalizers = nil
	h := newHarness(t, addon)
	h.reconcile("edges")
	if len(h.writes) == 0 || h.writes[0] != "update PlatformAddon/edges" {
		t.Fatalf("the finalizer was not the first write: %v", h.writes)
	}
	if !controllerutil.ContainsFinalizer(h.addon("edges"), operatorv1alpha1.Finalizer) {
		t.Fatal("no finalizer")
	}
}

// deleteAddon deletes the add-on as the API server does with a finalizer on
// it: it is marked, not removed.
func (h *harness) deleteAddon(name string) {
	h.t.Helper()
	if err := h.client.Delete(h.t.Context(), h.addon(name)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) withRecorder() *events.FakeRecorder {
	recorder := events.NewFakeRecorder(10)
	h.reconciler.WithRecorder(recorder)
	return recorder
}

func (h *harness) gone(name string) bool {
	h.t.Helper()
	return !h.exists(name, &operatorv1alpha1.PlatformAddon{})
}

// TestDeletionUnpublishesAndRetains checks that deleting an add-on has kcp
// unpublish it before the PlatformAddon goes, and that what is retained is
// said.
func TestDeletionUnpublishesAndRetains(t *testing.T) {
	h := newHarness(t, customWithDatabase())
	recorder := h.withRecorder()
	h.reconcile("my-addon")
	h.finish(h.oneJob(componentDatabase), batchv1.JobComplete)
	h.reconcile("my-addon")
	h.completeInit("my-addon")
	h.reconcile("my-addon")

	h.deleteAddon("my-addon")
	h.reconcile("my-addon")
	if len(h.kcp.unpublished) != 1 || h.kcp.unpublished[0] != "root:railgrid:system:addons:my-addon" {
		t.Fatalf("unpublished %v", h.kcp.unpublished)
	}
	if !h.gone("my-addon") {
		t.Fatal("the PlatformAddon was not released")
	}
	event := <-recorder.Events
	if !strings.Contains(event, ReasonUnpublished) || !strings.Contains(event, "railgrid_my_addon") || !strings.Contains(event, "Retained") {
		t.Fatalf("event %q does not say what was retained", event)
	}
}

// TestDeletionIsRetriedWhileKCPFails checks that a kcp that does not answer
// keeps the finalizer.
func TestDeletionIsRetriedWhileKCPFails(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	recorder := h.withRecorder()
	h.install("edges")
	h.kcp.unpublishErr = errors.New("connection refused")
	h.deleteAddon("edges")
	if _, err := h.reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: testNamespace, Name: "edges"}}); err == nil {
		t.Fatal("a failed unpublish is not an error")
	}
	if h.gone("edges") {
		t.Fatal("released although kcp did not unpublish the add-on")
	}
	if event := <-recorder.Events; !strings.Contains(event, ReasonUnpublishFailed) {
		t.Fatalf("event %q", event)
	}

	h.kcp.unpublishErr = nil
	h.reconcile("edges")
	if !h.gone("edges") {
		t.Fatal("not released once kcp answered")
	}
}

// TestDeletionWithoutKCP checks the cases the finalizer is released without
// kcp: the Platform is gone, or is being deleted and its admin kubeconfig is
// gone, or kcp never ran for an add-on that was never initialized. A Platform
// that is there without its kubeconfig (not yet, or a Secret being rotated)
// is waited for once the add-on was initialized.
func TestDeletionWithoutKCP(t *testing.T) {
	removeAdminKubeconfig := func(h *harness) {
		if err := h.client.Delete(h.t.Context(), secret("railgrid-kcp-admin-kubeconfig", nil)); err != nil {
			h.t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name     string
		initDone bool
		mutate   func(h *harness)
		released bool
	}{
		{name: "Platform gone", initDone: true, released: true, mutate: func(h *harness) {
			if err := h.client.Delete(h.t.Context(), platform()); err != nil {
				h.t.Fatal(err)
			}
		}},
		// Rotated, re-applied: kcp is still there.
		{name: "admin kubeconfig gone, Platform there", initDone: true, mutate: removeAdminKubeconfig},
		{name: "admin kubeconfig gone with a Platform being deleted", initDone: true, released: true, mutate: func(h *harness) {
			removeAdminKubeconfig(h)
			p := &operatorv1alpha1.Platform{}
			h.get(testPlatform, p)
			p.Finalizers = []string{operatorv1alpha1.Finalizer}
			if err := h.client.Update(h.t.Context(), p); err != nil {
				h.t.Fatal(err)
			}
			if err := h.client.Delete(h.t.Context(), p); err != nil {
				h.t.Fatal(err)
			}
		}},
		{name: "never initialized, no kcp", released: true, mutate: func(h *harness) {
			p := &operatorv1alpha1.Platform{}
			h.get(testPlatform, p)
			p.Status.KCP = nil
			if err := h.client.Update(h.t.Context(), p); err != nil {
				h.t.Fatal(err)
			}
		}},
		// A Secret that is missing while the Platform reports kcp says
		// nothing about what init wrote there.
		{name: "never initialized, admin kubeconfig gone, Platform there", mutate: removeAdminKubeconfig},
		{name: "initialized, kcp not reported", initDone: true, mutate: func(h *harness) {
			p := &operatorv1alpha1.Platform{}
			h.get(testPlatform, p)
			p.Status.KCP = nil
			if err := h.client.Update(h.t.Context(), p); err != nil {
				h.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, testAddon("edges"))
			if tc.initDone {
				h.install("edges")
			}
			tc.mutate(h)
			h.deleteAddon("edges")
			_, err := h.reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: testNamespace, Name: "edges"}})
			if tc.released {
				if err != nil || !h.gone("edges") {
					t.Fatalf("not released: %v", err)
				}
				if len(h.kcp.unpublished) != 0 {
					t.Fatalf("kcp was asked to unpublish: %v", h.kcp.unpublished)
				}
				return
			}
			if err == nil || h.gone("edges") {
				t.Fatalf("released without kcp's word: %v", err)
			}
		})
	}
}

// TestWorkspaceLostAfterInit checks that the recheck of kcp notices a
// workspace that went after init, and that init runs again once it is back.
func TestWorkspaceLostAfterInit(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.install("edges")
	first := h.oneJob(componentInit).Name
	hash := h.addon("edges").Status.InitHash

	// An answer that does not say the workspace is gone (Forbidden, a
	// phase, an Addon not served) takes nothing from an initialized add-on.
	h.now = h.now.Add(workspaceRecheck)
	h.kcp.ready, h.kcp.missing = false, "workspace root:railgrid:system:addons:edges is not Ready yet"
	if result := h.reconcile("edges"); result.RequeueAfter != workspaceRecheck {
		t.Fatalf("got %v", result)
	}
	h.wantCondition("edges", operatorv1alpha1.ConditionReady, metav1.ConditionTrue, resources.ReasonReady)
	if h.addon("edges").Status.InitHash != hash || len(h.jobs(componentInit)) != 1 {
		t.Fatal("an answer that does not say the workspace is gone cleared the record of init")
	}

	// kcp saying it is gone does, at the next recheck.
	h.now = h.now.Add(workspaceRecheck)
	h.kcp.gone, h.kcp.missing = true, "kcp has no workspace root:railgrid:system:addons:edges"
	if result := h.reconcile("edges"); result.RequeueAfter != workspacePoll {
		t.Fatalf("got %v", result)
	}
	condition := h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionFalse, ReasonWorkspaceNotReady)
	if !strings.Contains(condition.Message, "init runs again") {
		t.Fatalf("message %q", condition.Message)
	}
	if h.addon("edges").Status.InitHash != "" || len(h.jobs(componentInit)) != 0 {
		t.Fatal("the record of an init into a workspace that is gone was kept")
	}
	// The server that runs keeps running.
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionTrue, ReasonAvailable)

	h.kcp.ready, h.kcp.gone = true, false
	h.reconcile("edges")
	if job := h.oneJob(componentInit); job.Name != first {
		t.Fatalf("init Job %s, want %s run again for the same inputs", job.Name, first)
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)

	// kcp not answering does not take an initialized add-on down.
	h.completeInit("edges")
	h.reconcile("edges")
	h.now = h.now.Add(workspaceRecheck)
	h.kcp.err = errors.New("connection refused")
	if result := h.reconcile("edges"); result.RequeueAfter != workspaceRecheck {
		t.Fatalf("got %v", result)
	}
	h.wantCondition("edges", operatorv1alpha1.ConditionReady, metav1.ConditionTrue, resources.ReasonReady)
}

// TestForeignJobIsNotTrusted checks that a Job under the add-on's Job name
// that the add-on does not own is reported, not read as its own.
func TestForeignJobIsNotTrusted(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.reconcile("edges")
	job := h.oneJob(componentInit)
	job.OwnerReferences = nil
	if err := h.client.Update(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	h.finish(job, batchv1.JobComplete)
	h.writeKubeconfig("edges", "server-kubeconfig")
	if _, err := h.reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: testNamespace, Name: "edges"}}); err == nil || !strings.Contains(err.Error(), "is not PlatformAddon edges's") {
		t.Fatalf("got %v", err)
	}
	if h.addon("edges").Status.InitHash != "" {
		t.Fatal("a Job the add-on does not own initialized it")
	}
}

// TestExistingDatabaseSecretIsAdopted checks that a database Secret that was
// there before the add-on becomes the add-on's.
func TestExistingDatabaseSecretIsAdopted(t *testing.T) {
	h := newHarness(t, customWithDatabase(), secret("railgrid-addon-my-addon-database", map[string]string{dbprovision.PasswordKey: "kept"}))
	h.reconcile("my-addon")
	own := &corev1.Secret{}
	h.get("railgrid-addon-my-addon-database", own)
	if !metav1.IsControlledBy(own, h.addon("my-addon")) {
		t.Fatal("the existing database Secret was not adopted")
	}
	if string(own.Data[dbprovision.PasswordKey]) != "kept" {
		t.Fatal("the password was replaced")
	}

	// One another controller holds stays its own, and is used.
	theirs := secret("railgrid-addon-my-addon-database", map[string]string{dbprovision.PasswordKey: "theirs"})
	theirs.OwnerReferences = []metav1.OwnerReference{{APIVersion: "external-secrets.io/v1", Kind: "ExternalSecret", Name: "db", UID: "es-uid", Controller: ptr.To(true)}}
	h = newHarness(t, customWithDatabase(), theirs)
	h.reconcile("my-addon")
	h.get("railgrid-addon-my-addon-database", own)
	if controller := metav1.GetControllerOf(own); controller == nil || controller.UID != "es-uid" {
		t.Fatalf("the Secret's controller is %v", controller)
	}
	h.wantCondition("my-addon", operatorv1alpha1.PlatformAddonConditionDatabaseReady, metav1.ConditionFalse, ReasonDatabaseProvisioning)
}

// TestRouteGoesWhenTheListenerDoes checks that an add-on whose entry loses
// its public listener (spec.custom on an add-on of the catalog) loses its
// route as well.
func TestRouteGoesWhenTheListenerDoes(t *testing.T) {
	addon := testAddon("agents", func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "agents-db", Key: "url"}
	})
	h := newHarness(t, addon, availableAddon("edges"), availableAddon("ai"), secret("agents-db", map[string]string{"url": "postgres://x"}))
	h.reconcile("agents")
	h.completeInit("agents")
	h.reconcile("agents")
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(resources.HTTPRouteGVK)
	if !h.exists(resources.AddonRouteName(addon), route) {
		t.Fatal("no route to begin with")
	}

	changed := h.addon("agents")
	changed.Spec.Image = "example.com/agents:mine"
	changed.Spec.Custom = &operatorv1alpha1.CustomAddon{Port: 8080, Database: true, DatabaseEnv: "DATABASE_URL"}
	changed.Generation++
	if err := h.client.Update(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	h.reconcile("agents")
	h.completeInit("agents")
	h.reconcile("agents")
	if h.exists(resources.AddonRouteName(addon), route) {
		t.Fatal("the route outlived the listener")
	}
}

// TestUnpublish checks what Unpublish does in the add-on's workspace: the
// Addon keeps everything but its export and UI, and the server's identity
// goes, while what is not the server's stays.
func TestUnpublish(t *testing.T) {
	object := func(apiVersion, kind, namespace, name string, fields map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
		for k, v := range fields {
			u.Object[k] = v
		}
		u.SetNamespace(namespace)
		u.SetName(name)
		return u
	}
	addon := object("extensions.railgrid.ai/v1alpha1", "Addon", "", "edges", map[string]any{"spec": map[string]any{
		"displayName": "Edges",
		"export":      map[string]any{"name": "edges.railgrid.ai"},
		"ui":          map[string]any{"group": "edges.railgrid.ai", "version": "v1alpha1"},
	}})
	token := object("v1", "Secret", "default", "edges-token", map[string]any{"type": "kubernetes.io/service-account-token"})
	token.SetAnnotations(map[string]string{"kubernetes.io/service-account.name": "edges"})
	account := object("v1", "ServiceAccount", "default", "edges", nil)
	binding := object("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "edges", map[string]any{
		"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "edges", "namespace": "default"}},
	})
	other := object("v1", "ServiceAccount", "default", "someone-else", nil)

	c := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		addonGVR: "AddonList", clusterRoleBindingGVR: "ClusterRoleBindingList",
	}, addon, token, account, binding, other)
	only := func(string) (dynamic.Interface, error) { return c, nil }
	if err := unpublish(context.Background(), only, "root:railgrid:system:addons:edges"); err != nil {
		t.Fatal(err)
	}

	got, err := c.Resource(addonGVR).Get(context.Background(), "edges", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	spec, _, _ := unstructured.NestedMap(got.Object, "spec")
	if _, has := spec["export"]; has || spec["ui"] != nil || spec["displayName"] != "Edges" {
		t.Fatalf("Addon spec %v", spec)
	}
	for gvr, key := range map[schema.GroupVersionResource][2]string{
		secretGVR: {"default", "edges-token"}, serviceAccountGVR: {"default", "edges"}, clusterRoleBindingGVR: {"", "edges"},
	} {
		if _, err := c.Resource(gvr).Namespace(key[0]).Get(context.Background(), key[1], metav1.GetOptions{}); err == nil {
			t.Errorf("%s %s/%s is still there", gvr.Resource, key[0], key[1])
		}
	}
	if _, err := c.Resource(serviceAccountGVR).Namespace("default").Get(context.Background(), "someone-else", metav1.GetOptions{}); err != nil {
		t.Error("a ServiceAccount that is not the server's was deleted")
	}

	// A second run, and a workspace without an Addon, have nothing to do.
	if err := unpublish(context.Background(), only, "root:railgrid:system:addons:edges"); err != nil {
		t.Fatal(err)
	}
	if err := unpublish(context.Background(), only, "root:railgrid:system:addons:missing"); err != nil {
		t.Fatal(err)
	}
}

// TestUnpublishTellsForbiddenApart checks that a Forbidden from the add-on's
// workspace is nothing to undo only when a parent says the workspace is not
// there, and an error to retry otherwise.
func TestUnpublishTellsForbiddenApart(t *testing.T) {
	forbidding := func() *dynamicfake.FakeDynamicClient {
		c := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
		c.PrependReactor("*", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "", errors.New("access denied"))
		})
		return c
	}
	workspaceObject := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "tenancy.kcp.io/v1alpha1", "kind": "Workspace", "metadata": map[string]any{"name": "edges"},
	}}
	for _, tc := range []struct {
		name    string
		parent  *dynamicfake.FakeDynamicClient
		wantErr bool
	}{
		{name: "parent says it is not there", parent: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{workspaceGVR: "WorkspaceList"})},
		{name: "parent has it", parent: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{workspaceGVR: "WorkspaceList"}, workspaceObject), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients := func(workspace string) (dynamic.Interface, error) {
				if workspace == "root:railgrid:system:addons" {
					return tc.parent, nil
				}
				return forbidding(), nil
			}
			err := unpublish(context.Background(), clients, "root:railgrid:system:addons:edges")
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want an error: %v", err, tc.wantErr)
			}
		})
	}
}

// TestWorkspaceStateIsGoneOnlyOnNotFound checks that only a NotFound of the
// Workspace from its parent says the workspace is gone; a Forbidden does not.
func TestWorkspaceStateIsGoneOnlyOnNotFound(t *testing.T) {
	forbidding := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	forbidding.PrependReactor("*", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "", errors.New("access denied"))
	})
	empty := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{workspaceGVR: "WorkspaceList"})
	for name, tc := range map[string]struct {
		parent dynamic.Interface
		want   WorkspaceState
	}{
		"NotFound":  {parent: empty, want: WorkspaceGone},
		"Forbidden": {parent: forbidding, want: WorkspaceNotReady},
	} {
		t.Run(name, func(t *testing.T) {
			state, _, err := workspaceState(context.Background(), func(string) (dynamic.Interface, error) { return tc.parent, nil }, "root:railgrid:system:addons:edges")
			if err != nil || state != tc.want {
				t.Fatalf("state %v, err %v; want %v", state, err, tc.want)
			}
		})
	}
}
