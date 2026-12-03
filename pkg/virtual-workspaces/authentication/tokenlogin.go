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
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

// defaultStaticTokenRateLimit is the default number of token-login requests allowed per minute per IP.
const defaultStaticTokenRateLimit = 10

// defaultStaticTokenBurstDuration is the default time window for static token rate limiting.
const defaultStaticTokenBurstDuration = time.Minute

// TokenLogin serves the static-token login and keeps the Users behind the
// configured static tokens. It does not authenticate API requests: kcp does,
// with the same tokens.
type TokenLogin struct {
	railgridClient   tenancyclient.TenantsV1alpha1Interface
	staticAuthTokens []string
	externalURL      string
	devMode          bool
	logger           klog.Logger
	// limiter protects the login against brute force. It is keyed on the
	// client address, so it only sees through a proxy once SetTrustedProxies
	// has been called with that proxy's range.
	limiter *ratelimit.IPRateLimiter
}

// SetTrustedProxies tells the rate limiter which connection peers are reverse
// proxies whose X-Forwarded-For may be believed.
func (p *TokenLogin) SetTrustedProxies(prefixes []netip.Prefix) {
	p.limiter.SetTrustedProxies(prefixes)
}

// NewTokenLogin creates a TokenLogin. externalURL is the public kcp address
// minted kubeconfigs point at.
func NewTokenLogin(railgridClient tenancyclient.TenantsV1alpha1Interface, staticAuthTokens []string, externalURL string, devMode bool) *TokenLogin {
	return &TokenLogin{
		railgridClient:   railgridClient,
		staticAuthTokens: staticAuthTokens,
		externalURL:      externalURL,
		devMode:          devMode,
		logger:           klog.Background().WithName("authentication"),
		limiter:          ratelimit.NewIPRateLimiter(defaultStaticTokenBurstDuration, defaultStaticTokenRateLimit),
	}
}

// ensureStaticTokenUser creates or retrieves a User for a static token.
// It uses retry logic to handle conflicts from concurrent updates.
func (p *TokenLogin) ensureStaticTokenUser(ctx context.Context, id identity.StaticToken) (*tenancyv1alpha1.User, error) {
	const maxRetries = 5
	var lastErr error

	for i := 0; i < maxRetries; i++ {
		user, err := p.ensureStaticTokenUserOnce(ctx, id)
		if err == nil {
			return user, nil
		}
		// Check if the underlying error is a conflict (handles wrapped errors).
		if !apierrors.IsConflict(err) && !isConflictError(err) {
			return nil, err
		}
		lastErr = err
		p.logger.Info("retrying due to conflict", "attempt", i+1, "maxRetries", maxRetries)
	}

	return nil, fmt.Errorf("failed after %d retries: %w", maxRetries, lastErr)
}

// isConflictError checks if the error message indicates a conflict.
// This handles cases where apierrors.IsConflict doesn't work due to error wrapping.
func isConflictError(err error) bool {
	if err == nil {
		return false
	}
	errMsg := err.Error()
	return strings.Contains(errMsg, "the object has been modified") ||
		strings.Contains(errMsg, "please apply your changes to the latest version")
}

// scrubStaticTokenUserSpec makes a static-token User show only its RBAC
// identity: no email, display name = RBAC identity. Fellow org and workspace
// members can read both fields from the member list, and hubs before this
// change wrote the token text into them ("static-<token>@railgrid.local" /
// "Static Token User (<token>)"), which handed every co-member a working
// credential. Returns true when the spec changed and needs writing.
func scrubStaticTokenUserSpec(user *tenancyv1alpha1.User, id identity.StaticToken) bool {
	if user.Spec.Email == "" && user.Spec.Name == id.RBACIdentity {
		return false
	}
	user.Spec.Email = ""
	user.Spec.Name = id.RBACIdentity
	return true
}

// legacyStaticTokenUserNamePrefix starts the display name hubs before the
// scrub gave static-token users, "Static Token User (<token>)".
const legacyStaticTokenUserNamePrefix = "Static Token User ("

// scrubStaticTokenUser removes the token text from a static-token User and
// from the default name of its personal Organization, which the organization
// controller derived from the User's display name ("<name>'s personal", see
// personalOrgDisplayName) and which that Org's other members see. The Org is
// renamed first so the User update, which triggers the organization
// controller, re-syncs the owner's index rows from the new name.
func (p *TokenLogin) scrubStaticTokenUser(ctx context.Context, user *tenancyv1alpha1.User, id identity.StaticToken) (*tenancyv1alpha1.User, error) {
	if err := p.scrubStaticTokenPersonalOrg(ctx, user, id); err != nil {
		return nil, err
	}
	if !scrubStaticTokenUserSpec(user, id) {
		return user, nil
	}
	updated, err := p.railgridClient.Users().Update(ctx, user, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("removing token text from user %s: %w", user.Name, err)
	}
	p.logger.Info("removed token text from static-token user", "user", user.Name, "rbacIdentity", id.RBACIdentity)
	return updated, nil
}

// scrubStaticTokenPersonalOrg renames a static-token User's personal
// Organization when it still has the token-derived default name, and
// rewrites the copies of that name in every member's UserMembershipIndex
// (index rows mirror Organization.spec.displayName at write time and are not
// refreshed on rename). A name the owner chose is left alone.
func (p *TokenLogin) scrubStaticTokenPersonalOrg(ctx context.Context, user *tenancyv1alpha1.User, id identity.StaticToken) error {
	if user.Status.PersonalOrg == "" {
		return nil
	}
	org, err := p.railgridClient.Organizations().Get(ctx, user.Status.PersonalOrg, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting personal organization of %s: %w", user.Name, err)
	}
	if !org.Spec.Personal || !strings.HasPrefix(org.Spec.DisplayName, legacyStaticTokenUserNamePrefix) {
		return nil
	}
	oldName := org.Spec.DisplayName
	newName := id.RBACIdentity + "'s personal"

	// Index rows first: if a write fails, the Org keeps the old name and the
	// next pass (login or hub start) finds and retries it.
	indices, err := p.railgridClient.UserMembershipIndices().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing membership indices: %w", err)
	}
	for i := range indices.Items {
		idx := &indices.Items[i]
		changed := false
		for j := range idx.Spec.Entries {
			if e := &idx.Spec.Entries[j]; e.OrgUUID == org.Name && e.OrgDisplayName == oldName {
				e.OrgDisplayName = newName
				changed = true
			}
		}
		if !changed {
			continue
		}
		if _, err := p.railgridClient.UserMembershipIndices().Update(ctx, idx, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("renaming organization %s in membership index %s: %w", org.Name, idx.Name, err)
		}
	}

	org.Spec.DisplayName = newName
	if _, err := p.railgridClient.Organizations().Update(ctx, org, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("renaming personal organization %s: %w", org.Name, err)
	}
	p.logger.Info("removed token text from static-token user's personal organization", "user", user.Name, "org", org.Name)
	return nil
}

// ScrubStaticTokenUsers removes the token text from the Users (and their
// personal Organizations) of every configured static token; see
// scrubStaticTokenUser. Login does the same, but a token nobody uses after an
// upgrade would otherwise stay readable in member lists indefinitely. It only
// updates Users that exist; it never creates one.
func (p *TokenLogin) ScrubStaticTokenUsers(ctx context.Context) error {
	for _, token := range p.staticAuthTokens {
		if token == "" {
			continue
		}
		id := identity.NewStaticToken(token)
		users, err := p.railgridClient.Users().List(ctx, metav1.ListOptions{LabelSelector: identity.LabelSubject + "=" + id.Sub})
		if err != nil {
			return fmt.Errorf("listing static-token users: %w", err)
		}
		for i := range users.Items {
			if _, err := p.scrubStaticTokenUser(ctx, &users.Items[i], id); err != nil {
				return err
			}
		}
	}
	return nil
}

// ensureStaticTokenUserOnce is the single-attempt logic for ensureStaticTokenUser.
func (p *TokenLogin) ensureStaticTokenUserOnce(ctx context.Context, id identity.StaticToken) (*tenancyv1alpha1.User, error) {
	labelSelector := identity.LabelSubject + "=" + id.Sub
	users, err := p.railgridClient.Users().List(ctx, metav1.ListOptions{LabelSelector: labelSelector})
	if err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}

	now := metav1.Now()

	if len(users.Items) > 0 {
		user := &users.Items[0]

		// Users created before the email/name stopped being token-derived
		// still carry the token; rewrite them on their next login. Checked
		// on the in-memory copy so an already-clean User costs no extra
		// request. A conflict here is retried by ensureStaticTokenUser.
		if user.Spec.Email != "" || user.Spec.Name != id.RBACIdentity {
			if user, err = p.scrubStaticTokenUser(ctx, user, id); err != nil {
				return nil, err
			}
		}

		if identity.SetRBACIdentityLabel(user) {
			if user, err = p.railgridClient.Users().Update(ctx, user, metav1.UpdateOptions{}); err != nil {
				return nil, fmt.Errorf("labelling static-token user %s: %w", id.UserName, err)
			}
		}

		// Update status with last login (best-effort, ignore conflicts here).
		user.Status.Active = true
		user.Status.LastLogin = &now
		_, _ = p.railgridClient.Users().UpdateStatus(ctx, user, metav1.UpdateOptions{})

		// Workspace creation and User.spec.DefaultCluster patching are
		// owned by the organization bootstrap controller (it materializes
		// the personal Org's default child Workspace and writes its path
		// into User.spec.DefaultCluster once Ready).
		return user, nil
	}

	// Create new user with a DETERMINISTIC name derived from the token hash.
	// Using GenerateName here is racy: two concurrent logins both miss the
	// List above and both create a user with a different random name, so the
	// AlreadyExists guard never fires and we get duplicate users for one token.
	// A stable name makes a racing create collide → AlreadyExists → reuse.
	//
	// Nothing human-facing is derived from the token text: the email and
	// display name are readable by every fellow org member, so they carry only
	// the RBAC identity (a hash), which --admin-users can also match on.
	user := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{
			Name:       id.UserName,
			Finalizers: []string{tenancyv1alpha1.CleanupFinalizer},
			Labels: map[string]string{
				identity.LabelSubject:           id.Sub,
				"tenants.railgrid.ai/auth-type": "static-token",
			},
		},
		Spec: tenancyv1alpha1.UserSpec{
			Name:         id.RBACIdentity,
			RBACIdentity: id.RBACIdentity,
		},
	}
	identity.SetRBACIdentityLabel(user)

	created, err := p.railgridClient.Users().Create(ctx, user, metav1.CreateOptions{})
	if err != nil {
		// Concurrent login won the race — reuse the existing user by name.
		if apierrors.IsAlreadyExists(err) {
			existing, getErr := p.railgridClient.Users().Get(ctx, id.UserName, metav1.GetOptions{})
			if getErr != nil {
				return nil, fmt.Errorf("getting user after create conflict: %w", getErr)
			}
			return existing, nil
		}
		return nil, fmt.Errorf("creating user: %w", err)
	}

	// Update status (best-effort).
	created.Status.Active = true
	created.Status.LastLogin = &now
	_, _ = p.railgridClient.Users().UpdateStatus(ctx, created, metav1.UpdateOptions{})

	// Workspace creation + User.spec.DefaultCluster patching is owned
	// by the organization bootstrap controller, not the auth path.
	// See ensureStaticTokenUserOnce for the matching comment in the
	// already-exists branch.
	return created, nil
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`)
}

// waitForDefaultCluster blocks until User.spec.defaultCluster is
// populated by the organization bootstrap controller, or the budget
// runs out. Returns the most recent User snapshot. The first iteration
// short-circuits when DefaultCluster is already set, so warm-path
// requests pay no cost — only the very first request after a fresh
// user creation pays the cold-start wait while Step E + G + H + I + J
// of the bootstrap reconciler complete.
func (p *TokenLogin) waitForDefaultCluster(ctx context.Context, user *tenancyv1alpha1.User) *tenancyv1alpha1.User {
	if user.Spec.DefaultCluster != "" {
		return user
	}
	const (
		pollInterval = 500 * time.Millisecond
		pollTimeout  = 90 * time.Second
	)
	start := time.Now()
	deadline := start.Add(pollTimeout)
	for {
		fresh, err := p.railgridClient.Users().Get(ctx, user.Name, metav1.GetOptions{})
		if err == nil && fresh.Spec.DefaultCluster != "" {
			if elapsed := time.Since(start); elapsed > pollInterval {
				p.logger.Info("Waited for bootstrap controller to populate User.spec.defaultCluster", "user", user.Name, "waited", elapsed.String())
			}
			return fresh
		}
		if time.Now().After(deadline) {
			p.logger.Info("User.spec.defaultCluster still empty after poll", "user", user.Name, "waited", pollTimeout.String())
			return user
		}
		select {
		case <-ctx.Done():
			return user
		case <-time.After(pollInterval):
		}
	}
}

// HandleTokenLoginRateLimited wraps HandleTokenLogin with rate limiting.
// This should be used when registering the route to protect against brute force attacks.
// In devMode the limiter is bypassed: dev clusters share a single client IP
// (localhost) across many test/CLI invocations, which trivially exhausts the
// per-IP bucket and is not a realistic threat model for dev.
func (p *TokenLogin) HandleTokenLoginRateLimited(w http.ResponseWriter, r *http.Request) {
	if p.devMode {
		p.HandleTokenLogin(w, r)
		return
	}
	p.limiter.Middleware(p.HandleTokenLogin)(w, r)
}

// HandleTokenLogin handles static token login requests.
// POST /services/authentication/token-login with body {"token": "<token>"}
// Returns a LoginResponse with kubeconfig pointing to the user's workspace.
// Note: This handler should be wrapped with rate limiting using HandleTokenLoginRateLimited
// when registering routes to prevent brute force attacks.
func (p *TokenLogin) HandleTokenLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"Method not allowed","reason":"MethodNotAllowed","code":405}`)
		return
	}

	// The token arrives in the body. At login it is an input, not yet a
	// credential: this route is reached anonymously, and the Authorization
	// header of an admitted request is not passed on to handlers.
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.Token == "" {
		writeUnauthorized(w)
		return
	}
	token := body.Token

	// Validate token against static tokens.
	// Use constant-time comparison to prevent timing side-channel attacks.
	validToken := false
	for _, staticToken := range p.staticAuthTokens {
		if staticToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(staticToken)) == 1 {
			validToken = true
			break
		}
	}
	if !validToken {
		writeUnauthorized(w)
		return
	}

	ctx := r.Context()

	// Ensure user and workspace exist.
	user, err := p.ensureStaticTokenUser(ctx, identity.NewStaticToken(token))
	if err != nil {
		p.logger.Error(err, "failed to ensure static token user")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"failed to create user","reason":"InternalError","code":500}`)
		return
	}
	// Wait for the bootstrap controller to populate DefaultCluster so
	// the kubeconfig server URL includes /clusters/{hash}. Without
	// this a client that logs in and runs kubectl immediately gets a
	// server URL without a cluster.
	user = p.waitForDefaultCluster(ctx, user)

	// Generate kubeconfig pointing to the user's workspace.
	kubeconfigBytes, err := p.generateStaticTokenKubeconfig(user, token)
	if err != nil {
		p.logger.Error(err, "failed to generate kubeconfig")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"failed to generate kubeconfig","reason":"InternalError","code":500}`)
		return
	}

	// Build response.
	resp := tenancyv1alpha1.LoginResponse{
		Kubeconfig: kubeconfigBytes,
		Email:      user.Spec.Email,
		UserID:     user.Name,
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		p.logger.Error(err, "failed to encode login response")
	}
}

// generateStaticTokenKubeconfig builds a kubeconfig for a static token user.
func (p *TokenLogin) generateStaticTokenKubeconfig(user *tenancyv1alpha1.User, token string) ([]byte, error) {
	config := clientcmdapi.NewConfig()

	serverURL := p.externalURL
	if user.Spec.DefaultCluster != "" {
		serverURL = strings.TrimSuffix(p.externalURL, "/") + "/clusters/" + user.Spec.DefaultCluster
	}

	config.Clusters["railgrid"] = &clientcmdapi.Cluster{
		Server:                serverURL,
		InsecureSkipTLSVerify: p.devMode,
	}

	config.AuthInfos["railgrid"] = &clientcmdapi.AuthInfo{
		Token: token,
	}

	config.Contexts["railgrid"] = &clientcmdapi.Context{
		Cluster:  "railgrid",
		AuthInfo: "railgrid",
	}

	config.CurrentContext = "railgrid"

	return clientcmd.Write(*config)
}
