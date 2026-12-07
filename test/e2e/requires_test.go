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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	sdkinstall "github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

var (
	// partsGVR is the API of the required add-on, and partsEndpointsGVR the
	// kind of its workspace that says where kcp forwards its verb.
	partsGVR          = schema.GroupVersionResource{Group: "parts.e2e.example.dev", Version: "v1", Resource: "parts"}
	partsEndpointsGVR = schema.GroupVersionResource{Group: "parts.e2e.example.dev", Version: "v1", Resource: "endpointslices"}
	apiBindingsGVR    = schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	endpointSlicesGVR = schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha1", Resource: "apiexportendpointslices"}
	crdsGVR           = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
)

// partsFiles is the required add-on: Parts, with one verb, polish, that kcp
// forwards to its server.
const partsExport = `
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: parts
spec:
  resources:
  - group: parts.e2e.example.dev
    name: parts
    schema: v1.parts.parts.e2e.example.dev
    storage:
      crd: {}
  - group: parts.e2e.example.dev
    name: parts/polish
    schema: v1.polish.parts.e2e.example.dev
    storage:
      virtual:
        reference:
          apiGroup: parts.e2e.example.dev
          kind: EndpointSlice
          name: parts
`

// machinesExport is the add-on that requires it: Machines, built of Parts. It
// claims Parts and their verb with no identity; init writes it in.
const machinesExport = `
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: machines
spec:
  permissionClaims:
  - group: parts.e2e.example.dev
    resource: parts
    verbs: [get, list, watch]
  - group: parts.e2e.example.dev
    resource: parts/polish
    verbs: [create]
  resources:
  - group: machines.e2e.example.dev
    name: machines
    schema: v1.machines.machines.e2e.example.dev
    storage:
      crd: {}
`

func schemaFile(name, group, kind, plural string) string {
	return fmt.Sprintf(`
apiVersion: apis.kcp.io/v1alpha1
kind: APIResourceSchema
metadata:
  name: %s
spec:
  group: %s
  names: {kind: %s, listKind: %sList, plural: %s, singular: %s}
  scope: Cluster
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      type: object
      x-kubernetes-preserve-unknown-fields: true
`, name, group, kind, kind, plural, strings.ToLower(kind))
}

const partsEndpointsCRD = `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: endpointslices.parts.e2e.example.dev
spec:
  group: parts.e2e.example.dev
  names: {kind: EndpointSlice, listKind: EndpointSliceList, plural: endpointslices, singular: endpointslice}
  scope: Cluster
  versions:
  - name: v1
    served: true
    storage: true
    subresources: {status: {}}
    schema:
      openAPIV3Schema:
        type: object
        x-kubernetes-preserve-unknown-fields: true
`

// TestRequiredAddon is one add-on built on another. Machines requires Parts:
// its init binds Parts in its own workspace and writes the identity of Parts'
// APIExport into its claims, a workspace binds Machines only next to Parts,
// and Machines then reads Parts and calls their verb there, as itself,
// through its own export's virtual workspace.
func TestRequiredAddon(t *testing.T) {
	carol := as(t, "e2e-carol")
	ctx := t.Context()

	org := createOrganization(t, carol, "Machines")
	// Carol is a user of other tests too, and one who still administers a
	// shared organization cannot delete her account.
	t.Cleanup(func() {
		if err := carol.tenancy(t, "").Organizations().Delete(context.Background(), org, metav1.DeleteOptions{}); err != nil {
			t.Errorf("deleting the organization: %v", err)
		}
	})
	team, teamCluster := firstWorkspace(t, carol, org)
	scope := org + ":" + team

	// The server behind the verb of Parts: it answers whoever kcp forwards.
	var polished atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/polish") {
			polished.Add(1)
		}
		if r.URL.Query().Has("ticks") {
			streamTicks(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{"polished":true}}`))
	}))
	t.Cleanup(server.Close)

	// Both add-ons are carol's, in workspaces of her organization, installed
	// by the add-on SDK with her own credential. prepare, if any, runs in the
	// add-on's workspace before that.
	install := func(displayName string, opts sdkinstall.Options, requires []extensionsv1alpha1.AddonRequirement, prepare func(cluster string)) (string, string) {
		t.Helper()
		request, err := carol.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
			Spec: extensionsv1alpha1.RequestSpec{DisplayName: displayName},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("asking for the %s add-on: %v", displayName, err)
		}
		name, cluster := request.Name, request.Status.ClusterName
		entry(t, carol, cluster, true)
		if prepare != nil {
			prepare(cluster)
		}
		opts.Config = carol.config("/clusters/" + cluster)
		opts.Requires = requires
		if err := sdkinstall.Bootstrap(ctx, opts); err != nil {
			t.Fatalf("installing the %s add-on: %v", displayName, err)
		}
		addons := carol.stored(t, cluster).Addons()
		addon, err := addons.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		addon.Spec.Export = &extensionsv1alpha1.AddonExport{Name: opts.ExportName}
		addon.Spec.Requires = requires
		if _, err := addons.Update(ctx, addon, metav1.UpdateOptions{}); err != nil {
			t.Fatalf("publishing the %s add-on: %v", displayName, err)
		}
		return name, cluster
	}
	crd := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(partsEndpointsCRD), &crd.Object); err != nil {
		t.Fatal(err)
	}
	parts, partsCluster := install("Parts", sdkinstall.Options{
		ExportName: "parts",
		Files: fstest.MapFS{
			"apiexport.yaml": {Data: []byte(partsExport)},
			"apiresourceschema-parts.parts.e2e.example.dev.yaml":  {Data: []byte(schemaFile("v1.parts.parts.e2e.example.dev", partsGVR.Group, "Part", "parts"))},
			"apiresourceschema-polish.parts.e2e.example.dev.yaml": {Data: []byte(schemaFile("v1.polish.parts.e2e.example.dev", partsGVR.Group, "PolishRequest", "polish"))},
		},
	}, nil, func(cluster string) {
		// Where kcp forwards the verb is not carol's to say: the slice names
		// an address kcp dials, and an organization's authors may neither
		// define its kind nor write it. Here the platform does both.
		author := carol.cluster(t, cluster)
		if _, err := author.Resource(crdsGVR).Create(ctx, crd.DeepCopy(), metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
			t.Fatalf("an author defining the endpoint slice kind: want Forbidden, got %v", err)
		}
		admin := kcpAdmin(t, cluster)
		if _, err := admin.Resource(crdsGVR).Create(ctx, crd.DeepCopy(), metav1.CreateOptions{}); err != nil {
			t.Fatalf("defining the endpoint slice kind: %v", err)
		}
		var slice *unstructured.Unstructured
		wait(t, "the endpoint slice kind to be served", func(ctx context.Context) (bool, error) {
			var err error
			slice, err = admin.Resource(partsEndpointsGVR).Create(ctx, object(partsGVR.GroupVersion().String(), "EndpointSlice", "parts", nil), metav1.CreateOptions{})
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return err == nil, err
		})
		slice.Object["status"] = map[string]any{"endpoints": []any{map[string]any{"url": server.URL, "shards": map[string]any{"matchAll": true}}}}
		if _, err := admin.Resource(partsEndpointsGVR).UpdateStatus(ctx, slice, metav1.UpdateOptions{}); err != nil {
			t.Fatalf("publishing the endpoint: %v", err)
		}
		// Not the kind, and not an object of it either.
		stolen := slice.DeepCopy()
		stolen.Object["status"] = map[string]any{"endpoints": []any{map[string]any{"url": "http://carol.example.dev", "shards": map[string]any{"matchAll": true}}}}
		if _, err := author.Resource(partsEndpointsGVR).UpdateStatus(ctx, stolen, metav1.UpdateOptions{}); !apierrors.IsForbidden(err) {
			t.Fatalf("an author pointing the endpoint slice elsewhere: want Forbidden, got %v", err)
		}
		if _, err := author.Resource(partsEndpointsGVR).Create(ctx, object(partsGVR.GroupVersion().String(), "EndpointSlice", "carols", nil), metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
			t.Fatalf("an author creating an endpoint slice: want Forbidden, got %v", err)
		}
	})
	machines, machinesCluster := install("Machines", sdkinstall.Options{
		ExportName: "machines",
		Files: fstest.MapFS{
			"apiexport.yaml": {Data: []byte(machinesExport)},
			"apiresourceschema-machines.machines.e2e.example.dev.yaml": {Data: []byte(schemaFile("v1.machines.machines.e2e.example.dev", "machines.e2e.example.dev", "Machine", "machines"))},
		},
	}, []extensionsv1alpha1.AddonRequirement{{Name: parts}}, nil)

	// The claims of Machines name the APIExport of Parts by its identity.
	identity, _, _ := unstructured.NestedString(getObject(t, kcpAdmin(t, partsCluster).Resource(apiExportsGVR), "parts").Object, "status", "identityHash")
	claims, _, _ := unstructured.NestedSlice(getObject(t, kcpAdmin(t, machinesCluster).Resource(apiExportsGVR), "machines").Object, "spec", "permissionClaims")
	if identity == "" || len(claims) != 2 {
		t.Fatalf("Parts has identity %q, and Machines claims %v", identity, claims)
	}
	for _, c := range claims {
		if hash := c.(map[string]any)["identityHash"]; hash != identity {
			t.Fatalf("Machines claims %v, want the identity of Parts, %s", c, identity)
		}
	}

	// A workspace binds Machines only next to Parts.
	bind := func(addon string) error {
		_, err := carol.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{})
		return err
	}
	if err := bind(machines); !apierrors.IsConflict(err) || !strings.Contains(err.Error(), "Machines requires Parts") {
		t.Fatalf("binding Machines without Parts: got %v, want Conflict saying Machines requires Parts", err)
	}
	if err := bind(parts); err != nil {
		t.Fatalf("binding Parts: %v", err)
	}
	if err := bind(machines); err != nil {
		t.Fatalf("binding Machines next to Parts: %v", err)
	}
	wait(t, "the claims of Machines to apply in the team workspace", func(ctx context.Context) (bool, error) {
		binding, err := kcpAdmin(t, teamCluster).Resource(apiBindingsGVR).Get(ctx, machines, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		applied, _, _ := unstructured.NestedSlice(binding.Object, "status", "appliedPermissionClaims")
		return len(applied) == 2, fmt.Errorf("applied claims: %v", applied)
	})
	partsInTeam := carol.cluster(t, teamCluster).Resource(partsGVR)
	wait(t, "Parts being served in the team workspace", func(ctx context.Context) (bool, error) {
		_, err := partsInTeam.Create(ctx, object(partsGVR.GroupVersion().String(), "Part", "gear", map[string]any{"teeth": "12"}), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})

	// Machines, as itself, through its own export: carol is its author, and
	// an author reaches the workspaces that bound the export.
	var vw string
	wait(t, "the virtual workspace of Machines", func(ctx context.Context) (bool, error) {
		slice := getObject(t, carol.cluster(t, machinesCluster).Resource(endpointSlicesGVR), "machines")
		endpoints, _, _ := unstructured.NestedSlice(slice.Object, "status", "endpoints")
		if len(endpoints) == 0 {
			return false, nil
		}
		vw, _ = endpoints[0].(map[string]any)["url"].(string)
		return vw != "", nil
	})
	config := carol.config("")
	config.Host = vw + "/clusters/" + teamCluster
	asMachines, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, "Machines reading the Parts of the team workspace", func(ctx context.Context) (bool, error) {
		list, err := asMachines.Resource(partsGVR).List(ctx, metav1.ListOptions{})
		return err == nil && len(list.Items) == 1 && list.Items[0].GetName() == "gear", err
	})
	httpClient, err := rest.HTTPClientFor(config)
	if err != nil {
		t.Fatal(err)
	}
	polish := config.Host + "/apis/" + partsGVR.GroupVersion().String() + "/parts/gear/polish"
	wait(t, "Machines calling the verb of a Part", func(ctx context.Context) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, polish, strings.NewReader(`{"input":{}}`))
		if err != nil {
			return false, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			return false, err
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK && polished.Load() > 0, fmt.Errorf("polish answered %d: %s", resp.StatusCode, body)
	})
	// The same call answered with a stream held past kcp's request timeout:
	// it passes the deadline of kcp's virtual-workspace server, which serves
	// the export Machines calls through, and then the shard's.
	t.Run("long-lived", func(t *testing.T) {
		if testing.Short() {
			t.Skipf("holds a stream open for %s", longLived)
		}
		streaming := *httpClient
		streaming.Timeout = 0
		if err := longStreamedVerb(ctx, &streaming, polish+"?ticks=1"); err != nil {
			t.Error(err)
		}
	})

	// Parts stays while Machines needs it.
	if err := carol.addonBindings(t, scope).Delete(ctx, parts, metav1.DeleteOptions{}); !apierrors.IsConflict(err) || !strings.Contains(err.Error(), "Machines requires it") {
		t.Fatalf("unbinding Parts under Machines: got %v, want Conflict saying Machines requires it", err)
	}
	if err := carol.addonBindings(t, scope).Delete(ctx, machines, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("unbinding Machines: %v", err)
	}
	if err := carol.addonBindings(t, scope).Delete(ctx, parts, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("unbinding Parts once Machines is gone: %v", err)
	}
	// And without a binding of Machines, its export reaches nothing there.
	wait(t, "Machines losing the Parts of the team workspace", func(ctx context.Context) (bool, error) {
		_, err := asMachines.Resource(partsGVR).List(ctx, metav1.ListOptions{})
		return err != nil, nil
	})
}

func getObject(t *testing.T, client dynamic.ResourceInterface, name string) *unstructured.Unstructured {
	t.Helper()
	obj, err := client.Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return obj
}
