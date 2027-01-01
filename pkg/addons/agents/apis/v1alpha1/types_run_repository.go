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
	"k8s.io/apimachinery/pkg/runtime"
)

// ConditionResultPublished is a repository run's result, once its turn
// completed. Reason Publishing while it is fetched from the runner, verified
// and handed to the code add-on (the message says what failed last, which is
// tried again); Published once it is on its branch (and pull request);
// NoChanges when the attempt changed nothing; Unusable when what the runner
// exported is not a result of this run, which fails it.
const ConditionResultPublished = "ResultPublished"

// Reasons of ConditionResultPublished.
const (
	ReasonPublishing     = "Publishing"
	ReasonPublished      = "Published"
	ReasonNoChanges      = "NoChanges"
	ReasonResultUnusable = "Unusable"
)

// The artifact names the runner keeps for itself: what a run's
// spec.repository.artifacts may not use.
const (
	ArtifactGitResult   = "git-result.json"
	ArtifactGitBundle   = "git-result.bundle"
	ArtifactScreenshots = "screenshots.json"
)

// RunArtifactsFinalizer holds a Run until the artifacts the add-on kept for
// it are deleted.
const RunArtifactsFinalizer = "agents.ai.railgrid.ai/run-artifacts"

// DefaultRunBranch is where a repository run's commit is published when its
// spec.repository.branch is empty.
func DefaultRunBranch(run string) string { return "agents/" + run }

// ResultBranch is the branch a repository run publishes to.
func (r *Run) ResultBranch() string {
	if r.Spec.Repository != nil && r.Spec.Repository.Branch != "" {
		return r.Spec.Repository.Branch
	}
	return DefaultRunBranch(r.Name)
}

// ArtifactListRequest is the payload of the "artifact-list" verb: the receipts of the files a run handed back.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=artifact-list,scope=Cluster
type ArtifactListRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// ArtifactListResponse is what the "artifact-list" verb answers with.
type ArtifactListResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

// ArtifactRequest is the payload of the "artifact" verb: one file a run handed back, base64-encoded.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=artifact,scope=Cluster
type ArtifactRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Input is the request body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Input runtime.RawExtension `json:"input,omitempty"`
}

// ArtifactResponse is what the "artifact" verb answers with.
type ArtifactResponse struct {
	// Result is the response body.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Result runtime.RawExtension `json:"result,omitempty"`
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(SchemeGroupVersion, &ArtifactListRequest{}, &ArtifactRequest{})
		return nil
	})
}
