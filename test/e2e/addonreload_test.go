//go:build e2e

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

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

var (
	reloadAPIBindingsGVR = schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	reloadAPIExportsGVR  = schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apiexports"}
)

// widgetsCRD is the one kind of the add-on reloadAddon defines, in group.
func widgetsCRD(group string) fstest.MapFS {
	return fstest.MapFS{"widgets.yaml": &fstest.MapFile{Data: []byte(strings.ReplaceAll(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.GROUP
spec:
  group: GROUP
  names:
    kind: Widget
    listKind: WidgetList
    plural: widgets
    singular: widget
  scope: Cluster
  versions:
  - name: v1alpha1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          apiVersion:
            type: string
          kind:
            type: string
          metadata:
            type: object
          spec:
            type: object
            x-kubernetes-preserve-unknown-fields: true
`, "GROUP", group))}}
}

// reloadAddon is an add-on of group with one kind, Widget, and verbs on it,
// each answering its own name: what an author's add-on is between two runs
// of its init in a dev sandbox.
func reloadAddon(group string, verbs ...string) sdkaddon.Addon {
	a := sdkaddon.Addon{
		Name:    "reload",
		Group:   group,
		Version: "v1alpha1",
		CRDs:    widgetsCRD(group),
		Spec:    extensionsv1alpha1.AddonSpec{Description: "An add-on its author keeps changing."},
	}
	for _, verb := range verbs {
		a.Verbs = append(a.Verbs, sdkaddon.Verb{Resource: "widgets", Name: verb, Handle: func(w http.ResponseWriter, _ *http.Request, call sdkaddon.Call) {
			sdkaddon.Result(w, map[string]any{"verb": verb, "to": call.Caller.GetName()})
		}})
	}
	return a
}

// TestAddonReload is an organization's add-on whose author changes it while
// a workspace has it bound, as a dev sandbox re-running init on every change
// does, and nobody touches the workspace's binding:
//
//   - a verb added to the add-on is callable by the workspace's members as
//     soon as init has published it;
//   - the add-on moved to another API group (a new export) leaves the
//     workspace bound to the new export, serving the new kind, and the old
//     export gone from the add-on's workspace.
func TestAddonReload(t *testing.T) {
	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	ctx := t.Context()

	org := createOrganization(t, alice, "Reloaders")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Widgets"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	entry(t, alice, addonCluster, true)
	author := alice.config("/clusters/" + addonCluster)

	ports, err := freePorts(1)
	if err != nil {
		t.Fatal(err)
	}
	url := addonURL(ports[0])
	groupA, groupB := "reload-a.e2e.railgrid.ai", "reload-b.e2e.railgrid.ai"

	// The first version has one verb. The server is already the next one's:
	// it is the export that says which verbs kcp forwards.
	if err := reloadAddon(groupA, "ping").Init(ctx, author, url); err != nil {
		t.Fatalf("init: %v", err)
	}
	kubeconfig, err := install.ServerKubeconfig(ctx, author, "reload")
	if err != nil {
		t.Fatalf("the server's identity: %v", err)
	}
	serverConfig, err := clientcmd.NewDefaultClientConfig(*kubeconfig, nil).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(sdkaddon.EnvPort, strconv.Itoa(ports[0]))
	t.Setenv(metrics.ListenEnv, "")
	t.Setenv(sdkaddon.EnvTLSCertFile, hub.addons.ServingCertFile)
	t.Setenv(sdkaddon.EnvTLSKeyFile, hub.addons.ServingKeyFile)
	t.Setenv(sdkaddon.EnvKCPClientCAFile, hub.addons.CAFile)
	serving, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- reloadAddon(groupA, "ping", "pong").Serve(serving, serverConfig) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil && serving.Err() == nil {
			t.Errorf("the add-on's server: %v", err)
		}
	})

	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}
	widgetsA := schema.GroupVersionResource{Group: groupA, Version: "v1alpha1", Resource: "widgets"}
	wait(t, "the add-on's API being served in the team workspace", func(ctx context.Context) (bool, error) {
		_, err := alice.cluster(t, teamCluster).Resource(widgetsA).Create(ctx, object(groupA+"/v1alpha1", "Widget", "w", map[string]any{}), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	call := func(c *caller, gvr schema.GroupVersionResource, verb string) error {
		var out struct{ Verb string }
		if err := verbcall.Call(ctx, c.config("/clusters/"+teamCluster), gvr, "w", verb, map[string]any{}, &out); err != nil {
			return err
		}
		if out.Verb != verb {
			return fmt.Errorf("%s answered %+v", verb, out)
		}
		return nil
	}
	wait(t, "a member calling the add-on's verb", func(context.Context) (bool, error) {
		err := call(alice, widgetsA, "ping")
		return err == nil, err
	})

	// The author adds a verb and runs init again. The workspace's binding is
	// not touched: kcp serves the verb, and the hub lets the members use it.
	if err := reloadAddon(groupA, "ping", "pong").Init(ctx, author, url); err != nil {
		t.Fatalf("init with a new verb: %v", err)
	}
	wait(t, "a member calling the verb the add-on gained", func(context.Context) (bool, error) {
		err := call(alice, widgetsA, "pong")
		return err == nil, err
	})
	if err := call(bob, widgetsA, "pong"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a stranger calling the new verb: got %v, want HTTP 403", err)
	}

	// The author moves the add-on to a group of its own: init publishes an
	// export of the new name and deletes the old one. The hub moves the
	// workspace's binding to it; the old kind's objects go with the old
	// binding.
	if err := reloadAddon(groupB).Init(ctx, author, url); err != nil {
		t.Fatalf("init under another group: %v", err)
	}
	wait(t, "the old export leaving the add-on's workspace", func(ctx context.Context) (bool, error) {
		_, err := kcpAdmin(t, addonCluster).Resource(reloadAPIExportsGVR).Get(ctx, groupA, metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})
	wait(t, "the workspace being bound to the new export", func(ctx context.Context) (bool, error) {
		binding, err := kcpAdmin(t, teamCluster).Resource(reloadAPIBindingsGVR).Get(ctx, addon, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		export, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
		phase, _, _ := unstructured.NestedString(binding.Object, "status", "phase")
		return export == groupB && phase == "Bound" && binding.GetDeletionTimestamp() == nil,
			fmt.Errorf("the binding is of %q, %s, deleting %v", export, phase, binding.GetDeletionTimestamp())
	})
	widgetsB := schema.GroupVersionResource{Group: groupB, Version: "v1alpha1", Resource: "widgets"}
	wait(t, "a member creating the new kind", func(ctx context.Context) (bool, error) {
		_, err := alice.cluster(t, teamCluster).Resource(widgetsB).Create(ctx, object(groupB+"/v1alpha1", "Widget", "w", map[string]any{}), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	// Asked as kcp's admin: a member is refused a kind nobody grants before
	// kcp would say it is not there.
	if _, err := kcpAdmin(t, teamCluster).Resource(widgetsA).List(ctx, metav1.ListOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the old kind is still served in the workspace: %v", err)
	}
	if offered := catalog(t, alice, scope); !strings.Contains(strings.Join(offered, ","), "Widgets=bound") {
		t.Fatalf("the catalog after the move is %v, want Widgets bound", offered)
	}
}
