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

// Package channel reconciles Channels: whether the spec says enough for its
// type to send, whether its Secret is there with the keys that needs, which
// Agent talks on it, and the URL its chat service posts to. Nothing here
// posts a message: the test verb does, when a person asks. What a Channel
// sets up outside kcp is owned here:
//
//   - a discord Channel that receives has its gateway connection opened and
//     closed (Gateway), since Discord delivers messages over nothing else;
//   - a telegram Channel with spec.receive has its bot's webhook pointed at
//     the channel's inbound URL, again whenever the URL, the secret token or
//     the bot token change (status.inboundRegistered is their fingerprint),
//     and unregistered when it no longer receives;
//   - a token the add-on was granted with OAuth is refreshed before it
//     expires (Grants), the requeue paced by its expiry.
//
// ChannelFinalizer is added before any of it, and on delete the webhook is
// unregistered, the OAuth grant revoked and the chats' sessions forgotten
// before the Channel goes. A dependency that is gone (the Secret, a token
// Telegram no longer takes) is nothing left to undo; any other failure is
// retried.
package channel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
)

// Reconciler keeps every Channel's status.
type Reconciler struct {
	Manager mcmanager.Manager
	// PublicURL and Key mint inbound URLs; either empty mints none.
	PublicURL string
	Key       []byte
	// Gateway holds the Discord gateway connections; nil opens none.
	Gateway Gateway
	// Sessions forgets a deleted channel's chats; nil forgets nothing.
	Sessions Sessions
	// Grants refreshes and revokes OAuth grants (oauth.Flow); nil does
	// neither.
	Grants Grants
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Sessions is the add-on's store as the finalizer uses it.
type Sessions interface {
	DeleteChannelSessions(ctx context.Context, cluster, channel string) error
	DeleteCommandMarks(ctx context.Context, cluster, channelUID string) error
}

// Grants is the OAuth flow as the reconciler drives it.
type Grants interface {
	// Refresh refreshes a token due to expire and says when to call again
	// (zero: never).
	Refresh(ctx context.Context, c client.Client, ch *agentsv1alpha1.Channel) (time.Time, error)
	// Revoke revokes the token the add-on was granted, if it still is the
	// channel's.
	Revoke(ctx context.Context, c client.Reader, ch *agentsv1alpha1.Channel) error
}

// Gateway is the Discord gateway (package discord) as the reconciler drives
// it: a connection per receiving discord Channel, kept in line with its bot
// token.
type Gateway interface {
	Ensure(ctx context.Context, c client.Client, cluster, name, token string) error
	Remove(cluster, name string)
}

// SetupWithManager wires the reconciler: a Channel is reconciled when it
// changes, when its Secret does, and when any Agent does (which one talks on
// it can move).
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-channel").
		For(&agentsv1alpha1.Channel{}).
		Watches(&corev1.Secret{}, channelsNamingSecret).
		Watches(&agentsv1alpha1.Agent{}, allChannels).
		Complete(r)
}

func channelsNamingSecret(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return shared.Enqueue(name, cl, func() *agentsv1alpha1.ChannelList { return &agentsv1alpha1.ChannelList{} },
		func(list *agentsv1alpha1.ChannelList, obj client.Object) []string {
			if obj.GetNamespace() != agentsv1alpha1.SecretNamespace {
				return nil
			}
			var out []string
			for i := range list.Items {
				if ref := list.Items[i].Spec.SecretRef; ref != nil && ref.Name == obj.GetName() {
					out = append(out, list.Items[i].Name)
				}
			}
			return out
		})
}

func allChannels(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return shared.Enqueue(name, cl, func() *agentsv1alpha1.ChannelList { return &agentsv1alpha1.ChannelList{} },
		func(list *agentsv1alpha1.ChannelList, _ client.Object) []string {
			var out []string
			for i := range list.Items {
				out = append(out, list.Items[i].Name)
			}
			return out
		})
}

// Reconcile handles one Channel.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	var ch agentsv1alpha1.Channel
	if err := c.Get(ctx, req.NamespacedName, &ch); err != nil {
		if apierrors.IsNotFound(err) && r.Gateway != nil {
			r.Gateway.Remove(req.ClusterName.String(), req.Name)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	cluster := req.ClusterName.String()
	if !ch.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, c, cluster, &ch)
	}
	// Persisted before anything is set up outside kcp.
	if controllerutil.AddFinalizer(&ch, agentsv1alpha1.ChannelFinalizer) {
		if err := c.Update(ctx, &ch); err != nil && !apierrors.IsConflict(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	status := ch.Status.DeepCopy()
	status.ObservedGeneration = ch.Generation

	valid := Validate(&ch.Spec)
	credential, err := resolveCredential(ctx, c, &ch)
	if err != nil {
		return ctrl.Result{}, err
	}
	var result ctrl.Result
	var refreshErr error
	if r.Grants != nil && credential.Reason == "" {
		var next time.Time
		next, refreshErr = r.Grants.Refresh(ctx, c, &ch)
		switch {
		case refreshErr != nil:
			credential = shared.Fail(agentsv1alpha1.ReasonTokenRefreshFailed, refreshErr.Error())
		case !next.IsZero():
			// Paced by the token's expiry: the service cannot be watched.
			result.RequeueAfter = max(next.Sub(r.now()), time.Second)
		}
	}
	gen := ch.Generation
	shared.SetCondition(&status.Conditions, gen, agentsv1alpha1.ConditionValidated, agentsv1alpha1.ReasonValid, valid.Reason, valid.Message)
	shared.SetCondition(&status.Conditions, gen, agentsv1alpha1.ConditionCredentialResolved, agentsv1alpha1.ReasonValid, credential.Reason, credential.Message)
	ready := shared.OK("the channel can send")
	if valid.Reason != "" || credential.Reason != "" {
		ready = shared.Fail(agentsv1alpha1.ReasonNotReady, "see Validated and CredentialResolved")
	}
	shared.SetCondition(&status.Conditions, gen, agentsv1alpha1.ConditionReady, agentsv1alpha1.ReasonReady, ready.Reason, ready.Message)

	var agents agentsv1alpha1.AgentList
	if err := c.List(ctx, &agents); err != nil {
		return ctrl.Result{}, err
	}
	status.AgentRef = ""
	if owner := shared.ChannelOwner(agents.Items, ch.Name); owner != nil {
		status.AgentRef = owner.Name
	}
	gatewayErr := r.gateway(ctx, c, cluster, &ch, status, valid.Reason == "" && credential.Reason == "")
	if ch.Spec.Inbound() {
		if url := inboundtoken.URL(r.PublicURL, r.Key, inboundtoken.Channel, cluster, ch.Name); url != "" {
			status.InboundURL = url
		}
	} else {
		status.InboundURL = ""
	}
	inboundErr := r.inbound(ctx, c, cluster, &ch, status)

	if !equalStatus(&ch.Status, status) {
		ch.Status = *status
		if err := c.Status().Update(ctx, &ch); err != nil && !apierrors.IsConflict(err) {
			return ctrl.Result{}, err
		}
	}
	// A refused gateway connection, webhook registration or refresh is a
	// call to the service that failed: retried with backoff.
	if err := errors.Join(gatewayErr, inboundErr, refreshErr); err != nil {
		return ctrl.Result{}, err
	}
	return result, nil
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// receives reports whether the channel's telegram bot should post to it:
// spec.receive on a telegram channel, and an address to post to.
func (r *Reconciler) receives(cluster string, ch *agentsv1alpha1.Channel) (url string, ok bool) {
	if !ch.Spec.Receive || ch.Spec.Type != agentsv1alpha1.ChannelTelegram {
		return "", false
	}
	url = inboundtoken.URL(r.PublicURL, r.Key, inboundtoken.Channel, cluster, ch.Name)
	return url, url != ""
}

// fingerprint names a telegram registration: the URL, the secret token
// Telegram sends back and the bot token it was made with, hashed.
func fingerprint(url, secret, token string) string {
	sum := sha256.Sum256([]byte(url + "\x00" + secret + "\x00" + token))
	return hex.EncodeToString(sum[:])[:32]
}

// inbound keeps a telegram bot's webhook where the channel says: registered
// (again) when the channel receives and the fingerprint moved, unregistered
// when it no longer does.
func (r *Reconciler) inbound(ctx context.Context, c client.Client, cluster string, ch *agentsv1alpha1.Channel, status *agentsv1alpha1.ChannelStatus) error {
	url, want := r.receives(cluster, ch)
	if !want {
		apimeta.RemoveStatusCondition(&status.Conditions, agentsv1alpha1.ConditionInboundRegistered)
		if status.InboundRegistered == "" {
			return nil
		}
		if err := unregister(ctx, c, ch); err != nil {
			return err
		}
		status.InboundRegistered = ""
		return nil
	}
	fail := func(message string) {
		shared.SetCondition(&status.Conditions, ch.Generation, agentsv1alpha1.ConditionInboundRegistered, agentsv1alpha1.ReasonRegistered,
			agentsv1alpha1.ReasonRegistrationFailed, message)
	}
	cred, err := channels.ReadCredential(ctx, c, ch)
	if errors.Is(err, channels.ErrNoCredential) {
		// The Secret is watched: registered once it is there.
		fail(err.Error())
		return nil
	}
	if err != nil {
		return err
	}
	if cred.Token == "" {
		fail("the channel's secret has no bot token")
		return nil
	}
	secret := inboundtoken.Token(r.Key, inboundtoken.TelegramSecret, cluster, ch.Name)
	fp := fingerprint(url, secret, cred.Token)
	if status.InboundRegistered != fp {
		if err := channels.SetTelegramWebhook(ctx, cred.Token, url, secret); err != nil {
			fail(err.Error() + "; the URL must be reachable over HTTPS")
			return err
		}
		status.InboundRegistered = fp
	}
	shared.SetCondition(&status.Conditions, ch.Generation, agentsv1alpha1.ConditionInboundRegistered, agentsv1alpha1.ReasonRegistered, "",
		"Telegram sends the bot's messages to the channel's inbound URL")
	return nil
}

// unregister deletes the bot's webhook. A Secret or token that is gone, or
// one Telegram no longer takes, cannot reach the registration and has
// nothing to undo.
func unregister(ctx context.Context, c client.Reader, ch *agentsv1alpha1.Channel) error {
	cred, err := channels.ReadCredential(ctx, c, ch)
	if errors.Is(err, channels.ErrNoCredential) {
		return nil
	}
	if err != nil {
		return err
	}
	if cred.Token == "" {
		return nil
	}
	err = channels.DeleteTelegramWebhook(ctx, cred.Token)
	if errors.Is(err, channels.ErrTelegramUnauthorized) {
		return nil
	}
	return err
}

// cleanupGiveUp is how long a deleted channel waits for a chat service it
// must tell (Telegram's deleteWebhook, an OAuth revoke) before it is let go:
// one that cannot be reached must not hold the deletion forever. What was
// not undone is said on the Channel (CleanedUp False, GaveUp) and logged
// before the finalizer is released. The add-on's own rows are always purged.
const cleanupGiveUp = 10 * time.Minute

// finalize undoes what the channel set up outside kcp, then lets it go.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, cluster string, ch *agentsv1alpha1.Channel) error {
	if r.Gateway != nil {
		r.Gateway.Remove(cluster, ch.Name)
	}
	if !controllerutil.ContainsFinalizer(ch, agentsv1alpha1.ChannelFinalizer) {
		return nil
	}
	var external []error
	// Not gated on status alone: a registration made just before a crash
	// that kept it from status is still undone. deleteWebhook of a bot with
	// none is a no-op.
	if ch.Spec.Type == agentsv1alpha1.ChannelTelegram && (ch.Spec.Receive || ch.Status.InboundRegistered != "") {
		if err := unregister(ctx, c, ch); err != nil {
			external = append(external, fmt.Errorf("unregistering the telegram webhook: %w", err))
		}
	}
	if r.Grants != nil {
		if err := r.Grants.Revoke(ctx, c, ch); err != nil {
			external = append(external, fmt.Errorf("revoking the OAuth grant: %w", err))
		}
	}
	if r.Sessions != nil {
		if err := r.Sessions.DeleteChannelSessions(ctx, cluster, ch.Name); err != nil {
			return fmt.Errorf("forgetting the chats of channel %s: %w", ch.Name, err)
		}
		if err := r.Sessions.DeleteCommandMarks(ctx, cluster, string(ch.UID)); err != nil {
			return fmt.Errorf("forgetting the commands of channel %s: %w", ch.Name, err)
		}
	}
	if err := errors.Join(external...); err != nil {
		if r.now().Sub(ch.DeletionTimestamp.Time) < cleanupGiveUp {
			return fmt.Errorf("channel %s: %w", ch.Name, err) // backoff
		}
		klog.FromContext(ctx).Error(err, "giving up undoing what the channel set up at its chat service; letting it go", "channel", ch.Name, "cluster", cluster)
		if shared.SetCondition(&ch.Status.Conditions, ch.Generation, agentsv1alpha1.ConditionCleanedUp, agentsv1alpha1.ReasonValid,
			agentsv1alpha1.ReasonGaveUp, clip("gave up after "+cleanupGiveUp.String()+": "+err.Error(), 1024)) {
			if err := c.Status().Update(ctx, ch); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
				return err
			}
			if err := c.Get(ctx, client.ObjectKeyFromObject(ch), ch); err != nil {
				return client.IgnoreNotFound(err)
			}
		}
	}
	klog.FromContext(ctx).V(2).Info("Channel cleaned up", "channel", ch.Name, "cluster", cluster)
	controllerutil.RemoveFinalizer(ch, agentsv1alpha1.ChannelFinalizer)
	if err := c.Update(ctx, ch); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return err
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// gateway opens the Discord gateway connection of a discord Channel that
// receives (a bot token, a usable spec, and an Agent that talks on it) and
// closes any other's, saying which in GatewayConnected.
func (r *Reconciler) gateway(ctx context.Context, c client.Client, cluster string, ch *agentsv1alpha1.Channel, status *agentsv1alpha1.ChannelStatus, usable bool) error {
	if r.Gateway == nil {
		return nil
	}
	if ch.Spec.Type != agentsv1alpha1.ChannelDiscord || webhookTarget(&ch.Spec) || !usable || status.AgentRef == "" {
		r.Gateway.Remove(cluster, ch.Name)
		apimeta.RemoveStatusCondition(&status.Conditions, agentsv1alpha1.ConditionGatewayConnected)
		return nil
	}
	cred, err := channels.ReadCredential(ctx, c, ch)
	if err == nil && cred.Token == "" {
		err = errors.New("the channel's secret has no token")
	}
	if err == nil {
		err = r.Gateway.Ensure(ctx, c, cluster, ch.Name, cred.Token)
	}
	if err != nil {
		r.Gateway.Remove(cluster, ch.Name)
		shared.SetCondition(&status.Conditions, ch.Generation, agentsv1alpha1.ConditionGatewayConnected, agentsv1alpha1.ReasonGatewayConnected,
			agentsv1alpha1.ReasonGatewayFailed, err.Error())
		return err
	}
	shared.SetCondition(&status.Conditions, ch.Generation, agentsv1alpha1.ConditionGatewayConnected, agentsv1alpha1.ReasonGatewayConnected, "",
		"the bot receives messages over the Discord gateway")
	return nil
}

// webhookTarget reports a target that is an incoming-webhook URL, which
// needs no token.
func webhookTarget(spec *agentsv1alpha1.ChannelSpec) bool {
	return strings.HasPrefix(spec.Target, "https://")
}

// NeedsToken reports whether the type, as configured, sends with a token.
func NeedsToken(spec *agentsv1alpha1.ChannelSpec) bool {
	switch spec.Type {
	case agentsv1alpha1.ChannelSlack, agentsv1alpha1.ChannelDiscord:
		return !webhookTarget(spec)
	default:
		return true
	}
}

// Validate is the first problem with a Channel's spec on its own terms.
func Validate(spec *agentsv1alpha1.ChannelSpec) shared.Verdict {
	target := strings.TrimSpace(spec.Target)
	switch spec.Type {
	case agentsv1alpha1.ChannelTelegram:
		if target == "" {
			return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.target is required: the Telegram chat id messages go to")
		}
	case agentsv1alpha1.ChannelSlack, agentsv1alpha1.ChannelDiscord:
		if target == "" {
			return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.target is required: a channel id, or an incoming-webhook URL")
		}
	case agentsv1alpha1.ChannelSMTP:
		if target == "" || !strings.Contains(target, "@") {
			return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.target is required: the email address messages go to")
		}
		for _, key := range []string{"host", "from"} {
			if strings.TrimSpace(spec.Config[key]) == "" {
				return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, fmt.Sprintf("spec.config.%s is required for smtp", key))
			}
		}
	default:
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, fmt.Sprintf("spec.type %q is not telegram, slack, discord or smtp", spec.Type))
	}
	if NeedsToken(spec) && spec.SecretRef == nil {
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.secretRef is required: this channel sends with a token")
	}
	return shared.OK("the spec is usable")
}

func resolveCredential(ctx context.Context, c client.Client, ch *agentsv1alpha1.Channel) (shared.Verdict, error) {
	if ch.Spec.SecretRef == nil {
		return shared.OK("the channel needs no secret"), nil
	}
	cred, err := channels.ReadCredential(ctx, c, ch)
	if errors.Is(err, channels.ErrNoCredential) {
		return shared.Fail(agentsv1alpha1.ReasonSecretMissing, err.Error()), nil
	}
	if err != nil {
		return shared.Verdict{}, err
	}
	if NeedsToken(&ch.Spec) && cred.Token == "" {
		return shared.Fail(agentsv1alpha1.ReasonSecretIncomplete, fmt.Sprintf("secret %q has no %q key", ch.Spec.SecretRef.Name, agentsv1alpha1.SecretKeyToken)), nil
	}
	if ch.Spec.Type == agentsv1alpha1.ChannelSlack && !webhookTarget(&ch.Spec) && cred.SigningSecret == "" {
		return shared.OK(fmt.Sprintf("secret %q has the token; add %q to receive messages", ch.Spec.SecretRef.Name, agentsv1alpha1.SecretKeySigningSecret)), nil
	}
	return shared.OK(fmt.Sprintf("secret %q has what the channel needs", ch.Spec.SecretRef.Name)), nil
}

func equalStatus(a, b *agentsv1alpha1.ChannelStatus) bool {
	if a.ObservedGeneration != b.ObservedGeneration || a.AgentRef != b.AgentRef || a.InboundURL != b.InboundURL ||
		a.InboundRegistered != b.InboundRegistered || len(a.Conditions) != len(b.Conditions) {
		return false
	}
	for i := range a.Conditions {
		x, y := a.Conditions[i], b.Conditions[i]
		if x.Type != y.Type || x.Status != y.Status || x.Reason != y.Reason || x.Message != y.Message || x.ObservedGeneration != y.ObservedGeneration {
			return false
		}
	}
	return true
}
