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

// Package toolconnection reconciles ToolConnections: Ready says whether one
// is usable as written. It does not call the source; whoever is granted the
// connection does, as the assistant that uses it. What is checked is what
// fails later and far away otherwise: an endpoint that is missing, a Secret
// that is not there or not visible to the add-on, an entry that is empty. A
// change to the Secret is a watch event, so a key written after the
// connection makes it Ready at once.
package toolconnection

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/mcpconnect"
)

const (
	// RefreshLead is how far before an OAuth access token's expiry the
	// reconciler proactively refreshes it.
	RefreshLead = 10 * time.Minute
	// minRefreshRequeue floors RequeueAfter so clock skew does not busy-loop.
	minRefreshRequeue = 30 * time.Second
	// transientRetry is the backoff when a refresh fails temporarily.
	transientRetry = time.Minute
	// conflictRetry is how soon a status write that lost to a newer object is
	// tried again.
	conflictRetry = time.Second
)

// Reconciler keeps every ToolConnection's status accurate and proactively
// refreshes expiring OAuth access tokens.
type Reconciler struct {
	Manager               mcmanager.Manager
	AllowPrivateEndpoints bool
	Refresh               func(ctx context.Context, req mcpconnect.RefreshRequest) (mcpconnect.TokenResponse, error)
	Now                   func() time.Time

	httpOnce   sync.Once
	httpClient *http.Client
}

func (r *Reconciler) now() time.Time {
	if r != nil && r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *Reconciler) client() *http.Client {
	allow := r != nil && r.AllowPrivateEndpoints
	if r == nil {
		return mcpconnect.NewHTTPClient(false)
	}
	r.httpOnce.Do(func() {
		r.httpClient = mcpconnect.NewHTTPClient(allow)
	})
	return r.httpClient
}

func (r *Reconciler) doRefresh(ctx context.Context, req mcpconnect.RefreshRequest) (mcpconnect.TokenResponse, error) {
	if r != nil && r.Refresh != nil {
		return r.Refresh(ctx, req)
	}
	req.AllowPrivate = r != nil && r.AllowPrivateEndpoints
	return mcpconnect.Refresh(ctx, r.client(), req)
}

// SetupWithManager wires the reconciler into the multicluster manager.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("ai-toolconnection").
		For(&aiv1alpha1.ToolConnection{}, mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Secret{}, connectionsForSecret).
		Complete(r)
}

// connectionsForSecret enqueues ToolConnections in the Secret's workspace
// that reference it via spec.secretRef or via the LabelToolConnection label.
func connectionsForSecret(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		if obj.GetNamespace() != aiv1alpha1.SecretNamespace {
			return nil
		}
		labels := obj.GetLabels()
		annotations := obj.GetAnnotations()
		ownerConn := strings.TrimSpace(annotations[aiv1alpha1.AnnotationToolConnection])
		if ownerConn == "" {
			ownerConn = strings.TrimSpace(labels[aiv1alpha1.LabelToolConnection])
		}
		if labels[aiv1alpha1.LabelOAuthScope] == string(aiv1alpha1.ToolConnectionOAuthScopeUser) {
			if ownerConn == "" {
				return nil
			}
			return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: ownerConn}}}
		}
		var connections aiv1alpha1.ToolConnectionList
		if err := cl.GetClient().List(ctx, &connections); err != nil {
			klog.FromContext(ctx).Error(err, "listing tool connections for a secret event")
			if ownerConn != "" {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: ownerConn}}}
			}
			return nil
		}
		seen := map[string]bool{}
		var requests []reconcile.Request
		add := func(connName string) {
			if connName == "" || seen[connName] {
				return
			}
			seen[connName] = true
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: connName}})
		}
		add(ownerConn)
		for _, tc := range connections.Items {
			if tc.Spec.SecretRef != nil && tc.Spec.SecretRef.Name == obj.GetName() {
				add(tc.Name)
			}
		}
		return requests
	}), name)
}

// Reconcile validates one ToolConnection, refreshes expiring OAuth tokens, and
// schedules the next wake-up ahead of token expiry.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	var tc aiv1alpha1.ToolConnection
	if err := c.Get(ctx, req.NamespacedName, &tc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if tc.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	res, err := r.reconcileConnection(ctx, c, &tc)
	if err != nil {
		return ctrl.Result{}, err
	}
	return res, nil
}

type outcome struct {
	reason          string
	message         string
	oauthAuthorized bool
	authorizedUsers int
	tokenExpiresAt  *metav1.Time
	requeueAfter    time.Duration
}

func (r *Reconciler) reconcileConnection(ctx context.Context, c client.Client, tc *aiv1alpha1.ToolConnection) (ctrl.Result, error) {
	out, err := r.evaluateAndRefresh(ctx, c, tc)
	if err != nil {
		return ctrl.Result{}, err
	}

	condition := metav1.Condition{
		Type:               aiv1alpha1.ConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             aiv1alpha1.ReasonReady,
		Message:            out.message,
		ObservedGeneration: tc.Generation,
	}
	if out.reason != "" {
		condition.Status = metav1.ConditionFalse
		condition.Reason = out.reason
	}
	status := tc.Status.DeepCopy()
	status.ObservedGeneration = tc.Generation
	status.OAuthAuthorized = out.oauthAuthorized
	status.AuthorizedUsers = out.authorizedUsers
	status.TokenExpiresAt = out.tokenExpiresAt
	apimeta.SetStatusCondition(&status.Conditions, condition)

	before := apimeta.FindStatusCondition(tc.Status.Conditions, aiv1alpha1.ConditionReady)
	unchanged := before != nil &&
		tc.Status.ObservedGeneration == status.ObservedGeneration &&
		tc.Status.OAuthAuthorized == status.OAuthAuthorized &&
		tc.Status.AuthorizedUsers == status.AuthorizedUsers &&
		timePtrEqual(tc.Status.TokenExpiresAt, status.TokenExpiresAt) &&
		before.Status == condition.Status &&
		before.Reason == condition.Reason &&
		before.Message == condition.Message &&
		before.ObservedGeneration == condition.ObservedGeneration
	if unchanged {
		if out.requeueAfter > 0 {
			return ctrl.Result{RequeueAfter: out.requeueAfter}, nil
		}
		return ctrl.Result{}, nil
	}

	tc.Status = *status
	if err := c.Status().Update(ctx, tc); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: conflictRetry}, nil
		}
		return ctrl.Result{}, err
	}
	if out.requeueAfter > 0 {
		return ctrl.Result{RequeueAfter: out.requeueAfter}, nil
	}
	return ctrl.Result{}, nil
}

func (r *Reconciler) evaluateAndRefresh(ctx context.Context, c client.Client, tc *aiv1alpha1.ToolConnection) (outcome, error) {
	if (tc.Spec.Type == aiv1alpha1.ToolConnectionMCP || tc.Spec.Type == aiv1alpha1.ToolConnectionHTTP) && strings.TrimSpace(tc.Spec.URL) == "" {
		return outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: fmt.Sprintf("a %s connection needs spec.url", tc.Spec.Type)}, nil
	}
	seenHeaders := map[string]bool{}
	for _, h := range tc.Spec.Headers {
		if aiv1alpha1.IsForbiddenHeaderForConnection(h.Name, tc.Spec.Type, tc.Spec.Auth.Mode) {
			return outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: fmt.Sprintf("header %q is not allowed on tool connections", h.Name)}, nil
		}
		canon := http.CanonicalHeaderKey(strings.TrimSpace(h.Name))
		if seenHeaders[canon] {
			return outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: fmt.Sprintf("duplicate header %q (case-insensitive)", h.Name)}, nil
		}
		seenHeaders[canon] = true
		if strings.TrimSpace(h.Value) == "" && strings.TrimSpace(h.SecretKey) == "" {
			return outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: fmt.Sprintf("header %q must set value or secretKey", h.Name)}, nil
		}
		if h.Value != "" && !httpguts.ValidHeaderFieldValue(strings.TrimSpace(h.Value)) {
			return outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: fmt.Sprintf("header %q contains invalid characters", h.Name)}, nil
		}
	}

	var mainSecret *corev1.Secret
	loadMainSecret := func() (*corev1.Secret, outcome, error) {
		if mainSecret != nil {
			return mainSecret, outcome{}, nil
		}
		if tc.Spec.SecretRef == nil || strings.TrimSpace(tc.Spec.SecretRef.Name) == "" {
			return nil, outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: "connection requires spec.secretRef"}, nil
		}
		var sec corev1.Secret
		err := c.Get(ctx, types.NamespacedName{Namespace: aiv1alpha1.SecretNamespace, Name: tc.Spec.SecretRef.Name}, &sec)
		switch {
		case apierrors.IsNotFound(err):
			return nil, outcome{
				reason: aiv1alpha1.ReasonSecretUnresolved,
				message: fmt.Sprintf(
					"secret %q in namespace %q is not there, or does not carry the label %s=%s the add-on requires",
					tc.Spec.SecretRef.Name, aiv1alpha1.SecretNamespace, aiv1alpha1.OwnerLabel, aiv1alpha1.Owner),
			}, nil
		case err != nil:
			return nil, outcome{}, err
		}
		if sec.Labels[aiv1alpha1.OwnerLabel] != aiv1alpha1.Owner {
			return nil, outcome{
				reason: aiv1alpha1.ReasonSecretUnresolved,
				message: fmt.Sprintf(
					"secret %q in namespace %q does not carry the label %s=%s the add-on requires",
					sec.Name, aiv1alpha1.SecretNamespace, aiv1alpha1.OwnerLabel, aiv1alpha1.Owner),
			}, nil
		}
		if sec.Labels[aiv1alpha1.LabelOAuthScope] == string(aiv1alpha1.ToolConnectionOAuthScopeUser) {
			return nil, outcome{
				reason:  aiv1alpha1.ReasonSecretUnresolved,
				message: fmt.Sprintf("secret %q is a per-user OAuth Secret and cannot be referenced via spec.secretRef", sec.Name),
			}, nil
		}
		if aiv1alpha1.SecretOwnedByOtherResource(&sec, tc.Name, tc.UID) {
			return nil, outcome{
				reason:  aiv1alpha1.ReasonSecretUnresolved,
				message: fmt.Sprintf("secret %q is owned by another resource and cannot be referenced via spec.secretRef", sec.Name),
			}, nil
		}
		mainSecret = &sec
		return mainSecret, outcome{}, nil
	}

	// Validate any secret-backed custom headers before auth checks.
	for _, h := range tc.Spec.Headers {
		if h.SecretKey == "" {
			continue
		}
		sec, bad, err := loadMainSecret()
		if err != nil {
			return outcome{}, err
		}
		if bad.reason != "" {
			return bad, nil
		}
		val := strings.TrimSpace(string(sec.Data[h.SecretKey]))
		if val == "" {
			return outcome{
				reason:  aiv1alpha1.ReasonHeaderSecretMissing,
				message: fmt.Sprintf("secret %q has no %q entry for header %q", sec.Name, h.SecretKey, h.Name),
			}, nil
		}
		if !httpguts.ValidHeaderFieldValue(val) {
			return outcome{
				reason:  aiv1alpha1.ReasonInvalidSpec,
				message: fmt.Sprintf("secret %q entry %q for header %q contains invalid characters", sec.Name, h.SecretKey, h.Name),
			}, nil
		}
	}

	switch tc.Spec.Auth.Mode {
	case aiv1alpha1.ToolConnectionAuthNone:
		if tc.Spec.Type == aiv1alpha1.ToolConnectionGitHub {
			return outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: "a github connection requires bearer or oauth authentication"}, nil
		}
		return outcome{message: "the connection needs no credential"}, nil

	case aiv1alpha1.ToolConnectionAuthBearer:
		sec, bad, err := loadMainSecret()
		if err != nil {
			return outcome{}, err
		}
		if bad.reason != "" {
			return bad, nil
		}
		key := tc.Spec.BearerSecretKey()
		if strings.TrimSpace(string(sec.Data[key])) == "" {
			return outcome{reason: aiv1alpha1.ReasonSecretIncomplete, message: fmt.Sprintf("secret %q has no %q entry", sec.Name, key)}, nil
		}
		return outcome{message: fmt.Sprintf("the credential is in secret %q", sec.Name)}, nil

	case aiv1alpha1.ToolConnectionAuthOAuth:
		if tc.Spec.Auth.OAuth == nil || tc.Spec.Auth.OAuth.AuthorizationEndpoint == "" || tc.Spec.Auth.OAuth.TokenEndpoint == "" {
			return outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: "oauth authentication requires authorizationEndpoint and tokenEndpoint"}, nil
		}
		var clientSecret string
		if key := tc.Spec.Auth.OAuth.ClientSecretKey; key != "" {
			sec, bad, err := loadMainSecret()
			if err != nil {
				return outcome{}, err
			}
			if bad.reason != "" {
				return bad, nil
			}
			clientSecret = strings.TrimSpace(string(sec.Data[key]))
			if clientSecret == "" {
				return outcome{reason: aiv1alpha1.ReasonSecretIncomplete, message: fmt.Sprintf("secret %q has no client_secret entry %q", sec.Name, key)}, nil
			}
		}
		if tc.Spec.IsUserScopedOAuth() {
			return r.reconcileUserOAuth(ctx, c, tc, clientSecret)
		}
		sec, bad, err := loadMainSecret()
		if err != nil {
			return outcome{}, err
		}
		if bad.reason != "" {
			return bad, nil
		}
		return r.reconcileWorkspaceOAuth(ctx, c, tc, sec, clientSecret)

	default:
		return outcome{reason: aiv1alpha1.ReasonInvalidSpec, message: fmt.Sprintf("unknown auth mode %q", tc.Spec.Auth.Mode)}, nil
	}
}

func (r *Reconciler) reconcileWorkspaceOAuth(ctx context.Context, c client.Client, tc *aiv1alpha1.ToolConnection, sec *corev1.Secret, clientSecret string) (outcome, error) {
	if permErr := strings.TrimSpace(sec.Annotations[aiv1alpha1.AnnotationOAuthRefreshError]); permErr != "" {
		return outcome{reason: aiv1alpha1.ReasonRefreshFailed, message: fmt.Sprintf("OAuth refresh failed (%s); reconnect in AI → Tool connections", permErr)}, nil
	}
	res := r.reconcileSecretGrant(ctx, c, tc, sec, clientSecret)
	if res.err != nil {
		return outcome{}, res.err
	}
	if !res.hasToken {
		return outcome{reason: aiv1alpha1.ReasonAuthorizationRequired, message: "OAuth sign-in required in AI → Tool connections"}, nil
	}
	if res.permErr != "" {
		return outcome{reason: aiv1alpha1.ReasonRefreshFailed, message: fmt.Sprintf("OAuth refresh failed (%s); reconnect in AI → Tool connections", res.permErr)}, nil
	}
	if res.expired {
		msg := "OAuth access token expired; reconnect in AI → Tool connections"
		if res.transientErr != "" {
			msg = fmt.Sprintf("OAuth access token expired and refresh failed (%s)", res.transientErr)
		}
		return outcome{reason: aiv1alpha1.ReasonTokenExpired, message: msg, tokenExpiresAt: res.expiresAt, requeueAfter: res.requeueAfter}, nil
	}
	return outcome{
		message:         fmt.Sprintf("workspace OAuth token active in secret %q", sec.Name),
		oauthAuthorized: true,
		tokenExpiresAt:  res.expiresAt,
		requeueAfter:    res.requeueAfter,
	}, nil
}

func (r *Reconciler) reconcileUserOAuth(ctx context.Context, c client.Client, tc *aiv1alpha1.ToolConnection, clientSecret string) (outcome, error) {
	var secrets corev1.SecretList
	if err := c.List(ctx, &secrets,
		client.InNamespace(aiv1alpha1.SecretNamespace),
		client.MatchingLabels{
			aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
			aiv1alpha1.LabelToolConnection: aiv1alpha1.ToolConnectionLabelValue(tc.Name),
			aiv1alpha1.LabelOAuthScope:     string(aiv1alpha1.ToolConnectionOAuthScopeUser),
		},
	); err != nil {
		return outcome{}, err
	}

	var (
		authorizedUsers int
		earliestExpiry  *metav1.Time
		earliestRequeue time.Duration
	)
	for i := range secrets.Items {
		sec := &secrets.Items[i]
		if ownerName := aiv1alpha1.SecretToolConnectionName(sec); ownerName != "" && ownerName != tc.Name {
			continue
		}
		if strings.TrimSpace(sec.Annotations[aiv1alpha1.AnnotationOAuthRefreshError]) != "" {
			continue
		}
		res := r.reconcileSecretGrant(ctx, c, tc, sec, clientSecret)
		if res.err != nil {
			return outcome{}, res.err
		}
		if res.hasToken && res.permErr == "" && !res.expired {
			authorizedUsers++
			if res.expiresAt != nil && (earliestExpiry == nil || res.expiresAt.Before(earliestExpiry)) {
				copyExp := *res.expiresAt
				earliestExpiry = &copyExp
			}
		}
		if res.requeueAfter > 0 && (earliestRequeue == 0 || res.requeueAfter < earliestRequeue) {
			earliestRequeue = res.requeueAfter
		}
	}

	msg := "ready for users to sign in with their own accounts"
	if authorizedUsers == 1 {
		msg = "1 user signed in with OAuth"
	} else if authorizedUsers > 1 {
		msg = fmt.Sprintf("%d users signed in with OAuth", authorizedUsers)
	}
	return outcome{
		message:         msg,
		oauthAuthorized: authorizedUsers > 0,
		authorizedUsers: authorizedUsers,
		tokenExpiresAt:  earliestExpiry,
		requeueAfter:    earliestRequeue,
	}, nil
}

type secretGrantResult struct {
	hasToken     bool
	expired      bool
	expiresAt    *metav1.Time
	requeueAfter time.Duration
	permErr      string
	transientErr string
	err          error
}

func (r *Reconciler) reconcileSecretGrant(ctx context.Context, c client.Client, tc *aiv1alpha1.ToolConnection, sec *corev1.Secret, clientSecret string) secretGrantResult {
	token := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyToken]))
	if token == "" {
		return secretGrantResult{hasToken: false}
	}
	refreshToken := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyRefreshToken]))
	expiryRaw := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyExpiry]))
	if expiryRaw == "" {
		return secretGrantResult{hasToken: true}
	}
	expiry, perr := time.Parse(time.RFC3339, expiryRaw)
	if perr != nil {
		return secretGrantResult{hasToken: true}
	}
	now := r.now()
	untilExpiry := expiry.Sub(now)
	expired := untilExpiry <= 0
	expMeta := metav1.NewTime(expiry)

	if !expired {
		if refreshAfterRaw := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyRefreshAfter])); refreshAfterRaw != "" {
			if refreshAfter, rperr := time.Parse(time.RFC3339, refreshAfterRaw); rperr == nil && now.Before(refreshAfter) {
				requeue := refreshAfter.Sub(now)
				if requeue < minRefreshRequeue {
					requeue = minRefreshRequeue
				}
				return secretGrantResult{hasToken: true, expiresAt: &expMeta, requeueAfter: requeue}
			}
		} else if untilExpiry > RefreshLead {
			requeue := untilExpiry - RefreshLead
			if requeue < minRefreshRequeue {
				requeue = minRefreshRequeue
			}
			return secretGrantResult{hasToken: true, expiresAt: &expMeta, requeueAfter: requeue}
		}
	}

	if refreshToken == "" {
		var requeue time.Duration
		if !expired {
			requeue = untilExpiry + time.Second
			if requeue < minRefreshRequeue {
				requeue = minRefreshRequeue
			}
		}
		return secretGrantResult{
			hasToken:     true,
			expired:      expired,
			expiresAt:    &expMeta,
			requeueAfter: requeue,
		}
	}

	tok, rerr := r.doRefresh(ctx, mcpconnect.RefreshRequest{
		TokenEndpoint: tc.Spec.Auth.OAuth.TokenEndpoint,
		RefreshToken:  refreshToken,
		ClientID:      tc.Spec.Auth.OAuth.ClientID,
		ClientSecret:  clientSecret,
		Resource:      tc.Spec.OAuthResource(),
		AllowPrivate:  r != nil && r.AllowPrivateEndpoints,
	})
	if rerr != nil {
		if mcpconnect.IsPermanentError(rerr) {
			var superseded *secretGrantResult
			attempt := 0
			uerr := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				target := sec
				if attempt > 0 {
					var latest corev1.Secret
					if gerr := c.Get(ctx, types.NamespacedName{Namespace: sec.Namespace, Name: sec.Name}, &latest); gerr != nil {
						return gerr
					}
					if strings.TrimSpace(string(latest.Data[aiv1alpha1.SecretKeyToken])) != token ||
						strings.TrimSpace(string(latest.Data[aiv1alpha1.SecretKeyRefreshToken])) != refreshToken {
						s := secretGrantSummaryFromSecret(r.now(), &latest)
						superseded = &s
						return nil
					}
					target = &latest
				}
				attempt++
				updated := target.DeepCopy()
				if updated.Annotations == nil {
					updated.Annotations = map[string]string{}
				}
				updated.Annotations[aiv1alpha1.AnnotationOAuthRefreshError] = rerr.Error()
				return c.Update(ctx, updated)
			})
			if superseded != nil {
				return *superseded
			}
			if uerr != nil && !apierrors.IsNotFound(uerr) {
				if apierrors.IsConflict(uerr) {
					return secretGrantResult{hasToken: true, requeueAfter: conflictRetry}
				}
				return secretGrantResult{hasToken: true, err: uerr}
			}
			return secretGrantResult{hasToken: true, permErr: rerr.Error()}
		}
		return secretGrantResult{
			hasToken:     true,
			expired:      expired,
			expiresAt:    &expMeta,
			transientErr: rerr.Error(),
			requeueAfter: transientRetry,
		}
	}

	refreshedAt := r.now()
	var newExpiryMeta *metav1.Time
	var requeue time.Duration
	var refreshAfter time.Time
	if !tok.Expiry.IsZero() {
		mt := metav1.NewTime(tok.Expiry.UTC())
		newExpiryMeta = &mt
		refreshAfter = mcpconnect.ComputeRefreshAfter(refreshedAt, tok.Expiry.UTC(), RefreshLead, minRefreshRequeue)
		requeue = refreshAfter.Sub(refreshedAt)
		if requeue < minRefreshRequeue {
			requeue = minRefreshRequeue
		}
	}

	var superseded *secretGrantResult
	attempt := 0
	uerr := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		target := sec
		if attempt > 0 {
			var latest corev1.Secret
			if gerr := c.Get(ctx, types.NamespacedName{Namespace: sec.Namespace, Name: sec.Name}, &latest); gerr != nil {
				return gerr
			}
			// If interactive re-auth or another writer already replaced the grant, keep it.
			if strings.TrimSpace(string(latest.Data[aiv1alpha1.SecretKeyToken])) != token ||
				strings.TrimSpace(string(latest.Data[aiv1alpha1.SecretKeyRefreshToken])) != refreshToken {
				s := secretGrantSummaryFromSecret(refreshedAt, &latest)
				superseded = &s
				return nil
			}
			target = &latest
		}
		attempt++
		updated := target.DeepCopy()
		if updated.Data == nil {
			updated.Data = map[string][]byte{}
		}
		updated.Data[aiv1alpha1.SecretKeyToken] = []byte(tok.AccessToken)
		if tok.RefreshToken != "" {
			updated.Data[aiv1alpha1.SecretKeyRefreshToken] = []byte(tok.RefreshToken)
		}
		if !tok.Expiry.IsZero() {
			updated.Data[aiv1alpha1.SecretKeyExpiry] = []byte(tok.Expiry.UTC().Format(time.RFC3339))
			updated.Data[aiv1alpha1.SecretKeyRefreshAfter] = []byte(refreshAfter.Format(time.RFC3339))
		} else {
			delete(updated.Data, aiv1alpha1.SecretKeyExpiry)
			delete(updated.Data, aiv1alpha1.SecretKeyRefreshAfter)
		}
		if updated.Annotations != nil {
			delete(updated.Annotations, aiv1alpha1.AnnotationOAuthRefreshError)
		}
		return c.Update(ctx, updated)
	})
	if superseded != nil {
		return *superseded
	}
	if uerr != nil {
		if apierrors.IsConflict(uerr) {
			return secretGrantResult{hasToken: true, requeueAfter: conflictRetry}
		}
		return secretGrantResult{hasToken: true, err: uerr}
	}
	return secretGrantResult{
		hasToken:     true,
		expiresAt:    newExpiryMeta,
		requeueAfter: requeue,
	}
}

func secretGrantSummaryFromSecret(now time.Time, sec *corev1.Secret) secretGrantResult {
	if permErr := strings.TrimSpace(sec.Annotations[aiv1alpha1.AnnotationOAuthRefreshError]); permErr != "" {
		return secretGrantResult{hasToken: true, permErr: permErr}
	}
	tok := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyToken]))
	if tok == "" {
		return secretGrantResult{hasToken: false}
	}
	expiryRaw := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyExpiry]))
	if expiryRaw == "" {
		return secretGrantResult{hasToken: true}
	}
	expiry, err := time.Parse(time.RFC3339, expiryRaw)
	if err != nil {
		return secretGrantResult{hasToken: true}
	}
	mt := metav1.NewTime(expiry)
	until := expiry.Sub(now)
	var requeue time.Duration
	if until > 0 {
		refreshAfter := mcpconnect.ComputeRefreshAfter(now, expiry, RefreshLead, minRefreshRequeue)
		requeue = refreshAfter.Sub(now)
		if requeue < minRefreshRequeue {
			requeue = minRefreshRequeue
		}
	}
	return secretGrantResult{
		hasToken:     true,
		expired:      until <= 0,
		expiresAt:    &mt,
		requeueAfter: requeue,
	}
}

func timePtrEqual(a, b *metav1.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Time.Equal(b.Time)
}
