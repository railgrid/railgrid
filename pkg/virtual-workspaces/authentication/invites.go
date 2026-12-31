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
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/invites"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

const (
	maxInviteLookupBody = 4 << 10
	inviteLookupBurst   = 20
	inviteLookupRefill  = time.Second
)

type inviteLookupRequest struct {
	Token string `json:"token"`
}

// InviteLookupRef names an organization or workspace returned to /join/<token>.
type InviteLookupRef struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

// InviteLookupResponse describes the live status of a signed /join/<token> link.
type InviteLookupResponse struct {
	Status       string           `json:"status"`
	Organization *InviteLookupRef `json:"organization,omitempty"`
	Workspace    *InviteLookupRef `json:"workspace,omitempty"`
	InviterName  string           `json:"inviterName,omitempty"`
	Email        string           `json:"email,omitempty"`
	Role         string           `json:"role,omitempty"`
	TargetPath   string           `json:"targetPath,omitempty"`
}

type inviteLookupHandler struct {
	client  tenancyclient.TenantsV1alpha1Interface
	key     func(context.Context) ([]byte, error)
	limiter *ratelimit.IPRateLimiter
	trusted []netip.Prefix
	now     func() time.Time
}

func newInviteLookupHandler(client tenancyclient.TenantsV1alpha1Interface, key func(context.Context) ([]byte, error), trusted []netip.Prefix) *inviteLookupHandler {
	return &inviteLookupHandler{
		client:  client,
		key:     key,
		limiter: ratelimit.NewIPRateLimiter(inviteLookupRefill, inviteLookupBurst),
		trusted: trusted,
		now:     time.Now,
	}
}

func writeInviteLookup(w http.ResponseWriter, code int, resp InviteLookupResponse) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *inviteLookupHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if !h.limiter.Allow(deviceRateLimitKey(r, h.trusted)) {
		w.Header().Set("Retry-After", "1")
		writeInviteLookup(w, http.StatusTooManyRequests, InviteLookupResponse{Status: "rate_limited"})
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxInviteLookupBody+1))
	if err != nil || len(raw) > maxInviteLookupBody {
		writeInviteLookup(w, http.StatusBadRequest, InviteLookupResponse{Status: "invalid"})
		return
	}
	var req inviteLookupRequest
	if err := json.Unmarshal(raw, &req); err != nil || strings.TrimSpace(req.Token) == "" {
		writeInviteLookup(w, http.StatusBadRequest, InviteLookupResponse{Status: "invalid"})
		return
	}

	key, err := h.key(r.Context())
	if err != nil {
		klog.ErrorS(err, "failed to load invite signing key for lookup")
		writeInviteLookup(w, http.StatusServiceUnavailable, InviteLookupResponse{Status: "unavailable"})
		return
	}

	payload, expired, err := invites.Verify(key, strings.TrimSpace(req.Token), h.now())
	if err != nil {
		writeInviteLookup(w, http.StatusNotFound, InviteLookupResponse{Status: "invalid"})
		return
	}
	if expired {
		writeInviteLookup(w, http.StatusOK, InviteLookupResponse{Status: "expired"})
		return
	}

	org, err := h.client.Organizations().Get(r.Context(), payload.Org, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err) || (err == nil && org.DeletionTimestamp != nil):
		writeInviteLookup(w, http.StatusOK, InviteLookupResponse{Status: "revoked"})
		return
	case err != nil:
		klog.ErrorS(err, "failed to load organization for invite lookup", "org", payload.Org)
		writeInviteLookup(w, http.StatusServiceUnavailable, InviteLookupResponse{Status: "unavailable"})
		return
	}

	membership, ws, role, ok, err := h.resolveLiveMembership(r.Context(), payload.Org, payload.Workspace, payload.User)
	if err != nil {
		klog.ErrorS(err, "failed to resolve membership for invite lookup", "org", payload.Org, "workspace", payload.Workspace)
		writeInviteLookup(w, http.StatusServiceUnavailable, InviteLookupResponse{Status: "unavailable"})
		return
	}
	if !ok {
		writeInviteLookup(w, http.StatusOK, InviteLookupResponse{Status: "revoked"})
		return
	}

	status := "pending"
	email := membership.Annotations[tenancyv1alpha1.InviteEmailAnnotation]
	u, err := h.client.Users().Get(r.Context(), payload.User, metav1.GetOptions{})
	switch {
	case err == nil:
		if u.DeletionTimestamp != nil {
			writeInviteLookup(w, http.StatusOK, InviteLookupResponse{Status: "revoked"})
			return
		}
		if u.Spec.Email != "" {
			email = u.Spec.Email
		}
		if u.Labels[tenancyv1alpha1.InvitedUserLabel] != "true" {
			status = "accepted"
		}
	case apierrors.IsNotFound(err):
		if email == "" {
			// Orphan membership without a User CR or invite-email annotation.
			writeInviteLookup(w, http.StatusOK, InviteLookupResponse{Status: "revoked"})
			return
		}
		// User CR has not been created by membershipindex yet.
		status = "pending"
	default:
		klog.ErrorS(err, "failed to load user for invite lookup", "user", payload.User)
		writeInviteLookup(w, http.StatusServiceUnavailable, InviteLookupResponse{Status: "unavailable"})
		return
	}

	orgName := org.Spec.DisplayName
	if orgName == "" {
		orgName = org.Name
	}
	resp := InviteLookupResponse{
		Status:       status,
		Organization: &InviteLookupRef{UUID: org.Name, Name: orgName},
		InviterName:  payload.Inviter,
		Email:        email,
		Role:         role,
		TargetPath:   "/" + org.Name + "/workspaces",
	}
	if ws != nil {
		wsName := ws.Spec.DisplayName
		if wsName == "" {
			wsName = ws.Name
		}
		resp.Workspace = &InviteLookupRef{UUID: ws.Name, Name: wsName}
		resp.TargetPath = "/" + org.Name + "/" + ws.Name
	}
	writeInviteLookup(w, http.StatusOK, resp)
}

func (h *inviteLookupHandler) resolveLiveMembership(
	ctx context.Context,
	orgUUID, wsUUID, userName string,
) (membership *tenancyv1alpha1.Membership, ws *tenancyv1alpha1.Workspace, role string, ok bool, err error) {
	var liveWS *tenancyv1alpha1.Workspace
	if wsUUID != "" {
		fetchedWS, wsErr := h.client.Workspaces().Get(ctx, wsUUID, metav1.GetOptions{})
		switch {
		case wsErr == nil && fetchedWS.DeletionTimestamp == nil && fetchedWS.Spec.Organization == orgUUID:
			liveWS = fetchedWS
		case apierrors.IsNotFound(wsErr) || (wsErr == nil && (fetchedWS.DeletionTimestamp != nil || fetchedWS.Spec.Organization != orgUUID)):
			// Workspace removed; fall through to org membership check below.
		default:
			return nil, nil, "", false, wsErr
		}
		if liveWS != nil {
			m, mErr := h.client.Memberships().Get(ctx, tenancyv1alpha1.MembershipName(orgUUID, wsUUID, userName), metav1.GetOptions{})
			switch {
			case mErr == nil && m.DeletionTimestamp == nil:
				return m, liveWS, m.Spec.Role, true, nil
			case apierrors.IsNotFound(mErr) || (mErr == nil && m.DeletionTimestamp != nil):
				// No explicit workspace row; check org membership below.
			default:
				return nil, nil, "", false, mErr
			}
		}
	}

	orgM, orgErr := h.client.Memberships().Get(ctx, tenancyv1alpha1.MembershipName(orgUUID, "", userName), metav1.GetOptions{})
	switch {
	case orgErr == nil && orgM.DeletionTimestamp == nil:
		if orgM.Spec.Role == tenancyv1alpha1.MembershipRoleAdmin && liveWS != nil {
			return orgM, liveWS, tenancyv1alpha1.MembershipRoleAdmin, true, nil
		}
		return orgM, nil, orgM.Spec.Role, true, nil
	case apierrors.IsNotFound(orgErr) || (orgErr == nil && orgM.DeletionTimestamp != nil):
		// Fall back to workspace membership rows (always synthesized as org member).
	default:
		return nil, nil, "", false, orgErr
	}
	return h.fallbackOrgMembership(ctx, orgUUID, userName)
}

func (h *inviteLookupHandler) fallbackOrgMembership(
	ctx context.Context,
	orgUUID, userName string,
) (membership *tenancyv1alpha1.Membership, ws *tenancyv1alpha1.Workspace, role string, ok bool, err error) {
	selector := tenancyv1alpha1.MembershipOrganizationLabel + "=" + orgUUID + "," + tenancyv1alpha1.MembershipUserLabel + "=" + userName
	list, listErr := h.client.Memberships().List(ctx, metav1.ListOptions{LabelSelector: selector})
	if listErr != nil {
		return nil, nil, "", false, listErr
	}
	var wsFallback *tenancyv1alpha1.Membership
	for i := range list.Items {
		item := &list.Items[i]
		if item.DeletionTimestamp != nil || item.Spec.Organization != orgUUID || item.Spec.User != userName {
			continue
		}
		if item.Spec.Workspace == "" {
			return item, nil, item.Spec.Role, true, nil
		}
		if wsFallback == nil {
			wsFallback = item
		}
	}
	if wsFallback != nil {
		return wsFallback, nil, tenancyv1alpha1.MembershipRoleMember, true, nil
	}
	return nil, nil, "", false, nil
}
