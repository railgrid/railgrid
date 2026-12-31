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

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

// DefaultVerbTimeout outlasts the code add-on's own 180s verb timeout so
// long-running verbs (publish-snapshot, stage-snapshot, submit-review,
// upsert-comment) receive the server's envelope rather than timing out early.
const DefaultVerbTimeout = 200 * time.Second

// Client reads code.railgrid.ai resources and invokes code's envelope verbs
// against a single workspace.
type Client struct {
	config  *rest.Config
	dyn     dynamic.Interface
	timeout time.Duration
}

// New builds a Client from a workspace REST configuration.
func New(config *rest.Config) (*Client, error) {
	if config == nil {
		return nil, errors.New("code: no client config")
	}
	dyn, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("code: %w", err)
	}
	return &Client{config: rest.CopyConfig(config), dyn: dyn, timeout: DefaultVerbTimeout}, nil
}

// NewWithDynamic builds a Client reusing dyn for resource reads and config for
// verb calls.
func NewWithDynamic(config *rest.Config, dyn dynamic.Interface) (*Client, error) {
	if config == nil {
		return nil, errors.New("code: no client config")
	}
	if dyn == nil {
		return nil, errors.New("code: no dynamic client")
	}
	return &Client{config: rest.CopyConfig(config), dyn: dyn, timeout: DefaultVerbTimeout}, nil
}

func validateObjectName(kind, name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("code: invalid %s name %q", kind, name)
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == '?' || r == '#' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("code: invalid %s name %q", kind, name)
		}
	}
	return nil
}

func (c *Client) dynamic() (dynamic.Interface, error) {
	if c == nil || c.dyn == nil {
		return nil, errors.New("code: no dynamic client")
	}
	return c.dyn, nil
}

// GetRepository reads one Repository by name.
func (c *Client) GetRepository(ctx context.Context, name string) (*RepositoryInfo, error) {
	if err := validateObjectName("repository", name); err != nil {
		return nil, err
	}
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	obj, err := dyn.Resource(Repositories).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("code: get repository %s: %w", name, err)
	}
	return parseRepository(obj), nil
}

// ListRepositories lists Repositories matching opts.
func (c *Client) ListRepositories(ctx context.Context, opts metav1.ListOptions) ([]RepositoryInfo, error) {
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	list, err := dyn.Resource(Repositories).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("code: list repositories: %w", err)
	}
	items := make([]RepositoryInfo, 0, len(list.Items))
	for i := range list.Items {
		items = append(items, *parseRepository(&list.Items[i]))
	}
	return items, nil
}

// GetConnection reads one Connection by name.
func (c *Client) GetConnection(ctx context.Context, name string) (*ConnectionInfo, error) {
	if err := validateObjectName("connection", name); err != nil {
		return nil, err
	}
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	obj, err := dyn.Resource(Connections).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("code: get connection %s: %w", name, err)
	}
	return parseConnection(obj), nil
}

// ListConnections lists Connections matching opts.
func (c *Client) ListConnections(ctx context.Context, opts metav1.ListOptions) ([]ConnectionInfo, error) {
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	list, err := dyn.Resource(Connections).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("code: list connections: %w", err)
	}
	items := make([]ConnectionInfo, 0, len(list.Items))
	for i := range list.Items {
		items = append(items, *parseConnection(&list.Items[i]))
	}
	return items, nil
}

// GetPullRequest reads one PullRequest by name.
func (c *Client) GetPullRequest(ctx context.Context, name string) (*PullRequestInfo, error) {
	if err := validateObjectName("pull request", name); err != nil {
		return nil, err
	}
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	obj, err := dyn.Resource(PullRequests).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("code: get pull request %s: %w", name, err)
	}
	return parsePullRequest(obj), nil
}

// ListPullRequests lists PullRequests matching opts.
func (c *Client) ListPullRequests(ctx context.Context, opts metav1.ListOptions) ([]PullRequestInfo, error) {
	dyn, err := c.dynamic()
	if err != nil {
		return nil, err
	}
	list, err := dyn.Resource(PullRequests).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("code: list pull requests: %w", err)
	}
	items := make([]PullRequestInfo, 0, len(list.Items))
	for i := range list.Items {
		items = append(items, *parsePullRequest(&list.Items[i]))
	}
	return items, nil
}

// ResolveTarget reads a Repository and its Connection and returns a UID-pinned
// Target suitable for invoking repository verbs.
func (c *Client) ResolveTarget(ctx context.Context, name string) (Target, error) {
	repo, err := c.GetRepository(ctx, name)
	if err != nil {
		return Target{}, err
	}
	if repo.Deleting {
		return Target{}, fmt.Errorf("code: repository %s is being deleted", name)
	}
	if repo.ConnectionRef == "" || repo.RepoName == "" {
		return Target{}, fmt.Errorf("code: repository %s names no connection or upstream repository", name)
	}
	if repo.RepoID == "" {
		return Target{}, fmt.Errorf("code: repository %s is not created upstream yet", name)
	}
	conn, err := c.GetConnection(ctx, repo.ConnectionRef)
	if err != nil {
		return Target{}, err
	}
	if conn.Deleting {
		return Target{}, fmt.Errorf("code: connection %s is being deleted", repo.ConnectionRef)
	}
	owner := repo.Owner
	if owner == "" {
		owner = conn.Owner
	}
	branch := repo.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	return Target{
		Name:          repo.Name,
		UID:           repo.UID,
		ConnectionUID: conn.UID,
		Slug:          owner + "/" + repo.RepoName,
		DefaultBranch: branch,
	}, nil
}

func (t Target) input(extra map[string]any) map[string]any {
	in := map[string]any{
		"repository":    t.Slug,
		"repositoryUID": t.UID,
		"connectionUID": t.ConnectionUID,
	}
	for k, v := range extra {
		in[k] = v
	}
	return in
}

// MintCloneToken invokes repositories/{name}/mint-clone-token and returns a
// short-lived clone credential for the repository.
func (c *Client) MintCloneToken(ctx context.Context, target Target) (*CloneToken, error) {
	var out CloneToken
	if err := c.call(ctx, Repositories, target.Name, VerbMintCloneToken, target.input(nil), &out); err != nil {
		return nil, err
	}
	if out.RemoteURL == "" {
		return nil, errors.New("mint-clone-token: answered no remoteURL")
	}
	return &out, nil
}

// BranchHead invokes repositories/{name}/branch-head and returns the branch's
// commit SHA, or "" when the branch does not exist.
func (c *Client) BranchHead(ctx context.Context, target Target, branch string) (string, error) {
	var out struct {
		Head string `json:"head"`
	}
	if err := c.call(ctx, Repositories, target.Name, VerbBranchHead, target.input(map[string]any{"branch": branch}), &out); err != nil {
		return "", err
	}
	return out.Head, nil
}

// GetRemotePullRequest invokes repositories/{name}/pull-request to read one
// pull request directly from the upstream host by number.
func (c *Client) GetRemotePullRequest(ctx context.Context, target Target, number int) (*PullRequest, error) {
	var out *PullRequest
	if err := c.call(ctx, Repositories, target.Name, VerbPullRequest, target.input(map[string]any{"number": number}), &out); err != nil {
		return nil, err
	}
	if out == nil || out.Number <= 0 {
		return nil, errors.New("pull-request: answered no pull request")
	}
	return out, nil
}

// FindPullRequest invokes repositories/{name}/find-pull-request and returns
// nil when no matching pull request exists.
func (c *Client) FindPullRequest(ctx context.Context, target Target, in PullRequestInput) (*PullRequest, error) {
	var out *PullRequest
	wire := map[string]any{
		"head":   in.Head,
		"base":   in.Base,
		"commit": in.Commit,
	}
	if err := c.call(ctx, Repositories, target.Name, VerbFindPullRequest, target.input(wire), &out); err != nil {
		return nil, err
	}
	if out != nil && out.Number <= 0 {
		return nil, nil
	}
	return out, nil
}

// CreatePullRequest invokes repositories/{name}/create-pull-request.
func (c *Client) CreatePullRequest(ctx context.Context, target Target, in PullRequestInput) (*PullRequest, error) {
	var out *PullRequest
	wire := map[string]any{
		"head":   in.Head,
		"base":   in.Base,
		"commit": in.Commit,
	}
	if in.Title != "" {
		wire["title"] = in.Title
	}
	if in.Body != "" {
		wire["body"] = in.Body
	}
	if in.Draft {
		wire["draft"] = true
	}
	if err := c.call(ctx, Repositories, target.Name, VerbCreatePullRequest, target.input(wire), &out); err != nil {
		return nil, err
	}
	if out == nil || out.Number <= 0 {
		return nil, errors.New("create-pull-request: answered no pull request")
	}
	return out, nil
}

// StageSnapshot invokes repositories/{name}/stage-snapshot and returns the
// staged bundle reference.
func (c *Client) StageSnapshot(ctx context.Context, target Target, snapshot Snapshot) (string, error) {
	var out struct {
		BundleRef string `json:"bundleRef"`
	}
	if err := c.call(ctx, Repositories, target.Name, VerbStageSnapshot, target.input(map[string]any{"snapshot": snapshot}), &out); err != nil {
		return "", err
	}
	if out.BundleRef == "" {
		return "", errors.New("stage-snapshot: answered no bundleRef")
	}
	return out.BundleRef, nil
}

// PublishSnapshot invokes repositories/{name}/publish-snapshot using the
// client's extended verb timeout (200s by default). An empty expectedHead
// requires the target branch not to exist.
func (c *Client) PublishSnapshot(ctx context.Context, target Target, bundleRef, branch, expectedHead string) (*SnapshotResult, error) {
	extra := map[string]any{
		"bundleRef": bundleRef,
		"branch":    branch,
	}
	if expectedHead != "" {
		extra["expectedHead"] = expectedHead
	}
	var out SnapshotResult
	if err := c.call(ctx, Repositories, target.Name, VerbPublishSnapshot, target.input(extra), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SubmitReview invokes pullrequests/{name}/submit-review.
func (c *Client) SubmitReview(ctx context.Context, prName string, in ReviewInput) (*ReviewResult, error) {
	var out ReviewResult
	if err := c.call(ctx, PullRequests, prName, VerbSubmitReview, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpsertComment invokes pullrequests/{name}/upsert-comment.
func (c *Client) UpsertComment(ctx context.Context, prName string, in CommentInput) (*Comment, error) {
	var out Comment
	if err := c.call(ctx, PullRequests, prName, VerbUpsertComment, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MarkPullRequestReady invokes pullrequests/{name}/ready.
func (c *Client) MarkPullRequestReady(ctx context.Context, prName string, in ReadyInput) (*ReadyResult, error) {
	var out ReadyResult
	if err := c.call(ctx, PullRequests, prName, VerbReady, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// call POSTs {"input": input} to gvr/{name}/{verb} via
// verbcall.CallWithOptions with the client's configured timeout (200s by
// default) and decodes the envelope's result into out. Non-envelope 401/403
// responses are mapped to *verbcall.Error{Code: "forbidden"}. Neither request
// nor response body is ever included in an error string.
func (c *Client) call(ctx context.Context, gvr schema.GroupVersionResource, name, verb string, input, out any) error {
	if c == nil || c.config == nil {
		return fmt.Errorf("%s: no client config", verb)
	}
	timeout := c.timeout
	if timeout <= 0 {
		timeout = DefaultVerbTimeout
	}
	err := verbcall.CallWithOptions(ctx, c.config, gvr, name, verb, input, out,
		verbcall.WithTimeout(timeout),
		verbcall.WithMaxResponseBytes(verbcall.MaxResponseBytes),
	)
	if err == nil {
		return nil
	}
	// Preserve non-envelope and kcp JSON Status 401/403 -> structured forbidden error mapping.
	var httpErr *verbcall.HTTPStatusError
	if errors.As(err, &httpErr) && (httpErr.Status == http.StatusUnauthorized || httpErr.Status == http.StatusForbidden) {
		return &verbcall.Error{
			Verb:    verb,
			Status:  httpErr.Status,
			Code:    "forbidden",
			Message: fmt.Sprintf("request refused on %s/%s", gvr.Resource, name),
		}
	}
	return err
}

func parseRepository(obj *unstructured.Unstructured) *RepositoryInfo {
	info := &RepositoryInfo{
		Name:     obj.GetName(),
		UID:      string(obj.GetUID()),
		Deleting: obj.GetDeletionTimestamp() != nil,
	}
	info.ConnectionRef, _, _ = unstructured.NestedString(obj.Object, "spec", "connectionRef")
	info.RepoName, _, _ = unstructured.NestedString(obj.Object, "spec", "name")
	info.Owner, _, _ = unstructured.NestedString(obj.Object, "spec", "owner")
	info.Visibility, _, _ = unstructured.NestedString(obj.Object, "spec", "visibility")
	info.Description, _, _ = unstructured.NestedString(obj.Object, "spec", "description")
	info.DefaultBranch, _, _ = unstructured.NestedString(obj.Object, "spec", "defaultBranch")
	info.AutoInit, _, _ = unstructured.NestedBool(obj.Object, "spec", "autoInit")
	info.DeletionPolicy, _, _ = unstructured.NestedString(obj.Object, "spec", "deletionPolicy")
	info.ObservedGeneration, _, _ = unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	info.RepoID, _, _ = unstructured.NestedString(obj.Object, "status", "repoID")
	info.HTMLURL, _, _ = unstructured.NestedString(obj.Object, "status", "htmlURL")
	info.CloneURL, _, _ = unstructured.NestedString(obj.Object, "status", "cloneURL")
	info.SSHURL, _, _ = unstructured.NestedString(obj.Object, "status", "sshURL")
	if status, reason, msg, ok := findCondition(obj, "Ready"); ok {
		info.Ready = status == "True"
		info.Reason = reason
		info.Message = msg
	}
	return info
}

func parseConnection(obj *unstructured.Unstructured) *ConnectionInfo {
	info := &ConnectionInfo{
		Name:     obj.GetName(),
		UID:      string(obj.GetUID()),
		Deleting: obj.GetDeletionTimestamp() != nil,
	}
	info.Provider, _, _ = unstructured.NestedString(obj.Object, "spec", "provider")
	info.Type, _, _ = unstructured.NestedString(obj.Object, "spec", "type")
	info.Owner, _, _ = unstructured.NestedString(obj.Object, "spec", "owner")
	info.BaseURL, _, _ = unstructured.NestedString(obj.Object, "spec", "baseURL")
	info.SecretName, _, _ = unstructured.NestedString(obj.Object, "spec", "secretRef", "name")
	info.SecretNamespace, _, _ = unstructured.NestedString(obj.Object, "spec", "secretRef", "namespace")
	info.ObservedGeneration, _, _ = unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	info.Login, _, _ = unstructured.NestedString(obj.Object, "status", "login")
	info.Scopes, _, _ = unstructured.NestedStringSlice(obj.Object, "status", "scopes")
	if raw, ok, _ := unstructured.NestedString(obj.Object, "status", "credentialExpiresAt"); ok {
		info.CredentialExpiresAt = parseTimePtr(raw)
	}
	if status, reason, msg, ok := findCondition(obj, "Validated"); ok {
		info.Validated = status == "True"
		info.Ready = info.Validated
		info.Reason = reason
		info.Message = msg
	}
	if status, reason, msg, ok := findCondition(obj, "Ready"); ok {
		info.Ready = status == "True"
		info.Reason = reason
		info.Message = msg
	}
	return info
}

func parsePullRequest(obj *unstructured.Unstructured) *PullRequestInfo {
	info := &PullRequestInfo{
		Name:     obj.GetName(),
		UID:      string(obj.GetUID()),
		Deleting: obj.GetDeletionTimestamp() != nil,
	}
	info.RepositoryRef, _, _ = unstructured.NestedString(obj.Object, "spec", "repositoryRef")
	info.Branch, _, _ = unstructured.NestedString(obj.Object, "spec", "branch")
	info.Base, _, _ = unstructured.NestedString(obj.Object, "spec", "base")
	info.Title, _, _ = unstructured.NestedString(obj.Object, "spec", "title")
	info.Body, _, _ = unstructured.NestedString(obj.Object, "spec", "body")
	info.ObservedGeneration, _, _ = unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	info.Phase, _, _ = unstructured.NestedString(obj.Object, "status", "phase")
	if n, ok, _ := unstructured.NestedInt64(obj.Object, "status", "number"); ok {
		info.Number = int(n)
	}
	observed := info.Number > 0 || info.Phase == "Open" || info.Phase == "Merged" || info.Phase == "Closed"
	if observed {
		info.Draft, _, _ = unstructured.NestedBool(obj.Object, "status", "draft")
	} else {
		info.Draft, _, _ = unstructured.NestedBool(obj.Object, "spec", "draft")
	}
	info.URL, _, _ = unstructured.NestedString(obj.Object, "status", "url")
	info.Head, _, _ = unstructured.NestedString(obj.Object, "status", "head")
	info.State, _, _ = unstructured.NestedString(obj.Object, "status", "state")
	info.Merged, _, _ = unstructured.NestedBool(obj.Object, "status", "merged")
	info.MergeCommit, _, _ = unstructured.NestedString(obj.Object, "status", "mergeCommit")
	if raw, ok, _ := unstructured.NestedString(obj.Object, "status", "mergedAt"); ok {
		info.MergedAt = parseTimePtr(raw)
	}
	info.Merger, _, _ = unstructured.NestedString(obj.Object, "status", "merger")
	info.MergerType, _, _ = unstructured.NestedString(obj.Object, "status", "mergerType")
	info.BaseHead, _, _ = unstructured.NestedString(obj.Object, "status", "baseHead")
	if baseCurrent, ok, _ := unstructured.NestedBool(obj.Object, "status", "baseCurrent"); ok {
		v := baseCurrent
		info.BaseCurrent = &v
	}
	info.BaseCurrentError, _, _ = unstructured.NestedString(obj.Object, "status", "baseCurrentError")
	info.MergeableState, _, _ = unstructured.NestedString(obj.Object, "status", "mergeableState")
	if status, _, _, ok := findCondition(obj, "HeadApplied"); ok {
		info.HeadApplied = status == "True"
	}
	if status, reason, msg, ok := findCondition(obj, "Ready"); ok {
		info.Ready = status == "True"
		info.Reason = reason
		info.Message = msg
	}
	return info
}

func findCondition(obj *unstructured.Unstructured, condType string) (status, reason, message string, found bool) {
	conditions, ok, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if !ok {
		return "", "", "", false
	}
	for _, raw := range conditions {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := m["type"].(string); t == condType {
			status, _ = m["status"].(string)
			reason, _ = m["reason"].(string)
			message, _ = m["message"].(string)
			return status, reason, message, true
		}
	}
	return "", "", "", false
}

func parseTimePtr(raw string) *time.Time {
	if raw == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil
		}
	}
	return &t
}
