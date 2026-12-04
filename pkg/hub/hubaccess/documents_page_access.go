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

// DocumentsPageAccessContextPath redeems a Documents page-access action proof.
// Its scope is fixed to the exact native action in the signed proof.
const DocumentsPageAccessContextPath = "/api/providers/documents/page-access-context"

type documentsPageAccessContext struct {
	ClusterID    string                        `json:"clusterID"`
	RBACIdentity string                        `json:"rbacIdentity"`
	Group        string                        `json:"group"`
	Version      string                        `json:"version"`
	Resource     string                        `json:"resource"`
	ParentName   string                        `json:"parentName"`
	ParentUID    string                        `json:"parentUID"`
	Verb         string                        `json:"verb"`
	Method       string                        `json:"method"`
	Actor        actionproof.MembershipAccount `json:"actor"`
	Grant        *documentsPageGrantContext    `json:"grant,omitempty"`
}

type documentsPageGrantContext struct {
	DocumentUID     string                        `json:"documentUID"`
	Account         actionproof.MembershipAccount `json:"account"`
	Operation       string                        `json:"operation"`
	RequestID       string                        `json:"requestID"`
	ExpectedVersion int64                         `json:"expectedVersion"`
	Active          bool                          `json:"active"`
}

// DocumentsPageAccessContext verifies the short-lived proof, its bound
// Documents service-account credential, and current membership generations
// before returning the exact caller and optional grant intent.
func (g *Gate) DocumentsPageAccessContext(memberships tenant.MembershipLookup, lookup func(context.Context, string) (*tenancy.User, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet || r.URL.EscapedPath() != DocumentsPageAccessContextPath || r.URL.RawQuery != "" {
			writeStatus(w, http.StatusBadRequest, "invalid Documents page-access context request")
			return
		}
		if g.ActionProof == nil || !bearerLooksLikeServiceAccount(r) {
			writeStatus(w, http.StatusUnauthorized, "invalid hub action proof")
			return
		}
		claims, err := g.ActionProof.VerifyDocumentsPageAccessContext(r.Context(), r)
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
		if !livePageAccessAccount(actor, actionproof.MembershipAccount{
			Account: claims.UserID, UID: claims.PageAccessActorUID,
		}) || actor.Spec.RBACIdentity != claims.RBACIdentity {
			writeStatus(w, http.StatusUnauthorized, "the authenticated account changed")
			return
		}
		actorGeneration, err := tenant.ResolveWorkspaceMembershipGeneration(ctx, memberships, claims.UserID, claims.OrgUUID, claims.WorkspaceUUID)
		if errors.Is(err, tenant.ErrWorkspaceMembershipRequired) {
			writeStatus(w, http.StatusForbidden, "the authenticated account is no longer a workspace member")
			return
		}
		if err != nil {
			writeStatus(w, http.StatusServiceUnavailable, "the workspace directory is unavailable")
			return
		}
		if actorGeneration != claims.ActorMembershipGeneration {
			writeStatus(w, http.StatusForbidden, "the authenticated account membership changed")
			return
		}
		response := documentsPageAccessContext{
			ClusterID: claims.ClusterID, RBACIdentity: claims.RBACIdentity,
			Group: claims.Group, Version: claims.Version, Resource: claims.Resource,
			ParentName: claims.ParentName, ParentUID: claims.ParentUID,
			Verb: claims.Verb, Method: claims.Method,
			Actor: actionproof.MembershipAccount{
				Account: actor.Name, UID: string(actor.UID), MembershipGeneration: actorGeneration,
			},
		}
		if claims.Grant != nil {
			active, err := livePageGrantTarget(ctx, memberships, lookup, claims.OrgUUID, claims.WorkspaceUUID, claims.Grant.Account)
			if err != nil {
				writeStatus(w, http.StatusServiceUnavailable, "the workspace directory is unavailable")
				return
			}
			if claims.Grant.Operation == "grant" && !active {
				writeStatus(w, http.StatusUnprocessableEntity, "the target account is no longer a workspace member")
				return
			}
			response.Grant = &documentsPageGrantContext{
				DocumentUID: claims.Grant.DocumentUID, Account: claims.Grant.Account,
				Operation: claims.Grant.Operation, RequestID: claims.Grant.RequestID,
				ExpectedVersion: claims.Grant.ExpectedVersion, Active: active,
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(response)
	})
}

func livePageGrantTarget(ctx context.Context, memberships tenant.MembershipLookup,
	lookup func(context.Context, string) (*tenancy.User, error), org, workspace string, target actionproof.MembershipAccount,
) (bool, error) {
	user, err := lookup(ctx, target.Account)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if user == nil {
		return false, nil
	}
	if !livePageAccessAccount(user, target) {
		return false, nil
	}
	generation, err := tenant.ResolveWorkspaceMembershipGeneration(ctx, memberships, target.Account, org, workspace)
	if errors.Is(err, tenant.ErrWorkspaceMembershipRequired) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return generation == target.MembershipGeneration, nil
}

func livePageAccessAccount(user *tenancy.User, selected actionproof.MembershipAccount) bool {
	return user != nil && user.Name == selected.Account && string(user.UID) == selected.UID && user.DeletionTimestamp.IsZero()
}
