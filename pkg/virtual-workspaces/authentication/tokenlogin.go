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
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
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
	apiURL           string
	devMode          bool
	logger           klog.Logger
	// limiter protects the login against brute force. It is keyed on the
	// client address, so it only sees through a proxy once SetTrustedProxies
	// has been called with that proxy's range.
	limiter   *ratelimit.IPRateLimiter
	telemetry telemetry.Recorder
}

// SetTelemetry installs the recorder for hub-confirmed sign-up events.
func (p *TokenLogin) SetTelemetry(r telemetry.Recorder) {
	p.telemetry = r
}

// SetTrustedProxies tells the rate limiter which connection peers are reverse
// proxies whose X-Forwarded-For may be believed.
func (p *TokenLogin) SetTrustedProxies(prefixes []netip.Prefix) {
	p.limiter.SetTrustedProxies(prefixes)
}

// NewTokenLogin creates a TokenLogin. apiURL is kcp's public address, which
// minted kubeconfigs point at.
func NewTokenLogin(railgridClient tenancyclient.TenantsV1alpha1Interface, staticAuthTokens []string, apiURL string, devMode bool) *TokenLogin {
	return &TokenLogin{
		railgridClient:   railgridClient,
		staticAuthTokens: staticAuthTokens,
		apiURL:           apiURL,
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

// errAccountBeingDeleted refuses a sign-in to an account whose deletion has
// not finished: the identity gets a new account once the old one is gone.
var errAccountBeingDeleted = errors.New("this account is being deleted; sign in again in a moment to start a new one")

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
		if user.DeletionTimestamp != nil {
			return nil, errAccountBeingDeleted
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
	// the RBAC identity (a hash), which --management-users can also match on.
	user := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{
			Name: id.UserName,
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
			if existing.DeletionTimestamp != nil {
				return nil, errAccountBeingDeleted
			}
			return existing, nil
		}
		return nil, fmt.Errorf("creating user: %w", err)
	}
	if p.telemetry != nil {
		p.telemetry.Record(ctx, "user_signed_up", map[string]string{"method": "token", "source": "organic"})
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
	if errors.Is(err, errAccountBeingDeleted) {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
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
	return kubeconfig.Options{ExternalURL: p.apiURL, DevMode: p.devMode}.Write("railgrid", user.Spec.DefaultCluster, token)
}
