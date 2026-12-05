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
// sends to the chat service: the test verb does, when a person asks. A
// discord Channel that receives has its gateway connection opened and closed
// here (Gateway), since Discord delivers messages over nothing else.
package channel

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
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
	if !ch.DeletionTimestamp.IsZero() {
		if r.Gateway != nil {
			r.Gateway.Remove(req.ClusterName.String(), ch.Name)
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
	gatewayErr := r.gateway(ctx, c, req.ClusterName.String(), &ch, status, valid.Reason == "" && credential.Reason == "")
	if ch.Spec.Inbound() {
		if url := inboundtoken.URL(r.PublicURL, r.Key, inboundtoken.Channel, req.ClusterName.String(), ch.Name); url != "" {
			status.InboundURL = url
		}
	} else {
		status.InboundURL = ""
	}

	if !equalStatus(&ch.Status, status) {
		ch.Status = *status
		if err := c.Status().Update(ctx, &ch); err != nil && !apierrors.IsConflict(err) {
			return ctrl.Result{}, err
		}
	}
	// A refused connection is a call to Discord that failed: retried with
	// backoff.
	return ctrl.Result{}, gatewayErr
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
	if a.ObservedGeneration != b.ObservedGeneration || a.AgentRef != b.AgentRef || a.InboundURL != b.InboundURL || len(a.Conditions) != len(b.Conditions) {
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
