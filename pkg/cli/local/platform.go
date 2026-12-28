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

package local

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
)

// What local up makes in the cluster for the operator: one Platform, the
// cluster itself as its runtime cluster, and the add-ons, all in one
// namespace. The hub serves the add-ons of the catalog, except those of
// dedicatedAddons; a custom add-on runs in a pod of its own.
const (
	platformNamespace  = "railgrid"
	platformName       = "railgrid"
	runtimeClusterName = "local"
	gatewayCASecret    = "railgrid-gateway-ca"
	gatewayCAKey       = "ca.crt"
)

// mockConnector is the one connector of the local railgrid's Dex: Dex's own
// mockCallback, which asks nothing and signs every browser in as the same
// person. Nobody has to prove who they are, and that is acceptable here only
// because the local railgrid listens on 127.0.0.1: whoever reaches it is
// already on this machine. With a connector configured the operator gives Dex
// no local user, and with one connector Dex shows no page of its own.
const mockConnector = `{"type":"mockCallback","id":"mock","name":"Local"}`

// mockUserEmail is the email of the person mockCallback signs in, fixed in
// Dex (connector/mock). The Platform names them as its manager: without the
// local user, the operator has nobody to make one.
const mockUserEmail = "kilgore@kilgore.trout"

// actsOnRuntimeCluster says whether the add-on of the catalog called name
// acts on a runtime cluster: local up points it at this one.
func actsOnRuntimeCluster(name string) bool {
	entry, ok := catalog.Get(name)
	return ok && entry.RuntimeCluster
}

// dedicatedAddons run in a pod of their own rather than in the hub: they keep
// durable files (agents' blob store), which in the hub have to go to an
// object store, and the local railgrid has none.
var dedicatedAddons = map[string]bool{"agents": true}

// worksuiteImage is the Worksuite release local up runs. Worksuite is built
// and released from another repository (railgrid/providers, tags
// addons/worksuite/vX.Y.Z), so its version is not --version, and no railgrid
// release says which Worksuite goes with it: the pin is here, and is moved
// by hand.
// The package is public, which it has to be: a PlatformAddon has no pull
// secret.
const worksuiteImage = "ghcr.io/railgrid/railgrid-worksuite-addon:v0.0.9"

// customAddon is what local up knows of an add-on outside the operator's
// catalog, which the catalog would have said: its PlatformAddon's spec.image
// and spec.custom.
type customAddon struct {
	// image is a full reference of a published release. It is pulled by
	// the cluster even with --load-images: this checkout does not build it.
	image string
	// port is the port the image's server listens on.
	port int32
	// database says the add-on keeps its state in Postgres: the operator
	// gives it a database of its own in the Platform's managed one.
	database bool
	// requires are the add-ons this one builds on. The operator holds its
	// init until they are Available, and never is one that is not
	// installed, so local up refuses the list up front (checkAddons).
	requires []string
}

// customAddons are the add-ons local up installs that are not of the
// catalog. They run in a pod of their own: the hub carries none of their
// code.
//
// Worksuite (Documents, Sheets, Slides) keeps everything in its database,
// uploaded images too, and runs the agents of the agents add-on. Two of its
// features take a service of their own and are off here: the browser html
// slides are drawn in to measure them (WORKSUITE_SLIDES_BROWSER_URL, a
// sidecar), without which they are saved unmeasured, and slide image
// generation (WORKSUITE_SLIDES_IMAGE_*).
var customAddons = map[string]customAddon{
	"worksuite": {image: worksuiteImage, port: 8086, database: true, requires: []string{"agents"}},
}

// checkAddons refuses a list of add-ons that names one neither the catalog
// nor customAddons knows, or one without an add-on it requires. The operator
// would say the same in the add-on's status, but only after local up had
// waited for it in vain.
func checkAddons(addons []string) error {
	installed := map[string]bool{}
	for _, name := range addons {
		installed[name] = true
	}
	for _, name := range addons {
		var requires []string
		if entry, ok := catalog.Get(name); ok {
			requires = entry.Requires
		} else if custom, ok := customAddons[name]; ok {
			requires = custom.requires
		} else {
			return fmt.Errorf("there is no add-on called %q: --addons takes %s", name, strings.Join(knownAddons(), ", "))
		}
		for _, required := range requires {
			if !installed[required] {
				return fmt.Errorf("the %s add-on requires %s: add %s to --addons, or leave %s out", name, required, required, name)
			}
		}
	}
	return nil
}

// knownAddons are the names --addons takes.
func knownAddons() []string {
	names := catalog.Names()
	for name := range customAddons {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// needsRuntimeCluster says whether an add-on to install acts on a runtime
// cluster, and so whether local up makes the RuntimeCluster.
func (e *environment) needsRuntimeCluster() bool {
	return slices.ContainsFunc(e.Addons, actsOnRuntimeCluster)
}

// platformManifests are the objects local up applies for the operator, as a
// multi-document YAML stream.
func (e *environment) platformManifests() ([]byte, error) {
	ca, err := os.ReadFile(filepath.Join(e.caDir, caCertFile))
	if err != nil {
		return nil, err
	}

	gvk := operatorv1alpha1.SchemeGroupVersion
	objects := []any{
		&corev1.Namespace{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
			ObjectMeta: metav1.ObjectMeta{Name: platformNamespace},
		},
		&corev1.Secret{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Namespace: platformNamespace, Name: gatewayCASecret},
			Data:       map[string][]byte{gatewayCAKey: ca},
		},
		&operatorv1alpha1.Platform{
			TypeMeta:   metav1.TypeMeta{APIVersion: gvk.String(), Kind: "Platform"},
			ObjectMeta: metav1.ObjectMeta{Namespace: platformNamespace, Name: platformName},
			Spec: operatorv1alpha1.PlatformSpec{
				Version:     e.Version,
				ExternalURL: e.url(),
				APIURL:      e.apiURL(),
				KCP:         operatorv1alpha1.PlatformKCP{Embedded: &operatorv1alpha1.EmbeddedKCP{Storage: resource.MustParse("5Gi")}},
				Identity: operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{
					Connectors: []operatorv1alpha1.DexConnector{{RawExtension: runtime.RawExtension{Raw: []byte(mockConnector)}}},
				}},
				Hub:      &operatorv1alpha1.PlatformHub{ManagementUsers: []string{mockUserEmail}},
				Database: operatorv1alpha1.PlatformDatabase{Managed: &operatorv1alpha1.ManagedDatabase{Storage: resource.MustParse("2Gi")}},
				Gateway: operatorv1alpha1.PlatformGateway{
					ParentRef:   &operatorv1alpha1.GatewayParentReference{Name: gatewayName, Namespace: gatewayNamespace},
					CASecretRef: &operatorv1alpha1.SecretKeyReference{Name: gatewayCASecret, Key: gatewayCAKey},
				},
			},
		},
	}

	if e.needsRuntimeCluster() {
		objects = append(objects, &operatorv1alpha1.RuntimeCluster{
			TypeMeta:   metav1.TypeMeta{APIVersion: gvk.String(), Kind: "RuntimeCluster"},
			ObjectMeta: metav1.ObjectMeta{Namespace: platformNamespace, Name: runtimeClusterName},
			Spec: operatorv1alpha1.RuntimeClusterSpec{
				Local: &operatorv1alpha1.RuntimeClusterLocal{},
				Gateway: &operatorv1alpha1.RuntimeClusterGateway{
					Name:          gatewayName,
					Namespace:     gatewayNamespace,
					AppBaseDomain: e.appsDomain,
					PublicPort:    ptr.To(int32(e.Port)),
				},
			},
		})
	}

	for _, name := range e.Addons {
		addon := &operatorv1alpha1.PlatformAddon{
			TypeMeta:   metav1.TypeMeta{APIVersion: gvk.String(), Kind: "PlatformAddon"},
			ObjectMeta: metav1.ObjectMeta{Namespace: platformNamespace, Name: name},
			Spec: operatorv1alpha1.PlatformAddonSpec{
				PlatformRef: operatorv1alpha1.LocalObjectReference{Name: platformName},
				Placement:   operatorv1alpha1.PlacementHub,
			},
		}
		if dedicatedAddons[name] {
			addon.Spec.Placement = operatorv1alpha1.PlacementDedicated
		}
		if actsOnRuntimeCluster(name) {
			addon.Spec.RuntimeClusterRef = &operatorv1alpha1.LocalObjectReference{Name: runtimeClusterName}
		}
		if name == "agents" {
			config, err := agentsConfig()
			if err != nil {
				return nil, err
			}
			addon.Spec.Config = &runtime.RawExtension{Raw: config}
		}
		if custom, ok := customAddons[name]; ok {
			addon.Spec.Image = custom.image
			addon.Spec.Placement = operatorv1alpha1.PlacementDedicated
			addon.Spec.Custom = &operatorv1alpha1.CustomAddon{Port: custom.port, Database: custom.database}
			for _, required := range custom.requires {
				addon.Spec.Custom.Requires = append(addon.Spec.Custom.Requires, operatorv1alpha1.AddonRequirement{Name: required})
			}
		}
		objects = append(objects, addon)
	}

	var buf bytes.Buffer
	for _, obj := range objects {
		data, err := yaml.Marshal(obj)
		if err != nil {
			return nil, err
		}
		buf.WriteString("---\n")
		buf.Write(data)
	}
	return buf.Bytes(), nil
}
