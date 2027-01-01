// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package backend

import (
	"context"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

// AvailableRepository is a repository on the git host that a Connection's
// credential reaches: one that can be imported, whether or not a Repository
// stands for it already.
type AvailableRepository struct {
	Owner       string `json:"owner"`
	Name        string `json:"name"`
	Private     bool   `json:"private"`
	Archived    bool   `json:"archived,omitempty"`
	Fork        bool   `json:"fork,omitempty"`
	Description string `json:"description,omitempty"`
}

// AvailableRepositoryList is one page of a listing, shaped like a Kubernetes
// list, as PullRequestList is.
type AvailableRepositoryList struct {
	Metadata AvailableRepositoryListMeta `json:"metadata"`
	Items    []AvailableRepository       `json:"items"`
}

type AvailableRepositoryListMeta struct {
	Continue string `json:"continue,omitempty"`
}

// RepositoryLister lists what a Connection reaches on its host. after is the
// metadata.continue of the page before, empty for the first.
type RepositoryLister interface {
	ListRepositories(ctx context.Context, conn *api.Connection, cred Credential, after string) (*AvailableRepositoryList, error)
}
