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

package systemworkspace

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/kcpadmin"
)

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
	const owner = "railgrid-system" + "/switchboard"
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
			gone, _, err := deleteWorkspace(context.Background(), clients, "switchboard", "railgrid-system"+"/switchboard")
			if (err != nil) != tc.wantErr || gone == tc.wantErr {
				t.Fatalf("gone %v, err %v", gone, err)
			}
		})
	}
}

// TestDeleteWorkspaceDeletesOnlyItsOwn checks that DeleteWorkspace deletes the
// SystemWorkspace created for the service and leaves one created otherwise.
func TestDeleteWorkspaceDeletesOnlyItsOwn(t *testing.T) {
	const owner = "railgrid-system" + "/switchboard"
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

func TestKubeconfigNeedsAnInlineCA(t *testing.T) {
	config := clientcmdapi.NewConfig()
	config.Clusters["root"] = &clientcmdapi.Cluster{Server: "https://kcp:6443", CertificateAuthority: "/etc/kcp/ca.crt"}
	config.AuthInfos["admin"] = &clientcmdapi.AuthInfo{Token: "admin-token"}
	config.Contexts["root"] = &clientcmdapi.Context{Cluster: "root", AuthInfo: "admin"}
	config.CurrentContext = "root"
	admin, err := clientcmd.Write(*config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Kubeconfig(admin, "switchboard", "t"); err == nil || !strings.Contains(err.Error(), "inline") {
		t.Fatalf("err = %v, want one asking for an inline CA", err)
	}
}
