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

package addonflow

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

// What the tools know of infrastructure's add-on Template
// (pkg/addons/infrastructure/assets/templates/addon.yaml): its name and the
// inputs an Instance of it is given. Everything else (the URL kcp dials, the
// serving certificate, the mounts) the Template wires itself.
const (
	// AddonTemplate is the Template an add-on's server runs as. It is also
	// the development Template whose scaffold a new add-on project starts
	// from.
	AddonTemplate = addonrequests.Template
	// inputName is the Instance's logical name.
	inputName = "name"
	// inputImage is the add-on's image.
	inputImage = "image"
	// inputSecretFiles.inputKubeconfig names the Secret, in the workspace's
	// default namespace, with the server's kubeconfig under "kubeconfig".
	inputSecretFiles = bindings.SecretFilesField
	inputKubeconfig  = addonrequests.KubeconfigSlot
)

// AddonValues is the Template's input for an add-on server named name,
// running image with the kubeconfig in the Secret kubeconfigSecret.
func AddonValues(name, image, kubeconfigSecret string) map[string]any {
	return map[string]any{
		inputName:        name,
		inputImage:       image,
		inputSecretFiles: map[string]any{inputKubeconfig: kubeconfigSecret},
	}
}

// AddonInstance is the Instance that runs it.
func AddonInstance(name, image, kubeconfigSecret string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": instancesGVR.GroupVersion().String(),
		"kind":       "Instance",
		"metadata":   map[string]any{"name": name},
		"spec": map[string]any{
			"template": AddonTemplate,
			"values":   AddonValues(name, image, kubeconfigSecret),
		},
	}}
}
