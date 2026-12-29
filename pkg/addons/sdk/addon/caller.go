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

package addon

import (
	"context"
	"errors"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/sdk/directory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Canonical caller identity extra attribute keys, re-exported from
// pkg/addons/sdk/virtualworkspace for convenience.
const (
	ExtraEmail         = virtualworkspace.ExtraEmail
	ExtraUserID        = virtualworkspace.ExtraUserID
	ExtraDisplayName   = virtualworkspace.ExtraDisplayName
	ExtraWorkspaceRole = virtualworkspace.ExtraWorkspaceRole
)

// CallerIdentity is the structured identity of the authenticated caller,
// derived solely from verified user.Info fields and extras.
type CallerIdentity = virtualworkspace.CallerIdentity

// CallerIdentity returns the structured identity of who made this call.
//
// Email is read from ExtraEmail and falls back to extracting <email> from a
// verified kcp OIDC username ("railgrid:<email>"). UserID, DisplayName, and
// WorkspaceRole are populated from verified canonical extras when present and
// may be empty on kcp-forwarded OIDC calls (where kcp forwards X-Remote-User
// without custom X-Remote-Extra-railgrid.ai/* headers) or for ServiceAccounts.
// Add-ons that require guaranteed UserID, DisplayName, or workspace Role
// should use call.ResolveCaller(ctx) or call.Directory().
func (c Call) CallerIdentity() CallerIdentity {
	return virtualworkspace.CallerIdentityFrom(c.Caller)
}

// CallerEmail returns the caller's verified email address, or "". When
// ExtraEmail is absent on a human OIDC caller, it falls back to extracting
// <email> from the verified "railgrid:<email>" username.
func (c Call) CallerEmail() string {
	return c.CallerIdentity().Email
}

// CallerUserID returns the caller's platform User CR name from ExtraUserID, or
// "". This may be empty on kcp-forwarded OIDC calls that do not carry custom
// railgrid.ai/* extras; use call.ResolveCaller(ctx) when a guaranteed UserID
// is required.
func (c Call) CallerUserID() string {
	return c.CallerIdentity().UserID
}

// CallerDisplayName returns the caller's display name from ExtraDisplayName,
// or "". This may be empty on kcp-forwarded OIDC calls that do not carry
// custom railgrid.ai/* extras; use call.ResolveCaller(ctx) when a guaranteed
// DisplayName is required.
func (c Call) CallerDisplayName() string {
	return c.CallerIdentity().DisplayName
}

// CallerWorkspaceRole returns the caller's effective role in the addressed
// workspace ("admin" or "member") from ExtraWorkspaceRole, or "". This may be
// empty on kcp-forwarded OIDC calls that do not carry custom railgrid.ai/*
// extras; use call.ResolveCaller(ctx) when a guaranteed workspace Role is
// required.
func (c Call) CallerWorkspaceRole() string {
	return c.CallerIdentity().WorkspaceRole
}

// Directory returns a read-only workspace member directory client scoped to
// the call's workspace, authenticated as this bound add-on. When served via
// Addon.Serve it reuses the server-scoped cached directory client without
// allocating an http.Client per call.
func (c Call) Directory() (*directory.Client, error) {
	if c.directoryCache != nil {
		return c.directoryCache.ForCluster(c.Cluster)
	}
	if c.baseConfig != nil {
		return directory.New(c.baseConfig, c.Cluster)
	}
	if c.Config != nil && !strings.Contains(c.Config.Host, "/services/apiexport/") {
		return directory.New(c.Config, c.Cluster)
	}
	return nil, errors.New("directory: add-on base front-door config is not configured")
}

// ResolveCaller returns a verified CallerIdentity for this call, transparently
// enriching missing UserID, DisplayName, or WorkspaceRole fields from the
// cached workspace directory when absent (such as kcp-forwarded OIDC calls).
// ServiceAccounts and callers with complete canonical extras return
// immediately with zero directory lookups. If the directory is unavailable, the
// base CallerIdentity() is returned alongside the error so handlers can log and
// degrade gracefully.
func (c Call) ResolveCaller(ctx context.Context) (CallerIdentity, error) {
	id := c.CallerIdentity()
	if c.Caller == nil || id.Username == "" || id.IsServiceAccount {
		return id, nil
	}
	if id.UserID != "" && id.DisplayName != "" && id.WorkspaceRole != "" {
		return id, nil
	}
	dir, err := c.Directory()
	if err != nil {
		return id, err
	}
	return dir.ResolveCaller(ctx, c.Caller)
}
