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

package v1alpha1

// The kinds of the integration verbs on projects
// (virtual-workspaces/apps/integrations); see subresources_development.go.

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// IntegrationsRequest is the payload of the "integrations" custom subresource on projects:
// it lists the project's integrations with their status, what it could
// integrate with and the bound add-ons' action catalog (GET); attaches one
// (POST); approves and revokes an integration's actions (PATCH
// integrations/<alias>); and detaches one (DELETE integrations/<alias>).
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=integrations,scope=Cluster
type IntegrationsRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// IntegrationsResponse is what the "integrations" verb answers with.
type IntegrationsResponse struct {
	// Result is the response's "result" member.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// IntegrationActionsRequest is the payload of the "integration-actions" custom subresource on
// projects: it calls an approved action of the integration
// integration-actions/<alias> names, as the project's ServiceAccount.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=integration-actions,scope=Cluster
type IntegrationActionsRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body's "input" member: {action, actionVersion,
	// input}.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// IntegrationActionsResponse is what the "integration-actions" verb answers with.
type IntegrationActionsResponse struct {
	// Result is the response's "result" member: what the action answered.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(SchemeGroupVersion,
			&IntegrationsRequest{},
			&IntegrationActionsRequest{},
		)
		return nil
	})
}
