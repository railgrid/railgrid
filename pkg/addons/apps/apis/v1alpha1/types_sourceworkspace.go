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
	"crypto/sha256"
	"encoding/hex"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// SourceWorkspaceFinalizer guards teardown of a SourceWorkspace's local git
	// checkout directory and any reference-counted cleanup.
	SourceWorkspaceFinalizer = "apps.ai.railgrid.ai/sourceworkspace-teardown"

	// SourceWorkspace lifecycle phases.
	SourceWorkspacePhasePending    = "Pending"
	SourceWorkspacePhaseUnattached = "Unattached"
	SourceWorkspacePhaseReady      = "Ready"
	SourceWorkspacePhaseConflict   = "Conflict"
	SourceWorkspacePhaseError      = "Error"

	// SourceWorkspace conditions (status.conditions).
	SourceWorkspaceConditionReady        = "Ready"
	SourceWorkspaceConditionSynced       = "Synced"
	SourceWorkspaceConditionSyncConflict = "SyncConflict"

	// SourceWorkspace publish modes.
	SourcePublishModeDirect      = "direct"
	SourcePublishModePullRequest = "pullRequest"

	// SourceWorkspaceSyncRequestAnnotation asks the SourceWorkspace controller
	// to fetch/rebase/publish immediately.
	SourceWorkspaceSyncRequestAnnotation = "apps.ai.railgrid.ai/sync-requested"
)

// SourceWorkspace is the shared git-backed working copy for one
// (repositoryRef, branch) tuple, or an unattached local git directory for a
// repo-less Project until a repository is attached.
//
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=sourceworkspaces,singular=sourceworkspace,scope=Cluster,shortName=sws,categories=railgrid
// +kubebuilder:printcolumn:name="Repository",type=string,JSONPath=".spec.repositoryRef"
// +kubebuilder:printcolumn:name="Branch",type=string,JSONPath=".spec.branch"
// +kubebuilder:printcolumn:name="Publish",type=string,JSONPath=".spec.publishMode"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Head",type=string,JSONPath=".status.headCommitSHA"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
type SourceWorkspace struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SourceWorkspaceSpec   `json:"spec,omitempty"`
	Status SourceWorkspaceStatus `json:"status,omitempty"`
}

// SourceWorkspaceSpec describes the remote repository, branch, and publish
// policy backing a SourceWorkspace.
type SourceWorkspaceSpec struct {
	// RepositoryRef names the code.railgrid.ai Repository in the same
	// workspace. Empty while unattached (repo-less Project before
	// set-repository).
	// +optional
	// +kubebuilder:validation:MaxLength=253
	RepositoryRef string `json:"repositoryRef,omitempty"`

	// ConnectionRef names the code.railgrid.ai Connection used to reach the
	// Repository. Optional; inferred from Repository when omitted.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ConnectionRef string `json:"connectionRef,omitempty"`

	// Branch is the checked-out and published branch. Empty defaults to the
	// Repository's default branch.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	Branch string `json:"branch,omitempty"`

	// PublishMode controls how committed workspace changes reach the remote.
	// "direct" (default) CAS-pushes to Branch; "pullRequest" publishes to a
	// managed branch and opens/updates a PullRequest against BaseBranch.
	// +optional
	// +kubebuilder:validation:Enum=direct;pullRequest
	// +kubebuilder:default=direct
	PublishMode string `json:"publishMode,omitempty"`

	// BaseBranch is the target branch when PublishMode is "pullRequest" (for
	// example when Branch is protected). Defaults to the Repository's default
	// branch or Branch.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	BaseBranch string `json:"baseBranch,omitempty"`
}

// SourceWorkspaceStatus is the observed state and durable ledger of a
// SourceWorkspace.
type SourceWorkspaceStatus struct {
	// Phase is Pending, Unattached, Ready, Conflict, or Error.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Phase string `json:"phase,omitempty"`

	// Conditions are Ready, Synced, and SyncConflict.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// SourceRevision is the monotonic revision counter incremented whenever
	// any file in the SourceWorkspace changes. Starts at 1.
	// +optional
	// +kubebuilder:validation:Minimum=0
	SourceRevision int64 `json:"sourceRevision,omitempty"`

	// SourceMutationID uniquely identifies the mutation owning SourceRevision.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	SourceMutationID string `json:"sourceMutationID,omitempty"`

	// HeadCommitSHA is the local git HEAD commit SHA.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	HeadCommitSHA string `json:"headCommitSHA,omitempty"`

	// UpstreamCommitSHA is the last observed remote branch HEAD commit SHA.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	UpstreamCommitSHA string `json:"upstreamCommitSHA,omitempty"`

	// UncommittedPaths lists working-tree paths differing from HEAD, sorted.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=4096
	// +kubebuilder:validation:items:MaxLength=1024
	UncommittedPaths []string `json:"uncommittedPaths,omitempty"`

	// LastChangedPaths lists repo-relative paths modified by the most recent
	// revision (local edit or upstream fetch/rebase), used by controllers to
	// fan out incremental resyncs to affected Projects.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=4096
	// +kubebuilder:validation:items:MaxLength=1024
	LastChangedPaths []string `json:"lastChangedPaths,omitempty"`

	// ConflictPaths lists repo-relative paths currently in sync conflict with
	// upstream. Non-empty while SyncConflict is True; auto-publish pauses until
	// resolved.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=1024
	// +kubebuilder:validation:items:MaxLength=1024
	ConflictPaths []string `json:"conflictPaths,omitempty"`

	// PendingCommit tracks an in-flight publish/commit operation.
	// +optional
	PendingCommit *ProjectPendingCommit `json:"pendingCommit,omitempty"`

	// PullRequestRef names the code.railgrid.ai PullRequest CR when
	// PublishMode is "pullRequest".
	// +optional
	// +kubebuilder:validation:MaxLength=253
	PullRequestRef string `json:"pullRequestRef,omitempty"`

	// PullRequestURL is the web URL of the active PullRequest when
	// PublishMode is "pullRequest".
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	PullRequestURL string `json:"pullRequestURL,omitempty"`

	// AttachedProjects lists the names of Projects currently referencing this
	// SourceWorkspace, sorted.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=512
	// +kubebuilder:validation:items:MaxLength=253
	AttachedProjects []string `json:"attachedProjects,omitempty"`

	// LastSourceChange is the session and turn that wrote SourceRevision.
	// +optional
	LastSourceChange *ProjectSourceChange `json:"lastSourceChange,omitempty"`

	// SourceDeletions records intentional removals pending commit/sync.
	// +optional
	// +listType=map
	// +listMapKey=path
	// +kubebuilder:validation:MaxItems=4096
	SourceDeletions []ProjectSourceDeletion `json:"sourceDeletions,omitempty"`

	// SourcePathAttributions records the last turn that alone changed each
	// uncommitted path.
	// +optional
	// +listType=map
	// +listMapKey=path
	// +kubebuilder:validation:MaxItems=4096
	SourcePathAttributions []ProjectSourcePathAttribution `json:"sourcePathAttributions,omitempty"`

	// Settlement records cleanup owed by a landed commit.
	// +optional
	Settlement *ProjectCommitSettlement `json:"settlement,omitempty"`

	// LastSyncError records the most recent checkout, fetch, rebase, or push
	// failure. Empty when healthy.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	LastSyncError string `json:"lastSyncError,omitempty"`

	// LastSyncTime is when the last remote sync finished.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// ObservedGeneration is the last spec generation reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// UpdatedAt is when status last recorded a spec or source change.
	// +optional
	UpdatedAt *metav1.Time `json:"updatedAt,omitempty"`
}

// SourceWorkspaceList is a list of SourceWorkspaces.
//
// +kubebuilder:object:root=true
type SourceWorkspaceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []SourceWorkspace `json:"items"`
}

// SourceWorkspaceName returns the deterministic DNS-1123 name for the shared
// SourceWorkspace backing (repositoryRef, branch).
func SourceWorkspaceName(repositoryRef, branch string) string {
	repo := strings.TrimSpace(strings.ToLower(repositoryRef))
	br := strings.TrimSpace(branch)
	if br == "" {
		br = "HEAD"
	}
	sum := sha256.Sum256([]byte(repo + "\x00" + br))
	prefix := sanitizeDNSLabel(repo)
	if len(prefix) > 40 {
		prefix = strings.TrimRight(prefix[:40], "-")
	}
	if prefix == "" {
		prefix = "repo"
	}
	return "sws-" + prefix + "-" + hex.EncodeToString(sum[:6])
}

// UnattachedSourceWorkspaceName returns the deterministic DNS-1123 name for a
// repo-less Project's unattached SourceWorkspace.
func UnattachedSourceWorkspaceName(projectName string) string {
	p := strings.TrimSpace(strings.ToLower(projectName))
	sum := sha256.Sum256([]byte("unattached\x00" + p))
	prefix := sanitizeDNSLabel(p)
	if len(prefix) > 40 {
		prefix = strings.TrimRight(prefix[:40], "-")
	}
	if prefix == "" {
		prefix = "project"
	}
	return "sws-local-" + prefix + "-" + hex.EncodeToString(sum[:5])
}

func sanitizeDNSLabel(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case !lastDash && b.Len() > 0:
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
