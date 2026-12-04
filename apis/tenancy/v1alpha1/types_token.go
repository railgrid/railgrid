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

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Token is a long-lived credential of one workspace for a program: an MCP
// client, a CI job, an agent. It authenticates as a ServiceAccount of the
// workspace and holds the workspace's tools role: the APIs of the add-ons
// bound there, and what a client needs to find them. kcp scopes it to the
// workspace, so it works nowhere else.
//
// It is never stored by the tenancy virtual workspace: creating one creates a
// ServiceAccount, its token Secret and its role binding in the workspace,
// deleting one removes them. The bearer itself is in the answer to the create
// and nowhere afterwards. metadata.name names the ServiceAccount.
type Token struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   TokenSpec   `json:"spec,omitempty"`
	Status TokenStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// TokenList is a list of Tokens.
type TokenList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Token `json:"items"`
}

// TokenSpec is what the token is for.
type TokenSpec struct {
	// Description says what the token is for, for whoever lists them later.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Description string `json:"description,omitempty"`
}

// TokenStatus is the observed state of a Token.
type TokenStatus struct {
	// Token is the bearer. It is set in the answer to creating the Token and
	// never again: whoever created it is the only one who ever saw it.
	// +optional
	Token string `json:"token,omitempty"`
	// Identity is the kcp username the token authenticates as.
	// +optional
	Identity string `json:"identity,omitempty"`
	// CreatedBy is the name of the User who created the token.
	// +optional
	CreatedBy string `json:"createdBy,omitempty"`
}
