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

package authentication

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"golang.org/x/oauth2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	fakeclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/hub/invites"
)

func TestInviteLookupStates(t *testing.T) {
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	key := bytes.Repeat([]byte{42}, 32)
	inviteUser := tenancyv1alpha1.InvitedUserName("friend@example.com")

	cs := fakeclient.NewSimpleClientset(
		&tenancyv1alpha1.Organization{
			ObjectMeta: metav1.ObjectMeta{Name: "org-1"},
			Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "Acme"},
		},
		&tenancyv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: "ws-1"},
			Spec:       tenancyv1alpha1.WorkspaceSpec{DisplayName: "staging", Organization: "org-1"},
		},
		&tenancyv1alpha1.Membership{
			ObjectMeta: metav1.ObjectMeta{
				Name:        tenancyv1alpha1.MembershipName("org-1", "", inviteUser),
				Labels:      tenancyv1alpha1.MembershipLabels("org-1", "", inviteUser),
				Annotations: map[string]string{tenancyv1alpha1.InviteEmailAnnotation: "friend@example.com"},
			},
			Spec: tenancyv1alpha1.MembershipSpec{
				User: inviteUser, Organization: "org-1", Scope: tenancyv1alpha1.MembershipScopeOrg, Role: "member",
			},
		},
	)

	h := newInviteLookupHandler(cs.TenantsV1alpha1(), func(context.Context) ([]byte, error) { return key, nil }, nil)
	h.now = func() time.Time { return now }

	post := func(tok string) (int, InviteLookupResponse) {
		t.Helper()
		raw, _ := json.Marshal(inviteLookupRequest{Token: tok})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, PathInviteLookup, bytes.NewReader(raw)))
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("Referrer-Policy = %q, want no-referrer", got)
		}
		var out InviteLookupResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
		}
		return rec.Code, out
	}

	// Malformed JSON or empty token -> 400.
	badJSONRec := httptest.NewRecorder()
	h.ServeHTTP(badJSONRec, httptest.NewRequest(http.MethodPost, PathInviteLookup, bytes.NewReader([]byte(`{bad`))))
	if badJSONRec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON status = %d, want 400", badJSONRec.Code)
	}

	// Invalid token -> 404.
	if code, out := post("bad.token"); code != http.StatusNotFound || out.Status != "invalid" {
		t.Fatalf("invalid token = (%d, %+v)", code, out)
	}

	tok, err := invites.Sign(key, invites.Payload{
		Org: "org-1", User: inviteUser, Inviter: "Alice", IssuedAt: now.Unix(), ExpiresAt: now.Add(invites.TokenTTL).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Pending before User CR exists.
	code, out := post(tok)
	if code != http.StatusOK || out.Status != "pending" || out.Email != "friend@example.com" ||
		out.Organization == nil || out.Organization.Name != "Acme" || out.InviterName != "Alice" || out.TargetPath != "/org-1/workspaces" {
		t.Fatalf("pending (no user) = (%d, %+v)", code, out)
	}

	// Expired token leaks no PII.
	h.now = func() time.Time { return now.Add(invites.TokenTTL + time.Second) }
	code, out = post(tok)
	if code != http.StatusOK || out.Status != "expired" || out.Email != "" || out.Organization != nil {
		t.Fatalf("expired = (%d, %+v)", code, out)
	}
	h.now = func() time.Time { return now }

	// Pending with User CR created by membershipindex.
	_, err = cs.TenantsV1alpha1().Users().Create(t.Context(), &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: inviteUser, Labels: map[string]string{tenancyv1alpha1.InvitedUserLabel: "true"}},
		Spec:       tenancyv1alpha1.UserSpec{Email: "friend@example.com"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := post(tok); code != http.StatusOK || out.Status != "pending" {
		t.Fatalf("pending (with user) = (%d, %+v)", code, out)
	}

	// Accepted once InvitedUserLabel is removed.
	u, _ := cs.TenantsV1alpha1().Users().Get(t.Context(), inviteUser, metav1.GetOptions{})
	delete(u.Labels, tenancyv1alpha1.InvitedUserLabel)
	_, _ = cs.TenantsV1alpha1().Users().Update(t.Context(), u, metav1.UpdateOptions{})
	if code, out := post(tok); code != http.StatusOK || out.Status != "accepted" {
		t.Fatalf("accepted = (%d, %+v)", code, out)
	}

	// Workspace token falls back to org membership when workspace membership is absent.
	wsTok, _ := invites.Sign(key, invites.Payload{
		Org: "org-1", Workspace: "ws-1", User: inviteUser, IssuedAt: now.Unix(), ExpiresAt: now.Add(invites.TokenTTL).Unix(),
	})
	if code, out := post(wsTok); code != http.StatusOK || out.Status != "accepted" || out.Workspace != nil || out.TargetPath != "/org-1/workspaces" {
		t.Fatalf("workspace fallback = (%d, %+v)", code, out)
	}

	// Revoked once membership is deleted.
	_ = cs.TenantsV1alpha1().Memberships().Delete(t.Context(), tenancyv1alpha1.MembershipName("org-1", "", inviteUser), metav1.DeleteOptions{})
	if code, out := post(tok); code != http.StatusOK || out.Status != "revoked" {
		t.Fatalf("revoked = (%d, %+v)", code, out)
	}

	// Workspace-only admin synthesizes as org "member" at org scope.
	_, _ = cs.TenantsV1alpha1().Memberships().Create(t.Context(), &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:   tenancyv1alpha1.MembershipName("org-1", "ws-1", inviteUser),
			Labels: tenancyv1alpha1.MembershipLabels("org-1", "ws-1", inviteUser),
		},
		Spec: tenancyv1alpha1.MembershipSpec{
			User: inviteUser, Organization: "org-1", Workspace: "ws-1", Scope: tenancyv1alpha1.MembershipScopeWorkspace, Role: "admin",
		},
	}, metav1.CreateOptions{})
	if code, out := post(tok); code != http.StatusOK || out.Role != "member" {
		t.Fatalf("ws-only admin at org scope = (%d, %+v), want role=member", code, out)
	}

	// Org admin with workspace token retains landing workspace.
	_ = cs.TenantsV1alpha1().Memberships().Delete(t.Context(), tenancyv1alpha1.MembershipName("org-1", "ws-1", inviteUser), metav1.DeleteOptions{})
	_, _ = cs.TenantsV1alpha1().Memberships().Create(t.Context(), &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:   tenancyv1alpha1.MembershipName("org-1", "", inviteUser),
			Labels: tenancyv1alpha1.MembershipLabels("org-1", "", inviteUser),
		},
		Spec: tenancyv1alpha1.MembershipSpec{
			User: inviteUser, Organization: "org-1", Scope: tenancyv1alpha1.MembershipScopeOrg, Role: "admin",
		},
	}, metav1.CreateOptions{})
	if code, out := post(wsTok); code != http.StatusOK || out.Workspace == nil || out.Workspace.UUID != "ws-1" || out.Role != "admin" {
		t.Fatalf("org admin with workspace token = (%d, %+v)", code, out)
	}

	// Workspace token falls back to another workspace in the same org as org member.
	_ = cs.TenantsV1alpha1().Memberships().Delete(t.Context(), tenancyv1alpha1.MembershipName("org-1", "", inviteUser), metav1.DeleteOptions{})
	_, _ = cs.TenantsV1alpha1().Memberships().Create(t.Context(), &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:   tenancyv1alpha1.MembershipName("org-1", "ws-2", inviteUser),
			Labels: tenancyv1alpha1.MembershipLabels("org-1", "ws-2", inviteUser),
		},
		Spec: tenancyv1alpha1.MembershipSpec{
			User: inviteUser, Organization: "org-1", Workspace: "ws-2", Scope: tenancyv1alpha1.MembershipScopeWorkspace, Role: "admin",
		},
	}, metav1.CreateOptions{})
	if code, out := post(wsTok); code != http.StatusOK || out.Workspace != nil || out.Role != "member" || out.TargetPath != "/org-1/workspaces" {
		t.Fatalf("ws token fallback to other ws = (%d, %+v), want org member", code, out)
	}
	_ = cs.TenantsV1alpha1().Memberships().Delete(t.Context(), tenancyv1alpha1.MembershipName("org-1", "ws-2", inviteUser), metav1.DeleteOptions{})

	// Orphan membership without User CR and without InviteEmailAnnotation returns revoked.
	orphanUser := tenancyv1alpha1.InvitedUserName("orphan@example.com")
	_, _ = cs.TenantsV1alpha1().Memberships().Create(t.Context(), &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:   tenancyv1alpha1.MembershipName("org-1", "", orphanUser),
			Labels: tenancyv1alpha1.MembershipLabels("org-1", "", orphanUser),
		},
		Spec: tenancyv1alpha1.MembershipSpec{
			User: orphanUser, Organization: "org-1", Scope: tenancyv1alpha1.MembershipScopeOrg, Role: "member",
		},
	}, metav1.CreateOptions{})
	orphanTok, _ := invites.Sign(key, invites.Payload{
		Org: "org-1", User: orphanUser, IssuedAt: now.Unix(), ExpiresAt: now.Add(invites.TokenTTL).Unix(),
	})
	if code, out := post(orphanTok); code != http.StatusOK || out.Status != "revoked" {
		t.Fatalf("orphan membership lookup = (%d, %+v), want revoked", code, out)
	}

	// Transient kcp error returns 503 unavailable, never "revoked".
	cs.PrependReactor("get", "organizations", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("kcp timeout")
	})
	if code, out := post(tok); code != http.StatusServiceUnavailable || out.Status != "unavailable" {
		t.Fatalf("transient org error = (%d, %+v), want 503 unavailable", code, out)
	}
}

func TestHandleAuthorizeForwardsValidLoginHintOnly(t *testing.T) {
	h := &Handler{
		hubExternalURL: "https://console.example.com",
		oauth2Config: &oauth2.Config{
			ClientID: "railgrid",
			Endpoint: oauth2.Endpoint{AuthURL: "https://dex.example.com/auth"},
		},
	}

	validReq := httptest.NewRequest(http.MethodGet, PathAuthorize+"?redirect_uri=https://console.example.com/auth/callback&s=s1&v=v1&login_hint=friend@example.com&force=1", nil)
	rec := httptest.NewRecorder()
	h.HandleAuthorize(rec, validReq)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if loc.Query().Get("login_hint") != "friend@example.com" || loc.Query().Get("prompt") != "login" {
		t.Fatalf("redirect query = %v", loc.Query())
	}

	badReq := httptest.NewRequest(http.MethodGet, PathAuthorize+"?redirect_uri=https://console.example.com/auth/callback&s=s1&v=v1&login_hint=not-an-email", nil)
	badRec := httptest.NewRecorder()
	h.HandleAuthorize(badRec, badReq)
	badLoc, _ := url.Parse(badRec.Header().Get("Location"))
	if badLoc.Query().Get("login_hint") != "" {
		t.Fatalf("expected invalid login_hint to be dropped, got %q", badLoc.Query().Get("login_hint"))
	}
}
