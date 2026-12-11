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

package addon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	// componentInit and componentDatabase label the Jobs of an add-on and
	// their pods. Those carry no app.kubernetes.io/name: the server's
	// Service and Deployment select on it, and a Job's pod must never be
	// one of the server's.
	// componentAddon labels the server's serving certificate.
	componentAddon    = "addon"
	componentInit     = "addon-init"
	componentDatabase = "addon-database"

	// secretsHashAnnotation, on the server's pod template, is a hash of the
	// content of every Secret the pod reads, so that a changed Secret rolls
	// the pods.
	secretsHashAnnotation = operatorv1alpha1.GroupName + "/secrets-hash"
)

// jobLabels are the labels of an add-on's Job of one component, and of its
// pods.
func jobLabels(addon *operatorv1alpha1.PlatformAddon, component string) map[string]string {
	return map[string]string{
		resources.LabelComponent: component,
		resources.LabelPartOf:    resources.PartOf,
		resources.LabelManagedBy: resources.ManagedBy,
		resources.LabelPlatform:  addon.Spec.PlatformRef.Name,
		resources.LabelAddon:     addon.Name,
	}
}

// hashOf is a hash of v's JSON form: the key of a Job by its inputs.
func hashOf(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("hashing inputs: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
