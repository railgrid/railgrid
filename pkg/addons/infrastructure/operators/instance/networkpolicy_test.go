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
	"testing"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/networkpolicy"
)

const (
	netpolTenant    = "1abcdefg"
	netpolNamespace = "1abcdefg-default"
)

var enabledNetworkPolicy = networkpolicy.Config{
	Enabled:           true,
	GatewayNamespace:  "cfgate-system",
	AllowedNamespaces: []string{"kube-system"},
	AllowedCIDRs:      []string{"10.0.0.0/16"},
}

func netpolTestController(cfg networkpolicy.Config, objects ...runtime.Object) (*Controller, *fake.FakeDynamicClient) {
	client := fake.NewSimpleDynamicClient(runtime.NewScheme(), objects...)
	return &Controller{cfg: Config{Runtime: client, NetworkPolicy: cfg}}, client
}

func runtimeNamespace(name string, uid types.UID, labels map[string]any) *unstructured.Unstructured {
	metadata := map[string]any{"name": name, "uid": string(uid)}
	if labels != nil {
		metadata["labels"] = labels
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   metadata,
	}}
}

func mustUnstructuredPolicy(t *testing.T, np *networkingv1.NetworkPolicy) *unstructured.Unstructured {
	t.Helper()
	obj, err := toUnstructuredNetworkPolicy(np)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func getPolicy(t *testing.T, client *fake.FakeDynamicClient) (*networkingv1.NetworkPolicy, bool) {
	t.Helper()
	obj, err := client.Resource(networkPolicyGVR).Namespace(netpolNamespace).Get(context.Background(), networkpolicy.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("get networkpolicy: %v", err)
	}
	np := &networkingv1.NetworkPolicy{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, np); err != nil {
		t.Fatal(err)
	}
	return np, true
}

func countActions(client *fake.FakeDynamicClient, verb, resource string) int {
	n := 0
	for _, action := range client.Actions() {
		if action.GetVerb() == verb && action.GetResource().Resource == resource {
			n++
		}
	}
	return n
}

func TestEnsureNamespaceCreatesLabelledNamespaceAndPolicy(t *testing.T) {
	c, client := netpolTestController(enabledNetworkPolicy)

	if err := c.ensureNamespace(context.Background(), netpolNamespace, netpolTenant); err != nil {
		t.Fatalf("ensureNamespace() error = %v", err)
	}

	ns, err := client.Resource(namespaceGVR).Get(context.Background(), netpolNamespace, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}
	if got := ns.GetLabels(); got[kro.LabelTenant] != kro.LabelTenantValue(netpolTenant) || got[kro.LabelManagedBy] != kro.ManagedByValue {
		t.Fatalf("namespace labels = %v, want the tenant and managed-by labels", got)
	}
	np, ok := getPolicy(t, client)
	if !ok {
		t.Fatal("isolation policy was not created")
	}
	want := networkpolicy.Build(netpolNamespace, netpolTenant, enabledNetworkPolicy)
	if !equality.Semantic.DeepEqual(np.Spec, want.Spec) || !networkpolicy.IsProviderOwned(np.Labels) {
		t.Fatalf("policy = %+v, want %+v", np, want)
	}
}

func TestEnsureNamespaceBackfillsMissingTenantLabels(t *testing.T) {
	existing := runtimeNamespace(netpolNamespace, "uid-1", map[string]any{"team": "platform"})
	c, client := netpolTestController(enabledNetworkPolicy, existing)

	if err := c.ensureNamespace(context.Background(), netpolNamespace, netpolTenant); err != nil {
		t.Fatalf("ensureNamespace() error = %v", err)
	}
	ns, err := client.Resource(namespaceGVR).Get(context.Background(), netpolNamespace, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	labels := ns.GetLabels()
	if labels[kro.LabelTenant] != kro.LabelTenantValue(netpolTenant) || labels[kro.LabelManagedBy] != kro.ManagedByValue || labels["team"] != "platform" {
		t.Fatalf("namespace labels = %v, want the tenant labels added and team kept", labels)
	}
}

func TestEnsureNamespaceLeavesForeignNamespaceLabels(t *testing.T) {
	existing := runtimeNamespace(netpolNamespace, "uid-1", map[string]any{kro.LabelManagedBy: "someone-else"})
	c, client := netpolTestController(enabledNetworkPolicy, existing)

	if err := c.ensureNamespace(context.Background(), netpolNamespace, netpolTenant); err != nil {
		t.Fatalf("ensureNamespace() error = %v", err)
	}
	if n := countActions(client, "patch", "namespaces"); n != 0 {
		t.Fatalf("namespace patched %d times, want a foreign namespace left alone", n)
	}
}

func TestEnsureNamespaceDoesNotLabelWhenDisabled(t *testing.T) {
	existing := runtimeNamespace(netpolNamespace, "uid-1", nil)
	c, client := netpolTestController(networkpolicy.Config{}, existing)

	if err := c.ensureNamespace(context.Background(), netpolNamespace, netpolTenant); err != nil {
		t.Fatalf("ensureNamespace() error = %v", err)
	}
	if n := countActions(client, "patch", "namespaces"); n != 0 {
		t.Fatalf("namespace patched %d times with the policy disabled", n)
	}
	if _, ok := getPolicy(t, client); ok {
		t.Fatal("policy created with the feature disabled")
	}
}

func TestApplyTenantNetworkPolicyConvergesDriftKeepingForeignLabels(t *testing.T) {
	drifted := networkpolicy.Build(netpolNamespace, netpolTenant, networkpolicy.Config{Enabled: true})
	drifted.Spec.Ingress = nil
	drifted.Labels = map[string]string{"team": "platform"}
	drifted.Annotations = map[string]string{"note": "hand-edited"}
	c, client := netpolTestController(enabledNetworkPolicy, mustUnstructuredPolicy(t, drifted))

	if err := c.applyTenantNetworkPolicy(context.Background(), netpolNamespace, netpolTenant, "uid-1"); err != nil {
		t.Fatalf("applyTenantNetworkPolicy() error = %v", err)
	}
	np, _ := getPolicy(t, client)
	want := networkpolicy.Build(netpolNamespace, netpolTenant, enabledNetworkPolicy)
	if !equality.Semantic.DeepEqual(np.Spec, want.Spec) {
		t.Fatalf("spec = %+v, want %+v", np.Spec, want.Spec)
	}
	if !networkpolicy.IsProviderOwned(np.Labels) || np.Labels["team"] != "platform" || np.Annotations["note"] != "hand-edited" {
		t.Fatalf("metadata = labels %v annotations %v, want ours added and foreign kept", np.Labels, np.Annotations)
	}

	// Converged: a second pass writes nothing.
	updates := countActions(client, "update", "networkpolicies")
	if err := c.applyTenantNetworkPolicy(context.Background(), netpolNamespace, netpolTenant, "uid-1"); err != nil {
		t.Fatalf("second applyTenantNetworkPolicy() error = %v", err)
	}
	if n := countActions(client, "update", "networkpolicies"); n != updates {
		t.Fatalf("converged policy updated again (%d updates, want %d)", n, updates)
	}
}

func TestApplyTenantNetworkPolicyErrorFailsTheReconcile(t *testing.T) {
	c, client := netpolTestController(enabledNetworkPolicy)
	client.PrependReactor("create", "networkpolicies", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(networkPolicyGVR.GroupResource(), networkpolicy.Name, nil)
	})

	if err := c.ensureNamespace(context.Background(), netpolNamespace, netpolTenant); !apierrors.IsForbidden(err) {
		t.Fatalf("ensureNamespace() error = %v, want the Forbidden create", err)
	}
}

func TestRemoveTenantNetworkPolicyWhenDisabled(t *testing.T) {
	owned := mustUnstructuredPolicy(t, networkpolicy.Build(netpolNamespace, netpolTenant, enabledNetworkPolicy))
	c, client := netpolTestController(networkpolicy.Config{}, owned)

	if err := c.ensureTenantNetworkPolicy(context.Background(), netpolNamespace, netpolTenant, "uid-1"); err != nil {
		t.Fatalf("ensureTenantNetworkPolicy() error = %v", err)
	}
	if _, ok := getPolicy(t, client); ok {
		t.Fatal("provider-owned policy survived disabling")
	}
}

func TestRemoveTenantNetworkPolicyLeavesForeignPolicy(t *testing.T) {
	foreign := networkpolicy.Build(netpolNamespace, netpolTenant, enabledNetworkPolicy)
	foreign.Labels = map[string]string{"team": "platform"}
	c, client := netpolTestController(networkpolicy.Config{}, mustUnstructuredPolicy(t, foreign))

	if err := c.ensureTenantNetworkPolicy(context.Background(), netpolNamespace, netpolTenant, "uid-1"); err != nil {
		t.Fatalf("ensureTenantNetworkPolicy() error = %v", err)
	}
	if _, ok := getPolicy(t, client); !ok {
		t.Fatal("a policy without the ownership labels was deleted")
	}
}

func TestRemoveTenantNetworkPolicyIgnoresErrors(t *testing.T) {
	c, client := netpolTestController(networkpolicy.Config{})
	client.PrependReactor("get", "networkpolicies", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(networkPolicyGVR.GroupResource(), networkpolicy.Name, nil)
	})

	if err := c.ensureTenantNetworkPolicy(context.Background(), netpolNamespace, netpolTenant, "uid-1"); err != nil {
		t.Fatalf("disabled ensureTenantNetworkPolicy() error = %v, want removal to be best-effort", err)
	}
}

// policyCache is the runtime cache as ensureTenantNetworkPolicy reads it: the
// provider-owned policies the watch keeps current.
type policyCache map[string]*unstructured.Unstructured

func (p policyCache) Get(_ context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, _ ...ctrlclient.GetOption) error {
	cached, ok := p[key.String()]
	if !ok {
		return apierrors.NewNotFound(networkPolicyGVR.GroupResource(), key.Name)
	}
	cached.DeepCopyInto(obj.(*unstructured.Unstructured))
	return nil
}

func (policyCache) List(context.Context, ctrlclient.ObjectList, ...ctrlclient.ListOption) error {
	return nil
}

// A policy the cache shows converged costs no API call; one the cache does
// not have, or shows drifted, is written through the API. What keeps the
// cache current is the policy watch, not a resync timer.
func TestEnsureTenantNetworkPolicyReadsTheWatchedCache(t *testing.T) {
	ctx := context.Background()
	key := netpolNamespace + "/" + networkpolicy.Name

	c, client := netpolTestController(enabledNetworkPolicy)
	cache := policyCache{}
	c.policies = cache
	if err := c.ensureTenantNetworkPolicy(ctx, netpolNamespace, netpolTenant, "uid-1"); err != nil {
		t.Fatal(err)
	}
	if countActions(client, "create", "networkpolicies") != 1 {
		t.Fatal("a policy missing from the cache was not created")
	}
	np, ok := getPolicy(t, client)
	if !ok || np.Annotations[infrav1alpha1.RailgridInstanceClusterAnnotation] != netpolTenant {
		t.Fatalf("policy annotations = %v, want the workspace the watch maps it back to", np.Annotations)
	}

	// The watch delivered it: converged, nothing is read or written.
	cache[key] = mustUnstructuredPolicy(t, np)
	before := len(client.Actions())
	if err := c.ensureTenantNetworkPolicy(ctx, netpolNamespace, netpolTenant, "uid-1"); err != nil {
		t.Fatal(err)
	}
	if n := len(client.Actions()); n != before {
		t.Fatalf("a converged policy cost %d API calls", n-before)
	}

	// Edited by hand: the event's reconcile rewrites it.
	drifted := np.DeepCopy()
	drifted.Spec.Ingress = nil
	cache[key] = mustUnstructuredPolicy(t, drifted)
	if err := client.Resource(networkPolicyGVR).Namespace(netpolNamespace).Delete(ctx, networkpolicy.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.ensureTenantNetworkPolicy(ctx, netpolNamespace, netpolTenant, "uid-1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := getPolicy(t, client); !ok {
		t.Fatal("a drifted policy was not restored")
	}
}

// Disabled, the provider-owned policy is removed once per namespace
// instance; a recreated namespace is checked again.
func TestRemoveTenantNetworkPolicyOncePerNamespaceUID(t *testing.T) {
	ctx := context.Background()
	c, client := netpolTestController(networkpolicy.Config{})
	for range 2 {
		if err := c.ensureTenantNetworkPolicy(ctx, netpolNamespace, netpolTenant, "uid-1"); err != nil {
			t.Fatal(err)
		}
	}
	if n := countActions(client, "get", "networkpolicies"); n != 1 {
		t.Fatalf("policy read %d times for one namespace instance, want 1", n)
	}
	if err := c.ensureTenantNetworkPolicy(ctx, netpolNamespace, netpolTenant, "uid-2"); err != nil {
		t.Fatal(err)
	}
	if n := countActions(client, "get", "networkpolicies"); n != 2 {
		t.Fatalf("recreated namespace not checked (%d reads)", n)
	}
}

// A policy event maps to the Instances of the workspace the policy isolates.
func TestMapNetworkPolicyTargetsTheWorkspace(t *testing.T) {
	c := testController()
	c.index.set("ws-a", types.NamespacedName{Name: "one"}, "tmpl")
	c.index.set("ws-a", types.NamespacedName{Name: "two"}, "tmpl")
	c.index.set("ws-b", types.NamespacedName{Name: "three"}, "tmpl")
	policy := &unstructured.Unstructured{}
	policy.SetAnnotations(map[string]string{infrav1alpha1.RailgridInstanceClusterAnnotation: "ws-a"})
	assertRequests(t, c.mapNetworkPolicy(context.Background(), policy), "cluster://ws-a/one", "cluster://ws-a/two")
	assertRequests(t, c.mapNetworkPolicy(context.Background(), &unstructured.Unstructured{}))
}

// A cached policy converged for an earlier namespace of the same name is not
// taken for the live one: the namespace UID it records must match.
func TestEnsureTenantNetworkPolicyIgnoresACopyFromAnEarlierNamespace(t *testing.T) {
	ctx := context.Background()
	c, client := netpolTestController(enabledNetworkPolicy)
	stale := c.desiredNetworkPolicy(netpolNamespace, netpolTenant, "uid-old")
	c.policies = policyCache{netpolNamespace + "/" + networkpolicy.Name: mustUnstructuredPolicy(t, stale)}

	if err := c.ensureTenantNetworkPolicy(ctx, netpolNamespace, netpolTenant, "uid-new"); err != nil {
		t.Fatal(err)
	}
	np, ok := getPolicy(t, client)
	if !ok || np.Annotations[networkPolicyNamespaceUIDAnnotation] != "uid-new" {
		t.Fatalf("policy for the recreated namespace not written (present %t)", ok)
	}
}

// blockingCache is a cache whose informer never syncs: a read waits for its
// context.
type blockingCache struct{ policyCache }

func (blockingCache) Get(ctx context.Context, _ ctrlclient.ObjectKey, _ ctrlclient.Object, _ ...ctrlclient.GetOption) error {
	<-ctx.Done()
	return ctx.Err()
}

// A cache that cannot answer does not hang the reconcile: the read is bounded
// and the live API converges the policy.
func TestEnsureTenantNetworkPolicyFallsBackWhenTheCacheHangs(t *testing.T) {
	c, client := netpolTestController(enabledNetworkPolicy)
	c.policies = blockingCache{}
	done := make(chan error, 1)
	go func() {
		done <- c.ensureTenantNetworkPolicy(context.Background(), netpolNamespace, netpolTenant, "uid-1")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(policyCacheReadTimeout + 5*time.Second):
		t.Fatal("ensureTenantNetworkPolicy hung on a cache that never syncs")
	}
	if _, ok := getPolicy(t, client); !ok {
		t.Fatal("the policy was not written through the live API")
	}
}
