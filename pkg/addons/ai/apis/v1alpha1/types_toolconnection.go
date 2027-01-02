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

package v1alpha1

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/textproto"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// ToolConnectionType is the kind of tool source.
//
// +kubebuilder:validation:Enum=mcp;http;github;websearch
type ToolConnectionType string

const (
	// ToolConnectionMCP is an MCP server at spec.url.
	ToolConnectionMCP ToolConnectionType = "mcp"
	// ToolConnectionHTTP is an HTTP API at spec.url.
	ToolConnectionHTTP ToolConnectionType = "http"
	// ToolConnectionGitHub is GitHub, as the account of the token in
	// spec.secretRef.
	ToolConnectionGitHub ToolConnectionType = "github"
	// ToolConnectionWebSearch is web search: a search API, its key in
	// spec.secretRef, or a self-hosted one at spec.url.
	ToolConnectionWebSearch ToolConnectionType = "websearch"
)

// ToolConnectionAuthMode says how the connection authenticates.
//
// +kubebuilder:validation:Enum=none;bearer;oauth
type ToolConnectionAuthMode string

const (
	// ToolConnectionAuthNone sends no Authentication header (or relies on
	// explicit spec.headers).
	ToolConnectionAuthNone ToolConnectionAuthMode = "none"
	// ToolConnectionAuthBearer sends Authorization: Bearer <token> from the
	// Secret (or the raw API key for WebSearch / GitHub PAT).
	ToolConnectionAuthBearer ToolConnectionAuthMode = "bearer"
	// ToolConnectionAuthOAuth uses OAuth 2.1 + PKCE with proactive refresh.
	ToolConnectionAuthOAuth ToolConnectionAuthMode = "oauth"
)

// ToolConnectionOAuthScope controls whether OAuth tokens are shared with the
// workspace or isolated per signed-in user.
//
// +kubebuilder:validation:Enum=workspace;user
type ToolConnectionOAuthScope string

const (
	// ToolConnectionOAuthScopeWorkspace stores one OAuth token on
	// spec.secretRef shared by workspace members and unattended runs.
	ToolConnectionOAuthScopeWorkspace ToolConnectionOAuthScope = "workspace"
	// ToolConnectionOAuthScopeUser stores an OAuth grant per signed-in user in
	// a dedicated Secret owned by this ToolConnection.
	ToolConnectionOAuthScopeUser ToolConnectionOAuthScope = "user"
)

// Well-known Secret keys and metadata for ToolConnections.
const (
	// SecretKeyToken is the default Secret entry holding a bearer or OAuth
	// access token (or API key).
	SecretKeyToken = "token"
	// SecretKeyRefreshToken is the OAuth refresh token entry.
	SecretKeyRefreshToken = "refresh_token"
	// SecretKeyExpiry is the RFC3339 access token expiry timestamp entry.
	SecretKeyExpiry = "expiry"
	// SecretKeyRefreshAfter is the RFC3339 earliest time the controller should
	// proactively refresh an access token (bounded by its lifetime).
	SecretKeyRefreshAfter = "refresh_after"
	// SecretKeyClientSecret is the default Secret entry holding an optional
	// OAuth client_secret.
	SecretKeyClientSecret = "client_secret"

	// LabelToolConnection marks OAuth Secrets with a valid Kubernetes label
	// representation (<= 63 chars) of the owning ToolConnection's name.
	LabelToolConnection = "ai.railgrid.ai/toolconnection"
	// AnnotationToolConnection records the exact full ToolConnection name
	// (up to 253 chars) on OAuth Secrets so long connection names round-trip cleanly.
	AnnotationToolConnection = "ai.railgrid.ai/toolconnection"
	// LabelOAuthScope marks an OAuth Secret with its scope (user).
	LabelOAuthScope = "ai.railgrid.ai/oauth-scope"
	// AnnotationOAuthActor records the user identity on a user-scoped OAuth
	// Secret.
	AnnotationOAuthActor = "ai.railgrid.ai/oauth-actor"
	// AnnotationOAuthRefreshError records a permanent OAuth refresh failure so
	// the controller does not hot-loop and can surface an actionable error.
	AnnotationOAuthRefreshError = "ai.railgrid.ai/oauth-refresh-error"
)

// ToolConnection is an external tool source an assistant may be granted: an
// MCP server, an HTTP API, GitHub or web search, plus its authentication mode
// (none, bearer, or OAuth 2.1) and optional custom HTTP headers.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=railgrid,shortName=toolconn
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Auth",type=string,JSONPath=`.spec.auth.mode`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.spec.url`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type ToolConnection struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ToolConnectionSpec   `json:"spec"`
	Status ToolConnectionStatus `json:"status,omitempty"`
}

// ToolConnectionBearerAuth configures static bearer or API key authentication.
type ToolConnectionBearerAuth struct {
	// SecretKey is the entry in spec.secretRef holding the credential. Empty
	// defaults to "token".
	// +optional
	// +kubebuilder:validation:MaxLength=253
	SecretKey string `json:"secretKey,omitempty"`
}

// ToolConnectionOAuthAuth configures Remote MCP OAuth 2.1 + PKCE and refresh.
type ToolConnectionOAuthAuth struct {
	// Scope controls whether one OAuth grant is shared across the workspace
	// or stored per signed-in user.
	// +required
	Scope ToolConnectionOAuthScope `json:"scope"`

	// AuthorizationEndpoint is the OAuth 2.1 authorization URL.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^\s]+$`
	AuthorizationEndpoint string `json:"authorizationEndpoint"`

	// TokenEndpoint is the OAuth 2.1 token URL.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^\s]+$`
	TokenEndpoint string `json:"tokenEndpoint"`

	// Resource is the RFC 8707 protected resource identifier. Empty defaults to
	// spec.url.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	Resource string `json:"resource,omitempty"`

	// Scopes are the OAuth scopes requested during authorization.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	Scopes []string `json:"scopes,omitempty"`

	// ClientID is the public or confidential OAuth client identifier (manual
	// or registered via Dynamic Client Registration).
	// +optional
	// +kubebuilder:validation:MaxLength=512
	ClientID string `json:"clientID,omitempty"`

	// ClientSecretKey is the entry in spec.secretRef holding an optional
	// confidential client_secret.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	ClientSecretKey string `json:"clientSecretKey,omitempty"`
}

// ToolConnectionAuthSpec explicitly declares how the connection authenticates.
type ToolConnectionAuthSpec struct {
	// Mode is "none", "bearer", or "oauth".
	// +required
	Mode ToolConnectionAuthMode `json:"mode"`

	// Bearer configures the Secret entry when mode is "bearer".
	// +optional
	Bearer *ToolConnectionBearerAuth `json:"bearer,omitempty"`

	// OAuth configures OAuth 2.1 discovery, PKCE, and refresh when mode is
	// "oauth".
	// +optional
	OAuth *ToolConnectionOAuthAuth `json:"oauth,omitempty"`
}

// ToolConnectionHeader is a custom HTTP header attached to requests for mcp or
// http connections, sourced either inline or from spec.secretRef.
//
// +kubebuilder:validation:XValidation:rule="(has(self.value) && size(self.value) > 0) != (has(self.secretKey) && size(self.secretKey) > 0)",message="header must set exactly one of value or secretKey"
type ToolConnectionHeader struct {
	// Name is the HTTP header name.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9!#$%&'*+.^_|~-]+$`
	Name string `json:"name"`

	// Value is an inline non-sensitive header value. Mutually exclusive with
	// secretKey.
	// +optional
	// +kubebuilder:validation:MaxLength=4096
	Value string `json:"value,omitempty"`

	// SecretKey is the entry in spec.secretRef holding a sensitive header
	// value. Mutually exclusive with value.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	SecretKey string `json:"secretKey,omitempty"`
}

// ToolConnectionSpec is the source, its authentication, and optional headers.
//
// +kubebuilder:validation:XValidation:rule="!(self.type in ['mcp', 'http']) || (has(self.url) && size(self.url) > 0)",message="spec.url is required for an mcp or http connection"
// +kubebuilder:validation:XValidation:rule="self.type != 'github' || self.auth.mode in ['bearer', 'oauth']",message="a github connection needs bearer or oauth authentication"
// +kubebuilder:validation:XValidation:rule="self.auth.mode != 'bearer' || has(self.secretRef)",message="bearer authentication requires spec.secretRef"
// +kubebuilder:validation:XValidation:rule="self.auth.mode != 'oauth' || has(self.auth.oauth)",message="oauth authentication requires spec.auth.oauth"
// +kubebuilder:validation:XValidation:rule="self.auth.mode != 'oauth' || !has(self.auth.oauth) || self.auth.oauth.scope != 'workspace' || has(self.secretRef)",message="workspace-scoped oauth requires spec.secretRef"
// +kubebuilder:validation:XValidation:rule="!(self.auth.mode == 'oauth' && has(self.auth.oauth) && has(self.auth.oauth.clientSecretKey) && size(self.auth.oauth.clientSecretKey) > 0) || has(self.secretRef)",message="spec.auth.oauth.clientSecretKey requires spec.secretRef"
// +kubebuilder:validation:XValidation:rule="!has(self.headers) || !self.headers.exists(h, has(h.secretKey) && size(h.secretKey) > 0) || has(self.secretRef)",message="secret-backed headers require spec.secretRef"
type ToolConnectionSpec struct {
	// Type is the kind of tool source.
	// +required
	Type ToolConnectionType `json:"type"`

	// DisplayName is how the connection is shown. Empty shows the name.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName,omitempty"`

	// URL is the endpoint of an mcp, http, custom github, or self-hosted
	// websearch connection.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^(https?://[^\s]+)?$`
	URL string `json:"url,omitempty"`

	// Auth configures how this connection authenticates.
	// +required
	Auth ToolConnectionAuthSpec `json:"auth"`

	// Headers attaches custom HTTP headers to outbound mcp or http requests.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Headers []ToolConnectionHeader `json:"headers,omitempty"`

	// SecretRef names the Secret in namespace "default" (labelled
	// railgrid.ai/owner=ai) holding bearer credentials, workspace OAuth tokens,
	// optional OAuth client secrets, or secret-backed header values.
	// +optional
	SecretRef *LocalObjectReference `json:"secretRef,omitempty"`
}

// BearerSecretKey is the Secret entry read for bearer authentication, or
// SecretKeyToken by default.
func (s ToolConnectionSpec) BearerSecretKey() string {
	if s.Auth.Bearer != nil && s.Auth.Bearer.SecretKey != "" {
		return s.Auth.Bearer.SecretKey
	}
	return SecretKeyToken
}

// IsOAuth reports whether this connection uses OAuth 2.1.
func (s ToolConnectionSpec) IsOAuth() bool {
	return s.Auth.Mode == ToolConnectionAuthOAuth && s.Auth.OAuth != nil
}

// IsUserScopedOAuth reports whether this connection uses per-user OAuth grants.
func (s ToolConnectionSpec) IsUserScopedOAuth() bool {
	return s.IsOAuth() && s.Auth.OAuth.Scope == ToolConnectionOAuthScopeUser
}

// IsWorkspaceScopedOAuth reports whether this connection uses a workspace-shared OAuth grant.
func (s ToolConnectionSpec) IsWorkspaceScopedOAuth() bool {
	return s.IsOAuth() && s.Auth.OAuth.Scope == ToolConnectionOAuthScopeWorkspace
}

// OAuthResource returns the RFC 8707 resource indicator (spec.auth.oauth.resource,
// falling back to spec.url).
func (s ToolConnectionSpec) OAuthResource() string {
	if s.Auth.OAuth != nil && strings.TrimSpace(s.Auth.OAuth.Resource) != "" {
		return strings.TrimSpace(s.Auth.OAuth.Resource)
	}
	return strings.TrimSpace(s.URL)
}

// ToolConnectionLabelValue returns a valid Kubernetes label value (<= 63
// chars) representing name deterministically.
func ToolConnectionLabelValue(name string) string {
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	suffix := "-" + hex.EncodeToString(sum[:])[:12]
	prefix := strings.TrimRight(name[:63-len(suffix)], "-._")
	if prefix == "" {
		prefix = "tc"
	}
	return prefix + suffix
}

// SecretToolConnectionName returns the full ToolConnection name recorded on sec.
func SecretToolConnectionName(sec *corev1.Secret) string {
	if sec == nil {
		return ""
	}
	if full := strings.TrimSpace(sec.Annotations[AnnotationToolConnection]); full != "" {
		return full
	}
	return strings.TrimSpace(sec.Labels[LabelToolConnection])
}

// SecretOwnedByOtherResource reports whether sec carries any OwnerReference that
// does not belong to the named ToolConnection (for example, a ModelProvider Secret).
func SecretOwnedByOtherResource(sec *corev1.Secret, tcName string, tcUID types.UID) bool {
	if sec == nil {
		return false
	}
	for _, ref := range sec.OwnerReferences {
		if ref.Kind != "ToolConnection" || ref.Name != tcName {
			return true
		}
		if tcUID != "" && ref.UID != "" && ref.UID != tcUID {
			return true
		}
	}
	return false
}

// SecretAllowedForModelProvider reports whether sec may be used as the
// credential Secret for the named ModelProvider. It rejects ToolConnection
// Secrets (including per-user OAuth Secrets) and Secrets owned by another
// object of the ai add-on: another ModelProvider, a ToolConnection, or
// anything else of ai.railgrid.ai.
//
// An owner outside ai.railgrid.ai is allowed: that is a Secret something
// else writes for the provider to read, such as the key Switchboard's
// Request keeps in switchboard-ai for the seeded ModelProvider railgrid.
func SecretAllowedForModelProvider(sec *corev1.Secret, providerName string, providerUID types.UID) error {
	if sec == nil {
		return fmt.Errorf("secret is missing")
	}
	if sec.Labels[LabelOAuthScope] != "" {
		return fmt.Errorf("secret %q is an OAuth Secret and cannot be used by model provider %q", sec.Name, providerName)
	}
	if tcName := SecretToolConnectionName(sec); tcName != "" {
		return fmt.Errorf("secret %q belongs to tool connection %q and cannot be used by model provider %q", sec.Name, tcName, providerName)
	}
	for _, ref := range sec.OwnerReferences {
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err != nil || gv.Group != GroupName {
			continue
		}
		switch {
		case ref.Kind == "ToolConnection":
			return fmt.Errorf("secret %q belongs to tool connection %q and cannot be used by model provider %q", sec.Name, ref.Name, providerName)
		case ref.Kind != "ModelProvider":
			return fmt.Errorf("secret %q is owned by %s %q and cannot be used by model provider %q", sec.Name, ref.Kind, ref.Name, providerName)
		case ref.Name != providerName:
			return fmt.Errorf("secret %q is owned by another model provider", sec.Name)
		case providerUID != "" && ref.UID != "" && ref.UID != providerUID:
			return fmt.Errorf("secret %q is owned by another model provider", sec.Name)
		}
	}
	return nil
}

// UserOAuthSecretName returns the deterministic Secret name in SecretNamespace
// for a user-scoped OAuth grant of connName + actor.
func UserOAuthSecretName(connName, actor string) string {
	sum := sha256.Sum256([]byte(connName + "\x00" + actor))
	suffix := "-oauth-" + hex.EncodeToString(sum[:])[:12]
	maxPrefix := 253 - len(suffix)
	prefix := connName
	if len(prefix) > maxPrefix {
		prefix = prefix[:maxPrefix]
	}
	return strings.TrimRight(prefix, "-.") + suffix
}

var forbiddenHeaders = map[string]bool{
	"Host":                true,
	"Content-Length":      true,
	"Transfer-Encoding":   true,
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Proxy-Connection":    true,
	"Te":                  true,
	"Trailer":             true,
	"Upgrade":             true,
	"Cookie":              true,
	"Accept-Encoding":     true,
}

// IsForbiddenHeader reports whether name is a hop-by-hop, framing, or cookie
// header that must not be overridden via spec.headers.
func IsForbiddenHeader(name string) bool {
	canon := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name))
	return canon == "" || forbiddenHeaders[canon]
}

// IsForbiddenHeaderForConnection reports whether name is forbidden for the given
// connection type and auth mode (preventing silent override of bearer/OAuth
// Authorization headers or MCP protocol session headers).
func IsForbiddenHeaderForConnection(name string, connType ToolConnectionType, authMode ToolConnectionAuthMode) bool {
	canon := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(name))
	if canon == "" || forbiddenHeaders[canon] {
		return true
	}
	if canon == "Authorization" && authMode != "" && authMode != ToolConnectionAuthNone {
		return true
	}
	if (connType == ToolConnectionMCP || connType == ToolConnectionGitHub) &&
		(canon == "Mcp-Session-Id" || canon == "Mcp-Protocol-Version") {
		return true
	}
	return false
}

// ToolConnectionStatus is what the reconciler last observed.
type ToolConnectionStatus struct {
	// ObservedGeneration is the generation the status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions carries Ready: spec completeness, referenced secret entries,
	// and OAuth token health.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// OAuthAuthorized reports whether at least one valid OAuth grant exists
	// (the workspace grant for scope=workspace, or >=1 user grant for
	// scope=user).
	// +optional
	OAuthAuthorized bool `json:"oauthAuthorized,omitempty"`

	// AuthorizedUsers counts signed-in workspace users when OAuth scope=user.
	// +optional
	AuthorizedUsers int `json:"authorizedUsers,omitempty"`

	// TokenExpiresAt records when the workspace OAuth token expires (or the
	// earliest expiring user OAuth token for scope=user).
	// +optional
	TokenExpiresAt *metav1.Time `json:"tokenExpiresAt,omitempty"`
}

// ToolConnectionList is a list of ToolConnections.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ToolConnectionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ToolConnection `json:"items"`
}
