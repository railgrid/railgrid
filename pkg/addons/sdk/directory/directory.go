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

// Package directory provides a strictly read-only client for the Railgrid
// tenancy workspace member directory.
//
// An authenticated workspace member, a workspace-scoped ServiceAccount with
// workspace access, or an add-on bound in the target workspace can use Client
// to list and look up members of that single workspace (UserID, Email,
// DisplayName, Role, RBACIdentity). No write operations exist, and no tokens,
// secrets, or identity-provider credentials are ever returned.
//
// Add-on handlers should construct a client with call.Directory() or
// directory.New(addonBaseConfig, call.Cluster) using the add-on's own
// workspace-bound credential (virtual workspaces refuse Impersonate-* headers;
// to gate directory reads on the end-caller's workspace permissions, check
// call.Allowed first). Workspace members and workspace ServiceAccounts pass
// their own *rest.Config.
package directory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	// TenancyPathPrefix is where the tenancy virtual workspace is mounted on
	// kcp's address.
	TenancyPathPrefix = "/services/tenancy"
	// APIGroup and APIVersion are the tenancy API coordinates.
	APIGroup   = "tenants.railgrid.ai"
	APIVersion = "v1alpha1"
	// DirectorySubresource is the read-only workspaces subresource serving the
	// member directory.
	DirectorySubresource = "directory"

	// DefaultTimeout bounds one directory lookup when the caller's context has
	// no shorter deadline.
	DefaultTimeout = 15 * time.Second
	// MaxResponseBytes caps the directory response body read.
	MaxResponseBytes = 1 << 20
)

var (
	// ErrNotFound reports that no matching member (or workspace) was found.
	ErrNotFound = errors.New("workspace directory member not found")
	// ErrForbidden reports that the caller is not authorized to read the
	// addressed workspace's directory.
	ErrForbidden = errors.New("not authorized to read workspace directory")
	// ErrUnauthorized reports that the caller is not authenticated.
	ErrUnauthorized = errors.New("unauthenticated workspace directory request")
)

// Member is one read-only member entry in a workspace directory.
type Member struct {
	UserID       string `json:"userId"`
	Email        string `json:"email,omitempty"`
	DisplayName  string `json:"displayName,omitempty"`
	Role         string `json:"role"`
	RBACIdentity string `json:"rbacIdentity,omitempty"`
}

// WorkspaceDirectory is the read-only directory response for one workspace.
type WorkspaceDirectory struct {
	Workspace    string   `json:"workspace,omitempty"`
	Organization string   `json:"organization,omitempty"`
	Cluster      string   `json:"cluster,omitempty"`
	Members      []Member `json:"members"`
}

// Client reads the member directory of a single Railgrid workspace.
// It exposes only read operations (List, Directory, Get, Lookup*, Index*,
// ResolveCaller).
type Client struct {
	httpClient *http.Client
	endpoint   string
	cache      *Cache
	cluster    string
}

// New returns a read-only workspace directory Client scoped to the kcp logical
// cluster ID cluster. When cluster is empty, New attempts to extract the
// logical cluster ID from config.Host's /clusters/<cluster> path segment.
func New(config *rest.Config, cluster string) (*Client, error) {
	if config == nil {
		return nil, errors.New("directory: rest config is required")
	}
	baseURL, inferredCluster, err := parseHost(config.Host)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	cluster = strings.TrimSpace(cluster)
	if cluster == "" {
		cluster = inferredCluster
	}
	if !virtualworkspace.IsClusterID(cluster) {
		return nil, fmt.Errorf("directory: %q is not a kcp logical-cluster ID", cluster)
	}
	httpClient, err := rest.HTTPClientFor(rest.CopyConfig(config))
	if err != nil {
		return nil, fmt.Errorf("directory: building HTTP client: %w", err)
	}
	endpoint := baseURL + TenancyPathPrefix + "/apis/" + APIGroup + "/" + APIVersion + "/workspaces/" + cluster + "/" + DirectorySubresource
	return &Client{httpClient: httpClient, endpoint: endpoint}, nil
}

// NewForWorkspace returns a read-only workspace directory Client addressed by
// organization UUID and workspace UUID.
func NewForWorkspace(config *rest.Config, org, workspace string) (*Client, error) {
	if config == nil {
		return nil, errors.New("directory: rest config is required")
	}
	baseURL, _, err := parseHost(config.Host)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	if !validScopeSegment(org) {
		return nil, fmt.Errorf("directory: invalid organization scope %q", org)
	}
	if !validScopeSegment(workspace) {
		return nil, fmt.Errorf("directory: invalid workspace scope %q", workspace)
	}
	httpClient, err := rest.HTTPClientFor(rest.CopyConfig(config))
	if err != nil {
		return nil, fmt.Errorf("directory: building HTTP client: %w", err)
	}
	endpoint := baseURL + TenancyPathPrefix + "/clusters/" + org + "/apis/" + APIGroup + "/" + APIVersion + "/workspaces/" + workspace + "/" + DirectorySubresource
	return &Client{httpClient: httpClient, endpoint: endpoint}, nil
}

// Endpoint returns the resolved read-only directory URL this client queries.
func (c *Client) Endpoint() string {
	return c.endpoint
}

// Directory fetches the full read-only WorkspaceDirectory for the scoped
// workspace. When constructed through a Cache, it returns a cloned cached
// snapshot (revalidating with If-None-Match on TTL expiry).
func (c *Client) Directory(ctx context.Context) (*WorkspaceDirectory, error) {
	if c.cache != nil {
		return c.cache.get(ctx, c.cluster, c.endpoint)
	}
	return c.fetch(ctx, nil)
}

// List returns all effective members of the scoped workspace, sorted by UserID.
func (c *Client) List(ctx context.Context) ([]Member, error) {
	dir, err := c.Directory(ctx)
	if err != nil {
		return nil, err
	}
	return dir.Members, nil
}

// IndexByRBACIdentity returns a map of lowercased RBACIdentity -> Member for
// O(1) batch enrichment of lists (such as comments or activity feeds) using a
// single cached directory fetch. Members without an RBACIdentity are omitted.
func (c *Client) IndexByRBACIdentity(ctx context.Context) (map[string]Member, error) {
	members, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	index := make(map[string]Member, len(members))
	for _, m := range members {
		if key := strings.ToLower(strings.TrimSpace(m.RBACIdentity)); key != "" {
			index[key] = m
		}
	}
	return index, nil
}

// IndexByUserID returns a map of UserID -> Member for O(1) batch enrichment
// using a single cached directory fetch. Members without a UserID are omitted.
func (c *Client) IndexByUserID(ctx context.Context) (map[string]Member, error) {
	members, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	index := make(map[string]Member, len(members))
	for _, m := range members {
		if key := strings.TrimSpace(m.UserID); key != "" {
			index[key] = m
		}
	}
	return index, nil
}

// ResolveCaller returns a verified CallerIdentity for caller, enriching
// missing UserID, Email, DisplayName, or WorkspaceRole fields from the
// workspace directory when needed (such as kcp-forwarded OIDC calls that strip
// custom railgrid.ai/* extras). ServiceAccounts and callers that already carry
// full extras return immediately with zero directory lookups. Even when a
// directory error occurs, the base CallerIdentityFrom(caller) is returned so
// callers can log and degrade gracefully.
func (c *Client) ResolveCaller(ctx context.Context, caller user.Info) (virtualworkspace.CallerIdentity, error) {
	id := virtualworkspace.CallerIdentityFrom(caller)
	if caller == nil || id.Username == "" || id.IsServiceAccount {
		return id, nil
	}
	if id.UserID != "" && id.DisplayName != "" && id.WorkspaceRole != "" {
		return id, nil
	}
	member, err := c.LookupByRBACIdentity(ctx, id.Username)
	if errors.Is(err, ErrNotFound) && id.Email != "" {
		member, err = c.LookupByEmail(ctx, id.Email)
	}
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return id, nil
		}
		return id, err
	}
	if id.UserID == "" {
		id.UserID = member.UserID
	}
	if id.Email == "" {
		id.Email = member.Email
	}
	if id.DisplayName == "" {
		id.DisplayName = member.DisplayName
	}
	if id.WorkspaceRole == "" {
		id.WorkspaceRole = member.Role
	}
	return id, nil
}

// Get looks up one workspace member by platform UserID. Returns ErrNotFound if
// that user is not a member of the scoped workspace.
func (c *Client) Get(ctx context.Context, userID string) (*Member, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, fmt.Errorf("%w: userID is required", ErrNotFound)
	}
	var (
		members []Member
		err     error
	)
	if c.cache != nil {
		members, err = c.List(ctx)
	} else {
		var dir *WorkspaceDirectory
		dir, err = c.fetch(ctx, url.Values{"userId": {userID}})
		if dir != nil {
			members = dir.Members
		}
	}
	if err != nil {
		return nil, err
	}
	for i := range members {
		if members[i].UserID == userID {
			m := members[i]
			return &m, nil
		}
	}
	return nil, ErrNotFound
}

// LookupByEmail looks up one workspace member by email address
// (case-insensitive). Returns ErrNotFound if no member in the scoped workspace
// has that email.
func (c *Client) LookupByEmail(ctx context.Context, email string) (*Member, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return nil, fmt.Errorf("%w: email is required", ErrNotFound)
	}
	var (
		members []Member
		err     error
	)
	if c.cache != nil {
		members, err = c.List(ctx)
	} else {
		var dir *WorkspaceDirectory
		dir, err = c.fetch(ctx, url.Values{"email": {email}})
		if dir != nil {
			members = dir.Members
		}
	}
	if err != nil {
		return nil, err
	}
	for i := range members {
		if strings.EqualFold(members[i].Email, email) {
			m := members[i]
			return &m, nil
		}
	}
	return nil, ErrNotFound
}

// LookupByRBACIdentity looks up one workspace member by kcp RBAC identity
// (case-insensitive, e.g. "railgrid:alice@example.com"). Returns ErrNotFound
// if no member in the scoped workspace has that identity.
func (c *Client) LookupByRBACIdentity(ctx context.Context, rbacIdentity string) (*Member, error) {
	rbacIdentity = strings.TrimSpace(rbacIdentity)
	if rbacIdentity == "" {
		return nil, fmt.Errorf("%w: rbacIdentity is required", ErrNotFound)
	}
	var (
		members []Member
		err     error
	)
	if c.cache != nil {
		members, err = c.List(ctx)
	} else {
		var dir *WorkspaceDirectory
		dir, err = c.fetch(ctx, url.Values{"rbacIdentity": {rbacIdentity}})
		if dir != nil {
			members = dir.Members
		}
	}
	if err != nil {
		return nil, err
	}
	for i := range members {
		if strings.EqualFold(members[i].RBACIdentity, rbacIdentity) {
			m := members[i]
			return &m, nil
		}
	}
	return nil, ErrNotFound
}

// Lookup finds a member of the scoped workspace matching identifier by exact
// UserID, case-insensitive Email, or case-insensitive RBACIdentity. Returns
// ErrNotFound when no member matches.
func (c *Client) Lookup(ctx context.Context, identifier string) (*Member, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return nil, fmt.Errorf("%w: identifier is required", ErrNotFound)
	}
	members, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range members {
		m := members[i]
		if m.UserID == identifier ||
			(m.Email != "" && strings.EqualFold(m.Email, identifier)) ||
			(m.RBACIdentity != "" && strings.EqualFold(m.RBACIdentity, identifier)) {
			return &m, nil
		}
	}
	return nil, ErrNotFound
}

func (c *Client) fetch(ctx context.Context, query url.Values) (*WorkspaceDirectory, error) {
	reqCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	target := c.endpoint
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("directory: creating request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	payload, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("directory: reading response: %w", err)
	}
	if len(payload) > MaxResponseBytes {
		return nil, fmt.Errorf("directory: response exceeds %d bytes", MaxResponseBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, mapStatusError(resp.StatusCode, payload)
	}
	var out WorkspaceDirectory
	if err := json.Unmarshal(payload, &out); err != nil {
		return nil, fmt.Errorf("directory: decoding response: %w", err)
	}
	if out.Members == nil {
		out.Members = []Member{}
	}
	return &out, nil
}

func mapStatusError(code int, payload []byte) error {
	var status metav1.Status
	msg := ""
	if err := json.Unmarshal(payload, &status); err == nil && status.Message != "" {
		msg = status.Message
	}
	switch code {
	case http.StatusUnauthorized:
		if msg != "" {
			return fmt.Errorf("%w: %s", ErrUnauthorized, msg)
		}
		return ErrUnauthorized
	case http.StatusForbidden:
		if msg != "" {
			return fmt.Errorf("%w: %s", ErrForbidden, msg)
		}
		return ErrForbidden
	case http.StatusNotFound:
		if msg != "" {
			return fmt.Errorf("%w: %s", ErrNotFound, msg)
		}
		return ErrNotFound
	default:
		if msg != "" {
			return fmt.Errorf("directory: HTTP %d: %s", code, msg)
		}
		return fmt.Errorf("directory: HTTP %d", code)
	}
}

// parseHost extracts the kcp origin URL (stripping any /services/... or
// /clusters/... suffix) and, when present, any logical cluster ID from a
// /clusters/<cluster> segment.
func parseHost(raw string) (baseURL, inferredCluster string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", fmt.Errorf("invalid kcp host %q", raw)
	}
	path := u.Path
	if idx := strings.Index(path, "/clusters/"); idx >= 0 {
		rest := path[idx+len("/clusters/"):]
		seg, _, _ := strings.Cut(rest, "/")
		if virtualworkspace.IsClusterID(seg) {
			inferredCluster = seg
		}
	}
	cutAt := len(path)
	if idx := strings.Index(path, "/services/"); idx >= 0 && idx < cutAt {
		cutAt = idx
	}
	if idx := strings.Index(path, "/clusters/"); idx >= 0 && idx < cutAt {
		cutAt = idx
	}
	u.Path = strings.TrimRight(path[:cutAt], "/")
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), inferredCluster, nil
}

func validScopeSegment(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 253 {
		return false
	}
	if strings.ContainsAny(s, "/:?# \t\r\n") {
		return false
	}
	return url.PathEscape(s) == s
}
