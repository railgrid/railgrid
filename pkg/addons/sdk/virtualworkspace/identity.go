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

package virtualworkspace

import (
	"slices"
	"strings"

	"k8s.io/apiserver/pkg/authentication/user"
)

// Canonical caller identity extra attribute keys propagated on verified
// user.Info objects (from hub authentication / TokenReview or kcp-vouched
// X-Remote-Extra-* headers). These values are never taken from untrusted
// client headers.
const (
	// ExtraEmail is the verified email address of a human caller.
	ExtraEmail = "railgrid.ai/email"
	// ExtraUserID is the platform User CR name of a human caller.
	ExtraUserID = "railgrid.ai/user-id"
	// ExtraDisplayName is the human-readable display name of a caller.
	ExtraDisplayName = "railgrid.ai/display-name"
	// ExtraWorkspaceRole is the caller's effective role in the addressed
	// workspace ("admin" or "member").
	ExtraWorkspaceRole = "railgrid.ai/workspace-role"
)

const (
	serviceAccountUsernamePrefix    = "system:serviceaccount:"
	kcpServiceAccountUsernamePrefix = "system:kcp:serviceaccount:"
	serviceAccountsGroup            = "system:serviceaccounts"

	kcpClusterNameExtra  = "authentication.kcp.io/cluster-name"
	kubeClusterNameExtra = "authentication.kubernetes.io/cluster-name"
)

// CallerIdentity is the structured view of an authenticated caller, derived
// solely from verified user.Info fields and canonical extras.
type CallerIdentity struct {
	Username         string   `json:"username,omitempty"`
	UID              string   `json:"uid,omitempty"`
	Email            string   `json:"email,omitempty"`
	UserID           string   `json:"userId,omitempty"`
	DisplayName      string   `json:"displayName,omitempty"`
	WorkspaceRole    string   `json:"workspaceRole,omitempty"`
	Groups           []string `json:"groups,omitempty"`
	IsServiceAccount bool     `json:"isServiceAccount"`
}

// IdentityExtras holds the canonical Railgrid identity extra attributes to
// attach to an authenticated user.Info.
type IdentityExtras struct {
	Email         string
	UserID        string
	DisplayName   string
	WorkspaceRole string
}

// ExtraValue returns the first non-empty trimmed value for key in who's extra
// attributes. It checks an exact key match first and falls back to a
// case-insensitive match. Returns "" when who is nil or the key is absent.
func ExtraValue(who user.Info, key string) string {
	if who == nil || key == "" {
		return ""
	}
	extra := who.GetExtra()
	if len(extra) == 0 {
		return ""
	}
	if v := firstNonEmpty(extra[key]); v != "" {
		return v
	}
	var matchedKey string
	for k := range extra {
		if strings.EqualFold(k, key) && (matchedKey == "" || k < matchedKey) {
			matchedKey = k
		}
	}
	if matchedKey == "" {
		return ""
	}
	return firstNonEmpty(extra[matchedKey])
}

func firstNonEmpty(values []string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// IsServiceAccount reports whether who is a Kubernetes or kcp ServiceAccount.
func IsServiceAccount(who user.Info) bool {
	if who == nil {
		return false
	}
	name := who.GetName()
	if strings.HasPrefix(name, serviceAccountUsernamePrefix) || strings.HasPrefix(name, kcpServiceAccountUsernamePrefix) {
		return true
	}
	return slices.Contains(who.GetGroups(), serviceAccountsGroup)
}

// CallerIdentityFrom projects a verified user.Info into a CallerIdentity.
// When ExtraEmail is absent on a non-ServiceAccount caller whose verified
// username uses Railgrid's OIDC email format ("railgrid:<email>"), Email falls
// back to that verified address.
func CallerIdentityFrom(who user.Info) CallerIdentity {
	if who == nil {
		return CallerIdentity{}
	}
	isSA := IsServiceAccount(who)
	email := ExtraValue(who, ExtraEmail)
	if email == "" && !isSA {
		email = emailFromUsername(who.GetName())
	}
	return CallerIdentity{
		Username:         who.GetName(),
		UID:              who.GetUID(),
		Email:            email,
		UserID:           ExtraValue(who, ExtraUserID),
		DisplayName:      ExtraValue(who, ExtraDisplayName),
		WorkspaceRole:    ExtraValue(who, ExtraWorkspaceRole),
		Groups:           slices.Clone(who.GetGroups()),
		IsServiceAccount: isSA,
	}
}

// emailFromUsername extracts <email> from a verified kcp OIDC username
// ("railgrid:<email>"), rejecting static-token identities
// ("railgrid:static:<hash>") and non-email strings.
func emailFromUsername(name string) string {
	rest, ok := strings.CutPrefix(name, "railgrid:")
	if !ok || strings.HasPrefix(rest, "static:") {
		return ""
	}
	if strings.Count(rest, "@") != 1 || strings.ContainsAny(rest, " \t\r\n:/") {
		return ""
	}
	local, domain, ok := strings.Cut(rest, "@")
	if !ok || local == "" || domain == "" || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return ""
	}
	return rest
}

// CloneUserInfo returns a deep copy of who as a *user.DefaultInfo so callers
// cannot mutate shared or cached user.Info instances. Returns nil when who is
// nil.
func CloneUserInfo(who user.Info) *user.DefaultInfo {
	if who == nil {
		return nil
	}
	var extra map[string][]string
	if src := who.GetExtra(); len(src) > 0 {
		extra = make(map[string][]string, len(src))
		for k, v := range src {
			extra[k] = slices.Clone(v)
		}
	}
	return &user.DefaultInfo{
		Name:   who.GetName(),
		UID:    who.GetUID(),
		Groups: slices.Clone(who.GetGroups()),
		Extra:  extra,
	}
}

// WithIdentityExtras returns a cloned user.Info with canonical Railgrid
// identity extras updated from extras. Non-empty fields set their canonical
// extra key (removing any case-variant duplicate); empty fields clear any
// prior value for that canonical extra key so stale attributes (such as a
// previous workspace's railgrid.ai/workspace-role) never leak across scopes.
// Existing unrelated extras are preserved faithfully and who is never mutated.
func WithIdentityExtras(who user.Info, extras IdentityExtras) user.Info {
	if who == nil {
		return nil
	}
	cloned := CloneUserInfo(who)
	setOrClear := func(key, value string) {
		value = strings.TrimSpace(value)
		for existing := range cloned.Extra {
			if strings.EqualFold(existing, key) {
				delete(cloned.Extra, existing)
			}
		}
		if value == "" {
			return
		}
		if cloned.Extra == nil {
			cloned.Extra = map[string][]string{}
		}
		cloned.Extra[key] = []string{value}
	}
	setOrClear(ExtraEmail, extras.Email)
	setOrClear(ExtraUserID, extras.UserID)
	setOrClear(ExtraDisplayName, extras.DisplayName)
	setOrClear(ExtraWorkspaceRole, extras.WorkspaceRole)
	return cloned
}

// ServiceAccountCluster extracts the verified origin logical cluster,
// namespace, and ServiceAccount name from a kcp-authenticated ServiceAccount
// user.Info.
//
// It accepts both cross-cluster kcp usernames
// ("system:kcp:serviceaccount:<cluster>:<namespace>:<name>") and local
// ServiceAccount usernames ("system:serviceaccount:<namespace>:<name>") that
// carry a single verified kcp/Kubernetes cluster-name extra. If both cluster
// extra keys are present they must agree.
func ServiceAccountCluster(who user.Info) (cluster, namespace, name string, ok bool) {
	if who == nil {
		return "", "", "", false
	}
	username := who.GetName()
	if rest, found := strings.CutPrefix(username, kcpServiceAccountUsernamePrefix); found {
		parts := strings.Split(rest, ":")
		if len(parts) != 3 || !IsClusterID(parts[0]) || parts[1] == "" || parts[2] == "" {
			return "", "", "", false
		}
		return parts[0], parts[1], parts[2], true
	}
	rest, found := strings.CutPrefix(username, serviceAccountUsernamePrefix)
	if !found {
		return "", "", "", false
	}
	parts := strings.Split(rest, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	extra := who.GetExtra()
	kcpClusters := extra[kcpClusterNameExtra]
	kubeClusters := extra[kubeClusterNameExtra]
	if len(kcpClusters) > 1 || len(kubeClusters) > 1 {
		return "", "", "", false
	}
	var resolved string
	if len(kcpClusters) == 1 {
		resolved = strings.TrimSpace(kcpClusters[0])
	}
	if len(kubeClusters) == 1 {
		kubeCluster := strings.TrimSpace(kubeClusters[0])
		if resolved != "" && kubeCluster != "" && resolved != kubeCluster {
			return "", "", "", false
		}
		if resolved == "" {
			resolved = kubeCluster
		}
	}
	if !IsClusterID(resolved) {
		return "", "", "", false
	}
	return resolved, parts[0], parts[1], true
}
