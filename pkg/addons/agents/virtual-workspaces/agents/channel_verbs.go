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

package agents

// The verbs on a Channel:
//
//	POST channels/{name}/test            send a test message: {"text": ...}
//	POST channels/{name}/enable-inbound  ask for the chat service to be
//	                                     pointed at the channel's inbound URL
//	POST channels/{name}/authorize       the URL to connect it with OAuth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels/oauth"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
)

// sendTimeout bounds a call to a chat service.
const sendTimeout = 20 * time.Second

// testRequest is the body of channels/{name}/test.
type testRequest struct {
	Text string `json:"text,omitempty"`
}

// testResponse is what it answers: ok, or why not.
type testResponse struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

func (s *Server) testChannel(w http.ResponseWriter, r *http.Request, c *call) {
	var in testRequest
	if !decode(w, r, &in) {
		return
	}
	var ch agentsv1alpha1.Channel
	if !read(r.Context(), w, c, &ch) {
		return
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		text = "A test message from railgrid: this channel works."
	}
	ctx, cancel := context.WithTimeout(r.Context(), sendTimeout)
	defer cancel()
	if err := channels.SendTo(ctx, c.client, &ch, "", text); err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, channels.ErrNoCredential) {
			code = http.StatusUnprocessableEntity
		}
		writeJSON(w, code, testResponse{Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, testResponse{OK: true, Message: "sent to " + ch.Spec.Type + " " + ch.Spec.Target})
}

// enableInboundResponse is what channels/{name}/enable-inbound answers.
type enableInboundResponse struct {
	WebhookURL string `json:"webhookURL"`
	// Registered is a URL the chat service was told about. The verb only
	// asks (spec.receive); the Channel reconciler tells Telegram, and says
	// so in the channel's InboundRegistered condition. A Slack app's Request
	// URL is pasted by a person.
	Registered bool   `json:"registered"`
	Note       string `json:"note"`
}

// enableInbound persists the intent to receive: for telegram, spec.receive,
// set as the add-on (the verb is the grant), which the Channel reconciler
// turns into the bot's webhook registration; a Slack URL is handed out to
// paste.
func (s *Server) enableInbound(w http.ResponseWriter, r *http.Request, c *call) {
	var ch agentsv1alpha1.Channel
	if !read(r.Context(), w, c, &ch) {
		return
	}
	if !ch.Spec.Inbound() {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "only telegram and slack channels receive messages")
		return
	}
	url := inboundtoken.URL(s.opts.PublicURL, s.opts.Key, inboundtoken.Channel, c.Cluster, ch.Name)
	if url == "" {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "the add-on has no public address (AGENTS_PUBLIC_URL) to receive messages at")
		return
	}
	out := enableInboundResponse{WebhookURL: url}
	switch ch.Spec.Type {
	case agentsv1alpha1.ChannelTelegram:
		if !ch.Spec.Receive {
			patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"receive": true}})
			if err := c.client.Patch(r.Context(), &ch, client.RawPatch(types.MergePatchType, patch)); err != nil {
				writeError(w, err)
				return
			}
		}
		out.Note = "Telegram is being pointed at this channel; its InboundRegistered condition says when the bot's messages arrive here."
	case agentsv1alpha1.ChannelSlack:
		cred, err := channels.ReadCredential(r.Context(), c.client, &ch)
		if err != nil {
			writeStatus(w, http.StatusUnprocessableEntity, "SecretMissing", err.Error())
			return
		}
		if cred.SigningSecret == "" {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "add the Slack app's signing secret to the channel's secret ("+agentsv1alpha1.SecretKeySigningSecret+") first")
			return
		}
		out.Note = "Paste this URL into the Slack app's Event Subscriptions as the Request URL and subscribe to message.channels and message.im bot events."
	}
	writeJSON(w, http.StatusOK, out)
}

// authorizeRequest is the body of channels/{name}/authorize. PublicBaseURL
// is v1's, the portal origin the callback was on; the callback is on the
// add-on's public address now, so it is accepted and not used.
type authorizeRequest struct {
	PublicBaseURL string `json:"publicBaseURL,omitempty"`
}

// authorizeChannel answers the URL a person signs in at to connect the
// channel with OAuth (channels/oauth): {"authorizeURL": ...}. The service
// sends them back to the public listener, which writes the token into the
// channel's Secret.
func (s *Server) authorizeChannel(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.OAuth == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "the add-on runs without OAuth sign-in")
		return
	}
	var in authorizeRequest
	if !decode(w, r, &in) {
		return
	}
	var ch agentsv1alpha1.Channel
	if !read(r.Context(), w, c, &ch) {
		return
	}
	authorizeURL, err := s.opts.OAuth.Authorize(r.Context(), c.client, c.Cluster, &ch)
	if errors.Is(err, oauth.ErrUnsupported) {
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"authorizeURL": authorizeURL})
}
