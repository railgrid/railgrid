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

package tenancy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/invites"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/notifications"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

const (
	// InviteSubresource mints a fresh /join/<token> URL for a pending
	// membership and optionally queues a member.invited notification webhook.
	InviteSubresource = "invite"

	maxInviteRequest      = 4 << 10
	defaultResendCooldown = time.Minute
	maxResendEntries      = 4096
)

// InviteRequest is the optional JSON body for POST .../memberships/<user>/invite.
type InviteRequest struct {
	// Notify queues a member.invited webhook event (resend=false) when
	// notifications are configured.
	Notify bool `json:"notify,omitempty"`
	// Resend explicitly resends member.invited (resend=true), enforcing the
	// per-target cooldown and returning 503 if notifications are unconfigured.
	Resend bool `json:"resend,omitempty"`
	// Workspace optionally sets the landing workspace for an org-level invite
	// link (e.g. when a single workspace was granted alongside the org invite).
	Workspace string `json:"workspace,omitempty"`
}

// InviteResponse is returned by POST .../memberships/<user>/invite.
type InviteResponse struct {
	JoinURL     string `json:"joinUrl"`
	ExpiresAt   string `json:"expiresAt"`
	EmailQueued bool   `json:"emailQueued"`
}

// WithInvites enables /join/<token> invite link minting and optional outbound
// member.invited webhook dispatch.
func (m *Manager) WithInvites(portalURL string, key func(context.Context) ([]byte, error), notifier *notifications.Dispatcher) *Manager {
	if trimmed := strings.TrimRight(strings.TrimSpace(portalURL), "/"); trimmed != "" {
		m.portalURL = trimmed
	}
	m.inviteKey = key
	m.notifier = notifier
	if m.resendCooldown <= 0 {
		m.resendCooldown = defaultResendCooldown
	}
	if m.resendLast == nil {
		m.resendLast = map[string]time.Time{}
	}
	if m.inviteOrgLimiter == nil {
		m.inviteOrgLimiter = ratelimit.NewIPRateLimiter(2*time.Second, 30)
	}
	return m
}

func (m *Manager) currentTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Manager) reserveInviteCooldown(key string) (allowed bool, remaining time.Duration, rollback func()) {
	cooldown := m.resendCooldown
	if cooldown <= 0 {
		cooldown = defaultResendCooldown
	}
	now := m.currentTime()
	m.resendMu.Lock()
	defer m.resendMu.Unlock()
	if m.resendLast == nil {
		m.resendLast = map[string]time.Time{}
	}
	if last, ok := m.resendLast[key]; ok {
		rem := cooldown - now.Sub(last)
		if rem > 0 {
			return false, rem, func() {}
		}
	}
	prev, hadPrev := m.resendLast[key]
	if len(m.resendLast) >= maxResendEntries {
		for k, ts := range m.resendLast {
			if now.Sub(ts) >= cooldown {
				delete(m.resendLast, k)
			}
		}
		if len(m.resendLast) >= maxResendEntries {
			var oldestKey string
			var oldestTime time.Time
			for k, ts := range m.resendLast {
				if oldestKey == "" || ts.Before(oldestTime) {
					oldestKey, oldestTime = k, ts
				}
			}
			delete(m.resendLast, oldestKey)
		}
	}
	m.resendLast[key] = now
	return true, 0, func() {
		m.resendMu.Lock()
		defer m.resendMu.Unlock()
		// Only roll back if no newer call overwrote our reservation.
		if cur, ok := m.resendLast[key]; ok && cur.Equal(now) {
			if hadPrev {
				m.resendLast[key] = prev
			} else {
				delete(m.resendLast, key)
			}
		}
	}
}

func actorFromRequest(req *resource.Request) notifications.ActorRef {
	name := strings.TrimSpace(req.DisplayName)
	email := strings.TrimSpace(req.Email)
	if name == "" {
		name = email
	}
	return notifications.ActorRef{Name: name, Email: email}
}

func (m *Manager) mintAndMaybeNotifyInvite(
	ctx context.Context,
	org *tenancyv1alpha1.Organization,
	ws *tenancyv1alpha1.Workspace,
	targetUser, email, role string,
	actor notifications.ActorRef,
	notify, resend bool,
) (joinURL string, expiresAt time.Time, emailQueued bool, err error) {
	if m.inviteKey == nil || m.portalURL == "" {
		return "", time.Time{}, false, apierrors.NewServiceUnavailable("invite links are not available on this platform")
	}
	key, err := m.inviteKey(ctx)
	if err != nil {
		klog.ErrorS(err, "failed to load invite signing key")
		return "", time.Time{}, false, apierrors.NewServiceUnavailable("invite links are temporarily unavailable")
	}
	now := m.currentTime().UTC()
	expiresAt = now.Add(invites.TokenTTL)
	wsUUID := ""
	if ws != nil {
		wsUUID = ws.Name
	}
	token, err := invites.Sign(key, invites.Payload{
		Org:       org.Name,
		Workspace: wsUUID,
		User:      targetUser,
		Inviter:   actor.Name,
		IssuedAt:  now.Unix(),
		ExpiresAt: expiresAt.Unix(),
	})
	if err != nil {
		return "", time.Time{}, false, err
	}
	joinURL = strings.TrimRight(m.portalURL, "/") + "/join/" + token

	if !notify && !resend {
		return joinURL, expiresAt, false, nil
	}
	if !m.notifier.Enabled() {
		if resend {
			return "", time.Time{}, false, apierrors.NewServiceUnavailable("outbound invite notifications are not configured")
		}
		return joinURL, expiresAt, false, nil
	}
	// Atomically check-and-reserve per-target cooldown so concurrent resends
	// cannot race past the 1/min limit; roll back if org limiter or queue drops.
	cooldownKey := org.Name + "/" + targetUser
	allowed, remaining, rollback := m.reserveInviteCooldown(cooldownKey)
	if !allowed {
		if resend {
			return "", time.Time{}, false, apierrors.NewTooManyRequests("please wait before resending this invite", int(math.Ceil(remaining.Seconds())))
		}
		return joinURL, expiresAt, false, nil
	}
	if m.inviteOrgLimiter != nil && !m.inviteOrgLimiter.Allow(org.Name) {
		rollback()
		if resend {
			return "", time.Time{}, false, apierrors.NewTooManyRequests("too many invite emails sent for this organization; please wait a moment", 2)
		}
		return joinURL, expiresAt, false, nil
	}
	var wsRef *notifications.NamedRef
	if ws != nil {
		wsName := ws.Spec.DisplayName
		if wsName == "" {
			wsName = ws.Name
		}
		wsRef = &notifications.NamedRef{UUID: ws.Name, Name: wsName}
	}
	orgName := org.Spec.DisplayName
	if orgName == "" {
		orgName = org.Name
	}
	emailQueued = m.notifier.Emit(notifications.Event{
		Type:       notifications.EventMemberInvited,
		OccurredAt: now,
		Data: notifications.MemberInvitedData{
			Email:        email,
			Role:         role,
			Organization: notifications.NamedRef{UUID: org.Name, Name: orgName},
			Workspace:    wsRef,
			InvitedBy:    actor,
			JoinURL:      joinURL,
			ExpiresAt:    expiresAt,
			Resend:       resend,
		},
	})
	if !emailQueued {
		rollback()
	}
	return joinURL, expiresAt, emailQueued, nil
}

type membershipInvite struct {
	mgr *Manager
}

var _ rest.Connecter = &membershipInvite{}

func (*membershipInvite) New() runtime.Object                               { return &tenancyv1alpha1.Membership{} }
func (*membershipInvite) Destroy()                                          {}
func (*membershipInvite) ConnectMethods() []string                          { return []string{http.MethodPost} }
func (*membershipInvite) NewConnectOptions() (runtime.Object, bool, string) { return nil, false, "" }

func (h *membershipInvite) resolveTargetForInvite(
	ctx context.Context,
	sc resource.Scope,
	bodyWorkspace string,
	targetUser string,
) (ws *tenancyv1alpha1.Workspace, email, role string, err error) {
	// Check membership in sc.Org BEFORE calling Users().Get so an org admin
	// cannot probe whether an arbitrary User CR (or InvitedUserName hash) in
	// another organization has already signed in.
	stored, err := h.mgr.storedMemberships(ctx, sc.Org, "")
	if err != nil {
		return nil, "", "", err
	}
	var orgRole string
	wsRoles := map[string]string{}
	for _, item := range stored {
		if item.Spec.User != targetUser {
			continue
		}
		if email == "" {
			if a := item.Annotations[tenancyv1alpha1.InviteEmailAnnotation]; a != "" {
				email = a
			}
		}
		if item.Spec.Workspace == "" {
			orgRole = item.Spec.Role
		} else {
			wsRoles[item.Spec.Workspace] = item.Spec.Role
		}
	}
	if orgRole == "" && len(wsRoles) == 0 {
		return nil, "", "", apierrors.NewNotFound(membershipsResource, targetUser)
	}

	targetWS := sc.Workspace
	if targetWS == "" {
		targetWS = bodyWorkspace
	} else if bodyWorkspace != "" && bodyWorkspace != sc.Workspace {
		return nil, "", "", apierrors.NewBadRequest("workspace in body must match URL scope")
	}

	if targetWS != "" {
		if kcp.IsAddonWorkspace(targetWS) {
			return nil, "", "", apierrors.NewBadRequest("add-on workspaces do not support invite links")
		}
		ws, err = h.mgr.storedWorkspace(ctx, sc.Org, targetWS)
		if err != nil {
			return nil, "", "", err
		}
		if explicit, ok := wsRoles[targetWS]; ok {
			role = explicit
		} else if orgRole == tenancyv1alpha1.MembershipRoleAdmin {
			role = tenancyv1alpha1.MembershipRoleAdmin
		} else if sc.Workspace != "" {
			return nil, "", "", apierrors.NewNotFound(membershipsResource, targetUser)
		} else {
			return nil, "", "", apierrors.NewBadRequest("this member does not have access to that workspace")
		}
	} else {
		if orgRole != "" {
			role = orgRole
		} else {
			role = tenancyv1alpha1.MembershipRoleMember
		}
	}

	// Fail closed on User lookup: never mint an invite link for an already-adopted
	// user if the Users API is transiently unavailable.
	u, err := h.mgr.client.Users().Get(ctx, targetUser, metav1.GetOptions{})
	switch {
	case err == nil:
		if u.DeletionTimestamp != nil {
			return nil, "", "", apierrors.NewNotFound(membershipsResource, targetUser)
		}
		if u.Labels[tenancyv1alpha1.InvitedUserLabel] != "true" {
			return nil, "", "", apierrors.NewConflict(membershipsResource, targetUser, errors.New("this member has already signed in"))
		}
		if u.Spec.Email != "" {
			email = u.Spec.Email
		}
	case apierrors.IsNotFound(err):
		// Pending User CR has not been created by membershipindex yet.
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return nil, "", "", apierrors.NewNotFound(membershipsResource, targetUser)
	default:
		klog.ErrorS(err, "failed to read target user for invite", "user", targetUser)
		return nil, "", "", apierrors.NewServiceUnavailable("unable to verify invitation status right now")
	}

	if email == "" {
		return nil, "", "", apierrors.NewConflict(membershipsResource, targetUser, errors.New("this invitation has no email address"))
	}
	return ws, email, role, nil
}

func (h *membershipInvite) Connect(ctx context.Context, name string, _ runtime.Object, _ rest.Responder) (http.Handler, error) {
	req, err := h.mgr.begin(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireMembershipScope(req); err != nil {
		return nil, err
	}
	if roleInScope(req) != tenancyv1alpha1.MembershipRoleAdmin {
		return nil, resource.Forbidden(membershipsResource, name, "only an admin may manage invite links")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body InviteRequest
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxInviteRequest+1))
		if err != nil {
			writeInviteStatus(w, http.StatusBadRequest, "", nil, "failed to read request body")
			return
		}
		if len(raw) > maxInviteRequest {
			writeInviteStatus(w, http.StatusRequestEntityTooLarge, "", nil, "request body too large")
			return
		}
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
			if err := json.Unmarshal([]byte(trimmed), &body); err != nil {
				writeInviteStatus(w, http.StatusBadRequest, "", nil, "invalid JSON request body")
				return
			}
		}

		org, err := h.mgr.liveOrganization(r.Context(), req.Scope.Org)
		if err != nil {
			writeInviteAPIError(w, err)
			return
		}
		if org.Spec.Personal {
			writeInviteStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, nil, "a personal organization cannot have invite links")
			return
		}
		ws, email, role, err := h.resolveTargetForInvite(r.Context(), req.Scope, body.Workspace, name)
		if err != nil {
			writeInviteAPIError(w, err)
			return
		}
		joinURL, expiresAt, queued, err := h.mgr.mintAndMaybeNotifyInvite(
			r.Context(), org, ws, name, email, role, actorFromRequest(req), body.Notify, body.Resend,
		)
		if err != nil {
			writeInviteAPIError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(InviteResponse{
			JoinURL:     joinURL,
			ExpiresAt:   expiresAt.UTC().Format(time.RFC3339),
			EmailQueued: queued,
		})
	}), nil
}

func (m *Manager) maybeEmitCreatedInvite(
	ctx context.Context,
	org *tenancyv1alpha1.Organization,
	ws *tenancyv1alpha1.Workspace,
	targetUser, email, role string,
	actor notifications.ActorRef,
) {
	if !m.notifier.Enabled() || m.inviteKey == nil || email == "" {
		return
	}
	if ws != nil && kcp.IsAddonWorkspace(ws.Name) {
		return
	}
	if _, _, _, err := m.mintAndMaybeNotifyInvite(ctx, org, ws, targetUser, email, role, actor, true, false); err != nil {
		wsName := ""
		if ws != nil {
			wsName = ws.Name
		}
		klog.Warningf("invite notification failed for %s/%s/%s: %v", org.Name, wsName, targetUser, err)
	}
}

func writeInviteAPIError(w http.ResponseWriter, err error) {
	var se apierrors.APIStatus
	if errors.As(err, &se) {
		st := se.Status()
		code := int(st.Code)
		if code >= 400 && code < 500 || code == http.StatusServiceUnavailable {
			writeInviteStatus(w, code, st.Reason, st.Details, st.Message)
			return
		}
	}
	klog.ErrorS(err, "invite endpoint failed")
	writeInviteStatus(w, http.StatusInternalServerError, metav1.StatusReasonInternalError, nil, "internal server error")
}

func writeInviteStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, details *metav1.StatusDetails, message string) {
	if details != nil && details.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(int64(details.RetryAfterSeconds), 10))
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure,
		Reason:   reason,
		Details:  details,
		Code:     int32(code),
		Message:  message,
	})
}
