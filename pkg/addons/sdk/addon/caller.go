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
// should query call.Directory() (for example LookupByRBACIdentity or
// LookupByEmail).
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
// railgrid.ai/* extras; use call.Directory() when a guaranteed UserID is
// required.
func (c Call) CallerUserID() string {
	return c.CallerIdentity().UserID
}

// CallerDisplayName returns the caller's display name from ExtraDisplayName,
// or "". This may be empty on kcp-forwarded OIDC calls that do not carry
// custom railgrid.ai/* extras; use call.Directory() when a guaranteed
// DisplayName is required.
func (c Call) CallerDisplayName() string {
	return c.CallerIdentity().DisplayName
}

// CallerWorkspaceRole returns the caller's effective role in the addressed
// workspace ("admin" or "member") from ExtraWorkspaceRole, or "". This may be
// empty on kcp-forwarded OIDC calls that do not carry custom railgrid.ai/*
// extras; use call.Directory() when a guaranteed workspace Role is required.
func (c Call) CallerWorkspaceRole() string {
	return c.CallerIdentity().WorkspaceRole
}

// Directory returns a read-only workspace member directory client scoped to
// the call's workspace, authenticated as this bound add-on. Use it to list
// workspace members or resolve guaranteed UserID, Email, DisplayName, and
// Role fields (for example via LookupByRBACIdentity(ctx, call.Caller.GetName())).
func (c Call) Directory() (*directory.Client, error) {
	cfg := c.baseConfig
	if cfg == nil {
		cfg = c.Config
	}
	return directory.New(cfg, c.Cluster)
}
