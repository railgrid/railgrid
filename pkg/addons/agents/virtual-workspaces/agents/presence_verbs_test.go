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
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/presence"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type stubVerbsEngine struct {
	handler http.Handler
}

func (e stubVerbsEngine) Start(context.Context, engine.StartRequest) (assistant.Turn, error) {
	return assistant.Turn{}, nil
}

func (e stubVerbsEngine) Interrupt(context.Context, assistant.Scope, string, string) (assistant.Turn, error) {
	return assistant.Turn{}, nil
}

func (e stubVerbsEngine) Verbs() http.Handler { return e.handler }
func (e stubVerbsEngine) SigningKey() []byte  { return nil }

type presenceFixture struct {
	server *Server
	client client.Client
	turns  *assistantmemory.Store
	hub    *presence.Hub
	agent  *agentsv1alpha1.Agent
}

func newPresenceFixture(t *testing.T, verbsHandler http.Handler, extraObjs ...client.Object) presenceFixture {
	t.Helper()
	ag := agent()
	objs := append([]client.Object{ag}, extraObjs...)
	c := fakes.Client(objs...)
	turns := assistantmemory.New()
	hub := presence.NewHubWithTiming(nil, time.Minute, time.Hour, nil)
	t.Cleanup(hub.Close)
	var eng engine.Engine
	if verbsHandler != nil {
		eng = stubVerbsEngine{handler: verbsHandler}
	}
	return presenceFixture{
		server: New(Options{
			Clusters: fakes.Manager{C: c},
			Store:    memory.New(),
			Turns:    turns,
			Engine:   eng,
			Presence: hub,
		}),
		client: c,
		turns:  turns,
		hub:    hub,
		agent:  ag,
	}
}

func (f presenceFixture) createSession(t *testing.T, createdBy string, vis assistant.Visibility) assistant.Session {
	t.Helper()
	sess, err := f.turns.CreateSession(context.Background(), assistant.Session{
		Scope: assistant.Scope{
			Cluster:   fakes.Cluster,
			OwnerKind: engine.OwnerKind,
			Owner:     f.agent.Name,
			OwnerUID:  string(f.agent.UID),
		},
		CreatedBy:  createdBy,
		Visibility: vis,
	})
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func (f presenceFixture) postVerb(t *testing.T, userName, verb, rawQuery, body string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/"
	if rawQuery != "" {
		target = "/?" + rawQuery
	}
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: "agents", Name: f.agent.Name, Verb: verb,
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: userName})
	w := httptest.NewRecorder()
	f.server.ServeHTTP(w, r.WithContext(ctx))
	return w
}

func (f presenceFixture) startStream(t *testing.T, userName, body string) (context.CancelFunc, *http.Response, *bufio.Reader) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
			Resource: "agents", Name: f.agent.Name, Verb: "presence-stream",
		})
		rctx = genericapirequest.WithUser(rctx, &user.DefaultInfo{Name: userName})
		f.server.ServeHTTP(w, r.WithContext(rctx))
	}))
	t.Cleanup(ts.Close)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL, strings.NewReader(body))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
	})
	return cancel, resp, bufio.NewReader(resp.Body)
}

type sseMessage struct {
	event string
	data  string
}

func readSSEMessage(t *testing.T, br *bufio.Reader) sseMessage {
	t.Helper()
	var msg sseMessage
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading SSE event: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if msg.event != "" || msg.data != "" {
				return msg
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "event: "); ok {
			msg.event = rest
		} else if rest, ok := strings.CutPrefix(line, "data: "); ok {
			msg.data = rest
		}
	}
}

func TestPresenceStreamSnapshotUpsertSanitizeAndRemove(t *testing.T) {
	f := newPresenceFixture(t, nil)
	sess := f.createSession(t, "alice", assistant.VisibilityShared)

	cancel, resp, br := f.startStream(t, "alice", `{"input":{"sessionID":"`+sess.ID+`","peerId":"alice-tab-1","color":"#2563eb","focus":{"typing":true,"cursor":42}}}`)
	defer cancel()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("presence-stream status = %d, want 200", resp.StatusCode)
	}

	snapMsg := readSSEMessage(t, br)
	if snapMsg.event != "snapshot" {
		t.Fatalf("first event = %q, want snapshot", snapMsg.event)
	}
	var snap struct {
		ResourceUID string          `json:"resourceUid"`
		SelfActor   string          `json:"selfActor"`
		Peers       []presence.Peer `json:"peers"`
	}
	if err := json.Unmarshal([]byte(snapMsg.data), &snap); err != nil {
		t.Fatal(err)
	}
	wantKey := string(f.agent.UID) + "/" + sess.ID
	if snap.ResourceUID != wantKey || snap.SelfActor != "alice" || len(snap.Peers) != 1 {
		t.Fatalf("snapshot = %+v, want key=%s actor=alice 1 peer", snap, wantKey)
	}
	if string(snap.Peers[0].Focus) != `{"typing":true}` {
		t.Fatalf("sanitized focus = %s, want {\"typing\":true}", snap.Peers[0].Focus)
	}

	// Bob joins with extra focus keys via flat body.
	w := f.postVerb(t, "bob", "presence", "", `{"sessionID":"`+sess.ID+`","peerId":"bob-tab-1","focus":{"typing":true,"secret":"nope"}}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("bob presence upsert = %d %s", w.Code, w.Body.String())
	}
	joinMsg := readSSEMessage(t, br)
	var joinEv struct {
		Action string         `json:"action"`
		PeerID string         `json:"peerId"`
		Peer   *presence.Peer `json:"peer"`
	}
	if err := json.Unmarshal([]byte(joinMsg.data), &joinEv); err != nil {
		t.Fatal(err)
	}
	if joinEv.Action != presence.ActionUpsert || joinEv.PeerID != "bob-tab-1" || joinEv.Peer == nil || string(joinEv.Peer.Focus) != `{"typing":true}` {
		t.Fatalf("unexpected join event: %+v", joinEv)
	}

	// Conflict when another actor tries to reuse bob's peerId.
	conflict := f.postVerb(t, "alice", "presence", "", `{"sessionID":"`+sess.ID+`","peerId":"bob-tab-1"}`)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("peerId conflict = %d, want 409", conflict.Code)
	}

	// typing:false clears focus to nil.
	w = f.postVerb(t, "bob", "presence", "", `{"sessionId":"`+sess.ID+`","peerId":"bob-tab-1","focus":{"typing":false,"cursor":9}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("bob typing false = %d %s", w.Code, w.Body.String())
	}
	clearMsg := readSSEMessage(t, br)
	var clearEv struct {
		Peer *presence.Peer `json:"peer"`
	}
	_ = json.Unmarshal([]byte(clearMsg.data), &clearEv)
	if clearEv.Peer == nil || len(clearEv.Peer.Focus) != 0 {
		t.Fatalf("expected cleared focus, got %+v", clearEv.Peer)
	}

	// remove:true cleanly removes bob.
	w = f.postVerb(t, "bob", "presence", "", `{"input":{"sessionID":"`+sess.ID+`","peerId":"bob-tab-1","remove":true}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("bob remove = %d %s", w.Code, w.Body.String())
	}
	leaveMsg := readSSEMessage(t, br)
	var leaveEv struct {
		Action string `json:"action"`
		PeerID string `json:"peerId"`
	}
	_ = json.Unmarshal([]byte(leaveMsg.data), &leaveEv)
	if leaveEv.Action != presence.ActionRemove || leaveEv.PeerID != "bob-tab-1" {
		t.Fatalf("unexpected leave event: %+v", leaveEv)
	}
}

func TestPresenceRejectsPrivateAndMissingSessions(t *testing.T) {
	f := newPresenceFixture(t, nil)
	privateSess := f.createSession(t, "alice", assistant.VisibilityPrivate)

	// Owner of private session is refused on BOTH presence-stream and presence.
	ws := f.postVerb(t, "alice", "presence-stream", "", `{"sessionID":"`+privateSess.ID+`","peerId":"alice-1"}`)
	if ws.Code != http.StatusForbidden || !strings.Contains(ws.Body.String(), "private_session") {
		t.Fatalf("private presence-stream = %d %s, want 403 private_session", ws.Code, ws.Body.String())
	}
	wp := f.postVerb(t, "alice", "presence", "", `{"sessionID":"`+privateSess.ID+`","peerId":"alice-1","focus":{"typing":true}}`)
	if wp.Code != http.StatusForbidden || !strings.Contains(wp.Body.String(), "private_session") {
		t.Fatalf("private presence = %d %s, want 403 private_session", wp.Code, wp.Body.String())
	}
	if peers := f.hub.Snapshot(fakes.Cluster, presenceKindSession, presenceUIDKey(string(f.agent.UID), privateSess.ID)); len(peers) != 0 {
		t.Fatalf("private session registered peers: %+v", peers)
	}

	// Another viewer cannot even learn the private session exists (404) on EITHER verb.
	woStream := f.postVerb(t, "bob", "presence-stream", "", `{"sessionID":"`+privateSess.ID+`","peerId":"bob-1"}`)
	if woStream.Code != http.StatusNotFound {
		t.Fatalf("bob private presence-stream = %d, want 404", woStream.Code)
	}
	wo := f.postVerb(t, "bob", "presence", "", `{"sessionID":"`+privateSess.ID+`","peerId":"bob-1"}`)
	if wo.Code != http.StatusNotFound {
		t.Fatalf("bob private presence = %d, want 404", wo.Code)
	}

	// Cluster isolation: identical agent UID + sessionID in cluster-b must not leak into fakes.Cluster.
	sharedSess := f.createSession(t, "alice", assistant.VisibilityShared)
	uidKey := presenceUIDKey(string(f.agent.UID), sharedSess.ID)
	f.hub.Set(context.Background(), "cluster-other", presenceKindSession, uidKey, presence.Peer{PeerID: "other-1", Actor: "eve"})
	if snap := f.hub.Snapshot(fakes.Cluster, presenceKindSession, uidKey); len(snap) != 0 {
		t.Fatalf("presence leaked across clusters: %+v", snap)
	}

	// Missing session -> 404; missing sessionID -> 400.
	wm := f.postVerb(t, "alice", "presence", "", `{"sessionID":"does-not-exist","peerId":"alice-1"}`)
	if wm.Code != http.StatusNotFound {
		t.Fatalf("missing session = %d, want 404", wm.Code)
	}
	wb := f.postVerb(t, "alice", "presence", "", `{"peerId":"alice-1"}`)
	if wb.Code != http.StatusBadRequest {
		t.Fatalf("missing sessionID = %d, want 400", wb.Code)
	}
}

func TestPresenceUIDKeyIsolatesRecreatedAgents(t *testing.T) {
	f := newPresenceFixture(t, nil)
	sess1 := f.createSession(t, "alice", assistant.VisibilityShared)

	if w := f.postVerb(t, "alice", "presence", "", `{"sessionID":"`+sess1.ID+`","peerId":"tab-1"}`); w.Code != http.StatusOK {
		t.Fatalf("presence on agent v1: %d %s", w.Code, w.Body.String())
	}
	// Recreate agent with same name but new UID.
	_ = f.client.Delete(context.Background(), f.agent)
	recreated := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: f.agent.Name, UID: types.UID("agent-uid-2")}}
	if err := f.client.Create(context.Background(), recreated); err != nil {
		t.Fatal(err)
	}
	sess2, err := f.turns.CreateSession(context.Background(), assistant.Session{
		Scope: assistant.Scope{
			Cluster:   fakes.Cluster,
			OwnerKind: engine.OwnerKind,
			Owner:     recreated.Name,
			OwnerUID:  string(recreated.UID),
		},
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed presence under the old agent UID for the same session ID and confirm
	// the recreated agent's stream/roster does not inherit it.
	f.hub.Set(context.Background(), fakes.Cluster, presenceKindSession, presenceUIDKey(string(f.agent.UID), sess2.ID), presence.Peer{
		PeerID: "stale-tab",
		Actor:  "bob",
	})
	if peers := f.hub.Snapshot(fakes.Cluster, presenceKindSession, presenceUIDKey(string(recreated.UID), sess2.ID)); len(peers) != 0 {
		t.Fatalf("recreated agent inherited old presence: %+v", peers)
	}
	if w := f.postVerb(t, "alice", "presence", "", `{"sessionID":"`+sess2.ID+`","peerId":"fresh-tab"}`); w.Code != http.StatusOK {
		t.Fatalf("presence on recreated agent: %d %s", w.Code, w.Body.String())
	}
	peers := f.hub.Snapshot(fakes.Cluster, presenceKindSession, presenceUIDKey(string(recreated.UID), sess2.ID))
	if len(peers) != 1 || peers[0].PeerID != "fresh-tab" {
		t.Fatalf("recreated agent roster = %+v, want only fresh-tab", peers)
	}
}

func TestPresenceClearsTypingOnTurnAndSteerSuccess(t *testing.T) {
	nextStatus := http.StatusOK
	fakeChat := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input struct {
				SessionID string `json:"sessionID"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Input.SessionID == "" {
			http.Error(w, "missing body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(nextStatus)
		_, _ = w.Write([]byte(`{"result":{}}`))
	})
	f := newPresenceFixture(t, fakeChat)
	sess := f.createSession(t, "alice", assistant.VisibilityShared)
	uidKey := presenceUIDKey(string(f.agent.UID), sess.ID)

	setTyping := func(actor, peerID string) {
		w := f.postVerb(t, actor, "presence", "", `{"sessionID":"`+sess.ID+`","peerId":"`+peerID+`","focus":{"typing":true}}`)
		if w.Code != http.StatusOK {
			t.Fatalf("set typing %s/%s: %d %s", actor, peerID, w.Code, w.Body.String())
		}
	}
	focusByPeer := func() map[string]string {
		out := map[string]string{}
		for _, p := range f.hub.Snapshot(fakes.Cluster, presenceKindSession, uidKey) {
			out[p.PeerID] = string(p.Focus)
		}
		return out
	}

	setTyping("alice", "alice-1")
	setTyping("alice", "alice-2")
	setTyping("bob", "bob-1")

	// Turn success clears ALL of Alice's tabs while leaving Bob untouched.
	w := f.postVerb(t, "alice", "turn", "", `{"input":{"sessionID":"`+sess.ID+`","content":"hello"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("turn = %d %s", w.Code, w.Body.String())
	}
	got := focusByPeer()
	if got["alice-1"] != "" || got["alice-2"] != "" {
		t.Fatalf("alice typing not cleared on turn: %+v", got)
	}
	if got["bob-1"] != `{"typing":true}` {
		t.Fatalf("bob typing unexpectedly modified: %+v", got)
	}

	// Failed steer must NOT clear typing.
	setTyping("alice", "alice-1")
	nextStatus = http.StatusInternalServerError
	w = f.postVerb(t, "alice", "steer", "", `{"input":{"sessionID":"`+sess.ID+`","content":"wait"}}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("failed steer = %d, want 500", w.Code)
	}
	if focusByPeer()["alice-1"] != `{"typing":true}` {
		t.Fatalf("failed steer cleared typing focus")
	}

	// Successful steer clears typing.
	nextStatus = http.StatusOK
	w = f.postVerb(t, "alice", "steer", "", `{"input":{"sessionID":"`+sess.ID+`","content":"wait"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("steer = %d %s", w.Code, w.Body.String())
	}
	if focusByPeer()["alice-1"] != "" {
		t.Fatalf("successful steer did not clear typing focus")
	}
}

func TestPresenceStreamReauthorizeTeardown(t *testing.T) {
	ag := agent()
	c := fakes.Client(ag)
	turns := assistantmemory.New()
	hub := presence.NewHubWithTiming(nil, time.Minute, time.Hour, nil)
	defer hub.Close()
	srv := New(Options{
		Clusters: fakes.Manager{C: c},
		Store:    memory.New(),
		Turns:    turns,
		Presence: hub,
	})
	sess, err := turns.CreateSession(context.Background(), assistant.Session{
		Scope:      assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: ag.Name, OwnerUID: string(ag.UID)},
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqMeta := virtualworkspace.Request{
			Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
			Resource: "agents", Name: ag.Name, Verb: "presence-stream",
		}
		rctx := virtualworkspace.WithRequest(r.Context(), reqMeta)
		rctx = genericapirequest.WithUser(rctx, &user.DefaultInfo{Name: "alice"})
		r = r.WithContext(rctx)
		srv.newPresenceStreamHandler(&call{Request: reqMeta, client: c, caller: "alice"}, 15*time.Millisecond).ServeHTTP(w, r)
	}))
	defer ts.Close()

	resp, err := http.Post(ts.URL, "application/json", strings.NewReader(`{"sessionID":"`+sess.ID+`","peerId":"alice-reauth"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	br := bufio.NewReader(resp.Body)
	snap := readSSEMessage(t, br)
	if snap.event != "snapshot" {
		t.Fatalf("expected snapshot, got %+v", snap)
	}

	// Mark agent deleting; stream must tear down on the next reauth heartbeat.
	if err := c.Delete(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, br)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("presence stream did not tear down after agent deletion")
	}
	if peers := hub.Snapshot(fakes.Cluster, presenceKindSession, presenceUIDKey(string(ag.UID), sess.ID)); len(peers) != 0 {
		t.Fatalf("peer remained after reauthorize teardown: %+v", peers)
	}
}

type uidAgnosticTurns struct {
	assistantstore.Store
	shared assistant.Session
}

func (u uidAgnosticTurns) GetSession(_ context.Context, _ assistant.Scope, _ assistant.Viewer, id string) (assistant.Session, error) {
	if id != u.shared.ID {
		return assistant.Session{}, assistantstore.ErrNotFound
	}
	return u.shared, nil
}

type fakePresenceReviews struct {
	allowGet          atomic.Bool
	allowStreamCreate atomic.Bool
	sarCalls          atomic.Int32
}

func (r *fakePresenceReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (r *fakePresenceReviews) SubjectAccessReview(_ context.Context, _ string, rev *authorizationv1.SubjectAccessReview) error {
	r.sarCalls.Add(1)
	attrs := rev.Spec.ResourceAttributes
	if attrs == nil {
		return nil
	}
	if attrs.Subresource == "" && attrs.Verb == "get" {
		rev.Status.Allowed = r.allowGet.Load()
		return nil
	}
	if attrs.Subresource == "presence-stream" && attrs.Verb == "create" {
		rev.Status.Allowed = r.allowStreamCreate.Load()
		return nil
	}
	rev.Status.Allowed = false
	return nil
}

func TestPresenceStreamReauthorizeRBACAndUIDMismatch(t *testing.T) {
	t.Run("rbac revocation", func(t *testing.T) {
		ag := agent()
		c := fakes.Client(ag)
		turns := assistantmemory.New()
		hub := presence.NewHubWithTiming(nil, time.Minute, time.Hour, nil)
		defer hub.Close()
		reviews := &fakePresenceReviews{}
		reviews.allowGet.Store(true)
		reviews.allowStreamCreate.Store(false) // RemembersGrantsOnly means denial is never cached.
		reviewer := virtualworkspace.NewReviewer(reviews).RemembersGrantsOnly()

		srv := New(Options{
			Clusters: fakes.Manager{C: c},
			Reviewer: reviewer,
			Store:    memory.New(),
			Turns:    turns,
			Presence: hub,
		})
		sess, err := turns.CreateSession(context.Background(), assistant.Session{
			Scope:      assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: ag.Name, OwnerUID: string(ag.UID)},
			CreatedBy:  "alice",
			Visibility: assistant.VisibilityShared,
		})
		if err != nil {
			t.Fatal(err)
		}

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqMeta := virtualworkspace.Request{
				Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
				Resource: "agents", Name: ag.Name, Verb: "presence-stream", KubeVerb: "create",
			}
			rctx := virtualworkspace.WithRequest(r.Context(), reqMeta)
			rctx = genericapirequest.WithUser(rctx, &user.DefaultInfo{Name: "alice"})
			r = r.WithContext(rctx)
			srv.newPresenceStreamHandler(&call{Request: reqMeta, client: c, caller: "alice"}, 15*time.Millisecond).ServeHTTP(w, r)
		}))
		defer ts.Close()

		resp, err := http.Post(ts.URL, "application/json", strings.NewReader(`{"sessionID":"`+sess.ID+`","peerId":"alice-rbac"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		br := bufio.NewReader(resp.Body)
		if snap := readSSEMessage(t, br); snap.event != "snapshot" {
			t.Fatalf("expected snapshot, got %+v", snap)
		}

		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, br)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("presence stream did not tear down after RBAC revocation")
		}
		if reviews.sarCalls.Load() < 2 {
			t.Fatalf("expected SAR re-checks for get and presence-stream create, got %d", reviews.sarCalls.Load())
		}
	})

	t.Run("recreated agent uid mismatch", func(t *testing.T) {
		ag := agent()
		c := fakes.Client(ag)
		turns := assistantmemory.New()
		hub := presence.NewHubWithTiming(nil, time.Minute, time.Hour, nil)
		defer hub.Close()
		sess, err := turns.CreateSession(context.Background(), assistant.Session{
			Scope:      assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: ag.Name, OwnerUID: string(ag.UID)},
			CreatedBy:  "alice",
			Visibility: assistant.VisibilityShared,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Wrap turns so resolveSharedSession still resolves the shared session
		// after agent recreation, guaranteeing Reauthorize trips the UID mismatch check.
		srv := New(Options{
			Clusters: fakes.Manager{C: c},
			Store:    memory.New(),
			Turns:    uidAgnosticTurns{Store: turns, shared: sess},
			Presence: hub,
		})

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqMeta := virtualworkspace.Request{
				Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
				Resource: "agents", Name: ag.Name, Verb: "presence-stream", KubeVerb: "create",
			}
			rctx := virtualworkspace.WithRequest(r.Context(), reqMeta)
			rctx = genericapirequest.WithUser(rctx, &user.DefaultInfo{Name: "alice"})
			r = r.WithContext(rctx)
			srv.newPresenceStreamHandler(&call{Request: reqMeta, client: c, caller: "alice"}, 15*time.Millisecond).ServeHTTP(w, r)
		}))
		defer ts.Close()

		resp, err := http.Post(ts.URL, "application/json", strings.NewReader(`{"sessionID":"`+sess.ID+`","peerId":"alice-uid"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		br := bufio.NewReader(resp.Body)
		if snap := readSSEMessage(t, br); snap.event != "snapshot" {
			t.Fatalf("expected snapshot, got %+v", snap)
		}

		// Recreate agent with the exact same name and a new UID.
		_ = c.Delete(context.Background(), ag)
		recreated := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: ag.Name, UID: types.UID("agent-uid-recreated")}}
		if err := c.Create(context.Background(), recreated); err != nil {
			t.Fatal(err)
		}

		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, br)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("presence stream did not tear down after agent UID change")
		}
	})
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("connection reset")
}

func TestUpdatePresenceReadErrorAndOversize(t *testing.T) {
	f := newPresenceFixture(t, nil)

	// Oversized body -> 413 RequestEntityTooLarge.
	big := `{"sessionID":"s","peerId":"p","pad":"` + strings.Repeat("a", maxPresenceBody+128) + `"}`
	if w := f.postVerb(t, "alice", "presence", "", big); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", w.Code)
	}

	// Non-size read error -> 400 BadRequest.
	r := httptest.NewRequest(http.MethodPost, "/", failingReader{})
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: "agents", Name: f.agent.Name, Verb: "presence",
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
	w := httptest.NewRecorder()
	f.server.ServeHTTP(w, r.WithContext(ctx))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("read error status = %d, want 400", w.Code)
	}
}

func TestServeChatAndClearTypingForwardsLargeBodyAndUncancelledClear(t *testing.T) {
	const largeSize = (256 << 10) + 4096
	largePayload := `{"input":{"sessionID":"sess-large","content":"` + strings.Repeat("z", largeSize) + `"}}`
	var received string
	var cancelReq context.CancelFunc
	fakeChat := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		received = string(raw)
		if cancelReq != nil {
			cancelReq()
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"result":{}}`))
	})
	f := newPresenceFixture(t, fakeChat)
	sess := f.createSession(t, "alice", assistant.VisibilityShared)
	uidKey := presenceUIDKey(string(f.agent.UID), sess.ID)

	// >256 KiB body must arrive completely intact at s.chat.
	w := f.postVerb(t, "alice", "turn", "", largePayload)
	if w.Code != http.StatusOK {
		t.Fatalf("large turn status = %d %s", w.Code, w.Body.String())
	}
	if received != largePayload {
		t.Fatalf("forwarded body len = %d, want %d", len(received), len(largePayload))
	}

	// Typing clear must still succeed even if client cancels request right after 200.
	if w := f.postVerb(t, "alice", "presence", "", `{"sessionID":"`+sess.ID+`","peerId":"alice-disc","focus":{"typing":true}}`); w.Code != http.StatusOK {
		t.Fatalf("set typing status = %d %s", w.Code, w.Body.String())
	}
	reqCtx, cancel := context.WithCancel(context.Background())
	cancelReq = cancel
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"input":{"sessionID":"`+sess.ID+`","content":"bye"}}`)).WithContext(reqCtx)
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: "agents", Name: f.agent.Name, Verb: "turn",
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
	rec := httptest.NewRecorder()
	f.server.ServeHTTP(rec, r.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("turn with immediate disconnect status = %d %s", rec.Code, rec.Body.String())
	}
	snap := f.hub.Snapshot(fakes.Cluster, presenceKindSession, uidKey)
	if len(snap) != 1 || len(snap[0].Focus) != 0 {
		t.Fatalf("expected typing cleared despite cancelled request ctx, got %+v", snap)
	}
}

func TestPresenceRateLimitAndPrivateTurnSkipsClearFocus(t *testing.T) {
	fakeChat := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"result":{}}`))
	})
	f := newPresenceFixture(t, fakeChat)
	sharedSess := f.createSession(t, "alice", assistant.VisibilityShared)
	privateSess := f.createSession(t, "alice", assistant.VisibilityPrivate)

	// Burst limit allows normal traffic then returns 429 TooManyRequests.
	var saw429 bool
	for range int(presenceRateBurst) + 5 {
		w := f.postVerb(t, "alice", "presence", "", `{"sessionID":"`+sharedSess.ID+`","peerId":"alice-rl"}`)
		if w.Code == http.StatusTooManyRequests {
			saw429 = true
			break
		}
	}
	if !saw429 {
		t.Fatal("expected presence rate limiter to return 429 on flood")
	}

	// Private turn must NOT emit actionClearFocus onto the presence bus.
	var busHits atomic.Int32
	countingBus := &countingPresenceBus{onPublish: func() { busHits.Add(1) }}
	busHub := presence.NewHubWithTiming(countingBus, time.Minute, time.Hour, nil)
	defer busHub.Close()
	f.server.opts.Presence = busHub
	w := f.postVerb(t, "alice", "turn", "", `{"input":{"sessionID":"`+privateSess.ID+`","content":"secret"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("private turn = %d %s", w.Code, w.Body.String())
	}
	if got := busHits.Load(); got != 0 {
		t.Fatalf("expected private turn not to publish presence ClearFocus, got %d bus publishes", got)
	}
}

type countingPresenceBus struct {
	onPublish func()
}

func (b *countingPresenceBus) Publish(context.Context, string, string) {
	if b.onPublish != nil {
		b.onPublish()
	}
}

func (b *countingPresenceBus) Subscribe(func(string)) func() {
	return func() {}
}

func TestPresenceRateLimiterBoundedAndLeaveUsesSeparateBucket(t *testing.T) {
	var lim presenceRateLimiter
	now := time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC)
	for i := range presenceLimiterMaxKey + 200 {
		key := "ws/" + strconv.Itoa(i)
		if !lim.allow(key, now.Add(time.Duration(i)*time.Millisecond)) {
			t.Fatalf("expected fresh key %s allowed", key)
		}
	}
	lim.mu.Lock()
	gotLen := len(lim.buckets)
	lim.mu.Unlock()
	if gotLen > presenceLimiterMaxKey {
		t.Fatalf("rate limiter grew to %d keys, want <= %d", gotLen, presenceLimiterMaxKey)
	}

	f := newPresenceFixture(t, nil)
	sharedSess := f.createSession(t, "alice", assistant.VisibilityShared)
	// Exhaust typing burst for alice.
	var saw429 bool
	for range int(presenceRateBurst) + 5 {
		w := f.postVerb(t, "alice", "presence", "", `{"sessionID":"`+sharedSess.ID+`","peerId":"alice-rl"}`)
		if w.Code == http.StatusTooManyRequests {
			saw429 = true
			break
		}
	}
	if !saw429 {
		t.Fatal("expected typing burst to hit 429")
	}
	// Clean leave ({remove: true}) must NOT be blocked by the exhausted typing burst.
	w := f.postVerb(t, "alice", "presence", "", `{"sessionID":"`+sharedSess.ID+`","peerId":"alice-rl","remove":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected remove:true allowed after typing burst, got %d %s", w.Code, w.Body.String())
	}
}
