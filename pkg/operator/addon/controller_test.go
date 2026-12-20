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
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
	"github.com/railgrid/railgrid/pkg/operator/jobrunner"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	testNamespace = "railgrid-system"
	testPlatform  = "railgrid"
	// adminPassword is the password in the Platform's admin database URL:
	// no object the controller writes and no message may contain it.
	adminPassword = "s3cr3t-admin"
)

// fakeKCP is the kcp the controller asks for workspaces.
type fakeKCP struct {
	ready bool
	// gone, with ready false, is kcp saying the workspace is not there.
	gone    bool
	err     error
	calls   int
	asked   string
	missing string

	// unpublished are the workspaces Unpublish was called for, and
	// unpublishErr what it returns.
	unpublished  []string
	unpublishErr error
}

func (f *fakeKCP) Unpublish(_ context.Context, _ []byte, workspace string) error {
	f.unpublished = append(f.unpublished, workspace)
	return f.unpublishErr
}

func (f *fakeKCP) Workspace(_ context.Context, _ []byte, workspace string) (WorkspaceState, string, error) {
	f.calls++
	f.asked = workspace
	switch {
	case f.ready:
		return WorkspaceReady, f.missing, f.err
	case f.gone:
		return WorkspaceGone, f.missing, f.err
	}
	return WorkspaceNotReady, f.missing, f.err
}

// harness is a PlatformAddon controller on a fake client, with a Ready
// Platform, its Secrets, a kcp that has every workspace and a record of what
// the controller wrote.
type harness struct {
	t          *testing.T
	client     client.Client
	reconciler *Reconciler
	kcp        *fakeKCP
	now        time.Time
	// writes are the writes the client received, in order: "status" for a
	// write to a status subresource, "<verb> <Kind>/<name>" otherwise.
	writes []string
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme, appsv1.AddToScheme, batchv1.AddToScheme, rbacv1.AddToScheme, operatorv1alpha1.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return scheme
}

func readyCondition(generation int64, status metav1.ConditionStatus) []metav1.Condition {
	return []metav1.Condition{{
		Type: operatorv1alpha1.ConditionReady, Status: status, Reason: "Test", Message: "says the test",
		ObservedGeneration: generation, LastTransitionTime: metav1.Now(),
	}}
}

func platform() *operatorv1alpha1.Platform {
	return &operatorv1alpha1.Platform{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: testPlatform, Generation: 2, UID: "platform-uid"},
		Spec: operatorv1alpha1.PlatformSpec{
			Version:     "v2.0.0",
			ExternalURL: "https://console.example.com",
			APIURL:      "https://api.example.com",
			Gateway:     operatorv1alpha1.PlatformGateway{ParentRef: &operatorv1alpha1.GatewayParentReference{Name: "public"}},
		},
		Status: operatorv1alpha1.PlatformStatus{
			Conditions: readyCondition(2, metav1.ConditionTrue),
			KCP: &operatorv1alpha1.PlatformKCPStatus{
				AdminKubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "railgrid-kcp-admin-kubeconfig", Key: resources.KubeconfigKey},
			},
			Database: &operatorv1alpha1.PlatformDatabaseStatus{
				AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "railgrid-postgres-admin", Key: resources.DatabaseURLKey},
			},
		},
	}
}

// hubDeployment is the hub's workload of a Platform with a kcp of its own,
// rolled out or in the middle of a rollout.
func hubDeployment(rolledOut bool) *appsv1.Deployment {
	p := platform()
	hub := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: resources.HubWorkloadName(p), Generation: 1, Labels: resources.Labels(p, resources.ComponentHub)},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](1),
			Selector: &metav1.LabelSelector{MatchLabels: resources.SelectorLabels(p, resources.ComponentHub)},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: resources.SelectorLabels(p, resources.ComponentHub)},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "hub", Image: "hub"}}},
			},
		},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	if !rolledOut {
		hub.Status.UpdatedReplicas, hub.Status.ReadyReplicas, hub.Status.AvailableReplicas = 0, 0, 0
	}
	return hub
}

func adminKubeconfig(t *testing.T) []byte {
	t.Helper()
	return adminKubeconfigWithToken(t, "admin-token")
}

func adminKubeconfigWithToken(t *testing.T, token string) []byte {
	t.Helper()
	config := clientcmdapi.NewConfig()
	config.Clusters["root"] = &clientcmdapi.Cluster{Server: "https://railgrid-hub.railgrid-system.svc:6443/clusters/root", CertificateAuthorityData: []byte("the-ca")}
	config.AuthInfos["admin"] = &clientcmdapi.AuthInfo{Token: token}
	config.Contexts["root"] = &clientcmdapi.Context{Cluster: "root", AuthInfo: "admin"}
	config.CurrentContext = "root"
	data, err := clientcmd.Write(*config)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func secret(name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func testAddon(name string, mutate ...func(*operatorv1alpha1.PlatformAddon)) *operatorv1alpha1.PlatformAddon {
	addon := &operatorv1alpha1.PlatformAddon{
		// As the first pass leaves it: TestFinalizerIsAddedFirst starts
		// from one without.
		ObjectMeta: metav1.ObjectMeta{
			Namespace: testNamespace, Name: name, Generation: 1, UID: apitypes.UID("uid-" + name),
			Finalizers: []string{operatorv1alpha1.Finalizer},
		},
		Spec: operatorv1alpha1.PlatformAddonSpec{PlatformRef: operatorv1alpha1.LocalObjectReference{Name: testPlatform}},
	}
	for _, m := range mutate {
		m(addon)
	}
	return addon
}

// availableAddon is an add-on another one requires, as it is once its server
// runs.
func availableAddon(name string) *operatorv1alpha1.PlatformAddon {
	return testAddon(name, func(a *operatorv1alpha1.PlatformAddon) {
		a.Status.Conditions = []metav1.Condition{{
			Type: operatorv1alpha1.PlatformAddonConditionAvailable, Status: metav1.ConditionTrue, Reason: ReasonAvailable,
			ObservedGeneration: 1, LastTransitionTime: metav1.Now(),
		}}
	})
}

// newHarness builds the harness. An object given replaces the default one of
// its kind and name (the Platform, its two Secrets, its hub rolled out).
func newHarness(t *testing.T, objects ...client.Object) *harness {
	t.Helper()
	scheme := testScheme(t)
	h := &harness{t: t, kcp: &fakeKCP{ready: true}, now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}

	defaults := []client.Object{
		platform(),
		hubDeployment(true),
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "railgrid-kcp-admin-kubeconfig"},
			Data:       map[string][]byte{resources.KubeconfigKey: adminKubeconfig(t)},
		},
		secret("railgrid-postgres-admin", map[string]string{
			resources.DatabaseURLKey: "postgres://postgres:" + adminPassword + "@pg.example.com:5433/postgres?sslmode=require",
		}),
	}
	all := slices.Clone(objects)
	for _, d := range defaults {
		if !slices.ContainsFunc(objects, func(o client.Object) bool {
			return o.GetName() == d.GetName() && typeOf(o) == typeOf(d)
		}) {
			all = append(all, d)
		}
	}

	// The mapper serves the scheme's kinds and HTTPRoute, as a cluster with
	// Gateway API does.
	mapper := meta.NewDefaultRESTMapper(nil)
	for gvk := range scheme.AllKnownTypes() {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	mapper.Add(resources.HTTPRouteGVK, meta.RESTScopeNamespace)

	record := func(verb string, obj client.Object) {
		h.writes = append(h.writes, verb+" "+typeOf(obj)+"/"+obj.GetName())
	}
	// The interceptor only records and passes the call on to the client it
	// is given; it never calls the harness's own client.
	h.client = fake.NewClientBuilder().
		WithScheme(scheme).
		WithRESTMapper(mapper).
		WithObjects(all...).
		WithStatusSubresource(&operatorv1alpha1.PlatformAddon{}).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, subResource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				h.writes = append(h.writes, subResource)
				return c.SubResource(subResource).Patch(ctx, obj, patch, opts...)
			},
			SubResourceUpdate: func(ctx context.Context, c client.Client, subResource string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				h.writes = append(h.writes, subResource)
				return c.SubResource(subResource).Update(ctx, obj, opts...)
			},
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				record("create", obj)
				return c.Create(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				record("update", obj)
				return c.Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				record("patch", obj)
				return c.Patch(ctx, obj, patch, opts...)
			},
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				record("delete", obj)
				return c.Delete(ctx, obj, opts...)
			},
		}).
		Build()
	h.reconciler = NewReconciler(h.client, h.client, scheme)
	h.reconciler.kcp = h.kcp
	h.reconciler.now = func() time.Time { return h.now }
	return h
}

func typeOf(obj client.Object) string {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		return u.GetKind()
	}
	return typeName(obj)
}

func typeName(obj any) string {
	switch obj.(type) {
	case *corev1.Secret:
		return "Secret"
	case *corev1.Service:
		return "Service"
	case *corev1.ServiceAccount:
		return "ServiceAccount"
	case *corev1.PersistentVolumeClaim:
		return "PersistentVolumeClaim"
	case *corev1.Pod:
		return "Pod"
	case *rbacv1.Role:
		return "Role"
	case *rbacv1.RoleBinding:
		return "RoleBinding"
	case *batchv1.Job:
		return "Job"
	case *appsv1.Deployment:
		return "Deployment"
	case *operatorv1alpha1.Platform:
		return "Platform"
	case *operatorv1alpha1.PlatformAddon:
		return "PlatformAddon"
	case *operatorv1alpha1.RuntimeCluster:
		return "RuntimeCluster"
	}
	return "Object"
}

func (h *harness) reconcile(name string) ctrl.Result {
	h.t.Helper()
	result, err := h.reconciler.Reconcile(h.t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: testNamespace, Name: name}})
	if err != nil {
		h.t.Fatalf("reconcile %s: %v", name, err)
	}
	return result
}

func (h *harness) addon(name string) *operatorv1alpha1.PlatformAddon {
	h.t.Helper()
	addon := &operatorv1alpha1.PlatformAddon{}
	h.get(name, addon)
	return addon
}

func (h *harness) get(name string, into client.Object) {
	h.t.Helper()
	if err := h.client.Get(h.t.Context(), client.ObjectKey{Namespace: testNamespace, Name: name}, into); err != nil {
		h.t.Fatalf("get %T %s: %v", into, name, err)
	}
}

func (h *harness) exists(name string, into client.Object) bool {
	h.t.Helper()
	err := h.client.Get(h.t.Context(), client.ObjectKey{Namespace: testNamespace, Name: name}, into)
	if err != nil && !apierrors.IsNotFound(err) {
		h.t.Fatal(err)
	}
	return err == nil
}

// wantCondition checks one condition of the add-on and returns it.
func (h *harness) wantCondition(name, conditionType string, status metav1.ConditionStatus, reason string) metav1.Condition {
	h.t.Helper()
	condition := meta.FindStatusCondition(h.addon(name).Status.Conditions, conditionType)
	if condition == nil {
		h.t.Fatalf("%s: no %s condition", name, conditionType)
	}
	if condition.Status != status || condition.Reason != reason {
		h.t.Fatalf("%s: %s is %s (%s): %s; want %s (%s)", name, conditionType, condition.Status, condition.Reason, condition.Message, status, reason)
	}
	return *condition
}

func (h *harness) jobs(component string) []batchv1.Job {
	h.t.Helper()
	var jobs batchv1.JobList
	if err := h.client.List(h.t.Context(), &jobs, client.InNamespace(testNamespace), client.MatchingLabels{resources.LabelComponent: component}); err != nil {
		h.t.Fatal(err)
	}
	return jobs.Items
}

// oneJob is the single Job of the component.
func (h *harness) oneJob(component string) *batchv1.Job {
	h.t.Helper()
	jobs := h.jobs(component)
	if len(jobs) != 1 {
		h.t.Fatalf("want one %s Job, got %d", component, len(jobs))
	}
	return &jobs[0]
}

// finish ends a Job the way the Job controller would.
func (h *harness) finish(job *batchv1.Job, conditionType batchv1.JobConditionType) {
	h.t.Helper()
	job.Status.Conditions = append(job.Status.Conditions, batchv1.JobCondition{
		Type: conditionType, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded",
		Message: "Job has reached the specified backoff limit", LastTransitionTime: metav1.NewTime(h.now),
	})
	if err := h.client.Status().Update(h.t.Context(), job); err != nil {
		h.t.Fatal(err)
	}
}

// writeKubeconfig does what the init Job's pod does: it fills the server's
// kubeconfig Secret.
func (h *harness) writeKubeconfig(name, content string) {
	h.t.Helper()
	s := &corev1.Secret{}
	h.get(resources.AddonKubeconfigSecretName(testAddon(name)), s)
	s.Data = map[string][]byte{resources.KubeconfigKey: []byte(content)}
	if err := h.client.Update(h.t.Context(), s); err != nil {
		h.t.Fatal(err)
	}
}

// completeInit lets the add-on's init Job succeed.
func (h *harness) completeInit(name string) {
	h.t.Helper()
	h.writeKubeconfig(name, "server-kubeconfig")
	// The add-on's own Job: another add-on of the harness may have one too.
	var own []batchv1.Job
	for _, job := range h.jobs(componentInit) {
		if job.Labels[resources.LabelAddon] == name {
			own = append(own, job)
		}
	}
	if len(own) != 1 {
		h.t.Fatalf("want one %s Job of %s, got %d", componentInit, name, len(own))
	}
	h.finish(&own[0], batchv1.JobComplete)
}

// rollOut reports the add-on's Deployment as fully rolled out.
func (h *harness) rollOut(name string) *appsv1.Deployment {
	h.t.Helper()
	deployment := &appsv1.Deployment{}
	h.get(resources.AddonDeploymentName(testAddon(name)), deployment)
	replicas := ptr.Deref(deployment.Spec.Replicas, 1)
	deployment.Status = appsv1.DeploymentStatus{
		ObservedGeneration: deployment.Generation, Replicas: replicas, UpdatedReplicas: replicas, ReadyReplicas: replicas, AvailableReplicas: replicas,
	}
	if err := h.client.Status().Update(h.t.Context(), deployment); err != nil {
		h.t.Fatal(err)
	}
	return deployment
}

// install takes an add-on without a database from nothing to Available.
func (h *harness) install(name string) {
	h.t.Helper()
	h.reconcile(name)
	h.completeInit(name)
	h.reconcile(name)
	h.rollOut(name)
	h.reconcile(name)
	h.wantCondition(name, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, resources.ReasonReady)
}

func envOf(container corev1.Container) map[string]corev1.EnvVar {
	env := map[string]corev1.EnvVar{}
	for _, v := range container.Env {
		env[v.Name] = v
	}
	return env
}

func TestWaitsForThePlatformToBeReady(t *testing.T) {
	for name, p := range map[string]*operatorv1alpha1.Platform{
		"not ready": func() *operatorv1alpha1.Platform {
			p := platform()
			p.Status.Conditions = readyCondition(2, metav1.ConditionFalse)
			return p
		}(),
		"ready at an older generation": func() *operatorv1alpha1.Platform {
			p := platform()
			p.Status.Conditions = readyCondition(1, metav1.ConditionTrue)
			return p
		}(),
		"not reconciled": func() *operatorv1alpha1.Platform {
			p := platform()
			p.Status.Conditions = nil
			return p
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, p, testAddon("edges"))
			if result := h.reconcile("edges"); result.RequeueAfter != 0 {
				t.Fatalf("a Platform is watched, not polled: %v", result)
			}
			h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionFalse, ReasonPlatformNotReady)
			h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionDatabaseReady, metav1.ConditionUnknown, ReasonWaiting)
			h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionUnknown, ReasonWaiting)
			h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionUnknown, ReasonNotDeployed)
			h.wantCondition("edges", operatorv1alpha1.ConditionReady, metav1.ConditionFalse, resources.ReasonNotReady)
			if h.kcp.calls != 0 {
				t.Fatal("kcp was asked before the Platform was Ready")
			}
			if len(h.writes) != 1 || h.writes[0] != "status" {
				t.Fatalf("want the status patch and nothing else, got %v", h.writes)
			}
		})
	}
}

func TestPlatformMissingAndAddonUnknown(t *testing.T) {
	h := newHarness(t,
		testAddon("edges", func(a *operatorv1alpha1.PlatformAddon) { a.Spec.PlatformRef.Name = "other" }),
		testAddon("nonesuch"))
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionFalse, ReasonPlatformNotFound)
	h.reconcile("nonesuch")
	condition := h.wantCondition("nonesuch", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionFalse, ReasonUnknownAddon)
	if !strings.Contains(condition.Message, "spec.custom") || !strings.Contains(condition.Message, "edges") {
		t.Fatalf("the message should name the catalog and spec.custom: %s", condition.Message)
	}
}

func TestRequiredAddons(t *testing.T) {
	const requirements = operatorv1alpha1.PlatformAddonConditionRequirementsReady
	// agents requires ai and edges.
	agents := func() *operatorv1alpha1.PlatformAddon {
		return testAddon("agents", func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "agents-db", Key: "url"}
		})
	}

	t.Run("missing", func(t *testing.T) {
		h := newHarness(t, agents(), availableAddon("edges"))
		if result := h.reconcile("agents"); result.RequeueAfter != 0 {
			t.Fatalf("a missing requirement is watched for, not polled: %v", result)
		}
		condition := h.wantCondition("agents", requirements, metav1.ConditionFalse, ReasonRequiredAddonsNotAvailable)
		if !strings.Contains(condition.Message, "no PlatformAddon ai") || strings.Contains(condition.Message, "PlatformAddon edges") {
			t.Fatalf("the message should name ai and only ai: %s", condition.Message)
		}
		if len(h.jobs(componentInit)) != 0 {
			t.Fatal("init ran before the required add-ons were there")
		}
	})

	t.Run("of another platform", func(t *testing.T) {
		other := availableAddon("ai")
		other.Spec.PlatformRef.Name = "other"
		h := newHarness(t, agents(), availableAddon("edges"), other)
		h.reconcile("agents")
		h.wantCondition("agents", requirements, metav1.ConditionFalse, ReasonRequiredAddonsNotAvailable)
	})

	t.Run("not available", func(t *testing.T) {
		h := newHarness(t, agents(), availableAddon("edges"), testAddon("ai"))
		h.reconcile("agents")
		condition := h.wantCondition("agents", requirements, metav1.ConditionFalse, ReasonRequiredAddonsNotAvailable)
		if !strings.Contains(condition.Message, "PlatformAddon ai is not Available yet") {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
	})

	t.Run("available", func(t *testing.T) {
		h := newHarness(t, agents(), availableAddon("edges"), availableAddon("ai"), secret("agents-db", map[string]string{"url": "postgres://x"}))
		h.reconcile("agents")
		h.wantCondition("agents", requirements, metav1.ConditionTrue, resources.ReasonReady)
		if len(h.jobs(componentInit)) != 1 {
			t.Fatal("init did not start once the required add-ons were Available")
		}
	})

	t.Run("optional installed but not available", func(t *testing.T) {
		h := newHarness(t, agents(), availableAddon("edges"), availableAddon("ai"), testAddon("code"), secret("agents-db", map[string]string{"url": "postgres://x"}))
		if result := h.reconcile("agents"); result.RequeueAfter != 0 {
			t.Fatalf("an unready optional add-on is watched for, not polled: %v", result)
		}
		condition := h.wantCondition("agents", requirements, metav1.ConditionFalse, ReasonRequiredAddonsNotAvailable)
		if !strings.Contains(condition.Message, "PlatformAddon code is not Available yet") {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
		if len(h.jobs(componentInit)) != 0 {
			t.Fatal("init ran while an installed optional add-on was not Available")
		}
	})

	t.Run("optional on another platform does not block", func(t *testing.T) {
		other := testAddon("code", func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.PlatformRef.Name = "other"
		})
		h := newHarness(t, agents(), availableAddon("edges"), availableAddon("ai"), other, secret("agents-db", map[string]string{"url": "postgres://x"}))
		h.reconcile("agents")
		h.wantCondition("agents", requirements, metav1.ConditionTrue, resources.ReasonReady)
		if len(h.jobs(componentInit)) != 1 {
			t.Fatal("optional add-on on another platform blocked init")
		}
	})

	t.Run("deleting optional does not block", func(t *testing.T) {
		now := metav1.Now()
		deleting := testAddon("code", func(a *operatorv1alpha1.PlatformAddon) {
			a.Finalizers = []string{operatorv1alpha1.Finalizer}
			a.DeletionTimestamp = &now
		})
		h := newHarness(t, agents(), availableAddon("edges"), availableAddon("ai"), deleting, secret("agents-db", map[string]string{"url": "postgres://x"}))
		h.reconcile("agents")
		h.wantCondition("agents", requirements, metav1.ConditionTrue, resources.ReasonReady)
		if len(h.jobs(componentInit)) != 1 {
			t.Fatal("deleting optional add-on blocked init")
		}
	})

	t.Run("optional available unblocks init", func(t *testing.T) {
		h := newHarness(t, agents(), availableAddon("edges"), availableAddon("ai"), availableAddon("code"), secret("agents-db", map[string]string{"url": "postgres://x"}))
		h.reconcile("agents")
		h.wantCondition("agents", requirements, metav1.ConditionTrue, resources.ReasonReady)
		if len(h.jobs(componentInit)) != 1 {
			t.Fatal("init did not start once installed optional add-ons were Available")
		}
	})

	t.Run("optional added later reruns init without flapping while unready", func(t *testing.T) {
		h := newHarness(t, agents(), availableAddon("edges"), availableAddon("ai"), secret("agents-db", map[string]string{"url": "postgres://x"}))
		h.install("agents")
		firstJob := h.oneJob(componentInit).Name
		firstHash := h.addon("agents").Status.InitHash

		// Installing an optional add-on after initial init does not flap
		// RequirementsReady or rerun init while it is still starting up.
		if err := h.client.Create(t.Context(), testAddon("code")); err != nil {
			t.Fatal(err)
		}
		h.reconcile("agents")
		h.wantCondition("agents", requirements, metav1.ConditionTrue, resources.ReasonReady)
		h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionTrue, ReasonInitialized)
		if h.oneJob(componentInit).Name != firstJob {
			t.Fatal("init reran before optional add-on published its export")
		}

		// Once the optional add-on becomes Available, init reruns with a new hash.
		code := h.addon("code")
		code.Status.Conditions = availableAddon("code").Status.Conditions
		if err := h.client.Status().Update(t.Context(), code); err != nil {
			t.Fatal(err)
		}
		h.reconcile("agents")
		h.wantCondition("agents", requirements, metav1.ConditionTrue, resources.ReasonReady)
		h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
		secondJob := h.oneJob(componentInit)
		if secondJob.Name == firstJob {
			t.Fatal("init did not rerun after optional add-on became Available")
		}
		h.finish(secondJob, batchv1.JobComplete)
		h.reconcile("agents")
		withCodeHash := h.addon("agents").Status.InitHash
		if withCodeHash == "" || withCodeHash == firstHash {
			t.Fatalf("initHash did not change when optional add-on became Available: %q", withCodeHash)
		}

		// Starting deletion of the optional add-on (finalizer still present)
		// keeps the existing hash until deletion completes, avoiding races
		// while the optional add-on unpublishes.
		if err := h.client.Delete(t.Context(), h.addon("code")); err != nil {
			t.Fatal(err)
		}
		h.reconcile("agents")
		h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionTrue, ReasonInitialized)
		if h.addon("agents").Status.InitHash != withCodeHash {
			t.Fatalf("initHash changed before optional add-on finished deleting: %q", h.addon("agents").Status.InitHash)
		}

		// Once the optional add-on finishes deleting, the init hash changes
		// back and init reruns.
		deletingCode := h.addon("code")
		deletingCode.Finalizers = nil
		if err := h.client.Update(t.Context(), deletingCode); err != nil {
			t.Fatal(err)
		}
		h.reconcile("agents")
		h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
		thirdJob := h.oneJob(componentInit)
		if thirdJob.Name == secondJob.Name {
			t.Fatal("init did not rerun after optional add-on was removed")
		}
		h.finish(thirdJob, batchv1.JobComplete)
		h.reconcile("agents")
		if h.addon("agents").Status.InitHash != firstHash {
			t.Fatalf("initHash = %q after removing optional add-on, want %q", h.addon("agents").Status.InitHash, firstHash)
		}
	})
}

func TestDependentsAreReconciledWhenARequirementChanges(t *testing.T) {
	// foreign requires ai and code too, but this one is another Platform's.
	foreign := testAddon("foreign", func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.PlatformRef.Name = "other"
		a.Spec.Custom = &operatorv1alpha1.CustomAddon{
			Requires: []operatorv1alpha1.AddonRequirement{{Name: "ai"}, {Name: "code"}},
		}
	})
	h := newHarness(t, testAddon("ai"), testAddon("edges"), testAddon("agents"), foreign, testAddon("code"))

	var got []string
	for _, request := range h.reconciler.dependents(t.Context(), testAddon("ai")) {
		got = append(got, request.Name)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"agents"}) {
		t.Fatalf("of this Platform's add-ons agents requires ai, got %v", got)
	}
	var optionalGot []string
	for _, request := range h.reconciler.dependents(t.Context(), testAddon("code")) {
		optionalGot = append(optionalGot, request.Name)
	}
	slices.Sort(optionalGot)
	if !slices.Equal(optionalGot, []string{"agents"}) {
		t.Fatalf("of this Platform's add-ons agents optionally uses code, got %v", optionalGot)
	}
	var otherGot []string
	otherCode := testAddon("code", func(a *operatorv1alpha1.PlatformAddon) { a.Spec.PlatformRef.Name = "other" })
	for _, request := range h.reconciler.dependents(t.Context(), otherCode) {
		otherGot = append(otherGot, request.Name)
	}
	if !slices.Equal(otherGot, []string{"foreign"}) {
		t.Fatalf("on platform other only foreign uses code, got %v", otherGot)
	}
	unusedCode := testAddon("code", func(a *operatorv1alpha1.PlatformAddon) { a.Spec.PlatformRef.Name = "unused" })
	if got := h.reconciler.dependents(t.Context(), unusedCode); len(got) != 0 {
		t.Fatalf("nothing on unused platform requires code, got %v", got)
	}
	if got := h.reconciler.dependents(t.Context(), testAddon("agents")); len(got) != 0 {
		t.Fatalf("nothing requires agents, got %v", got)
	}
}

func TestWorkspaceNotThereYet(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.kcp.ready, h.kcp.missing = false, "kcp has no workspace yet"

	if result := h.reconcile("edges"); result.RequeueAfter != workspacePoll {
		t.Fatalf("kcp is polled every %s, got %v", workspacePoll, result)
	}
	condition := h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionFalse, ReasonWorkspaceNotReady)
	if condition.Message != "kcp has no workspace yet" {
		t.Fatalf("unexpected message: %s", condition.Message)
	}
	if h.kcp.asked != "root:railgrid:system:addons:edges" {
		t.Fatalf("asked kcp for %q", h.kcp.asked)
	}
	// The database step ran; init did not.
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionDatabaseReady, metav1.ConditionTrue, ReasonNoDatabase)
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionUnknown, ReasonWaiting)
	if len(h.jobs(componentInit)) != 0 {
		t.Fatal("init ran without a workspace")
	}

	// kcp not answering is polled the same way, not returned as an error.
	h.kcp.err = errors.New("connection refused")
	if result := h.reconcile("edges"); result.RequeueAfter != workspacePoll {
		t.Fatalf("got %v", result)
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionFalse, ReasonWorkspaceNotReady)

	h.kcp.ready, h.kcp.err = true, nil
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionTrue, resources.ReasonReady)
	if len(h.jobs(componentInit)) != 1 {
		t.Fatal("init did not start once the workspace was there")
	}
}

func TestInitJob(t *testing.T) {
	h := newHarness(t, testAddon("edges", func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.Env = []corev1.EnvVar{{Name: "EXTRA", Value: "1"}}
	}))
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
	if h.addon("edges").Status.InitHash != "" {
		t.Fatal("initHash was recorded before init succeeded")
	}

	job := h.oneJob(componentInit)
	if !strings.HasPrefix(job.Name, "railgrid-addon-edges-init-") || !metav1.IsControlledBy(job, h.addon("edges")) {
		t.Fatalf("Job %s is not the add-on's init Job", job.Name)
	}
	pod := job.Spec.Template.Spec
	container := pod.Containers[0]
	if container.Image != "ghcr.io/railgrid/railgrid-edges:v2.0.0" {
		t.Fatalf("image %s", container.Image)
	}
	wantArgs := []string{
		"init",
		"--url=https://railgrid-addon-edges.railgrid-system.svc:8088",
		"--write-kubeconfig-secret=railgrid-system/railgrid-addon-edges-kubeconfig",
	}
	if !slices.Equal(container.Args, wantArgs) {
		t.Fatalf("args %v, want %v", container.Args, wantArgs)
	}
	env := envOf(container)
	if env[catalog.InitKubeconfigEnv].Value != "/etc/railgrid/admin/kubeconfig" {
		t.Fatalf("init must be given its kubeconfig or it installs into the hosting cluster: %v", container.Env)
	}
	if env["EXTRA"].Value != "1" {
		t.Fatalf("spec.env did not reach init: %v", container.Env)
	}
	if _, set := env[catalog.ServeKubeconfigEnv]; set {
		t.Fatal("init reads the server's kubeconfig variable before its own; it must be unset")
	}
	if pod.ServiceAccountName != "railgrid-addon-edges-init" || pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatalf("pod runs as %q, restart %s", pod.ServiceAccountName, pod.RestartPolicy)
	}
	if !*pod.SecurityContext.RunAsNonRoot || *container.SecurityContext.AllowPrivilegeEscalation {
		t.Fatal("the init pod is not restricted")
	}
	// A Job's pod must not be selected as one of the server's.
	if _, has := job.Spec.Template.Labels[resources.LabelName]; has {
		t.Fatal("the init pod carries the label the server's Service and Deployment select on")
	}
	if len(pod.Volumes) != 1 || pod.Volumes[0].Secret.SecretName != "railgrid-addon-edges-admin-kubeconfig" ||
		container.VolumeMounts[0].MountPath != "/etc/railgrid/admin" {
		t.Fatalf("the admin kubeconfig is not mounted: %+v", pod.Volumes)
	}

	// The admin kubeconfig addresses the add-on's workspace with the same CA.
	admin := &corev1.Secret{}
	h.get("railgrid-addon-edges-admin-kubeconfig", admin)
	config, err := clientcmd.Load(admin.Data[resources.KubeconfigKey])
	if err != nil {
		t.Fatal(err)
	}
	cluster := config.Clusters[config.Contexts[config.CurrentContext].Cluster]
	if cluster.Server != "https://railgrid-hub.railgrid-system.svc:6443/clusters/root:railgrid:system:addons:edges" ||
		string(cluster.CertificateAuthorityData) != "the-ca" {
		t.Fatalf("admin kubeconfig addresses %s", cluster.Server)
	}

	// The server's kubeconfig Secret is there, empty and owned, and the
	// Job's identity may read and update that one Secret.
	kubeconfig := &corev1.Secret{}
	h.get("railgrid-addon-edges-kubeconfig", kubeconfig)
	if len(kubeconfig.Data) != 0 || !metav1.IsControlledBy(kubeconfig, h.addon("edges")) {
		t.Fatalf("kubeconfig Secret: data %v, owners %v", kubeconfig.Data, kubeconfig.OwnerReferences)
	}
	role := &rbacv1.Role{}
	h.get("railgrid-addon-edges-init", role)
	wantRules := []rbacv1.PolicyRule{{
		APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{"railgrid-addon-edges-kubeconfig"}, Verbs: []string{"get", "update"},
	}}
	if len(role.Rules) != 1 || !slices.Equal(role.Rules[0].Verbs, wantRules[0].Verbs) ||
		!slices.Equal(role.Rules[0].ResourceNames, wantRules[0].ResourceNames) || !slices.Equal(role.Rules[0].Resources, wantRules[0].Resources) {
		t.Fatalf("role rules %+v", role.Rules)
	}
	binding := &rbacv1.RoleBinding{}
	h.get("railgrid-addon-edges-init", binding)
	if binding.RoleRef.Name != role.Name || binding.RoleRef.Kind != "Role" || len(binding.Subjects) != 1 ||
		binding.Subjects[0].Name != pod.ServiceAccountName || binding.Subjects[0].Namespace != testNamespace {
		t.Fatalf("binding %+v", binding)
	}
	if !h.exists("railgrid-addon-edges-init", &corev1.ServiceAccount{}) {
		t.Fatal("no ServiceAccount")
	}

	// Another pass with nothing changed makes no second Job and no server.
	h.reconcile("edges")
	if h.oneJob(componentInit).Name != job.Name {
		t.Fatal("unchanged inputs made another Job")
	}
	if h.exists(resources.AddonDeploymentName(testAddon("edges")), &appsv1.Deployment{}) {
		t.Fatal("the server was deployed before init succeeded")
	}
}

func TestInitSuccessDeploysTheServer(t *testing.T) {
	h := newHarness(t, testAddon("edges", func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.Replicas = ptr.To[int32](2)
		a.Spec.Resources = corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")}}
		a.Spec.Env = []corev1.EnvVar{{Name: "EXTRA", Value: "1"}}
		a.Spec.Config = &runtime.RawExtension{Raw: []byte(`{"allowUnverifiedSSHHostKey":true}`)}
	}))
	h.reconcile("edges")
	job := h.oneJob(componentInit)
	h.completeInit("edges")
	h.reconcile("edges")

	addon := h.addon("edges")
	if resources.AddonInitJobName(addon, addon.Status.InitHash) != job.Name {
		t.Fatalf("status.initHash %q is not the hash of Job %s", addon.Status.InitHash, job.Name)
	}
	if addon.Status.URL != "https://railgrid-addon-edges.railgrid-system.svc:8088" ||
		addon.Status.KubeconfigSecretRef == nil || addon.Status.KubeconfigSecretRef.Name != "railgrid-addon-edges-kubeconfig" ||
		addon.Status.KubeconfigSecretRef.Key != "kubeconfig" {
		t.Fatalf("status %+v", addon.Status)
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionTrue, ReasonInitialized)
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonRollingOut)

	service := &corev1.Service{}
	h.get("railgrid-addon-edges", service)
	if len(service.Spec.Ports) != 1 || service.Spec.Ports[0].Port != 8088 ||
		service.Spec.Selector[resources.LabelName] != "railgrid-addon-edges" {
		t.Fatalf("service %+v", service.Spec)
	}

	deployment := &appsv1.Deployment{}
	h.get("railgrid-addon-edges", deployment)
	pod := deployment.Spec.Template.Spec
	container := pod.Containers[0]
	if *deployment.Spec.Replicas != 2 || deployment.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType {
		t.Fatalf("replicas %d, strategy %s", *deployment.Spec.Replicas, deployment.Spec.Strategy.Type)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("the server must not have a token for the hosting cluster")
	}
	if !*pod.SecurityContext.RunAsNonRoot || *container.SecurityContext.AllowPrivilegeEscalation ||
		pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault ||
		!slices.Equal(container.SecurityContext.Capabilities.Drop, []corev1.Capability{"ALL"}) {
		t.Fatal("the server pod is not restricted")
	}
	if !slices.Equal(container.Args, []string{"serve"}) || container.Image != "ghcr.io/railgrid/railgrid-edges:v2.0.0" {
		t.Fatalf("container %s %v", container.Image, container.Args)
	}
	env := envOf(container)
	for name, want := range map[string]string{
		catalog.ServeKubeconfigEnv: "/etc/railgrid/kubeconfig/kubeconfig",
		catalog.PortEnv:            "8088",
		catalog.ExternalURLEnv:     "https://api.example.com",
		"EXTRA":                    "1",
		"RAILGRID_EDGES_ALLOW_UNVERIFIED_SSH_HOST_KEY": "true",
	} {
		if env[name].Value != want {
			t.Fatalf("%s=%q, want %q", name, env[name].Value, want)
		}
	}
	if env["POD_IP"].ValueFrom == nil {
		t.Fatal("edges runs two replicas only with POD_IP")
	}
	if len(container.Ports) != 3 || container.ReadinessProbe.HTTPGet.Path != catalog.ReadinessPath || container.LivenessProbe.HTTPGet.Path != catalog.LivenessPath {
		t.Fatalf("ports %v", container.Ports)
	}
	if container.Resources.Requests.Cpu().String() != "100m" {
		t.Fatalf("resources %v", container.Resources)
	}
	if len(pod.Volumes) != 2 || pod.Volumes[0].Secret.SecretName != "railgrid-addon-edges-kubeconfig" || container.VolumeMounts[0].MountPath != "/etc/railgrid/kubeconfig" {
		t.Fatalf("volumes %+v", pod.Volumes)
	}
	if pod.Volumes[1].Secret == nil || pod.Volumes[1].Secret.SecretName != "railgrid-addon-edges-tls" || container.VolumeMounts[1].MountPath != "/etc/railgrid/tls" {
		t.Fatalf("the serving certificate is not mounted: %+v", pod.Volumes)
	}
	firstHash := deployment.Spec.Template.Annotations[secretsHashAnnotation]
	if firstHash == "" {
		t.Fatal("no hash of the mounted Secrets on the pod template")
	}

	h.rollOut("edges")
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionTrue, ReasonAvailable)
	h.wantCondition("edges", operatorv1alpha1.ConditionReady, metav1.ConditionTrue, resources.ReasonReady)

	// A steady pass writes nothing and keeps the Job. kcp, which cannot be
	// watched, was asked a moment ago: the pass takes that answer, and asks
	// for the next pass when the recheck is due.
	asked := h.kcp.calls
	h.writes = nil
	h.now = h.now.Add(time.Minute)
	if result := h.reconcile("edges"); result.RequeueAfter != workspaceRecheck-time.Minute {
		t.Fatalf("a steady pass asks for the recheck of kcp in %s, got %v", workspaceRecheck-time.Minute, result)
	}
	if len(h.writes) != 0 {
		t.Fatalf("a pass with nothing to do wrote %v", h.writes)
	}
	if h.kcp.calls != asked {
		t.Fatal("kcp was asked again before the recheck of an initialized add-on was due")
	}
	// Once it is due, kcp is asked again.
	h.now = h.now.Add(workspaceRecheck)
	if result := h.reconcile("edges"); result.RequeueAfter != workspaceRecheck {
		t.Fatalf("the recheck asks for the next one in %s, got %v", workspaceRecheck, result)
	}
	if h.kcp.calls != asked+1 {
		t.Fatal("kcp was not asked again for the workspace of an add-on that is initialized")
	}

	// A changed kubeconfig rolls the pods.
	h.writeKubeconfig("edges", "another-kubeconfig")
	h.reconcile("edges")
	h.get("railgrid-addon-edges", deployment)
	if deployment.Spec.Template.Annotations[secretsHashAnnotation] == firstHash {
		t.Fatal("a changed kubeconfig Secret did not change the pod template")
	}
}

func TestChangedInputsRunInitBeforeTheRollout(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.install("edges")
	first := h.oneJob(componentInit).Name
	firstHash := h.addon("edges").Status.InitHash

	addon := h.addon("edges")
	addon.Spec.Image = "example.com/edges:next"
	if err := h.client.Update(t.Context(), addon); err != nil {
		t.Fatal(err)
	}
	h.reconcile("edges")

	job := h.oneJob(componentInit)
	if job.Name == first {
		t.Fatal("a new image did not make a new init Job")
	}
	if job.Spec.Template.Spec.Containers[0].Image != "example.com/edges:next" {
		t.Fatalf("the new Job runs %s", job.Spec.Template.Spec.Containers[0].Image)
	}
	condition := h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
	if !strings.Contains(condition.Message, "keeps running") {
		t.Fatalf("unexpected message: %s", condition.Message)
	}
	// The server is not rolled, and still reported as running.
	deployment := &appsv1.Deployment{}
	h.get("railgrid-addon-edges", deployment)
	if image := deployment.Spec.Template.Spec.Containers[0].Image; image != "ghcr.io/railgrid/railgrid-edges:v2.0.0" {
		t.Fatalf("the server was rolled to %s before init succeeded", image)
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionTrue, ReasonAvailable)
	h.wantCondition("edges", operatorv1alpha1.ConditionReady, metav1.ConditionFalse, resources.ReasonNotReady)
	if h.addon("edges").Status.InitHash != firstHash {
		t.Fatal("initHash changed before the new init succeeded")
	}

	h.finish(job, batchv1.JobComplete)
	h.reconcile("edges")
	h.get("railgrid-addon-edges", deployment)
	if image := deployment.Spec.Template.Spec.Containers[0].Image; image != "example.com/edges:next" {
		t.Fatalf("the server runs %s after init succeeded", image)
	}
	if hash := h.addon("edges").Status.InitHash; hash == firstHash || resources.AddonInitJobName(addon, hash) != job.Name {
		t.Fatalf("initHash %q", hash)
	}
}

func TestInitFailureIsReportedAndRetried(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.reconcile("edges")
	job := h.oneJob(componentInit)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: job.Name + "-x", Labels: map[string]string{jobrunner.NameLabel: job.Name}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: "init", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: "this workspace has no Addon \"edges\"\n"}},
		}}},
	}
	if err := h.client.Create(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	h.finish(job, batchv1.JobFailed)

	if result := h.reconcile("edges"); result.RequeueAfter != initRetryInterval {
		t.Fatalf("a failed Job is run again after %s, got %v", initRetryInterval, result)
	}
	condition := h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitFailed)
	for _, want := range []string{job.Name, "BackoffLimitExceeded", `this workspace has no Addon "edges"`} {
		if !strings.Contains(condition.Message, want) {
			t.Fatalf("the message should contain %q: %s", want, condition.Message)
		}
	}
	if h.exists(resources.AddonDeploymentName(testAddon("edges")), &appsv1.Deployment{}) {
		t.Fatal("the server was deployed after a failed init")
	}

	// Later the failed Job is deleted, and the pass after that makes it anew.
	h.now = h.now.Add(initRetryInterval + time.Second)
	h.reconcile("edges")
	if len(h.jobs(componentInit)) != 0 {
		t.Fatal("the failed Job was not deleted for its retry")
	}
	h.reconcile("edges")
	if again := h.oneJob(componentInit); again.Name != job.Name || jobrunner.Finished(again) != nil {
		t.Fatalf("the retry is Job %s", again.Name)
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
}

// setHub brings the hub's workload to the status given.
func (h *harness) setHub(hub client.Object) {
	h.t.Helper()
	hub.SetResourceVersion("")
	if err := h.client.Status().Update(h.t.Context(), hub); err != nil {
		h.t.Fatal(err)
	}
}

// hubStatefulSet is the hub's workload of a Platform with embedded kcp.
func hubStatefulSet(mutate func(*appsv1.StatefulSetStatus)) *appsv1.StatefulSet {
	p := platform()
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: resources.HubWorkloadName(p), Generation: 3, Labels: resources.Labels(p, resources.ComponentHub)},
		Spec:       appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)},
		Status: appsv1.StatefulSetStatus{
			ObservedGeneration: 3, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, CurrentRevision: "hub-2", UpdateRevision: "hub-2",
		},
	}
	if mutate != nil {
		mutate(&sts.Status)
	}
	return sts
}

// init is not started against a hub that is not there, is rolling out or is
// not ready, in either kind of workload, and the condition says what of the
// hub it waits for. It starts in the pass that finds the hub ready.
func TestInitWaitsForTheHub(t *testing.T) {
	embedded := func() *operatorv1alpha1.Platform {
		p := platform()
		p.Spec.KCP.Embedded = &operatorv1alpha1.EmbeddedKCP{}
		return p
	}
	for _, tc := range []struct {
		name     string
		platform *operatorv1alpha1.Platform
		// hub is the workload init waits for, nil for none, and ready the
		// one it runs against.
		hub, ready client.Object
		want       string
	}{{
		name: "no Deployment yet", platform: platform(), ready: hubDeployment(true),
		want: "Deployment railgrid-hub does not exist yet",
	}, {
		name: "Deployment rolling out", platform: platform(), hub: hubDeployment(false), ready: hubDeployment(true),
		want: "Deployment railgrid-hub is rolling out",
	}, {
		name: "no StatefulSet yet", platform: embedded(), ready: hubStatefulSet(nil),
		want: "StatefulSet railgrid-hub does not exist yet",
	}, {
		name: "StatefulSet not observed", platform: embedded(), ready: hubStatefulSet(nil),
		hub:  hubStatefulSet(func(s *appsv1.StatefulSetStatus) { s.ObservedGeneration = 2 }),
		want: "has not been observed at its current generation",
	}, {
		name: "StatefulSet on an earlier revision", platform: embedded(), ready: hubStatefulSet(nil),
		hub:  hubStatefulSet(func(s *appsv1.StatefulSetStatus) { s.UpdateRevision = "hub-3" }),
		want: "StatefulSet railgrid-hub is rolling out",
	}, {
		name: "StatefulSet's pod not ready: kcp is starting", platform: embedded(), ready: hubStatefulSet(nil),
		hub:  hubStatefulSet(func(s *appsv1.StatefulSetStatus) { s.ReadyReplicas = 0 }),
		want: "StatefulSet railgrid-hub has 0 of 1 replica(s) ready",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.platform, testAddon("edges"))
			// The harness's default hub is a Deployment that is rolled out.
			if err := h.client.Delete(t.Context(), hubDeployment(true)); err != nil {
				t.Fatal(err)
			}
			if tc.hub != nil {
				if err := h.client.Create(t.Context(), tc.hub); err != nil {
					t.Fatal(err)
				}
			}
			h.reconcile("edges")
			condition := h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonWaitingForHub)
			if !strings.Contains(condition.Message, tc.want) || !strings.Contains(condition.Message, "Platform "+testPlatform) {
				t.Fatalf("the message should say %q of Platform %s: %s", tc.want, testPlatform, condition.Message)
			}
			if jobs := h.jobs(componentInit); len(jobs) != 0 {
				t.Fatalf("init was started against a hub that is not ready: %s", jobs[0].Name)
			}

			if tc.hub != nil {
				h.setHub(tc.ready)
			} else if err := h.client.Create(t.Context(), tc.ready); err != nil {
				t.Fatal(err)
			}
			h.reconcile("edges")
			h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
			h.oneJob(componentInit)
		})
	}
}

// The Job makes one attempt, and ends: the next attempt is the controller's
// to start, against a hub that is ready.
func TestInitJobMakesOneAttempt(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.reconcile("edges")
	spec := h.oneJob(componentInit).Spec
	if ptr.Deref(spec.BackoffLimit, -1) != 0 {
		t.Fatalf("backoffLimit %v: the Job controller would start pods whatever the hub is doing", spec.BackoffLimit)
	}
	if ptr.Deref(spec.ActiveDeadlineSeconds, 0) != int64(initDeadline/time.Second) {
		t.Fatalf("activeDeadlineSeconds %v, want %s", spec.ActiveDeadlineSeconds, initDeadline)
	}
}

// A hub that restarts under an init leaves the Job that runs alone. Once it
// has failed it is not run again while the hub is away, however long that
// takes, and is as soon as the hub is back.
func TestFailedInitIsRunAgainOnlyAgainstAReadyHub(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.reconcile("edges")
	job := h.oneJob(componentInit)

	h.setHub(hubDeployment(false))
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
	if running := h.oneJob(componentInit); running.UID != job.UID || !running.DeletionTimestamp.IsZero() {
		t.Fatal("the Job that runs was not left to end")
	}

	h.finish(job, batchv1.JobFailed)
	h.now = h.now.Add(10 * initRetryInterval)
	if result := h.reconcile("edges"); result.RequeueAfter != workspaceRecheck {
		t.Fatalf("the hub's rollout is watched, not polled: %v", result)
	}
	condition := h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonWaitingForHub)
	for _, want := range []string{job.Name + " failed", "run again once the hub of Platform " + testPlatform, "Deployment railgrid-hub is rolling out"} {
		if !strings.Contains(condition.Message, want) {
			t.Fatalf("the message should contain %q: %s", want, condition.Message)
		}
	}
	if failed := h.oneJob(componentInit); jobrunner.Finished(failed) == nil {
		t.Fatal("the failed Job was replaced while the hub was rolling out")
	}

	h.setHub(hubDeployment(true))
	h.reconcile("edges")
	if len(h.jobs(componentInit)) != 0 {
		t.Fatal("the failed Job was not deleted for its retry once the hub was ready")
	}
	h.reconcile("edges")
	if again := h.oneJob(componentInit); jobrunner.Finished(again) != nil {
		t.Fatal("init was not run again")
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
}

// adminReader is an API server whose admin kubeconfig Secret is ahead of the
// cache.
type adminReader struct {
	client.Reader
	kubeconfig []byte
}

func (r adminReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.Reader.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if s, ok := obj.(*corev1.Secret); ok && key.Name == "railgrid-kcp-admin-kubeconfig" {
		s.Data = map[string][]byte{resources.KubeconfigKey: r.kubeconfig}
	}
	return nil
}

// Embedded kcp gives its admin a new token on every start. The init that is
// started is given the one the API server has, not the cache's.
func TestInitRunsWithTheAdminTokenOfTheHubsLastStart(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.reconciler.apiReader = adminReader{Reader: h.client, kubeconfig: adminKubeconfigWithToken(t, "token-of-this-start")}
	h.reconcile("edges")
	h.oneJob(componentInit)

	admin := &corev1.Secret{}
	h.get("railgrid-addon-edges-admin-kubeconfig", admin)
	config, err := clientcmd.Load(admin.Data[resources.KubeconfigKey])
	if err != nil {
		t.Fatal(err)
	}
	if token := config.AuthInfos[config.Contexts[config.CurrentContext].AuthInfo].Token; token != "token-of-this-start" {
		t.Fatalf("init is given the token %q", token)
	}
}

func TestInitThatLeftNoKubeconfigIsRunAgain(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.reconcile("edges")
	h.finish(h.oneJob(componentInit), batchv1.JobComplete)
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonKubeconfigNotWritten)
	if len(h.jobs(componentInit)) != 0 || h.addon("edges").Status.InitHash != "" {
		t.Fatal("an init without a kubeconfig was taken as done")
	}
}

func TestInvalidSpecIsReported(t *testing.T) {
	h := newHarness(t,
		testAddon("edges", func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Config = &runtime.RawExtension{Raw: []byte(`{"nonesuch":true}`)}
		}),
		testAddon("ai", func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Env = []corev1.EnvVar{{Name: catalog.ServeKubeconfigEnv, Value: "/elsewhere"}}
		}),
		testAddon("code", func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.RuntimeClusterRef = &operatorv1alpha1.LocalObjectReference{Name: "runtime"}
		}))
	h.reconcile("edges")
	condition := h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInvalidSpec)
	if !strings.Contains(condition.Message, "nonesuch") {
		t.Fatalf("unexpected message: %s", condition.Message)
	}
	h.reconcile("ai")
	h.wantCondition("ai", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInvalidSpec)
	h.reconcile("code")
	h.wantCondition("code", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionFalse, ReasonInvalidSpec)
	if len(h.jobs(componentInit)) != 0 {
		t.Fatal("init ran for a spec the add-on does not take")
	}
}

func TestInfrastructureNeedsAReadyRuntimeCluster(t *testing.T) {
	const requirements = operatorv1alpha1.PlatformAddonConditionRequirementsReady
	withRef := func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.RuntimeClusterRef = &operatorv1alpha1.LocalObjectReference{Name: "runtime"}
	}
	cluster := func(status metav1.ConditionStatus) *operatorv1alpha1.RuntimeCluster {
		return &operatorv1alpha1.RuntimeCluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "runtime", Generation: 4},
			Spec: operatorv1alpha1.RuntimeClusterSpec{
				KubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "runtime-kubeconfig", Key: "value"},
				Gateway: &operatorv1alpha1.RuntimeClusterGateway{
					Name: "apps", Namespace: "gateways", AppBaseDomain: "apps.example.com", PublicPort: ptr.To[int32](8443),
				},
			},
			Status: operatorv1alpha1.RuntimeClusterStatus{
				Conditions:          readyCondition(4, status),
				KubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "runtime-kubeconfig", Key: "value"},
			},
		}
	}

	t.Run("no reference", func(t *testing.T) {
		h := newHarness(t, testAddon("infrastructure"))
		h.reconcile("infrastructure")
		condition := h.wantCondition("infrastructure", requirements, metav1.ConditionFalse, ReasonRuntimeClusterNotFound)
		if !strings.Contains(condition.Message, "spec.runtimeClusterRef") {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
	})
	t.Run("missing", func(t *testing.T) {
		h := newHarness(t, testAddon("infrastructure", withRef))
		h.reconcile("infrastructure")
		h.wantCondition("infrastructure", requirements, metav1.ConditionFalse, ReasonRuntimeClusterNotFound)
	})
	t.Run("not ready", func(t *testing.T) {
		h := newHarness(t, testAddon("infrastructure", withRef), cluster(metav1.ConditionFalse))
		h.reconcile("infrastructure")
		h.wantCondition("infrastructure", requirements, metav1.ConditionFalse, ReasonRuntimeClusterNotReady)
		if len(h.jobs(componentInit)) != 0 {
			t.Fatal("init ran without a runtime cluster")
		}
	})
	t.Run("ready without a kubeconfig in its status", func(t *testing.T) {
		c := cluster(metav1.ConditionTrue)
		c.Status.KubeconfigSecretRef = nil
		h := newHarness(t, testAddon("infrastructure", withRef), c)
		h.reconcile("infrastructure")
		condition := h.wantCondition("infrastructure", requirements, metav1.ConditionFalse, ReasonRuntimeClusterNotReady)
		if !strings.Contains(condition.Message, "status.kubeconfigSecretRef") {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
	})
	t.Run("ready", func(t *testing.T) {
		h := newHarness(t, testAddon("infrastructure", withRef), cluster(metav1.ConditionTrue),
			secret("runtime-kubeconfig", map[string]string{"value": "runtime"}))
		h.reconcile("infrastructure")
		h.wantCondition("infrastructure", requirements, metav1.ConditionTrue, resources.ReasonReady)
		h.completeInit("infrastructure")
		h.reconcile("infrastructure")

		deployment := &appsv1.Deployment{}
		h.get("railgrid-addon-infrastructure", deployment)
		pod := deployment.Spec.Template.Spec
		env := envOf(pod.Containers[0])
		for name, want := range map[string]string{
			"KRO_KUBECONFIG":             "/etc/railgrid/runtime/kubeconfig",
			"RAILGRID_APP_BASE_DOMAIN":   "apps.example.com",
			"RAILGRID_GATEWAY_NAME":      "apps",
			"RAILGRID_GATEWAY_NAMESPACE": "gateways",
			"RAILGRID_APP_PUBLIC_PORT":   "8443",
		} {
			if env[name].Value != want {
				t.Fatalf("%s=%q, want %q", name, env[name].Value, want)
			}
		}
		var mounted bool
		for _, volume := range pod.Volumes {
			if volume.Secret != nil && volume.Secret.SecretName == "runtime-kubeconfig" {
				mounted = volume.Secret.Items[0].Key == "value" && volume.Secret.Items[0].Path == "kubeconfig"
			}
		}
		if !mounted {
			t.Fatalf("the runtime cluster's kubeconfig is not mounted: %+v", pod.Volumes)
		}

		// A new runtime kubeconfig rolls the pods.
		before := deployment.Spec.Template.Annotations[secretsHashAnnotation]
		runtimeSecret := &corev1.Secret{}
		h.get("runtime-kubeconfig", runtimeSecret)
		runtimeSecret.Data["value"] = []byte("rotated")
		if err := h.client.Update(t.Context(), runtimeSecret); err != nil {
			t.Fatal(err)
		}
		h.reconcile("infrastructure")
		h.get("railgrid-addon-infrastructure", deployment)
		if deployment.Spec.Template.Annotations[secretsHashAnnotation] == before {
			t.Fatal("a changed runtime kubeconfig did not change the pod template")
		}
	})
	t.Run("add-on Gateway and endpoint CA", func(t *testing.T) {
		c := cluster(metav1.ConditionTrue)
		c.Spec.AddonGateway = &operatorv1alpha1.RuntimeClusterAddonGateway{
			Name: "addons", Namespace: "envoy", BaseDomain: "addons.example.com", Port: ptr.To[int32](9443),
		}
		caName := testPlatform + "-addon-endpoint-ca"
		h := newHarness(t, testAddon("infrastructure", withRef), c,
			secret("runtime-kubeconfig", map[string]string{"value": "runtime"}))
		h.reconcile("infrastructure")
		h.completeInit("infrastructure")
		h.reconcile("infrastructure")

		deployment := &appsv1.Deployment{}
		h.get("railgrid-addon-infrastructure", deployment)
		env := envOf(deployment.Spec.Template.Spec.Containers[0])
		for name, want := range map[string]string{
			"RAILGRID_ADDON_GATEWAY_NAME":      "addons",
			"RAILGRID_ADDON_GATEWAY_NAMESPACE": "envoy",
			"RAILGRID_ADDON_BASE_DOMAIN":       "addons.example.com",
			"RAILGRID_ADDON_PUBLIC_PORT":       "9443",
		} {
			if env[name].Value != want {
				t.Fatalf("%s=%q, want %q", name, env[name].Value, want)
			}
		}
		// No CA yet: nothing is mounted, and the add-on says why each
		// add-on Instance cannot run.
		if _, set := env["RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE"]; set {
			t.Fatal("the endpoint CA is named before the Platform has one")
		}

		// The Platform's CA arrives: it is mounted, named, and rolls the pods.
		before := deployment.Spec.Template.Annotations[secretsHashAnnotation]
		if err := h.client.Create(t.Context(), secret(caName, map[string]string{"tls.crt": "cert", "tls.key": "key", "ca.crt": "cert"})); err != nil {
			t.Fatal(err)
		}
		h.reconcile("infrastructure")
		h.get("railgrid-addon-infrastructure", deployment)
		pod := deployment.Spec.Template.Spec
		env = envOf(pod.Containers[0])
		if env["RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE"].Value != "/etc/railgrid/addon-endpoint-ca/tls.crt" ||
			env["RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE"].Value != "/etc/railgrid/addon-endpoint-ca/tls.key" {
			t.Fatalf("endpoint CA env: %v / %v", env["RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE"], env["RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE"])
		}
		var mounted bool
		for _, volume := range pod.Volumes {
			if volume.Secret != nil && volume.Secret.SecretName == caName {
				mounted = len(volume.Secret.Items) == 2
			}
		}
		if !mounted {
			t.Fatalf("the endpoint CA is not mounted with its key: %+v", pod.Volumes)
		}
		if deployment.Spec.Template.Annotations[secretsHashAnnotation] == before {
			t.Fatal("the endpoint CA's arrival did not change the pod template")
		}
	})
}

func TestReplicaRuleAndDataVolume(t *testing.T) {
	t.Run("violation", func(t *testing.T) {
		// code keeps bundles on one replica's disk unless they go to S3.
		h := newHarness(t, testAddon("code", func(a *operatorv1alpha1.PlatformAddon) { a.Spec.Replicas = ptr.To[int32](2) }))
		h.reconcile("code")
		h.completeInit("code")
		h.reconcile("code")
		condition := h.wantCondition("code", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonReplicasNotAllowed)
		if !strings.Contains(condition.Message, "CODE_BUNDLE_STORE=s3") {
			t.Fatalf("the catalog's message should be shown: %s", condition.Message)
		}
		if h.exists("railgrid-addon-code", &appsv1.Deployment{}) {
			t.Fatal("the server was deployed with replicas it does not run with")
		}
	})

	t.Run("files in flight are scratch space", func(t *testing.T) {
		// code's bundles are transient: no claim at one replica either.
		h := newHarness(t, testAddon("code"))
		h.reconcile("code")
		h.completeInit("code")
		h.reconcile("code")
		if h.exists("railgrid-addon-code-data", &corev1.PersistentVolumeClaim{}) {
			t.Fatal("a claim was made for files that need not outlive the pod")
		}
		deployment := &appsv1.Deployment{}
		h.get("railgrid-addon-code", deployment)
		if deployment.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType {
			t.Fatalf("strategy %+v", deployment.Spec.Strategy)
		}
		pod := deployment.Spec.Template.Spec
		if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == "data" && v.EmptyDir != nil }) {
			t.Fatalf("want an emptyDir for the data directory: %+v", pod.Volumes)
		}
		if got := envOf(pod.Containers[0])["CODE_COMMIT_BUNDLE_DIR"].Value; got != "/var/lib/railgrid/bundles" {
			t.Fatalf("CODE_COMMIT_BUNDLE_DIR=%q", got)
		}
	})

	agents := func(mutate ...func(*operatorv1alpha1.PlatformAddon)) []client.Object {
		addon := testAddon("agents", append([]func(*operatorv1alpha1.PlatformAddon){func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "agents-db", Key: "url"}
		}}, mutate...)...)
		return []client.Object{addon, availableAddon("edges"), availableAddon("ai"), secret("agents-db", map[string]string{"url": "postgres://x"})}
	}

	t.Run("durable files get a volume claim", func(t *testing.T) {
		h := newHarness(t, agents()...)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		claim := &corev1.PersistentVolumeClaim{}
		h.get("railgrid-addon-agents-data", claim)
		if len(claim.OwnerReferences) != 0 {
			t.Fatal("the data claim must outlive its PlatformAddon")
		}
		if size := claim.Spec.Resources.Requests[corev1.ResourceStorage]; size.String() != "10Gi" || claim.Spec.StorageClassName != nil {
			t.Fatalf("claim of %s, class %v; want the default 10Gi of the default class", size.String(), claim.Spec.StorageClassName)
		}
		deployment := &appsv1.Deployment{}
		h.get("railgrid-addon-agents", deployment)
		if deployment.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || deployment.Spec.Strategy.RollingUpdate != nil {
			t.Fatalf("strategy %+v", deployment.Spec.Strategy)
		}
		pod := deployment.Spec.Template.Spec
		if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool {
			return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim.Name
		}) {
			t.Fatalf("the claim is not mounted: %+v", pod.Volumes)
		}
		if got := envOf(pod.Containers[0])["AGENTS_BLOB_DIR"].Value; got != "/var/lib/railgrid/blobs" {
			t.Fatalf("AGENTS_BLOB_DIR=%q", got)
		}
	})

	t.Run("spec.storage sizes the claim, once", func(t *testing.T) {
		h := newHarness(t, agents(func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Storage = &operatorv1alpha1.AddonStorage{Size: resource.MustParse("50Gi"), StorageClassName: ptr.To("fast")}
		})...)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		claim := &corev1.PersistentVolumeClaim{}
		h.get("railgrid-addon-agents-data", claim)
		if size := claim.Spec.Resources.Requests[corev1.ResourceStorage]; size.String() != "50Gi" || ptr.Deref(claim.Spec.StorageClassName, "") != "fast" {
			t.Fatalf("claim of %s, class %v", size.String(), claim.Spec.StorageClassName)
		}

		// A claim cannot be changed: a later size is reported, not applied.
		addon := h.addon("agents")
		addon.Spec.Storage.Size = resource.MustParse("100Gi")
		if err := h.client.Update(t.Context(), addon); err != nil {
			t.Fatal(err)
		}
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		h.rollOut("agents")
		h.reconcile("agents")
		condition := h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionTrue, ReasonAvailable)
		if !strings.Contains(condition.Message, "100Gi") || !strings.Contains(condition.Message, "50Gi") {
			t.Fatalf("the message should name the size that was not applied: %s", condition.Message)
		}
		h.get("railgrid-addon-agents-data", claim)
		if size := claim.Spec.Resources.Requests[corev1.ResourceStorage]; size.String() != "50Gi" {
			t.Fatalf("the claim was changed to %s", size.String())
		}
	})

	t.Run("spec.storage on an add-on without durable files", func(t *testing.T) {
		h := newHarness(t, testAddon("code", func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Storage = &operatorv1alpha1.AddonStorage{Size: resource.MustParse("50Gi")}
		}))
		h.reconcile("code")
		h.completeInit("code")
		h.reconcile("code")
		condition := h.wantCondition("code", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonInvalidSpec)
		if !strings.Contains(condition.Message, "spec.storage") {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
	})

	t.Run("replicas that must share files need a shared volume", func(t *testing.T) {
		// The blobs go to the object store, but the working copies have
		// none: each replica would serve its own.
		h := newHarness(t, agents(func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Replicas = ptr.To[int32](2)
			a.Spec.Config = &runtime.RawExtension{Raw: []byte(`{"blobStore":"s3"}`)}
		})...)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		condition := h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonReplicasNotAllowed)
		if !strings.Contains(condition.Message, "AGENTS_WORKSPACE_ROOT") || !strings.Contains(condition.Message, "ReadWriteMany") {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
		if h.exists("railgrid-addon-agents", &appsv1.Deployment{}) {
			t.Fatal("a Deployment was made at a replica count the add-on does not run correctly with")
		}
	})

	t.Run("replicas share a ReadWriteMany volume", func(t *testing.T) {
		h := newHarness(t, agents(func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Replicas = ptr.To[int32](2)
			a.Spec.Config = &runtime.RawExtension{Raw: []byte(`{"blobStore":"s3"}`)}
			a.Spec.Storage = &operatorv1alpha1.AddonStorage{StorageClassName: ptr.To("nfs"), AccessMode: operatorv1alpha1.StorageReadWriteMany}
		})...)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		claim := &corev1.PersistentVolumeClaim{}
		h.get("railgrid-addon-agents-shared-data", claim)
		if !slices.Equal(claim.Spec.AccessModes, []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}) {
			t.Fatalf("access modes %v", claim.Spec.AccessModes)
		}
		if h.exists("railgrid-addon-agents-data", &corev1.PersistentVolumeClaim{}) {
			t.Fatal("a ReadWriteOnce claim was made too")
		}
		deployment := &appsv1.Deployment{}
		h.get("railgrid-addon-agents", deployment)
		// Every pod mounts the claim, so the old ones need not go first.
		if deployment.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType {
			t.Fatalf("strategy %+v", deployment.Spec.Strategy)
		}
		if !slices.ContainsFunc(deployment.Spec.Template.Spec.Volumes, func(v corev1.Volume) bool {
			return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim.Name
		}) {
			t.Fatalf("the claim is not mounted: %+v", deployment.Spec.Template.Spec.Volumes)
		}
	})
}

// TestScratchDirectoriesStayOffTheClaim checks the pod of an add-on with both
// kinds of directory: the claim holds the durable ones, and one that is only
// scratch space gets the pod's own over its path.
func TestScratchDirectoriesStayOffTheClaim(t *testing.T) {
	entry := catalog.Custom("mixed", catalog.CustomInput{})
	entry.DataDirs = []catalog.DataDir{
		{Env: "MIXED_FILES", Subdir: "files", Durable: true},
		{Env: "MIXED_CACHE", Subdir: "cache"},
	}
	p := &pass{addon: testAddon("mixed"), entry: entry, platform: platform()}

	persistent := serverPodTemplate(p, nil, true, true, nil, "hash", corev1.PodTemplateSpec{}).Spec
	mounts := map[string]corev1.VolumeMount{}
	for _, mount := range persistent.Containers[0].VolumeMounts {
		mounts[mount.MountPath] = mount
	}
	if mounts["/var/lib/railgrid"].Name != "data" || mounts["/var/lib/railgrid/cache"].Name != "scratch" || mounts["/var/lib/railgrid/cache"].SubPath != "cache" {
		t.Errorf("mounts %+v", persistent.Containers[0].VolumeMounts)
	}
	if _, mounted := mounts["/var/lib/railgrid/files"]; mounted {
		t.Error("the durable directory was given scratch space")
	}
	volumes := map[string]corev1.VolumeSource{}
	for _, volume := range persistent.Volumes {
		volumes[volume.Name] = volume.VolumeSource
	}
	if volumes["data"].PersistentVolumeClaim == nil || volumes["scratch"].EmptyDir == nil {
		t.Errorf("volumes %+v", persistent.Volumes)
	}

	// Without a claim everything is scratch space already.
	scratch := serverPodTemplate(p, nil, true, false, nil, "hash", corev1.PodTemplateSpec{}).Spec
	if len(scratch.Volumes) != 3 || scratch.Volumes[1].EmptyDir == nil {
		t.Errorf("volumes without a claim: %+v", scratch.Volumes)
	}
}

// TestGatewayCAIsHandedToTheAddonThatUsesIt checks spec.gateway.caSecretRef
// of the Platform: the edges add-on mounts the bundle and is told its path,
// a changed bundle rolls its pods, and an add-on that does not read it is
// left alone.
func TestGatewayCAIsHandedToTheAddonThatUsesIt(t *testing.T) {
	p := platform()
	p.Spec.Gateway.CASecretRef = &operatorv1alpha1.SecretKeyReference{Name: "gateway-ca", Key: "bundle.pem"}
	ca := secret("gateway-ca", map[string]string{"bundle.pem": "one CA"})
	h := newHarness(t, p, ca, testAddon("edges"), testAddon("ai"))

	h.reconcile("edges")
	h.completeInit("edges")
	h.reconcile("edges")
	deployment := &appsv1.Deployment{}
	h.get("railgrid-addon-edges", deployment)
	pod := deployment.Spec.Template.Spec
	if got := envOf(pod.Containers[0])[catalog.ExternalCAFileEnv].Value; got != "/etc/railgrid/external-ca/ca.crt" {
		t.Fatalf("%s=%q", catalog.ExternalCAFileEnv, got)
	}
	if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool {
		return v.Secret != nil && v.Secret.SecretName == "gateway-ca" && v.Secret.Items[0].Key == "bundle.pem" && v.Secret.Items[0].Path == "ca.crt"
	}) {
		t.Fatalf("the bundle is not mounted: %+v", pod.Volumes)
	}
	if !slices.ContainsFunc(pod.Containers[0].VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.MountPath == "/etc/railgrid/external-ca" && m.ReadOnly
	}) {
		t.Fatalf("the bundle is not mounted: %+v", pod.Containers[0].VolumeMounts)
	}

	before := deployment.Spec.Template.Annotations[secretsHashAnnotation]
	ca.Data["bundle.pem"] = []byte("another CA")
	if err := h.client.Update(t.Context(), ca); err != nil {
		t.Fatal(err)
	}
	h.reconcile("edges")
	h.get("railgrid-addon-edges", deployment)
	if deployment.Spec.Template.Annotations[secretsHashAnnotation] == before {
		t.Fatal("a changed CA bundle did not change the pod template")
	}

	h.reconcile("ai")
	h.completeInit("ai")
	h.reconcile("ai")
	h.get("railgrid-addon-ai", deployment)
	if _, set := envOf(deployment.Spec.Template.Spec.Containers[0])[catalog.ExternalCAFileEnv]; set {
		t.Fatal("an add-on that does not read the bundle was given it")
	}
	if slices.ContainsFunc(deployment.Spec.Template.Spec.Volumes, func(v corev1.Volume) bool { return v.Secret != nil && v.Secret.SecretName == "gateway-ca" }) {
		t.Fatal("an add-on that does not read the bundle mounts it")
	}

	t.Run("a bundle that is not there", func(t *testing.T) {
		h := newHarness(t, p, testAddon("edges"))
		h.reconcile("edges")
		h.completeInit("edges")
		h.reconcile("edges")
		h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonExternalCANotReady)
		if h.exists("railgrid-addon-edges", &appsv1.Deployment{}) {
			t.Fatal("the server was deployed without the bundle it hands to agents")
		}
	})
}

// TestURLOverride checks spec.url: it is what init registers with kcp and
// what status reports, and changing it runs init again.
func TestURLOverride(t *testing.T) {
	h := newHarness(t, testAddon("edges", func(a *operatorv1alpha1.PlatformAddon) { a.Spec.URL = "https://edges.example.com" }))
	h.reconcile("edges")
	job := h.oneJob(componentInit)
	if args := job.Spec.Template.Spec.Containers[0].Args; !slices.Contains(args, "--url=https://edges.example.com") {
		t.Fatalf("init args %v", args)
	}
	h.completeInit("edges")
	h.reconcile("edges")
	if got := h.addon("edges").Status.URL; got != "https://edges.example.com" {
		t.Fatalf("status.url=%q", got)
	}
	// kcp verifies the server by that name: it is on the certificate, next
	// to the Service's.
	var tls corev1.Secret
	if err := h.client.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "railgrid-addon-edges-tls"}, &tls); err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(tls.Data["tls.crt"])
	if block == nil {
		t.Fatal("the serving certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"edges.example.com", "railgrid-addon-edges." + testNamespace + ".svc"} {
		if !slices.Contains(cert.DNSNames, name) {
			t.Errorf("the serving certificate is for %v, want %s among them", cert.DNSNames, name)
		}
	}

	addon := h.addon("edges")
	addon.Spec.URL = ""
	if err := h.client.Update(t.Context(), addon); err != nil {
		t.Fatal(err)
	}
	h.reconcile("edges")
	again := h.oneJob(componentInit)
	if again.Name == job.Name || !slices.Contains(again.Spec.Template.Spec.Containers[0].Args, "--url=https://railgrid-addon-edges."+testNamespace+".svc:8088") {
		t.Fatalf("init was not run again for the Service's address: %s %v", again.Name, again.Spec.Template.Spec.Containers[0].Args)
	}
}

// TestCustomAddon checks an add-on outside the catalog: it waits for the
// add-ons it says it requires, and gets the common settings and its database
// in the variable it names.
func TestCustomAddon(t *testing.T) {
	custom := testAddon("my-addon", func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.Image = "example.com/my-addon:1"
		a.Spec.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "my-db", Key: "url"}
		a.Spec.Custom = &operatorv1alpha1.CustomAddon{
			Port: 9000, Database: true, DatabaseEnv: "MY_DATABASE",
			Requires: []operatorv1alpha1.AddonRequirement{{Name: "edges"}},
		}
	})
	h := newHarness(t, custom, testAddon("edges"), secret("my-db", map[string]string{"url": "postgres://x"}))

	h.reconcile("my-addon")
	condition := h.wantCondition("my-addon", operatorv1alpha1.PlatformAddonConditionRequirementsReady, metav1.ConditionFalse, ReasonRequiredAddonsNotAvailable)
	if !strings.Contains(condition.Message, "edges") {
		t.Fatalf("unexpected message: %s", condition.Message)
	}
	// The add-on it requires reconciles it when it changes.
	requests := h.reconciler.dependents(t.Context(), h.addon("edges"))
	if len(requests) != 1 || requests[0].Name != "my-addon" {
		t.Fatalf("dependents of edges: %v", requests)
	}

	h.install("edges")
	h.reconcile("my-addon")
	h.completeInit("my-addon")
	h.reconcile("my-addon")
	deployment := &appsv1.Deployment{}
	h.get("railgrid-addon-my-addon", deployment)
	container := deployment.Spec.Template.Spec.Containers[0]
	env := envOf(container)
	if env[catalog.PortEnv].Value != "9000" || env[catalog.ExternalURLEnv].Value != "https://api.example.com" ||
		env[catalog.SDKKubeconfigEnv].Value == "" || env[catalog.SDKTLSCertEnv].Value == "" || env[catalog.SDKKCPClientCAEnv].Value == "" {
		t.Fatalf("common settings: %+v", container.Env)
	}
	if _, set := env[catalog.ServeKubeconfigEnv]; set {
		t.Fatalf("a custom add-on is built on the SDK, which does not read %s: %+v", catalog.ServeKubeconfigEnv, container.Env)
	}
	if ref := env["MY_DATABASE"].ValueFrom; ref == nil || ref.SecretKeyRef.Name != "my-db" {
		t.Fatalf("MY_DATABASE %+v", env["MY_DATABASE"])
	}
	if container.Image != "example.com/my-addon:1" || container.ReadinessProbe == nil || container.ReadinessProbe.HTTPGet.Path != catalog.ReadinessPath {
		t.Fatalf("container %+v", container)
	}
	if !slices.ContainsFunc(container.Ports, func(port corev1.ContainerPort) bool { return port.ContainerPort == 9000 }) {
		t.Fatalf("ports %+v", container.Ports)
	}
}

// TestSidecars checks that a sidecar runs beside the server with the
// server's security profile and none of its files, and that a pod of the
// server alone is what it was before there were sidecars.
func TestSidecars(t *testing.T) {
	limits := corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")}
	h := newHarness(t,
		testAddon("edges"),
		testAddon("my-addon", func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Image = "example.com/my-addon:1"
			a.Spec.Custom = &operatorv1alpha1.CustomAddon{Port: 9000}
			a.Spec.Sidecars = []operatorv1alpha1.AddonSidecar{{
				Name:    "browser",
				Image:   "example.com/headless:1",
				Command: []string{"/headless"},
				Args:    []string{"--remote-debugging-port=9222"},
				Env: []corev1.EnvVar{
					{Name: "TZ", Value: "UTC"},
					// Refused by the API; an object that has it gets no Secret.
					{Name: "TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: "some"}, Key: "token"}}},
				},
				Resources: corev1.ResourceRequirements{Limits: limits},
			}}
		}))

	for _, name := range []string{"edges", "my-addon"} {
		h.reconcile(name)
		h.completeInit(name)
		h.reconcile(name)
	}

	alone := &appsv1.Deployment{}
	h.get("railgrid-addon-edges", alone)
	if got := alone.Spec.Template; len(got.Spec.Containers) != 1 || got.Annotations[defaultContainerAnnotation] != "" {
		t.Fatalf("an add-on without sidecars: %d containers, annotations %v", len(got.Spec.Containers), got.Annotations)
	}

	deployment := &appsv1.Deployment{}
	h.get("railgrid-addon-my-addon", deployment)
	pod := deployment.Spec.Template
	if len(pod.Spec.Containers) != 2 || pod.Spec.Containers[0].Name != serverContainer || pod.Annotations[defaultContainerAnnotation] != serverContainer {
		t.Fatalf("containers %+v, annotations %v", pod.Spec.Containers, pod.Annotations)
	}
	server, sidecar := pod.Spec.Containers[0], pod.Spec.Containers[1]
	if sidecar.Name != "browser" || sidecar.Image != "example.com/headless:1" ||
		!slices.Equal(sidecar.Command, []string{"/headless"}) || !slices.Equal(sidecar.Args, []string{"--remote-debugging-port=9222"}) ||
		!sidecar.Resources.Limits.Memory().Equal(resource.MustParse("512Mi")) {
		t.Fatalf("sidecar %+v", sidecar)
	}
	// None of the server's files, and none of its environment.
	if len(sidecar.VolumeMounts) != 0 || len(sidecar.Ports) != 0 || len(server.VolumeMounts) == 0 {
		t.Fatalf("sidecar mounts %+v ports %+v; server mounts %d", sidecar.VolumeMounts, sidecar.Ports, len(server.VolumeMounts))
	}
	env := envOf(sidecar)
	if len(sidecar.Env) != 2 || env["TZ"].Value != "UTC" || env["TOKEN"].ValueFrom != nil {
		t.Fatalf("sidecar env %+v", sidecar.Env)
	}
	if _, set := env[catalog.SDKKubeconfigEnv]; set {
		t.Fatalf("the sidecar was given the server's environment: %+v", sidecar.Env)
	}
	if sc := sidecar.SecurityContext; sc == nil || ptr.Deref(sc.AllowPrivilegeEscalation, true) || sc.Capabilities == nil ||
		!slices.Contains(sc.Capabilities.Drop, corev1.Capability("ALL")) {
		t.Fatalf("sidecar security context %+v", sidecar.SecurityContext)
	}

	// Reconciling again changes nothing: the sidecar is written with the
	// defaults the API server would give it.
	before := deployment.ResourceVersion
	h.reconcile("my-addon")
	h.get("railgrid-addon-my-addon", deployment)
	if deployment.ResourceVersion != before {
		t.Fatalf("an unchanged spec rewrote the Deployment (%s to %s)", before, deployment.ResourceVersion)
	}

	// Taking the sidecar away leaves the server's pod as one without any.
	addon := h.addon("my-addon")
	addon.Spec.Sidecars = nil
	if err := h.client.Update(t.Context(), addon); err != nil {
		t.Fatal(err)
	}
	h.reconcile("my-addon")
	h.get("railgrid-addon-my-addon", deployment)
	if got := deployment.Spec.Template; len(got.Spec.Containers) != 1 || got.Annotations[defaultContainerAnnotation] != "" {
		t.Fatalf("after removal: %d containers, annotations %v", len(got.Spec.Containers), got.Annotations)
	}
}

// TestPublicRouteIsOwnedByTheAddon checks that an add-on's route is its own:
// collected with it, and taken away again when the Platform's routes stop
// being managed.
func TestPublicRouteIsOwnedByTheAddon(t *testing.T) {
	addon := testAddon("agents", func(a *operatorv1alpha1.PlatformAddon) {
		a.Spec.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "agents-db", Key: "url"}
	})
	h := newHarness(t, addon, availableAddon("edges"), availableAddon("ai"), secret("agents-db", map[string]string{"url": "postgres://x"}))
	h.reconcile("agents")
	h.completeInit("agents")
	h.reconcile("agents")

	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(resources.HTTPRouteGVK)
	h.get(resources.AddonRouteName(addon), route)
	if !metav1.IsControlledBy(route, addon) {
		t.Fatalf("the route is controlled by %v, want the PlatformAddon", route.GetOwnerReferences())
	}
	if route.GetLabels()[resources.LabelAddon] != "agents" {
		t.Fatalf("labels %v", route.GetLabels())
	}

	p := &operatorv1alpha1.Platform{}
	h.get(testPlatform, p)
	p.Spec.Gateway.ManageRoutes = ptr.To(false)
	if err := h.client.Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	h.reconcile("agents")
	if h.exists(resources.AddonRouteName(addon), route) {
		t.Fatal("the route outlived spec.gateway.manageRoutes")
	}
}

func TestStatusIsWrittenOnceAtTheEndOfAPass(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	check := func(stage string) {
		t.Helper()
		var statusWrites int
		for _, w := range h.writes {
			if w == "status" {
				statusWrites++
			}
		}
		if statusWrites > 1 {
			t.Fatalf("%s: status was written %d times: %v", stage, statusWrites, h.writes)
		}
		if statusWrites == 1 && h.writes[len(h.writes)-1] != "status" {
			t.Fatalf("%s: status was not the last write: %v", stage, h.writes)
		}
		if slices.ContainsFunc(h.writes, func(w string) bool {
			return strings.HasSuffix(w, "PlatformAddon/edges") || strings.Contains(w, "Platform/")
		}) {
			t.Fatalf("%s: the controller wrote a PlatformAddon's or the Platform's main resource: %v", stage, h.writes)
		}
		h.writes = nil
	}

	h.reconcile("edges")
	if len(h.writes) < 2 {
		t.Fatalf("the first pass should create the init Job and patch status: %v", h.writes)
	}
	check("first pass")
	h.completeInit("edges")
	h.writes = nil
	h.reconcile("edges")
	check("after init")
	h.rollOut("edges")
	h.writes = nil
	h.reconcile("edges")
	check("after the rollout")
	if h.addon("edges").Status.ObservedGeneration != 1 {
		t.Fatal("observedGeneration was not recorded")
	}
}

func TestAgentsPublicListener(t *testing.T) {
	agents := func(mutate ...func(*operatorv1alpha1.PlatformAddon)) *operatorv1alpha1.PlatformAddon {
		return testAddon("agents", append([]func(*operatorv1alpha1.PlatformAddon){func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "agents-db", Key: "url"}
		}}, mutate...)...)
	}
	objects := func(addon *operatorv1alpha1.PlatformAddon, extra ...client.Object) []client.Object {
		return append([]client.Object{addon, availableAddon("edges"), availableAddon("ai"), secret("agents-db", map[string]string{"url": "postgres://x"})}, extra...)
	}
	route := func(h *harness) (*unstructured.Unstructured, bool) {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(resources.HTTPRouteGVK)
		return u, h.exists("railgrid-addon-agents-public", u)
	}

	t.Run("published on the platform's host", func(t *testing.T) {
		h := newHarness(t, objects(agents())...)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")

		u, exists := route(h)
		if !exists {
			t.Fatal("no HTTPRoute for the public listener")
		}
		hostnames, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "hostnames")
		rules, _, _ := unstructured.NestedSlice(u.Object, "spec", "rules")
		if !slices.Equal(hostnames, []string{"console.example.com"}) || len(rules) != 3 {
			t.Fatalf("route %v", u.Object["spec"])
		}
		backends, _, _ := unstructured.NestedSlice(rules[0].(map[string]any), "backendRefs")
		backend := backends[0].(map[string]any)
		if backend["name"] != "railgrid-addon-agents" || backend["port"] != int64(8093) {
			t.Fatalf("backend %v", backend)
		}

		service := &corev1.Service{}
		h.get("railgrid-addon-agents", service)
		if len(service.Spec.Ports) != 2 {
			t.Fatalf("the Service should carry the public listener: %v", service.Spec.Ports)
		}
		deployment := &appsv1.Deployment{}
		h.get("railgrid-addon-agents", deployment)
		env := envOf(deployment.Spec.Template.Spec.Containers[0])
		if env["AGENTS_PUBLIC_URL"].Value != "https://console.example.com" {
			t.Fatalf("AGENTS_PUBLIC_URL=%q", env["AGENTS_PUBLIC_URL"].Value)
		}
		ref := env["AGENTS_DATABASE_URL"].ValueFrom
		if ref == nil || ref.SecretKeyRef.Name != "agents-db" || ref.SecretKeyRef.Key != "url" {
			t.Fatalf("AGENTS_DATABASE_URL %+v", env["AGENTS_DATABASE_URL"])
		}
	})

	t.Run("an address of the user's own is theirs to route", func(t *testing.T) {
		h := newHarness(t, objects(agents(func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Config = &runtime.RawExtension{Raw: []byte(`{"publicURL":"https://hooks.example.com"}`)}
		}))...)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		if _, exists := route(h); exists {
			t.Fatal("a route was made for an address the user routes")
		}
		deployment := &appsv1.Deployment{}
		h.get("railgrid-addon-agents", deployment)
		if got := envOf(deployment.Spec.Template.Spec.Containers[0])["AGENTS_PUBLIC_URL"].Value; got != "https://hooks.example.com" {
			t.Fatalf("AGENTS_PUBLIC_URL=%q", got)
		}
	})

	t.Run("routes not managed", func(t *testing.T) {
		p := platform()
		p.Spec.Gateway = operatorv1alpha1.PlatformGateway{ManageRoutes: ptr.To(false)}
		h := newHarness(t, objects(agents(), p)...)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		if _, exists := route(h); exists {
			t.Fatal("a route was made although the Platform's routes are not managed")
		}
		deployment := &appsv1.Deployment{}
		h.get("railgrid-addon-agents", deployment)
		if _, set := envOf(deployment.Spec.Template.Spec.Containers[0])["AGENTS_PUBLIC_URL"]; set {
			t.Fatal("a public URL was set that nothing routes")
		}
	})
}

func TestWorkspaceKubeconfig(t *testing.T) {
	// A kubeconfig that names files cannot be mounted elsewhere.
	config := clientcmdapi.NewConfig()
	config.Clusters["c"] = &clientcmdapi.Cluster{Server: "https://kcp:6443", CertificateAuthority: "/etc/ca.crt"}
	config.AuthInfos["u"] = &clientcmdapi.AuthInfo{Token: "t"}
	config.Contexts["c"] = &clientcmdapi.Context{Cluster: "c", AuthInfo: "u"}
	config.CurrentContext = "c"
	data, err := clientcmd.Write(*config)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := workspaceKubeconfig(data, "root:a"); err == nil {
		t.Error("a kubeconfig naming a CA file was accepted")
	}

	h := newHarness(t, testAddon("edges"), secret("railgrid-kcp-admin-kubeconfig", map[string]string{resources.KubeconfigKey: string(data)}))
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonAdminKubeconfigInvalid)
}

// mustNotLeak fails when the admin password is in v's JSON form.
func mustNotLeak(t *testing.T, what string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), adminPassword) {
		t.Fatalf("%s contains the admin database password", what)
	}
}
