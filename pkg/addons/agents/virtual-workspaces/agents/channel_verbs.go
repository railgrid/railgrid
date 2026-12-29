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
//	POST channels/{name}/send            send an outbound notification (plain JSON or {"input": ...})
//	POST channels/{name}/enable-inbound  ask for the chat service to be
//	                                     pointed at the channel's inbound URL
//	POST channels/{name}/authorize       the URL to connect it with OAuth

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels/oauth"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/redact"
)

// sendTimeout bounds a call to a chat service.
const sendTimeout = 20 * time.Second

const (
	// maxSendTextBytes bounds the trimmed message text accepted by channels/{name}/send.
	maxSendTextBytes = 32 << 10
	// maxSendSubjectBytes bounds an optional SMTP subject override.
	maxSendSubjectBytes = 512
	// maxSendTargetBytes bounds an optional target override (matches ChannelSpec.Target).
	maxSendTargetBytes = 2048
	// maxIdempotencyKeyBytes bounds the caller-supplied idempotency key.
	maxIdempotencyKeyBytes = 256
	// defaultSendIdempotencyTTL is how long completed send receipts are deduplicated.
	defaultSendIdempotencyTTL = 15 * time.Minute
	// defaultSendIdempotencyMaxEntries bounds the in-memory idempotency cache size.
	defaultSendIdempotencyMaxEntries = 4096
)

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
		if errors.Is(err, channels.ErrNoCredential) || errors.Is(err, channels.ErrChannelMisconfigured) {
			code = http.StatusUnprocessableEntity
		}
		writeJSON(w, code, testResponse{Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, testResponse{OK: true, Message: "sent to " + ch.Spec.Type + " " + ch.Spec.Target})
}

// sendRequest is the body of channels/{name}/send (either plain JSON or inside
// a {"input": {...}} sdk/verbcall envelope).
type sendRequest struct {
	Text           string `json:"text"`
	Subject        string `json:"subject,omitempty"`
	Target         string `json:"target,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// sendResponse is the result of channels/{name}/send.
type sendResponse struct {
	OK             bool   `json:"ok"`
	Deduplicated   bool   `json:"deduplicated"`
	Channel        string `json:"channel"`
	Type           string `json:"type"`
	Target         string `json:"target,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	Message        string `json:"message,omitempty"`
}

type sendError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type sendEnvelope struct {
	RequestID string     `json:"requestID"`
	Result    any        `json:"result,omitempty"`
	Error     *sendError `json:"error,omitempty"`
}

type sendResponder struct {
	w         http.ResponseWriter
	enveloped bool
	requestID string
}

func (r sendResponder) ok(resp sendResponse) {
	if r.enveloped {
		r.w.Header().Set("X-Request-ID", r.requestID)
		writeJSON(r.w, http.StatusOK, sendEnvelope{
			RequestID: r.requestID,
			Result:    resp,
		})
		return
	}
	writeJSON(r.w, http.StatusOK, resp)
}

func (r sendResponder) fail(httpCode int, statusReason, errCode, message string, retryable bool) {
	if r.enveloped {
		r.w.Header().Set("X-Request-ID", r.requestID)
		writeJSON(r.w, httpCode, sendEnvelope{
			RequestID: r.requestID,
			Error: &sendError{
				Code:      errCode,
				Message:   message,
				Retryable: retryable,
			},
		})
		return
	}
	writeStatus(r.w, httpCode, statusReason, message)
}

func (r sendResponder) failAPIError(err error) {
	var apiErr apierrors.APIStatus
	if errors.As(err, &apiErr) {
		st := apiErr.Status()
		code := int(st.Code)
		errCode := "internal"
		switch code {
		case http.StatusNotFound:
			errCode = "not_found"
		case http.StatusForbidden:
			errCode = "forbidden"
		case http.StatusBadRequest:
			errCode = "invalid_input"
		case http.StatusConflict:
			errCode = "conflict"
		}
		r.fail(code, string(st.Reason), errCode, st.Message, code >= 500)
		return
	}
	r.fail(http.StatusInternalServerError, "InternalError", "internal", "failed to read channel", true)
}

func validRequestID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 160 || hasControlChars(id) {
		return ""
	}
	return id
}

func requestIDFor(r *http.Request) string {
	if id := validRequestID(r.Header.Get("X-Request-ID")); id != "" {
		return id
	}
	return rand.Text()
}

func looksLikeEnvelope(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	rest := bytes.TrimSpace(trimmed[1:])
	return bytes.HasPrefix(rest, []byte(`"input"`)) ||
		bytes.HasPrefix(rest, []byte(`"requestId"`)) ||
		bytes.HasPrefix(rest, []byte(`"requestID"`))
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func redactTarget(target string) string {
	if strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "http://") {
		return redact.Origin(target)
	}
	return target
}

func decodeSendRequest(w http.ResponseWriter, r *http.Request) (sendRequest, sendResponder, bool) {
	resp := sendResponder{w: w, requestID: requestIDFor(r)}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		if looksLikeEnvelope(raw) {
			resp.enveloped = true
		}
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			resp.fail(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "input_too_large", "the body could not be read, or is too large", false)
			return sendRequest{}, resp, false
		}
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "the body could not be read", false)
		return sendRequest{}, resp, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return sendRequest{}, resp, true
	}

	var top map[string]json.RawMessage
	probe := json.NewDecoder(bytes.NewReader(trimmed))
	if err := probe.Decode(&top); err != nil {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", fmt.Sprintf("the body must be JSON of this verb's shape: %v", err), false)
		return sendRequest{}, resp, false
	}
	if err := probe.Decode(new(any)); !errors.Is(err, io.EOF) {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "the body has trailing content", false)
		return sendRequest{}, resp, false
	}
	if top == nil {
		return sendRequest{}, resp, true
	}

	var in sendRequest
	if _, hasInput := top["input"]; hasInput {
		resp.enveloped = true
		var env struct {
			RequestID      string          `json:"requestId,omitempty"`
			RequestIDUpper string          `json:"requestID,omitempty"`
			Input          json.RawMessage `json:"input"`
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&env); err != nil {
			resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", fmt.Sprintf("the body must be {\"input\": ...}: %v", err), false)
			return sendRequest{}, resp, false
		}
		if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
			resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "the body has trailing content", false)
			return sendRequest{}, resp, false
		}
		if id := validRequestID(env.RequestID); id != "" {
			resp.requestID = id
		} else if id := validRequestID(env.RequestIDUpper); id != "" {
			resp.requestID = id
		}
		inputBytes := bytes.TrimSpace(env.Input)
		if len(inputBytes) == 0 || bytes.Equal(inputBytes, []byte("null")) {
			return sendRequest{}, resp, true
		}
		inDec := json.NewDecoder(bytes.NewReader(inputBytes))
		inDec.DisallowUnknownFields()
		if err := inDec.Decode(&in); err != nil {
			resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", fmt.Sprintf("the input must be JSON of this verb's shape: %v", err), false)
			return sendRequest{}, resp, false
		}
		if err := inDec.Decode(new(any)); !errors.Is(err, io.EOF) {
			resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "the input has trailing content", false)
			return sendRequest{}, resp, false
		}
		return in, resp, true
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", fmt.Sprintf("the body must be JSON of this verb's shape: %v", err), false)
		return sendRequest{}, resp, false
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "the body has trailing content", false)
		return sendRequest{}, resp, false
	}
	return in, resp, true
}

func (s *Server) sendChannel(w http.ResponseWriter, r *http.Request, c *call) {
	in, resp, ok := decodeSendRequest(w, r)
	if !ok {
		return
	}

	text := strings.TrimSpace(in.Text)
	if text == "" {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "text is required", false)
		return
	}
	if len(text) > maxSendTextBytes {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", fmt.Sprintf("text exceeds maximum length of %d bytes", maxSendTextBytes), false)
		return
	}

	subject := strings.TrimSpace(in.Subject)
	if len(subject) > maxSendSubjectBytes {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", fmt.Sprintf("subject exceeds maximum length of %d bytes", maxSendSubjectBytes), false)
		return
	}
	if hasControlChars(subject) {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "subject must not contain control characters", false)
		return
	}

	reqTarget := strings.TrimSpace(in.Target)
	if len(reqTarget) > maxSendTargetBytes {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", fmt.Sprintf("target exceeds maximum length of %d bytes", maxSendTargetBytes), false)
		return
	}
	if hasControlChars(reqTarget) {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "target must not contain control characters", false)
		return
	}

	bodyKey := strings.TrimSpace(in.IdempotencyKey)
	headerKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if bodyKey != "" && headerKey != "" && bodyKey != headerKey {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "idempotencyKey in body does not match Idempotency-Key header", false)
		return
	}
	idemKey := bodyKey
	if idemKey == "" {
		idemKey = headerKey
	}
	if len(idemKey) > maxIdempotencyKeyBytes {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", fmt.Sprintf("idempotencyKey exceeds maximum length of %d bytes", maxIdempotencyKeyBytes), false)
		return
	}
	if hasControlChars(idemKey) {
		resp.fail(http.StatusBadRequest, "BadRequest", "invalid_input", "idempotencyKey must not contain control characters", false)
		return
	}

	var ch agentsv1alpha1.Channel
	if err := c.client.Get(r.Context(), types.NamespacedName{Name: c.Name}, &ch); err != nil {
		resp.failAPIError(err)
		return
	}

	defaultTarget := strings.TrimSpace(ch.Spec.Target)
	targetOverride := reqTarget != "" && reqTarget != defaultTarget
	resolvedTarget := reqTarget
	if resolvedTarget == "" {
		resolvedTarget = defaultTarget
	}

	audit := func(outcome, reason string) {
		klog.FromContext(r.Context()).Info("channel send",
			"cluster", c.Cluster,
			"channel", ch.Name,
			"channelType", ch.Spec.Type,
			"caller", c.caller,
			"outcome", outcome,
			"idempotencyKey", idemKey,
			"targetOverride", targetOverride,
			"reason", reason,
		)
	}

	if resolvedTarget == "" {
		audit("failed", "missing_target")
		resp.fail(http.StatusUnprocessableEntity, "UnprocessableEntity", "channel_not_configured", "the channel has no target configured", false)
		return
	}
	if !ch.Spec.AllowsTarget(reqTarget) {
		audit("denied", "recipient_not_allowed")
		resp.fail(http.StatusForbidden, "Forbidden", "forbidden", "target override is not allowed by this channel's outbound policy", false)
		return
	}

	var finishDedup func(bool, sendResponse)
	if idemKey != "" && s.sendDedup != nil {
		dedupKey := sendIdempotencyKey{
			cluster: c.Cluster,
			channel: ch.Name,
			caller:  c.caller,
			key:     idemKey,
		}
		payloadHash := sendPayloadHash(resolvedTarget, subject, text)
		cached, finish, err := s.sendDedup.acquire(r.Context(), dedupKey, payloadHash, s.now)
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) {
				audit("conflict", "idempotency_conflict")
				resp.fail(http.StatusConflict, "Conflict", "idempotency_conflict", err.Error(), false)
				return
			}
			audit("failed", "request_canceled")
			resp.fail(http.StatusGatewayTimeout, "Timeout", "timeout", "request canceled while waiting for in-flight send", true)
			return
		}
		if cached != nil {
			out := *cached
			out.Deduplicated = true
			if out.Target != "" {
				out.Message = "already sent to " + out.Type + " " + out.Target
			}
			audit("deduplicated", "")
			resp.ok(out)
			return
		}
		finishDedup = finish
		defer finishDedup(false, sendResponse{})
	}

	ctx, cancel := context.WithTimeout(r.Context(), sendTimeout)
	defer cancel()
	var sendOpts []channels.SendOption
	if subject != "" {
		sendOpts = append(sendOpts, channels.WithSubject(subject))
	}
	if err := channels.SendTo(ctx, c.client, &ch, resolvedTarget, text, sendOpts...); err != nil {
		switch {
		case errors.Is(err, channels.ErrNoCredential):
			audit("failed", "credential_missing")
			resp.fail(http.StatusUnprocessableEntity, "SecretMissing", "credential_missing", "the channel's credential is missing or inaccessible", false)
		case errors.Is(err, channels.ErrChannelMisconfigured):
			audit("failed", "channel_misconfigured")
			resp.fail(http.StatusUnprocessableEntity, "UnprocessableEntity", "channel_not_configured", err.Error(), false)
		case errors.Is(err, channels.ErrCredentialRead):
			audit("failed", "credential_read_failed")
			resp.fail(http.StatusServiceUnavailable, "ServiceUnavailable", "credential_unavailable", "the channel's credential could not be read", true)
		default:
			audit("failed", "delivery_failed")
			resp.fail(http.StatusBadGateway, "BadGateway", "delivery_failed", err.Error(), true)
		}
		return
	}

	safeTarget := redactTarget(resolvedTarget)
	out := sendResponse{
		OK:             true,
		Deduplicated:   false,
		Channel:        ch.Name,
		Type:           ch.Spec.Type,
		Target:         safeTarget,
		IdempotencyKey: idemKey,
		Message:        "sent to " + ch.Spec.Type + " " + safeTarget,
	}
	if finishDedup != nil {
		finishDedup(true, out)
	}
	audit("sent", "")
	resp.ok(out)
}

var errIdempotencyConflict = errors.New("idempotencyKey was already used with a different payload or target")

func sendPayloadHash(resolvedTarget, subject, text string) [32]byte {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:%s\n%d:%s\n%d:%s\n", len(resolvedTarget), resolvedTarget, len(subject), subject, len(text), text)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

type sendIdempotencyKey struct {
	cluster string
	channel string
	caller  string
	key     string
}

type sendIdempotencyEntry struct {
	key         sendIdempotencyKey
	payloadHash [32]byte
	done        chan struct{}
	expiresAt   time.Time
	resp        sendResponse
	succeeded   bool
	inFlight    bool
	orderElem   *list.Element
}

type sendIdempotencyCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	entries    map[sendIdempotencyKey]*sendIdempotencyEntry
	order      *list.List
}

func newSendIdempotencyCache(ttl time.Duration, maxEntries int) *sendIdempotencyCache {
	if ttl <= 0 {
		ttl = defaultSendIdempotencyTTL
	}
	if maxEntries <= 0 {
		maxEntries = defaultSendIdempotencyMaxEntries
	}
	return &sendIdempotencyCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[sendIdempotencyKey]*sendIdempotencyEntry),
		order:      list.New(),
	}
}

func (c *sendIdempotencyCache) acquire(ctx context.Context, key sendIdempotencyKey, payloadHash [32]byte, now func() time.Time) (*sendResponse, func(bool, sendResponse), error) {
	for {
		c.mu.Lock()
		ts := now()
		c.evictExpiredLocked(ts)

		if existing, ok := c.entries[key]; ok {
			if existing.inFlight {
				if existing.payloadHash != payloadHash {
					c.mu.Unlock()
					return nil, nil, errIdempotencyConflict
				}
				done := existing.done
				c.mu.Unlock()
				select {
				case <-done:
					if existing.succeeded {
						cp := existing.resp
						return &cp, nil, nil
					}
					continue
				case <-ctx.Done():
					return nil, nil, ctx.Err()
				}
			}
			if ts.Before(existing.expiresAt) {
				if existing.payloadHash != payloadHash {
					c.mu.Unlock()
					return nil, nil, errIdempotencyConflict
				}
				cp := existing.resp
				c.mu.Unlock()
				return &cp, nil, nil
			}
			c.deleteLocked(existing)
		}

		c.evictOverflowLocked(c.maxEntries - 1)

		entry := &sendIdempotencyEntry{
			key:         key,
			payloadHash: payloadHash,
			done:        make(chan struct{}),
			inFlight:    true,
		}
		entry.orderElem = c.order.PushBack(entry)
		c.entries[key] = entry
		c.mu.Unlock()

		var once sync.Once
		finish := func(ok bool, resp sendResponse) {
			once.Do(func() {
				c.mu.Lock()
				entry.inFlight = false
				if ok {
					entry.succeeded = true
					entry.resp = resp
					entry.expiresAt = now().Add(c.ttl)
					if entry.orderElem != nil {
						c.order.MoveToBack(entry.orderElem)
					}
					c.evictOverflowLocked(c.maxEntries)
				} else if c.entries[key] == entry {
					c.deleteLocked(entry)
				}
				close(entry.done)
				c.mu.Unlock()
			})
		}
		return nil, finish, nil
	}
}

func (c *sendIdempotencyCache) evictExpiredLocked(now time.Time) {
	for elem := c.order.Front(); elem != nil; {
		next := elem.Next()
		entry := elem.Value.(*sendIdempotencyEntry)
		if entry.inFlight {
			elem = next
			continue
		}
		if !now.Before(entry.expiresAt) {
			c.deleteLocked(entry)
			elem = next
			continue
		}
		break
	}
}

func (c *sendIdempotencyCache) evictOverflowLocked(limit int) {
	if limit < 0 {
		limit = 0
	}
	for len(c.entries) > limit {
		evicted := false
		for elem := c.order.Front(); elem != nil; elem = elem.Next() {
			entry := elem.Value.(*sendIdempotencyEntry)
			if !entry.inFlight {
				c.deleteLocked(entry)
				evicted = true
				break
			}
		}
		if !evicted {
			break
		}
	}
}

func (c *sendIdempotencyCache) deleteLocked(entry *sendIdempotencyEntry) {
	if c.entries[entry.key] == entry {
		delete(c.entries, entry.key)
	}
	if entry.orderElem != nil {
		c.order.Remove(entry.orderElem)
		entry.orderElem = nil
	}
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
