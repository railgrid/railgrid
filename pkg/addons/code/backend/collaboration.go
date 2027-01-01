// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package backend

import (
	"context"
	"errors"
	"strings"
	"time"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

// Collaboration is the optional host capability behind repository actions.
// It exposes observations and explicit mutations, never engineering policy.
type Collaboration interface {
	BranchHead(context.Context, *api.Connection, Credential, *api.Repository, string) (string, error)
	FindPullRequest(context.Context, *api.Connection, Credential, *api.Repository, PullRequestInput) (*PullRequest, error)
	ReadPullRequest(context.Context, *api.Connection, Credential, *api.Repository, int) (*PullRequest, error)
	CreatePullRequest(context.Context, *api.Connection, Credential, *api.Repository, PullRequestInput) (*PullRequest, error)
	UpdatePullRequest(context.Context, *api.Connection, Credential, *api.Repository, int, PullRequestInput) (*PullRequest, error)
	PullRequestFeedback(context.Context, *api.Connection, Credential, *api.Repository, int, string) (*Feedback, error)
	ListComments(context.Context, *api.Connection, Credential, *api.Repository, int, int) (*CommentPage, error)
}

// CommandReader is the optional host capability behind pull request
// commands: reading a comment back by its identifier and a person's current
// repository permission, so nothing a webhook claims is taken on trust.
type CommandReader interface {
	IssueComment(context.Context, *api.Connection, Credential, *api.Repository, int64) (*IssueComment, error)
	RepositoryPermission(context.Context, *api.Connection, Credential, *api.Repository, string) (string, error)
}

// ErrCommentNotFound means the host has no comment under that identifier in
// the repository.
var ErrCommentNotFound = errors.New("comment not found")

// IssueComment is a conversation comment as the host reports it, with the
// issue or pull request it belongs to.
type IssueComment struct {
	ID          int64     `json:"id"`
	IssueNumber int       `json:"issueNumber"`
	URL         string    `json:"url"`
	Body        string    `json:"body"`
	Author      string    `json:"author"`
	AuthorType  string    `json:"authorType"`
	CreatedAt   time.Time `json:"createdAt"`
}

type PullRequestInput struct {
	Head   string `json:"head"`
	Base   string `json:"base"`
	Commit string `json:"commit"`
	Title  string `json:"title,omitempty"`
	Body   string `json:"body,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
}

type PullRequest struct {
	Number           int        `json:"number"`
	NodeID           string     `json:"nodeID,omitempty"`
	URL              string     `json:"url"`
	Repository       string     `json:"repository"`
	HeadRepository   string     `json:"headRepository"`
	Head             string     `json:"head"`
	Base             string     `json:"base"`
	Commit           string     `json:"commit"`
	State            string     `json:"state"`
	Merged           bool       `json:"merged"`
	MergeCommit      string     `json:"mergeCommit,omitempty"`
	MergedAt         *time.Time `json:"mergedAt,omitempty"`
	Merger           string     `json:"merger,omitempty"`
	MergerType       string     `json:"mergerType,omitempty"`
	Draft            bool       `json:"draft,omitempty"`
	BaseHead         string     `json:"baseHead,omitempty"`
	BaseCurrent      *bool      `json:"baseCurrent,omitempty"`
	BaseCurrentError string     `json:"baseCurrentError,omitempty"`
	MergeableState   string     `json:"mergeableState,omitempty"`
	// Title and the author are what the forge shows; both are the author's
	// words and nothing Code vouches for.
	Title      string `json:"title,omitempty"`
	Author     string `json:"author,omitempty"`
	AuthorType string `json:"authorType,omitempty"`
}

type Check struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	AppID      int64  `json:"appID"`
	Head       string `json:"head"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	DetailsURL string `json:"detailsURL"`
	Output     string `json:"output"`
}
type Review struct {
	ID          int64     `json:"id"`
	Login       string    `json:"login"`
	ActorType   string    `json:"actorType"`
	Commit      string    `json:"commit"`
	State       string    `json:"state"`
	Body        string    `json:"body"`
	SubmittedAt time.Time `json:"submittedAt"`
	// AuthorPermission is the reviewer's current permission on the
	// repository — admin, write, read or none — read only for a person's
	// CHANGES_REQUESTED review; empty when it was not read.
	AuthorPermission string `json:"authorPermission,omitempty"`
	// InlineComments is the number of inline diff comments submitted with
	// this review against the current head commit.
	InlineComments *int32 `json:"inlineComments,omitempty"`
}
type Feedback struct {
	Checks  []Check  `json:"checks"`
	Reviews []Review `json:"reviews"`
}
type Comment struct {
	ID         int64     `json:"id"`
	URL        string    `json:"url"`
	Body       string    `json:"body"`
	Author     string    `json:"author"`
	AuthorType string    `json:"authorType"`
	UpdatedAt  time.Time `json:"updatedAt"`
}
type CommentPage struct {
	Comments []Comment `json:"comments"`
	NextPage int       `json:"nextPage"`
}

// BranchLister lists a bounded page using the registered repository identity.
type BranchLister interface {
	ListBranches(context.Context, *api.Connection, Credential, *api.Repository, int) (*BranchPage, error)
}

// PullRequestBaseObserver optionally reads the current base branch tip and
// compares it with the PR head. It is separate from ordinary PR reads because
// ancestry checks are extra forge calls.
type PullRequestBaseObserver interface {
	ObservePullRequestBase(context.Context, *api.Connection, Credential, *api.Repository, *PullRequest) (string, *bool, string, error)
}

// PullRequestLister lists the open pull requests of the registered
// repository, a bounded page at a time, newest first. Pull requests from
// forks are among them: HeadRepository says where each one's branch is.
type PullRequestLister interface {
	ListPullRequests(context.Context, *api.Connection, Credential, *api.Repository, PullRequestListInput) (*PullRequestList, error)
}

// PullRequestListInput narrows a listing: Base, when set, to the pull
// requests into that branch.
// Continue is the metadata.continue of the page before, empty for the first.
type PullRequestListInput struct {
	Base     string
	Continue string
}

// PullRequestList is one page of a listing, shaped like a Kubernetes list:
// the entries under items, and under metadata.continue what to send back
// for the next page, empty at the end. The token is opaque to a caller.
type PullRequestList struct {
	Metadata PullRequestListMeta `json:"metadata"`
	Items    []PullRequest       `json:"items"`
}

type PullRequestListMeta struct {
	Continue string `json:"continue,omitempty"`
}

// HeadIn reports whether the pull request the forge returned has its head
// branch where the caller's record says: in headRepository (owner/name) when
// the record names one, in the pull request's own repository otherwise. A
// record that names no head repository never matches a fork, so nothing
// that may push takes a fork's branch for its own.
func HeadIn(observed *PullRequest, headRepository string) bool {
	if observed == nil || observed.HeadRepository == "" {
		return false
	}
	if headRepository == "" {
		headRepository = observed.Repository
	}
	return strings.EqualFold(observed.HeadRepository, headRepository)
}

type BranchPage struct {
	Branches []string `json:"branches"`
	NextPage int      `json:"nextPage"`
}
