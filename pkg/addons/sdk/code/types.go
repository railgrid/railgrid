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

package code

import "time"

// Target identifies a Repository and its Connection as code's repository verbs
// expect them: pinned by UID and owner/name slug.
type Target struct {
	Name          string
	UID           string
	ConnectionUID string
	// Slug is owner/name upstream.
	Slug string
	// DefaultBranch is the Repository's default branch, "main" when unset.
	DefaultBranch string
}

// RepositoryInfo is a typed view of a code.railgrid.ai Repository resource.
type RepositoryInfo struct {
	Name               string
	UID                string
	ConnectionRef      string
	Owner              string
	RepoName           string
	Visibility         string
	Description        string
	DefaultBranch      string
	AutoInit           bool
	DeletionPolicy     string
	RepoID             string
	HTMLURL            string
	CloneURL           string
	SSHURL             string
	ObservedGeneration int64
	Deleting           bool
	Ready              bool
	Reason             string
	Message            string
}

// ConnectionInfo is a typed view of a code.railgrid.ai Connection resource.
// Ready mirrors the Ready condition when present, or the Validated condition
// otherwise.
type ConnectionInfo struct {
	Name                string
	UID                 string
	Provider            string
	Type                string
	Owner               string
	BaseURL             string
	SecretName          string
	SecretNamespace     string
	Login               string
	Scopes              []string
	CredentialExpiresAt *time.Time
	ObservedGeneration  int64
	Deleting            bool
	Validated           bool
	Ready               bool
	Reason              string
	Message             string
}

// PullRequestInfo is a typed view of a code.railgrid.ai PullRequest resource.
type PullRequestInfo struct {
	Name               string
	UID                string
	RepositoryRef      string
	Branch             string
	Base               string
	Title              string
	Body               string
	Draft              bool
	Phase              string
	Number             int
	URL                string
	Head               string
	State              string
	Merged             bool
	MergeCommit        string
	MergedAt           *time.Time
	Merger             string
	MergerType         string
	BaseHead           string
	BaseCurrent        *bool
	BaseCurrentError   string
	MergeableState     string
	ObservedGeneration int64
	Deleting           bool
	Ready              bool
	HeadApplied        bool
	Reason             string
	Message            string
}

// CloneToken is what repositories/{name}/mint-clone-token returns.
type CloneToken struct {
	RemoteURL string `json:"remoteURL"`
	Username  string `json:"username"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	Scoped    bool   `json:"scoped"`
}

// Attachment carries screenshot bytes in a staged snapshot.
type Attachment struct {
	Path      string `json:"path"`
	MediaType string `json:"mediaType"`
	Data      []byte `json:"data"`
}

// Snapshot is an immutable Git result sent to repositories/{name}/stage-snapshot.
type Snapshot struct {
	Attachments []Attachment `json:"attachments,omitempty"`
	BaseCommit  string       `json:"baseCommit"`
	Commit      string       `json:"commit"`
	Tree        string       `json:"tree"`
	Bundle      []byte       `json:"bundle"`
	Message     string       `json:"message,omitempty"`
}

// SnapshotResult is what repositories/{name}/publish-snapshot returns.
type SnapshotResult struct {
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
}

// PullRequestInput identifies a pull request to find or create.
type PullRequestInput struct {
	Head   string `json:"head"`
	Base   string `json:"base"`
	Commit string `json:"commit"`
	Title  string `json:"title,omitempty"`
	Body   string `json:"body,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
}

// PullRequest is the remote pull request returned by pull-request,
// find-pull-request, create-pull-request, and ready.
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
}

// DiffAnchor identifies a line in a pull request diff.
type DiffAnchor struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side,omitempty"`
}

// ReviewNote is one inline comment within a pull request review.
type ReviewNote struct {
	DiffAnchor
	Body string `json:"body"`
}

// ReviewInput is the payload for pullrequests/{name}/submit-review.
type ReviewInput struct {
	Number         int          `json:"number,omitempty"`
	ExpectedHead   string       `json:"expectedHead"`
	IdempotencyKey string       `json:"idempotencyKey"`
	Body           string       `json:"body,omitempty"`
	Comments       []ReviewNote `json:"comments,omitempty"`
}

// Review is a submitted review as returned by code.
type Review struct {
	ID               int64     `json:"id"`
	Login            string    `json:"login"`
	ActorType        string    `json:"actorType"`
	Commit           string    `json:"commit"`
	State            string    `json:"state"`
	Body             string    `json:"body"`
	SubmittedAt      time.Time `json:"submittedAt"`
	AuthorPermission string    `json:"authorPermission,omitempty"`
	InlineComments   *int32    `json:"inlineComments,omitempty"`
}

// ReviewResult is what pullrequests/{name}/submit-review returns.
type ReviewResult struct {
	Review     Review       `json:"review"`
	Unanchored []ReviewNote `json:"unanchored,omitempty"`
}

// CommentInput is the payload for pullrequests/{name}/upsert-comment.
type CommentInput struct {
	Number     int    `json:"number,omitempty"`
	CommentKey string `json:"commentKey"`
	Body       string `json:"body"`
}

// Comment is what pullrequests/{name}/upsert-comment returns.
type Comment struct {
	ID         int64     `json:"id"`
	URL        string    `json:"url"`
	Body       string    `json:"body"`
	Author     string    `json:"author"`
	AuthorType string    `json:"authorType"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// ReadyInput is the payload for pullrequests/{name}/ready.
type ReadyInput struct {
	Number       int    `json:"number,omitempty"`
	ExpectedHead string `json:"expectedHead"`
}

// ReadyResult is what pullrequests/{name}/ready returns.
type ReadyResult struct {
	PullRequest  *PullRequest `json:"pullRequest"`
	ExpectedHead string       `json:"expectedHead"`
	HeadMatched  bool         `json:"headMatched"`
	Ready        bool         `json:"ready"`
}
