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

package projects

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Railgrid sign-in in the application is a capability a Template declares
// (spec.railgridAuth) and the infrastructure add-on verifies (a Ready
// condition of the current generation and a status capability). It is never
// inferred from a Template's inputs or components.
const (
	authCapabilityName    = "railgrid-auth"
	authCapabilityVersion = "v1"

	authSupported   = "supported"
	authNotDeclared = "not_declared"
	authPending     = "pending"
	authInvalid     = "invalid_contract"
	authUnknown     = "unknown_version"
)

// authSupport is whether a Template supports Railgrid sign-in, and why not.
type authSupport struct {
	Supported bool
	Reason    string
}

func authResult(reason string) authSupport {
	return authSupport{Supported: reason == authSupported, Reason: reason}
}

// authSupportOf reads a Template's sign-in support.
func authSupportOf(obj *unstructured.Unstructured) authSupport {
	if obj == nil {
		return authResult(authInvalid)
	}
	declaration, found, err := unstructured.NestedMap(obj.Object, "spec", "railgridAuth")
	if err != nil {
		return authResult(authInvalid)
	}
	if !found {
		return authResult(authNotDeclared)
	}
	version, ok := declaration["version"].(string)
	if !ok || !authVersionWellFormed(version) {
		return authResult(authInvalid)
	}
	if version != authCapabilityVersion {
		return authResult(authUnknown)
	}
	if obj.GetDeletionTimestamp() != nil {
		return authResult(authPending)
	}
	generation := obj.GetGeneration()
	if generation <= 0 {
		return authResult(authPending)
	}
	ready, readyFound, readyInvalid := authReadyCondition(obj, generation)
	if readyInvalid {
		return authResult(authInvalid)
	}
	if !readyFound || !ready {
		return authResult(authPending)
	}
	observed, found, err := unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	if err != nil || !found || observed != generation {
		return authResult(authPending)
	}
	if !hasCapability(obj, authCapabilityName, authCapabilityVersion) {
		return authResult(authInvalid)
	}
	return authResult(authSupported)
}

// authVersionWellFormed is "v" and a number without a leading zero.
func authVersionWellFormed(version string) bool {
	if len(version) < 2 || version[0] != 'v' || version[1] == '0' {
		return false
	}
	for i := 1; i < len(version); i++ {
		if version[i] < '0' || version[i] > '9' {
			return false
		}
	}
	return true
}

// authReadyCondition is whether the current generation is Ready, whether a
// Ready condition of it was found, and whether it failed the sign-in
// contract's validation.
func authReadyCondition(obj *unstructured.Unstructured, generation int64) (ready, found, invalid bool) {
	conditions, hasConditions, err := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if err != nil || !hasConditions {
		return false, false, false
	}
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if !ok || condition["type"] != "Ready" {
			continue
		}
		observed, hasObserved, err := unstructured.NestedInt64(condition, "observedGeneration")
		if err != nil || !hasObserved || observed != generation {
			return false, false, false
		}
		switch condition["status"] {
		case "True":
			return true, true, false
		case "False":
			return false, true, condition["reason"] == "InvalidRailgridAuth"
		default:
			return false, true, false
		}
	}
	return false, false, false
}

func hasCapability(obj *unstructured.Unstructured, name, version string) bool {
	capabilities, found, err := unstructured.NestedSlice(obj.Object, "status", "capabilities")
	if err != nil || !found {
		return false
	}
	for _, raw := range capabilities {
		capability, ok := raw.(map[string]any)
		if ok && capability["name"] == name && capability["version"] == version {
			return true
		}
	}
	return false
}
