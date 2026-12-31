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

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	user "k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/sdk/presence"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	// presenceKindSession is the resource kind registered in presence.Hub for
	// agent thread sessions.
	presenceKindSession = "session"

	// maxPresenceBody bounds POST agents/{name}/presence payloads.
	maxPresenceBody = 16 << 10

	presenceRateBurst     = 12.0
	presenceRatePerSec    = 6.0
	presenceLimiterMaxKey = 4096
)

type presenceBucket struct {
	tokens float64
	last   time.Time
}

type presenceRateLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*presenceBucket
	lastSweep time.Time
}

func (l *presenceRateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[string]*presenceBucket{}
	}
	if b, ok := l.buckets[key]; ok {
		elapsed := now.Sub(b.last).Seconds()
		if elapsed > 0 {
			b.tokens = min(presenceRateBurst, b.tokens+elapsed*presenceRatePerSec)
			b.last = now
		}
		if b.tokens < 1 {
			return false
		}
		b.tokens--
		return true
	}
	if len(l.buckets) >= presenceLimiterMaxKey {
		if l.lastSweep.IsZero() || now.Sub(l.lastSweep) >= 30*time.Second {
			cutoff := now.Add(-2 * time.Minute)
			for k, b := range l.buckets {
				if b.last.Before(cutoff) {
					delete(l.buckets, k)
				}
			}
			l.lastSweep = now
		}
		if len(l.buckets) >= presenceLimiterMaxKey {
			var oldestKey string
			var oldestTime time.Time
			for k, b := range l.buckets {
				if oldestKey == "" || b.last.Before(oldestTime) {
					oldestKey = k
					oldestTime = b.last
				}
			}
			if oldestKey != "" {
				delete(l.buckets, oldestKey)
			}
		}
	}
	l.buckets[key] = &presenceBucket{tokens: presenceRateBurst - 1, last: now}
	return true
}

// presenceUIDKey namespaces presence by Agent UID and session ID so recreated
// agents with the same name never collide.
func presenceUIDKey(agentUID, sessionID string) string {
	return agentUID + "/" + sessionID
}

func (s *Server) presenceStream(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Presence == nil || s.opts.Turns == nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "live presence is unavailable")
		return
	}
	s.newPresenceStreamHandler(c, 0).ServeHTTP(w, r)
}

func (s *Server) newPresenceStreamHandler(c *call, heartbeat time.Duration) http.Handler {
	var initialAgentUID atomic.Pointer[string]
	return presence.NewStreamHandler(presence.StreamConfig{
		Hub:               s.opts.Presence,
		Kind:              presenceKindSession,
		Resource:          "agents",
		HeartbeatInterval: heartbeat,
		ShutdownCtx:       s.opts.ShutdownCtx,
		SanitizeFocus:     sanitizeSessionFocus,
		Resolve: func(ctx context.Context, req virtualworkspace.Request, caller user.Info) (presence.ResolveResult, error) {
			open, _ := presence.OpenRequestFrom(ctx)
			sessionID := open.SessionID
			if sessionID == "" {
				return presence.ResolveResult{
					Status:  http.StatusBadRequest,
					Code:    "invalid_request",
					Message: "sessionID is required",
				}, errors.New("sessionID is required")
			}
			agent, resErr := s.resolveSharedSession(ctx, c.client, req.Cluster, req.Name, caller, sessionID)
			if resErr != nil {
				return *resErr, errors.New(resErr.Message)
			}
			uid := string(agent.UID)
			initialAgentUID.Store(&uid)
			return presence.ResolveResult{
				UID:         presenceUIDKey(uid, sessionID),
				DisplayName: presence.CallerDisplayName(caller),
			}, nil
		},
		Reauthorize: func(ctx context.Context, req virtualworkspace.Request, caller user.Info) error {
			open, _ := presence.OpenRequestFrom(ctx)
			sessionID := open.SessionID
			if sessionID == "" {
				return errors.New("sessionID is required")
			}
			if s.opts.Reviewer != nil {
				group := req.Group
				if group == "" {
					group = agentsv1alpha1.GroupName
				}
				version := req.Version
				if version == "" {
					version = agentsv1alpha1.Version
				}
				subresource := req.Verb
				if subresource == "" {
					subresource = "presence-stream"
				}
				kubeVerb := req.KubeVerb
				if kubeVerb == "" {
					kubeVerb = "create"
				}
				checks := []authorizationv1.ResourceAttributes{
					{Group: group, Version: version, Resource: req.Resource, Name: req.Name, Verb: "get"},
					{Group: group, Version: version, Resource: req.Resource, Subresource: subresource, Name: req.Name, Verb: kubeVerb},
				}
				for _, attrs := range checks {
					allowed, err := s.opts.Reviewer.Allowed(ctx, req.Cluster, caller, attrs)
					if err != nil {
						return err
					}
					if !allowed {
						return errors.New("forbidden")
					}
				}
			}
			agent, resErr := s.resolveSharedSession(ctx, c.client, req.Cluster, req.Name, caller, sessionID)
			if resErr != nil {
				return errors.New(resErr.Message)
			}
			if want := initialAgentUID.Load(); want != nil && string(agent.UID) != *want {
				return errors.New("agent uid changed")
			}
			return nil
		},
	})
}

func (s *Server) updatePresence(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Presence == nil || s.opts.Turns == nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "live presence is unavailable")
		return
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok || who == nil || strings.TrimSpace(who.GetName()) == "" {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "authenticated caller required")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPresenceBody))
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeStatus(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "the request body is too large")
			return
		}
		writeStatus(w, http.StatusBadRequest, "BadRequest", "the request body could not be read")
		return
	}
	in, err := presence.DecodeUpdateInput(raw)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	limiterKey := c.Cluster + "\n" + who.GetName()
	if in.Remove {
		limiterKey += "\nremove"
	}
	if !s.presenceLimiter.allow(limiterKey, s.now()) {
		writeStatus(w, http.StatusTooManyRequests, "TooManyRequests", "too many presence updates; please slow down")
		return
	}
	sessionID := strings.TrimSpace(in.SessionID)
	if sessionID == "" && r.URL != nil {
		q := r.URL.Query()
		if id := strings.TrimSpace(q.Get("sessionId")); id != "" {
			sessionID = id
		} else {
			sessionID = strings.TrimSpace(q.Get("sessionID"))
		}
	}
	if sessionID == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "sessionID is required")
		return
	}
	agent, resErr := s.resolveSharedSession(r.Context(), c.client, c.Cluster, c.Name, who, sessionID)
	if resErr != nil {
		writeStatus(w, resErr.Status, statusReasonForPresenceCode(resErr.Code), resErr.Message)
		return
	}
	uidKey := presenceUIDKey(string(agent.UID), sessionID)
	if in.Remove {
		s.opts.Presence.Remove(r.Context(), c.Cluster, presenceKindSession, uidKey, in.PeerID, who.GetName())
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	focus := sanitizeSessionFocus(r.Context(), c.Request, who, uidKey, in.Focus)
	if !s.opts.Presence.Set(r.Context(), c.Cluster, presenceKindSession, uidKey, presence.Peer{
		PeerID:      in.PeerID,
		Actor:       who.GetName(),
		DisplayName: presence.CallerDisplayName(who),
		Color:       in.Color,
		Focus:       focus,
	}) {
		if s.opts.Presence.IsClosed() {
			writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "live presence is unavailable")
			return
		}
		writeStatus(w, http.StatusConflict, "Conflict", "peerId is already in use by another caller")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) resolveSharedSession(ctx context.Context, cli client.Client, cluster, agentName string, caller user.Info, sessionID string) (*agentsv1alpha1.Agent, *presence.ResolveResult) {
	var agent agentsv1alpha1.Agent
	if err := cli.Get(ctx, types.NamespacedName{Name: agentName}, &agent); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, &presence.ResolveResult{Status: http.StatusNotFound, Code: "not_found", Message: "agent not found"}
		}
		return nil, &presence.ResolveResult{Status: http.StatusInternalServerError, Code: "internal_error", Message: "failed to load agent"}
	}
	if !agent.DeletionTimestamp.IsZero() {
		return nil, &presence.ResolveResult{Status: http.StatusNotFound, Code: "not_found", Message: "agent not found"}
	}
	scope := assistant.Scope{
		Cluster:   cluster,
		OwnerKind: engine.OwnerKind,
		Owner:     agent.Name,
		OwnerUID:  string(agent.UID),
	}
	viewer := assistant.Viewer{
		User:   caller.GetName(),
		Groups: caller.GetGroups(),
	}
	session, err := s.opts.Turns.GetSession(ctx, scope, viewer, sessionID)
	if err != nil {
		if errors.Is(err, assistantstore.ErrNotFound) {
			return nil, &presence.ResolveResult{Status: http.StatusNotFound, Code: "not_found", Message: "session not found"}
		}
		return nil, &presence.ResolveResult{Status: http.StatusInternalServerError, Code: "internal_error", Message: "failed to load session"}
	}
	if session.Visibility != assistant.VisibilityShared {
		return nil, &presence.ResolveResult{Status: http.StatusForbidden, Code: "private_session", Message: "private_session: presence is only available on shared sessions"}
	}
	return &agent, nil
}

// sanitizeSessionFocus accepts only {"typing": true}, strips unknown keys, and
// returns nil when typing is false, missing, or invalid JSON.
func sanitizeSessionFocus(_ context.Context, _ virtualworkspace.Request, _ user.Info, _ string, raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var f struct {
		Typing bool `json:"typing"`
	}
	if err := json.Unmarshal(trimmed, &f); err != nil || !f.Typing {
		return nil
	}
	return json.RawMessage(`{"typing":true}`)
}

func statusReasonForPresenceCode(code string) string {
	switch code {
	case "not_found":
		return "NotFound"
	case "private_session":
		return "Forbidden"
	case "invalid_request":
		return "BadRequest"
	default:
		return "InternalError"
	}
}

// serveChatAndClearTyping forwards turn/steer requests to the assistant verb
// handler and, on a 2xx response, clears the sender's typing focus across all
// tabs on that session.
func (s *Server) serveChatAndClearTyping(w http.ResponseWriter, r *http.Request, req virtualworkspace.Request) {
	const maxVerbBody = 256 << 10
	var sessionID string
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxVerbBody+1))
		if err != nil || len(raw) > maxVerbBody {
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
		} else {
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var payload struct {
				SessionID string `json:"sessionID"`
			}
			if json.Unmarshal(presence.UnwrapInputEnvelope(raw), &payload) == nil {
				sessionID = strings.TrimSpace(payload.SessionID)
			}
		}
	}
	cw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
	s.chat.ServeHTTP(cw, r)
	if sessionID == "" || cw.status < 200 || cw.status >= 300 {
		return
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok || who == nil || strings.TrimSpace(who.GetName()) == "" {
		return
	}
	clearCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	s.clearAgentSessionTyping(clearCtx, req, sessionID, who)
}

func (s *Server) clearAgentSessionTyping(ctx context.Context, req virtualworkspace.Request, sessionID string, who user.Info) {
	if s.opts.Presence == nil || s.opts.Clusters == nil || sessionID == "" || who == nil || strings.TrimSpace(who.GetName()) == "" {
		return
	}
	ws, err := s.opts.Clusters.GetCluster(ctx, multicluster.ClusterName(req.Cluster))
	if err != nil {
		return
	}
	var agent agentsv1alpha1.Agent
	if err := ws.GetClient().Get(ctx, types.NamespacedName{Name: req.Name}, &agent); err != nil || agent.UID == "" {
		return
	}
	if s.opts.Turns != nil {
		scope := assistant.Scope{
			Cluster:   req.Cluster,
			OwnerKind: engine.OwnerKind,
			Owner:     agent.Name,
			OwnerUID:  string(agent.UID),
		}
		viewer := assistant.Viewer{
			User:   who.GetName(),
			Groups: who.GetGroups(),
		}
		sess, err := s.opts.Turns.GetSession(ctx, scope, viewer, sessionID)
		if err != nil || sess.Visibility != assistant.VisibilityShared {
			return
		}
	}
	s.opts.Presence.ClearFocus(ctx, req.Cluster, presenceKindSession, presenceUIDKey(string(agent.UID), sessionID), who.GetName())
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
