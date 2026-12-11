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

package resources

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// TestSubPackageNames pins the names that used to be made in the packages
// that create the objects: moving them here must not have renamed anything.
func TestSubPackageNames(t *testing.T) {
	platform, addon := testPlatform(), testAddon("edges")
	hash := strings.Repeat("0123456789abcdef", 4)
	for got, want := range map[string]string{
		DexLocalUserSecretName(platform):        "railgrid-dex-admin",
		DexServiceAccountName(platform):         "railgrid-dex",
		DexRoleName(platform):                   "railgrid-dex",
		HubServiceAccountName(platform):         "railgrid-hub",
		HubRoleName(platform):                   "railgrid-hub",
		KCPHubMappingsConfigMapName(platform):   "railgrid-kcp-hub-mappings",
		KCPServerCAConfigMapName(platform):      "railgrid-kcp-server-ca",
		KCPIssuerName(platform):                 "railgrid-kcp-selfsigned",
		KCPRootShardName(platform):              "railgrid-root",
		KCPShardName(platform, 2):               "railgrid-shard-2",
		KCPFrontProxyName(platform):             "railgrid-kcp",
		KCPFrontProxyServiceName(platform):      "railgrid-kcp-front-proxy",
		KCPKubeconfigName(platform):             "railgrid-kcp-admin",
		KCPSourceKubeconfigSecretName(platform): "railgrid-kcp-admin-source",
		AddonAdminKubeconfigSecretName(addon):   "railgrid-addon-edges-admin-kubeconfig",
		AddonInitServiceAccountName(addon):      "railgrid-addon-edges-init",
		AddonInitRoleName(addon):                "railgrid-addon-edges-init",
		AddonDatabaseJobName(addon, hash):       "railgrid-addon-edges-db-0123456789",
		AddonDataClaimName(addon):               "railgrid-addon-edges-data",
		AddonRouteName(addon):                   "railgrid-addon-edges-public",
		AddonRouteComponent(addon):              "addon-edges-public",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestAddresses(t *testing.T) {
	platform := testPlatform()
	platform.Namespace = "railgrid-system"
	if got, want := HubBackendURL(platform), "https://railgrid-hub.railgrid-system.svc:9443"; got != want {
		t.Errorf("HubBackendURL: got %q, want %q", got, want)
	}
	if got, want := EmbeddedKCPURL(platform), "https://railgrid-hub.railgrid-system.svc:6443"; got != want {
		t.Errorf("EmbeddedKCPURL: got %q, want %q", got, want)
	}
	if got := HubBackendHost(platform); got != "" {
		t.Errorf("HubBackendHost without spec.kcp.external.hubURL: got %q", got)
	}
	// The backend's host is one a certificate for the Service covers.
	names := ServiceDNSNames(HubServiceName(platform), platform.Namespace)
	found := false
	for _, name := range names {
		found = found || name == ServiceHost(platform, HubServiceName(platform))
	}
	if !found {
		t.Errorf("ServiceHost is not one of ServiceDNSNames %v", names)
	}

	platform.Spec.KCP.External = &operatorv1alpha1.ExternalKCP{HubURL: "https://hub.example.com:8443"}
	if got, want := HubBackendURL(platform), "https://hub.example.com:8443"; got != want {
		t.Errorf("HubBackendURL with hubURL: got %q, want %q", got, want)
	}
	if got, want := HubBackendHost(platform), "hub.example.com"; got != want {
		t.Errorf("HubBackendHost: got %q, want %q", got, want)
	}
}

func TestPostgresAndKCPImages(t *testing.T) {
	platform := testPlatform()
	for name, tc := range map[string]struct {
		mutate func(*operatorv1alpha1.Platform)
		want   string
	}{
		"default": {func(*operatorv1alpha1.Platform) {}, "postgres:17"},
		"external database": {func(p *operatorv1alpha1.Platform) {
			p.Spec.Database.External = &operatorv1alpha1.ExternalDatabase{}
		}, "postgres:17"},
		"managed image": {func(p *operatorv1alpha1.Platform) {
			p.Spec.Database.Managed = &operatorv1alpha1.ManagedDatabase{Image: "postgres:16"}
		}, "postgres:16"},
		"override wins": {func(p *operatorv1alpha1.Platform) {
			p.Spec.Database.Managed = &operatorv1alpha1.ManagedDatabase{Image: "postgres:16"}
			p.Spec.Images = map[string]string{ComponentPostgres: "mirror/postgres:17"}
		}, "mirror/postgres:17"},
	} {
		p := platform.DeepCopy()
		tc.mutate(p)
		if got := PostgresImage(p); got != tc.want {
			t.Errorf("%s: PostgresImage is %q, want %q", name, got, tc.want)
		}
		// No release has a railgrid-postgres image: Image never names one.
		if got := Image(p, ComponentPostgres); got != tc.want {
			t.Errorf("%s: Image(postgres) is %q, want %q", name, got, tc.want)
		}
	}
	if got := Image(platform, ComponentKCP); got != "" {
		t.Errorf("Image(kcp) without an override is %q, want none", got)
	}

	for image, want := range map[string]struct {
		repository, tag string
		set, fails      bool
	}{
		"":                                    {repository: DefaultKCPImageRepository, tag: DefaultKCPImageTag},
		"ghcr.io/kcp-dev/kcp:v0.31.0":         {repository: "ghcr.io/kcp-dev/kcp", tag: "v0.31.0", set: true},
		"localhost:5001/kcp:dev":              {repository: "localhost:5001/kcp", tag: "dev", set: true},
		"localhost:5001/kcp":                  {set: true, fails: true},
		"ghcr.io/kcp-dev/kcp":                 {set: true, fails: true},
		"ghcr.io/kcp-dev/kcp@sha256:abc":      {set: true, fails: true},
		"ghcr.io/kcp-dev/kcp:v0.31@sha256:ab": {set: true, fails: true},
		"ghcr.io/kcp-dev/kcp:":                {set: true, fails: true},
	} {
		p := platform.DeepCopy()
		if image != "" {
			p.Spec.Images = map[string]string{ComponentKCP: image}
		}
		repository, tag, set, err := KCPImage(p)
		if repository != want.repository || tag != want.tag || set != want.set || (err != nil) != want.fails {
			t.Errorf("KCPImage(%q) = %q, %q, %v, %v; want %q, %q, %v, fails=%v", image, repository, tag, set, err, want.repository, want.tag, want.set, want.fails)
		}
	}
}

// TestAddonRouteIsTheAddons checks that a route made for an add-on is
// controlled by the PlatformAddon, so that it is collected with it, and that
// each owner's DeleteRoutes removes its own routes and nobody else's.
func TestAddonRouteIsTheAddons(t *testing.T) {
	ctx, platform := context.Background(), testGatewayPlatform()
	addon := testAddon("agents")
	addon.Namespace, addon.UID = platform.Namespace, "addon-uid"
	c, scheme := gatewayClient(t, platform, HTTPRouteGVK, BackendTLSPolicyGVK)

	if err := EnsureHTTPRoute(ctx, c, scheme, platform, platform, HTTPRoute{
		Name: RouteName(platform, ComponentKCP), Component: ComponentKCP, Rules: []HTTPRouteRule{{ServiceName: "kcp", Port: 6443}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureHTTPRoute(ctx, c, scheme, platform, addon, HTTPRoute{
		Name: AddonRouteName(addon), Component: AddonRouteComponent(addon), Labels: AddonLabels(addon),
		Rules: []HTTPRouteRule{{PathPrefix: "/webhooks/", ServiceName: AddonServiceName(addon), Port: 8093}},
	}); err != nil {
		t.Fatal(err)
	}

	route := newUnstructured(HTTPRouteGVK, platform.Namespace, AddonRouteName(addon))
	if err := c.Get(ctx, client.ObjectKeyFromObject(route), route); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(route, addon) || metav1.IsControlledBy(route, platform) {
		t.Errorf("the add-on's route is controlled by %v, want the PlatformAddon", route.GetOwnerReferences())
	}
	if route.GetLabels()[LabelAddon] != addon.Name || route.GetLabels()[LabelPlatform] != platform.Name {
		t.Errorf("the add-on's route has labels %v", route.GetLabels())
	}
	// It attaches to the Platform's Gateway all the same.
	parents, _, _ := unstructured.NestedSlice(route.Object, "spec", "parentRefs")
	if len(parents) != 1 || parents[0].(map[string]any)["name"] != platform.Spec.Gateway.ParentRef.Name {
		t.Errorf("the add-on's route has parentRefs %v", parents)
	}

	names := func() []string {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(HTTPRouteGVK.GroupVersion().WithKind("HTTPRouteList"))
		if err := c.List(ctx, list, client.InNamespace(platform.Namespace)); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, item := range list.Items {
			names = append(names, item.GetName())
		}
		return names
	}

	if err := DeleteRoutes(ctx, c, platform); err != nil {
		t.Fatal(err)
	}
	if got := names(); len(got) != 1 || got[0] != AddonRouteName(addon) {
		t.Errorf("after the Platform's DeleteRoutes: %v, want only the add-on's route", got)
	}
	if err := DeleteRoutes(ctx, c, addon); err != nil {
		t.Fatal(err)
	}
	if got := names(); len(got) != 0 {
		t.Errorf("after the add-on's DeleteRoutes: %v, want none", got)
	}
}
