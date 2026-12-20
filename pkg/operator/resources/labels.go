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
	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

const (
	// ManagedBy is the app.kubernetes.io/managed-by of everything the
	// operator creates.
	ManagedBy = "railgrid-operator"

	// PartOf is the app.kubernetes.io/part-of of everything the operator
	// creates.
	PartOf = "railgrid"

	LabelName      = "app.kubernetes.io/name"
	LabelInstance  = "app.kubernetes.io/instance"
	LabelComponent = "app.kubernetes.io/component"
	LabelVersion   = "app.kubernetes.io/version"
	LabelPartOf    = "app.kubernetes.io/part-of"
	LabelManagedBy = "app.kubernetes.io/managed-by"

	// LabelPlatform carries the name of the Platform an object belongs to.
	LabelPlatform = operatorv1alpha1.GroupName + "/platform"

	// LabelAddon carries the name of the PlatformAddon an object belongs
	// to.
	LabelAddon = operatorv1alpha1.GroupName + "/addon"
)

// SelectorLabels are the labels that select the pods of one component of a
// Platform. A workload's selector is immutable, so nothing that changes over
// the Platform's life is in here.
func SelectorLabels(platform *operatorv1alpha1.Platform, component string) map[string]string {
	return map[string]string{
		LabelName:     PartOf + "-" + component,
		LabelInstance: platform.Name,
	}
}

// Labels are the labels of every object of one component of a Platform:
// SelectorLabels and what describes the object.
func Labels(platform *operatorv1alpha1.Platform, component string) map[string]string {
	labels := SelectorLabels(platform, component)
	labels[LabelComponent] = component
	labels[LabelPartOf] = PartOf
	labels[LabelManagedBy] = ManagedBy
	labels[LabelPlatform] = platform.Name
	return labels
}

// AddonSelectorLabels are the labels that select the pods of an add-on's
// server.
func AddonSelectorLabels(addon *operatorv1alpha1.PlatformAddon) map[string]string {
	return map[string]string{
		LabelName:     PartOf + "-addon-" + addon.Name,
		LabelInstance: addon.Spec.PlatformRef.Name,
	}
}

// ComponentAddonInit labels an add-on's init Job and its pods. The hub
// sub-reconciler finds the inits of a Platform's add-ons by it.
const ComponentAddonInit = "addon-init"

// AddonLabels are the labels of every object of an add-on.
func AddonLabels(addon *operatorv1alpha1.PlatformAddon) map[string]string {
	labels := AddonSelectorLabels(addon)
	labels[LabelComponent] = "addon"
	labels[LabelPartOf] = PartOf
	labels[LabelManagedBy] = ManagedBy
	labels[LabelPlatform] = addon.Spec.PlatformRef.Name
	labels[LabelAddon] = addon.Name
	return labels
}

// MergeLabels sets every label of want on have and returns the result. It
// leaves the labels others put on the object alone, which is what a mutate
// function of Apply wants.
func MergeLabels(have, want map[string]string) map[string]string {
	if have == nil {
		have = make(map[string]string, len(want))
	}
	for k, v := range want {
		have[k] = v
	}
	return have
}
