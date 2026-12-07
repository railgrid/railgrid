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

// What the Instance controller writes on the runtime cluster, and what it
// takes away again: the bridged Secrets follow their tenant source, the
// runtime CR's address is recorded before it is created, nothing is adopted
// by name, and the runtime namespace goes with the workspace's last Instance.

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	clienttesting "k8s.io/client-go/testing"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

const (
	ownTenant   = "1tenant"
	ownInstance = "shop"
	ownUID      = types.UID("uid-shop")
)

var ownRuntimeNamespace = kro.RuntimeNamespace(ownTenant, "")

// ownGVR is the runtime kind of the test Template.
var ownGVR = schema.GroupVersionResource{Group: "kro.run", Version: "v1alpha1", Resource: "webapps"}

func ownTemplate() *infrav1alpha1.Template {
	return &infrav1alpha1.Template{
		ObjectMeta: metav1.ObjectMeta{Name: "simple-webapp"},
		Spec: infrav1alpha1.TemplateSpec{
			Backend: infrav1alpha1.BackendKRO,
			InstanceCRD: infrav1alpha1.TemplateInstanceCRD{
				Group: ownGVR.Group, Version: ownGVR.Version, Resource: ownGVR.Resource, Kind: "WebApp",
			},
		},
	}
}

func ownInstanceObj(spec map[string]any) *unstructured.Unstructured {
	inst := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	inst.SetGroupVersionKind(instanceGVK)
	inst.SetName(ownInstance)
	inst.SetUID(ownUID)
	inst.SetFinalizers([]string{finalizer})
	return inst
}

// tenantClient is the workspace as the controller sees it through the
// virtual workspace.
func tenantClient(t *testing.T, objects ...ctrlclient.Object) ctrlclient.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	instance := &unstructured.Unstructured{}
	instance.SetGroupVersionKind(instanceGVK)
	return clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithStatusSubresource(instance).Build()
}

func runtimeClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		ownGVR:     "WebAppList",
		podsGVR:    "PodList",
		jobsGVR:    "JobList",
		secretsGVR: "SecretList",
	}, objects...)
}

func ownController(rt *dynamicfake.FakeDynamicClient) *Controller {
	c := testController()
	c.cfg.Runtime = rt
	return c
}

func tenantSecret(name string, data map[string]string, owner types.UID) *unstructured.Unstructured {
	s := &unstructured.Unstructured{Object: map[string]any{}}
	s.SetGroupVersionKind(secretGVK)
	s.SetNamespace("default")
	s.SetName(name)
	s.SetLabels(map[string]string{infrav1alpha1.OwnerLabel: infrav1alpha1.Owner})
	if owner != "" {
		s.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: instanceGVK.GroupVersion().String(), Kind: "Instance", Name: ownInstance, UID: owner}})
	}
	encoded := map[string]any{}
	for k, v := range data {
		encoded[k] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	s.Object["data"] = encoded
	return s
}

func runtimeSecretObj(name string, labels map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": name, "namespace": ownRuntimeNamespace, "labels": labels, "uid": "uid-" + name},
	}}
}

func defaultServiceAccount(pullSecrets ...string) *unstructured.Unstructured {
	entries := make([]any, 0, len(pullSecrets))
	for _, name := range pullSecrets {
		entries = append(entries, map[string]any{"name": name})
	}
	sa := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata": map[string]any{"name": "default", "namespace": ownRuntimeNamespace},
	}}
	if len(entries) > 0 {
		sa.Object["imagePullSecrets"] = entries
	}
	return sa
}

func getRuntimeSecret(t *testing.T, rt *dynamicfake.FakeDynamicClient, name string) *unstructured.Unstructured {
	t.Helper()
	got, err := rt.Resource(secretGVR).Namespace(ownRuntimeNamespace).Get(context.Background(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return got
}

var managedLabels = map[string]any{kro.LabelManagedBy: kro.ManagedByValue}

// A tenant who clears spec.imagePullSecretRef withdraws the credential: the
// runtime copy and the default ServiceAccount's entry go on the next
// reconcile, not when the Instance is deleted.
func TestBridgeWithdrawsAClearedPullReference(t *testing.T) {
	pull := runtimePullSecretName(ownInstance)
	rt := runtimeClient(runtimeSecretObj(pull, managedLabels), defaultServiceAccount(pull, "keep-me"))
	c := ownController(rt)

	cond, err := c.bridgeSecrets(context.Background(), tenantClient(t), ownTenant, ownInstanceObj(map[string]any{}), false)
	if err != nil || cond.status != metav1.ConditionTrue {
		t.Fatalf("bridgeSecrets() = %+v, %v", cond, err)
	}
	if getRuntimeSecret(t, rt, pull) != nil {
		t.Fatal("the withdrawn pull Secret is still on the runtime cluster")
	}
	sa, _ := rt.Resource(serviceAccountGVR).Namespace(ownRuntimeNamespace).Get(context.Background(), "default", metav1.GetOptions{})
	entries, _, _ := unstructured.NestedSlice(sa.Object, "imagePullSecrets")
	if len(entries) != 1 || entries[0].(map[string]any)["name"] != "keep-me" {
		t.Fatalf("imagePullSecrets = %v, want only the foreign entry", entries)
	}

	// Nothing left to withdraw: one read, no write.
	before := len(rt.Actions())
	if _, err := c.bridgeSecrets(context.Background(), tenantClient(t), ownTenant, ownInstanceObj(map[string]any{}), false); err != nil {
		t.Fatal(err)
	}
	for _, action := range rt.Actions()[before:] {
		if action.GetVerb() != "get" {
			t.Fatalf("a pass with nothing to withdraw wrote: %s %s", action.GetVerb(), action.GetResource().Resource)
		}
	}
}

// A pull Secret the reference names but the tenant deleted takes the runtime
// copy with it.
func TestBridgeWithdrawsWhenThePullSourceIsGone(t *testing.T) {
	pull := runtimePullSecretName(ownInstance)
	rt := runtimeClient(runtimeSecretObj(pull, managedLabels), defaultServiceAccount(pull))
	c := ownController(rt)
	inst := ownInstanceObj(map[string]any{"imagePullSecretRef": map[string]any{"name": "gone"}})

	cond, err := c.bridgeSecrets(context.Background(), tenantClient(t), ownTenant, inst, false)
	if err != nil || cond.reason != infrav1alpha1.ReasonSecretRefNotFound {
		t.Fatalf("bridgeSecrets() = %+v, %v", cond, err)
	}
	if getRuntimeSecret(t, rt, pull) != nil {
		t.Fatal("the runtime copy outlived its source")
	}
}

// The OIDC client secret is bridged only while the gate asks for it.
func TestBridgeWithdrawsTheOIDCSecretWhenTheGateNoLongerNeedsIt(t *testing.T) {
	oidc := kro.CredentialsSecretName(ownInstance)
	rt := runtimeClient(runtimeSecretObj(oidc, managedLabels))
	c := ownController(rt)

	if _, err := c.bridgeSecrets(context.Background(), tenantClient(t), ownTenant, ownInstanceObj(map[string]any{}), false); err != nil {
		t.Fatal(err)
	}
	if getRuntimeSecret(t, rt, oidc) != nil {
		t.Fatal("the OIDC client secret stayed after the gate stopped asking for it")
	}
}

// The actions credential the verb keeps in the workspace is bridged beside
// the workload, follows a refresh, and goes when the tenant Secret goes.
func TestBridgeActionsCredentialFollowsTheTenantSecret(t *testing.T) {
	ctx := context.Background()
	rt := runtimeClient(defaultServiceAccount())
	c := ownController(rt)
	name := infrav1alpha1.ActionsCredentialSecretName(ownInstance)
	src := tenantSecret(name, map[string]string{kro.ActionsCredentialKey: "token-1"}, ownUID)
	src.SetAnnotations(map[string]string{infrav1alpha1.ActionsCredentialExpiresAnnotation: "2099-01-01T00:00:00Z"})
	tenant := tenantClient(t, src)
	inst := ownInstanceObj(map[string]any{})

	if _, err := c.bridgeSecrets(ctx, tenant, ownTenant, inst, false); err != nil {
		t.Fatal(err)
	}
	runtimeName := kro.ActionsCredentialSecretName(ownInstance)
	got := getRuntimeSecret(t, rt, runtimeName)
	if got == nil {
		t.Fatal("the actions credential was not bridged")
	}
	data, _, _ := unstructured.NestedStringMap(got.Object, "data")
	if data[kro.ActionsCredentialKey] != base64.StdEncoding.EncodeToString([]byte("token-1")) {
		t.Fatalf("runtime data = %v", data)
	}
	ann := got.GetAnnotations()
	if ann[infrav1alpha1.ActionsCredentialExpiresAnnotation] != "2099-01-01T00:00:00Z" ||
		ann[infrav1alpha1.RailgridInstanceClusterAnnotation] != ownTenant || ann[infrav1alpha1.RailgridInstanceNameAnnotation] != ownInstance {
		t.Fatalf("runtime annotations = %v, want the expiry and the Instance it maps back to", ann)
	}
	if !managedRuntimeSecret(got) {
		t.Fatalf("runtime labels = %v", got.GetLabels())
	}

	// Converged: a second pass does not write it again.
	updates := countActions(rt, "update", "secrets") + countActions(rt, "create", "secrets")
	if _, err := c.bridgeSecrets(ctx, tenant, ownTenant, inst, false); err != nil {
		t.Fatal(err)
	}
	if n := countActions(rt, "update", "secrets") + countActions(rt, "create", "secrets"); n != updates {
		t.Fatalf("a converged copy was written again (%d writes, want %d)", n, updates)
	}

	// Cleared: the verb rewrites the tenant Secret without the token (the
	// export claims no delete), and the runtime copy goes.
	emptied := tenantSecret(infrav1alpha1.ActionsCredentialSecretName(ownInstance), nil, ownUID)
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(secretGVK)
	if err := tenant.Get(ctx, ctrlclient.ObjectKeyFromObject(src), current); err != nil {
		t.Fatal(err)
	}
	emptied.SetResourceVersion(current.GetResourceVersion())
	if err := tenant.Update(ctx, emptied); err != nil {
		t.Fatal(err)
	}
	if _, err := c.bridgeSecrets(ctx, tenant, ownTenant, inst, false); err != nil {
		t.Fatal(err)
	}
	if getRuntimeSecret(t, rt, runtimeName) != nil {
		t.Fatal("the cleared actions credential is still on the runtime cluster")
	}

	// Collected with its Instance: nothing to bridge either.
	if err := tenant.Delete(ctx, emptied); err != nil {
		t.Fatal(err)
	}
	if _, err := c.bridgeSecrets(ctx, tenant, ownTenant, inst, false); err != nil {
		t.Fatal(err)
	}
	if getRuntimeSecret(t, rt, runtimeName) != nil {
		t.Fatal("the cleared actions credential is still on the runtime cluster")
	}
}

// A tenant Secret written for an earlier Instance of the same name, which kcp
// has not collected yet, is not handed to its successor.
func TestBridgeActionsCredentialIgnoresAPredecessorsSecret(t *testing.T) {
	rt := runtimeClient()
	c := ownController(rt)
	stale := tenantSecret(infrav1alpha1.ActionsCredentialSecretName(ownInstance), map[string]string{kro.ActionsCredentialKey: "old"}, "uid-predecessor")

	if _, err := c.bridgeSecrets(context.Background(), tenantClient(t, stale), ownTenant, ownInstanceObj(map[string]any{}), false); err != nil {
		t.Fatal(err)
	}
	if getRuntimeSecret(t, rt, kro.ActionsCredentialSecretName(ownInstance)) != nil {
		t.Fatal("a predecessor's token was bridged")
	}
}

// A runtime Secret of the bridge's name that the bridge did not write is
// neither overwritten nor deleted; the Instance says so.
func TestBridgeNeverAdoptsAForeignRuntimeSecret(t *testing.T) {
	name := infrav1alpha1.ActionsCredentialSecretName(ownInstance)
	foreign := runtimeSecretObj(kro.ActionsCredentialSecretName(ownInstance), map[string]any{"team": "platform"})
	rt := runtimeClient(foreign)
	c := ownController(rt)
	src := tenantSecret(name, map[string]string{kro.ActionsCredentialKey: "token"}, ownUID)

	cond, err := c.bridgeSecrets(context.Background(), tenantClient(t, src), ownTenant, ownInstanceObj(map[string]any{}), false)
	if err != nil || cond.status != metav1.ConditionFalse || cond.reason != infrav1alpha1.ReasonRuntimeConflict {
		t.Fatalf("bridgeSecrets() = %+v, %v; want a RuntimeConflict report", cond, err)
	}
	if n := countActions(rt, "update", "secrets") + countActions(rt, "delete", "secrets"); n != 0 {
		t.Fatalf("the foreign Secret was written %d times", n)
	}

	// Nor is it withdrawn when there is nothing to bridge.
	if err := c.deleteActionsCredential(context.Background(), ownTenant, "", ownInstance); err != nil {
		t.Fatal(err)
	}
	if getRuntimeSecret(t, rt, foreign.GetName()) == nil {
		t.Fatal("the foreign Secret was deleted")
	}
}

// The runtime CR's address is on the Instance before the CR exists, so a
// crash between the create and the status mirror cannot hide it from
// finalize.
func TestSyncRuntimeRecordsTheRefBeforeCreating(t *testing.T) {
	ctx := context.Background()
	inst := ownInstanceObj(map[string]any{"template": "simple-webapp"})
	tenant := tenantClient(t, inst)
	rt := runtimeClient()
	recorded := false
	rt.PrependReactor("create", ownGVR.Resource, func(clienttesting.Action) (bool, runtime.Object, error) {
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(instanceGVK)
		if err := tenant.Get(ctx, types.NamespacedName{Name: ownInstance}, current); err != nil {
			t.Fatal(err)
		}
		_, recorded, _ = unstructured.NestedMap(current.Object, "status", runtimeRefKey)
		return false, nil, nil
	})
	c := ownController(rt)

	if _, err := c.syncRuntime(ctx, tenant, ownTenant, ownTemplate(), inst, map[string]any{}); err != nil {
		t.Fatalf("syncRuntime() error = %v", err)
	}
	if !recorded {
		t.Fatal("the runtime CR was created before status.runtimeRef recorded it")
	}
	target, found, err := c.runtimeTarget(ctx, ownTenant, inst)
	if err != nil || !found || target.gvr != ownGVR || target.namespace != ownRuntimeNamespace || target.name != ownInstance {
		t.Fatalf("runtimeTarget() = %+v, %t, %v", target, found, err)
	}
}

// An object at the runtime CR's address that this add-on did not write for
// this Instance is a conflict, not something to converge.
func TestSyncRuntimeNeverAdoptsByName(t *testing.T) {
	foreign := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ownGVR.GroupVersion().String(), "kind": "WebApp",
		"metadata": map[string]any{"name": ownInstance, "namespace": ownRuntimeNamespace, "labels": managedLabels},
	}}
	rt := runtimeClient(foreign)
	c := ownController(rt)
	inst := ownInstanceObj(map[string]any{"template": "simple-webapp"})

	_, err := c.syncRuntime(context.Background(), tenantClient(t, inst), ownTenant, ownTemplate(), inst, map[string]any{"replicas": int64(2)})
	var conflict *runtimeObjectConflict
	if !errors.As(err, &conflict) {
		t.Fatalf("syncRuntime() error = %v, want a runtimeObjectConflict", err)
	}
	if n := countActions(rt, "update", ownGVR.Resource); n != 0 {
		t.Fatalf("the foreign object was updated %d times", n)
	}
}

// Without a runtimeRef, only a Template that is not there means "nothing to
// delete"; failing to read it is retried, never a release.
func TestRuntimeTargetOnlyNotFoundMeansNothingToDelete(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := infrav1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := testController()
	inst := ownInstanceObj(map[string]any{"template": "simple-webapp"})

	c.templates = clientfake.NewClientBuilder().WithScheme(scheme).Build()
	if _, found, err := c.runtimeTarget(context.Background(), ownTenant, inst); err != nil || found {
		t.Fatalf("missing Template: found %t, err %v; want nothing to delete", found, err)
	}

	c.templates = clientfake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, ctrlclient.WithWatch, ctrlclient.ObjectKey, ctrlclient.Object, ...ctrlclient.GetOption) error {
			return apierrors.NewServiceUnavailable("cache not synced")
		},
	}).Build()
	if _, _, err := c.runtimeTarget(context.Background(), ownTenant, inst); err == nil {
		t.Fatal("an unreadable Template was taken as nothing to delete")
	}
}

// finalize deletes the runtime CR it wrote and waits for it; one it did not
// write is left alone and does not hold the Instance.
func TestFinalizeDeletesOnlyItsOwnRuntimeObject(t *testing.T) {
	ctx := context.Background()
	ref := runtimeRefFields(ownTemplate(), ownRuntimeNamespace, ownInstance)

	owned := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ownGVR.GroupVersion().String(), "kind": "WebApp",
		"metadata": map[string]any{"name": ownInstance, "namespace": ownRuntimeNamespace},
	}}
	owned.SetLabels(runtimeObjectLabels(ownTenant, "simple-webapp"))
	inst := ownInstanceObj(map[string]any{"template": "simple-webapp"})
	owned.SetAnnotations(instanceAnnotations(ownTenant, inst))
	_ = unstructured.SetNestedMap(inst.Object, ref, "status", runtimeRefKey)
	now := metav1.Now()
	inst.SetDeletionTimestamp(&now)

	rt := runtimeClient(owned)
	c := ownController(rt)
	tenant := tenantClient(t, inst)
	if _, err := c.finalize(ctx, tenant, ownTenant, inst); err != nil {
		t.Fatal(err)
	}
	if countActions(rt, "delete", ownGVR.Resource) != 1 {
		t.Fatal("the owned runtime CR was not deleted")
	}
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(instanceGVK)
	if err := tenant.Get(ctx, types.NamespacedName{Name: ownInstance}, current); err != nil {
		t.Fatalf("the Instance was released before its runtime CR was gone: %v", err)
	}

	// A foreign object at the address: not deleted, and the Instance goes.
	foreign := owned.DeepCopy()
	foreign.SetAnnotations(nil)
	rt = runtimeClient(foreign)
	c = ownController(rt)
	if _, err := c.finalize(ctx, tenant, ownTenant, inst); err != nil {
		t.Fatal(err)
	}
	if countActions(rt, "delete", ownGVR.Resource) != 0 {
		t.Fatal("a runtime object this add-on did not write was deleted")
	}
	if err := tenant.Get(ctx, types.NamespacedName{Name: ownInstance}, current); !apierrors.IsNotFound(err) {
		t.Fatalf("the Instance was not released: %v", err)
	}
}

// The runtime namespace goes with the workspace's last live Instance.
func TestReleaseRuntimeNamespaceWithTheLastInstance(t *testing.T) {
	ctx := context.Background()
	ns := func(labels map[string]any) *unstructured.Unstructured {
		return runtimeNamespace(ownRuntimeNamespace, "uid-ns", labels)
	}
	ours := map[string]any{kro.LabelManagedBy: kro.ManagedByValue, kro.LabelTenant: kro.LabelTenantValue(ownTenant)}
	inst := ownInstanceObj(map[string]any{})
	sibling := func(name string, deleting bool) *unstructured.Unstructured {
		other := &unstructured.Unstructured{}
		other.SetGroupVersionKind(instanceGVK)
		other.SetName(name)
		other.SetUID(types.UID("uid-" + name))
		if deleting {
			now := metav1.Now()
			other.SetDeletionTimestamp(&now)
			other.SetFinalizers([]string{finalizer})
		}
		return other
	}

	for _, tc := range []struct {
		name       string
		namespace  *unstructured.Unstructured
		others     []ctrlclient.Object
		wantDelete bool
	}{
		{"last instance", ns(ours), nil, true},
		{"a live sibling keeps it", ns(ours), []ctrlclient.Object{sibling("other", false)}, false},
		{"a deleting sibling does not", ns(ours), []ctrlclient.Object{sibling("other", true)}, true},
		{"not this add-on's namespace", ns(map[string]any{kro.LabelManagedBy: "someone-else"}), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := runtimeClient(tc.namespace)
			c := ownController(rt)
			objects := append([]ctrlclient.Object{inst.DeepCopy()}, tc.others...)
			if err := c.releaseRuntimeNamespace(ctx, tenantClient(t, objects...), ownTenant, inst); err != nil {
				t.Fatal(err)
			}
			if got := countActions(rt, "delete", "namespaces") == 1; got != tc.wantDelete {
				t.Fatalf("namespace deleted = %t, want %t", got, tc.wantDelete)
			}
		})
	}
}

// A bridged Secret created by someone else between the bridge's read and its
// create is checked like any other, not taken as bridged.
func TestBridgeChecksOwnershipAfterARacedCreate(t *testing.T) {
	name := kro.ActionsCredentialSecretName(ownInstance)
	rt := runtimeClient(runtimeSecretObj(name, map[string]any{"team": "platform"}))
	gets := 0
	rt.PrependReactor("get", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if action.(clienttesting.GetAction).GetName() != name {
			return false, nil, nil
		}
		gets++
		if gets == 1 {
			return true, nil, apierrors.NewNotFound(secretGVR.GroupResource(), name)
		}
		return false, nil, nil
	})
	rt.PrependReactor("create", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewAlreadyExists(secretGVR.GroupResource(), name)
	})
	c := ownController(rt)
	src := tenantSecret(infrav1alpha1.ActionsCredentialSecretName(ownInstance), map[string]string{kro.ActionsCredentialKey: "token"}, ownUID)

	cond, err := c.bridgeSecrets(context.Background(), tenantClient(t, src), ownTenant, ownInstanceObj(map[string]any{}), false)
	if err != nil || cond.reason != infrav1alpha1.ReasonRuntimeConflict {
		t.Fatalf("bridgeSecrets() = %+v, %v; want RuntimeConflict", cond, err)
	}
	if n := countActions(rt, "update", "secrets"); n != 0 {
		t.Fatalf("the raced foreign Secret was updated %d times", n)
	}
}

// A runtime object at the Instance's address that is not this add-on's
// keeps its namespace: the last Instance does not delete it from under it.
func TestFinalizeKeepsTheNamespaceOfAForeignRuntimeObject(t *testing.T) {
	ctx := context.Background()
	inst := ownInstanceObj(map[string]any{"template": "simple-webapp"})
	_ = unstructured.SetNestedMap(inst.Object, runtimeRefFields(ownTemplate(), ownRuntimeNamespace, ownInstance), "status", runtimeRefKey)
	now := metav1.Now()
	inst.SetDeletionTimestamp(&now)
	foreign := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ownGVR.GroupVersion().String(), "kind": "WebApp",
		"metadata": map[string]any{"name": ownInstance, "namespace": ownRuntimeNamespace},
	}}
	ours := map[string]any{kro.LabelManagedBy: kro.ManagedByValue, kro.LabelTenant: kro.LabelTenantValue(ownTenant)}
	rt := runtimeClient(foreign, runtimeNamespace(ownRuntimeNamespace, "uid-ns", ours))
	c := ownController(rt)
	tenant := tenantClient(t, inst)

	if _, err := c.finalize(ctx, tenant, ownTenant, inst); err != nil {
		t.Fatal(err)
	}
	if n := countActions(rt, "delete", "namespaces") + countActions(rt, "delete", ownGVR.Resource); n != 0 {
		t.Fatalf("%d deletes around a runtime object this add-on did not write", n)
	}
}

// A runtime credential that may not delete namespaces leaves the namespace
// behind rather than holding the workspace's last Instance forever.
func TestReleaseRuntimeNamespaceForbiddenLetsTheInstanceGo(t *testing.T) {
	ours := map[string]any{kro.LabelManagedBy: kro.ManagedByValue, kro.LabelTenant: kro.LabelTenantValue(ownTenant)}
	rt := runtimeClient(runtimeNamespace(ownRuntimeNamespace, "uid-ns", ours))
	rt.PrependReactor("delete", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(namespaceGVR.GroupResource(), ownRuntimeNamespace, errors.New("no"))
	})
	c := ownController(rt)
	inst := ownInstanceObj(map[string]any{})
	if err := c.releaseRuntimeNamespace(context.Background(), tenantClient(t, inst), ownTenant, inst); err != nil {
		t.Fatalf("releaseRuntimeNamespace() error = %v, want the Forbidden delete tolerated", err)
	}
}

// A deleting Template blocks a new runtime CR, not the convergence of one
// that exists.
func TestTemplateDeletionBlocksOnlyANewRuntimeObject(t *testing.T) {
	ctx := context.Background()
	inst := ownInstanceObj(map[string]any{"template": "simple-webapp"})
	tmpl := ownTemplate()

	c := ownController(runtimeClient())
	if blocked, err := c.templateDeletionBlocks(ctx, ownTenant, tmpl, inst); err != nil || blocked {
		t.Fatalf("live Template: blocked %t, err %v", blocked, err)
	}
	now := metav1.Now()
	tmpl.DeletionTimestamp = &now
	if blocked, err := c.templateDeletionBlocks(ctx, ownTenant, tmpl, inst); err != nil || !blocked {
		t.Fatalf("deleting Template, no runtime CR: blocked %t, err %v; want blocked", blocked, err)
	}
	existing := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ownGVR.GroupVersion().String(), "kind": "WebApp",
		"metadata": map[string]any{"name": ownInstance, "namespace": ownRuntimeNamespace},
	}}
	c = ownController(runtimeClient(existing))
	if blocked, err := c.templateDeletionBlocks(ctx, ownTenant, tmpl, inst); err != nil || blocked {
		t.Fatalf("deleting Template, runtime CR exists: blocked %t, err %v; want converged", blocked, err)
	}
}
