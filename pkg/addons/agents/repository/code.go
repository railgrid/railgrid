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

package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

// The code add-on, as an Agent's ServiceAccount reaches it: reads of the
// Repository and its Connection, and the verbs on the Repository a
// repository run takes. Every call is made with the Agent's token on the
// workspace, so kcp decides each one on what people granted the agent
// (README, Repository runs), and code's own gate asks again.

var (
	// RepositoriesGVR and ConnectionsGVR are the code add-on's kinds.
	RepositoriesGVR = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositories"}
	ConnectionsGVR  = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "connections"}
)

// The verbs on a Repository a repository run calls.
const (
	VerbMintCloneToken    = "mint-clone-token"
	VerbStageSnapshot     = "stage-snapshot"
	VerbBranchHead        = "branch-head"
	VerbPublishSnapshot   = "publish-snapshot"
	VerbFindPullRequest   = "find-pull-request"
	VerbCreatePullRequest = "create-pull-request"
)

// Verbs is every verb on repositories a repository run's Agent calls.
var Verbs = []string{VerbMintCloneToken, VerbStageSnapshot, VerbBranchHead, VerbPublishSnapshot, VerbFindPullRequest, VerbCreatePullRequest}

// verbTimeout outlasts the code add-on's own bound on a verb (180s): a
// publish fetches and pushes.
const verbTimeout = 200 * time.Second

// Target is a code Repository as the verbs on it are addressed: the object
// and the upstream repository it stands for, pinned by UID.
type Target struct {
	Name          string
	UID           string
	ConnectionUID string
	// Slug is owner/name upstream.
	Slug string
	// DefaultBranch is the Repository's, "main" when it says none.
	DefaultBranch string
}

// CloneToken is what mint-clone-token answers.
type CloneToken struct {
	RemoteURL string `json:"remoteURL"`
	Username  string `json:"username"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	Scoped    bool   `json:"scoped"`
}

// Snapshot is a verified runner result, as stage-snapshot takes it.
type Snapshot struct {
	BaseCommit string `json:"baseCommit"`
	Commit     string `json:"commit"`
	Tree       string `json:"tree"`
	Bundle     []byte `json:"bundle"`
	Message    string `json:"message,omitempty"`
}

// PullRequest is what find-pull-request and create-pull-request answer, as
// far as a run keeps it.
type PullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Head   string `json:"head"`
	Base   string `json:"base"`
	Commit string `json:"commit"`
}

// PullRequestInput is a pull request to find or open.
type PullRequestInput struct {
	Head   string
	Base   string
	Commit string
	Title  string
	Body   string
	Draft  bool
}

// Code is the code add-on, as a run's Agent calls it. cfg addresses the
// workspace with the Agent's token.
type Code interface {
	Resolve(ctx context.Context, cfg *rest.Config, name string) (Target, error)
	MintCloneToken(ctx context.Context, cfg *rest.Config, t Target) (CloneToken, error)
	StageSnapshot(ctx context.Context, cfg *rest.Config, t Target, s Snapshot) (string, error)
	// BranchHead is "" for a branch that is not there.
	BranchHead(ctx context.Context, cfg *rest.Config, t Target, branch string) (string, error)
	PublishSnapshot(ctx context.Context, cfg *rest.Config, t Target, ref string, s Snapshot, branch, expected string) error
	// FindPullRequest is nil when there is none.
	FindPullRequest(ctx context.Context, cfg *rest.Config, t Target, in PullRequestInput) (*PullRequest, error)
	CreatePullRequest(ctx context.Context, cfg *rest.Config, t Target, in PullRequestInput) (PullRequest, error)
}

// CodeVerbs is Code over kcp.
type CodeVerbs struct{}

var _ Code = CodeVerbs{}

// Resolve reads the Repository and its Connection.
func (CodeVerbs) Resolve(ctx context.Context, cfg *rest.Config, name string) (Target, error) {
	dc, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return Target{}, err
	}
	repo, err := dc.Resource(RepositoriesGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return Target{}, fmt.Errorf("reading Repository %s as the agent: %w", name, err)
	}
	if repo.GetDeletionTimestamp() != nil {
		return Target{}, fmt.Errorf("repository %s is being deleted", name)
	}
	connRef, _, _ := unstructured.NestedString(repo.Object, "spec", "connectionRef")
	upstream, _, _ := unstructured.NestedString(repo.Object, "spec", "name")
	owner, _, _ := unstructured.NestedString(repo.Object, "spec", "owner")
	branch, _, _ := unstructured.NestedString(repo.Object, "spec", "defaultBranch")
	repoID, _, _ := unstructured.NestedString(repo.Object, "status", "repoID")
	if connRef == "" || upstream == "" {
		return Target{}, fmt.Errorf("repository %s names no connection or upstream repository", name)
	}
	if repoID == "" {
		return Target{}, fmt.Errorf("repository %s is not created upstream yet", name)
	}
	conn, err := dc.Resource(ConnectionsGVR).Get(ctx, connRef, metav1.GetOptions{})
	if err != nil {
		return Target{}, fmt.Errorf("reading Connection %s of Repository %s as the agent: %w", connRef, name, err)
	}
	if owner == "" {
		owner, _, _ = unstructured.NestedString(conn.Object, "spec", "owner")
	}
	if branch == "" {
		branch = "main"
	}
	return Target{Name: name, UID: string(repo.GetUID()), ConnectionUID: string(conn.GetUID()), Slug: owner + "/" + upstream, DefaultBranch: branch}, nil
}

func (t Target) input(extra map[string]any) map[string]any {
	in := map[string]any{"repository": t.Slug, "repositoryUID": t.UID, "connectionUID": t.ConnectionUID}
	for k, v := range extra {
		in[k] = v
	}
	return in
}

func (CodeVerbs) MintCloneToken(ctx context.Context, cfg *rest.Config, t Target) (CloneToken, error) {
	var out CloneToken
	if err := call(ctx, cfg, t.Name, VerbMintCloneToken, t.input(nil), &out); err != nil {
		return CloneToken{}, err
	}
	if out.RemoteURL == "" {
		return CloneToken{}, errors.New("mint-clone-token answered no remote")
	}
	return out, nil
}

func (CodeVerbs) StageSnapshot(ctx context.Context, cfg *rest.Config, t Target, s Snapshot) (string, error) {
	var out struct {
		BundleRef string `json:"bundleRef"`
	}
	if err := call(ctx, cfg, t.Name, VerbStageSnapshot, t.input(map[string]any{"snapshot": s}), &out); err != nil {
		return "", err
	}
	if out.BundleRef == "" {
		return "", errors.New("stage-snapshot answered no reference")
	}
	return out.BundleRef, nil
}

func (CodeVerbs) BranchHead(ctx context.Context, cfg *rest.Config, t Target, branch string) (string, error) {
	var out struct {
		Head string `json:"head"`
	}
	if err := call(ctx, cfg, t.Name, VerbBranchHead, t.input(map[string]any{"branch": branch}), &out); err != nil {
		return "", err
	}
	return out.Head, nil
}

func (CodeVerbs) PublishSnapshot(ctx context.Context, cfg *rest.Config, t Target, ref string, _ Snapshot, branch, expected string) error {
	extra := map[string]any{"bundleRef": ref, "branch": branch}
	if expected != "" {
		extra["expectedHead"] = expected
	}
	return call(ctx, cfg, t.Name, VerbPublishSnapshot, t.input(extra), nil)
}

func (in PullRequestInput) wire() map[string]any {
	out := map[string]any{"head": in.Head, "base": in.Base, "commit": in.Commit}
	if in.Title != "" {
		out["title"] = in.Title
	}
	if in.Body != "" {
		out["body"] = in.Body
	}
	if in.Draft {
		out["draft"] = true
	}
	return out
}

func (CodeVerbs) FindPullRequest(ctx context.Context, cfg *rest.Config, t Target, in PullRequestInput) (*PullRequest, error) {
	var out *PullRequest
	find := in
	find.Title, find.Body, find.Draft = "", "", false
	if err := call(ctx, cfg, t.Name, VerbFindPullRequest, t.input(find.wire()), &out); err != nil {
		return nil, err
	}
	if out != nil && out.Number <= 0 {
		return nil, nil
	}
	return out, nil
}

func (CodeVerbs) CreatePullRequest(ctx context.Context, cfg *rest.Config, t Target, in PullRequestInput) (PullRequest, error) {
	var out PullRequest
	if err := call(ctx, cfg, t.Name, VerbCreatePullRequest, t.input(in.wire()), &out); err != nil {
		return PullRequest{}, err
	}
	if out.Number <= 0 {
		return PullRequest{}, errors.New("create-pull-request answered no pull request")
	}
	return out, nil
}

// maxAnswer bounds an answer: every verb here answers a few identifiers.
const maxAnswer = 1 << 20

// call POSTs {"input": input} to verb on the Repository and decodes the
// envelope's result into out (nil discards it). Neither body goes into an
// error: a credential may be in either.
func call(ctx context.Context, cfg *rest.Config, name, verb string, input, out any) error {
	body, err := json.Marshal(map[string]any{"input": input})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, verbTimeout)
	defer cancel()
	resp, err := verbcall.Do(ctx, cfg, RepositoriesGVR, name, verb, verbcall.Request{
		Method: http.MethodPost, Body: bytes.NewReader(body), ContentType: "application/json",
		Header: http.Header{"Accept": {"application/json"}},
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	if len(payload) > maxAnswer {
		return fmt.Errorf("%s: the answer exceeds %d bytes", verb, maxAnswer)
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *verbcall.Error `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			return &verbcall.Error{Verb: verb, Status: resp.StatusCode, Code: "forbidden", Message: "kcp refused the agent's ServiceAccount " + verb + " on Repository " + name}
		}
		return fmt.Errorf("%s: HTTP %d with an answer that is not an envelope", verb, resp.StatusCode)
	}
	if envelope.Error != nil && envelope.Error.Code != "" {
		envelope.Error.Verb, envelope.Error.Status = verb, resp.StatusCode
		return envelope.Error
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", verb, resp.StatusCode)
	}
	if out == nil || len(envelope.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(envelope.Result, out); err != nil {
		return fmt.Errorf("%s: the result is not what was expected", verb)
	}
	return nil
}

// Permanent reports a refusal of the code add-on that asking again will
// not change: the request itself, or what it names, is wrong. Anything
// else (unreachable, unavailable, an outcome it could not confirm) is
// asked again.
func Permanent(err error) bool {
	var e *verbcall.Error
	if !errors.As(err, &e) {
		return false
	}
	if e.Retryable {
		return false
	}
	switch e.Code {
	case "invalid_action_input", "invalid_snapshot", "snapshot_unavailable", "identity_conflict", "unsupported_provider", "unsupported_action", "push_forbidden", "push_rejected":
		return true
	}
	return false
}
