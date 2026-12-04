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

package actionproof

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/provider-sdk/dataplane"

	"github.com/railgrid/railgrid/pkg/hub/serviceaccounts"
)

var testKey = serviceaccounts.StaticProofKeySource(strings.Repeat("k", 32))

func testClaims() Claims {
	return Claims{
		UserID:          "user-123",
		RBACIdentity:    "oidc:alice",
		Groups:          []string{"system:authenticated"},
		Extra:           map[string][]string{"authentication.kcp.io/cluster-name": {"root:railgrid:tenants:org:ws"}},
		OrgUUID:         "org",
		WorkspaceUUID:   "ws",
		ClusterID:       "cluster-id",
		Provider:        "app-studio",
		Group:           "ai.railgrid.ai",
		Version:         "v1alpha1",
		Resource:        "projects",
		ParentName:      "project-1",
		Verb:            "publishing-members",
		Method:          http.MethodGet,
		ProviderOrgUUID: "",
	}
}

func proofRequest(token string) *http.Request {
	r := httptestNewRequest()
	r.Header.Set(Header, token)
	r.Header.Set("X-Railgrid-Org", "org")
	r.Header.Set("X-Railgrid-Workspace", "ws")
	r.Header.Set(dataplane.HeaderTenant, "cluster-id")
	r.Header.Set(dataplane.HeaderCluster, "cluster-id")
	r.Header.Set("Authorization", "Bearer provider-service-account-token")
	return r
}

func TestSignAndVerify(t *testing.T) {
	now := time.Date(2026, time.October, 7, 12, 0, 0, 0, time.UTC)
	token, err := Sign(context.Background(), testKey, testClaims(), now)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	var authenticated, scoped bool
	verifier := &Verifier{
		Keys: testKey,
		Authenticate: func(_ context.Context, r *http.Request, claims Claims) error {
			authenticated = r.Header.Get("Authorization") == "Bearer provider-service-account-token" && claims.Provider == "app-studio"
			return nil
		},
		ValidateScope: func(_ context.Context, claims Claims) error {
			scoped = claims.UserID == "user-123" && claims.ParentName == "project-1"
			return nil
		},
		Now: func() time.Time { return now.Add(time.Second) },
	}
	got, err := verifier.Verify(context.Background(), proofRequest(token))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !authenticated || !scoped {
		t.Fatalf("callbacks authenticated=%v scoped=%v, want both true", authenticated, scoped)
	}
	if got.UserID != "user-123" || got.RBACIdentity != "oidc:alice" || got.OrgUUID != "org" || got.WorkspaceUUID != "ws" || got.ClusterID != "cluster-id" || got.Verb != "publishing-members" {
		t.Fatalf("verified claims = %+v", got)
	}
	if got.ProofVersion != proofVersion || got.ExpiresAt-got.IssuedAt != int64(defaultTTL/time.Second) || len(got.Nonce) != 32 {
		t.Fatalf("proof lifetime/version/nonce = %d/%d/%q", got.ProofVersion, got.ExpiresAt-got.IssuedAt, got.Nonce)
	}
}

func TestVerifierRejectsAuthenticallySignedV1Proof(t *testing.T) {
	now := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)
	claims := testClaims()
	claims.ProofVersion = 1
	claims.IssuedAt = now.Unix()
	claims.ExpiresAt = now.Add(defaultTTL).Unix()
	claims.Nonce = strings.Repeat("a", 32)
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	key, err := proofKey(context.Background(), testKey)
	if err != nil {
		t.Fatal(err)
	}
	legacyMAC := hmac.New(sha256.New, key)
	_, _ = legacyMAC.Write([]byte("railgrid-hub-action-proof-v1\x00"))
	_, _ = legacyMAC.Write(payload)
	token := base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(legacyMAC.Sum(nil))

	verifier := &Verifier{
		Keys:          testKey,
		Authenticate:  func(context.Context, *http.Request, Claims) error { return nil },
		ValidateScope: func(context.Context, Claims) error { return nil },
		Now:           func() time.Time { return now.Add(time.Second) },
	}
	if _, err := verifier.Verify(context.Background(), proofRequest(token)); err == nil {
		t.Fatal("Verifier accepted a valid v1 proof after durable redemption was enabled")
	}
}

func TestVerifyRejectsInvalidProofsAndScopes(t *testing.T) {
	now := time.Date(2026, time.October, 7, 12, 0, 0, 0, time.UTC)
	token, err := Sign(context.Background(), testKey, testClaims(), now)
	if err != nil {
		t.Fatal(err)
	}
	verifier := &Verifier{
		Keys:          testKey,
		Authenticate:  func(context.Context, *http.Request, Claims) error { return nil },
		ValidateScope: func(context.Context, Claims) error { return nil },
		Now:           func() time.Time { return now.Add(time.Second) },
	}
	tests := []struct {
		name  string
		setup func(*http.Request, *Verifier)
	}{
		{name: "missing header", setup: func(r *http.Request, _ *Verifier) { r.Header.Del(Header) }},
		{name: "duplicate header", setup: func(r *http.Request, _ *Verifier) { r.Header.Add(Header, r.Header.Get(Header)) }},
		{name: "tampered signature", setup: func(r *http.Request, _ *Verifier) {
			parts := strings.Split(r.Header.Get(Header), ".")
			signature, _ := base64.RawURLEncoding.DecodeString(parts[1])
			signature[0] ^= 0xff
			parts[1] = base64.RawURLEncoding.EncodeToString(signature)
			r.Header.Set(Header, strings.Join(parts, "."))
		}},
		{name: "expired", setup: func(_ *http.Request, v *Verifier) {
			v.Now = func() time.Time { return now.Add(defaultTTL + time.Second) }
		}},
		{name: "tenant header mismatch", setup: func(r *http.Request, _ *Verifier) { r.Header.Set("X-Railgrid-Org", "another-org") }},
		{name: "cluster tenant mismatch", setup: func(r *http.Request, _ *Verifier) { r.Header.Set(dataplane.HeaderTenant, "another-cluster") }},
		{name: "provider authentication failure", setup: func(_ *http.Request, v *Verifier) {
			v.Authenticate = func(context.Context, *http.Request, Claims) error { return errInvalid }
		}},
		{name: "scope validation failure", setup: func(_ *http.Request, v *Verifier) {
			v.ValidateScope = func(context.Context, Claims) error { return errInvalid }
		}},
		{name: "missing live checks", setup: func(_ *http.Request, v *Verifier) { v.ValidateScope = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := proofRequest(token)
			v := *verifier
			tt.setup(r, &v)
			if _, err := v.Verify(context.Background(), r); err == nil {
				t.Fatal("Verify succeeded, want rejection")
			}
		})
	}
}

func TestSignRejectsIncompleteClaimsAndMissingKey(t *testing.T) {
	now := time.Date(2026, time.October, 7, 12, 0, 0, 0, time.UTC)
	if _, err := Sign(context.Background(), testKey, Claims{}, now); err == nil {
		t.Fatal("Sign with incomplete claims succeeded")
	}
	if _, err := Sign(context.Background(), nil, testClaims(), now); err == nil {
		t.Fatal("Sign without a proof key succeeded")
	}
}

func TestInviteUserClaimIsLimitedToAppStudioSharingInvites(t *testing.T) {
	now := time.Date(2026, time.October, 7, 12, 0, 0, 0, time.UTC)
	claims := testClaims()
	claims.Method = http.MethodPost
	claims.Verb = "publishing-grants"
	claims.InviteUser = "alice@example.com"
	if _, err := Sign(context.Background(), testKey, claims, now); err != nil {
		t.Fatalf("Sign valid invite proof: %v", err)
	}

	for name, mutate := range map[string]func(*Claims){
		"untrimmed recipient":    func(c *Claims) { c.InviteUser = " alice@example.com" },
		"overlong recipient":     func(c *Claims) { c.InviteUser = strings.Repeat("a", 321) + "@example.com" },
		"not an email recipient": func(c *Claims) { c.InviteUser = "alice" },
		"read source method":     func(c *Claims) { c.Method = http.MethodGet },
		"other action":           func(c *Claims) { c.Verb = "publishing-members" },
		"other provider":         func(c *Claims) { c.Provider = "other-provider" },
	} {
		t.Run(name, func(t *testing.T) {
			caseClaims := claims
			mutate(&caseClaims)
			if _, err := Sign(context.Background(), testKey, caseClaims, now); err == nil {
				t.Fatal("Sign accepted an invite user outside the App Studio sharing POST contract")
			}
		})
	}
}

func TestAppAuthClaimsAreLimitedToOneProductionAuthenticationGrant(t *testing.T) {
	now := time.Date(2026, time.October, 7, 12, 0, 0, 0, time.UTC)
	claims := testClaims()
	claims.Method = http.MethodPost
	claims.Verb = "authentication-grants"
	claims.AppAuthUser = "user-bob"
	claims.AppAuthAppID = "project-1/production"
	if _, err := Sign(context.Background(), testKey, claims, now); err != nil {
		t.Fatalf("Sign valid app-auth proof: %v", err)
	}

	for name, mutate := range map[string]func(*Claims){
		"development audience": func(c *Claims) { c.AppAuthAppID = "project-1/development" },
		"wrong source action":  func(c *Claims) { c.Verb = "publishing-grants" },
		"read source method":   func(c *Claims) { c.Method = http.MethodGet },
		"different provider":   func(c *Claims) { c.Provider = "other-provider" },
		"invalid user name":    func(c *Claims) { c.AppAuthUser = "../other" },
	} {
		t.Run(name, func(t *testing.T) {
			caseClaims := claims
			mutate(&caseClaims)
			if _, err := Sign(context.Background(), testKey, caseClaims, now); err == nil {
				t.Fatal("Sign accepted app-auth claims outside the authentication-grant action")
			}
		})
	}
	claims.AppAuthAppID = "app-studio-project-uid/production"
	if _, err := Sign(context.Background(), testKey, claims, now); err != nil {
		t.Fatalf("Sign app audience bound to Project UID instead of name: %v", err)
	}
}

func TestAppAccessClaimsBindLegacyReadsAndAuthenticationGrantAudience(t *testing.T) {
	now := time.Date(2026, time.October, 12, 12, 0, 0, 0, time.UTC)
	claims := testClaims()
	claims.ParentName = "project-1"
	claims.Verb = "publishing"
	claims.Method = http.MethodGet
	claims.AppAccessOperation = "list"
	claims.AppAccessGroup = "infrastructure.railgrid.ai"
	claims.AppAccessResource = "instances"
	claims.AppAccessName = "demo-prod"
	claims.AppAccessUID = "instance-uid"
	claims.AppAccessProject = "project-1"
	claims.AppAccessProjectUID = "project-uid"
	if _, err := Sign(context.Background(), testKey, claims, now); err != nil {
		t.Fatalf("Sign legacy publishing read: %v", err)
	}

	for name, mutate := range map[string]func(*Claims){
		"unbound project":             func(c *Claims) { c.AppAccessProject = "other-project" },
		"missing instance UID":        func(c *Claims) { c.AppAccessUID = "" },
		"unrelated source action":     func(c *Claims) { c.Verb = "publishing-members" },
		"grant list from source POST": func(c *Claims) { c.Verb = "publishing-grants"; c.Method = http.MethodPost },
	} {
		t.Run(name, func(t *testing.T) {
			caseClaims := claims
			mutate(&caseClaims)
			if _, err := Sign(context.Background(), testKey, caseClaims, now); err == nil {
				t.Fatal("Sign accepted app-access proof outside its source action")
			}
		})
	}

	authClaims := claims
	authClaims.Verb = "authentication-grants"
	authClaims.Method = http.MethodPost
	authClaims.AppAccessOperation = "create"
	authClaims.AppAccessUser = "user-bob"
	authClaims.AppAuthUser = "user-bob"
	authClaims.AppAuthAppID = "project-uid/production"
	if _, err := Sign(context.Background(), testKey, authClaims, now); err != nil {
		t.Fatalf("Sign authentication grant bound to production AppID: %v", err)
	}
	for name, mutate := range map[string]func(*Claims){
		"different account":  func(c *Claims) { c.AppAuthUser = "user-eve" },
		"different audience": func(c *Claims) { c.AppAuthAppID = "replacement-project/production" },
	} {
		t.Run(name, func(t *testing.T) {
			caseClaims := authClaims
			mutate(&caseClaims)
			if _, err := Sign(context.Background(), testKey, caseClaims, now); err == nil {
				t.Fatal("Sign accepted authentication grant for a different user or audience")
			}
		})
	}
}

func TestDocumentsPageAccessActionsAndGrantClaimsAreSeparateFromMentions(t *testing.T) {
	allowed := []struct {
		resource, name, verb string
	}{
		{"documents", "document-restricted-01234567-89ab-cdef", "read"},
		{"documents", "document-restricted-01234567-89ab-cdef", "initialize"},
		{"documents", "document-restricted-01234567-89ab-cdef", "edit"},
		{"documents", "document-restricted-01234567-89ab-cdef", "collaboration-open"},
		{"documents", "document-restricted-01234567-89ab-cdef", "collaboration-append"},
		{"documents", "document-restricted-01234567-89ab-cdef", "collaboration-resume"},
		{"documents", "document-restricted-01234567-89ab-cdef", "collaboration-checkpoint"},
		{"documents", "document-restricted-01234567-89ab-cdef", "collaboration-stream"},
		{"documents", "document-restricted-01234567-89ab-cdef", "collaboration-awareness"},
		{"documents", "document-restricted-01234567-89ab-cdef", "resolve-synced-blocks"},
		{"documents", "ordinary-page", "resolve-synced-blocks"},
		{"documents", "document-restricted-01234567-89ab-cdef", "edit-synced-block-source"},
		{"documents", "ordinary-page", "edit-synced-block-source"},
		{"documents", "document-restricted-01234567-89ab-cdef", "page-owner-recovery"},
		{"documents", "document-restricted-01234567-89ab-cdef", "recover-page-owner"},
		{"documents", "document-restricted", "history"},
		{"documents", "ordinary-page", "set-page-grant"},
		{"documents", "ordinary-page", "page-grants"},
		{"documentlibraries", "documents", "create-restricted-page"},
		{"documentlibraries", "documents", "list-documents"},
		{"documentlibraries", "documents", "search"},
		{"documentlibraries", "documents", "personal-documents"},
	}
	for _, tc := range allowed {
		if !DocumentsPageAccessAction("documents.railgrid.ai", "v1alpha1", tc.resource, tc.name, tc.verb, http.MethodPost) {
			t.Errorf("page access action %s/%s on %s was not recognized", tc.resource, tc.verb, tc.name)
		}
	}
	for name, optional := range map[string]bool{"ordinary-page": true, "document-restricted": true, "document-restricted-123": false} {
		for _, verb := range []string{"resolve-synced-blocks", "edit-synced-block-source"} {
			if got := DocumentsOptionalPageAccessAction("documents.railgrid.ai", "v1alpha1", "documents", name, verb, http.MethodPost); got != optional {
				t.Errorf("optional proof for %s on %q = %t, want %t", verb, name, got, optional)
			}
		}
	}
	for _, tc := range []struct {
		group, version, resource, name, verb, method string
	}{
		{"documents.railgrid.ai", "v1alpha1", "documents", "ordinary-page", "read", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "ordinary-page", "collaboration-stream", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "ordinary-page", "resolve-synced-blocks", http.MethodGet},
		{"documents.railgrid.ai", "v1alpha1", "documents", "document-restricted-123", "edit-synced-block-source", http.MethodGet},
		{"documents.railgrid.ai", "v1alpha1", "documents", "ordinary-page", "make-synced-block-local", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "", "resolve-synced-blocks", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documentlibraries", "documents", "resolve-synced-blocks", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "document-restricted-123", "collaboration-stream", http.MethodGet},
		{"documents.railgrid.ai", "v1alpha1", "documents", "ordinary-page", "page-owner-recovery", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "document-restricted", "recover-page-owner", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "document-restricted-", "recover-page-owner", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "document-restricted-!", "recover-page-owner", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documentlibraries", "document-restricted-123", "recover-page-owner", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "document-restricted-123", "recover-page-owner", http.MethodGet},
		{"documents.railgrid.ai", "v1alpha2", "documents", "document-restricted-123", "recover-page-owner", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documents", "document-restricted-page", "unknown", http.MethodPost},
		{"documents.railgrid.ai", "v1alpha1", "documentlibraries", "documents", "search", http.MethodGet},
		{"other.railgrid.ai", "v1alpha1", "documentlibraries", "documents", "search", http.MethodPost},
	} {
		if DocumentsPageAccessAction(tc.group, tc.version, tc.resource, tc.name, tc.verb, tc.method) {
			t.Errorf("unexpected page access action match: %+v", tc)
		}
	}

	now := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	claims := Claims{
		UserID: "user-alice", RBACIdentity: "railgrid:alice@example.test", OrgUUID: "org", WorkspaceUUID: "ws",
		ClusterID: "cluster-id", Provider: "documents", ProviderWorkspaceCluster: "documents-ws",
		Group: "documents.railgrid.ai", Version: "v1alpha1", Resource: "documents",
		ParentName: "document-restricted-01234567-89ab-cdef", ParentUID: "document-uid", Verb: "set-page-grant", Method: http.MethodPost,
		PageAccessActorUID: "alice-uid", ActorMembershipGeneration: "alice-generation",
		Grant: &PageGrantIntent{DocumentUID: "document-uid", Account: MembershipAccount{
			Account: "user-bob", UID: "bob-uid", MembershipGeneration: "bob-generation",
		}, Operation: "grant", RequestID: "grant-1", ExpectedVersion: 3},
	}
	token, err := Sign(context.Background(), testKey, claims, now)
	if err != nil {
		t.Fatalf("Sign page grant intent: %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "https://hub.example"+"/api/providers/documents/page-access-context", nil)
	r.Header.Set(Header, token)
	r.Header.Set("Authorization", "Bearer provider-service-account-token")
	verifier := &Verifier{Keys: testKey, Now: func() time.Time { return now.Add(time.Second) },
		Authenticate: func(context.Context, *http.Request, Claims) error { return nil },
		ValidateScope: func(_ context.Context, got Claims) error {
			if got.ProviderWorkspaceCluster != "documents-ws" {
				t.Fatalf("unexpected page access provider: %+v", got)
			}
			if got.Verb == "set-page-grant" && (got.Grant == nil || got.Grant.Account.UID != "bob-uid" || got.Grant.ExpectedVersion != 3) {
				t.Fatalf("unexpected page grant claims: %+v", got)
			}
			if got.Verb != "set-page-grant" && got.Grant != nil {
				t.Fatalf("unexpected page grant claims: %+v", got)
			}
			return nil
		},
	}
	if got, err := verifier.VerifyDocumentsPageAccessContext(context.Background(), r); err != nil || got.ParentUID != "document-uid" {
		t.Fatalf("VerifyDocumentsPageAccessContext=%+v, %v", got, err)
	}
	if _, err := verifier.VerifyDocumentsMentionContext(context.Background(), r); err == nil {
		t.Fatal("page-access proof was accepted by the discussion mention verifier")
	}

	for _, verb := range []string{"page-owner-recovery", "recover-page-owner"} {
		recovery := claims
		recovery.Verb = verb
		recovery.Grant = nil
		recoveryToken, err := Sign(context.Background(), testKey, recovery, now)
		if err != nil {
			t.Fatalf("Sign %s proof: %v", verb, err)
		}
		recoveryRequest := httptest.NewRequest(http.MethodGet, "https://hub.example/api/providers/documents/page-access-context", nil)
		recoveryRequest.Header.Set(Header, recoveryToken)
		recoveryRequest.Header.Set("Authorization", "Bearer provider-service-account-token")
		got, err := verifier.VerifyDocumentsPageAccessContext(context.Background(), recoveryRequest)
		if err != nil || got.Verb != verb || got.ParentUID != "document-uid" || got.PageAccessActorUID != "alice-uid" ||
			got.ActorMembershipGeneration != "alice-generation" || got.Grant != nil {
			t.Fatalf("VerifyDocumentsPageAccessContext(%s)=%+v, %v", verb, got, err)
		}
	}

	for name, mutate := range map[string]func(*Claims){
		"missing actor generation":  func(c *Claims) { c.ActorMembershipGeneration = "" },
		"wrong page UID":            func(c *Claims) { c.Grant.DocumentUID = "replacement-uid" },
		"missing target generation": func(c *Claims) { c.Grant.Account.MembershipGeneration = "" },
		"missing request ID":        func(c *Claims) { c.Grant.RequestID = "" },
		"invalid version":           func(c *Claims) { c.Grant.ExpectedVersion = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			changed := claims
			grant := *claims.Grant
			changed.Grant = &grant
			mutate(&changed)
			if _, err := Sign(context.Background(), testKey, changed, now); err == nil {
				t.Fatal("Sign accepted incomplete or mismatched page-grant claims")
			}
		})
	}
}

func TestAcceptedUntilIncludesVerifierClockSkew(t *testing.T) {
	claims := Claims{ExpiresAt: 1_800_000_000}
	want := time.Unix(claims.ExpiresAt, 0).Add(maxClockSkew)
	if got := AcceptedUntil(claims); !got.Equal(want) {
		t.Fatalf("AcceptedUntil=%s, want %s", got, want)
	}
}

func httptestNewRequest() *http.Request {
	return httptest.NewRequest(http.MethodGet, "https://hub.example/api/orgs/org/memberships", nil)
}
