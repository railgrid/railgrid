// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package hubaccess

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	providersapi "github.com/railgrid/railgrid/apis/providers/v1alpha1"
	tenancyapi "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/actionproof"
	"github.com/railgrid/railgrid/pkg/hub/providers"
	"github.com/railgrid/railgrid/pkg/hub/serviceaccounts"
	"github.com/railgrid/railgrid/pkg/hub/tenant"
)

func TestDocumentsMentionContextRequiresPinnedAccountsAndCurrentWorkspaceMembership(t *testing.T) {
	now := time.Now()
	keys := serviceaccounts.StaticProofKeySource(strings.Repeat("m", 32))
	base := actionproof.Claims{Provider: "documents", UserID: "user-alice", RBACIdentity: "railgrid:alice@example.test",
		OrgUUID: "org", WorkspaceUUID: "workspace", ClusterID: "cluster123",
		Group: "documents.railgrid.ai", Version: "v1alpha1", Resource: "documents", ParentName: "demo", Verb: "comment", Method: http.MethodPost,
		MentionActorUID: "alice-uid", MentionParentUID: "document-uid",
		MentionAccounts: []actionproof.MentionAccount{{Account: "user-bob", UID: "bob-uid"}},
	}
	providerToken := actionProofServiceAccountToken()
	bobMember := true
	var membershipError error
	users := map[string]*tenancyapi.User{
		"user-alice": {ObjectMeta: metav1.ObjectMeta{Name: "user-alice", UID: "alice-uid"}, Spec: tenancyapi.UserSpec{RBACIdentity: base.RBACIdentity}},
		"user-bob":   {ObjectMeta: metav1.ObjectMeta{Name: "user-bob", UID: "bob-uid"}},
	}
	var seen []string
	lookup := func(_ context.Context, name string) (*tenancyapi.User, error) {
		seen = append(seen, name)
		return users[name], nil
	}
	memberships := tenant.MembershipLookupFunc(func(_ context.Context, name string) (*tenancyapi.UserMembershipIndex, error) {
		if name != "user-bob" {
			t.Fatalf("unexpected recipient membership lookup %q", name)
		}
		if membershipError != nil {
			return nil, membershipError
		}
		ws := "workspace"
		if !bobMember {
			ws = "other-workspace"
		}
		return &tenancyapi.UserMembershipIndex{Spec: tenancyapi.UserMembershipIndexSpec{
			Entries: []tenancyapi.MembershipIndexEntry{{OrgUUID: "org", WorkspaceUUID: ws, Role: "member"}},
		}}, nil
	})
	entry := providers.Provider{Name: "documents", HubAccess: []providersapi.ProviderHubAccess{
		{Capability: providersapi.HubCapabilityMembershipsRead, Scope: providersapi.HubAccessScopeWorkspace},
	}}
	gate := &Gate{
		ActionProof: &actionproof.Verifier{
			Keys: keys, Now: func() time.Time { return now },
			Authenticate: func(_ context.Context, r *http.Request, _ actionproof.Claims) error {
				if r.Header.Get("Authorization") != "Bearer "+providerToken {
					return errors.New("different provider credential")
				}
				return nil
			},
			ValidateScope: func(_ context.Context, c actionproof.Claims) error {
				if c.ClusterID != "cluster123" || c.OrgUUID != "org" || c.WorkspaceUUID != "workspace" {
					return errors.New("different workspace")
				}
				return nil
			},
		},
		Providers: actionProofProviderLookup{provider: entry},
		Grants:    actionProofGrantReader{},
	}
	h := gate.DocumentsMentionContext(memberships, lookup)
	sign := func(c actionproof.Claims) string {
		t.Helper()
		token, err := actionproof.Sign(t.Context(), keys, c, now)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	token := sign(base)
	invoke := func(proof, credential, path string, unauthorizedScope bool) *httptest.ResponseRecorder {
		t.Helper()
		seen = nil
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+credential)
		r.Header.Set(actionproof.Header, proof)
		if unauthorizedScope {
			r.Header.Set("X-Railgrid-Workspace", "other-workspace")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("mention account resolver is cacheable")
		}
		return w
	}
	w := invoke(token, providerToken, DocumentsMentionContextPath, false)
	var got documentsMentionContext
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK ||
		got.Actor != (actionproof.MentionAccount{Account: "user-alice", UID: "alice-uid"}) ||
		got.ParentUID != "document-uid" || got.ClusterID != "cluster123" ||
		!reflect.DeepEqual(got.Recipients, base.MentionAccounts) || !reflect.DeepEqual(seen, []string{"user-alice", "user-bob"}) {
		t.Fatalf("unexpected resolution: %d %+v, %v, lookups %v", w.Code, got, err, seen)
	}
	for _, tc := range []struct {
		name, path, proof, credential string
		scope                         bool
		status                        int
	}{
		{"different provider", DocumentsMentionContextPath, token, "nonprovider", false, http.StatusUnauthorized},
		{"forged proof", DocumentsMentionContextPath, token + "not-valid", providerToken, false, http.StatusUnauthorized},
		{"different workspace header", DocumentsMentionContextPath, token, providerToken, true, http.StatusUnauthorized},
		{"recipient override", DocumentsMentionContextPath + "?user=user-other", token, providerToken, false, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := invoke(tc.proof, tc.credential, tc.path, tc.scope)
			if w.Code != tc.status || len(seen) != 0 {
				t.Fatalf("refusal %d %s, directory lookups %v", w.Code, w.Body.String(), seen)
			}
		})
	}
	gate.Providers = actionProofProviderLookup{provider: providers.Provider{Name: "documents"}}
	if w := invoke(token, providerToken, DocumentsMentionContextPath, false); w.Code != http.StatusForbidden || len(seen) != 0 {
		t.Fatalf("missing capability allowed a directory lookup: %d %s", w.Code, w.Body.String())
	}
	gate.Providers = actionProofProviderLookup{provider: entry}
	membershipError = errors.New("directory offline")
	if w := invoke(token, providerToken, DocumentsMentionContextPath, false); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("membership error looked like recipient removal: %d %s", w.Code, w.Body.String())
	}
	membershipError = nil
	bobMember = false
	w = invoke(token, providerToken, DocumentsMentionContextPath, false)
	var stale documentsMentionContext
	if err := json.Unmarshal(w.Body.Bytes(), &stale); err != nil || w.Code != http.StatusUnprocessableEntity ||
		stale.Actor != got.Actor || !reflect.DeepEqual(stale.Recipients, base.MentionAccounts) || !reflect.DeepEqual(seen, []string{"user-alice"}) {
		t.Fatalf("removed workspace member: %d %s", w.Code, w.Body.String())
	}
	bobMember = true
	users["user-bob"].UID = "replacement-bob"
	if w := invoke(token, providerToken, DocumentsMentionContextPath, false); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("recreated recipient: %d %s", w.Code, w.Body.String())
	}
	users["user-alice"].UID = "replacement-alice"
	if w := invoke(token, providerToken, DocumentsMentionContextPath, false); w.Code != http.StatusUnauthorized || !reflect.DeepEqual(seen, []string{"user-alice"}) {
		t.Fatalf("recreated actor: %d %s, directory lookups %v", w.Code, w.Body.String(), seen)
	}
}
