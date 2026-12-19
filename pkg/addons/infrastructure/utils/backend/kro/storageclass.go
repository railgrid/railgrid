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

package kro

import (
	"fmt"
	"os"
	"strings"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// The platform's default storage class. With
// RAILGRID_DEFAULT_STORAGE_CLASS_NAME set, every volume claim of a graph
// that names no class of its own (a PersistentVolumeClaim, a StatefulSet's
// volumeClaimTemplates, the dev overlay's workspace and platform-state
// claims) takes its class from the reserved schema field
// RailgridStorageClassNameField, and is written without one when the field
// is empty, which leaves it to the runtime cluster's default.
//
// A claim's class cannot be changed once the claim exists, so the class is
// pinned per Instance, as a sandbox's images are (devpins.go): the Instance
// controller sets the field on the runtime object when it first makes it,
// records the class in RailgridStorageClassAnnotation, and keeps what the
// annotation says afterwards (StorageClassPin). The field's RGD default is
// empty, so an Instance made before the variable was set stays on the class
// it has, and changing the variable moves no existing volume.
//
// Leaving the field out of a claim is kro's omit(), an alpha function behind
// its CELOmitFunction feature gate: the runtime cluster's kro must run with
// --feature-gates=CELOmitFunction=true, or it rejects every RGD built here.
// The operator sets it on a kro it manages. Unsetting the variable again
// takes the class off the claims of Instances pinned to it, which the API
// server then refuses to update.

// defaultStorageClassNameEnv names the storage class new Instances' volume
// claims get.
const defaultStorageClassNameEnv = "RAILGRID_DEFAULT_STORAGE_CLASS_NAME"

// storageClassNameExpr is a claim's class: the Instance's pinned one, or no
// field at all.
const storageClassNameExpr = "${schema.spec." + infrav1alpha1.RailgridStorageClassNameField + ` != "" ? schema.spec.` +
	infrav1alpha1.RailgridStorageClassNameField + " : omit()}"

// DefaultStorageClassName is the storage class the platform is configured
// to give the volume claims of new Instances, empty when it leaves them to
// the runtime cluster's default.
func DefaultStorageClassName() string {
	return strings.TrimSpace(os.Getenv(defaultStorageClassNameEnv))
}

// StorageClassPin is the value of RailgridStorageClassNameField for an
// Instance's runtime object, and whether the field is set at all: the
// platform's default class for an Instance made now, and for one that
// exists the class it was made with (pinned, from its annotation), empty
// included. With no default
// configured the RGD has no such field and none is set.
func StorageClassPin(pinned string, exists bool) (string, bool) {
	class := DefaultStorageClassName()
	if class == "" {
		return "", false
	}
	if exists {
		return strings.TrimSpace(pinned), true
	}
	return class, true
}

// applyDefaultStorageClass declares the reserved storage class field in the
// RGD schema and points every volume claim without a class at it. It does
// nothing when no default class is configured.
func applyDefaultStorageClass(templateName string, simpleSpec map[string]any, resources []any, class string) error {
	if _, exists := simpleSpec[infrav1alpha1.RailgridStorageClassNameField]; exists {
		return fmt.Errorf("template %q: schema declares reserved field %q", templateName, infrav1alpha1.RailgridStorageClassNameField)
	}
	if strings.TrimSpace(class) == "" {
		return nil
	}
	simpleSpec[infrav1alpha1.RailgridStorageClassNameField] = `string | default=""`
	for _, r := range resources {
		res, _ := r.(map[string]any)
		tpl, _ := res["template"].(map[string]any)
		if tpl == nil {
			continue
		}
		switch tpl["kind"] {
		case "PersistentVolumeClaim":
			if tpl["apiVersion"] == "v1" {
				setClaimStorageClass(tpl)
			}
		case "StatefulSet":
			spec, _ := tpl["spec"].(map[string]any)
			claims, _ := spec["volumeClaimTemplates"].([]any)
			for _, c := range claims {
				if claim, ok := c.(map[string]any); ok {
					setClaimStorageClass(claim)
				}
			}
		}
	}
	return nil
}

// setClaimStorageClass gives claim the pinned class unless its author named
// one.
func setClaimStorageClass(claim map[string]any) {
	spec, _ := claim["spec"].(map[string]any)
	if spec == nil {
		return
	}
	if _, named := spec["storageClassName"]; named {
		return
	}
	spec["storageClassName"] = storageClassNameExpr
}
