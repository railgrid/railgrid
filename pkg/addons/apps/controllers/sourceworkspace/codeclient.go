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

package sourceworkspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// RepositoriesGVR addresses code.railgrid.ai Repositories for action verbs.
var RepositoriesGVR = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositories"}

const (
	actionMintCloneToken    = "mint-clone-token"
	actionBranchHead        = "branch-head"
	actionStageSnapshot     = "stage-snapshot"
	actionPublishSnapshot   = "publish-snapshot"
	actionFindPullRequest   = "find-pull-request"
	actionCreatePullRequest = "create-pull-request"

	actionTimeout        = 180 * time.Second
	maxResponseBytes     = 1 << 20
	maxCachedHTTPClients = 64
)

// ErrPushRejected indicates upstream rejected a CAS push (remote advanced).
var ErrPushRejected = errors.New("code snapshot push rejected")

// ErrPushForbidden indicates the connection credential lacks push permissions.
var ErrPushForbidden = errors.New("code snapshot push forbidden")

// RepoIdentity identifies a pinned code Repository and its Connection.
type RepoIdentity struct {
	Cluster       string
	RepositoryRef string
	RepositoryUID string
	ConnectionUID string
	Slug          string // owner/name
}

// SnapshotPayload is a verified git bundle ready for stage-snapshot /
// publish-snapshot.
type SnapshotPayload struct {
	BaseCommit string
	Commit     string
	Tree       string
	Message    string
	Bundle     []byte
}

// PullRequestInfo holds the identifiers returned by find/create-pull-request.
type PullRequestInfo struct {
	Number int64  `json:"number"`
	URL    string `json:"url"`
	Head   string `json:"head"`
	Base   string `json:"base"`
	State  string `json:"state"`
}

// CodeClient abstracts the code add-on verbs used by the SourceWorkspace
// controller so unit tests can inject fakes cleanly.
type CodeClient interface {
	MintCloneToken(ctx context.Context, id RepoIdentity) (appsworkspace.CloneCredentials, error)
	BranchHead(ctx context.Context, id RepoIdentity, branch string) (string, error)
	StageSnapshot(ctx context.Context, id RepoIdentity, snap SnapshotPayload) (string, error)
	PublishSnapshot(ctx context.Context, id RepoIdentity, bundleRef, branch, expectedHead string) error
	FindOrCreatePullRequest(ctx context.Context, id RepoIdentity, headBranch, baseBranch, commitSHA, title, body string) (PullRequestInfo, error)
}

// ConfigsProvider hands out a workspace's rest.Config acting as the add-on.
type ConfigsProvider func(ctx context.Context, cluster string) (*rest.Config, error)

// HTTPCodeClient invokes code add-on action subresources over kcp.
type HTTPCodeClient struct {
	Configs ConfigsProvider

	mu      sync.Mutex
	clients map[string]cachedHTTPClient
}

type cachedHTTPClient struct {
	client *http.Client
	auth   string
}

func (c *HTTPCodeClient) httpClientFor(cluster, host string, cfg *rest.Config) (*http.Client, error) {
	key := cluster + "\x00" + host
	auth := cfg.BearerToken + "\x00" + cfg.Username + "\x00" + cfg.Password
	c.mu.Lock()
	if c.clients == nil {
		c.clients = map[string]cachedHTTPClient{}
	}
	if entry, ok := c.clients[key]; ok && entry.auth == auth {
		c.mu.Unlock()
		return entry.client, nil
	}
	c.mu.Unlock()

	cl, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if entry, ok := c.clients[key]; ok && entry.auth == auth {
		c.mu.Unlock()
		return entry.client, nil
	}
	if len(c.clients) >= maxCachedHTTPClients {
		// Bound memory by evicting the oldest/arbitrary entry when full.
		for k := range c.clients {
			delete(c.clients, k)
			break
		}
	}
	c.clients[key] = cachedHTTPClient{client: cl, auth: auth}
	c.mu.Unlock()
	return cl, nil
}

var _ CodeClient = (*HTTPCodeClient)(nil)

func (c *HTTPCodeClient) MintCloneToken(ctx context.Context, id RepoIdentity) (appsworkspace.CloneCredentials, error) {
	body := map[string]any{"input": map[string]any{
		"repository":    id.Slug,
		"repositoryUID": id.RepositoryUID,
		"connectionUID": id.ConnectionUID,
	}}
	var out struct {
		RemoteURL string `json:"remoteURL"`
		Username  string `json:"username"`
		Token     string `json:"token"`
		ExpiresAt string `json:"expiresAt"`
		Scoped    bool   `json:"scoped"`
	}
	if err := c.invoke(ctx, id, actionMintCloneToken, body, &out); err != nil {
		return appsworkspace.CloneCredentials{}, err
	}
	creds := appsworkspace.CloneCredentials{
		RemoteURL: out.RemoteURL,
		Username:  out.Username,
		Token:     out.Token,
		Scoped:    out.Scoped,
	}
	if out.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339, out.ExpiresAt); err == nil {
			creds.ExpiresAt = t.UTC()
		}
	}
	return creds, nil
}

func (c *HTTPCodeClient) BranchHead(ctx context.Context, id RepoIdentity, branch string) (string, error) {
	body := map[string]any{"input": map[string]any{
		"repository":    id.Slug,
		"repositoryUID": id.RepositoryUID,
		"connectionUID": id.ConnectionUID,
		"branch":        branch,
	}}
	var out struct {
		Head string `json:"head"`
	}
	if err := c.invoke(ctx, id, actionBranchHead, body, &out); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.Head), nil
}

func (c *HTTPCodeClient) StageSnapshot(ctx context.Context, id RepoIdentity, snap SnapshotPayload) (string, error) {
	body := map[string]any{"input": map[string]any{
		"repository":    id.Slug,
		"repositoryUID": id.RepositoryUID,
		"connectionUID": id.ConnectionUID,
		"snapshot": map[string]any{
			"baseCommit": snap.BaseCommit,
			"commit":     snap.Commit,
			"tree":       snap.Tree,
			"message":    snap.Message,
			"bundle":     base64.StdEncoding.EncodeToString(snap.Bundle),
		},
	}}
	var out struct {
		BundleRef string `json:"bundleRef"`
	}
	if err := c.invoke(ctx, id, actionStageSnapshot, body, &out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.BundleRef) == "" {
		return "", errors.New("stage-snapshot returned empty bundleRef")
	}
	return strings.TrimSpace(out.BundleRef), nil
}

func (c *HTTPCodeClient) PublishSnapshot(ctx context.Context, id RepoIdentity, bundleRef, branch, expectedHead string) error {
	body := map[string]any{"input": map[string]any{
		"repository":    id.Slug,
		"repositoryUID": id.RepositoryUID,
		"connectionUID": id.ConnectionUID,
		"bundleRef":     bundleRef,
		"branch":        branch,
		"expectedHead":  expectedHead,
	}}
	var out map[string]any
	return c.invoke(ctx, id, actionPublishSnapshot, body, &out)
}

func (c *HTTPCodeClient) FindOrCreatePullRequest(ctx context.Context, id RepoIdentity, headBranch, baseBranch, commitSHA, title, prBody string) (PullRequestInfo, error) {
	findInput := map[string]any{"input": map[string]any{
		"repository":    id.Slug,
		"repositoryUID": id.RepositoryUID,
		"connectionUID": id.ConnectionUID,
		"head":          headBranch,
		"base":          baseBranch,
		"commit":        commitSHA,
	}}
	var found PullRequestInfo
	if err := c.invoke(ctx, id, actionFindPullRequest, findInput, &found); err == nil && found.Number > 0 {
		return found, nil
	}
	createInput := map[string]any{"input": map[string]any{
		"repository":    id.Slug,
		"repositoryUID": id.RepositoryUID,
		"connectionUID": id.ConnectionUID,
		"head":          headBranch,
		"base":          baseBranch,
		"commit":        commitSHA,
		"title":         title,
		"body":          prBody,
	}}
	var created PullRequestInfo
	if err := c.invoke(ctx, id, actionCreatePullRequest, createInput, &created); err != nil {
		return PullRequestInfo{}, err
	}
	return created, nil
}

func (c *HTTPCodeClient) invoke(ctx context.Context, id RepoIdentity, action string, body any, out any) error {
	if c == nil || c.Configs == nil {
		return errors.New("code client configs provider is not configured")
	}
	cfg, err := c.Configs(ctx, id.Cluster)
	if err != nil {
		return fmt.Errorf("resolve config for %s: %w", action, err)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	endpoint := strings.TrimSuffix(cfg.Host, "/") + "/apis/" + RepositoriesGVR.Group + "/" + RepositoriesGVR.Version + "/" +
		RepositoriesGVR.Resource + "/" + url.PathEscape(id.RepositoryRef) + "/" + action
	httpClient, err := c.httpClientFor(id.Cluster, cfg.Host, cfg)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return fmt.Errorf("%s: HTTP %d malformed response", action, resp.StatusCode)
	}
	if env.Error != nil && env.Error.Code != "" {
		switch env.Error.Code {
		case "push_rejected":
			return fmt.Errorf("%w: %s", ErrPushRejected, env.Error.Message)
		case "push_forbidden":
			return fmt.Errorf("%w: %s", ErrPushForbidden, env.Error.Message)
		default:
			return fmt.Errorf("%s: %s: %s", action, env.Error.Code, env.Error.Message)
		}
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", action, resp.StatusCode)
	}
	if len(env.Result) > 0 && out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return fmt.Errorf("%s: decode result: %w", action, err)
		}
	}
	return nil
}

// repoIdentityFrom extracts RepoIdentity from Repository and Connection CRs.
func repoIdentityFrom(cluster string, repo, conn *unstructured.Unstructured) RepoIdentity {
	owner, _, _ := unstructured.NestedString(repo.Object, "spec", "owner")
	if strings.TrimSpace(owner) == "" && conn != nil {
		owner, _, _ = unstructured.NestedString(conn.Object, "spec", "owner")
	}
	name, _, _ := unstructured.NestedString(repo.Object, "spec", "name")
	slug := strings.TrimSpace(owner) + "/" + strings.TrimSpace(name)
	connUID := ""
	if conn != nil {
		connUID = string(conn.GetUID())
	}
	return RepoIdentity{
		Cluster:       cluster,
		RepositoryRef: repo.GetName(),
		RepositoryUID: string(repo.GetUID()),
		ConnectionUID: connUID,
		Slug:          slug,
	}
}
