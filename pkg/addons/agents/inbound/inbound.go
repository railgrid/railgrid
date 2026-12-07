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

// Package inbound is the agents add-on's public listener: the one address
// of the add-on that kcp does not route. GitHub, Telegram and Slack post to
// it with no credential kcp would know: a Webhook's sender, and what people
// write to an Agent on a Channel.
//
//	POST /webhooks/{cluster}/{webhook}/{token}  a delivery to a Webhook
//	POST /channels/{cluster}/{channel}/{token}  a Telegram update, a Slack
//	                                            event
//	GET  /oauth/callback                        the end of a Channel's OAuth
//	                                            sign-in (channels/oauth)
//	GET  /healthz
//
// Everything else the add-on serves goes through kcp, which authenticates
// and authorizes it. Here the token in the path is the credential: an HMAC
// over the object and its workspace (internal/inboundtoken), which the
// reconcilers write into status as the URL to paste. A channel delivery must
// also carry the chat service's own proof: Slack's request signature, or the
// secret token Telegram was registered with. A request that fails either is
// refused before anything is read or recorded.
//
// The listener then acts as the add-on, in the workspace the path names,
// through its export's virtual workspace: a Webhook's delivery is recorded
// for the Webhook reconciler to fan out through its Triggers, a channel
// message becomes a Run of the Agent that talks on the Channel.
//
// The hub's public route to an add-on (the GET-only, header-stripping proxy
// of the ui resource the code add-on's GitHub sign-in uses) cannot carry a
// webhook: those are POSTs whose headers are the event and its signature.
// So the listener is the add-on's own, on AGENTS_PUBLIC_ADDR, and whoever
// runs the add-on exposes it (an Ingress, a tunnel) at AGENTS_PUBLIC_URL.
package inbound

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels/oauth"
	"github.com/railgrid/railgrid/pkg/addons/agents/chat"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/agents/webhooks"
	"github.com/railgrid/railgrid/pkg/addons/sdk/statuspage"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// channelBodyLimit bounds a chat service's post.
const channelBodyLimit = 256 << 10

// Options configures the listener.
type Options struct {
	// Clusters reaches the workspaces that bound the add-on, as the add-on.
	Clusters virtualworkspace.Clusters
	// Store keeps deliveries, run inputs and channel state.
	Store store.Store
	// Key checks the tokens.
	Key []byte
	// Chat handles what people write on a Channel: commands, and Runs. Nil
	// is a Receiver on Store, without the inbox commands.
	Chat *chat.Receiver
	// OAuth completes a Channel's OAuth sign-in; nil serves no callback.
	OAuth *oauth.Flow
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Handler serves the public listener.
func Handler(opts Options) http.Handler {
	h := &handler{opts: opts}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+inboundtoken.WebhooksPath+"{cluster}/{name}/{token}", h.webhook)
	mux.HandleFunc("POST "+inboundtoken.ChannelsPath+"{cluster}/{name}/{token}", h.channel)
	if opts.OAuth != nil {
		mux.HandleFunc("GET "+oauth.CallbackPath, h.oauthCallback)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	return mux
}

type handler struct {
	opts Options
}

func (h *handler) now() time.Time {
	if h.opts.Now != nil {
		return h.opts.Now()
	}
	return time.Now()
}

// workspace checks the token for purpose and returns the add-on's client in
// the path's workspace, answering the request itself when it cannot.
func (h *handler) workspace(w http.ResponseWriter, r *http.Request, purpose string) (client.Client, bool) {
	cluster, name, token := r.PathValue("cluster"), r.PathValue("name"), r.PathValue("token")
	if !virtualworkspace.IsClusterID(cluster) || !inboundtoken.Valid(h.opts.Key, purpose, cluster, name, token) {
		http.Error(w, "invalid token", http.StatusForbidden)
		return nil, false
	}
	ws, err := h.opts.Clusters.GetCluster(r.Context(), multicluster.ClusterName(cluster))
	if err != nil {
		// A workspace that unbound the add-on, or one not engaged yet.
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return nil, false
	}
	return ws.GetClient(), true
}

// webhook records a delivery to the Webhook, pending, and answers 202 with
// its id: the one write a POST makes. The Webhook reconciler fans it out
// to Runs. A failed write is a 503, which the sender retries; a webhook
// being deleted takes nothing.
func (h *handler) webhook(w http.ResponseWriter, r *http.Request) {
	c, ok := h.workspace(w, r, inboundtoken.Webhook)
	if !ok {
		return
	}
	cluster, name := r.PathValue("cluster"), r.PathValue("name")
	var wh agentsv1alpha1.Webhook
	if err := c.Get(r.Context(), types.NamespacedName{Name: name}, &wh); err != nil {
		answerGetError(w, err)
		return
	}
	if !wh.DeletionTimestamp.IsZero() {
		http.Error(w, "this webhook is being deleted", http.StatusGone)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, webhooks.BodyLimit+1))
	if err != nil {
		// A body cut short is not the event: judged, it would be a false
		// "filtered" the sender never retries.
		http.Error(w, "reading the body: "+err.Error(), http.StatusBadRequest)
		return
	}
	truncated := len(body) > webhooks.BodyLimit
	if truncated {
		body = body[:webhooks.BodyLimit]
	}
	d, err := webhooks.Record(r.Context(), h.opts.Store, cluster, &wh, webhooks.Delivery{
		Headers: r.Header, Body: body, Truncated: truncated, SenderID: r.Header.Get("X-GitHub-Delivery"),
	}, h.now())
	if err != nil {
		klog.FromContext(r.Context()).Error(err, "recording a webhook delivery", "webhook", name, "cluster", cluster)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusAccepted, webhooks.ResultOf(d))
}

// channel turns a verified message into a Run of the Agent that talks on the
// Channel (package chat). Slack wants an answer within three seconds, so the
// answer is the Run, not the reply: the reply goes back to the chat when the
// turn ends. A slash command is answered in the chat at once.
func (h *handler) channel(w http.ResponseWriter, r *http.Request) {
	c, ok := h.workspace(w, r, inboundtoken.Channel)
	if !ok {
		return
	}
	cluster, name := r.PathValue("cluster"), r.PathValue("name")
	logger := klog.FromContext(r.Context()).WithValues("channel", name, "cluster", cluster)
	var ch agentsv1alpha1.Channel
	if err := c.Get(r.Context(), types.NamespacedName{Name: name}, &ch); err != nil {
		answerGetError(w, err)
		return
	}
	if !ch.Spec.Inbound() {
		http.Error(w, "this channel does not receive messages", http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, channelBodyLimit))
	if err != nil {
		http.Error(w, "reading the body", http.StatusBadRequest)
		return
	}
	// The service's proof, before anything is parsed: the URL is shown in
	// the portal, so its token alone is not authentication.
	var message channels.Inbound
	switch ch.Spec.Type {
	case agentsv1alpha1.ChannelTelegram:
		if err := channels.VerifyTelegram(inboundtoken.Token(h.opts.Key, inboundtoken.TelegramSecret, cluster, name), r); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		message = channels.ParseTelegram(body)
	case agentsv1alpha1.ChannelSlack:
		cred, err := channels.ReadCredential(r.Context(), c, &ch)
		if err != nil {
			// Not a 401: a secret that could not be read now is not a wrong
			// one, and a 503 makes Slack send the message again.
			logger.Error(err, "reading the channel's signing secret")
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := channels.VerifySlack(cred.SigningSecret, r, body, h.now()); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		if challenge := channels.SlackChallenge(body); challenge != "" {
			writeJSON(w, http.StatusOK, map[string]string{"challenge": challenge})
			return
		}
		message = channels.ParseSlack(body)
	}
	if strings.TrimSpace(message.Text) == "" {
		w.WriteHeader(http.StatusOK) // an edit, a join, a bot's own message
		return
	}
	// A chat service talks to its bot from any chat; the channel answers the
	// one it is for.
	if target := strings.TrimSpace(ch.Spec.Target); target != "" && !strings.HasPrefix(target, "https://") && target != message.Chat {
		w.WriteHeader(http.StatusOK)
		return
	}
	// A redelivery is not filtered here: the Run's name is derived from the
	// message id (chat.Receive), so a message the service sends again names
	// the Run the first one created, and one whose Run could not be created
	// (answered 503) is tried again rather than dropped.
	reply, err := h.chat().Receive(r.Context(), c, cluster, &ch, message)
	if err != nil {
		logger.Error(err, "a channel message has no Run")
		if errors.Is(err, chat.ErrNoAgent) {
			w.WriteHeader(http.StatusOK) // nobody to answer; resending changes nothing
			return
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if reply != "" {
		// A command's answer: posted back at once, no model involved.
		if err := channels.SendTo(r.Context(), c, &ch, message.Chat, reply); err != nil {
			logger.Error(err, "answering a command in the chat")
		}
	}
	w.WriteHeader(http.StatusOK)
}

// chat is the Receiver messages go to.
func (h *handler) chat() *chat.Receiver {
	if h.opts.Chat != nil {
		return h.opts.Chat
	}
	return &chat.Receiver{Store: h.opts.Store}
}

// oauthCallback completes a Channel's OAuth sign-in: the signed state is the
// credential, and names the workspace and the Channel. The person is shown a
// page saying how it went.
func (h *handler) oauthCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := statuspage.Page{Title: "Channel connection", State: statuspage.Error}
	code := http.StatusOK
	if denied := q.Get("error"); denied != "" {
		page.Heading, page.Message = "Not connected", "The sign-in was not completed: "+denied+"."
		code = http.StatusBadRequest
	} else {
		name, err := h.opts.OAuth.Callback(r.Context(), func(ctx context.Context, cluster string) (client.Client, error) {
			if !virtualworkspace.IsClusterID(cluster) {
				return nil, errors.New("invalid state")
			}
			ws, err := h.opts.Clusters.GetCluster(ctx, multicluster.ClusterName(cluster))
			if err != nil {
				return nil, err
			}
			return ws.GetClient(), nil
		}, q.Get("state"), q.Get("code"))
		if err != nil {
			klog.FromContext(r.Context()).Error(err, "a channel's OAuth sign-in failed")
			page.Heading, page.Message = "Not connected", err.Error()
			code = http.StatusBadRequest
		} else {
			page.State, page.Heading = statuspage.Success, "Channel "+name+" connected"
			page.Message = "You can close this tab and return to Railgrid."
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = statuspage.Render(w, page)
}

func answerGetError(w http.ResponseWriter, err error) {
	if apierrors.IsNotFound(err) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	http.Error(w, "unavailable", http.StatusServiceUnavailable)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
