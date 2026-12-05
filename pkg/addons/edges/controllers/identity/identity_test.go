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
	"errors"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/clustertest"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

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
	linux := Rules(edgesv1alpha1.LinuxServerGVR, testEdgeName)
	kube := Rules(edgesv1alpha1.KubernetesClusterGVR, testEdgeName)

	kubeResources := map[string]bool{}
	for _, rule := range kube {
		for _, resource := range rule.Resources {
			if strings.Contains(resource, "/") && strings.HasPrefix(resource, "kubernetesclusters/") {
				kubeResources[resource] = true
			}
		}
	}
	for _, rule := range linux {
		for _, resource := range rule.Resources {
			if kubeResources[resource] {
				t.Errorf("LinuxServer identity carries the KubernetesCluster coordinate %q", resource)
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
		if err := Ensure(ctx, workspace, workspace, gvr, "LinuxServer", testEdgeName, uid); err != nil {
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
	owner := metav1.OwnerReference{APIVersion: "edges.railgrid.ai/v1alpha1", Kind: "LinuxServer", Name: testEdgeName, UID: uid}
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
	if err := Ensure(ctx, workspace, workspace, gvr, "LinuxServer", testEdgeName, uid); err != nil {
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
