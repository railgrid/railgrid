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

package instance

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

func TestLifecycleDueHardExpiryAndIdleActivity(t *testing.T) {
	created := metav1.NewTime(time.Unix(100, 0))
	dev := &infrav1alpha1.TemplateDevelopment{MaxLifetimeSeconds: 12, IdleTimeoutSeconds: 3}
	if reason, due := lifecycleDue(created.Add(12*time.Second), created, dev, nil, nil); reason != "SandboxExpired" || !due {
		t.Fatalf("hard expiry = %q/%v", reason, due)
	}
	runtimeObj := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"annotations": map[string]any{
		infrav1alpha1.RailgridLastActivityAnnotation: created.Add(2 * time.Second).Format(time.RFC3339Nano),
	}}}}
	if reason, due := lifecycleDue(created.Add(6*time.Second), created, dev, nil, runtimeObj); reason != "SandboxIdle" || !due {
		t.Fatalf("idle expiry = %q/%v", reason, due)
	}
	if reason, due := lifecycleDue(created.Add(3*time.Second), created, dev, nil, runtimeObj); due || reason != "" {
		t.Fatalf("recent activity should keep sandbox alive: %q/%v", reason, due)
	}
}

func TestLifecycleDueAndRequeueWithInstanceTightenOnly(t *testing.T) {
	created := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	dev := &infrav1alpha1.TemplateDevelopment{MaxLifetimeSeconds: 43200, IdleTimeoutSeconds: 43200}
	lc := &infrav1alpha1.InstanceLifecycle{MaxLifetimeSeconds: 600, IdleTimeoutSeconds: 300}

	// Max lifetime tightened to 600s (already reached at created + 10m).
	if reason, due := lifecycleDue(created.Add(600*time.Second), created, dev, lc, nil); reason != "SandboxExpired" || !due {
		t.Fatalf("tightened max lifetime = %q/%v, want SandboxExpired/true", reason, due)
	}
	// Idle timeout tightened to 300s (not yet reached at created + 299s).
	if reason, due := lifecycleDue(created.Add(299*time.Second), created, dev, lc, nil); due || reason != "" {
		t.Fatalf("before tightened idle = %q/%v, want empty/false", reason, due)
	}
	// Reached at created + 300s.
	if reason, due := lifecycleDue(created.Add(300*time.Second), created, dev, lc, nil); reason != "SandboxIdle" || !due {
		t.Fatalf("at tightened idle = %q/%v, want SandboxIdle/true", reason, due)
	}

	// Requeue picks min(template, instance) ignoring zeros.
	now := time.Now()
	recentCreated := metav1.NewTime(now.Add(-100 * time.Second))
	devUnlimited := &infrav1alpha1.TemplateDevelopment{MaxLifetimeSeconds: 0, IdleTimeoutSeconds: 0}
	got := lifecycleRequeueAfter(now, recentCreated, devUnlimited, &infrav1alpha1.InstanceLifecycle{IdleTimeoutSeconds: 300}, nil)
	if got <= 0 || got > 201*time.Second {
		t.Fatalf("requeue with template=0 instance=300 = %s, want ~200s", got)
	}

	// Instance zero inherits template limit.
	got = lifecycleRequeueAfter(now, recentCreated, &infrav1alpha1.TemplateDevelopment{MaxLifetimeSeconds: 1000}, &infrav1alpha1.InstanceLifecycle{}, nil)
	if got <= 800*time.Second || got > 901*time.Second {
		t.Fatalf("requeue inheriting template maxLifetime = %s, want ~900s", got)
	}

	// Instance larger value passed directly still respects min(template, instance).
	got = lifecycleRequeueAfter(now, recentCreated, &infrav1alpha1.TemplateDevelopment{MaxLifetimeSeconds: 500}, &infrav1alpha1.InstanceLifecycle{MaxLifetimeSeconds: 5000}, nil)
	if got <= 300*time.Second || got > 401*time.Second {
		t.Fatalf("requeue min(500,5000) = %s, want ~400s", got)
	}
}

func TestParseAndValidateInstanceLifecycle(t *testing.T) {
	dev := &infrav1alpha1.TemplateDevelopment{IdleTimeoutSeconds: 3600, MaxLifetimeSeconds: 7200}
	devUnlimited := &infrav1alpha1.TemplateDevelopment{}

	for _, tc := range []struct {
		name    string
		spec    map[string]any
		dev     *infrav1alpha1.TemplateDevelopment
		wantErr string
	}{
		{name: "absent", spec: map[string]any{}, dev: dev},
		{name: "absent on non-dev template", spec: map[string]any{}, dev: nil},
		{name: "all zeros on non-dev template", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": int64(0), "maxLifetimeSeconds": int64(0)}}, dev: nil},
		{name: "non-zero on non-dev template", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": int64(300)}}, dev: nil, wantErr: "without spec.development"},
		{name: "tighten idle and max", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": int64(300), "maxLifetimeSeconds": int64(3600)}}, dev: dev},
		{name: "equal to template", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": int64(3600), "maxLifetimeSeconds": int64(7200)}}, dev: dev},
		{name: "template zero allows finite instance limit", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": int64(600), "maxLifetimeSeconds": int64(604800)}}, dev: devUnlimited},
		{name: "exceeds template idle", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": int64(3601)}}, dev: dev, wantErr: "must not exceed template limit"},
		{name: "exceeds template max", spec: map[string]any{"lifecycle": map[string]any{"maxLifetimeSeconds": int64(7201)}}, dev: dev, wantErr: "must not exceed template limit"},
		{name: "idle below minimum", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": int64(299)}}, dev: dev, wantErr: "between 300 and 604800"},
		{name: "max below minimum", spec: map[string]any{"lifecycle": map[string]any{"maxLifetimeSeconds": int64(1)}}, dev: dev, wantErr: "between 300 and 604800"},
		{name: "max above 7 days", spec: map[string]any{"lifecycle": map[string]any{"maxLifetimeSeconds": int64(604801)}}, dev: devUnlimited, wantErr: "between 300 and 604800"},
		{name: "negative rejected", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": int64(-300)}}, dev: dev, wantErr: "between 300 and 604800"},
		{name: "non-object rejected", spec: map[string]any{"lifecycle": "bad"}, dev: dev, wantErr: "must be an object"},
		{name: "string number rejected", spec: map[string]any{"lifecycle": map[string]any{"idleTimeoutSeconds": "300"}}, dev: dev, wantErr: "must be an integer"},
		{name: "fractional number rejected", spec: map[string]any{"lifecycle": map[string]any{"maxLifetimeSeconds": 300.5}}, dev: dev, wantErr: "must be an integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &unstructured.Unstructured{Object: map[string]any{"spec": tc.spec}}
			lc, err := parseInstanceLifecycle(inst)
			if err == nil {
				err = validateInstanceLifecycle(lc, tc.dev)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestMaxLifetimeDueIgnoresIdleTimeout(t *testing.T) {
	created := metav1.NewTime(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	dev := &infrav1alpha1.TemplateDevelopment{MaxLifetimeSeconds: 3600, IdleTimeoutSeconds: 300}

	// Past idleTimeoutSeconds (300s) but well before maxLifetimeSeconds (3600s).
	if reason, due := maxLifetimeDue(created.Add(600*time.Second), created, dev, nil); due || reason != "" {
		t.Fatalf("maxLifetimeDue at created+600s = %q/%v, want empty/false", reason, due)
	}
	// At maxLifetimeSeconds.
	if reason, due := maxLifetimeDue(created.Add(3600*time.Second), created, dev, nil); reason != "SandboxExpired" || !due {
		t.Fatalf("maxLifetimeDue at created+3600s = %q/%v, want SandboxExpired/true", reason, due)
	}
	// Tightened instance maxLifetimeSeconds applies.
	lc := &infrav1alpha1.InstanceLifecycle{MaxLifetimeSeconds: 900}
	if reason, due := maxLifetimeDue(created.Add(900*time.Second), created, dev, lc); reason != "SandboxExpired" || !due {
		t.Fatalf("maxLifetimeDue tightened = %q/%v, want SandboxExpired/true", reason, due)
	}
}

func TestLastActivityClockSkewBounded(t *testing.T) {
	created := metav1.NewTime(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	now := created.Add(600 * time.Second)
	dev := &infrav1alpha1.TemplateDevelopment{MaxLifetimeSeconds: 3600, IdleTimeoutSeconds: 300}

	rtWithActivity := func(ts time.Time) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"annotations": map[string]any{
			infrav1alpha1.RailgridLastActivityAnnotation: ts.Format(time.RFC3339Nano),
		}}}}
	}

	// Within skew (+5s): clamped to now, so sandbox stays alive and requeue is full idleTimeout.
	rtSkewOK := rtWithActivity(now.Add(5 * time.Second))
	if reason, due := lifecycleDue(now, created, dev, nil, rtSkewOK); due || reason != "" {
		t.Fatalf("within-skew (+5s) lifecycleDue = %q/%v, want empty/false", reason, due)
	}
	if got := lifecycleRequeueAfter(now, created, dev, nil, rtSkewOK); got != 300*time.Second {
		t.Fatalf("within-skew (+5s) requeue = %s, want 300s (clamped to now)", got)
	}

	// Exact skew boundary (+30s): still clamped to now.
	rtSkewBoundary := rtWithActivity(now.Add(maxActivityClockSkew))
	if reason, due := lifecycleDue(now, created, dev, nil, rtSkewBoundary); due || reason != "" {
		t.Fatalf("boundary skew (+30s) lifecycleDue = %q/%v, want empty/false", reason, due)
	}
	if got := lifecycleRequeueAfter(now, created, dev, nil, rtSkewBoundary); got != 300*time.Second {
		t.Fatalf("boundary skew (+30s) requeue = %s, want 300s", got)
	}

	// Far future (+5m): ignored, falls back to created.Time, so SandboxIdle fires.
	rtFarFuture := rtWithActivity(now.Add(5 * time.Minute))
	if reason, due := lifecycleDue(now, created, dev, nil, rtFarFuture); reason != "SandboxIdle" || !due {
		t.Fatalf("far-future (+5m) lifecycleDue = %q/%v, want SandboxIdle/true", reason, due)
	}
}

func TestLifecycleRequeueAfterUsesInjectedNow(t *testing.T) {
	// Use a deterministic timestamp far from wall clock so time.Until(deadline)
	// would return a wildly different (negative or multi-year) value.
	created := metav1.NewTime(time.Date(2020, 6, 15, 10, 0, 0, 0, time.UTC))
	now := created.Add(120 * time.Second)
	dev := &infrav1alpha1.TemplateDevelopment{MaxLifetimeSeconds: 1000, IdleTimeoutSeconds: 300}
	if got := lifecycleRequeueAfter(now, created, dev, nil, nil); got != 180*time.Second {
		t.Fatalf("past injected now requeue = %s, want exact 180s", got)
	}

	futureCreated := metav1.NewTime(time.Date(2035, 6, 15, 10, 0, 0, 0, time.UTC))
	futureNow := futureCreated.Add(50 * time.Second)
	if got := lifecycleRequeueAfter(futureNow, futureCreated, dev, nil, nil); got != 250*time.Second {
		t.Fatalf("future injected now requeue = %s, want exact 250s", got)
	}
}

type fakeCluster struct {
	cluster.Cluster
	client ctrlclient.Client
}

func (f fakeCluster) GetClient() ctrlclient.Client { return f.client }

type fakeMCManager struct {
	mcmanager.Manager
	cl cluster.Cluster
}

func (f fakeMCManager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return f.cl, nil
}

func devLifecycleTemplate(idleSeconds, maxSeconds int64) *infrav1alpha1.Template {
	tmpl := ownTemplate()
	tmpl.Spec.Schema = &runtime.RawExtension{Raw: []byte(`{"type":"object","properties":{"greeting":{"type":"string"}},"required":["greeting"]}`)}
	tmpl.Spec.Development = &infrav1alpha1.TemplateDevelopment{
		IdleTimeoutSeconds: idleSeconds,
		MaxLifetimeSeconds: maxSeconds,
	}
	return tmpl
}

func managedDevRuntime(lastActivity time.Time) *unstructured.Unstructured {
	ann := map[string]any{
		infrav1alpha1.RailgridInstanceClusterAnnotation:   ownTenant,
		infrav1alpha1.RailgridInstanceNameAnnotation:      ownInstance,
		infrav1alpha1.RailgridInstanceNamespaceAnnotation: "",
	}
	if !lastActivity.IsZero() {
		ann[infrav1alpha1.RailgridLastActivityAnnotation] = lastActivity.UTC().Format(time.RFC3339Nano)
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ownGVR.GroupVersion().String(),
		"kind":       "WebApp",
		"metadata": map[string]any{
			"name":        ownInstance,
			"namespace":   ownRuntimeNamespace,
			"labels":      map[string]any{kro.LabelManagedBy: kro.ManagedByValue, kro.LabelTenant: kro.LabelTenantValue(ownTenant), kro.LabelTemplate: "simple-webapp"},
			"annotations": ann,
		},
		"spec": map[string]any{},
	}}
	return obj
}

func newLifecycleReconciler(t *testing.T, tmpl *infrav1alpha1.Template, inst *unstructured.Unstructured, runtimeObjs ...runtime.Object) (*reconciler, ctrlclient.Client) {
	t.Helper()
	tmplScheme := runtime.NewScheme()
	if err := infrav1alpha1.AddToScheme(tmplScheme); err != nil {
		t.Fatal(err)
	}
	tc := tenantClient(t, inst)
	rt := runtimeClient(runtimeObjs...)
	c := ownController(rt)
	c.templates = clientfake.NewClientBuilder().WithScheme(tmplScheme).WithObjects(tmpl).Build()
	c.mgr = fakeMCManager{cl: fakeCluster{client: tc}}
	return &reconciler{c: c}, tc
}

func TestReconcileActiveSandboxNotDeletedAtIdleTimeout(t *testing.T) {
	now := time.Now().UTC()
	tmpl := devLifecycleTemplate(300, 3600)
	inst := ownInstanceObj(map[string]any{
		"template": "simple-webapp",
		"values":   map[string]any{"greeting": "hello"},
	})
	inst.SetCreationTimestamp(metav1.NewTime(now.Add(-450 * time.Second)))

	ours := map[string]any{kro.LabelManagedBy: kro.ManagedByValue, kro.LabelTenant: kro.LabelTenantValue(ownTenant)}
	ns := runtimeNamespace(ownRuntimeNamespace, "uid-ns", ours)
	rtObj := managedDevRuntime(now.Add(-15 * time.Second))

	r, tc := newLifecycleReconciler(t, tmpl, inst, ns, rtObj)
	res, err := r.Reconcile(context.Background(), mcreconcile.Request{
		ClusterName: multicluster.ClusterName(ownTenant),
		Request:     ctrlreconcile.Request{NamespacedName: types.NamespacedName{Name: ownInstance}},
	})
	if err != nil {
		t.Fatalf("Reconcile error = %v", err)
	}
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(instanceGVK)
	if err := tc.Get(context.Background(), types.NamespacedName{Name: ownInstance}, got); err != nil {
		t.Fatalf("active sandbox was unexpectedly deleted after created+idleTimeout: %v", err)
	}
	if res.RequeueAfter < 250*time.Second || res.RequeueAfter > 300*time.Second {
		t.Fatalf("RequeueAfter = %s, want ~285s from recent activity", res.RequeueAfter)
	}
}

func TestReconcileInvalidEditsKeepLifecycleReapingActive(t *testing.T) {
	t.Run("invalid spec.lifecycle deletes expired sandbox on template baseline", func(t *testing.T) {
		now := time.Now().UTC()
		tmpl := devLifecycleTemplate(300, 3600)
		inst := ownInstanceObj(map[string]any{
			"template":  "simple-webapp",
			"lifecycle": map[string]any{"idleTimeoutSeconds": int64(999999)},
			"values":    map[string]any{"greeting": "hello"},
		})
		inst.SetCreationTimestamp(metav1.NewTime(now.Add(-400 * time.Second)))
		rtObj := managedDevRuntime(time.Time{}) // no recent activity -> idle

		r, tc := newLifecycleReconciler(t, tmpl, inst, rtObj)
		if _, err := r.Reconcile(context.Background(), mcreconcile.Request{
			ClusterName: multicluster.ClusterName(ownTenant),
			Request:     ctrlreconcile.Request{NamespacedName: types.NamespacedName{Name: ownInstance}},
		}); err != nil {
			t.Fatalf("Reconcile error = %v", err)
		}
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(instanceGVK)
		if err := tc.Get(context.Background(), types.NamespacedName{Name: ownInstance}, got); err != nil {
			t.Fatalf("get sandbox after Reconcile: %v", err)
		}
		if got.GetDeletionTimestamp().IsZero() {
			t.Fatalf("expired sandbox with invalid spec.lifecycle was not deleted")
		}
	})

	t.Run("invalid spec.lifecycle schedules requeue for live active sandbox", func(t *testing.T) {
		now := time.Now().UTC()
		tmpl := devLifecycleTemplate(300, 3600)
		inst := ownInstanceObj(map[string]any{
			"template":  "simple-webapp",
			"lifecycle": "invalid",
			"values":    map[string]any{"greeting": "hello"},
		})
		inst.SetCreationTimestamp(metav1.NewTime(now.Add(-100 * time.Second)))
		rtObj := managedDevRuntime(now.Add(-10 * time.Second))

		r, tc := newLifecycleReconciler(t, tmpl, inst, rtObj)
		res, err := r.Reconcile(context.Background(), mcreconcile.Request{
			ClusterName: multicluster.ClusterName(ownTenant),
			Request:     ctrlreconcile.Request{NamespacedName: types.NamespacedName{Name: ownInstance}},
		})
		if err != nil {
			t.Fatalf("Reconcile error = %v", err)
		}
		if res.RequeueAfter < 250*time.Second || res.RequeueAfter > 300*time.Second {
			t.Fatalf("RequeueAfter = %s, want ~290s", res.RequeueAfter)
		}
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(instanceGVK)
		if err := tc.Get(context.Background(), types.NamespacedName{Name: ownInstance}, got); err != nil {
			t.Fatalf("active sandbox should still exist: %v", err)
		}
	})

	t.Run("invalid spec.values keeps tightened spec.lifecycle requeue", func(t *testing.T) {
		now := time.Now().UTC()
		tmpl := devLifecycleTemplate(3600, 7200)
		inst := ownInstanceObj(map[string]any{
			"template":  "simple-webapp",
			"lifecycle": map[string]any{"idleTimeoutSeconds": int64(300)},
			"values":    map[string]any{}, // missing required greeting
		})
		inst.SetCreationTimestamp(metav1.NewTime(now.Add(-50 * time.Second)))
		rtObj := managedDevRuntime(time.Time{})

		r, tc := newLifecycleReconciler(t, tmpl, inst, rtObj)
		res, err := r.Reconcile(context.Background(), mcreconcile.Request{
			ClusterName: multicluster.ClusterName(ownTenant),
			Request:     ctrlreconcile.Request{NamespacedName: types.NamespacedName{Name: ownInstance}},
		})
		if err != nil {
			t.Fatalf("Reconcile error = %v", err)
		}
		if res.RequeueAfter < 220*time.Second || res.RequeueAfter > 260*time.Second {
			t.Fatalf("RequeueAfter = %s, want ~250s from tightened idle timeout", res.RequeueAfter)
		}
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(instanceGVK)
		if err := tc.Get(context.Background(), types.NamespacedName{Name: ownInstance}, got); err != nil {
			t.Fatalf("live sandbox should still exist: %v", err)
		}
	})

	t.Run("invalid spec.values deletes sandbox past tightened idle timeout", func(t *testing.T) {
		now := time.Now().UTC()
		tmpl := devLifecycleTemplate(3600, 7200)
		inst := ownInstanceObj(map[string]any{
			"template":  "simple-webapp",
			"lifecycle": map[string]any{"idleTimeoutSeconds": int64(300)},
			"values":    map[string]any{}, // missing required greeting
		})
		inst.SetCreationTimestamp(metav1.NewTime(now.Add(-350 * time.Second)))
		rtObj := managedDevRuntime(time.Time{})

		r, tc := newLifecycleReconciler(t, tmpl, inst, rtObj)
		if _, err := r.Reconcile(context.Background(), mcreconcile.Request{
			ClusterName: multicluster.ClusterName(ownTenant),
			Request:     ctrlreconcile.Request{NamespacedName: types.NamespacedName{Name: ownInstance}},
		}); err != nil {
			t.Fatalf("Reconcile error = %v", err)
		}
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(instanceGVK)
		if err := tc.Get(context.Background(), types.NamespacedName{Name: ownInstance}, got); err != nil {
			t.Fatalf("get sandbox after Reconcile: %v", err)
		}
		if got.GetDeletionTimestamp().IsZero() {
			t.Fatalf("idle sandbox with invalid spec.values was not deleted")
		}
	})
}
