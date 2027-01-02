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

// Package code is what an add-on built on the SDK needs to use the code
// add-on: its API names, GVRs, granular addon.Use helpers, and a typed Client
// for reading Repositories, Connections, and PullRequests and calling code's
// envelope verbs. It imports nothing from pkg/addons/code.
//
// Because addon.Addon rejects duplicate Use entries for the same API group,
// callers that need multiple capabilities from code should combine their
// Resources into a single addon.Use targeting Group.
package code

import (
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
)

const (
	// Addon is the code add-on's name.
	Addon = "code"
	// Group and Version are its API coordinates.
	Group   = "code.railgrid.ai"
	Version = "v1alpha1"
)

// Repository verb names matching pkg/addons/code/assets/kcp/apiexport.yaml.
const (
	VerbBranchList        = "branch-list"
	VerbBranchHead        = "branch-head"
	VerbFindPullRequest   = "find-pull-request"
	VerbPullRequest       = "pull-request"
	VerbCreatePullRequest = "create-pull-request"
	VerbFeedback          = "feedback"
	VerbCommentList       = "comment-list"
	VerbPrepareSnapshot   = "prepare-snapshot"
	VerbPublishSnapshot   = "publish-snapshot"
	VerbCommit            = "commit"
	VerbStageCommitBundle = "stage-commit-bundle"
	VerbStageSnapshot     = "stage-snapshot"
	VerbCheckout          = "checkout"
	VerbMintCloneToken    = "mint-clone-token"
)

// Connection verb names matching pkg/addons/code/assets/kcp/apiexport.yaml.
const (
	VerbMintRegistryToken = "mint-registry-token"
)

// PullRequest verb names matching pkg/addons/code/assets/kcp/apiexport.yaml.
const (
	VerbSubmitReview  = "submit-review"
	VerbUpsertComment = "upsert-comment"
	VerbReady         = "ready"
)

// The code add-on's kinds.
var (
	Repositories = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "repositories"}
	Connections  = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "connections"}
	PullRequests = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "pullrequests"}
)

// UseRepositoriesRead claims read access to Repositories and Connections.
func UseRepositoriesRead() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Repositories.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: Connections.Resource, Verbs: []string{"get", "list", "watch"}},
		},
	}
}

// UseCloneTokens claims what mint-clone-token requires: get on Repositories
// and Connections (to pin their UIDs) and create on repositories/mint-clone-token.
func UseCloneTokens() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Repositories.Resource, Verbs: []string{"get"}},
			{Resource: Connections.Resource, Verbs: []string{"get"}},
			{Resource: Repositories.Resource + "/" + VerbMintCloneToken, Verbs: []string{"create"}},
		},
	}
}

// UsePullRequests claims reading Repositories, Connections, and PullRequests
// plus invoking branch-head, pull-request, find-pull-request, and
// create-pull-request on Repositories.
func UsePullRequests() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Repositories.Resource, Verbs: []string{"get"}},
			{Resource: Connections.Resource, Verbs: []string{"get"}},
			{Resource: PullRequests.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: Repositories.Resource + "/" + VerbBranchHead, Verbs: []string{"create"}},
			{Resource: Repositories.Resource + "/" + VerbPullRequest, Verbs: []string{"create"}},
			{Resource: Repositories.Resource + "/" + VerbFindPullRequest, Verbs: []string{"create"}},
			{Resource: Repositories.Resource + "/" + VerbCreatePullRequest, Verbs: []string{"create"}},
		},
	}
}

// UseReviews claims reading PullRequests and invoking submit-review,
// upsert-comment, and ready on PullRequests.
func UseReviews() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: PullRequests.Resource, Verbs: []string{"get", "list", "watch"}},
			{Resource: PullRequests.Resource + "/" + VerbSubmitReview, Verbs: []string{"create"}},
			{Resource: PullRequests.Resource + "/" + VerbUpsertComment, Verbs: []string{"create"}},
			{Resource: PullRequests.Resource + "/" + VerbReady, Verbs: []string{"create"}},
		},
	}
}

// UseSnapshotPublish claims reading Repositories and Connections (to pin their
// UIDs) plus invoking branch-head, stage-snapshot, and publish-snapshot.
func UseSnapshotPublish() addon.Use {
	return addon.Use{
		Addon: Addon,
		Group: Group,
		Resources: []addon.UsedResource{
			{Resource: Repositories.Resource, Verbs: []string{"get"}},
			{Resource: Connections.Resource, Verbs: []string{"get"}},
			{Resource: Repositories.Resource + "/" + VerbBranchHead, Verbs: []string{"create"}},
			{Resource: Repositories.Resource + "/" + VerbStageSnapshot, Verbs: []string{"create"}},
			{Resource: Repositories.Resource + "/" + VerbPublishSnapshot, Verbs: []string{"create"}},
		},
	}
}
