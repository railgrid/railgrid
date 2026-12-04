// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package tenant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

// ErrWorkspaceMembershipRequired is returned when the current roster does not
// give the authenticated caller access to the selected workspace.
var ErrWorkspaceMembershipRequired = errors.New("caller is not a current workspace member")

// ErrMembershipIndexUIDRequired prevents a missing or unpersisted index from
// producing an access generation that could be mistaken for a durable one.
var ErrMembershipIndexUIDRequired = errors.New("UserMembershipIndex UID is required")

// ResolveWorkspaceContext checks current membership for a previously
// authenticated identity. The caller must establish the identity independently;
// a request header is not an identity. It shares the middleware's live-entry and
// implicit org-admin rules, including rejection of soft-deleted memberships.
func ResolveWorkspaceContext(ctx context.Context, lookup MembershipLookup, user, org, workspace string) (TenantContext, error) {
	if lookup == nil || user == "" || org == "" || workspace == "" {
		return TenantContext{}, fmt.Errorf("an authenticated caller and concrete workspace are required")
	}
	index, err := lookup.GetUserMembershipIndex(ctx, user)
	if err != nil {
		return TenantContext{}, err
	}
	role, ok := matchEntryOrOrgAdmin(index, org, workspace)
	if !ok {
		return TenantContext{}, ErrWorkspaceMembershipRequired
	}
	orgRole, _ := matchEntry(index, org, "")
	return TenantContext{User: user, OrgUUID: org, WorkspaceUUID: workspace, Role: role, OrgRole: orgRole}, nil
}

// ResolveWorkspaceMembershipGeneration resolves the current membership row
// for account and returns its access generation. A workspace membership takes
// precedence over the implicit org-admin membership, matching the role lookup
// used by ResolveWorkspaceContext.
func ResolveWorkspaceMembershipGeneration(ctx context.Context, memberships MembershipLookup, account, org, workspace string) (string, error) {
	if memberships == nil || account == "" || org == "" || workspace == "" {
		return "", fmt.Errorf("an authenticated account and concrete workspace are required")
	}
	index, err := memberships.GetUserMembershipIndex(ctx, account)
	if apierrors.IsNotFound(err) {
		return "", ErrWorkspaceMembershipRequired
	}
	if err != nil {
		return "", err
	}
	return WorkspaceMembershipGeneration(index, org, workspace)
}

// WorkspaceMembershipGeneration computes the generation from one exact UMI
// snapshot. Direct workspace rows win over implicit org-admin rows. Older
// rows without AccessGeneration use a stable fallback bound to the UMI UID
// and the selected row's scope, so recreating the index or re-adding a row
// through an upgraded writer changes the generation.
func WorkspaceMembershipGeneration(index *tenancyv1alpha1.UserMembershipIndex, org, workspace string) (string, error) {
	if index == nil || index.UID == "" {
		return "", ErrMembershipIndexUIDRequired
	}
	entry, ok := currentWorkspaceMembershipEntry(index, org, workspace)
	if !ok {
		return "", ErrWorkspaceMembershipRequired
	}
	if entry.AccessGeneration != "" {
		return entry.AccessGeneration, nil
	}
	value := "railgrid:membership-access-generation:legacy:v1\x00" + string(index.UID) + "\x00" + entry.OrgUUID + "\x00" + entry.WorkspaceUUID
	sum := sha256.Sum256([]byte(value))
	return "legacy:" + hex.EncodeToString(sum[:]), nil
}

// currentWorkspaceMembershipEntry mirrors matchEntryOrOrgAdmin's direct-row
// precedence while returning the exact row whose generation must be used.
func currentWorkspaceMembershipEntry(index *tenancyv1alpha1.UserMembershipIndex, org, workspace string) (*tenancyv1alpha1.MembershipIndexEntry, bool) {
	if index == nil {
		return nil, false
	}
	if workspace != "" {
		for i := range index.Spec.Entries {
			entry := &index.Spec.Entries[i]
			if entry.OrgUUID == org && entry.WorkspaceUUID == workspace && entry.SoftDeletedAt == nil {
				return entry, entry.Role != ""
			}
		}
	}
	if workspace == "" {
		for i := range index.Spec.Entries {
			entry := &index.Spec.Entries[i]
			if entry.OrgUUID == org && entry.WorkspaceUUID == "" && entry.SoftDeletedAt == nil {
				return entry, entry.Role != ""
			}
		}
		return nil, false
	}
	for i := range index.Spec.Entries {
		entry := &index.Spec.Entries[i]
		if entry.OrgUUID == org && entry.WorkspaceUUID == "" && entry.SoftDeletedAt == nil && entry.Role == tenancyv1alpha1.MembershipRoleAdmin {
			return entry, true
		}
	}
	return nil, false
}

// NewMembershipAccessGeneration returns a fresh UUID for a newly inserted
// membership row or an org-scope role transition.
func NewMembershipAccessGeneration() string { return uuid.NewString() }
