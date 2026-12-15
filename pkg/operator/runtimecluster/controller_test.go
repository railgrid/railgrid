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

package runtimecluster

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

const (
	testNamespace = "railgrid-system"
	testName      = "runtime"
	testSecret    = "runtime-kubeconfig"
	testKey       = "kubeconfig"
)

// testKubeconfig carries its credentials inline, as the controller requires.
const testKubeconfig = `apiVersion: v1
kind: Config
current-context: runtime
contexts:
- name: runtime
  context: {cluster: runtime, user: operator}
clusters:
- name: runtime
  cluster: {server: "https://runtime.example.com:6443"}
users:
- name: operator
  user: {token: not-a-real-token}
`

// fakeCluster is a runtime cluster held in a fake client. It answers Version
// with what the test sets.
type fakeCluster struct {
	client     client.Client
	version    string
	versionErr error
}

func (f *fakeCluster) Version(context.Context) (string, error) { return f.version, f.versionErr }
func (f *fakeCluster) Client() client.Client                   { return f.client }

// harness is a RuntimeCluster controller over a fake hosting cluster and a
// fake runtime cluster.
type harness struct {
	t          *testing.T
	hosting    client.Client
	remote     *fakeCluster
	reconciler *Reconciler
	// connects counts the clients made of the runtime cluster, and
	// connectErr fails making one.
	connects   int
	connectErr error
}

// newHarness returns a harness whose hosting cluster holds the RuntimeCluster
// (after mutate) and its kubeconfig Secret, and whose runtime cluster holds
// remoteObjects.
func newHarness(t *testing.T, mutate func(*operatorv1alpha1.RuntimeCluster), remoteObjects ...client.Object) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	cluster := &operatorv1alpha1.RuntimeCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: testName, Generation: 4},
		Spec: operatorv1alpha1.RuntimeClusterSpec{
			KubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: testSecret, Key: testKey},
			Kro:                 operatorv1alpha1.RuntimeClusterKro{Managed: ptr.To(true)},
		},
	}
	if mutate != nil {
		mutate(cluster)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: testSecret},
		Data:       map[string][]byte{testKey: []byte(testKubeconfig)},
	}

	h := &harness{t: t}
	h.hosting = fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(cluster, secret).
		WithStatusSubresource(&operatorv1alpha1.RuntimeCluster{}).
		Build()
	h.remote = &fakeCluster{
		client:  fake.NewClientBuilder().WithScheme(remoteScheme).WithObjects(remoteObjects...).Build(),
		version: "v1.35.0",
	}
	h.reconciler = NewReconciler(h.hosting, scheme, func(config *rest.Config) (Cluster, error) {
		h.connects++
		if config.Host != "https://runtime.example.com:6443" {
			t.Errorf("connected to %q, not the kubeconfig's server", config.Host)
		}
		if config.Timeout != requestTimeout {
			t.Errorf("requests are bounded by %s, want %s", config.Timeout, requestTimeout)
		}
		return h.remote, h.connectErr
	})
	return h
}

// reconcile runs one pass and returns its result and the RuntimeCluster as
// the hosting cluster then has it.
func (h *harness) reconcile() (ctrl.Result, *operatorv1alpha1.RuntimeCluster) {
	h.t.Helper()
	key := types.NamespacedName{Namespace: testNamespace, Name: testName}
	result, err := h.reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
	if err != nil {
		h.t.Fatalf("Reconcile: %v", err)
	}
	var cluster operatorv1alpha1.RuntimeCluster
	if err := h.hosting.Get(context.Background(), key, &cluster); err != nil {
		h.t.Fatal(err)
	}
	return result, &cluster
}

// expectCondition checks one condition's status and reason and returns it.
func expectCondition(t *testing.T, cluster *operatorv1alpha1.RuntimeCluster, conditionType string, status metav1.ConditionStatus, reason string) metav1.Condition {
	t.Helper()
	condition := meta.FindStatusCondition(cluster.Status.Conditions, conditionType)
	if condition == nil {
		t.Fatalf("condition %s is not set; conditions: %+v", conditionType, cluster.Status.Conditions)
	}
	if condition.Status != status || condition.Reason != reason {
		t.Fatalf("condition %s is %s (%s): %s; want %s (%s)", conditionType, condition.Status, condition.Reason, condition.Message, status, reason)
	}
	if condition.ObservedGeneration != cluster.Generation {
		t.Errorf("condition %s is for generation %d, want %d", conditionType, condition.ObservedGeneration, cluster.Generation)
	}
	return *condition
}

// expectRetry checks that a pass asked to be run again within the bounds of
// a retry.
func expectRetry(t *testing.T, result ctrl.Result, limit time.Duration) {
	t.Helper()
	if result.RequeueAfter < retryMin || result.RequeueAfter > limit {
		t.Errorf("RequeueAfter = %s, want a retry between %s and %s", result.RequeueAfter, retryMin, limit)
	}
}

// kroCRD is the ResourceGraphDefinition CRD as a cluster reports it once it
// serves the kind.
func kroCRD() *unstructured.Unstructured {
	crd := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"group":    "kro.run",
			"versions": []any{map[string]any{"name": kroRGDVersion, "served": true, "storage": true}},
		},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Established", "status": "True"}},
		},
	}}
	crd.SetGroupVersionKind(crdGVK)
	crd.SetName(kroRGDCRDName)
	return crd
}

// kroController is a kro controller Deployment that is available, the way
// its administrator might have installed it.
func kroController(namespace, name, image string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: name, Generation: 2,
			Labels: map[string]string{kroNameLabel: kroNameValue},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](1),
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "kro", Image: image}},
			}},
		},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1},
	}
}

func gatewayObject(namespace, name string) *unstructured.Unstructured {
	gateway := &unstructured.Unstructured{}
	gateway.SetGroupVersionKind(gatewayGVK)
	gateway.SetNamespace(namespace)
	gateway.SetName(name)
	return gateway
}

func TestSecretMissing(t *testing.T) {
	h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) { c.Spec.KubeconfigSecretRef.Name = "absent" })
	result, cluster := h.reconcile()

	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonKubeconfigSecretNotFound)
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, metav1.ConditionUnknown, ReasonClusterUnreachable)
	expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "NotReady")
	// The Secret is watched: there is nothing to poll for.
	if result.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %s, want none", result.RequeueAfter)
	}
	if h.connects != 0 {
		t.Errorf("connected %d times without a kubeconfig", h.connects)
	}
	if cluster.Status.KubeconfigSecretRef != nil {
		t.Errorf("status.kubeconfigSecretRef = %+v without a kubeconfig", cluster.Status.KubeconfigSecretRef)
	}
	if cluster.Status.ObservedGeneration != cluster.Generation {
		t.Errorf("observedGeneration = %d, want %d", cluster.Status.ObservedGeneration, cluster.Generation)
	}
}

func TestKubeconfigInvalid(t *testing.T) {
	for name, tc := range map[string]struct {
		key        string
		kubeconfig string
		want       string
	}{
		"missing key":   {key: "other", kubeconfig: testKubeconfig, want: "has no key"},
		"not yaml":      {key: testKey, kubeconfig: "{{", want: "not a kubeconfig"},
		"no context":    {key: testKey, kubeconfig: "apiVersion: v1\nkind: Config\n", want: "no current context"},
		"exec":          {key: testKey, kubeconfig: strings.Replace(testKubeconfig, "{token: not-a-real-token}", "{exec: {apiVersion: client.authentication.k8s.io/v1, command: sh}}", 1), want: "exec"},
		"token file":    {key: testKey, kubeconfig: strings.Replace(testKubeconfig, "{token: not-a-real-token}", "{tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token}", 1), want: "token file"},
		"client files":  {key: testKey, kubeconfig: strings.Replace(testKubeconfig, "{token: not-a-real-token}", "{client-certificate: /tmp/c, client-key: /tmp/k}", 1), want: "client certificate files"},
		"ca file":       {key: testKey, kubeconfig: strings.Replace(testKubeconfig, `{server: "https://runtime.example.com:6443"}`, `{server: "https://runtime.example.com:6443", certificate-authority: /tmp/ca}`, 1), want: "certificate authority file"},
		"auth provider": {key: testKey, kubeconfig: strings.Replace(testKubeconfig, "{token: not-a-real-token}", "{auth-provider: {name: oidc}}", 1), want: "auth provider"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: testSecret}}
			secret.Data = map[string][]byte{tc.key: []byte(tc.kubeconfig)}
			if err := h.hosting.Update(context.Background(), secret); err != nil {
				t.Fatal(err)
			}
			result, cluster := h.reconcile()

			condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonKubeconfigInvalid)
			if !strings.Contains(condition.Message, tc.want) {
				t.Errorf("message %q does not say %q", condition.Message, tc.want)
			}
			if result.RequeueAfter != 0 || h.connects != 0 {
				t.Errorf("RequeueAfter = %s, connects = %d; want neither", result.RequeueAfter, h.connects)
			}
		})
	}
}

func TestUnreachable(t *testing.T) {
	for name, fail := range map[string]func(*harness){
		"no answer": func(h *harness) { h.remote.versionErr = errors.New("dial tcp: i/o timeout") },
		"no client": func(h *harness) { h.connectErr = errors.New("bad proxy URL") },
		"refused":   func(h *harness) { h.remote.versionErr = apierrors.NewUnauthorized("token expired") },
		"neither":   func(h *harness) { h.connectErr = errors.New("x"); h.remote.versionErr = errors.New("y") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) {
				c.Spec.Gateway = &operatorv1alpha1.RuntimeClusterGateway{Name: "apps", Namespace: "gateways", AppBaseDomain: "apps.example.com"}
				// What an earlier pass saw stays until the cluster says otherwise.
				c.Status.KroVersion = "v0.9.3"
			})
			fail(h)
			result, cluster := h.reconcile()

			condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, ReasonUnreachable)
			if !strings.Contains(condition.Message, "https://runtime.example.com:6443") {
				t.Errorf("message %q does not name the server", condition.Message)
			}
			expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, metav1.ConditionUnknown, ReasonClusterUnreachable)
			expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionGatewayReady, metav1.ConditionUnknown, ReasonClusterUnreachable)
			ready := expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "NotReady")
			if !strings.Contains(ready.Message, "Reachable") {
				t.Errorf("Ready message %q does not point at Reachable", ready.Message)
			}
			expectRetry(t, result, retryMax)
			if cluster.Status.KroVersion != "v0.9.3" {
				t.Errorf("kroVersion = %q, want the last one seen", cluster.Status.KroVersion)
			}

			// Nothing was written to a cluster that did not answer.
			var deployments appsv1.DeploymentList
			if err := h.remote.client.List(context.Background(), &deployments); err != nil {
				t.Fatal(err)
			}
			if len(deployments.Items) != 0 {
				t.Errorf("%d Deployments were written to an unreachable cluster", len(deployments.Items))
			}
		})
	}
}

func TestManagedInstallsKro(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, nil)
	result, cluster := h.reconcile()

	// The first pass applies the bundle and waits for it.
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionTrue, ReasonReachable)
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, metav1.ConditionFalse, ReasonKroInstalling)
	expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "NotReady")
	expectRetry(t, result, rolloutRetryMax)

	remote := h.remote.client
	if err := remote.Get(ctx, types.NamespacedName{Name: kroNamespace}, &corev1.Namespace{}); err != nil {
		t.Errorf("namespace: %v", err)
	}
	var role rbacv1.ClusterRole
	if err := remote.Get(ctx, types.NamespacedName{Name: kroWorkloadsRoleName}, &role); err != nil {
		t.Fatalf("workloads role: %v", err)
	}
	if role.Labels["rbac.kro.run/aggregate-to-controller"] != "true" {
		t.Errorf("the workloads role is not aggregated into kro's: labels %v", role.Labels)
	}
	var aggregated rbacv1.ClusterRole
	if err := remote.Get(ctx, types.NamespacedName{Name: "kro:controller"}, &aggregated); err != nil {
		t.Fatalf("kro's role: %v", err)
	}
	if aggregated.AggregationRule == nil {
		t.Error("kro's role does not aggregate: the workloads role would grant nothing")
	}
	for _, name := range []string{kroRGDCRDName, "graphrevisions.internal.kro.run"} {
		crd := &unstructured.Unstructured{}
		crd.SetGroupVersionKind(crdGVK)
		if err := remote.Get(ctx, types.NamespacedName{Name: name}, crd); err != nil {
			t.Errorf("CRD %s: %v", name, err)
		}
	}
	var deployment appsv1.Deployment
	deploymentKey := types.NamespacedName{Namespace: kroNamespace, Name: kroDeploymentName}
	if err := remote.Get(ctx, deploymentKey, &deployment); err != nil {
		t.Fatalf("deployment: %v", err)
	}
	if image := deployment.Spec.Template.Spec.Containers[0].Image; image != "registry.k8s.io/kro/kro:"+KroVersion {
		t.Errorf("kro's image is %q, not the pinned release", image)
	}

	// The cluster establishes the CRD and rolls the controller out.
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(crdGVK)
	if err := remote.Get(ctx, types.NamespacedName{Name: kroRGDCRDName}, crd); err != nil {
		t.Fatal(err)
	}
	crd.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Established", "status": "True"}}}
	if err := remote.Status().Update(ctx, crd); err != nil {
		t.Fatal(err)
	}
	deployment.Status = appsv1.DeploymentStatus{ObservedGeneration: deployment.Generation, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
	if err := remote.Status().Update(ctx, &deployment); err != nil {
		t.Fatal(err)
	}

	// The next pass applies the same bundle again, changes nothing, and
	// finds kro ready.
	result, cluster = h.reconcile()
	condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, metav1.ConditionTrue, ReasonKroAvailable)
	if !strings.Contains(condition.Message, KroVersion) {
		t.Errorf("message %q does not name the version", condition.Message)
	}
	expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, "Ready")
	if meta.FindStatusCondition(cluster.Status.Conditions, operatorv1alpha1.RuntimeClusterConditionGatewayReady) != nil {
		t.Error("GatewayReady is set without spec.gateway")
	}
	if cluster.Status.KroVersion != KroVersion {
		t.Errorf("kroVersion = %q, want %q", cluster.Status.KroVersion, KroVersion)
	}
	if cluster.Status.ObservedGeneration != cluster.Generation {
		t.Errorf("observedGeneration = %d, want %d", cluster.Status.ObservedGeneration, cluster.Generation)
	}
	if result.RequeueAfter != recheckInterval {
		t.Errorf("RequeueAfter = %s, want the recheck interval %s", result.RequeueAfter, recheckInterval)
	}
	if err := remote.Get(ctx, deploymentKey, &deployment); err != nil {
		t.Fatal(err)
	}
	if deployment.Status.AvailableReplicas != 1 {
		t.Error("applying the bundle again reset the Deployment's status")
	}
	// A client is made per pass and kept nowhere.
	if h.connects != 2 {
		t.Errorf("connected %d times in two passes", h.connects)
	}
}

func TestManagedDefaultsToTrue(t *testing.T) {
	h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) { c.Spec.Kro = operatorv1alpha1.RuntimeClusterKro{} })
	_, cluster := h.reconcile()
	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, metav1.ConditionFalse, ReasonKroInstalling)
}

func TestManagedVersion(t *testing.T) {
	for version, wantReason := range map[string]string{
		KroVersion:                          ReasonKroInstalling,
		strings.TrimPrefix(KroVersion, "v"): ReasonKroInstalling,
		"v0.8.0":                            ReasonKroUnsupportedVersion,
	} {
		t.Run(version, func(t *testing.T) {
			h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) { c.Spec.Kro.Version = version })
			result, cluster := h.reconcile()
			condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, metav1.ConditionFalse, wantReason)
			if wantReason != ReasonKroUnsupportedVersion {
				return
			}
			if !strings.Contains(condition.Message, KroVersion) || !strings.Contains(condition.Message, "v0.8.0") {
				t.Errorf("message %q does not name both versions", condition.Message)
			}
			// Only a spec change helps, and that reconciles by itself.
			if result.RequeueAfter != 0 {
				t.Errorf("RequeueAfter = %s, want none", result.RequeueAfter)
			}
			var deployments appsv1.DeploymentList
			if err := h.remote.client.List(context.Background(), &deployments); err != nil {
				t.Fatal(err)
			}
			if len(deployments.Items) != 0 {
				t.Error("a kro was installed although the version asked for is not the pinned one")
			}
		})
	}
}

func TestUnmanagedWithoutKro(t *testing.T) {
	h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) {
		c.Spec.Kro.Managed = ptr.To(false)
		c.Status.KroVersion = "v0.7.0"
	})
	result, cluster := h.reconcile()

	expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionTrue, ReasonReachable)
	condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, metav1.ConditionFalse, ReasonKroNotInstalled)
	if !strings.Contains(condition.Message, kroRGDCRDName) || !strings.Contains(condition.Message, "spec.kro.managed is false") {
		t.Errorf("message %q does not say what is missing and why it stays missing", condition.Message)
	}
	expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "NotReady")
	expectRetry(t, result, retryMax)
	if cluster.Status.KroVersion != "" {
		t.Errorf("kroVersion = %q for a cluster without kro", cluster.Status.KroVersion)
	}

	// Nothing is installed on a cluster the operator does not manage kro on.
	ctx := context.Background()
	if err := h.remote.client.Get(ctx, types.NamespacedName{Name: kroNamespace}, &corev1.Namespace{}); !apierrors.IsNotFound(err) {
		t.Errorf("namespace %s: %v, want not found", kroNamespace, err)
	}
	if err := h.remote.client.Get(ctx, types.NamespacedName{Name: kroWorkloadsRoleName}, &rbacv1.ClusterRole{}); !apierrors.IsNotFound(err) {
		t.Errorf("ClusterRole %s: %v, want not found", kroWorkloadsRoleName, err)
	}
}

func TestUnmanagedKro(t *testing.T) {
	unavailable := kroController("platform-kro", "kro-controller", "registry.example.com:5000/mirror/kro:v0.8.1")
	unavailable.Status.AvailableReplicas = 0
	notEstablished := kroCRD()
	unstructured.RemoveNestedField(notEstablished.Object, "status")
	oldVersion := kroCRD()
	if err := unstructured.SetNestedSlice(oldVersion.Object, []any{map[string]any{"name": "v1", "served": true}}, "spec", "versions"); err != nil {
		t.Fatal(err)
	}
	byDigest := kroController("kro-system", "kro", "registry.k8s.io/kro/kro@sha256:0123")
	byDigest.Spec.Template.Labels = map[string]string{kroVersionTag: "v0.9.1"}

	for name, tc := range map[string]struct {
		remote      []client.Object
		wantStatus  metav1.ConditionStatus
		wantReason  string
		wantVersion string
		wantMessage string
	}{
		"available elsewhere": {
			remote:     []client.Object{kroCRD(), kroController("platform-kro", "kro-controller", "registry.example.com:5000/mirror/kro:v0.8.1")},
			wantStatus: metav1.ConditionTrue, wantReason: ReasonKroAvailable, wantVersion: "v0.8.1", wantMessage: "platform-kro/kro-controller",
		},
		"image by digest": {
			remote:     []client.Object{kroCRD(), byDigest},
			wantStatus: metav1.ConditionTrue, wantReason: ReasonKroAvailable, wantVersion: "v0.9.1",
		},
		"the available one of two": {
			remote: []client.Object{kroCRD(), unavailable.DeepCopy(),
				kroController("zz-kro", "kro", "registry.k8s.io/kro/kro:v0.9.3")},
			wantStatus: metav1.ConditionTrue, wantReason: ReasonKroAvailable, wantVersion: "v0.9.3",
		},
		"controller not available": {
			remote:     []client.Object{kroCRD(), unavailable.DeepCopy()},
			wantStatus: metav1.ConditionFalse, wantReason: ReasonKroNotAvailable, wantVersion: "v0.8.1", wantMessage: "0 of 1 replicas are available",
		},
		"CRD without controller": {
			remote:     []client.Object{kroCRD()},
			wantStatus: metav1.ConditionFalse, wantReason: ReasonKroNotInstalled, wantMessage: "no Deployment labelled",
		},
		"CRD not established": {
			remote:     []client.Object{notEstablished, kroController("kro-system", "kro", "registry.k8s.io/kro/kro:v0.9.3")},
			wantStatus: metav1.ConditionFalse, wantReason: ReasonKroNotAvailable, wantVersion: "v0.9.3", wantMessage: "not established",
		},
		"CRD of another version": {
			remote:     []client.Object{oldVersion, kroController("kro-system", "kro", "registry.k8s.io/kro/kro:v1.0.0")},
			wantStatus: metav1.ConditionFalse, wantReason: ReasonKroNotAvailable, wantVersion: "v1.0.0", wantMessage: "does not serve v1alpha1",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) { c.Spec.Kro.Managed = ptr.To(false) }, tc.remote...)
			result, cluster := h.reconcile()

			condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, tc.wantStatus, tc.wantReason)
			if !strings.Contains(condition.Message, tc.wantMessage) {
				t.Errorf("message %q does not say %q", condition.Message, tc.wantMessage)
			}
			if cluster.Status.KroVersion != tc.wantVersion {
				t.Errorf("kroVersion = %q, want %q", cluster.Status.KroVersion, tc.wantVersion)
			}
			if tc.wantStatus == metav1.ConditionTrue {
				expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, "Ready")
				if result.RequeueAfter != recheckInterval {
					t.Errorf("RequeueAfter = %s, want %s", result.RequeueAfter, recheckInterval)
				}
			} else {
				expectRetry(t, result, retryMax)
			}
			// Found is not adopted: the operator writes nothing here.
			if err := h.remote.client.Get(context.Background(), types.NamespacedName{Name: kroWorkloadsRoleName}, &rbacv1.ClusterRole{}); !apierrors.IsNotFound(err) {
				t.Errorf("ClusterRole %s: %v, want not found", kroWorkloadsRoleName, err)
			}
		})
	}
}

func TestGateway(t *testing.T) {
	kro := func() []client.Object {
		return []client.Object{kroCRD(), kroController("kro-system", "kro", "registry.k8s.io/kro/kro:v0.9.3")}
	}
	withGateway := func(c *operatorv1alpha1.RuntimeCluster) {
		c.Spec.Kro.Managed = ptr.To(false)
		c.Spec.Gateway = &operatorv1alpha1.RuntimeClusterGateway{Name: "apps", Namespace: "gateways", AppBaseDomain: "apps.example.com"}
	}

	t.Run("missing", func(t *testing.T) {
		// A Gateway of that name in another namespace is not the one named.
		h := newHarness(t, withGateway, append(kro(), gatewayObject("elsewhere", "apps"))...)
		result, cluster := h.reconcile()

		expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionKroReady, metav1.ConditionTrue, ReasonKroAvailable)
		condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionGatewayReady, metav1.ConditionFalse, ReasonGatewayNotFound)
		if !strings.Contains(condition.Message, "gateways/apps") {
			t.Errorf("message %q does not name the Gateway", condition.Message)
		}
		ready := expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "NotReady")
		if !strings.Contains(ready.Message, "gateways/apps") {
			t.Errorf("Ready message %q does not carry the Gateway's", ready.Message)
		}
		// The retry of the Gateway wins over kro's recheck.
		expectRetry(t, result, retryMax)
		if result.RequeueAfter >= recheckInterval {
			t.Errorf("RequeueAfter = %s, want sooner than the recheck interval", result.RequeueAfter)
		}

		// Nothing of the Gateway API is created for the administrator.
		created := gatewayObject("gateways", "apps")
		if err := h.remote.client.Get(context.Background(), client.ObjectKeyFromObject(created), created); !apierrors.IsNotFound(err) {
			t.Errorf("Gateway gateways/apps: %v, want not found", err)
		}
	})

	t.Run("present", func(t *testing.T) {
		h := newHarness(t, withGateway, append(kro(), gatewayObject("gateways", "apps"))...)
		result, cluster := h.reconcile()

		expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionGatewayReady, metav1.ConditionTrue, ReasonGatewayFound)
		expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, "Ready")
		if result.RequeueAfter != recheckInterval {
			t.Errorf("RequeueAfter = %s, want %s", result.RequeueAfter, recheckInterval)
		}
	})

	withAddonGateway := func(c *operatorv1alpha1.RuntimeCluster) {
		withGateway(c)
		c.Spec.AddonGateway = &operatorv1alpha1.RuntimeClusterAddonGateway{Name: "addons", Namespace: "envoy", BaseDomain: "addons.example.com"}
	}

	t.Run("add-on Gateway missing", func(t *testing.T) {
		h := newHarness(t, withAddonGateway, append(kro(), gatewayObject("gateways", "apps"))...)
		result, cluster := h.reconcile()

		condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionGatewayReady, metav1.ConditionFalse, ReasonGatewayNotFound)
		if !strings.Contains(condition.Message, "envoy/addons") || !strings.Contains(condition.Message, "spec.addonGateway") {
			t.Errorf("message %q does not name the add-on Gateway and its field", condition.Message)
		}
		expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "NotReady")
		expectRetry(t, result, retryMax)
	})

	t.Run("both present", func(t *testing.T) {
		h := newHarness(t, withAddonGateway, append(kro(), gatewayObject("gateways", "apps"), gatewayObject("envoy", "addons"))...)
		_, cluster := h.reconcile()

		condition := expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionGatewayReady, metav1.ConditionTrue, ReasonGatewayFound)
		if !strings.Contains(condition.Message, "gateways/apps") || !strings.Contains(condition.Message, "envoy/addons") {
			t.Errorf("message %q does not name both Gateways", condition.Message)
		}
		expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, "Ready")
	})

	t.Run("add-on Gateway alone", func(t *testing.T) {
		h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) {
			c.Spec.Kro.Managed = ptr.To(false)
			c.Spec.AddonGateway = &operatorv1alpha1.RuntimeClusterAddonGateway{Name: "addons", Namespace: "envoy", BaseDomain: "addons.example.com"}
		}, append(kro(), gatewayObject("envoy", "addons"))...)
		_, cluster := h.reconcile()

		expectCondition(t, cluster, operatorv1alpha1.RuntimeClusterConditionGatewayReady, metav1.ConditionTrue, ReasonGatewayFound)
		expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, "Ready")
	})

	t.Run("no longer named", func(t *testing.T) {
		h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) {
			c.Spec.Kro.Managed = ptr.To(false)
			c.Status.Conditions = []metav1.Condition{{
				Type: operatorv1alpha1.RuntimeClusterConditionGatewayReady, Status: metav1.ConditionFalse, Reason: ReasonGatewayNotFound,
				LastTransitionTime: metav1.Now(),
			}}
		}, kro()...)
		_, cluster := h.reconcile()

		if meta.FindStatusCondition(cluster.Status.Conditions, operatorv1alpha1.RuntimeClusterConditionGatewayReady) != nil {
			t.Error("GatewayReady outlived spec.gateway")
		}
		expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, "Ready")
	})
}

func TestDeletionLeavesTheClusterAlone(t *testing.T) {
	h := newHarness(t, func(c *operatorv1alpha1.RuntimeCluster) {
		c.DeletionTimestamp = ptr.To(metav1.Now())
		c.Finalizers = []string{"example.com/held"}
	})
	result, cluster := h.reconcile()

	if h.connects != 0 {
		t.Errorf("connected %d times to a cluster whose RuntimeCluster is being deleted", h.connects)
	}
	if result.RequeueAfter != 0 || len(cluster.Status.Conditions) != 0 {
		t.Errorf("RequeueAfter = %s, conditions = %v; want an untouched object", result.RequeueAfter, cluster.Status.Conditions)
	}
}

// TestDeletionWaitsForTheAddonsThatUseIt checks that a RuntimeCluster an
// add-on still deploys to is held, and released once none does, without
// touching the cluster.
func TestDeletionWaitsForTheAddonsThatUseIt(t *testing.T) {
	h := newHarness(t, nil)
	_, cluster := h.reconcile()
	if !controllerutil.ContainsFinalizer(cluster, operatorv1alpha1.Finalizer) {
		t.Fatal("no finalizer after the first pass")
	}
	addon := &operatorv1alpha1.PlatformAddon{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "infrastructure"},
		Spec: operatorv1alpha1.PlatformAddonSpec{
			PlatformRef:       operatorv1alpha1.LocalObjectReference{Name: "railgrid"},
			RuntimeClusterRef: &operatorv1alpha1.LocalObjectReference{Name: testName},
		},
	}
	if err := h.hosting.Create(context.Background(), addon); err != nil {
		t.Fatal(err)
	}
	if requests := h.reconciler.clusterBeingDeleted(context.Background(), addon); len(requests) != 0 {
		t.Fatalf("a RuntimeCluster that is not being deleted was enqueued: %v", requests)
	}

	if err := h.hosting.Delete(context.Background(), cluster); err != nil {
		t.Fatal(err)
	}
	if requests := h.reconciler.clusterBeingDeleted(context.Background(), addon); len(requests) != 1 {
		t.Fatalf("requests %v", requests)
	}
	connects := h.connects
	_, cluster = h.reconcile()
	expectCondition(t, cluster, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, ReasonInUse)
	if h.connects != connects {
		t.Error("the cluster was connected to during the deletion")
	}

	if err := h.hosting.Delete(context.Background(), addon); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNamespace, Name: testName}}); err != nil {
		t.Fatal(err)
	}
	err := h.hosting.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: testName}, &operatorv1alpha1.RuntimeCluster{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("the RuntimeCluster was not released: %v", err)
	}
}

func TestRetryAfter(t *testing.T) {
	failingFor := func(d time.Duration) []metav1.Condition {
		return []metav1.Condition{{Type: "X", Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().Add(-d))}}
	}
	for name, tc := range map[string]struct {
		conditions []metav1.Condition
		limit      time.Duration
		min, max   time.Duration
	}{
		"just failed":      {conditions: failingFor(0), limit: retryMax, min: retryMin, max: retryMin + time.Second},
		"failing a minute": {conditions: failingFor(time.Minute), limit: retryMax, min: time.Minute, max: time.Minute + 5*time.Second},
		"failing a day":    {conditions: failingFor(24 * time.Hour), limit: retryMax, min: retryMax, max: retryMax},
		"rolling out":      {conditions: failingFor(10 * time.Minute), limit: rolloutRetryMax, min: rolloutRetryMax, max: rolloutRetryMax},
		"never reported":   {limit: retryMax, min: retryMin, max: retryMin},
	} {
		t.Run(name, func(t *testing.T) {
			if got := retryAfter(tc.conditions, "X", tc.limit); got < tc.min || got > tc.max {
				t.Errorf("retryAfter = %s, want between %s and %s", got, tc.min, tc.max)
			}
		})
	}
	if got := sooner(0, time.Minute); got != time.Minute {
		t.Errorf("sooner(0, 1m) = %s", got)
	}
	if got := sooner(time.Hour, time.Minute); got != time.Minute {
		t.Errorf("sooner(1h, 1m) = %s", got)
	}
}
