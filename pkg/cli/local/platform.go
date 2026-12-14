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
	"os"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// What local up makes in the cluster for the operator: one Platform, the
// cluster itself as its runtime cluster, and the add-ons, all in one
// namespace and every add-on served by the hub.
const (
	platformNamespace  = "railgrid"
	platformName       = "railgrid"
	runtimeClusterName = "local"
	gatewayCASecret    = "railgrid-gateway-ca"
	gatewayCAKey       = "ca.crt"
)

// runtimeClusterAddons are the add-ons of the catalog that act on a runtime
// cluster (catalog Entry.RuntimeCluster): local up points them at this one.
var runtimeClusterAddons = map[string]bool{"infrastructure": true}

// dedicatedAddons run in a pod of their own rather than in the hub: they keep
// durable files (agents' blob store), which in the hub have to go to an
// object store, and the local railgrid has none.
var dedicatedAddons = map[string]bool{"agents": true}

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
				Identity:    operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{}},
				Database:    operatorv1alpha1.PlatformDatabase{Managed: &operatorv1alpha1.ManagedDatabase{Storage: resource.MustParse("2Gi")}},
				Gateway: operatorv1alpha1.PlatformGateway{
					ParentRef:   &operatorv1alpha1.GatewayParentReference{Name: gatewayName, Namespace: gatewayNamespace},
					CASecretRef: &operatorv1alpha1.SecretKeyReference{Name: gatewayCASecret, Key: gatewayCAKey},
				},
			},
		},
	}

	needsRuntimeCluster := false
	for _, name := range e.Addons {
		needsRuntimeCluster = needsRuntimeCluster || runtimeClusterAddons[name]
	}
	if needsRuntimeCluster {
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
		if runtimeClusterAddons[name] {
			addon.Spec.RuntimeClusterRef = &operatorv1alpha1.LocalObjectReference{Name: runtimeClusterName}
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
