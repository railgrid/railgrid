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

package ai

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/mcpconnect"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const maxOAuthInput = 64 << 10

// OAuthInput is the input payload for POST .../toolconnections/{name}/oauth.
type OAuthInput struct {
	Action       string   `json:"action"`
	URL          string   `json:"url,omitempty"`
	RedirectURI  string   `json:"redirectURI,omitempty"`
	ClientID     string   `json:"clientID,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	Code         string   `json:"code,omitempty"`
	CodeVerifier string   `json:"codeVerifier,omitempty"`
}

// OAuthResult is returned inside the standard verb envelope for
// toolconnections/oauth. Tokens are persisted directly into workspace Secrets
// and never returned to callers.
type OAuthResult struct {
	Discovery      *mcpconnect.DiscoverResult `json:"discovery,omitempty"`
	Scope          string                     `json:"scope,omitempty"`
	Authorized     bool                       `json:"authorized"`
	ExpiresAt      string                     `json:"expiresAt,omitempty"`
	CallbackURL    string                     `json:"callbackURL,omitempty"`
	NeedsReconnect bool                       `json:"needsReconnect,omitempty"`
	Error          string                     `json:"error,omitempty"`
	Message        string                     `json:"message,omitempty"`
}

func (s *Server) serveToolConnectionOAuth(w http.ResponseWriter, r *http.Request, req virtualworkspace.Request) {
	id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if id == "" || len(id) > 160 {
		id = rand.Text()
	}
	env := envelope{
		RequestID: id,
		Addon:     aiv1alpha1.Owner,
		Verb:      req.Verb,
		ResourceRef: resourceRef{
			APIVersion: aiv1alpha1.SchemeGroupVersion.String(),
			Kind:       "ToolConnection",
			Resource:   req.Resource,
			Name:       req.Name,
		},
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Request-ID", id)
	fail := func(verr *verbError) {
		env.Error = verr
		code := statusFor[verr.Code]
		if code == 0 {
			code = http.StatusBadRequest
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(env)
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		env.Error = &verbError{Code: "method_not_allowed", Message: "a verb is a POST"}
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(env)
		return
	}
	in, err := readOAuthInput(w, r)
	if err != nil {
		fail(&verbError{Code: "invalid_input", Message: err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()

	var (
		res  *OAuthResult
		verr *verbError
	)
	switch strings.TrimSpace(in.Action) {
	case "discover":
		res, verr = s.oauthDiscover(ctx, req, in)
	case "exchange":
		res, verr = s.oauthExchange(ctx, r, req, in)
	case "status":
		res, verr = s.oauthStatus(ctx, r, req)
	case "disconnect":
		res, verr = s.oauthDisconnect(ctx, r, req)
	default:
		verr = &verbError{Code: "invalid_input", Message: `action must be one of "discover", "exchange", "status", or "disconnect"`}
	}
	if verr != nil {
		fail(verr)
		return
	}
	env.Result, _ = json.Marshal(res)
	_ = json.NewEncoder(w).Encode(env)
}

func readOAuthInput(w http.ResponseWriter, r *http.Request) (OAuthInput, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOAuthInput))
	if err != nil {
		return OAuthInput{}, errors.New("the body could not be read, or is too large")
	}
	var body struct {
		Input *OAuthInput `json:"input"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return OAuthInput{}, errors.New(`the body must be {"input": {"action": ...}}`)
	}
	if body.Input == nil {
		return OAuthInput{}, errors.New("input is required")
	}
	return *body.Input, nil
}

func (s *Server) httpClient() *http.Client {
	if s.oauthClient != nil {
		return s.oauthClient
	}
	if s.opts.HTTPClient != nil {
		return s.opts.HTTPClient
	}
	return mcpconnect.NewHTTPClient(s.opts.AllowPrivateEndpoints)
}

func (s *Server) callbackURL(override string) (string, *verbError) {
	if configured := mcpconnect.CallbackURL(s.opts.ConsoleURL); configured != "" {
		return configured, nil
	}
	if !s.opts.AllowPrivateEndpoints {
		return "", &verbError{Code: "unavailable", Message: "RAILGRID_CONSOLE_URL must be configured for OAuth callbacks"}
	}
	trimmed := strings.TrimSpace(override)
	if trimmed == "" {
		return "", &verbError{Code: "invalid_input", Message: "redirectURI is required when RAILGRID_CONSOLE_URL is not configured"}
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != mcpconnect.CallbackPath {
		return "", &verbError{Code: "invalid_input", Message: fmt.Sprintf("redirectURI must be an HTTP(S) origin URL with exact path %s", mcpconnect.CallbackPath)}
	}
	return u.String(), nil
}

func (s *Server) oauthDiscover(ctx context.Context, req virtualworkspace.Request, in OAuthInput) (*OAuthResult, *verbError) {
	targetURL := strings.TrimSpace(in.URL)
	clientID := strings.TrimSpace(in.ClientID)
	scopes := in.Scopes

	if targetURL == "" && s.opts.Workspaces != nil && req.Name != "" {
		tc, verr := s.readToolConnection(ctx, req)
		if verr != nil {
			return nil, verr
		}
		targetURL = strings.TrimSpace(tc.Spec.URL)
		if tc.Spec.IsOAuth() {
			if clientID == "" {
				clientID = strings.TrimSpace(tc.Spec.Auth.OAuth.ClientID)
			}
			if len(scopes) == 0 {
				scopes = tc.Spec.Auth.OAuth.Scopes
			}
		}
	}
	if targetURL == "" {
		return nil, &verbError{Code: "invalid_input", Message: "url is required for OAuth discovery"}
	}
	callbackURL, cbErr := s.callbackURL(in.RedirectURI)
	if cbErr != nil && !(s.opts.ConsoleURL == "" && !s.opts.AllowPrivateEndpoints) {
		return nil, cbErr
	}
	res, err := mcpconnect.Discover(ctx, s.httpClient(), mcpconnect.DiscoverRequest{
		MCPURL:       targetURL,
		CallbackURL:  callbackURL,
		ClientID:     clientID,
		Scopes:       scopes,
		AllowPrivate: s.opts.AllowPrivateEndpoints,
	})
	if err != nil {
		return nil, &verbError{Code: "oauth_failed", Message: err.Error(), Retryable: true}
	}
	if res.SupportsOAuth && callbackURL == "" && cbErr != nil {
		return nil, cbErr
	}
	return &OAuthResult{Discovery: &res, Message: res.Message}, nil
}

func (s *Server) oauthExchange(ctx context.Context, r *http.Request, req virtualworkspace.Request, in OAuthInput) (*OAuthResult, *verbError) {
	tc, dc, verr := s.readSavedOAuthConnection(ctx, req)
	if verr != nil {
		return nil, verr
	}
	callbackURL, verr := s.callbackURL(in.RedirectURI)
	if verr != nil {
		return nil, verr
	}
	oauthCfg := tc.Spec.Auth.OAuth
	var actor string
	var targetSecretName string
	if tc.Spec.IsUserScopedOAuth() {
		who, ok := virtualworkspace.CallerFrom(r.Context())
		if !ok || strings.TrimSpace(who.GetName()) == "" || who.GetName() == user.Anonymous {
			return nil, &verbError{Code: "forbidden", Message: "an authenticated user is required to authorize a user-scoped OAuth connection"}
		}
		actor = strings.TrimSpace(who.GetName())
		targetSecretName = aiv1alpha1.UserOAuthSecretName(tc.Name, actor)
	} else {
		if verr := s.authorizeWorkspaceOAuthMutation(ctx, r, req, tc); verr != nil {
			return nil, verr
		}
		if tc.Spec.SecretRef == nil || tc.Spec.SecretRef.Name == "" {
			return nil, &verbError{Code: "invalid_input", Message: "workspace-scoped OAuth connection has no spec.secretRef"}
		}
		targetSecretName = tc.Spec.SecretRef.Name
	}

	// Pre-validate existing target Secret ownership and unlabeled RBAC before burning a single-use code.
	if existingTarget, err := getSecret(ctx, dc, targetSecretName); err == nil && existingTarget != nil {
		if verr := validateOAuthSecretAccess(existingTarget, tc, oauthCfg.Scope, actor); verr != nil {
			return nil, verr
		}
		if verr := s.authorizeUnlabeledSecretAccess(ctx, r, req, existingTarget, "get", "update"); verr != nil {
			return nil, verr
		}
	} else if err != nil && !apierrors.IsNotFound(err) {
		return nil, &verbError{Code: "unavailable", Message: "could not inspect target OAuth Secret", Retryable: true}
	}

	var clientSecret string
	if oauthCfg.ClientSecretKey != "" {
		if tc.Spec.SecretRef == nil || tc.Spec.SecretRef.Name == "" {
			return nil, &verbError{Code: "invalid_input", Message: fmt.Sprintf("OAuth clientSecretKey %q requires spec.secretRef", oauthCfg.ClientSecretKey)}
		}
		sec, err := getSecret(ctx, dc, tc.Spec.SecretRef.Name)
		if apierrors.IsNotFound(err) {
			return nil, &verbError{Code: "secret_unresolved", Message: fmt.Sprintf("OAuth client secret %q was not found", tc.Spec.SecretRef.Name)}
		}
		if err != nil {
			return nil, &verbError{Code: "unavailable", Message: "could not read OAuth client secret", Retryable: true}
		}
		if verr := validateOAuthSecretAccess(sec, tc, aiv1alpha1.ToolConnectionOAuthScopeWorkspace, ""); verr != nil {
			return nil, verr
		}
		if err := s.authorizeUnlabeledSecretAccess(ctx, r, req, sec, "get"); err != nil {
			return nil, err
		}
		clientSecret = strings.TrimSpace(string(sec.Data[oauthCfg.ClientSecretKey]))
		if clientSecret == "" {
			return nil, &verbError{Code: "secret_incomplete", Message: fmt.Sprintf("OAuth client secret %q has no entry %q", tc.Spec.SecretRef.Name, oauthCfg.ClientSecretKey)}
		}
	}
	clientID := strings.TrimSpace(oauthCfg.ClientID)
	if clientID == "" {
		return nil, &verbError{Code: "invalid_input", Message: "OAuth connection has no clientID configured"}
	}

	tok, err := mcpconnect.Exchange(ctx, s.httpClient(), mcpconnect.ExchangeRequest{
		TokenEndpoint: oauthCfg.TokenEndpoint,
		Code:          in.Code,
		RedirectURI:   callbackURL,
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		CodeVerifier:  in.CodeVerifier,
		Resource:      tc.Spec.OAuthResource(),
		AllowPrivate:  s.opts.AllowPrivateEndpoints,
	})
	if err != nil {
		return nil, &verbError{Code: "oauth_failed", Message: err.Error()}
	}

	if verr := s.upsertOAuthTokenSecret(ctx, r, req, dc, tc, actor, tok); verr != nil {
		return nil, verr
	}

	var expiresAt string
	if !tok.Expiry.IsZero() {
		expiresAt = tok.Expiry.UTC().Format(time.RFC3339)
	}
	return &OAuthResult{
		Scope:      string(oauthCfg.Scope),
		Authorized: true,
		ExpiresAt:  expiresAt,
		Message:    "OAuth authorization stored cleanly.",
	}, nil
}

func (s *Server) oauthStatus(ctx context.Context, r *http.Request, req virtualworkspace.Request) (*OAuthResult, *verbError) {
	tc, dc, verr := s.readSavedOAuthConnection(ctx, req)
	if verr != nil {
		return nil, verr
	}
	scope := string(tc.Spec.Auth.OAuth.Scope)
	configuredCallback := mcpconnect.CallbackURL(s.opts.ConsoleURL)
	secretName, actor, verr := resolveOAuthSecretTarget(r, tc)
	if verr != nil {
		return nil, verr
	}
	sec, err := getSecret(ctx, dc, secretName)
	if apierrors.IsNotFound(err) {
		msg := "Sign in to authorize your account for this connection."
		if scope == string(aiv1alpha1.ToolConnectionOAuthScopeWorkspace) {
			msg = "Authorize the workspace account for this connection."
		}
		return &OAuthResult{Scope: scope, Authorized: false, CallbackURL: configuredCallback, NeedsReconnect: true, Message: msg}, nil
	}
	if err != nil {
		return nil, &verbError{Code: "unavailable", Message: "could not read OAuth credential state", Retryable: true}
	}
	if verr := validateOAuthSecretAccess(sec, tc, tc.Spec.Auth.OAuth.Scope, actor); verr != nil {
		return nil, verr
	}

	token := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyToken]))
	expiryRaw := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyExpiry]))
	refreshErr := strings.TrimSpace(sec.Annotations[aiv1alpha1.AnnotationOAuthRefreshError])

	var (
		expiresAt string
		expired   bool
	)
	if expiryRaw != "" {
		if t, perr := time.Parse(time.RFC3339, expiryRaw); perr == nil {
			expiresAt = t.UTC().Format(time.RFC3339)
			expired = !t.After(time.Now().UTC())
		}
	}
	if token == "" || refreshErr != "" || expired {
		msg := refreshErr
		if msg == "" && expired {
			if strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyRefreshToken])) != "" {
				msg = "The OAuth access token expired while background refresh is pending; wait briefly or reconnect."
			} else {
				msg = "The OAuth token has expired and needs to be re-authorized."
			}
		}
		if msg == "" {
			msg = "No OAuth token stored yet."
		}
		return &OAuthResult{
			Scope:          scope,
			Authorized:     false,
			ExpiresAt:      expiresAt,
			CallbackURL:    configuredCallback,
			NeedsReconnect: true,
			Error:          refreshErr,
			Message:        msg,
		}, nil
	}
	return &OAuthResult{
		Scope:       scope,
		Authorized:  true,
		ExpiresAt:   expiresAt,
		CallbackURL: configuredCallback,
		Message:     "OAuth authorization is active.",
	}, nil
}

func (s *Server) oauthDisconnect(ctx context.Context, r *http.Request, req virtualworkspace.Request) (*OAuthResult, *verbError) {
	tc, dc, verr := s.readSavedOAuthConnection(ctx, req)
	if verr != nil {
		return nil, verr
	}
	scope := string(tc.Spec.Auth.OAuth.Scope)
	secretName, actor, verr := resolveOAuthSecretTarget(r, tc)
	if verr != nil {
		return nil, verr
	}
	if tc.Spec.IsUserScopedOAuth() {
		sec, err := getSecret(ctx, dc, secretName)
		if apierrors.IsNotFound(err) {
			return &OAuthResult{Scope: scope, Authorized: false, Message: "Signed out of this MCP connection."}, nil
		}
		if err != nil {
			return nil, &verbError{Code: "unavailable", Message: "could not read your OAuth session", Retryable: true}
		}
		if verr := validateOAuthSecretAccess(sec, tc, aiv1alpha1.ToolConnectionOAuthScopeUser, actor); verr != nil {
			return nil, verr
		}
		err = dc.Resource(corev1.SchemeGroupVersion.WithResource("secrets")).Namespace(aiv1alpha1.SecretNamespace).Delete(ctx, secretName, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, &verbError{Code: "unavailable", Message: "could not remove your OAuth session", Retryable: true}
		}
		return &OAuthResult{Scope: scope, Authorized: false, Message: "Signed out of this MCP connection."}, nil
	}

	if verr := s.authorizeWorkspaceOAuthMutation(ctx, r, req, tc); verr != nil {
		return nil, verr
	}

	var updateErr error
	var accessVerr *verbError
	updateErr = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sec, err := getSecret(ctx, dc, secretName)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if verr := validateOAuthSecretAccess(sec, tc, aiv1alpha1.ToolConnectionOAuthScopeWorkspace, ""); verr != nil {
			accessVerr = verr
			return nil
		}
		if verr := s.authorizeUnlabeledSecretAccess(ctx, r, req, sec, "get", "update"); verr != nil {
			accessVerr = verr
			return nil
		}
		if sec.Data != nil {
			delete(sec.Data, aiv1alpha1.SecretKeyToken)
			delete(sec.Data, aiv1alpha1.SecretKeyRefreshToken)
			delete(sec.Data, aiv1alpha1.SecretKeyExpiry)
			delete(sec.Data, aiv1alpha1.SecretKeyRefreshAfter)
		}
		if sec.Annotations != nil {
			delete(sec.Annotations, aiv1alpha1.AnnotationOAuthRefreshError)
		}
		return updateSecret(ctx, dc, sec)
	})
	if accessVerr != nil {
		return nil, accessVerr
	}
	if updateErr != nil {
		return nil, &verbError{Code: "unavailable", Message: "could not clear workspace OAuth token", Retryable: true}
	}
	return &OAuthResult{Scope: scope, Authorized: false, Message: "Workspace OAuth session cleared."}, nil
}

func (s *Server) authorizeWorkspaceOAuthMutation(ctx context.Context, r *http.Request, req virtualworkspace.Request, tc *aiv1alpha1.ToolConnection) *verbError {
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok || strings.TrimSpace(who.GetName()) == "" || who.GetName() == user.Anonymous {
		return &verbError{Code: "forbidden", Message: "an authenticated user is required to modify workspace OAuth credentials"}
	}
	if s.opts.Reviewer == nil {
		return &verbError{Code: "forbidden", Message: "caller authorization could not be verified"}
	}
	allowed, err := s.opts.Reviewer.Allowed(ctx, req.Cluster, who, authorizationv1.ResourceAttributes{
		Group:    aiv1alpha1.GroupName,
		Version:  aiv1alpha1.Version,
		Resource: ToolConnectionsResource,
		Name:     tc.Name,
		Verb:     "update",
	})
	if err != nil {
		return &verbError{Code: "unavailable", Message: "could not verify caller permission to update workspace OAuth credentials", Retryable: true}
	}
	if !allowed {
		return &verbError{Code: "forbidden", Message: fmt.Sprintf("caller may not update tool connection %q workspace OAuth credentials", tc.Name)}
	}
	return nil
}

func (s *Server) authorizeUnlabeledSecretAccess(ctx context.Context, r *http.Request, req virtualworkspace.Request, sec *corev1.Secret, verbs ...string) *verbError {
	if aiv1alpha1.SecretToolConnectionName(sec) != "" || len(sec.OwnerReferences) > 0 {
		return nil
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok || strings.TrimSpace(who.GetName()) == "" || who.GetName() == user.Anonymous || s.opts.Reviewer == nil {
		return &verbError{Code: "forbidden", Message: fmt.Sprintf("caller may not access unlabeled Secret %q", sec.Name)}
	}
	if len(verbs) == 0 {
		verbs = []string{"get"}
	}
	for _, verb := range verbs {
		allowed, err := s.opts.Reviewer.Allowed(ctx, req.Cluster, who, authorizationv1.ResourceAttributes{
			Namespace: aiv1alpha1.SecretNamespace,
			Resource:  "secrets",
			Name:      sec.Name,
			Verb:      verb,
		})
		if err != nil {
			return &verbError{Code: "unavailable", Message: "could not verify caller permission to access Secret", Retryable: true}
		}
		if !allowed {
			return &verbError{Code: "forbidden", Message: fmt.Sprintf("caller may not %s unlabeled Secret %q", verb, sec.Name)}
		}
	}
	return nil
}

func validateOAuthSecretAccess(sec *corev1.Secret, tc *aiv1alpha1.ToolConnection, scope aiv1alpha1.ToolConnectionOAuthScope, actor string) *verbError {
	if sec == nil {
		return &verbError{Code: "unavailable", Message: "OAuth Secret is missing"}
	}
	if sec.Labels[aiv1alpha1.OwnerLabel] != aiv1alpha1.Owner {
		return &verbError{Code: "forbidden", Message: "referenced Secret is not owned by the ai add-on"}
	}
	if aiv1alpha1.SecretOwnedByOtherResource(sec, tc.Name, tc.UID) {
		return &verbError{Code: "forbidden", Message: fmt.Sprintf("Secret %q is owned by another resource", sec.Name)}
	}
	secScope := sec.Labels[aiv1alpha1.LabelOAuthScope]
	secConn := aiv1alpha1.SecretToolConnectionName(sec)
	if scope == aiv1alpha1.ToolConnectionOAuthScopeUser {
		if secScope != string(aiv1alpha1.ToolConnectionOAuthScopeUser) ||
			secConn != tc.Name ||
			strings.TrimSpace(sec.Annotations[aiv1alpha1.AnnotationOAuthActor]) != actor {
			return &verbError{Code: "forbidden", Message: "Secret ownership does not match this user OAuth connection"}
		}
		return nil
	}
	if secScope == string(aiv1alpha1.ToolConnectionOAuthScopeUser) {
		return &verbError{Code: "forbidden", Message: "workspace-scoped connection may not access a user OAuth Secret"}
	}
	if secConn != "" && secConn != tc.Name {
		return &verbError{Code: "forbidden", Message: fmt.Sprintf("Secret belongs to tool connection %q, not %q", secConn, tc.Name)}
	}
	return nil
}

func resolveOAuthSecretTarget(r *http.Request, tc *aiv1alpha1.ToolConnection) (secretName, actor string, verr *verbError) {
	if tc.Spec.IsUserScopedOAuth() {
		who, ok := virtualworkspace.CallerFrom(r.Context())
		if !ok || strings.TrimSpace(who.GetName()) == "" || who.GetName() == user.Anonymous {
			return "", "", &verbError{Code: "forbidden", Message: "an authenticated user is required for a user-scoped OAuth connection"}
		}
		actor = strings.TrimSpace(who.GetName())
		return aiv1alpha1.UserOAuthSecretName(tc.Name, actor), actor, nil
	}
	if tc.Spec.SecretRef == nil || tc.Spec.SecretRef.Name == "" {
		return "", "", &verbError{Code: "invalid_input", Message: "workspace-scoped OAuth connection has no spec.secretRef"}
	}
	return tc.Spec.SecretRef.Name, "", nil
}

func (s *Server) readToolConnection(ctx context.Context, req virtualworkspace.Request) (*aiv1alpha1.ToolConnection, *verbError) {
	if s.opts.Workspaces == nil {
		return nil, &verbError{Code: "unavailable", Message: "the add-on cannot reach the workspace", Retryable: true}
	}
	dc, err := s.opts.Workspaces.For(ctx, req.Cluster)
	if err != nil {
		return nil, &verbError{Code: "unavailable", Message: "the add-on cannot reach the workspace", Retryable: true}
	}
	raw, err := dc.Resource(aiv1alpha1.SchemeGroupVersion.WithResource(ToolConnectionsResource)).Get(ctx, req.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, &verbError{Code: "not_found", Message: fmt.Sprintf("tool connection %q was not found", req.Name)}
	}
	if err != nil {
		return nil, &verbError{Code: "unavailable", Message: "tool connection could not be read", Retryable: true}
	}
	var tc aiv1alpha1.ToolConnection
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Object, &tc); err != nil {
		return nil, &verbError{Code: "unavailable", Message: "tool connection could not be decoded"}
	}
	return &tc, nil
}

func (s *Server) readSavedOAuthConnection(ctx context.Context, req virtualworkspace.Request) (*aiv1alpha1.ToolConnection, dynamic.Interface, *verbError) {
	if s.opts.Workspaces == nil {
		return nil, nil, &verbError{Code: "unavailable", Message: "the add-on cannot reach the workspace", Retryable: true}
	}
	dc, err := s.opts.Workspaces.For(ctx, req.Cluster)
	if err != nil {
		return nil, nil, &verbError{Code: "unavailable", Message: "the add-on cannot reach the workspace", Retryable: true}
	}
	raw, err := dc.Resource(aiv1alpha1.SchemeGroupVersion.WithResource(ToolConnectionsResource)).Get(ctx, req.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil, &verbError{Code: "not_found", Message: fmt.Sprintf("tool connection %q was not found", req.Name)}
	}
	if err != nil {
		return nil, nil, &verbError{Code: "unavailable", Message: "tool connection could not be read", Retryable: true}
	}
	var tc aiv1alpha1.ToolConnection
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Object, &tc); err != nil {
		return nil, nil, &verbError{Code: "unavailable", Message: "tool connection could not be decoded"}
	}
	if !tc.Spec.IsOAuth() {
		return nil, nil, &verbError{Code: "invalid_input", Message: fmt.Sprintf("tool connection %q does not use OAuth", req.Name)}
	}
	return &tc, dc, nil
}

func (s *Server) upsertOAuthTokenSecret(ctx context.Context, r *http.Request, req virtualworkspace.Request, dc dynamic.Interface, tc *aiv1alpha1.ToolConnection, actor string, tok mcpconnect.TokenResponse) *verbError {
	secretName := ""
	if tc.Spec.IsUserScopedOAuth() {
		secretName = aiv1alpha1.UserOAuthSecretName(tc.Name, actor)
	} else if tc.Spec.SecretRef != nil {
		secretName = tc.Spec.SecretRef.Name
	}
	if secretName == "" {
		return &verbError{Code: "invalid_input", Message: "target Secret name could not be determined"}
	}

	var accessVerr *verbError
	scope := tc.Spec.Auth.OAuth.Scope
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, getErr := getSecret(ctx, dc, secretName)
		if getErr != nil && !apierrors.IsNotFound(getErr) {
			return getErr
		}
		var sec *corev1.Secret
		isNew := apierrors.IsNotFound(getErr) || existing == nil
		if isNew {
			labels := map[string]string{
				aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
				aiv1alpha1.LabelToolConnection: aiv1alpha1.ToolConnectionLabelValue(tc.Name),
			}
			annotations := map[string]string{
				aiv1alpha1.AnnotationToolConnection: tc.Name,
			}
			if tc.Spec.IsUserScopedOAuth() {
				labels[aiv1alpha1.LabelOAuthScope] = string(aiv1alpha1.ToolConnectionOAuthScopeUser)
				annotations[aiv1alpha1.AnnotationOAuthActor] = actor
			}
			sec = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:   aiv1alpha1.SecretNamespace,
					Name:        secretName,
					Labels:      labels,
					Annotations: annotations,
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion:         aiv1alpha1.SchemeGroupVersion.String(),
						Kind:               "ToolConnection",
						Name:               tc.Name,
						UID:                tc.UID,
						Controller:         ptr.To(true),
						BlockOwnerDeletion: ptr.To(false),
					}},
				},
				Data: map[string][]byte{},
			}
		} else {
			if verr := validateOAuthSecretAccess(existing, tc, scope, actor); verr != nil {
				accessVerr = verr
				return nil
			}
			if verr := s.authorizeUnlabeledSecretAccess(ctx, r, req, existing, "get", "update"); verr != nil {
				accessVerr = verr
				return nil
			}
			sec = existing.DeepCopy()
			if sec.Labels == nil {
				sec.Labels = map[string]string{}
			}
			sec.Labels[aiv1alpha1.OwnerLabel] = aiv1alpha1.Owner
			if sec.Annotations == nil {
				sec.Annotations = map[string]string{}
			}
			// Do not stamp LabelToolConnection/AnnotationToolConnection onto an
			// unlabeled Secret (e.g., a kubectl-managed ModelProvider Secret),
			// or future OAuth callers without secrets RBAC would bypass checks.
			if tc.Spec.IsUserScopedOAuth() || aiv1alpha1.SecretToolConnectionName(existing) != "" || len(existing.OwnerReferences) > 0 {
				sec.Labels[aiv1alpha1.LabelToolConnection] = aiv1alpha1.ToolConnectionLabelValue(tc.Name)
				sec.Annotations[aiv1alpha1.AnnotationToolConnection] = tc.Name
			}
			if tc.Spec.IsUserScopedOAuth() {
				sec.Labels[aiv1alpha1.LabelOAuthScope] = string(aiv1alpha1.ToolConnectionOAuthScopeUser)
				sec.Annotations[aiv1alpha1.AnnotationOAuthActor] = actor
			}
			if sec.Data == nil {
				sec.Data = map[string][]byte{}
			}
			delete(sec.Annotations, aiv1alpha1.AnnotationOAuthRefreshError)
		}

		sec.Data[aiv1alpha1.SecretKeyToken] = []byte(tok.AccessToken)
		if tok.RefreshToken != "" {
			sec.Data[aiv1alpha1.SecretKeyRefreshToken] = []byte(tok.RefreshToken)
		} else {
			delete(sec.Data, aiv1alpha1.SecretKeyRefreshToken)
		}
		if !tok.Expiry.IsZero() {
			sec.Data[aiv1alpha1.SecretKeyExpiry] = []byte(tok.Expiry.UTC().Format(time.RFC3339))
			refreshAfter := mcpconnect.ComputeRefreshAfter(time.Now().UTC(), tok.Expiry, 10*time.Minute, 30*time.Second)
			sec.Data[aiv1alpha1.SecretKeyRefreshAfter] = []byte(refreshAfter.Format(time.RFC3339))
		} else {
			delete(sec.Data, aiv1alpha1.SecretKeyExpiry)
			delete(sec.Data, aiv1alpha1.SecretKeyRefreshAfter)
		}

		if isNew {
			uObj, merr := runtime.DefaultUnstructuredConverter.ToUnstructured(sec)
			if merr != nil {
				return merr
			}
			u := &unstructured.Unstructured{Object: uObj}
			u.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
			_, cerr := dc.Resource(corev1.SchemeGroupVersion.WithResource("secrets")).Namespace(aiv1alpha1.SecretNamespace).Create(ctx, u, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(cerr) {
				// Trigger retry loop against existing Secret.
				return apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, secretName, cerr)
			}
			return cerr
		}
		return updateSecret(ctx, dc, sec)
	})
	if accessVerr != nil {
		return accessVerr
	}
	if err != nil {
		return &verbError{Code: "unavailable", Message: "could not save OAuth Secret", Retryable: true}
	}
	return nil
}

func getSecret(ctx context.Context, dc dynamic.Interface, name string) (*corev1.Secret, error) {
	raw, err := dc.Resource(corev1.SchemeGroupVersion.WithResource("secrets")).Namespace(aiv1alpha1.SecretNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var sec corev1.Secret
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Object, &sec); err != nil {
		return nil, err
	}
	return &sec, nil
}

func updateSecret(ctx context.Context, dc dynamic.Interface, sec *corev1.Secret) error {
	uObj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(sec)
	if err != nil {
		return err
	}
	u := &unstructured.Unstructured{Object: uObj}
	u.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
	_, err = dc.Resource(corev1.SchemeGroupVersion.WithResource("secrets")).Namespace(aiv1alpha1.SecretNamespace).Update(ctx, u, metav1.UpdateOptions{})
	return err
}
