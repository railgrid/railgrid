// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package hubaccess

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	providersapi "github.com/railgrid/railgrid/apis/providers/v1alpha1"
	tenancyapi "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/actionproof"
	"github.com/railgrid/railgrid/pkg/hub/providers"
	"github.com/railgrid/railgrid/pkg/hub/serviceaccounts"
	"github.com/railgrid/railgrid/pkg/hub/tenant"
)

func TestDocumentsPageAccessContextPinsActorAndGrantMembershipGenerations(t *testing.T) {
	now := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	keys := serviceaccounts.StaticProofKeySource("01234567890123456789012345678901")
	providerToken := actionProofServiceAccountToken()
	users := map[string]*tenancyapi.User{
		"user-alice": {ObjectMeta: metav1.ObjectMeta{Name: "user-alice", UID: "alice-uid"}, Spec: tenancyapi.UserSpec{RBACIdentity: "railgrid:alice@example.test"}},
		"user-bob":   {ObjectMeta: metav1.ObjectMeta{Name: "user-bob", UID: "bob-uid"}},
	}
	indexes := map[string]*tenancyapi.UserMembershipIndex{
		"user-alice": membershipIndex("alice-index", "org", "workspace", "alice-generation"),
		"user-bob":   membershipIndex("bob-index", "org", "workspace", "bob-generation"),
	}
	memberships := tenant.MembershipLookupFunc(func(_ context.Context, account string) (*tenancyapi.UserMembershipIndex, error) {
		index := indexes[account]
		if index == nil {
			return nil, errors.New("membership lookup failed")
		}
		return index, nil
	})
	provider := providers.Provider{Name: "documents", HubAccess: []providersapi.ProviderHubAccess{{
		Capability: providersapi.HubCapabilityMembershipsRead, Scope: providersapi.HubAccessScopeWorkspace,
	}}}
	verifier := &actionproof.Verifier{
		Keys: keys, Now: func() time.Time { return now.Add(time.Second) },
		Authenticate: func(_ context.Context, r *http.Request, claims actionproof.Claims) error {
			if r.Header.Get("Authorization") != "Bearer "+providerToken || claims.Provider != "documents" || claims.ProviderWorkspaceCluster != "documents-ws" {
				return errors.New("incorrect provider identity")
			}
			return nil
		},
		ValidateScope: func(_ context.Context, claims actionproof.Claims) error {
			if claims.ClusterID != "cluster-a" || claims.OrgUUID != "org" || claims.WorkspaceUUID != "workspace" {
				return errors.New("incorrect tenant scope")
			}
			return nil
		},
	}
	gate := &Gate{
		ActionProof: verifier, Providers: actionProofProviderLookup{provider: provider}, Grants: actionProofGrantReader{},
	}
	handler := gate.DocumentsPageAccessContext(memberships, func(_ context.Context, name string) (*tenancyapi.User, error) {
		user := users[name]
		if user == nil {
			return nil, nil
		}
		return user, nil
	})

	base := actionproof.Claims{
		UserID: "user-alice", RBACIdentity: "railgrid:alice@example.test", OrgUUID: "org", WorkspaceUUID: "workspace",
		ClusterID: "cluster-a", Provider: "documents", ProviderWorkspaceCluster: "documents-ws",
		Group: "documents.railgrid.ai", Version: "v1alpha1", Resource: "documents", ParentName: "document-restricted-123",
		ParentUID: "document-uid", Verb: "set-page-grant", Method: http.MethodPost,
		PageAccessActorUID: "alice-uid", ActorMembershipGeneration: "alice-generation",
		Grant: &actionproof.PageGrantIntent{
			DocumentUID: "document-uid", Account: actionproof.MembershipAccount{
				Account: "user-bob", UID: "bob-uid", MembershipGeneration: "bob-generation",
			}, Operation: "grant", RequestID: "grant-request-1", ExpectedVersion: 4,
		},
	}
	invoke := func(claims actionproof.Claims, credential, path string) *httptest.ResponseRecorder {
		t.Helper()
		token, err := actionproof.Sign(t.Context(), keys, claims, now)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+credential)
		r.Header.Set(actionproof.Header, token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("page access context response is cacheable")
		}
		return w
	}

	w := invoke(base, providerToken, DocumentsPageAccessContextPath)
	var response documentsPageAccessContext
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK ||
		response.ClusterID != "cluster-a" || response.RBACIdentity != base.RBACIdentity || response.Group != base.Group ||
		response.Version != base.Version || response.Resource != base.Resource || response.ParentName != base.ParentName ||
		response.ParentUID != base.ParentUID || response.Verb != base.Verb || response.Method != base.Method ||
		response.Actor != (actionproof.MembershipAccount{Account: "user-alice", UID: "alice-uid", MembershipGeneration: "alice-generation"}) ||
		response.Grant == nil || response.Grant.Operation != "grant" || response.Grant.RequestID != "grant-request-1" ||
		response.Grant.ExpectedVersion != 4 || !response.Grant.Active || response.Grant.Account.MembershipGeneration != "bob-generation" {
		t.Fatalf("unexpected active page-access context: status=%d response=%+v err=%v", w.Code, response, err)
	}

	for _, verb := range []string{"page-owner-recovery", "recover-page-owner"} {
		ownerRecovery := base
		ownerRecovery.Verb = verb
		ownerRecovery.Grant = nil
		w = invoke(ownerRecovery, providerToken, DocumentsPageAccessContextPath)
		response = documentsPageAccessContext{}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK ||
			response.Verb != verb || response.ParentUID != "document-uid" || response.Actor.Account != "user-alice" ||
			response.Actor.UID != "alice-uid" || response.Actor.MembershipGeneration != "alice-generation" || response.Grant != nil {
			t.Fatalf("owner recovery %s context: status=%d response=%+v err=%v", verb, w.Code, response, err)
		}
	}

	indexes["user-bob"] = membershipIndex("bob-index", "org", "other-workspace", "new-generation")
	if w = invoke(base, providerToken, DocumentsPageAccessContextPath); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("removed grant target status=%d body=%s, want 422", w.Code, w.Body.String())
	}

	revoke := base
	grant := *base.Grant
	grant.Operation = "revoke"
	revoke.Grant = &grant
	w = invoke(revoke, providerToken, DocumentsPageAccessContextPath)
	response = documentsPageAccessContext{}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK || response.Grant == nil || response.Grant.Active {
		t.Fatalf("stale target revoke context: status=%d response=%+v err=%v", w.Code, response, err)
	}
	indexes["user-bob"] = membershipIndex("bob-index", "org", "workspace", "new-generation")
	if w = invoke(base, providerToken, DocumentsPageAccessContextPath); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("rejoined target with a new generation status=%d body=%s, want 422", w.Code, w.Body.String())
	}
	w = invoke(revoke, providerToken, DocumentsPageAccessContextPath)
	response = documentsPageAccessContext{}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK || response.Grant == nil || response.Grant.Active {
		t.Fatalf("rejoined target revoke context: status=%d response=%+v err=%v", w.Code, response, err)
	}

	indexes["user-alice"] = membershipIndex("alice-index", "org", "workspace", "replacement-generation")
	if w = invoke(revoke, providerToken, DocumentsPageAccessContextPath); w.Code != http.StatusForbidden {
		t.Fatalf("removed and rejoined actor status=%d body=%s, want 403", w.Code, w.Body.String())
	}
	indexes["user-alice"] = membershipIndex("alice-index", "org", "workspace", "alice-generation")
	replacementActor := users["user-alice"].DeepCopy()
	replacementActor.UID = types.UID("replacement-alice-uid")
	users["user-alice"] = replacementActor
	if w = invoke(base, providerToken, DocumentsPageAccessContextPath); w.Code != http.StatusUnauthorized {
		t.Fatalf("same-name account replacement status=%d body=%s, want 401", w.Code, w.Body.String())
	}
	if w = invoke(base, "not-the-provider", DocumentsPageAccessContextPath); w.Code != http.StatusUnauthorized {
		t.Fatalf("different provider credential status=%d body=%s, want 401", w.Code, w.Body.String())
	}
	if w = invoke(base, providerToken, DocumentsPageAccessContextPath+"?account=user-eve"); w.Code != http.StatusBadRequest {
		t.Fatalf("target override status=%d body=%s, want 400", w.Code, w.Body.String())
	}
}

func membershipIndex(uid, org, workspace, generation string) *tenancyapi.UserMembershipIndex {
	return &tenancyapi.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "user", UID: types.UID(uid)},
		Spec: tenancyapi.UserMembershipIndexSpec{Entries: []tenancyapi.MembershipIndexEntry{{
			OrgUUID: org, WorkspaceUUID: workspace, Role: tenancyapi.MembershipRoleMember, AccessGeneration: generation,
		}}},
	}
}
