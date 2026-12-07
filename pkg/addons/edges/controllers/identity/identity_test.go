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

package identity

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/clustertest"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
)

const testEdgeName = "build"

// The rules an edge agent's identity carries are the security boundary of an
// agent. Two properties are pinned here.
func TestRules(t *testing.T) {
	kinds := []struct {
		kind string
		gvr  schema.GroupVersionResource
	}{
		{"KubernetesCluster", edgesv1alpha1.KubernetesClusterGVR},
		{"LinuxServer", edgesv1alpha1.LinuxServerGVR},
	}

	for _, k := range kinds {
		t.Run(k.kind, func(t *testing.T) {
			rules := Rules(k.gvr, testEdgeName)

			// 1. Every rule is on the add-on's own group, the core group
			// above all: an agent that could read Secrets would be a
			// general-purpose credential thief.
			for _, rule := range rules {
				for _, group := range rule.APIGroups {
					if group != k.gvr.Group {
						t.Errorf("rule on foreign group %q: %+v", group, rule)
					}
				}
				if slices.Contains(rule.Verbs, "*") || slices.Contains(rule.Resources, "*") {
					t.Errorf("wildcard rule: %+v", rule)
				}
			}

			// 2. Every per-edge verb is name-scoped to THIS edge, so one
			// edge's agent can do nothing to another's object — including a
			// same-named object of a different kind, which is why the
			// subresources carry the kind's own resource segment.
			var sawGet, sawCreate bool
			for _, rule := range rules {
				switch {
				case slices.Equal(rule.Verbs, []string{"get"}) && slices.Equal(rule.Resources, []string{k.gvr.Resource}):
					sawGet = true
					if !slices.Equal(rule.ResourceNames, []string{testEdgeName}) {
						t.Errorf("gate-1 get is not name-scoped: %+v", rule)
					}
				case slices.Equal(rule.Verbs, []string{"create", "get"}):
					sawCreate = true
					if !slices.Equal(rule.ResourceNames, []string{testEdgeName}) {
						t.Errorf("data-plane verbs are not name-scoped: %+v", rule)
					}
					for _, resource := range rule.Resources {
						if !strings.HasPrefix(resource, k.gvr.Resource+"/") {
							t.Errorf("verb %q does not belong to %s", resource, k.gvr.Resource)
						}
					}
					want := make([]string, 0, len(Verbs))
					for _, verb := range Verbs {
						want = append(want, k.gvr.Resource+"/"+verb)
					}
					if !slices.Equal(rule.Resources, want) {
						t.Errorf("declared verbs = %v, want %v", rule.Resources, want)
					}
				}
			}
			if !sawGet {
				t.Error("no gate-1 get rule: every data-plane call starts with a real GET of the edge, as the agent")
			}
			if !sawCreate {
				t.Error("no data-plane verb rule")
			}

			// 3. Without proxy the agent could not reconnect at all.
			if !slices.Contains(Verbs, "proxy") {
				t.Error("the agent identity must carry proxy")
			}
		})
	}
}

// Credentials are kind-qualified: a LinuxServer named "build" and a
// KubernetesCluster named "build" share a workspace, and neither agent may
// reach the other's object.
func TestAgentIdentityRulesAreDisjointAcrossKinds(t *testing.T) {
	for _, kind := range edgesv1alpha1.Connectables {
		for _, rule := range Rules(kind.GVR, testEdgeName) {
			for _, resource := range rule.Resources {
				if resource != kind.GVR.Resource && !strings.HasPrefix(resource, kind.GVR.Resource+"/") {
					t.Errorf("%s identity carries %q, a coordinate of another kind", kind.Kind, resource)
				}
			}
		}
	}
}

// The identity of an edge is four objects under one name, every one inside
// the add-on's label-scoped claims and owned by the edge, so it goes when the
// edge does. Reconciling it again changes nothing but a role that drifted.
func TestEnsure(t *testing.T) {
	ctx := t.Context()
	gvr := edgesv1alpha1.LinuxServerGVR
	const uid = types.UID("uid-1")
	workspace := clustertest.New("ws", clustertest.Reviews{}).Client
	name := Name(gvr, testEdgeName, uid)

	for range 2 {
		if _, err := Ensure(ctx, workspace, gvr, "LinuxServer", testEdgeName, uid); err != nil {
			t.Fatal(err)
		}
	}

	account, role, binding, secret := &corev1.ServiceAccount{}, &rbacv1.ClusterRole{}, &rbacv1.ClusterRoleBinding{}, &corev1.Secret{}
	for object, key := range map[client.Object]client.ObjectKey{
		account: {Namespace: Namespace, Name: name}, secret: {Namespace: Namespace, Name: name},
		role: {Name: name}, binding: {Name: name},
	} {
		if err := workspace.Get(ctx, key, object); err != nil {
			t.Fatalf("%T: %v", object, err)
		}
	}
	owner := metav1.OwnerReference{APIVersion: "edges.railgrid.ai/v1alpha1", Kind: "LinuxServer", Name: testEdgeName, UID: uid, Controller: ptr.To(true)}
	for kind, meta := range map[string]metav1.ObjectMeta{
		"ServiceAccount": account.ObjectMeta, "ClusterRole": role.ObjectMeta, "ClusterRoleBinding": binding.ObjectMeta, "Secret": secret.ObjectMeta,
	} {
		if meta.Labels[OwnerLabel] != Owner {
			t.Errorf("the %s is outside the add-on's claim: labels %v", kind, meta.Labels)
		}
		if len(meta.OwnerReferences) != 1 || !equality.Semantic.DeepEqual(meta.OwnerReferences[0], owner) {
			t.Errorf("the %s is not owned by its edge: %+v", kind, meta.OwnerReferences)
		}
	}
	if !equality.Semantic.DeepEqual(role.Rules, Rules(gvr, testEdgeName)) {
		t.Errorf("the role carries %v", role.Rules)
	}
	wantSubject := rbacv1.Subject{Kind: "ServiceAccount", Name: name, Namespace: Namespace}
	if binding.RoleRef.Name != name || len(binding.Subjects) != 1 || binding.Subjects[0] != wantSubject {
		t.Errorf("the binding is %+v -> %+v", binding.Subjects, binding.RoleRef)
	}
	if secret.Type != corev1.SecretTypeServiceAccountToken || secret.Annotations[corev1.ServiceAccountNameKey] != name {
		t.Errorf("the Secret is not the ServiceAccount's token: %s %v", secret.Type, secret.Annotations)
	}

	// A role someone widened is brought back.
	role.Rules = append(role.Rules, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}})
	if err := workspace.Update(ctx, role); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(ctx, workspace, gvr, "LinuxServer", testEdgeName, uid); err != nil {
		t.Fatal(err)
	}
	if _ = workspace.Get(ctx, client.ObjectKey{Name: name}, role); !equality.Semantic.DeepEqual(role.Rules, Rules(gvr, testEdgeName)) {
		t.Errorf("a widened role stayed widened: %v", role.Rules)
	}

	// No token until kcp issues one.
	if _, err := Token(ctx, workspace, gvr, testEdgeName, uid); !errors.Is(err, ErrNotReady) {
		t.Fatalf("Token before it is issued: %v", err)
	}
	secret.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte("tok")}
	if err := workspace.Update(ctx, secret); err != nil {
		t.Fatal(err)
	}
	if token, err := Token(ctx, workspace, gvr, testEdgeName, uid); err != nil || token != "tok" {
		t.Fatalf("Token = %q, %v", token, err)
	}
}

// Two edges, two kinds or two incarnations never share an identity.
func TestNameIsPerEdgeIncarnation(t *testing.T) {
	names := map[string]bool{
		Name(edgesv1alpha1.LinuxServerGVR, "build", "uid-1"):       true,
		Name(edgesv1alpha1.LinuxServerGVR, "build", "uid-2"):       true,
		Name(edgesv1alpha1.LinuxServerGVR, "other", "uid-1"):       true,
		Name(edgesv1alpha1.KubernetesClusterGVR, "build", "uid-1"): true,
	}
	if len(names) != 4 {
		t.Fatalf("identity names collide: %v", names)
	}
}

// What exists is compared, not trusted: a child deleted by hand comes back,
// a token Secret of the wrong type is replaced, and what the add-on may not
// write (a binding pointing elsewhere, an object disowned) is reported.
func TestEnsureRepairsAndReports(t *testing.T) {
	ctx := t.Context()
	gvr := edgesv1alpha1.LinuxServerGVR
	const uid = types.UID("uid-1")
	workspace := clustertest.New("ws", clustertest.Reviews{}).Client
	name := Name(gvr, testEdgeName, uid)
	ensure := func() Outcome {
		t.Helper()
		out, err := Ensure(ctx, workspace, gvr, "LinuxServer", testEdgeName, uid)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := ensure(); !out.Requeue {
		t.Fatal("creating the identity does not look again")
	}
	if out := ensure(); out.Requeue || len(out.Drift) != 0 {
		t.Fatalf("a fresh identity: %+v", out)
	}

	// Deleted by hand: created again.
	if err := workspace.Delete(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: Namespace, Name: name}}); err != nil {
		t.Fatal(err)
	}
	ensure()
	if err := workspace.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, &corev1.ServiceAccount{}); err != nil {
		t.Fatalf("a deleted ServiceAccount was not created again: %v", err)
	}

	// A token Secret that is not one is replaced.
	secret := &corev1.Secret{}
	_ = workspace.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, secret)
	if err := workspace.Delete(ctx, secret); err != nil {
		t.Fatal(err)
	}
	secret.ResourceVersion, secret.Type = "", corev1.SecretTypeOpaque
	if err := workspace.Create(ctx, secret); err != nil {
		t.Fatal(err)
	}
	ensure()
	ensure()
	_ = workspace.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, secret)
	if secret.Type != corev1.SecretTypeServiceAccountToken {
		t.Fatalf("the token Secret is of type %s", secret.Type)
	}

	// A binding to another role, and a disowned ServiceAccount: reported,
	// not written.
	binding := &rbacv1.ClusterRoleBinding{}
	_ = workspace.Get(ctx, client.ObjectKey{Name: name}, binding)
	binding.Subjects = append(binding.Subjects, rbacv1.Subject{Kind: "User", Name: "mallory"})
	if err := workspace.Update(ctx, binding); err != nil {
		t.Fatal(err)
	}
	account := &corev1.ServiceAccount{}
	_ = workspace.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, account)
	account.OwnerReferences = nil
	if err := workspace.Update(ctx, account); err != nil {
		t.Fatal(err)
	}
	out := ensure()
	if len(out.Drift) != 2 || !strings.Contains(strings.Join(out.Drift, " "), "mallory") {
		t.Fatalf("drift = %v", out.Drift)
	}
	_ = workspace.Get(ctx, client.ObjectKey{Name: name}, binding)
	if len(binding.Subjects) != 2 {
		t.Fatal("the add-on wrote a binding it claims no update on")
	}
}

// An object the add-on created a moment ago that the cache has not caught up
// with (Get NotFound, Create AlreadyExists) is a quiet look again, not an
// error.
func TestEnsureAlreadyExistsIsARequeue(t *testing.T) {
	ctx := t.Context()
	gvr := edgesv1alpha1.LinuxServerGVR
	workspace := clustertest.New("ws", clustertest.Reviews{}).Client
	if _, err := Ensure(ctx, workspace, gvr, "LinuxServer", testEdgeName, "uid-1"); err != nil {
		t.Fatal(err)
	}
	behind := interceptor.NewClient(workspace.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			return apierrors.NewNotFound(schema.GroupResource{}, key.Name)
		},
	})
	out, err := Ensure(ctx, behind, gvr, "LinuxServer", testEdgeName, "uid-1")
	if err != nil || !out.Requeue {
		t.Fatalf("AlreadyExists = %+v, %v; want a quiet requeue", out, err)
	}
}

// The reconciler puts its finalizer on the edge before it writes the
// identity, reports the identity on the edge, and on deletion revokes the
// token before it lets the edge go.
func TestReconcileFinalizerRevokesTheToken(t *testing.T) {
	ctx := t.Context()
	gvr := edgesv1alpha1.LinuxServerGVR
	edge := &edgesv1alpha1.LinuxServer{ObjectMeta: metav1.ObjectMeta{Name: testEdgeName, UID: "uid-1"}}
	workspace := clustertest.New("ws", clustertest.Reviews{}, edge).Client
	r := testReconciler()
	name := Name(gvr, testEdgeName, edge.UID)

	for range 2 {
		if _, err := r.reconcile(ctx, workspace, testEdgeName); err != nil {
			t.Fatal(err)
		}
	}
	got := &edgesv1alpha1.LinuxServer{}
	_ = workspace.Get(ctx, client.ObjectKey{Name: testEdgeName}, got)
	if !slices.Contains(got.Finalizers, Finalizer) {
		t.Fatalf("finalizers = %v", got.Finalizers)
	}
	if !meta.IsStatusConditionTrue(got.Status.Conditions, edgesv1alpha1.ConnectionConditionAgentIdentity) {
		t.Fatalf("conditions = %+v", got.Status.Conditions)
	}
	if err := workspace.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, &corev1.Secret{}); err != nil {
		t.Fatalf("no token Secret: %v", err)
	}

	// Another finalizer keeps the edge around once ours is gone, so the
	// test can look at it.
	got.Finalizers = append(got.Finalizers, "test/hold")
	if err := workspace.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Delete(ctx, got); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcile(ctx, workspace, testEdgeName); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, &corev1.Secret{}); err == nil {
		t.Fatal("the token survived the edge's deletion")
	}
	_ = workspace.Get(ctx, client.ObjectKey{Name: testEdgeName}, got)
	if slices.Contains(got.Finalizers, Finalizer) {
		t.Fatal("the identity finalizer was not released")
	}
	// Nothing is created again for an edge being deleted.
	if _, err := r.reconcile(ctx, workspace, testEdgeName); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, &corev1.Secret{}); err == nil {
		t.Fatal("the token came back for an edge being deleted")
	}
}

// A token that cannot be revoked (the binding has not accepted the add-on's
// delete claim on secrets yet: 403) holds the edge, and says why.
func TestRevokeFailureHoldsTheEdge(t *testing.T) {
	ctx := t.Context()
	now := metav1.Now()
	edge := &edgesv1alpha1.LinuxServer{ObjectMeta: metav1.ObjectMeta{
		Name: testEdgeName, UID: "uid-1", DeletionTimestamp: &now, Finalizers: []string{Finalizer},
	}}
	workspace := clustertest.New("ws", clustertest.Reviews{}, edge).Client
	forbidden := interceptor.NewClient(workspace.(client.WithWatch), interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*corev1.Secret); ok {
				return apierrors.NewForbidden(corev1.Resource("secrets"), obj.GetName(), errors.New("the binding has not accepted the claim"))
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	if _, err := testReconciler().reconcile(ctx, forbidden, testEdgeName); err == nil {
		t.Fatal("a failed revocation is not an error")
	}
	got := &edgesv1alpha1.LinuxServer{}
	_ = workspace.Get(ctx, client.ObjectKey{Name: testEdgeName}, got)
	if !slices.Contains(got.Finalizers, Finalizer) {
		t.Fatal("the edge was released with its token still valid")
	}
	cond := meta.FindStatusCondition(got.Status.Conditions, edgesv1alpha1.ConnectionConditionAgentIdentity)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "RevokeFailed" || !strings.Contains(cond.Message, "accepted the claim") {
		t.Fatalf("condition = %+v", cond)
	}
}

func testReconciler() *Reconciler {
	return &Reconciler{newObj: func() edgesv1alpha1.Connectable { return &edgesv1alpha1.LinuxServer{} }, kind: "LinuxServer", gvr: edgesv1alpha1.LinuxServerGVR}
}

// Status writes (every heartbeat) do not reconcile the identity; a spec
// change, a deletion or a finalizer change does.
func TestEdgeChanged(t *testing.T) {
	old := &edgesv1alpha1.LinuxServer{ObjectMeta: metav1.ObjectMeta{Name: "e", Generation: 1}}
	status := old.DeepCopy()
	status.Status.Connected = true
	spec := old.DeepCopy()
	spec.Generation = 2
	deleted := old.DeepCopy()
	now := metav1.Now()
	deleted.DeletionTimestamp = &now
	finalized := old.DeepCopy()
	finalized.Finalizers = []string{Finalizer}
	for name, tc := range map[string]struct {
		updated *edgesv1alpha1.LinuxServer
		want    bool
	}{
		"status": {status, false}, "spec": {spec, true}, "deletion": {deleted, true}, "finalizers": {finalized, true},
	} {
		if got := EdgeChanged.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: tc.updated}); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// A child maps to its edge through any owner reference of the edge's kind.
func TestOwnerOf(t *testing.T) {
	gvr := edgesv1alpha1.LinuxServerGVR
	child := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{
		{APIVersion: "v1", Kind: "ConfigMap", Name: "x"},
		{APIVersion: "edges.railgrid.ai/v1alpha1", Kind: "MacOSServer", Name: "mac"},
		{APIVersion: "edges.railgrid.ai/v1alpha1", Kind: "LinuxServer", Name: "box"},
	}}}
	reqs := OwnerOf(gvr.Group, "LinuxServer")(t.Context(), child)
	if len(reqs) != 1 || reqs[0].Name != "box" {
		t.Fatalf("requests = %v", reqs)
	}
}
