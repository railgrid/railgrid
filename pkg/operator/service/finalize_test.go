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

package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/kcpadmin"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

func (h *harness) delete(name string) {
	h.t.Helper()
	service := &operatorv1alpha1.PlatformService{}
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: name}, service); err != nil {
		h.t.Fatal(err)
	}
	if err := h.client.Delete(context.Background(), service); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) gone(name string) bool {
	h.t.Helper()
	err := h.client.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: name}, &operatorv1alpha1.PlatformService{})
	if err != nil && !apierrors.IsNotFound(err) {
		h.t.Fatal(err)
	}
	return apierrors.IsNotFound(err)
}

func (h *harness) reconcileErr(name string) (ctrl.Result, error) {
	return h.reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: testNamespace, Name: name}})
}

func TestServiceFinalizerIsAddedBeforeTheWorkspace(t *testing.T) {
	h := newHarness(t, switchboard(), platform(metav1.ConditionTrue), adminKubeconfigSecret(t))
	result, service := h.reconcile("switchboard")
	if !controllerutil.ContainsFinalizer(service, operatorv1alpha1.Finalizer) {
		t.Fatal("no finalizer")
	}
	// A steady pass asks for the recheck of kcp.
	if result.RequeueAfter != workspaceRecheck {
		t.Fatalf("result = %+v, want the recheck after %s", result, workspaceRecheck)
	}
}

func TestServiceDeletionRetainsByDefault(t *testing.T) {
	h := newHarness(t, switchboard(), platform(metav1.ConditionTrue), adminKubeconfigSecret(t))
	h.reconcile("switchboard")
	h.delete("switchboard")
	if _, err := h.reconcileErr("switchboard"); err != nil {
		t.Fatal(err)
	}
	if !h.gone("switchboard") || len(h.kcp.deleted) != 0 {
		t.Fatalf("Retain: gone %v, deleted %v", h.gone("switchboard"), h.kcp.deleted)
	}
}

func TestServiceDeletionPolicyDelete(t *testing.T) {
	service := switchboard()
	service.Spec.DeletionPolicy = operatorv1alpha1.ServiceDeletionPolicyDelete
	h := newHarness(t, service, platform(metav1.ConditionTrue), adminKubeconfigSecret(t))
	h.reconcile("switchboard")
	h.delete("switchboard")

	// kcp refusing is retried and reported.
	h.kcp.deleteErr = errors.New("connection refused")
	if _, err := h.reconcileErr("switchboard"); err == nil {
		t.Fatal("a failed delete is not an error")
	}
	// The hub is still removing it: polled, and said.
	h.kcp.deleteErr = nil
	result, err := h.reconcileErr("switchboard")
	if err != nil || result.RequeueAfter != workspacePoll {
		t.Fatalf("result %+v, err %v", result, err)
	}
	got := &operatorv1alpha1.PlatformService{}
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: "switchboard"}, got); err != nil {
		t.Fatal(err)
	}
	if c := meta.FindStatusCondition(got.Status.Conditions, operatorv1alpha1.PlatformServiceConditionWorkspaceReady); c == nil || c.Reason != ReasonWorkspaceDeleting {
		t.Fatalf("WorkspaceReady = %+v", c)
	}
	if want := "switchboard for " + testNamespace + "/switchboard"; h.kcp.deleted[len(h.kcp.deleted)-1] != want {
		t.Fatalf("deleted %v, want %s", h.kcp.deleted, want)
	}

	h.kcp.deleteDone = true
	if _, err := h.reconcileErr("switchboard"); err != nil {
		t.Fatal(err)
	}
	if !h.gone("switchboard") {
		t.Fatal("not released once the SystemWorkspace was gone")
	}
}

// TestServiceDeletionSaysWhatDeleteLeft checks that a SystemWorkspace kcp
// leaves under deletionPolicy Delete (one not marked as created for the
// service: a manager's, or one from before the annotation) is said in an
// Event on the PlatformService, and the service released.
func TestServiceDeletionSaysWhatDeleteLeft(t *testing.T) {
	service := switchboard()
	service.Spec.DeletionPolicy = operatorv1alpha1.ServiceDeletionPolicyDelete
	h := newHarness(t, service, platform(metav1.ConditionTrue), adminKubeconfigSecret(t))
	recorder := events.NewFakeRecorder(10)
	h.reconciler.WithRecorder(recorder)
	h.reconcile("switchboard")
	h.delete("switchboard")

	h.kcp.deleteDone, h.kcp.deleteLeft = true, "SystemWorkspace switchboard is not marked as created for PlatformService and is left"
	if _, err := h.reconcileErr("switchboard"); err != nil {
		t.Fatal(err)
	}
	if !h.gone("switchboard") {
		t.Fatal("not released although the SystemWorkspace is left")
	}
	select {
	case event := <-recorder.Events:
		if !strings.Contains(event, ReasonWorkspaceRetained) || !strings.Contains(event, "is left") {
			t.Fatalf("event = %q", event)
		}
	default:
		t.Fatal("a SystemWorkspace left under deletionPolicy Delete was not said in an Event")
	}
}

// TestServiceDeletionWithoutKCP checks that a missing admin kubeconfig is
// waited for while the Platform is there, and releases once the Platform is
// being deleted too.
func TestServiceDeletionWithoutKCP(t *testing.T) {
	service := switchboard()
	service.Spec.DeletionPolicy = operatorv1alpha1.ServiceDeletionPolicyDelete
	p := platform(metav1.ConditionTrue)
	p.Finalizers = []string{operatorv1alpha1.Finalizer}
	h := newHarness(t, service, p, adminKubeconfigSecret(t))
	h.reconcile("switchboard")
	if err := h.client.Delete(context.Background(), adminKubeconfigSecret(t)); err != nil {
		t.Fatal(err)
	}
	h.delete("switchboard")
	if _, err := h.reconcileErr("switchboard"); err == nil || h.gone("switchboard") {
		t.Fatalf("released while the Platform is there without its admin kubeconfig: %v", err)
	}

	if err := h.client.Delete(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconcileErr("switchboard"); err != nil {
		t.Fatal(err)
	}
	if !h.gone("switchboard") || len(h.kcp.deleted) != 0 {
		t.Fatalf("gone %v, deleted %v", h.gone("switchboard"), h.kcp.deleted)
	}
}

// gatewayHarness is the harness on a cluster with Gateway API and a Platform
// that publishes on a Gateway.
func gatewayHarness(t *testing.T, service *operatorv1alpha1.PlatformService) *harness {
	t.Helper()
	scheme := testScheme(t)
	mapper := meta.NewDefaultRESTMapper(nil)
	for gvk := range scheme.AllKnownTypes() {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	mapper.Add(resources.HTTPRouteGVK, meta.RESTScopeNamespace)
	p := platform(metav1.ConditionTrue)
	p.Spec.Gateway.ParentRef = &operatorv1alpha1.GatewayParentReference{Name: "public"}
	c := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).
		WithObjects(service, p, adminKubeconfigSecret(t)).
		WithStatusSubresource(&operatorv1alpha1.PlatformService{}, &operatorv1alpha1.Platform{}).Build()
	kcp := &fakeKCP{token: "service-token"}
	return &harness{t: t, client: c, kcp: kcp, reconciler: NewReconciler(c, scheme).WithWorkspaces(kcp)}
}

func (h *harness) routes() []string {
	h.t.Helper()
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(resources.HTTPRouteGVK.GroupVersion().WithKind("HTTPRouteList"))
	if err := h.client.List(context.Background(), list, client.InNamespace(testNamespace)); err != nil {
		h.t.Fatal(err)
	}
	var names []string
	for _, item := range list.Items {
		names = append(names, item.GetName())
	}
	return names
}

func (h *harness) update(service *operatorv1alpha1.PlatformService, mutate func(*operatorv1alpha1.PlatformService)) {
	h.t.Helper()
	if err := h.client.Get(context.Background(), client.ObjectKeyFromObject(service), service); err != nil {
		h.t.Fatal(err)
	}
	mutate(service)
	if err := h.client.Update(context.Background(), service); err != nil {
		h.t.Fatal(err)
	}
}

// TestServicePrunesWhatItNoLongerPublishes checks that a route goes with its
// port or its hostname, all of them with manageRoutes, and the Service with
// the last port.
func TestServicePrunesWhatItNoLongerPublishes(t *testing.T) {
	service := switchboard()
	service.Spec.Ports = append(service.Spec.Ports, operatorv1alpha1.ServicePort{Name: "admin", Port: 8082, Hostname: "admin.example.com"})
	h := gatewayHarness(t, service)
	h.reconcile("switchboard")
	if got := h.routes(); len(got) != 2 {
		t.Fatalf("routes %v", got)
	}
	// A route of somebody else's stays whatever happens.
	theirs := &unstructured.Unstructured{}
	theirs.SetGroupVersionKind(resources.HTTPRouteGVK)
	theirs.SetNamespace(testNamespace)
	theirs.SetName("service-switchboard-theirs")
	theirs.SetLabels(map[string]string{resources.LabelManagedBy: resources.ManagedBy})
	if err := h.client.Create(context.Background(), theirs); err != nil {
		t.Fatal(err)
	}

	h.update(service, func(s *operatorv1alpha1.PlatformService) { s.Spec.Ports = s.Spec.Ports[:2] })
	h.reconcile("switchboard")
	if got := h.routes(); len(got) != 2 || !slices.Contains(got, "service-switchboard-proxy") || !slices.Contains(got, "service-switchboard-theirs") {
		t.Fatalf("after removing a port: %v", got)
	}

	p := &operatorv1alpha1.Platform{}
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: testPlatform}, p); err != nil {
		t.Fatal(err)
	}
	p.Spec.Gateway.ManageRoutes = ptr.To(false)
	if err := h.client.Update(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	h.reconcile("switchboard")
	if got := h.routes(); len(got) != 1 || got[0] != "service-switchboard-theirs" {
		t.Fatalf("with manageRoutes off: %v", got)
	}

	h.update(service, func(s *operatorv1alpha1.PlatformService) { s.Spec.Ports, s.Spec.Probe = nil, nil })
	h.reconcile("switchboard")
	err := h.client.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: "service-switchboard"}, &corev1.Service{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("the Service outlived its ports: %v", err)
	}
}

func systemWorkspaces(objects ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	seed := make([]runtime.Object, 0, len(objects))
	for _, o := range objects {
		seed = append(seed, o)
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{systemWorkspaceGVR: "SystemWorkspaceList"}, seed...)
}

func systemWorkspace(name, displayName, owner string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": managementv1alpha1.SchemeGroupVersion.String(),
		"kind":       "SystemWorkspace",
		"spec":       map[string]any{},
	}}
	u.SetName(name)
	if displayName != "" {
		u.Object["spec"] = map[string]any{"displayName": displayName}
	}
	if owner != "" {
		u.SetAnnotations(map[string]string{CreatedForAnnotation: owner})
	}
	return u
}

func displayNameOf(t *testing.T, c *dynamicfake.FakeDynamicClient, name string) (string, map[string]string) {
	t.Helper()
	got, err := c.Resource(systemWorkspaceGVR).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	displayName, _, _ := unstructured.NestedString(got.Object, "spec", "displayName")
	return displayName, got.GetAnnotations()
}

// TestEnsureWorkspaceAppliesTheSpec checks that the SystemWorkspace is marked
// as the operator's when it creates it, and that its display name follows the
// PlatformService's on every pass, not only on create.
func TestEnsureWorkspaceAppliesTheSpec(t *testing.T) {
	const owner = testNamespace + "/switchboard"
	c := systemWorkspaces()
	if _, ready, _, err := ensureWorkspace(context.Background(), c, "switchboard", "Switchboard", owner); err != nil || ready {
		t.Fatalf("create: ready %v, err %v", ready, err)
	}
	if displayName, annotations := displayNameOf(t, c, "switchboard"); displayName != "Switchboard" || annotations[CreatedForAnnotation] != owner {
		t.Fatalf("created %q %v", displayName, annotations)
	}
	if _, _, _, err := ensureWorkspace(context.Background(), c, "switchboard", "Models", owner); err != nil {
		t.Fatal(err)
	}
	if displayName, _ := displayNameOf(t, c, "switchboard"); displayName != "Models" {
		t.Fatalf("display name %q after a change", displayName)
	}

	// One a manager made keeps its name while the service names none.
	c = systemWorkspaces(systemWorkspace("switchboard", "Theirs", ""))
	if _, _, _, err := ensureWorkspace(context.Background(), c, "switchboard", "", owner); err != nil {
		t.Fatal(err)
	}
	if displayName, annotations := displayNameOf(t, c, "switchboard"); displayName != "Theirs" || annotations[CreatedForAnnotation] != "" {
		t.Fatalf("a manager's SystemWorkspace became %q %v", displayName, annotations)
	}
}

func only(c dynamic.Interface) kcpadmin.Clients {
	return func(string) (dynamic.Interface, error) { return c, nil }
}

// TestDeleteWorkspaceTellsForbiddenApart checks that a Forbidden from the
// management workspace counts as gone only when a parent says the management
// workspace is not there.
func TestDeleteWorkspaceTellsForbiddenApart(t *testing.T) {
	forbidding := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	forbidding.PrependReactor("*", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "", errors.New("access denied"))
	})
	management := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "tenancy.kcp.io/v1alpha1", "kind": "Workspace", "metadata": map[string]any{"name": "management"},
	}}
	for _, tc := range []struct {
		name    string
		parent  *dynamicfake.FakeDynamicClient
		wantErr bool
	}{
		{name: "no management workspace", parent: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kcpadmin.WorkspaceGVR: "WorkspaceList"})},
		{name: "management workspace there", parent: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kcpadmin.WorkspaceGVR: "WorkspaceList"}, management), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients := func(workspace string) (dynamic.Interface, error) {
				if workspace == "root:railgrid:system" {
					return tc.parent, nil
				}
				return forbidding, nil
			}
			gone, _, err := deleteWorkspace(context.Background(), clients, "switchboard", testNamespace+"/switchboard")
			if (err != nil) != tc.wantErr || gone == tc.wantErr {
				t.Fatalf("gone %v, err %v", gone, err)
			}
		})
	}
}

// TestDeleteWorkspaceDeletesOnlyItsOwn checks that DeleteWorkspace deletes the
// SystemWorkspace created for the service and leaves one created otherwise.
func TestDeleteWorkspaceDeletesOnlyItsOwn(t *testing.T) {
	const owner = testNamespace + "/switchboard"
	c := systemWorkspaces(systemWorkspace("switchboard", "", owner))
	if gone, _, err := deleteWorkspace(context.Background(), only(c), "switchboard", owner); err != nil || gone {
		t.Fatalf("first pass: gone %v, err %v", gone, err)
	}
	if gone, _, err := deleteWorkspace(context.Background(), only(c), "switchboard", owner); err != nil || !gone {
		t.Fatalf("after the delete: gone %v, err %v", gone, err)
	}

	c = systemWorkspaces(systemWorkspace("switchboard", "", ""))
	gone, message, err := deleteWorkspace(context.Background(), only(c), "switchboard", owner)
	if err != nil || !gone || message == "" {
		t.Fatalf("a manager's: gone %v, %q, err %v", gone, message, err)
	}
	if _, err := c.Resource(systemWorkspaceGVR).Get(context.Background(), "switchboard", metav1.GetOptions{}); err != nil {
		t.Fatal("a SystemWorkspace the operator did not create was deleted")
	}
}

// TestReadyServiceStaysReadyWhenKCPDoesNotAnswer checks that the recheck of
// kcp does not take a running service down when kcp does not answer.
func TestReadyServiceStaysReadyWhenKCPDoesNotAnswer(t *testing.T) {
	h := newHarness(t, switchboard(), platform(metav1.ConditionTrue), adminKubeconfigSecret(t))
	h.reconcile("switchboard")
	deployment := &appsv1.Deployment{}
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: "service-switchboard"}, deployment); err != nil {
		t.Fatal(err)
	}
	deployment.Status = appsv1.DeploymentStatus{ObservedGeneration: deployment.Generation, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
	if err := h.client.Status().Update(context.Background(), deployment); err != nil {
		t.Fatal(err)
	}
	h.reconcile("switchboard")
	hash := deployment.Spec.Template.Annotations[kubeconfigHashAnnotation]

	h.kcp.err = errors.New("connection refused")
	result, service := h.reconcile("switchboard")
	if result.RequeueAfter != workspaceRecheck {
		t.Fatalf("result = %+v", result)
	}
	if c := meta.FindStatusCondition(service.Status.Conditions, operatorv1alpha1.ConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready = %+v", c)
	}
	if err := h.client.Get(context.Background(), client.ObjectKeyFromObject(deployment), deployment); err != nil {
		t.Fatal(err)
	}
	if deployment.Spec.Template.Annotations[kubeconfigHashAnnotation] != hash {
		t.Fatal("the pods were replaced although the kubeconfig did not change")
	}
}
