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

package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// fakeSub is a sub-reconciler that returns what the test tells it to and
// records that it ran.
type fakeSub struct {
	name   string
	calls  *[]string
	result Result
	err    error
	// write is the sub-reconciler's part of status.
	write func(*operatorv1alpha1.Platform)
}

func (f *fakeSub) Setup(ctrl.Manager, *builder.Builder) error { return nil }

func (f *fakeSub) Reconcile(_ context.Context, platform *operatorv1alpha1.Platform) (Result, error) {
	*f.calls = append(*f.calls, f.name)
	if f.write != nil {
		f.write(platform)
	}
	return f.result, f.err
}

// harness is a Platform controller over five fake sub-reconcilers that are
// all ready, a fake client, and a count of the status patches it received.
type harness struct {
	client                                 client.Client
	reconciler                             *Reconciler
	calls                                  []string
	statusPatches, otherWrites             int
	identity, kcp, database, hub, metering *fakeSub
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := operatorv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	h := &harness{}
	ref := &operatorv1alpha1.SecretKeyReference{Name: "s", Key: "k"}
	h.identity = &fakeSub{name: "identity", calls: &h.calls, result: Ready(), write: func(p *operatorv1alpha1.Platform) {
		p.Status.Identity = &operatorv1alpha1.PlatformIdentityStatus{IssuerURL: "https://issuer.example.com/dex", ClientID: "railgrid"}
	}}
	h.kcp = &fakeSub{name: "kcp", calls: &h.calls, result: Ready(), write: func(p *operatorv1alpha1.Platform) {
		p.Status.KCP = &operatorv1alpha1.PlatformKCPStatus{InternalURL: "https://kcp:6443", ExternalURL: p.Spec.ExternalURL, AdminKubeconfigSecretRef: ref}
	}}
	h.database = &fakeSub{name: "database", calls: &h.calls, result: Ready(), write: func(p *operatorv1alpha1.Platform) {
		p.Status.Database = &operatorv1alpha1.PlatformDatabaseStatus{AdminSecretRef: ref}
	}}
	h.hub = &fakeSub{name: "hub", calls: &h.calls, result: Ready(), write: func(p *operatorv1alpha1.Platform) {
		if p.Status.Services == nil {
			p.Status.Services = &operatorv1alpha1.PlatformServicesStatus{}
		}
		p.Status.Services.Hub = &operatorv1alpha1.ServiceReference{Name: "railgrid-hub", Port: 9443}
	}}
	h.metering = &fakeSub{name: "metering", calls: &h.calls, result: Ready(), write: func(*operatorv1alpha1.Platform) {}}

	platform := &operatorv1alpha1.Platform{
		// As the first pass leaves it: TestDeletionWaitsForDependents
		// starts from one without.
		ObjectMeta: metav1.ObjectMeta{Namespace: "railgrid-system", Name: "railgrid", Generation: 3, Finalizers: []string{operatorv1alpha1.Finalizer}},
		Spec:       operatorv1alpha1.PlatformSpec{Version: "v2.0.0", ExternalURL: "https://console.example.com"},
	}
	// The interceptor only counts and passes the call on to the client it is
	// given; it never calls the harness's own client.
	h.client = fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(platform).
		WithStatusSubresource(&operatorv1alpha1.Platform{}).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, subResource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if subResource == "status" {
					h.statusPatches++
				} else {
					h.otherWrites++
				}
				return c.SubResource(subResource).Patch(ctx, obj, patch, opts...)
			},
			SubResourceUpdate: func(ctx context.Context, c client.Client, subResource string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				h.otherWrites++
				return c.SubResource(subResource).Update(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				h.otherWrites++
				return c.Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				h.otherWrites++
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()
	h.reconciler = NewReconciler(h.client, SubReconcilers{Identity: h.identity, KCP: h.kcp, Database: h.database, Hub: h.hub, Metering: h.metering})
	return h
}

func (h *harness) reconcile(t *testing.T) (ctrl.Result, error) {
	t.Helper()
	return h.reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "railgrid-system", Name: "railgrid"}})
}

func (h *harness) platform(t *testing.T) *operatorv1alpha1.Platform {
	t.Helper()
	var platform operatorv1alpha1.Platform
	if err := h.client.Get(t.Context(), client.ObjectKey{Namespace: "railgrid-system", Name: "railgrid"}, &platform); err != nil {
		t.Fatal(err)
	}
	return &platform
}

func expectCondition(t *testing.T, platform *operatorv1alpha1.Platform, conditionType string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	condition := meta.FindStatusCondition(platform.Status.Conditions, conditionType)
	if condition == nil {
		t.Errorf("%s is not set", conditionType)
		return
	}
	if condition.Status != status || condition.Reason != reason {
		t.Errorf("%s is %s (%s: %s), want %s (%s)", conditionType, condition.Status, condition.Reason, condition.Message, status, reason)
	}
	if condition.ObservedGeneration != platform.Generation {
		t.Errorf("%s observed generation %d, want %d", conditionType, condition.ObservedGeneration, platform.Generation)
	}
}

func TestAllReady(t *testing.T) {
	h := newHarness(t)
	if _, err := h.reconcile(t); err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(h.calls, ","); got != "identity,kcp,database,hub,metering" {
		t.Errorf("sub-reconcilers ran as %q", got)
	}
	if h.statusPatches != 1 || h.otherWrites != 0 {
		t.Errorf("%d status patches and %d other writes to the Platform, want 1 and 0", h.statusPatches, h.otherWrites)
	}

	platform := h.platform(t)
	for _, conditionType := range []string{
		operatorv1alpha1.PlatformConditionIdentityReady, operatorv1alpha1.PlatformConditionKCPReady,
		operatorv1alpha1.PlatformConditionDatabaseReady, operatorv1alpha1.PlatformConditionHubReady,
		operatorv1alpha1.PlatformConditionMeteringReady, operatorv1alpha1.ConditionReady,
	} {
		expectCondition(t, platform, conditionType, metav1.ConditionTrue, "Ready")
	}
	if platform.Status.ObservedGeneration != 3 || platform.Status.Version != "v2.0.0" {
		t.Errorf("observedGeneration %d and version %q, want 3 and v2.0.0", platform.Status.ObservedGeneration, platform.Status.Version)
	}
	if platform.Status.Identity == nil || platform.Status.KCP == nil || platform.Status.Database == nil || platform.Status.Services == nil {
		t.Errorf("status lost a sub-reconciler's part: %+v", platform.Status)
	}

	// A pass that changes nothing writes nothing.
	if _, err := h.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if h.statusPatches != 1 {
		t.Errorf("an unchanged pass patched status: %d patches", h.statusPatches)
	}
}

func TestNotReadyStopsLaterOnes(t *testing.T) {
	h := newHarness(t)
	h.kcp.result = NotReady("RootShardNotReady", "Waiting for the root shard").After(30 * time.Second)
	h.kcp.write = nil
	// A requeue the hub would ask for is not seen: the hub does not run.
	h.hub.result = Ready().After(time.Second)

	result, err := h.reconcile(t)
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != 30*time.Second {
		t.Errorf("requeue after %s, want 30s", result.RequeueAfter)
	}
	if got := strings.Join(h.calls, ","); got != "identity,kcp" {
		t.Errorf("sub-reconcilers ran as %q, want identity,kcp", got)
	}
	if h.statusPatches != 1 {
		t.Errorf("%d status patches, want 1", h.statusPatches)
	}

	platform := h.platform(t)
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionIdentityReady, metav1.ConditionTrue, "Ready")
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionKCPReady, metav1.ConditionFalse, "RootShardNotReady")
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionDatabaseReady, metav1.ConditionUnknown, ReasonBlocked)
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionHubReady, metav1.ConditionUnknown, ReasonBlocked)
	expectCondition(t, platform, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "NotReady")
	if ready := meta.FindStatusCondition(platform.Status.Conditions, operatorv1alpha1.ConditionReady); !strings.Contains(ready.Message, "KCPReady") {
		t.Errorf("Ready does not name what it waits for: %q", ready.Message)
	}
	if platform.Status.Version != "" {
		t.Errorf("version %q was recorded for a platform that is not ready", platform.Status.Version)
	}
	if platform.Status.ObservedGeneration != 3 {
		t.Errorf("observedGeneration %d, want 3", platform.Status.ObservedGeneration)
	}
}

// TestAdvisoryConditionIsNoPartOfReady: metering fails open, so a metering
// that is not ready leaves the Platform Ready, with its version recorded,
// while MeteringReady itself says what is wrong.
func TestAdvisoryConditionIsNoPartOfReady(t *testing.T) {
	h := newHarness(t)
	h.metering.result = NotReady("WorkspaceNotReady", "Waiting for the hub to provision the workspace").After(5 * time.Second)

	result, err := h.reconcile(t)
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter != 5*time.Second {
		t.Errorf("requeue after %s, want 5s", result.RequeueAfter)
	}

	platform := h.platform(t)
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionHubReady, metav1.ConditionTrue, "Ready")
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionMeteringReady, metav1.ConditionFalse, "WorkspaceNotReady")
	expectCondition(t, platform, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, "Ready")
	if platform.Status.Version != "v2.0.0" {
		t.Errorf("version %q, want v2.0.0: a metering that is not ready must not hold the version back", platform.Status.Version)
	}
}

func TestBlockedKeepsEarlierStatusAndVersion(t *testing.T) {
	h := newHarness(t)
	if _, err := h.reconcile(t); err != nil {
		t.Fatal(err)
	}

	h.identity.result = NotReady("DexUnavailable", "Dex has no available replica")
	if _, err := h.reconcile(t); err != nil {
		t.Fatal(err)
	}
	platform := h.platform(t)
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionHubReady, metav1.ConditionUnknown, ReasonBlocked)
	if platform.Status.Services == nil || platform.Status.Services.Hub == nil || platform.Status.Database == nil {
		t.Errorf("a blocked sub-reconciler's status was dropped: %+v", platform.Status)
	}
	if platform.Status.Version != "v2.0.0" {
		t.Errorf("version %q, want the one last ready at", platform.Status.Version)
	}
}

func TestErrorStopsLaterOnesAndIsReturned(t *testing.T) {
	h := newHarness(t)
	h.identity.err = errors.New("the API server said no")

	_, err := h.reconcile(t)
	if err == nil || !strings.Contains(err.Error(), "the API server said no") {
		t.Fatalf("got error %v, want the sub-reconciler's", err)
	}
	if got := strings.Join(h.calls, ","); got != "identity" {
		t.Errorf("sub-reconcilers ran as %q, want identity", got)
	}
	if h.statusPatches != 1 {
		t.Errorf("%d status patches, want 1: a failed pass still reports", h.statusPatches)
	}
	platform := h.platform(t)
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionIdentityReady, metav1.ConditionFalse, ReasonReconcileError)
	expectCondition(t, platform, operatorv1alpha1.PlatformConditionKCPReady, metav1.ConditionUnknown, ReasonBlocked)
	expectCondition(t, platform, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "NotReady")
}

func TestReadyWithoutStatusIsAContractViolation(t *testing.T) {
	h := newHarness(t)
	h.kcp.write = func(p *operatorv1alpha1.Platform) {
		p.Status.KCP = &operatorv1alpha1.PlatformKCPStatus{InternalURL: "https://kcp:6443"}
	}

	_, err := h.reconcile(t)
	if err == nil || !strings.Contains(err.Error(), "status.kcp.externalURL") {
		t.Fatalf("got error %v, want one naming status.kcp.externalURL", err)
	}
	if got := strings.Join(h.calls, ","); got != "identity,kcp" {
		t.Errorf("sub-reconcilers ran as %q, want identity,kcp", got)
	}
	expectCondition(t, h.platform(t), operatorv1alpha1.PlatformConditionKCPReady, metav1.ConditionFalse, ReasonContractViolation)
}

func TestOnlyStatusIsWritten(t *testing.T) {
	h := newHarness(t)
	h.hub.write = func(p *operatorv1alpha1.Platform) {
		p.Spec.Version = "v9.9.9"
		p.Labels = map[string]string{"written": "by-a-sub-reconciler"}
		p.Status.Services = &operatorv1alpha1.PlatformServicesStatus{Hub: &operatorv1alpha1.ServiceReference{Name: "railgrid-hub", Port: 9443}}
	}
	if _, err := h.reconcile(t); err != nil {
		t.Fatal(err)
	}
	platform := h.platform(t)
	if platform.Spec.Version != "v2.0.0" || len(platform.Labels) != 0 {
		t.Errorf("a sub-reconciler changed spec or metadata: version %q, labels %v", platform.Spec.Version, platform.Labels)
	}
}

func TestMissingAndDeletingPlatforms(t *testing.T) {
	h := newHarness(t)
	if _, err := h.reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "railgrid-system", Name: "gone"}}); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 0 {
		t.Errorf("sub-reconcilers ran for a Platform that does not exist: %v", h.calls)
	}

	platform := h.platform(t)
	platform.Finalizers = []string{"example.com/hold"}
	if err := h.client.Update(t.Context(), platform); err != nil {
		t.Fatal(err)
	}
	if err := h.client.Delete(t.Context(), platform); err != nil {
		t.Fatal(err)
	}
	h.otherWrites = 0
	if _, err := h.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 0 || h.statusPatches != 0 {
		t.Errorf("a Platform that is being deleted was reconciled: %v, %d patches", h.calls, h.statusPatches)
	}
}

func TestFinalizerAndResync(t *testing.T) {
	h := newHarness(t)
	platform := h.platform(t)
	platform.Finalizers = nil
	if err := h.client.Update(t.Context(), platform); err != nil {
		t.Fatal(err)
	}
	result, err := h.reconcile(t)
	if err != nil {
		t.Fatal(err)
	}
	if !controllerutil.ContainsFinalizer(h.platform(t), operatorv1alpha1.Finalizer) {
		t.Error("no finalizer after the first pass")
	}
	// Nothing asked for a pass: the resync does.
	if result.RequeueAfter != resyncInterval {
		t.Errorf("requeue after %s, want %s", result.RequeueAfter, resyncInterval)
	}
}

// TestDeletionWaitsForDependents checks that a Platform being deleted is held
// while a PlatformAddon or a PlatformService runs for it, and released once
// none does.
func TestDeletionWaitsForDependents(t *testing.T) {
	h := newHarness(t)
	ref := operatorv1alpha1.LocalObjectReference{Name: "railgrid"}
	addon := &operatorv1alpha1.PlatformAddon{
		ObjectMeta: metav1.ObjectMeta{Namespace: "railgrid-system", Name: "edges"},
		Spec:       operatorv1alpha1.PlatformAddonSpec{PlatformRef: ref},
	}
	service := &operatorv1alpha1.PlatformService{
		ObjectMeta: metav1.ObjectMeta{Namespace: "railgrid-system", Name: "switchboard"},
		Spec:       operatorv1alpha1.PlatformServiceSpec{PlatformRef: ref, Image: "example.com/s:1"},
	}
	other := &operatorv1alpha1.PlatformAddon{
		ObjectMeta: metav1.ObjectMeta{Namespace: "railgrid-system", Name: "code"},
		Spec:       operatorv1alpha1.PlatformAddonSpec{PlatformRef: operatorv1alpha1.LocalObjectReference{Name: "another"}},
	}
	for _, obj := range []client.Object{addon, service, other} {
		if err := h.client.Create(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	// A dependent's change reconciles the Platform only while it is being
	// deleted.
	if requests := h.reconciler.platformBeingDeleted(t.Context(), addon); len(requests) != 0 {
		t.Fatalf("a Platform that is not being deleted was enqueued: %v", requests)
	}

	if err := h.client.Delete(t.Context(), h.platform(t)); err != nil {
		t.Fatal(err)
	}
	if requests := h.reconciler.platformBeingDeleted(t.Context(), service); len(requests) != 1 || requests[0].Name != "railgrid" {
		t.Fatalf("requests %v", requests)
	}
	if _, err := h.reconcile(t); err != nil {
		t.Fatal(err)
	}
	ready := meta.FindStatusCondition(h.platform(t).Status.Conditions, operatorv1alpha1.ConditionReady)
	if ready == nil || ready.Reason != ReasonDependentsExist || !strings.Contains(ready.Message, "PlatformAddon edges") ||
		!strings.Contains(ready.Message, "PlatformService switchboard") || strings.Contains(ready.Message, "code") {
		t.Fatalf("Ready = %+v", ready)
	}
	if len(h.calls) != 0 {
		t.Errorf("sub-reconcilers ran for a Platform being deleted: %v", h.calls)
	}

	for _, obj := range []client.Object{addon, service} {
		if err := h.client.Delete(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.reconcile(t); err != nil {
		t.Fatal(err)
	}
	err := h.client.Get(t.Context(), client.ObjectKey{Namespace: "railgrid-system", Name: "railgrid"}, &operatorv1alpha1.Platform{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("the Platform was not released: %v", err)
	}
}
