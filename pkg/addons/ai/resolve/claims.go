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

package resolve

import (
	"errors"
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// Reads is what Model reads, and so what an add-on that calls it through its
// export's virtual workspace has to claim: get on each, the Secret within a
// selector that takes the label the ai add-on puts on it.
var Reads = []struct {
	Group, Resource string
	// Labels are an object's labels the claim's selector has to match; nil
	// for a kind claimed whole.
	Labels map[string]string
}{
	{Group: aiv1alpha1.GroupName, Resource: "models"},
	{Group: aiv1alpha1.GroupName, Resource: "modelproviders"},
	{Resource: "secrets", Labels: map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner}},
}

// CheckClaims says what of Reads the APIExport export, as an add-on ships
// it, does not claim. A kind kcp does not serve an add-on is "no matches for
// kind" at the first turn, so each add-on's tests run this on its export.
func CheckClaims(export *unstructured.Unstructured) error {
	claims, _, err := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if err != nil {
		return err
	}
	var errs []error
	for _, want := range Reads {
		found := false
		for _, entry := range claims {
			claim, _ := entry.(map[string]any)
			group, _ := claim["group"].(string)
			resource, _ := claim["resource"].(string)
			if group != want.Group || resource != want.Resource {
				continue
			}
			found = true
			verbs, _, _ := unstructured.NestedStringSlice(claim, "verbs")
			if !slices.Contains(verbs, "get") && !slices.Contains(verbs, "*") {
				errs = append(errs, fmt.Errorf("the claim on %s/%s does not grant get: %v", group, resource, verbs))
			}
			if want.Labels == nil {
				continue
			}
			raw, has, _ := unstructured.NestedMap(claim, "defaultSelector")
			if !has {
				continue
			}
			var selector metav1.LabelSelector
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &selector); err != nil {
				errs = append(errs, fmt.Errorf("the claim on %s/%s: %w", group, resource, err))
				continue
			}
			if all, _ := raw["matchAll"].(bool); all {
				continue
			}
			s, err := metav1.LabelSelectorAsSelector(&selector)
			if err != nil {
				errs = append(errs, fmt.Errorf("the claim on %s/%s: %w", group, resource, err))
				continue
			}
			if !s.Matches(labels.Set(want.Labels)) {
				errs = append(errs, fmt.Errorf("the claim on %s/%s selects %s, which does not reach objects labelled %v", group, resource, s, want.Labels))
			}
		}
		if !found {
			errs = append(errs, fmt.Errorf("no claim on %s/%s", want.Group, want.Resource))
		}
	}
	return errors.Join(errs...)
}
