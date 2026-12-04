// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package hubaccess

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	providers "github.com/railgrid/railgrid/apis/providers/v1alpha1"
	tenancy "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/actionproof"
	"github.com/railgrid/railgrid/pkg/hub/tenant"
)

// DocumentsMentionContextPath redeems an exact native action for account
// coordinates. The signed action determines the workspace and recipients.
const DocumentsMentionContextPath = "/api/providers/documents/mention-context"

type documentsMentionContext struct {
	ClusterID    string                       `json:"clusterID"`
	Actor        actionproof.MentionAccount   `json:"actor"`
	RBACIdentity string                       `json:"rbacIdentity"`
	Resource     string                       `json:"resource"`
	ParentName   string                       `json:"parentName"`
	ParentUID    string                       `json:"parentUID"`
	Verb         string                       `json:"verb"`
	Recipients   []actionproof.MentionAccount `json:"recipients"`
}

// DocumentsMentionContext verifies a short-lived action proof and the bound
// provider's own credential before reading any workspace directory records.
func (g *Gate) DocumentsMentionContext(memberships tenant.MembershipLookup, lookup func(context.Context, string) (*tenancy.User, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet || r.URL.EscapedPath() != DocumentsMentionContextPath || r.URL.RawQuery != "" {
			writeStatus(w, http.StatusBadRequest, "invalid Documents mention context request")
			return
		}
		if g.ActionProof == nil || !bearerLooksLikeServiceAccount(r) {
			writeStatus(w, http.StatusUnauthorized, "invalid hub action proof")
			return
		}
		claims, err := g.ActionProof.VerifyDocumentsMentionContext(r.Context(), r)
		if err != nil {
			writeStatus(w, http.StatusUnauthorized, "invalid hub action proof")
			return
		}
		caller := Caller{User: claims.UserID, OrgUUID: claims.OrgUUID, WorkspaceUUID: claims.WorkspaceUUID,
			Delegated: true, Provider: claims.Provider, ProviderOrgUUID: claims.ProviderOrgUUID}
		_, status, reason := g.admitCapability(r.Context(), caller, Requirement{
			Capability: providers.HubCapabilityMembershipsRead, Scope: providers.HubAccessScopeWorkspace,
		})
		if status != 0 {
			writeStatus(w, status, reason)
			return
		}
		if lookup == nil || memberships == nil {
			writeStatus(w, http.StatusServiceUnavailable, "the workspace directory is unavailable")
			return
		}
		ctx := r.Context()
		actor, err := lookup(ctx, claims.UserID)
		if err != nil && !apierrors.IsNotFound(err) {
			writeStatus(w, http.StatusServiceUnavailable, "the workspace directory is unavailable")
			return
		}
		if !liveMentionAccount(actor, actionproof.MentionAccount{Account: claims.UserID, UID: claims.MentionActorUID}) || actor.Spec.RBACIdentity != claims.RBACIdentity {
			writeStatus(w, http.StatusUnauthorized, "the authenticated account changed")
			return
		}
		status = http.StatusOK
		for _, recipient := range claims.MentionAccounts {
			if _, err := tenant.ResolveWorkspaceContext(ctx, memberships, recipient.Account, claims.OrgUUID, claims.WorkspaceUUID); err != nil {
				if !errors.Is(err, tenant.ErrWorkspaceMembershipRequired) && !apierrors.IsNotFound(err) {
					writeStatus(w, http.StatusServiceUnavailable, "the workspace directory is unavailable")
					return
				}
				status = http.StatusUnprocessableEntity
				break
			}
			account, err := lookup(ctx, recipient.Account)
			if err != nil && !apierrors.IsNotFound(err) {
				writeStatus(w, http.StatusServiceUnavailable, "the workspace directory is unavailable")
				return
			}
			if !liveMentionAccount(account, recipient) {
				status = http.StatusUnprocessableEntity
				break
			}
		}
		// A stale recipient permits replay of an existing commit only. Echo the
		// signed request and live actor so the provider can match its receipt.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(documentsMentionContext{
			ClusterID: claims.ClusterID, Actor: actionproof.MentionAccount{Account: actor.Name, UID: string(actor.UID)},
			RBACIdentity: claims.RBACIdentity, Resource: claims.Resource, ParentName: claims.ParentName,
			ParentUID: claims.MentionParentUID, Verb: claims.Verb, Recipients: claims.MentionAccounts,
		})
	})
}

func liveMentionAccount(user *tenancy.User, selected actionproof.MentionAccount) bool {
	return user != nil && user.Name == selected.Account && string(user.UID) == selected.UID && user.DeletionTimestamp.IsZero()
}
