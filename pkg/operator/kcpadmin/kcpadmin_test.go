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

package kcpadmin

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

func TestWorkspaceServer(t *testing.T) {
	for server, want := range map[string]string{
		"https://kcp:6443/clusters/root":                    "https://kcp:6443/clusters/root:a:b",
		"https://kcp:6443":                                  "https://kcp:6443/clusters/root:a:b",
		"https://kcp:6443/":                                 "https://kcp:6443/clusters/root:a:b",
		"https://example.com/kcp/clusters/root:other:place": "https://example.com/kcp/clusters/root:a:b",
	} {
		got, err := WorkspaceServer(server, "root:a:b")
		if err != nil || got != want {
			t.Errorf("WorkspaceServer(%q) = %q, %v; want %q", server, got, err, want)
		}
	}
	if _, err := WorkspaceServer("not a url", "root:a"); err == nil {
		t.Error("a server that is no URL was accepted")
	}
}

// TestWorkspaceGone checks that only a NotFound says a workspace is gone,
// and that a Forbidden is passed up to the parent of the one that gave it.
func TestWorkspaceGone(t *testing.T) {
	listKinds := map[schema.GroupVersionResource]string{WorkspaceGVR: "WorkspaceList"}
	workspace := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "tenancy.kcp.io/v1alpha1", "kind": "Workspace", "metadata": map[string]any{"name": name},
		}}
	}
	empty := func() dynamic.Interface {
		return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	}
	holding := func(name string) dynamic.Interface {
		return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, workspace(name))
	}
	forbidding := func() dynamic.Interface {
		c := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
		c.PrependReactor("*", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "", errors.New("access denied"))
		})
		return c
	}
	failing := func() dynamic.Interface {
		c := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
		c.PrependReactor("*", "*", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("connection refused")
		})
		return c
	}

	const path = "root:railgrid:system:addons:edges"
	for _, tc := range []struct {
		name     string
		at       map[string]dynamic.Interface
		gone     bool
		wantsErr bool
	}{
		{name: "its parent has it", at: map[string]dynamic.Interface{"root:railgrid:system:addons": holding("edges")}},
		{name: "its parent has no such workspace", at: map[string]dynamic.Interface{"root:railgrid:system:addons": empty()}, gone: true},
		{name: "its parent is not there either", gone: true, at: map[string]dynamic.Interface{
			"root:railgrid:system:addons": forbidding(),
			"root:railgrid:system":        empty(),
		}},
		{name: "its parent refuses and is there", at: map[string]dynamic.Interface{
			"root:railgrid:system:addons": forbidding(),
			"root:railgrid:system":        holding("addons"),
		}},
		{name: "nobody tells", wantsErr: true, at: map[string]dynamic.Interface{
			"root:railgrid:system:addons": forbidding(),
			"root:railgrid:system":        forbidding(),
			"root:railgrid":               forbidding(),
			"root":                        forbidding(),
		}},
		{name: "kcp does not answer", wantsErr: true, at: map[string]dynamic.Interface{"root:railgrid:system:addons": failing()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients := func(workspace string) (dynamic.Interface, error) {
				c, ok := tc.at[workspace]
				if !ok {
					t.Fatalf("workspace %s was asked", workspace)
				}
				return c, nil
			}
			gone, err := WorkspaceGone(context.Background(), clients, path)
			if gone != tc.gone || (err != nil) != tc.wantsErr {
				t.Fatalf("gone %v, err %v", gone, err)
			}
		})
	}
}

// TestKubeconfig checks which missing admin kubeconfig lets a deletion go
// (gone), and which is waited for, and as what.
func TestKubeconfig(t *testing.T) {
	const namespace, name = "railgrid-system", "railgrid"
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	platform := func(mutate func(*operatorv1alpha1.Platform)) *operatorv1alpha1.Platform {
		p := &operatorv1alpha1.Platform{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
			Status: operatorv1alpha1.PlatformStatus{KCP: &operatorv1alpha1.PlatformKCPStatus{
				AdminKubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "admin", Key: "kubeconfig"},
			}},
		}
		if mutate != nil {
			mutate(p)
		}
		return p
	}
	deleting := func(p *operatorv1alpha1.Platform) {
		now := metav1.Now()
		p.DeletionTimestamp, p.Finalizers = &now, []string{operatorv1alpha1.Finalizer}
	}
	secret := func(data string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "admin"},
			Data:       map[string][]byte{"kubeconfig": []byte(data)},
		}
	}

	for _, tc := range []struct {
		name    string
		objects []client.Object
		want    string
		gone    bool
		wantErr error
	}{
		{name: "there", objects: []client.Object{platform(nil), secret("config")}, want: "config"},
		{name: "no Platform", gone: true},
		{name: "Platform without kcp", wantErr: ErrNoKCP, objects: []client.Object{
			platform(func(p *operatorv1alpha1.Platform) { p.Status.KCP = nil }),
		}},
		{name: "Secret missing, Platform there", objects: []client.Object{platform(nil)}, wantErr: ErrNoKubeconfig},
		{name: "Secret missing, Platform going", objects: []client.Object{platform(deleting)}, gone: true},
		{name: "Secret empty", objects: []client.Object{platform(nil), secret("")}, wantErr: ErrNoKubeconfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objects...).Build()
			kubeconfig, gone, err := Kubeconfig(context.Background(), c, namespace, name)
			if string(kubeconfig) != tc.want || (gone != "") != tc.gone || !errors.Is(err, tc.wantErr) || (err != nil) != (tc.wantErr != nil) {
				t.Fatalf("kubeconfig %q, gone %q, err %v", kubeconfig, gone, err)
			}
		})
	}
}
