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

// Package storetest is the conformance suite every assistant store passes.
// It is the specification of the store.Store contract: where the interface
// comment and this suite disagree, the suite wins.
package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// Factory returns a store for one test. The suite closes it.
type Factory func(t *testing.T) store.Store

// Run runs the whole suite, its tests in parallel. Each test uses its own
// clusters, but the sweeps (expired leases, expired attachments) cross
// clusters, so the factory must give every test a store of its own: a fresh
// memory store, or a fresh Postgres schema.
func Run(t *testing.T, newStore Factory) {
	tests := []struct {
		name string
		fn   func(t *testing.T, s store.Store)
	}{
		{"SessionCRUD", testSessionCRUD},
		{"SessionScopeIsolation", testSessionScopeIsolation},
		{"SessionVisibility", testSessionVisibility},
		{"SessionPaging", testSessionPaging},
		{"SessionListFilters", testSessionListFilters},
		{"SessionHidden", testSessionHidden},
		{"SessionSearch", testSessionSearch},
		{"SessionDeleteCascades", testSessionDeleteCascades},
		{"TurnCreateIdempotent", testTurnCreateIdempotent},
		{"TurnOneActive", testTurnOneActive},
		{"TurnUpdateCAS", testTurnUpdateCAS},
		{"TurnLease", testTurnLease},
		{"TurnExpiredLeases", testTurnExpiredLeases},
		{"TurnCancel", testTurnCancel},
		{"TurnActorGroups", testTurnActorGroups},
		{"TurnConcurrentCreate", testTurnConcurrentCreate},
		{"TurnsWatch", testTurnsWatch},
		{"Items", testItems},
		{"ItemsTranscript", testItemsTranscript},
		{"SessionSnapshot", testSessionSnapshot},
		{"Events", testEvents},
		{"EventsDeltaPruning", testEventsDeltaPruning},
		{"EventsConcurrentAppend", testEventsConcurrentAppend},
		{"EventsWatch", testEventsWatch},
		{"EventsEphemeral", testEphemeralEvents},
		{"ToolCallLedger", testToolCallLedger},
		{"ToolCallInterrupted", testToolCallInterrupted},
		{"Requests", testRequests},
		{"RequestsConcurrentResolve", testRequestsConcurrentResolve},
		{"Attachments", testAttachments},
		{"Validation", testValidation},
		{"NULSanitization", testNULSanitization},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Errorf("close store: %v", err)
				}
			})
			defer func() {
				if r := recover(); r != nil {
					f, ok := r.(failure)
					if !ok {
						panic(r)
					}
					t.Fatalf("unexpected error: %v\n%s", f.err, f.stack)
				}
			}()
			tc.fn(t, s)
		})
	}
}

// Fixtures.

func newScope() assistant.Scope {
	return assistant.Scope{
		Cluster:   "cluster-" + uuid.NewString()[:8],
		OwnerKind: "Agent",
		Owner:     "helper",
		OwnerUID:  uuid.NewString(),
	}
}

var (
	alice  = assistant.Viewer{User: "alice"}
	bob    = assistant.Viewer{User: "bob"}
	system = assistant.Viewer{System: true}
)

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

// failure carries an unexpected error from must to the recover in Run,
// which fails the test. must panics because Go cannot pass a multi-value
// call along with another argument, and a must without t reads better than
// one closure per call.
type failure struct {
	err   error
	stack []byte
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(failure{err: err, stack: debug.Stack()})
	}
	return v
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got error %v, want %v", err, want)
	}
}

func jsonEqual(t *testing.T, got, want json.RawMessage) {
	t.Helper()
	var g, w any
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got invalid JSON %q: %v", got, err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("want invalid JSON %q: %v", want, err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if !bytes.Equal(gb, wb) {
		t.Fatalf("got JSON %s, want %s", got, want)
	}
}

func session(t *testing.T, s store.Store, scope assistant.Scope, by string, visibility assistant.Visibility) assistant.Session {
	t.Helper()
	return must(s.CreateSession(ctx(t), assistant.Session{Scope: scope, CreatedBy: by, Visibility: visibility}))
}

func turn(t *testing.T, s store.Store, sess assistant.Session) assistant.Turn {
	t.Helper()
	tr, created, err := s.CreateTurn(ctx(t), assistant.Turn{Cluster: sess.Scope.Cluster, SessionID: sess.ID, Actor: sess.CreatedBy})
	if err != nil || !created {
		t.Fatalf("create turn: created=%v err=%v", created, err)
	}
	return tr
}

func finish(t *testing.T, s store.Store, tr assistant.Turn) assistant.Turn {
	t.Helper()
	tr.Status = assistant.TurnCompleted
	return must(s.UpdateTurn(ctx(t), tr))
}

// Sessions.

// testTurnsWatch: a turn's creation and each change of its status are
// announced with its coordinates; a write that keeps the status is not.
func testTurnsWatch(t *testing.T, s store.Store) {
	scope := newScope()
	changes, cancel := must3(s.WatchTurns(ctx(t)))
	defer cancel()
	sess := session(t, s, scope, "alice", assistant.VisibilityShared)
	tr, _, err := s.CreateTurn(ctx(t), assistant.Turn{Cluster: scope.Cluster, SessionID: sess.ID, Actor: "alice", ClientRequestID: "run/r1#1"})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	next := func() store.TurnChange {
		t.Helper()
		for {
			select {
			case c := <-changes:
				if c.Resync || c.Cluster != scope.Cluster {
					continue // another test's, or a reconnect
				}
				return c
			case <-time.After(10 * time.Second):
				t.Fatal("no turn change")
			}
		}
	}
	if got := next(); got.TurnID != tr.ID || got.SessionID != sess.ID || got.ClientRequestID != "run/r1#1" || got.Status != tr.Status {
		t.Fatalf("created: got %+v", got)
	}
	tr.Usage.InputTokens = 7
	tr = must(s.UpdateTurn(ctx(t), tr))
	finish(t, s, tr)
	if got := next(); got.TurnID != tr.ID || got.Status != assistant.TurnCompleted {
		t.Fatalf("finished: got %+v, want the completed status and no change for the usage write", got)
	}
	cancel()
	cancel()
}

func must3[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(failure{err: err, stack: debug.Stack()})
	}
	return a, b
}

func testSessionCRUD(t *testing.T, s store.Store) {
	scope := newScope()
	created := must(s.CreateSession(ctx(t), assistant.Session{
		Scope: scope, CreatedBy: "alice", Title: "first", Runtime: "eino", Model: "m1",
		Settings: json.RawMessage(`{"b": 1, "a": [true]}`),
	}))
	if created.ID == "" || created.Visibility != assistant.VisibilityPrivate || created.CreatedAt.IsZero() {
		t.Fatalf("create did not fill defaults: %+v", created)
	}
	if created.EventSeq != 0 || created.ItemSeq != 0 {
		t.Fatalf("new session has sequences %d/%d", created.EventSeq, created.ItemSeq)
	}
	got := must(s.GetSession(ctx(t), scope, alice, created.ID))
	if got.Title != "first" || got.Model != "m1" || got.Runtime != "eino" || got.CreatedBy != "alice" || got.Scope != scope {
		t.Fatalf("get returned %+v", got)
	}
	jsonEqual(t, got.Settings, json.RawMessage(`{"a":[true],"b":1}`))

	_, err := s.CreateSession(ctx(t), assistant.Session{Scope: scope, ID: created.ID, CreatedBy: "alice"})
	wantErr(t, err, store.ErrExists)

	title, archived := "renamed", true
	updated := must(s.UpdateSession(ctx(t), scope, created.ID, store.SessionUpdate{
		Title: &title, RuntimeState: json.RawMessage(`{"cursor":3}`), Archived: &archived,
	}))
	if updated.Title != "renamed" || !updated.Archived || updated.Model != "m1" {
		t.Fatalf("update returned %+v", updated)
	}
	jsonEqual(t, updated.RuntimeState, json.RawMessage(`{"cursor":3}`))
	jsonEqual(t, updated.Settings, created.Settings)
	if updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Fatalf("update moved updatedAt backwards")
	}

	_, err = s.UpdateSession(ctx(t), scope, "missing", store.SessionUpdate{Title: &title})
	wantErr(t, err, store.ErrNotFound)

	// ExpectedTitle CAS: matching succeeds, mismatching returns ErrConflict
	// without mutating, and missing session returns ErrNotFound.
	wrongExpected := "stale-title"
	nextTitle := "should-not-apply"
	_, err = s.UpdateSession(ctx(t), scope, created.ID, store.SessionUpdate{Title: &nextTitle, ExpectedTitle: &wrongExpected})
	wantErr(t, err, store.ErrConflict)
	stillRenamed := must(s.GetSession(ctx(t), scope, alice, created.ID))
	if stillRenamed.Title != "renamed" {
		t.Fatalf("conflicted ExpectedTitle mutated title to %q", stillRenamed.Title)
	}
	rightExpected := "renamed"
	casTitle := "cas-updated"
	casUpdated := must(s.UpdateSession(ctx(t), scope, created.ID, store.SessionUpdate{Title: &casTitle, ExpectedTitle: &rightExpected}))
	if casUpdated.Title != "cas-updated" {
		t.Fatalf("CAS update title = %q, want cas-updated", casUpdated.Title)
	}
	_, err = s.UpdateSession(ctx(t), scope, "missing", store.SessionUpdate{Title: &casTitle, ExpectedTitle: &rightExpected})
	wantErr(t, err, store.ErrNotFound)

	// SettingsPatch atomically merges top-level keys, initializes empty/null
	// settings, and rejects conflicts or non-object JSON.
	patched := must(s.UpdateSession(ctx(t), scope, created.ID, store.SessionUpdate{
		SettingsPatch: json.RawMessage(`{"autoTitle":"First Auto","extra":true}`),
	}))
	jsonEqual(t, patched.Settings, json.RawMessage(`{"a":[true],"b":1,"autoTitle":"First Auto","extra":true}`))

	patched2 := must(s.UpdateSession(ctx(t), scope, created.ID, store.SessionUpdate{
		SettingsPatch: json.RawMessage(`{"autoTitle":"Refined Auto"}`),
	}))
	jsonEqual(t, patched2.Settings, json.RawMessage(`{"a":[true],"b":1,"autoTitle":"Refined Auto","extra":true}`))

	emptySess := must(s.CreateSession(ctx(t), assistant.Session{Scope: scope, CreatedBy: "alice", Settings: json.RawMessage(`null`)}))
	emptyPatched := must(s.UpdateSession(ctx(t), scope, emptySess.ID, store.SessionUpdate{
		SettingsPatch: json.RawMessage(`{"autoTitle":"From Null"}`),
	}))
	jsonEqual(t, emptyPatched.Settings, json.RawMessage(`{"autoTitle":"From Null"}`))

	_, err = s.UpdateSession(ctx(t), scope, created.ID, store.SessionUpdate{
		Settings:      json.RawMessage(`{"a":1}`),
		SettingsPatch: json.RawMessage(`{"b":2}`),
	})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.UpdateSession(ctx(t), scope, created.ID, store.SessionUpdate{
		Settings:      json.RawMessage{},
		SettingsPatch: json.RawMessage(`{"b":2}`),
	})
	wantErr(t, err, store.ErrInvalid)
	for _, bad := range []string{`[1,2]`, `"str"`, `null`} {
		_, err = s.UpdateSession(ctx(t), scope, created.ID, store.SessionUpdate{
			SettingsPatch: json.RawMessage(bad),
		})
		wantErr(t, err, store.ErrInvalid)
	}
	nonObjSess := must(s.CreateSession(ctx(t), assistant.Session{Scope: scope, CreatedBy: "alice", Settings: json.RawMessage(`[1,2]`)}))
	nonObjPatched := must(s.UpdateSession(ctx(t), scope, nonObjSess.ID, store.SessionUpdate{
		SettingsPatch: json.RawMessage(`{"autoTitle":"Ignored"}`),
	}))
	jsonEqual(t, nonObjPatched.Settings, json.RawMessage(`[1,2]`))

	if err := s.DeleteSession(ctx(t), scope, created.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.GetSession(ctx(t), scope, system, created.ID)
	wantErr(t, err, store.ErrNotFound)
	wantErr(t, s.DeleteSession(ctx(t), scope, created.ID), store.ErrNotFound)
}

func testSessionScopeIsolation(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityShared)

	recreated := scope
	recreated.OwnerUID = uuid.NewString()
	otherOwner := scope
	otherOwner.Owner = "other"
	otherCluster := scope
	otherCluster.Cluster = "cluster-other-" + uuid.NewString()[:8]

	for name, other := range map[string]assistant.Scope{"recreated": recreated, "owner": otherOwner, "cluster": otherCluster} {
		if _, err := s.GetSession(ctx(t), other, system, sess.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: get across scopes: %v", name, err)
		}
		page := must(s.ListSessions(ctx(t), other, system, store.ListSessionsOptions{}))
		if len(page.Sessions) != 0 {
			t.Errorf("%s: list across scopes returned %d sessions", name, len(page.Sessions))
		}
		title := "x"
		if _, err := s.UpdateSession(ctx(t), other, sess.ID, store.SessionUpdate{Title: &title}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: update across scopes: %v", name, err)
		}
		if err := s.DeleteSession(ctx(t), other, sess.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: delete across scopes: %v", name, err)
		}
	}
	must(s.GetSession(ctx(t), scope, system, sess.ID))
}

func testSessionVisibility(t *testing.T, s store.Store) {
	scope := newScope()
	private := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	shared := session(t, s, scope, "alice", assistant.VisibilityShared)
	bobs := session(t, s, scope, "bob", assistant.VisibilityPrivate)

	visible := func(v assistant.Viewer) []string {
		page := must(s.ListSessions(ctx(t), scope, v, store.ListSessionsOptions{}))
		var ids []string
		for _, sess := range page.Sessions {
			ids = append(ids, sess.ID)
		}
		sort.Strings(ids)
		return ids
	}
	sorted := func(ids ...string) []string { sort.Strings(ids); return ids }

	if got, want := visible(alice), sorted(private.ID, shared.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("alice sees %v, want %v", got, want)
	}
	if got, want := visible(bob), sorted(shared.ID, bobs.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("bob sees %v, want %v", got, want)
	}
	if got, want := visible(system), sorted(private.ID, shared.ID, bobs.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("system sees %v, want %v", got, want)
	}
	if got := visible(assistant.Viewer{}); fmt.Sprint(got) != fmt.Sprint([]string{shared.ID}) {
		t.Errorf("anonymous sees %v, want only the shared session", got)
	}

	_, err := s.GetSession(ctx(t), scope, bob, private.ID)
	wantErr(t, err, store.ErrNotFound)
	must(s.GetSession(ctx(t), scope, bob, shared.ID))
	must(s.GetSession(ctx(t), scope, system, private.ID))

	badVis := assistant.Visibility("org")
	_, err = s.UpdateSession(ctx(t), scope, private.ID, store.SessionUpdate{Visibility: &badVis})
	wantErr(t, err, store.ErrInvalid)

	visShared := assistant.VisibilityShared
	promoted := must(s.UpdateSession(ctx(t), scope, private.ID, store.SessionUpdate{Visibility: &visShared}))
	if promoted.Visibility != assistant.VisibilityShared {
		t.Fatalf("promoted visibility = %q, want %q", promoted.Visibility, assistant.VisibilityShared)
	}
	must(s.GetSession(ctx(t), scope, bob, private.ID))
}

func testSessionPaging(t *testing.T, s store.Store) {
	scope := newScope()
	want := map[string]bool{}
	for range 7 {
		want[session(t, s, scope, "alice", assistant.VisibilityPrivate).ID] = true
	}
	archived := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	yes := true
	must(s.UpdateSession(ctx(t), scope, archived.ID, store.SessionUpdate{Archived: &yes}))

	var all []assistant.Session
	opts := store.ListSessionsOptions{Limit: 3}
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatalf("paging did not terminate")
		}
		page := must(s.ListSessions(ctx(t), scope, alice, opts))
		if len(page.Sessions) > 3 {
			t.Fatalf("page of %d exceeds the limit", len(page.Sessions))
		}
		all = append(all, page.Sessions...)
		if page.Continue == "" {
			break
		}
		opts.Continue = page.Continue
	}
	if len(all) != len(want) {
		t.Fatalf("paged %d sessions, want %d", len(all), len(want))
	}
	for i, sess := range all {
		if !want[sess.ID] {
			t.Fatalf("unexpected or repeated session %s", sess.ID)
		}
		delete(want, sess.ID)
		if i > 0 {
			prev := all[i-1]
			if sess.UpdatedAt.After(prev.UpdatedAt) || (sess.UpdatedAt.Equal(prev.UpdatedAt) && sess.ID > prev.ID) {
				t.Fatalf("sessions not newest first at %d", i)
			}
		}
	}

	page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Archived: true}))
	if len(page.Sessions) != 1 || page.Sessions[0].ID != archived.ID {
		t.Fatalf("archived list returned %+v", page.Sessions)
	}

	_, err := s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Continue: "not a cursor!"})
	wantErr(t, err, store.ErrInvalid)
}

func testSessionListFilters(t *testing.T, s store.Store) {
	scope := newScope()
	alice := assistant.Viewer{User: "alice"}

	privSQ := must(s.CreateSession(ctx(t), assistant.Session{
		Scope:      scope,
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityPrivate,
		Settings:   json.RawMessage(`{"kind":"side-question","parentSessionId":"p-1","parentItemSeq":2}`),
	}))
	sharedSQ := must(s.CreateSession(ctx(t), assistant.Session{
		Scope:      scope,
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"kind":"side-question","parentSessionId":"p-1","parentItemSeq":3}`),
	}))
	otherSQ := must(s.CreateSession(ctx(t), assistant.Session{
		Scope:      scope,
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityPrivate,
		Settings:   json.RawMessage(`{"kind":"side-question","parentSessionId":"p-2"}`),
	}))
	nilSettings := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	numParent := must(s.CreateSession(ctx(t), assistant.Session{
		Scope:      scope,
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityPrivate,
		Settings:   json.RawMessage(`{"kind":"side-question","parentSessionId":123}`),
	}))
	archSQ := must(s.CreateSession(ctx(t), assistant.Session{
		Scope:      scope,
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityPrivate,
		Settings:   json.RawMessage(`{"kind":"side-question","parentSessionId":"p-1"}`),
	}))
	yes := true
	must(s.UpdateSession(ctx(t), scope, archSQ.ID, store.SessionUpdate{Archived: &yes}))

	idsOf := func(opts store.ListSessionsOptions) []string {
		t.Helper()
		page := must(s.ListSessions(ctx(t), scope, alice, opts))
		out := make([]string, len(page.Sessions))
		for i, sess := range page.Sessions {
			out[i] = sess.ID
		}
		sort.Strings(out)
		return out
	}
	sorted := func(ids ...string) []string { sort.Strings(ids); return ids }

	if got, want := idsOf(store.ListSessionsOptions{Visibility: assistant.VisibilityPrivate}), sorted(privSQ.ID, otherSQ.ID, nilSettings.ID, numParent.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("private filter = %v, want %v", got, want)
	}
	if got, want := idsOf(store.ListSessionsOptions{Visibility: assistant.VisibilityShared}), sorted(sharedSQ.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("shared filter = %v, want %v", got, want)
	}
	if got, want := idsOf(store.ListSessionsOptions{
		SettingsMatch: map[string]string{"kind": "side-question", "parentSessionId": "p-1"},
	}), sorted(privSQ.ID, sharedSQ.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("settings filter = %v, want %v", got, want)
	}
	if got, want := idsOf(store.ListSessionsOptions{
		Visibility:    assistant.VisibilityPrivate,
		SettingsMatch: map[string]string{"kind": "side-question", "parentSessionId": "p-1"},
	}), sorted(privSQ.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("private + settings filter = %v, want %v", got, want)
	}
	if got, want := idsOf(store.ListSessionsOptions{
		Archived:      true,
		Visibility:    assistant.VisibilityPrivate,
		SettingsMatch: map[string]string{"kind": "side-question", "parentSessionId": "p-1"},
	}), sorted(archSQ.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("archived + private + settings filter = %v, want %v", got, want)
	}
	if got := idsOf(store.ListSessionsOptions{
		Visibility:    assistant.VisibilityPrivate,
		SettingsMatch: map[string]string{"parentSessionId": "123"},
	}); len(got) != 0 {
		t.Fatalf("non-string settings value matched %v, want empty", got)
	}

	_, err := s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Visibility: assistant.Visibility("org")})
	wantErr(t, err, store.ErrInvalid)
}

func testSessionHidden(t *testing.T, s store.Store) {
	scope := newScope()
	create := func(title string, settings json.RawMessage) assistant.Session {
		t.Helper()
		sess := must(s.CreateSession(ctx(t), assistant.Session{
			Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Title: title, Settings: settings,
		}))
		must(s.AppendItem(ctx(t), assistant.Item{
			Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.ItemAgentMessage, Content: "hiddencheckmarker " + title,
		}))
		return sess
	}

	// Non-true "hidden" values (including SQL NULL and non-object JSONB) stay visible by default; only boolean true hides.
	sSQLNull := create("sql-null", nil)
	sNonObj := create("non-object", json.RawMessage(`[]`))
	sNoKey := create("no-key", json.RawMessage(`{"team":"core"}`))
	sHidden1 := create("hidden-1", json.RawMessage(`{"hidden":true,"team":"core"}`))
	sFalse := create("hidden-false", json.RawMessage(`{"hidden":false,"team":"core"}`))
	sHidden2 := create("hidden-2", json.RawMessage(`{"hidden":true,"team":"ops"}`))
	sString := create("hidden-string", json.RawMessage(`{"hidden":"true","team":"core"}`))
	sHidden3 := create("hidden-3", json.RawMessage(`{"hidden":true,"team":"core"}`))
	sNull := create("hidden-null", json.RawMessage(`{"hidden":null,"team":"ops"}`))
	sHidden4 := create("hidden-4", json.RawMessage(`{"hidden":true,"team":"core"}`))
	sPrivHidden := must(s.CreateSession(ctx(t), assistant.Session{
		Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "private-hidden",
		Settings: json.RawMessage(`{"hidden":true}`),
	}))
	must(s.AppendItem(ctx(t), assistant.Item{
		Cluster: scope.Cluster, SessionID: sPrivHidden.ID, Type: assistant.ItemAgentMessage, Content: "hiddencheckmarker private-hidden",
	}))

	pageAllAs := func(viewer assistant.Viewer, opts store.ListSessionsOptions) []string {
		t.Helper()
		var ids []string
		for pages := 0; ; pages++ {
			if pages > 10 {
				t.Fatalf("pagination did not terminate for opts=%+v", opts)
			}
			page := must(s.ListSessions(ctx(t), scope, viewer, opts))
			for _, sess := range page.Sessions {
				ids = append(ids, sess.ID)
			}
			if page.Continue == "" {
				break
			}
			opts.Continue = page.Continue
		}
		sort.Strings(ids)
		return ids
	}
	pageAll := func(opts store.ListSessionsOptions) []string { return pageAllAs(alice, opts) }
	sorted := func(ids ...string) []string { sort.Strings(ids); return ids }

	wantVisible := sorted(sSQLNull.ID, sNonObj.ID, sNoKey.ID, sFalse.ID, sString.ID, sNull.ID)
	wantSharedAll := sorted(sSQLNull.ID, sNonObj.ID, sNoKey.ID, sHidden1.ID, sFalse.ID, sHidden2.ID, sString.ID, sHidden3.ID, sNull.ID, sHidden4.ID)
	wantAll := sorted(append(append([]string(nil), wantSharedAll...), sPrivHidden.ID)...)

	// Cursor pagination across interleaved hidden rows omits hidden rows without gaps/duplicates.
	if got := pageAll(store.ListSessionsOptions{Limit: 2}); fmt.Sprint(got) != fmt.Sprint(wantVisible) {
		t.Fatalf("paged default browse = %v, want %v", got, wantVisible)
	}
	if got := pageAll(store.ListSessionsOptions{Limit: 2, IncludeHidden: true}); fmt.Sprint(got) != fmt.Sprint(wantAll) {
		t.Fatalf("paged IncludeHidden browse = %v, want %v", got, wantAll)
	}
	if got := pageAll(store.ListSessionsOptions{Query: "hiddencheckmarker", Limit: 2}); fmt.Sprint(got) != fmt.Sprint(wantVisible) {
		t.Fatalf("paged default search = %v, want %v", got, wantVisible)
	}
	if got := pageAll(store.ListSessionsOptions{Query: "hiddencheckmarker", Limit: 2, IncludeHidden: true}); fmt.Sprint(got) != fmt.Sprint(wantAll) {
		t.Fatalf("paged IncludeHidden search = %v, want %v", got, wantAll)
	}

	// Cross-viewer privacy: IncludeHidden does not expose another user's private hidden session.
	if got := pageAllAs(bob, store.ListSessionsOptions{Limit: 2, IncludeHidden: true}); fmt.Sprint(got) != fmt.Sprint(wantSharedAll) {
		t.Fatalf("bob IncludeHidden browse = %v, want %v", got, wantSharedAll)
	}
	if got := pageAllAs(bob, store.ListSessionsOptions{Query: "hiddencheckmarker", Limit: 2, IncludeHidden: true}); fmt.Sprint(got) != fmt.Sprint(wantSharedAll) {
		t.Fatalf("bob IncludeHidden search = %v, want %v", got, wantSharedAll)
	}

	// SettingsMatch combined with IncludeHidden: false/true (both browse and search).
	wantCoreVisible := sorted(sNoKey.ID, sFalse.ID, sString.ID)
	wantCoreAll := sorted(sNoKey.ID, sHidden1.ID, sFalse.ID, sString.ID, sHidden3.ID, sHidden4.ID)
	if got := pageAll(store.ListSessionsOptions{
		SettingsMatch: map[string]string{"team": "core"},
		Limit:         2,
	}); fmt.Sprint(got) != fmt.Sprint(wantCoreVisible) {
		t.Fatalf("SettingsMatch default browse = %v, want %v", got, wantCoreVisible)
	}
	if got := pageAll(store.ListSessionsOptions{
		SettingsMatch: map[string]string{"team": "core"},
		IncludeHidden: true,
		Limit:         2,
	}); fmt.Sprint(got) != fmt.Sprint(wantCoreAll) {
		t.Fatalf("SettingsMatch IncludeHidden browse = %v, want %v", got, wantCoreAll)
	}
	if got := pageAll(store.ListSessionsOptions{
		Query:         "hiddencheckmarker",
		SettingsMatch: map[string]string{"team": "core"},
		Limit:         2,
	}); fmt.Sprint(got) != fmt.Sprint(wantCoreVisible) {
		t.Fatalf("SettingsMatch default search = %v, want %v", got, wantCoreVisible)
	}
	if got := pageAll(store.ListSessionsOptions{
		Query:         "hiddencheckmarker",
		SettingsMatch: map[string]string{"team": "core"},
		IncludeHidden: true,
		Limit:         2,
	}); fmt.Sprint(got) != fmt.Sprint(wantCoreAll) {
		t.Fatalf("SettingsMatch IncludeHidden search = %v, want %v", got, wantCoreAll)
	}
}

func testSessionSearch(t *testing.T, s store.Store) {
	scope := newScope()
	otherScope := newScope()

	create := func(sc assistant.Scope, by string, vis assistant.Visibility, title string, settings json.RawMessage) assistant.Session {
		t.Helper()
		return must(s.CreateSession(ctx(t), assistant.Session{
			Scope: sc, CreatedBy: by, Visibility: vis, Title: title, Settings: settings,
		}))
	}
	appendMsg := func(sess assistant.Session, typ assistant.ItemType, content string) assistant.Item {
		t.Helper()
		return must(s.AppendItem(ctx(t), assistant.Item{
			Cluster: sess.Scope.Cluster, SessionID: sess.ID, Type: typ, Content: content,
		}))
	}

	// 1. Empty/whitespace query leaves Matches nil and behaves as unfiltered listing.
	sTitle := create(scope, "alice", assistant.VisibilityShared, "Refactor ThreadsWorkspace sidebar", nil)
	appendMsg(sTitle, assistant.ItemUserMessage, "Just checking layout.")
	unfiltered := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "   "}))
	if unfiltered.Matches != nil || len(unfiltered.Sessions) != 1 {
		t.Fatalf("whitespace query: sessions=%d matches=%v, want 1 and nil matches", len(unfiltered.Sessions), unfiltered.Matches)
	}

	// Title-only match (including mid-word substring match).
	titleHit := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "Workspace"}))
	if len(titleHit.Sessions) != 1 || titleHit.Sessions[0].ID != sTitle.ID {
		t.Fatalf("title substring query = %+v, want [%s]", titleHit.Sessions, sTitle.ID)
	}
	if m := titleHit.Matches[sTitle.ID]; m.MatchedIn != "title" || m.Snippet != "" || m.ItemSeq != 0 {
		t.Fatalf("title-only match = %+v", m)
	}

	// 2. user_message content match.
	sUser := create(scope, "alice", assistant.VisibilityShared, "Morning check-in", nil)
	uItem := appendMsg(sUser, assistant.ItemUserMessage, "Please investigate the flaky retry loop in unicornhandler before Friday.")
	userHit := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "unicornhandler"}))
	if len(userHit.Sessions) != 1 || userHit.Sessions[0].ID != sUser.ID {
		t.Fatalf("user_message query = %+v, want [%s]", userHit.Sessions, sUser.ID)
	}
	if m := userHit.Matches[sUser.ID]; m.MatchedIn != "content" || m.ItemType != assistant.ItemUserMessage || m.ItemSeq != uItem.Seq || m.Snippet == "" {
		t.Fatalf("user_message match = %+v", m)
	}

	// 3. agent_message match: PR numbers, prefix, commit SHA, URL, and file path.
	sAgent := create(scope, "alice", assistant.VisibilityShared, "Cleanup review", nil)
	aItem := appendMsg(sAgent, assistant.ItemAgentMessage,
		"Removed both requested controls and updated PR #1446 (commit 3a8cdb01b ). See https://github.com/railgrid/railgrid/pull/1446 and pkg/addons/agents/ThreadsWorkspace.vue.")
	for _, q := range []string{"1446", "#1446", "144", "3a8cd"} {
		page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: q}))
		if len(page.Sessions) != 1 || page.Sessions[0].ID != sAgent.ID {
			t.Fatalf("query %q sessions = %+v, want [%s]", q, page.Sessions, sAgent.ID)
		}
		m := page.Matches[sAgent.ID]
		if m.MatchedIn != "content" || m.ItemType != assistant.ItemAgentMessage || m.ItemSeq != aItem.Seq || m.Snippet == "" {
			t.Fatalf("query %q match = %+v", q, m)
		}
	}

	// URL-only PR number and file path token match.
	sURL := create(scope, "alice", assistant.VisibilityShared, "Link drop", nil)
	appendMsg(sURL, assistant.ItemAgentMessage, "Check https://github.com/railgrid/railgrid/pull/9876 and pkg/addons/agents/FancyWidget.vue")
	if page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "9876"})); len(page.Sessions) != 1 || page.Sessions[0].ID != sURL.ID {
		t.Fatalf("URL token query = %+v, want [%s]", page.Sessions, sURL.ID)
	}
	if page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "FancyWidget"})); len(page.Sessions) != 1 || page.Sessions[0].ID != sURL.ID {
		t.Fatalf("path token query = %+v, want [%s]", page.Sessions, sURL.ID)
	}

	// 4. Both title and content match.
	sBoth := create(scope, "alice", assistant.VisibilityShared, "Deploy zephyrgate", nil)
	bothItem := appendMsg(sBoth, assistant.ItemAgentMessage, "Rolled out zephyrgate to staging.")
	bothPage := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "zephyrgate"}))
	if len(bothPage.Sessions) != 1 || bothPage.Sessions[0].ID != sBoth.ID {
		t.Fatalf("both query = %+v, want [%s]", bothPage.Sessions, sBoth.ID)
	}
	if m := bothPage.Matches[sBoth.ID]; m.MatchedIn != "both" || m.ItemSeq != bothItem.Seq || m.Snippet == "" {
		t.Fatalf("both match = %+v", m)
	}

	// 5. Multi-word query across two items, plus snippet preference for item matching ALL tokens.
	sMulti := create(scope, "alice", assistant.VisibilityShared, "Cross-turn chat", nil)
	appendMsg(sMulti, assistant.ItemUserMessage, "Let's tighten the sidebar layout.")
	appendMsg(sMulti, assistant.ItemAgentMessage, "Updated PR 7788 for the button.")
	multiPage := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "sidebar 7788"}))
	if len(multiPage.Sessions) != 1 || multiPage.Sessions[0].ID != sMulti.ID {
		t.Fatalf("cross-item multi-word query = %+v, want [%s]", multiPage.Sessions, sMulti.ID)
	}
	sPreferAll := create(scope, "alice", assistant.VisibilityShared, "Rank check", nil)
	allItem := appendMsg(sPreferAll, assistant.ItemAgentMessage, "alphaq betaq together here")
	appendMsg(sPreferAll, assistant.ItemAgentMessage, "newer message mentioning alphaq only")
	prefPage := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "alphaq betaq"}))
	if len(prefPage.Sessions) != 1 || prefPage.Sessions[0].ID != sPreferAll.ID {
		t.Fatalf("prefer-all query = %+v, want [%s]", prefPage.Sessions, sPreferAll.ID)
	}
	if m := prefPage.Matches[sPreferAll.ID]; m.ItemSeq != allItem.Seq {
		t.Fatalf("prefer-all picked itemSeq=%d, want %d (item matching all tokens)", m.ItemSeq, allItem.Seq)
	}

	// 6. Non-searchable item types are ignored.
	sIgnored := create(scope, "alice", assistant.VisibilityShared, "Hidden types", nil)
	for _, typ := range []assistant.ItemType{
		assistant.ItemToolCall,
		assistant.ItemReasoning,
		assistant.ItemSubagent,
		assistant.ItemNotice,
	} {
		appendMsg(sIgnored, typ, "secretneedleword")
	}
	must(s.AppendItem(ctx(t), assistant.Item{
		Cluster: scope.Cluster, SessionID: sIgnored.ID, Type: assistant.ItemCompaction, Content: "secretneedleword", Through: 1,
	}))
	if page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "secretneedleword"})); len(page.Sessions) != 0 {
		t.Fatalf("non-searchable item types matched %+v, want empty", page.Sessions)
	}

	// 7. Streaming item updated via UpdateItem becomes searchable.
	sStream := create(scope, "alice", assistant.VisibilityShared, "Streaming chat", nil)
	streamItem := must(s.AppendItem(ctx(t), assistant.Item{
		Cluster: scope.Cluster, SessionID: sStream.ID, Type: assistant.ItemAgentMessage, Status: assistant.ItemInProgress, Content: "",
	}))
	if page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "streamedtoken"})); len(page.Sessions) != 0 {
		t.Fatalf("empty in_progress item matched %+v", page.Sessions)
	}
	streamItem.Status = assistant.ItemCompleted
	streamItem.Content = "Finished emitting streamedtoken cleanly."
	must(s.UpdateItem(ctx(t), streamItem))
	if page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "streamedtoken"})); len(page.Sessions) != 1 || page.Sessions[0].ID != sStream.ID {
		t.Fatalf("updated item query = %+v, want [%s]", page.Sessions, sStream.ID)
	}

	// 8. Scope isolation, visibility, archived, settings filter, and cursor pagination.
	sPrivate := create(scope, "alice", assistant.VisibilityPrivate, "Private note", json.RawMessage(`{"team":"core"}`))
	appendMsg(sPrivate, assistant.ItemAgentMessage, "commonmarker for filtering")
	sShared1 := create(scope, "alice", assistant.VisibilityShared, "Shared one", json.RawMessage(`{"team":"core"}`))
	appendMsg(sShared1, assistant.ItemAgentMessage, "commonmarker for filtering")
	sShared2 := create(scope, "alice", assistant.VisibilityShared, "Shared two", json.RawMessage(`{"team":"ops"}`))
	appendMsg(sShared2, assistant.ItemAgentMessage, "commonmarker for filtering")
	sArchived := create(scope, "alice", assistant.VisibilityShared, "Old archived", nil)
	appendMsg(sArchived, assistant.ItemAgentMessage, "commonmarker for filtering")
	yes := true
	must(s.UpdateSession(ctx(t), scope, sArchived.ID, store.SessionUpdate{Archived: &yes}))
	sOtherScope := create(otherScope, "alice", assistant.VisibilityShared, "Other scope", nil)
	appendMsg(sOtherScope, assistant.ItemAgentMessage, "commonmarker for filtering")

	if page := must(s.ListSessions(ctx(t), scope, bob, store.ListSessionsOptions{Query: "commonmarker"})); len(page.Sessions) != 2 {
		t.Fatalf("bob visibility search got %d sessions, want 2 (shared live only)", len(page.Sessions))
	}
	if page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "commonmarker", Archived: true})); len(page.Sessions) != 1 || page.Sessions[0].ID != sArchived.ID {
		t.Fatalf("archived search got %+v, want [%s]", page.Sessions, sArchived.ID)
	}
	if page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{
		Query: "commonmarker", SettingsMatch: map[string]string{"team": "core"},
	})); len(page.Sessions) != 2 {
		t.Fatalf("settings search got %d sessions, want 2", len(page.Sessions))
	}
	if page := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{
		Query: "commonmarker", Visibility: assistant.VisibilityPrivate,
	})); len(page.Sessions) != 1 || page.Sessions[0].ID != sPrivate.ID {
		t.Fatalf("visibility filter search got %+v, want [%s]", page.Sessions, sPrivate.ID)
	}

	p1 := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "commonmarker", Limit: 2}))
	if len(p1.Sessions) != 2 || p1.Continue == "" {
		t.Fatalf("page 1 = len %d continue %q, want 2 and cursor", len(p1.Sessions), p1.Continue)
	}
	p2 := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "commonmarker", Limit: 2, Continue: p1.Continue}))
	if len(p2.Sessions) != 1 || p2.Continue != "" {
		t.Fatalf("page 2 = len %d continue %q, want 1 and empty cursor", len(p2.Sessions), p2.Continue)
	}
	seen := map[string]bool{p1.Sessions[0].ID: true, p1.Sessions[1].ID: true, p2.Sessions[0].ID: true}
	if !seen[sPrivate.ID] || !seen[sShared1.ID] || !seen[sShared2.ID] {
		t.Fatalf("paginated search missed sessions: %v", seen)
	}

	// 9. Punctuation-only query matches literal punctuation without error.
	sPunct := create(scope, "alice", assistant.VisibilityShared, "Punctuation", nil)
	appendMsg(sPunct, assistant.ItemAgentMessage, "Wait what???")
	punctPage := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "???"}))
	if len(punctPage.Sessions) != 1 || punctPage.Sessions[0].ID != sPunct.ID {
		t.Fatalf("punctuation query = %+v, want [%s]", punctPage.Sessions, sPunct.ID)
	}
	if m := punctPage.Matches[sPunct.ID]; m.MatchedIn != "content" || m.Snippet == "" {
		t.Fatalf("punctuation match = %+v", m)
	}

	// 10. Search results preserve active turn status and pending request kind.
	sWaiting := create(scope, "alice", assistant.VisibilityShared, "Waiting question", nil)
	appendMsg(sWaiting, assistant.ItemAgentMessage, "waitingquestionneedle please answer")
	tr := turn(t, s, sWaiting)
	tr.Status = assistant.TurnWaiting
	tr = must(s.UpdateTurn(ctx(t), tr))
	must(s.CreateRequest(ctx(t), assistant.Request{
		Scope: scope, SessionID: sWaiting.ID, TurnID: tr.ID,
		Kind: assistant.RequestInput, Prompt: "pick an option", State: assistant.RequestPending,
	}))
	waitPage := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "waitingquestionneedle"}))
	if len(waitPage.Sessions) != 1 || waitPage.Sessions[0].ID != sWaiting.ID {
		t.Fatalf("waiting search = %+v, want [%s]", waitPage.Sessions, sWaiting.ID)
	}
	gotWait := waitPage.Sessions[0]
	if gotWait.ActiveTurnID != tr.ID || gotWait.ActiveTurnStatus != assistant.TurnWaiting || gotWait.ActiveRequestKind != assistant.RequestInput {
		t.Fatalf("waiting search session = %+v, want turn=%s status=waiting requestKind=input", gotWait, tr.ID)
	}

	// 11. Hidden sessions are omitted from browse and search unless IncludeHidden is set,
	// while remaining directly readable by ID.
	sHidden := create(scope, "alice", assistant.VisibilityShared, "Hidden run", json.RawMessage(`{"hidden":true}`))
	appendMsg(sHidden, assistant.ItemAgentMessage, "hiddenrunneedle secret")
	hiddenBrowse := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{}))
	for _, sess := range hiddenBrowse.Sessions {
		if sess.ID == sHidden.ID {
			t.Fatalf("default ListSessions returned hidden session %s", sHidden.ID)
		}
	}
	hiddenSearch := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "hiddenrunneedle"}))
	if len(hiddenSearch.Sessions) != 0 {
		t.Fatalf("default search returned hidden session: %+v", hiddenSearch.Sessions)
	}
	incBrowse := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{IncludeHidden: true}))
	foundHidden := false
	for _, sess := range incBrowse.Sessions {
		if sess.ID == sHidden.ID {
			foundHidden = true
		}
	}
	if !foundHidden {
		t.Fatalf("IncludeHidden browse omitted %s", sHidden.ID)
	}
	incSearch := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{Query: "hiddenrunneedle", IncludeHidden: true}))
	if len(incSearch.Sessions) != 1 || incSearch.Sessions[0].ID != sHidden.ID {
		t.Fatalf("IncludeHidden search = %+v, want [%s]", incSearch.Sessions, sHidden.ID)
	}
	if got := must(s.GetSession(ctx(t), scope, alice, sHidden.ID)); got.ID != sHidden.ID {
		t.Fatalf("GetSession(%s) = %+v", sHidden.ID, got)
	}
	if snap := must(s.SessionSnapshot(ctx(t), scope, alice, sHidden.ID, store.ListOptions{})); snap.Session.ID != sHidden.ID {
		t.Fatalf("SessionSnapshot(%s) = %+v", sHidden.ID, snap.Session)
	}
}

func testSessionDeleteCascades(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)
	must(s.AppendItem(ctx(t), assistant.Item{Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.ItemUserMessage, Content: "hi"}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.EventTurnStarted, TurnID: tr.ID}))
	call, _, err := s.BeginToolCall(ctx(t), assistant.ToolCall{Cluster: scope.Cluster, TurnID: tr.ID, CallID: "c1", Tool: "read", Effect: assistant.ToolRead})
	if err != nil {
		t.Fatal(err)
	}
	req := must(s.CreateRequest(ctx(t), assistant.Request{Scope: scope, SessionID: sess.ID, TurnID: tr.ID, Kind: assistant.RequestApproval}))
	att := must(s.PutAttachment(ctx(t), assistant.Attachment{Scope: scope, CreatedBy: "alice", MediaType: "text/plain", Size: 2, SHA256: "ab", BlobRef: "blob/1"}))
	must(s.BindAttachment(ctx(t), scope, att.ID, sess.ID, tr.ID))

	if err := s.DeleteSession(ctx(t), scope, sess.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.GetTurn(ctx(t), scope.Cluster, tr.ID)
	wantErr(t, err, store.ErrNotFound)
	_, err = s.GetToolCall(ctx(t), scope.Cluster, tr.ID, call.CallID)
	wantErr(t, err, store.ErrNotFound)
	_, err = s.GetRequest(ctx(t), scope, req.ID)
	wantErr(t, err, store.ErrNotFound)
	if items := must(s.ListItems(ctx(t), scope.Cluster, sess.ID, store.ListOptions{})); len(items) != 0 {
		t.Fatalf("items survived the session: %d", len(items))
	}
	if events := must(s.ListEvents(ctx(t), scope.Cluster, sess.ID, 0, 0)); len(events) != 0 {
		t.Fatalf("events survived the session: %d", len(events))
	}

	// The attachment stays until the sweep collects it, so its blob can go
	// with it.
	must(s.GetAttachment(ctx(t), scope, att.ID))
	if !sweepFinds(t, s, att.ID) {
		t.Fatalf("orphaned attachment was not collected")
	}
	_, err = s.GetAttachment(ctx(t), scope, att.ID)
	wantErr(t, err, store.ErrNotFound)
}

// sweepFinds runs the attachment sweep until it has collected id.
func sweepFinds(t *testing.T, s store.Store, id string) bool {
	t.Helper()
	for range 50 {
		swept := must(s.DeleteExpiredAttachments(ctx(t), store.MaxLimit))
		for _, a := range swept {
			if a.ID == id {
				if a.BlobRef == "" {
					t.Fatalf("swept attachment %s came back without its blob ref", id)
				}
				return true
			}
		}
		if len(swept) == 0 {
			break
		}
	}
	return false
}

// Turns.

func testTurnCreateIdempotent(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	in := assistant.Turn{Cluster: scope.Cluster, SessionID: sess.ID, Actor: "alice", Trigger: "user", ClientRequestID: "req-1", Mode: "chat"}
	first, created, err := s.CreateTurn(ctx(t), in)
	if err != nil || !created {
		t.Fatalf("first create: created=%v err=%v", created, err)
	}
	if first.Status != assistant.TurnQueued || first.Revision == 0 || first.ID == "" || first.CreatedAt.IsZero() {
		t.Fatalf("create did not fill defaults: %+v", first)
	}
	again, created, err := s.CreateTurn(ctx(t), in)
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("retried create: created=%v err=%v id=%s want %s", created, err, again.ID, first.ID)
	}
	// The request id still answers once the turn finished.
	finish(t, s, first)
	again, created, err = s.CreateTurn(ctx(t), in)
	if err != nil || created || again.ID != first.ID || again.Status != assistant.TurnCompleted {
		t.Fatalf("retried create after finish: created=%v err=%v turn=%+v", created, err, again)
	}

	_, _, err = s.CreateTurn(ctx(t), assistant.Turn{Cluster: scope.Cluster, SessionID: "missing", Actor: "alice"})
	wantErr(t, err, store.ErrNotFound)
}

func testTurnOneActive(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	first := turn(t, s, sess)
	_, _, err := s.CreateTurn(ctx(t), assistant.Turn{Cluster: scope.Cluster, SessionID: sess.ID, Actor: "alice"})
	wantErr(t, err, store.ErrTurnActive)

	active := must(s.ActiveTurn(ctx(t), scope.Cluster, sess.ID))
	if active.ID != first.ID {
		t.Fatalf("active turn is %s, want %s", active.ID, first.ID)
	}

	// Another session is independent.
	other := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	turn(t, s, other)

	finished := finish(t, s, first)
	_, err = s.ActiveTurn(ctx(t), scope.Cluster, sess.ID)
	wantErr(t, err, store.ErrNotFound)
	second := turn(t, s, sess)

	// A finished turn cannot be revived while another is active.
	finished.Status = assistant.TurnRunning
	_, err = s.UpdateTurn(ctx(t), finished)
	wantErr(t, err, store.ErrTurnActive)
	must(s.GetTurn(ctx(t), scope.Cluster, second.ID))
}

func testTurnUpdateCAS(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)

	started := time.Now().UTC().Truncate(time.Second)
	next := tr
	next.Status = assistant.TurnRunning
	next.StartedAt = started
	next.Checkpoint = json.RawMessage(`{"step":1}`)
	next.Usage = assistant.Usage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 4, CacheWriteTokens: 2, USDMicros: 1234,
		Completeness: assistant.UsagePartial, CostBasis: assistant.CostCatalogEstimate}
	running := must(s.UpdateTurn(ctx(t), next))
	if running.Revision != tr.Revision+1 {
		t.Fatalf("revision %d, want %d", running.Revision, tr.Revision+1)
	}

	_, err := s.UpdateTurn(ctx(t), next) // stale revision
	wantErr(t, err, store.ErrConflict)

	running.Status = assistant.TurnCompleted
	running.FinishedAt = started.Add(time.Minute)
	running.WorkedMS = 4200
	running.Result = json.RawMessage(`{"text":"done"}`)
	done := must(s.UpdateTurn(ctx(t), running))

	got := must(s.GetTurn(ctx(t), scope.Cluster, tr.ID))
	if got.Status != assistant.TurnCompleted || got.WorkedMS != 4200 || got.Revision != done.Revision ||
		!got.StartedAt.Equal(started) || !got.FinishedAt.Equal(started.Add(time.Minute)) {
		t.Fatalf("get returned %+v", got)
	}
	if got.Usage != next.Usage {
		t.Fatalf("usage %+v, want %+v", got.Usage, next.Usage)
	}
	jsonEqual(t, got.Checkpoint, json.RawMessage(`{"step":1}`))
	jsonEqual(t, got.Result, json.RawMessage(`{"text":"done"}`))

	_, err = s.UpdateTurn(ctx(t), assistant.Turn{Cluster: scope.Cluster, ID: "missing", Status: assistant.TurnFailed, Revision: 1})
	wantErr(t, err, store.ErrNotFound)
}

func testTurnActorGroups(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	groups := []string{"system:authenticated", "team:eng"}
	tr, created, err := s.CreateTurn(ctx(t), assistant.Turn{
		Cluster:     scope.Cluster,
		SessionID:   sess.ID,
		Actor:       "alice",
		ActorGroups: groups,
		Trigger:     "chat",
	})
	if err != nil || !created {
		t.Fatalf("create turn: created=%v err=%v", created, err)
	}
	if !reflect.DeepEqual(tr.ActorGroups, groups) {
		t.Fatalf("created ActorGroups = %v, want %v", tr.ActorGroups, groups)
	}
	// JSON marshaling must never expose ActorGroups.
	encoded, err := json.Marshal(tr)
	if err != nil {
		t.Fatalf("marshal turn: %v", err)
	}
	if strings.Contains(string(encoded), "actorGroups") || strings.Contains(string(encoded), "team:eng") {
		t.Fatalf("Turn JSON leaked ActorGroups: %s", encoded)
	}
	// Mutating returned slice must not affect store state.
	tr.ActorGroups[0] = "mutated"
	got := must(s.GetTurn(ctx(t), scope.Cluster, tr.ID))
	if !reflect.DeepEqual(got.ActorGroups, groups) {
		t.Fatalf("GetTurn ActorGroups = %v, want %v", got.ActorGroups, groups)
	}
	active := must(s.ActiveTurn(ctx(t), scope.Cluster, sess.ID))
	if !reflect.DeepEqual(active.ActorGroups, groups) {
		t.Fatalf("ActiveTurn ActorGroups = %v, want %v", active.ActorGroups, groups)
	}
	got.Status = assistant.TurnRunning
	updated := must(s.UpdateTurn(ctx(t), got))
	if !reflect.DeepEqual(updated.ActorGroups, groups) {
		t.Fatalf("UpdateTurn ActorGroups = %v, want %v", updated.ActorGroups, groups)
	}
	leased := must(s.AcquireLease(ctx(t), scope.Cluster, tr.ID, "worker-1", time.Minute))
	if !reflect.DeepEqual(leased.ActorGroups, groups) {
		t.Fatalf("AcquireLease ActorGroups = %v, want %v", leased.ActorGroups, groups)
	}
	renewed := must(s.RenewLease(ctx(t), scope.Cluster, tr.ID, "worker-1", time.Minute))
	if !reflect.DeepEqual(renewed.ActorGroups, groups) {
		t.Fatalf("RenewLease ActorGroups = %v, want %v", renewed.ActorGroups, groups)
	}
	snap := must(s.SessionSnapshot(ctx(t), scope, alice, sess.ID, store.ListOptions{}))
	if len(snap.Turns) != 1 || !reflect.DeepEqual(snap.Turns[0].ActorGroups, groups) {
		t.Fatalf("SessionSnapshot Turns.ActorGroups = %+v, want %v", snap.Turns, groups)
	}
	released := must(s.ReleaseLease(ctx(t), scope.Cluster, tr.ID, "worker-1"))
	if !reflect.DeepEqual(released.ActorGroups, groups) {
		t.Fatalf("ReleaseLease ActorGroups = %v, want %v", released.ActorGroups, groups)
	}
	finish(t, s, released)

	// Empty slice normalizes to nil across stores.
	emptyTurn, _, err := s.CreateTurn(ctx(t), assistant.Turn{
		Cluster:     scope.Cluster,
		SessionID:   sess.ID,
		Actor:       "alice",
		ActorGroups: []string{},
		Trigger:     "chat",
	})
	if err != nil {
		t.Fatalf("create empty ActorGroups turn: %v", err)
	}
	if emptyTurn.ActorGroups != nil {
		t.Fatalf("empty ActorGroups = %#v, want nil", emptyTurn.ActorGroups)
	}
}

func testTurnLease(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)

	a := must(s.AcquireLease(ctx(t), scope.Cluster, tr.ID, "worker-a", time.Minute))
	if a.LeaseOwner != "worker-a" || !a.LeaseUntil.After(time.Now().Add(30*time.Second)) || a.Revision != tr.Revision+1 {
		t.Fatalf("acquire returned %+v", a)
	}
	_, err := s.AcquireLease(ctx(t), scope.Cluster, tr.ID, "worker-b", time.Minute)
	wantErr(t, err, store.ErrLeaseHeld)

	renewed := must(s.RenewLease(ctx(t), scope.Cluster, tr.ID, "worker-a", 2*time.Minute))
	if renewed.Revision != a.Revision || !renewed.LeaseUntil.After(a.LeaseUntil) {
		t.Fatalf("renew returned %+v", renewed)
	}
	_, err = s.RenewLease(ctx(t), scope.Cluster, tr.ID, "worker-b", time.Minute)
	wantErr(t, err, store.ErrLeaseLost)

	// An expired lease can be taken over, which fences the old owner.
	short := must(s.AcquireLease(ctx(t), scope.Cluster, tr.ID, "worker-a", time.Millisecond))
	time.Sleep(20 * time.Millisecond)
	b := must(s.AcquireLease(ctx(t), scope.Cluster, tr.ID, "worker-b", time.Minute))
	if b.LeaseOwner != "worker-b" || b.Revision <= short.Revision {
		t.Fatalf("takeover returned %+v", b)
	}
	stale := short
	stale.Status = assistant.TurnRunning
	_, err = s.UpdateTurn(ctx(t), stale)
	wantErr(t, err, store.ErrConflict)
	_, err = s.RenewLease(ctx(t), scope.Cluster, tr.ID, "worker-a", time.Minute)
	wantErr(t, err, store.ErrLeaseLost)

	// Only the owner releases, the revision stays, and another worker may
	// acquire at once.
	_, err = s.ReleaseLease(ctx(t), scope.Cluster, tr.ID, "worker-a")
	wantErr(t, err, store.ErrLeaseLost)
	released := must(s.ReleaseLease(ctx(t), scope.Cluster, tr.ID, "worker-b"))
	if released.LeaseOwner != "" || !released.LeaseUntil.IsZero() || released.Revision != b.Revision {
		t.Fatalf("release returned %+v", released)
	}
	_, err = s.RenewLease(ctx(t), scope.Cluster, tr.ID, "worker-b", time.Minute)
	wantErr(t, err, store.ErrLeaseLost)
	b = must(s.AcquireLease(ctx(t), scope.Cluster, tr.ID, "worker-b", time.Minute))

	// Finishing releases the lease; a finished turn cannot be leased.
	done := finish(t, s, b)
	if done.LeaseOwner != "" || !done.LeaseUntil.IsZero() {
		t.Fatalf("finished turn kept its lease: %+v", done)
	}
	_, err = s.AcquireLease(ctx(t), scope.Cluster, tr.ID, "worker-a", time.Minute)
	wantErr(t, err, store.ErrTurnNotActive)
	_, err = s.RenewLease(ctx(t), scope.Cluster, tr.ID, "worker-b", time.Minute)
	wantErr(t, err, store.ErrLeaseLost)
	_, err = s.AcquireLease(ctx(t), scope.Cluster, "missing", "worker-a", time.Minute)
	wantErr(t, err, store.ErrNotFound)
	_, err = s.ReleaseLease(ctx(t), scope.Cluster, tr.ID, "worker-b")
	wantErr(t, err, store.ErrLeaseLost)
	_, err = s.ReleaseLease(ctx(t), scope.Cluster, "missing", "worker-b")
	wantErr(t, err, store.ErrNotFound)
}

func testTurnExpiredLeases(t *testing.T, s store.Store) {
	scope := newScope()
	unleased := turn(t, s, session(t, s, scope, "alice", assistant.VisibilityPrivate))
	held := turn(t, s, session(t, s, scope, "alice", assistant.VisibilityPrivate))
	expired := turn(t, s, session(t, s, scope, "alice", assistant.VisibilityPrivate))
	finished := finish(t, s, turn(t, s, session(t, s, scope, "alice", assistant.VisibilityPrivate)))

	must(s.AcquireLease(ctx(t), scope.Cluster, held.ID, "w", time.Hour))
	must(s.AcquireLease(ctx(t), scope.Cluster, expired.ID, "w", time.Millisecond))
	time.Sleep(20 * time.Millisecond)

	found := map[string]bool{}
	for _, tr := range must(s.ListExpiredLeases(ctx(t), store.MaxLimit)) {
		if tr.Cluster == scope.Cluster {
			found[tr.ID] = true
		}
	}
	if !found[unleased.ID] || !found[expired.ID] || found[held.ID] || found[finished.ID] || len(found) != 2 {
		t.Fatalf("expired leases %v: want the unleased and the expired turn only", found)
	}
}

func testTurnCancel(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)
	canceled := must(s.RequestCancel(ctx(t), scope.Cluster, tr.ID))
	if !canceled.CancelRequested || canceled.Revision != tr.Revision {
		t.Fatalf("cancel returned %+v", canceled)
	}
	// The flag is durable and survives the engine's own writes.
	canceled.Status = assistant.TurnRunning
	running := must(s.UpdateTurn(ctx(t), canceled))
	if !running.CancelRequested {
		t.Fatalf("update cleared the cancel flag")
	}
	done := finish(t, s, running)
	after := must(s.RequestCancel(ctx(t), scope.Cluster, tr.ID))
	if after.Revision != done.Revision || after.Status != assistant.TurnCompleted {
		t.Fatalf("cancel of a finished turn changed it: %+v", after)
	}
	_, err := s.RequestCancel(ctx(t), scope.Cluster, "missing")
	wantErr(t, err, store.ErrNotFound)
}

func testTurnConcurrentCreate(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, active, ids := 0, 0, map[string]bool{}
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Half retry one request id, half are distinct requests.
			requestID := "same"
			if i%2 == 1 {
				requestID = fmt.Sprintf("distinct-%d", i)
			}
			tr, ok, err := s.CreateTurn(ctx(t), assistant.Turn{Cluster: scope.Cluster, SessionID: sess.ID, Actor: "alice", ClientRequestID: requestID})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, store.ErrTurnActive):
				active++
			case err != nil:
				t.Errorf("create: %v", err)
			default:
				ids[tr.ID] = true
				if ok {
					created++
				}
			}
		}()
	}
	wg.Wait()
	if created != 1 || len(ids) != 1 {
		t.Fatalf("%d creates succeeded over %d turns; exactly one turn may exist", created, len(ids))
	}
}

// Items.

func testItems(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	c := scope.Cluster
	var items []assistant.Item
	for i := range 5 {
		items = append(items, must(s.AppendItem(ctx(t), assistant.Item{
			Cluster: c, SessionID: sess.ID, Type: assistant.ItemUserMessage, Role: "user",
			Content: fmt.Sprintf("m%d", i), Data: json.RawMessage(`{"i":` + fmt.Sprint(i) + `}`),
		})))
	}
	for i, it := range items {
		if it.Seq != int64(i+1) || it.Status != assistant.ItemCompleted || it.ID == "" {
			t.Fatalf("item %d: %+v", i, it)
		}
	}

	// Re-appending an id returns the stored item and allocates nothing.
	again := must(s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, ID: items[1].ID, Type: assistant.ItemNotice, Content: "other"}))
	if again.Seq != 2 || again.Content != "m1" || again.Type != assistant.ItemUserMessage {
		t.Fatalf("idempotent append returned %+v", again)
	}

	agent := must(s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, ID: "answer", Type: assistant.ItemAgentMessage,
		Status: assistant.ItemInProgress, Phase: assistant.PhaseFinal}))
	if agent.Seq != 6 {
		t.Fatalf("seq after idempotent append is %d, want 6", agent.Seq)
	}
	agent.Status, agent.Content, agent.Data = assistant.ItemCompleted, "the answer", json.RawMessage(`{"sources":[]}`)
	updated := must(s.UpdateItem(ctx(t), agent))
	if updated.Status != assistant.ItemCompleted || updated.Content != "the answer" || updated.Seq != 6 || updated.Phase != assistant.PhaseFinal {
		t.Fatalf("update returned %+v", updated)
	}
	// A streamed message learns its phase when it completes; an update
	// without one leaves it.
	other := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	streamed := must(s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: other.ID, ID: "streamed", Type: assistant.ItemAgentMessage, Status: assistant.ItemInProgress}))
	streamed.Status, streamed.Phase = assistant.ItemCompleted, assistant.PhaseCommentary
	if got := must(s.UpdateItem(ctx(t), streamed)); got.Phase != assistant.PhaseCommentary {
		t.Fatalf("update did not set the phase: %+v", got)
	}
	streamed.Phase = ""
	if got := must(s.UpdateItem(ctx(t), streamed)); got.Phase != assistant.PhaseCommentary {
		t.Fatalf("update without a phase cleared it: %+v", got)
	}
	streamed.Phase = "draft"
	_, err := s.UpdateItem(ctx(t), streamed)
	wantErr(t, err, store.ErrInvalid)
	_, err = s.UpdateItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, ID: "missing", Status: assistant.ItemCompleted})
	wantErr(t, err, store.ErrNotFound)

	seqs := func(items []assistant.Item) []int64 {
		var out []int64
		for _, it := range items {
			out = append(out, it.Seq)
		}
		return out
	}
	if got := seqs(must(s.ListItems(ctx(t), c, sess.ID, store.ListOptions{After: 2, Limit: 2}))); fmt.Sprint(got) != "[3 4]" {
		t.Fatalf("after 2 limit 2: %v", got)
	}
	if got := seqs(must(s.ListItems(ctx(t), c, sess.ID, store.ListOptions{Before: 6, Limit: 2}))); fmt.Sprint(got) != "[4 5]" {
		t.Fatalf("before 6 limit 2: %v", got)
	}
	if got := seqs(must(s.ListItems(ctx(t), c, sess.ID, store.ListOptions{Before: 2, Limit: 5}))); fmt.Sprint(got) != "[1]" {
		t.Fatalf("before 2: %v", got)
	}
	listed := must(s.ListItems(ctx(t), c, sess.ID, store.ListOptions{}))
	if len(listed) != 6 {
		t.Fatalf("listed %d items", len(listed))
	}
	jsonEqual(t, listed[0].Data, json.RawMessage(`{"i":0}`))

	gotItem := must(s.GetItem(ctx(t), c, sess.ID, listed[0].ID))
	if gotItem.ID != listed[0].ID || gotItem.Seq != listed[0].Seq || gotItem.Content != listed[0].Content {
		t.Fatalf("GetItem = %+v, want %+v", gotItem, listed[0])
	}
	jsonEqual(t, gotItem.Data, listed[0].Data)
	_, err = s.GetItem(ctx(t), c, sess.ID, "missing")
	wantErr(t, err, store.ErrNotFound)
	_, err = s.GetItem(ctx(t), c, "other-session", listed[0].ID)
	wantErr(t, err, store.ErrNotFound)
	_, err = s.GetItem(ctx(t), c, sess.ID, "")
	wantErr(t, err, store.ErrInvalid)

	got := must(s.GetSession(ctx(t), scope, system, sess.ID))
	if got.ItemSeq != 6 {
		t.Fatalf("session item seq %d, want 6", got.ItemSeq)
	}

	_, err = s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: "missing", Type: assistant.ItemNotice})
	wantErr(t, err, store.ErrNotFound)
}

func testItemsTranscript(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	c := scope.Cluster
	add := func(it assistant.Item) assistant.Item {
		it.Cluster, it.SessionID = c, sess.ID
		return must(s.AppendItem(ctx(t), it))
	}
	contents := func() []string {
		var out []string
		for _, it := range must(s.Transcript(ctx(t), c, sess.ID)) {
			out = append(out, it.Content)
		}
		return out
	}

	for i := 1; i <= 4; i++ {
		add(assistant.Item{Type: assistant.ItemUserMessage, Content: fmt.Sprint(i)})
	}
	if got := fmt.Sprint(contents()); got != "[1 2 3 4]" {
		t.Fatalf("uncompacted transcript %s", got)
	}

	// A compaction summarizing through 3, written after 5 arrived: 4 and 5
	// stay, the summary comes first.
	add(assistant.Item{Type: assistant.ItemUserMessage, Content: "5"})
	add(assistant.Item{Type: assistant.ItemCompaction, Content: "S1", Through: 3})
	add(assistant.Item{Type: assistant.ItemAgentMessage, Content: "7"})
	if got := fmt.Sprint(contents()); got != "[S1 4 5 7]" {
		t.Fatalf("compacted transcript %s", got)
	}

	add(assistant.Item{Type: assistant.ItemCompaction, Content: "S2", Through: 7})
	add(assistant.Item{Type: assistant.ItemUserMessage, Content: "9"})
	if got := fmt.Sprint(contents()); got != "[S2 9]" {
		t.Fatalf("recompacted transcript %s", got)
	}

	// The full history is still there for the UI.
	if n := len(must(s.ListItems(ctx(t), c, sess.ID, store.ListOptions{}))); n != 9 {
		t.Fatalf("history has %d items, want 9", n)
	}

	_, err := s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, Type: assistant.ItemCompaction, Through: 99})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, Type: assistant.ItemCompaction})
	wantErr(t, err, store.ErrInvalid)
}

func testSessionSnapshot(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	c := scope.Cluster

	// Completed turn with usage and workedMS.
	tr1 := turn(t, s, sess)
	tr1.Status = assistant.TurnCompleted
	tr1.WorkedMS = 1234
	tr1.Usage = assistant.Usage{InputTokens: 100, OutputTokens: 50, USDMicros: 200}
	tr1 = must(s.UpdateTurn(ctx(t), tr1))
	must(s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, TurnID: tr1.ID, ID: "u1", Type: assistant.ItemUserMessage, Role: "user", Status: assistant.ItemCompleted, Content: "hello"}))
	must(s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, TurnID: tr1.ID, ID: "a1", Type: assistant.ItemAgentMessage, Role: "assistant", Phase: assistant.PhaseFinal, Status: assistant.ItemCompleted, Content: "hi there"}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr1.ID, Type: assistant.EventTurnCompleted}))

	// Active turn with in_progress streaming item + unpruned deltas, pending request, and extension events.
	tr2 := turn(t, s, sess)
	tr2.Status = assistant.TurnRunning
	tr2 = must(s.UpdateTurn(ctx(t), tr2))
	must(s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, ID: "u2", Type: assistant.ItemUserMessage, Role: "user", Status: assistant.ItemCompleted, Content: "work"}))
	must(s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, ID: "a2", Type: assistant.ItemAgentMessage, Role: "assistant", Status: assistant.ItemInProgress, Content: "hel"}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, ItemID: "a2", Type: assistant.EventItemDelta, Data: json.RawMessage(`{"delta":"lo "}`)}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, ItemID: "a2", Type: assistant.EventItemDelta, Data: json.RawMessage(`{"delta":"world"}`)}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, Type: "x.apps.plan", Data: json.RawMessage(`{"steps":[{"label":"s1"}]}`)}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, Type: "x.apps.plan", Data: json.RawMessage(`{"steps":[{"label":"s2"}]}`)}))
	must(s.CreateRequest(ctx(t), assistant.Request{
		Scope: scope, ID: "req-1", SessionID: sess.ID, TurnID: tr2.ID, Kind: assistant.RequestApproval, Prompt: "approve?", State: assistant.RequestPending,
	}))

	// Private session isolation.
	if _, err := s.SessionSnapshot(ctx(t), scope, bob, sess.ID, store.ListOptions{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bob snapshot err = %v, want ErrNotFound", err)
	}

	// ListSessions / GetSession / UpdateSession expose active turn while active.
	listed := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{}))
	if len(listed.Sessions) != 1 || listed.Sessions[0].ActiveTurnID != tr2.ID || listed.Sessions[0].ActiveTurnStatus != assistant.TurnRunning {
		t.Fatalf("listed session active turn = %+v", listed.Sessions)
	}
	renamed := "Updated title"
	updated := must(s.UpdateSession(ctx(t), scope, sess.ID, store.SessionUpdate{Title: &renamed}))
	if updated.ActiveTurnID != tr2.ID || updated.ActiveTurnStatus != assistant.TurnRunning {
		t.Fatalf("updated session active turn = %+v, want %s/%s", updated, tr2.ID, assistant.TurnRunning)
	}

	snap := must(s.SessionSnapshot(ctx(t), scope, alice, sess.ID, store.ListOptions{Limit: 100}))
	if snap.EventSeq != 5 || snap.Session.ActiveTurnID != tr2.ID || snap.Session.ActiveTurnStatus != assistant.TurnRunning {
		t.Fatalf("unexpected snapshot session/seq: seq=%d sess=%+v", snap.EventSeq, snap.Session)
	}
	if len(snap.Items) != 4 || snap.Items[3].ID != "a2" || snap.Items[3].Content != "hello world" {
		t.Fatalf("unexpected snapshot items (delta fold): %+v", snap.Items)
	}
	if len(snap.Turns) != 2 || snap.Turns[0].ID != tr1.ID || snap.Turns[0].WorkedMS != 1234 || snap.Turns[1].ID != tr2.ID {
		t.Fatalf("unexpected snapshot turns: %+v", snap.Turns)
	}
	if len(snap.Requests) != 1 || snap.Requests[0].ID != "req-1" {
		t.Fatalf("unexpected snapshot requests: %+v", snap.Requests)
	}
	if len(snap.Events) != 1 || snap.Events[0].Type != "x.apps.plan" || !bytes.Contains(snap.Events[0].Data, []byte("s2")) {
		t.Fatalf("unexpected snapshot extension events: %+v", snap.Events)
	}

	// When both After and Before are zero, SessionSnapshot returns the newest Limit items
	// in ascending sequence order (with deltas folded onto in_progress items).
	must(s.AppendItem(ctx(t), assistant.Item{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, ID: "u3", Type: assistant.ItemNotice, Role: "assistant", Status: assistant.ItemCompleted, Content: "note"}))
	tailSnap := must(s.SessionSnapshot(ctx(t), scope, alice, sess.ID, store.ListOptions{Limit: 3}))
	if len(tailSnap.Items) != 3 || tailSnap.Items[0].ID != "u2" || tailSnap.Items[1].ID != "a2" || tailSnap.Items[1].Content != "hello world" || tailSnap.Items[2].ID != "u3" {
		t.Fatalf("newest-N snapshot items = %+v, want [u2, a2(folded), u3]", tailSnap.Items)
	}
	// Explicit Before/After still paginate in sequence order.
	beforeSnap := must(s.SessionSnapshot(ctx(t), scope, alice, sess.ID, store.ListOptions{Before: 4, Limit: 2}))
	if len(beforeSnap.Items) != 2 || beforeSnap.Items[0].ID != "a1" || beforeSnap.Items[1].ID != "u2" {
		t.Fatalf("before snapshot items = %+v, want [a1, u2]", beforeSnap.Items)
	}
	afterSnap := must(s.SessionSnapshot(ctx(t), scope, alice, sess.ID, store.ListOptions{After: 1, Limit: 2}))
	if len(afterSnap.Items) != 2 || afterSnap.Items[0].ID != "a1" || afterSnap.Items[1].ID != "u2" {
		t.Fatalf("after snapshot items = %+v, want [a1, u2]", afterSnap.Items)
	}

	// Events appended after snapshot EventSeq are returned cleanly by ListEvents.
	afterEv := must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, Type: assistant.EventUsage}))
	tail := must(s.ListEvents(ctx(t), c, sess.ID, snap.EventSeq, 0))
	if len(tail) != 1 || tail[0].Seq != afterEv.Seq {
		t.Fatalf("tail after snapshot = %+v", tail)
	}

	// Active-turn focus, session-level ACP metadata, and RunningSince persist in SessionSnapshot,
	// while settled-turn x.agents.focus is intentionally omitted.
	now := time.Now().UTC().Truncate(time.Millisecond)
	tr2.RunningSince = now
	tr2 = must(s.UpdateTurn(ctx(t), tr2))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr1.ID, Type: "x.agents.focus", Data: json.RawMessage(`{"focus":"Old settled focus"}`)}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr2.ID, Type: "x.agents.focus", Data: json.RawMessage(`{"focus":"Active focus"}`)}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr1.ID, Type: "x.agents.available_commands", Data: json.RawMessage(`{"commands":[{"name":"compact"}]}`)}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr1.ID, Type: "x.agents.context_usage", Data: json.RawMessage(`{"used":600,"size":10000}`)}))
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, TurnID: tr1.ID, Type: "x.agents.context_usage", Data: json.RawMessage(`{"used":1200,"size":10000}`)}))
	metaSnap := must(s.SessionSnapshot(ctx(t), scope, alice, sess.ID, store.ListOptions{Limit: 100}))
	if !metaSnap.Turns[1].RunningSince.Equal(now) {
		t.Fatalf("RunningSince = %v, want %v", metaSnap.Turns[1].RunningSince, now)
	}
	seenMeta := map[assistant.EventType][]byte{}
	for _, ev := range metaSnap.Events {
		if ev.Type == "x.agents.focus" && ev.TurnID == tr1.ID {
			t.Fatalf("settled-turn x.agents.focus should not be returned in SessionSnapshot: %+v", ev)
		}
		seenMeta[ev.Type] = ev.Data
	}
	if !bytes.Contains(seenMeta["x.agents.focus"], []byte("Active focus")) {
		t.Fatalf("missing active-turn x.agents.focus in snapshot events: %+v", metaSnap.Events)
	}
	if !bytes.Contains(seenMeta["x.agents.available_commands"], []byte("compact")) {
		t.Fatalf("missing x.agents.available_commands in snapshot events: %+v", metaSnap.Events)
	}
	if !bytes.Contains(seenMeta["x.agents.context_usage"], []byte("1200")) {
		t.Fatalf("missing x.agents.context_usage in snapshot events: %+v", metaSnap.Events)
	}
	allEvs := must(s.ListEvents(ctx(t), c, sess.ID, 0, store.MaxLimit))
	var usageRows int
	for _, ev := range allEvs {
		if ev.Type == "x.agents.context_usage" {
			usageRows++
			if !bytes.Contains(ev.Data, []byte("1200")) {
				t.Fatalf("stale x.agents.context_usage row was not pruned: %+v", ev)
			}
		}
	}
	if usageRows != 1 {
		t.Fatalf("got %d x.agents.context_usage rows, want 1 (older rows pruned)", usageRows)
	}

	// ActiveRequestKind is empty while running, then surfaces the pending request kind while waiting.
	if listed.Sessions[0].ActiveRequestKind != "" || snap.Session.ActiveRequestKind != "" {
		t.Fatalf("running session unexpectedly reported ActiveRequestKind: listed=%+v snap=%+v", listed.Sessions[0], snap.Session)
	}
	tr2.Status = assistant.TurnWaiting
	tr2 = must(s.UpdateTurn(ctx(t), tr2))
	if got := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{})).Sessions[0]; got.ActiveTurnStatus != assistant.TurnWaiting || got.ActiveRequestKind != assistant.RequestApproval {
		t.Fatalf("listed waiting approval session = %+v", got)
	}
	if got := must(s.GetSession(ctx(t), scope, alice, sess.ID)); got.ActiveTurnStatus != assistant.TurnWaiting || got.ActiveRequestKind != assistant.RequestApproval {
		t.Fatalf("get waiting approval session = %+v", got)
	}
	if got := must(s.SessionSnapshot(ctx(t), scope, alice, sess.ID, store.ListOptions{Limit: 100})).Session; got.ActiveTurnStatus != assistant.TurnWaiting || got.ActiveRequestKind != assistant.RequestApproval {
		t.Fatalf("snapshot waiting approval session = %+v", got)
	}

	must(s.ResolveRequest(ctx(t), scope, "req-1", store.Resolution{
		State: assistant.RequestResolved, Response: json.RawMessage(`{"approved":true}`), ResolvedBy: "alice",
	}))
	must(s.CreateRequest(ctx(t), assistant.Request{
		Scope: scope, ID: "req-2", SessionID: sess.ID, TurnID: tr2.ID, Kind: assistant.RequestInput, Prompt: "which branch?", State: assistant.RequestPending,
	}))
	if got := must(s.ListSessions(ctx(t), scope, alice, store.ListSessionsOptions{})).Sessions[0]; got.ActiveTurnStatus != assistant.TurnWaiting || got.ActiveRequestKind != assistant.RequestInput {
		t.Fatalf("listed waiting question session = %+v", got)
	}
	if got := must(s.GetSession(ctx(t), scope, alice, sess.ID)); got.ActiveTurnStatus != assistant.TurnWaiting || got.ActiveRequestKind != assistant.RequestInput {
		t.Fatalf("get waiting question session = %+v", got)
	}
	if got := must(s.SessionSnapshot(ctx(t), scope, alice, sess.ID, store.ListOptions{Limit: 100})).Session; got.ActiveTurnStatus != assistant.TurnWaiting || got.ActiveRequestKind != assistant.RequestInput {
		t.Fatalf("snapshot waiting question session = %+v", got)
	}

	must(s.ResolveRequest(ctx(t), scope, "req-2", store.Resolution{
		State: assistant.RequestResolved, Response: json.RawMessage(`{"answer":"main"}`), ResolvedBy: "alice",
	}))
	if got := must(s.GetSession(ctx(t), scope, alice, sess.ID)); got.ActiveRequestKind != "" {
		t.Fatalf("resolved request session still reports ActiveRequestKind: %+v", got)
	}

	// Completing the active turn clears ActiveTurnID/ActiveTurnStatus/ActiveRequestKind on GetSession & ListSessions.
	finish(t, s, tr2)
	gotSess := must(s.GetSession(ctx(t), scope, alice, sess.ID))
	if gotSess.ActiveTurnID != "" || gotSess.ActiveTurnStatus != "" || gotSess.ActiveRequestKind != "" {
		t.Fatalf("completed session still reports active turn: %+v", gotSess)
	}
}

// Events.

func testEvents(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	c := scope.Cluster
	types := []assistant.EventType{assistant.EventSessionCreated, assistant.EventTurnStarted, "x.agents.channel_reply", assistant.EventUsage}
	for i, typ := range types {
		e := must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, Type: typ, TurnID: "t1", Data: json.RawMessage(`{"n":` + fmt.Sprint(i) + `}`)}))
		if e.Seq != int64(i+1) || e.CreatedAt.IsZero() {
			t.Fatalf("event %d: %+v", i, e)
		}
	}
	events := must(s.ListEvents(ctx(t), c, sess.ID, 1, 2))
	if len(events) != 2 || events[0].Seq != 2 || events[1].Type != "x.agents.channel_reply" || events[0].TurnID != "t1" {
		t.Fatalf("list after 1: %+v", events)
	}
	jsonEqual(t, events[1].Data, json.RawMessage(`{"n":2}`))
	if got := must(s.GetSession(ctx(t), scope, system, sess.ID)); got.EventSeq != 4 {
		t.Fatalf("session event seq %d", got.EventSeq)
	}
	_, err := s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: "missing", Type: assistant.EventUsage})
	wantErr(t, err, store.ErrNotFound)
	for _, bad := range []assistant.EventType{"turn.exploded", "x.agents", "x..name", ""} {
		_, err = s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, Type: bad})
		wantErr(t, err, store.ErrInvalid)
	}
}

func testEventsDeltaPruning(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	c := scope.Cluster
	add := func(typ assistant.EventType, item string) {
		must(s.AppendEvent(ctx(t), assistant.Event{Cluster: c, SessionID: sess.ID, Type: typ, ItemID: item}))
	}
	add(assistant.EventItemStarted, "a") // 1
	add(assistant.EventItemDelta, "a")   // 2
	add(assistant.EventItemUpdated, "a") // 3
	add(assistant.EventItemStarted, "b") // 4
	add(assistant.EventItemDelta, "b")   // 5
	add(assistant.EventItemUpdated, "b") // 6 (superseded by 7)
	add(assistant.EventItemUpdated, "b") // 7
	add(assistant.EventItemDelta, "a")   // 8
	add(assistant.EventItemCompleted, "a")
	var got []string
	for _, e := range must(s.ListEvents(ctx(t), c, sess.ID, 0, 0)) {
		got = append(got, fmt.Sprintf("%d:%s:%s", e.Seq, e.Type, e.ItemID))
	}
	want := "[1:item.started:a 4:item.started:b 5:item.delta:b 7:item.updated:b 9:item.completed:a]"
	if fmt.Sprint(got) != want {
		t.Fatalf("after pruning %v, want %s", got, want)
	}
	// Sequences keep increasing past the gaps.
	add(assistant.EventItemCompleted, "b")
	events := must(s.ListEvents(ctx(t), c, sess.ID, 7, 0))
	if len(events) != 2 || events[1].Seq != 10 {
		t.Fatalf("after second completion %+v", events)
	}
}

func testEventsConcurrentAppend(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	const n = 40
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.AppendEvent(ctx(t), assistant.Event{Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.EventUsage}); err != nil {
				t.Errorf("append: %v", err)
			}
			if _, err := s.AppendItem(ctx(t), assistant.Item{Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.ItemNotice}); err != nil {
				t.Errorf("append item: %v", err)
			}
		}()
	}
	wg.Wait()
	events := must(s.ListEvents(ctx(t), scope.Cluster, sess.ID, 0, 0))
	items := must(s.ListItems(ctx(t), scope.Cluster, sess.ID, store.ListOptions{}))
	if len(events) != n || len(items) != n {
		t.Fatalf("%d events and %d items, want %d each", len(events), len(items), n)
	}
	for i := range n {
		if events[i].Seq != int64(i+1) || items[i].Seq != int64(i+1) {
			t.Fatalf("sequence gap at %d: event %d item %d", i, events[i].Seq, items[i].Seq)
		}
	}
}

func testEventsWatch(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	other := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	wake, cancel, err := s.Watch(ctx(t), scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	wake2, cancel2, err := s.Watch(ctx(t), scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Drain anything a store may deliver on subscribe.
	drain := func(ch <-chan struct{}) {
		for {
			select {
			case <-ch:
			default:
				return
			}
		}
	}
	drain(wake)
	drain(wake2)

	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.EventTurnStarted}))
	for _, ch := range []<-chan struct{}{wake, wake2} {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("watcher was not woken")
		}
	}

	// Several appends coalesce into at least one wake and never block.
	cancel2()
	cancel2()
	for range 5 {
		must(s.AppendEvent(ctx(t), assistant.Event{Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.EventUsage}))
	}
	select {
	case <-wake:
	case <-time.After(10 * time.Second):
		t.Fatalf("watcher was not woken after several appends")
	}

	// An append elsewhere is no reason to wake this watcher, but a store may
	// wake spuriously, so only the positive case is asserted. The reader's
	// contract is to re-read from its cursor.
	must(s.AppendEvent(ctx(t), assistant.Event{Cluster: scope.Cluster, SessionID: other.ID, Type: assistant.EventUsage}))
	events := must(s.ListEvents(ctx(t), scope.Cluster, sess.ID, 1, 0))
	if len(events) != 5 {
		t.Fatalf("watched session has %d events after its cursor, want 5", len(events))
	}
}

func testEphemeralEvents(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	other := session(t, s, scope, "alice", assistant.VisibilityPrivate)

	sub1, cancel1, err := s.WatchEphemeral(ctx(t), scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel1()
	sub2, cancel2, err := s.WatchEphemeral(ctx(t), scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherSub, cancelOther, err := s.WatchEphemeral(ctx(t), scope.Cluster, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelOther()

	if err := s.PublishEphemeral(ctx(t), assistant.Event{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    "t1",
		ItemID:    "r1",
		Type:      assistant.EventItemDelta,
		Data:      json.RawMessage(`{"delta":"thinking live"}`),
	}); err != nil {
		t.Fatal(err)
	}

	for _, ch := range []<-chan assistant.Event{sub1, sub2} {
		select {
		case got := <-ch:
			if got.Seq != 0 || got.Type != assistant.EventItemDelta || got.ItemID != "r1" || string(got.Data) != `{"delta":"thinking live"}` {
				t.Fatalf("unexpected ephemeral event: %+v", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("ephemeral subscriber did not receive event")
		}
	}

	// Cancel is idempotent and stops further delivery to sub2.
	cancel2()
	cancel2()
	if err := s.PublishEphemeral(ctx(t), assistant.Event{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    "t1",
		ItemID:    "r1",
		Type:      assistant.EventItemDelta,
		Data:      json.RawMessage(`{"delta":"second"}`),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-sub1:
		if string(got.Data) != `{"delta":"second"}` {
			t.Fatalf("sub1 second event = %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sub1 did not receive second ephemeral event")
	}
	select {
	case got := <-sub2:
		t.Fatalf("canceled sub2 unexpectedly received %+v", got)
	case <-time.After(50 * time.Millisecond):
	}
	select {
	case got := <-otherSub:
		t.Fatalf("other session unexpectedly received %+v", got)
	case <-time.After(50 * time.Millisecond):
	}

	// Ephemeral events never persist or advance durable sequence counters.
	if items := must(s.ListItems(ctx(t), scope.Cluster, sess.ID, store.ListOptions{Limit: 10})); len(items) != 0 {
		t.Fatalf("ListItems = %+v, want empty", items)
	}
	if events := must(s.ListEvents(ctx(t), scope.Cluster, sess.ID, 0, 10)); len(events) != 0 {
		t.Fatalf("ListEvents = %+v, want empty", events)
	}
	gotSess := must(s.GetSession(ctx(t), scope, assistant.Viewer{System: true}, sess.ID))
	if gotSess.EventSeq != 0 || gotSess.ItemSeq != 0 {
		t.Fatalf("session seqs advanced by ephemeral event: eventSeq=%d itemSeq=%d", gotSess.EventSeq, gotSess.ItemSeq)
	}
}

// Tool calls.

func testToolCallLedger(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)
	call := assistant.ToolCall{Cluster: scope.Cluster, TurnID: tr.ID, CallID: "call-1", Tool: "deploy", Effect: assistant.ToolWrite,
		Args: json.RawMessage(`{"b": 2, "a": {"y": 1, "x": [1, 2]}}`)}
	begun, dispatch, err := s.BeginToolCall(ctx(t), call)
	if err != nil || !dispatch {
		t.Fatalf("begin: dispatch=%v err=%v", dispatch, err)
	}
	if begun.State != assistant.ToolCallStarted || begun.Attempts != 1 || begun.ArgsDigest == "" {
		t.Fatalf("begin returned %+v", begun)
	}
	jsonEqual(t, begun.Args, call.Args)

	result := "  deployed\n{not json} "
	settled := begun
	settled.State, settled.Result, settled.DurationMS = assistant.ToolCallSucceeded, result, 42
	done := must(s.FinishToolCall(ctx(t), settled))
	if done.State != assistant.ToolCallSucceeded || done.Result != result || done.DurationMS != 42 || done.SettledAt.IsZero() {
		t.Fatalf("finish returned %+v", done)
	}

	// The first settlement wins.
	late := begun
	late.State, late.Error = assistant.ToolCallFailed, "late"
	again := must(s.FinishToolCall(ctx(t), late))
	if again.State != assistant.ToolCallSucceeded || again.Result != result {
		t.Fatalf("second finish changed the call: %+v", again)
	}

	// A resumed turn replays: same call, arguments in another order.
	reordered := call
	reordered.Args = json.RawMessage(`{"a":{"x":[1,2],"y":1},"b":2}`)
	replay, dispatch, err := s.BeginToolCall(ctx(t), reordered)
	if err != nil || dispatch || replay.Result != result || replay.Attempts != 1 {
		t.Fatalf("replay: dispatch=%v err=%v call=%+v", dispatch, err, replay)
	}

	changed := call
	changed.Args = json.RawMessage(`{"b": 3}`)
	_, _, err = s.BeginToolCall(ctx(t), changed)
	wantErr(t, err, store.ErrToolCallConflict)
	renamed := call
	renamed.Tool = "delete"
	_, _, err = s.BeginToolCall(ctx(t), renamed)
	wantErr(t, err, store.ErrToolCallConflict)

	wrongDigest := settled
	wrongDigest.ArgsDigest = "sha256:0"
	_, err = s.FinishToolCall(ctx(t), wrongDigest)
	wantErr(t, err, store.ErrToolCallConflict)

	got := must(s.GetToolCall(ctx(t), scope.Cluster, tr.ID, "call-1"))
	if got.Result != result || got.Tool != "deploy" {
		t.Fatalf("get returned %+v", got)
	}
	_, err = s.GetToolCall(ctx(t), scope.Cluster, tr.ID, "missing")
	wantErr(t, err, store.ErrNotFound)
	_, _, err = s.BeginToolCall(ctx(t), assistant.ToolCall{Cluster: scope.Cluster, TurnID: "missing", CallID: "c", Tool: "x", Effect: assistant.ToolRead})
	wantErr(t, err, store.ErrNotFound)
	_, err = s.FinishToolCall(ctx(t), assistant.ToolCall{Cluster: scope.Cluster, TurnID: tr.ID, CallID: "missing", ArgsDigest: "d", State: assistant.ToolCallFailed})
	wantErr(t, err, store.ErrNotFound)
}

func testToolCallInterrupted(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)

	// A write that started and never settled may have happened: never again.
	write := assistant.ToolCall{Cluster: scope.Cluster, TurnID: tr.ID, CallID: "w", Tool: "send_email", Effect: assistant.ToolWrite}
	if _, _, err := s.BeginToolCall(ctx(t), write); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.BeginToolCall(ctx(t), write)
	wantErr(t, err, store.ErrToolCallIncomplete)

	// A read is retried, counting attempts.
	read := assistant.ToolCall{Cluster: scope.Cluster, TurnID: tr.ID, CallID: "r", Tool: "get_file", Effect: assistant.ToolRead, Args: json.RawMessage(`{"path":"/a"}`)}
	if _, _, err := s.BeginToolCall(ctx(t), read); err != nil {
		t.Fatal(err)
	}
	retried, dispatch, err := s.BeginToolCall(ctx(t), read)
	if err != nil || !dispatch || retried.Attempts != 2 {
		t.Fatalf("read retry: dispatch=%v err=%v call=%+v", dispatch, err, retried)
	}
	retried.State, retried.Error = assistant.ToolCallFailed, "no such file"
	failed := must(s.FinishToolCall(ctx(t), retried))
	replay, dispatch, err := s.BeginToolCall(ctx(t), read)
	if err != nil || dispatch || replay.State != assistant.ToolCallFailed || replay.Error != "no such file" || replay.Attempts != failed.Attempts {
		t.Fatalf("failed read replay: dispatch=%v err=%v call=%+v", dispatch, err, replay)
	}

	// The same call id in another turn is another call.
	finish(t, s, tr)
	next := turn(t, s, sess)
	write.TurnID = next.ID
	if _, dispatch, err := s.BeginToolCall(ctx(t), write); err != nil || !dispatch {
		t.Fatalf("call id in a new turn: dispatch=%v err=%v", dispatch, err)
	}
}

// Requests.

func testRequests(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)
	approval := must(s.CreateRequest(ctx(t), assistant.Request{Scope: scope, SessionID: sess.ID, TurnID: tr.ID,
		Kind: assistant.RequestApproval, CallID: "call-1", Prompt: "Deploy?", Payload: json.RawMessage(`{"tool":"deploy"}`)}))
	question := must(s.CreateRequest(ctx(t), assistant.Request{Scope: scope, SessionID: sess.ID, TurnID: tr.ID,
		Kind: assistant.RequestInput, Prompt: "Which region?"}))
	if approval.State != assistant.RequestPending || approval.ID == "" || approval.CreatedAt.IsZero() {
		t.Fatalf("create returned %+v", approval)
	}

	resolved := must(s.ResolveRequest(ctx(t), scope, approval.ID, store.Resolution{
		State: assistant.RequestResolved, Response: json.RawMessage(`{"approved":true}`), ResolvedBy: "alice"}))
	if resolved.State != assistant.RequestResolved || resolved.ResolvedBy != "alice" || resolved.ResolvedAt.IsZero() {
		t.Fatalf("resolve returned %+v", resolved)
	}
	jsonEqual(t, resolved.Response, json.RawMessage(`{"approved":true}`))
	_, err := s.ResolveRequest(ctx(t), scope, approval.ID, store.Resolution{State: assistant.RequestCanceled})
	wantErr(t, err, store.ErrAlreadyResolved)

	pending := must(s.ListRequests(ctx(t), scope, store.RequestFilter{State: assistant.RequestPending}))
	if len(pending) != 1 || pending[0].ID != question.ID {
		t.Fatalf("pending requests %+v", pending)
	}
	all := must(s.ListRequests(ctx(t), scope, store.RequestFilter{SessionID: sess.ID}))
	if len(all) != 2 || all[0].ID != approval.ID {
		t.Fatalf("session requests %+v", all)
	}

	recreated := scope
	recreated.OwnerUID = uuid.NewString()
	_, err = s.GetRequest(ctx(t), recreated, question.ID)
	wantErr(t, err, store.ErrNotFound)
	_, err = s.ResolveRequest(ctx(t), recreated, question.ID, store.Resolution{State: assistant.RequestCanceled})
	wantErr(t, err, store.ErrNotFound)
	if n := len(must(s.ListRequests(ctx(t), recreated, store.RequestFilter{}))); n != 0 {
		t.Fatalf("recreated owner lists %d requests", n)
	}
	_, err = s.CreateRequest(ctx(t), assistant.Request{Scope: recreated, SessionID: sess.ID, TurnID: tr.ID, Kind: assistant.RequestInput})
	wantErr(t, err, store.ErrNotFound)
	_, err = s.ResolveRequest(ctx(t), scope, question.ID, store.Resolution{State: assistant.RequestPending})
	wantErr(t, err, store.ErrInvalid)
}

func testRequestsConcurrentResolve(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)
	req := must(s.CreateRequest(ctx(t), assistant.Request{Scope: scope, SessionID: sess.ID, TurnID: tr.ID, Kind: assistant.RequestApproval}))
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.ResolveRequest(ctx(t), scope, req.ID, store.Resolution{State: assistant.RequestResolved, ResolvedBy: fmt.Sprint(i)})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case !errors.Is(err, store.ErrAlreadyResolved):
				t.Errorf("resolve: %v", err)
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d resolutions succeeded, want exactly 1", won)
	}
}

// Attachments.

func testAttachments(t *testing.T, s store.Store) {
	scope := newScope()
	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	other := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	tr := turn(t, s, sess)
	draft := func(expires time.Time) assistant.Attachment {
		return must(s.PutAttachment(ctx(t), assistant.Attachment{Scope: scope, CreatedBy: "alice", MediaType: "image/png",
			Size: 1024, SHA256: "deadbeef", BlobRef: "blobs/" + uuid.NewString(), ExpiresAt: expires}))
	}

	expiry := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	att := draft(expiry)
	got := must(s.GetAttachment(ctx(t), scope, att.ID))
	if got.Size != 1024 || got.MediaType != "image/png" || got.BlobRef != att.BlobRef || !got.ExpiresAt.Equal(expiry) || got.SessionID != "" {
		t.Fatalf("get returned %+v", got)
	}
	_, err := s.PutAttachment(ctx(t), att)
	wantErr(t, err, store.ErrExists)

	bound := must(s.BindAttachment(ctx(t), scope, att.ID, sess.ID, tr.ID))
	if bound.SessionID != sess.ID || bound.TurnID != tr.ID || !bound.ExpiresAt.IsZero() {
		t.Fatalf("bind returned %+v", bound)
	}
	must(s.BindAttachment(ctx(t), scope, att.ID, sess.ID, tr.ID))
	_, err = s.BindAttachment(ctx(t), scope, att.ID, other.ID, "")
	wantErr(t, err, store.ErrConflict)
	_, err = s.BindAttachment(ctx(t), scope, draft(expiry).ID, "missing", "")
	wantErr(t, err, store.ErrNotFound)

	recreated := scope
	recreated.OwnerUID = uuid.NewString()
	_, err = s.GetAttachment(ctx(t), recreated, att.ID)
	wantErr(t, err, store.ErrNotFound)

	lapsed := draft(time.Now().Add(-time.Minute))
	if !sweepFinds(t, s, lapsed.ID) {
		t.Fatalf("lapsed draft was not collected")
	}
	// A bound attachment of a live session is kept.
	must(s.GetAttachment(ctx(t), scope, att.ID))

	// Listing: by uploader, by session, drafts.
	named := must(s.PutAttachment(ctx(t), assistant.Attachment{Scope: scope, CreatedBy: "bob", Filename: "notes.md", MediaType: "text/markdown",
		Size: 3, SHA256: "abc", BlobRef: "blobs/" + uuid.NewString(), ExpiresAt: expiry}))
	if got := must(s.GetAttachment(ctx(t), scope, named.ID)); got.Filename != "notes.md" {
		t.Fatalf("filename not kept: %+v", got)
	}
	ids := func(list []assistant.Attachment) map[string]bool {
		out := map[string]bool{}
		for _, a := range list {
			out[a.ID] = true
		}
		return out
	}
	if got := ids(must(s.ListAttachments(ctx(t), scope, store.AttachmentFilter{CreatedBy: "bob"}))); len(got) != 1 || !got[named.ID] {
		t.Fatalf("bob's attachments = %v", got)
	}
	if got := ids(must(s.ListAttachments(ctx(t), scope, store.AttachmentFilter{SessionID: sess.ID}))); len(got) != 1 || !got[att.ID] {
		t.Fatalf("session's attachments = %v", got)
	}
	if got := ids(must(s.ListAttachments(ctx(t), scope, store.AttachmentFilter{Drafts: true}))); got[att.ID] || !got[named.ID] {
		t.Fatalf("drafts = %v", got)
	}
	if got := ids(must(s.ListAttachments(ctx(t), scope, store.AttachmentFilter{SessionID: sess.ID, Drafts: true, CreatedBy: "alice"}))); !got[att.ID] || got[named.ID] {
		t.Fatalf("alice's session and drafts = %v", got)
	}
	if got := must(s.ListAttachments(ctx(t), recreated, store.AttachmentFilter{})); len(got) != 0 {
		t.Fatalf("another incarnation sees %d attachments", len(got))
	}

	// Deleting: a draft goes, a bound one stays with its session.
	_, err = s.DeleteAttachment(ctx(t), scope, att.ID)
	wantErr(t, err, store.ErrConflict)
	if deleted := must(s.DeleteAttachment(ctx(t), scope, named.ID)); deleted.BlobRef != named.BlobRef {
		t.Fatalf("deleted %+v, want the receipt with its blob ref", deleted)
	}
	_, err = s.DeleteAttachment(ctx(t), scope, named.ID)
	wantErr(t, err, store.ErrNotFound)
}

// Validation.

func testValidation(t *testing.T, s store.Store) {
	scope := newScope()
	c := ctx(t)
	_, err := s.CreateSession(c, assistant.Session{Scope: assistant.Scope{Cluster: "x"}, CreatedBy: "alice"})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.CreateSession(c, assistant.Session{Scope: scope})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.CreateSession(c, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: "public"})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.CreateSession(c, assistant.Session{Scope: scope, CreatedBy: "alice", Settings: json.RawMessage(`{`)})
	wantErr(t, err, store.ErrInvalid)

	sess := session(t, s, scope, "alice", assistant.VisibilityPrivate)
	_, _, err = s.CreateTurn(c, assistant.Turn{Cluster: scope.Cluster, SessionID: sess.ID})
	wantErr(t, err, store.ErrInvalid)
	_, _, err = s.CreateTurn(c, assistant.Turn{Cluster: scope.Cluster, SessionID: sess.ID, Actor: "a", Status: "sleeping"})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.AcquireLease(c, scope.Cluster, "t", "w", 0)
	wantErr(t, err, store.ErrInvalid)
	_, err = s.AppendItem(c, assistant.Item{Cluster: scope.Cluster, SessionID: sess.ID, Type: "chat"})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.AppendItem(c, assistant.Item{Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.ItemNotice, Through: 1})
	wantErr(t, err, store.ErrInvalid)
	_, _, err = s.BeginToolCall(c, assistant.ToolCall{Cluster: scope.Cluster, TurnID: "t", CallID: "c", Tool: "x", Effect: "maybe"})
	wantErr(t, err, store.ErrInvalid)
	_, _, err = s.BeginToolCall(c, assistant.ToolCall{Cluster: scope.Cluster, TurnID: "t", CallID: "c", Tool: "x", Effect: assistant.ToolRead, Args: json.RawMessage(`{} {}`)})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.FinishToolCall(c, assistant.ToolCall{Cluster: scope.Cluster, TurnID: "t", CallID: "c", ArgsDigest: "d", State: assistant.ToolCallStarted})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.CreateRequest(c, assistant.Request{Scope: scope, SessionID: sess.ID, TurnID: "t", Kind: "poll"})
	wantErr(t, err, store.ErrInvalid)
	_, err = s.PutAttachment(c, assistant.Attachment{Scope: scope, CreatedBy: "alice"})
	wantErr(t, err, store.ErrInvalid)
	_, _, err = s.Watch(c, scope.Cluster, "")
	wantErr(t, err, store.ErrInvalid)
}

func testNULSanitization(t *testing.T, s store.Store) {
	scope := newScope()
	c := ctx(t)

	sess := must(s.CreateSession(c, assistant.Session{
		Scope:        scope,
		CreatedBy:    "alice",
		Title:        "title\x00one",
		Settings:     json.RawMessage(`{"note":"a\u0000b","escaped":"a\\u0000b"}`),
		RuntimeState: json.RawMessage(`{"state":"s\u0000t"}`),
	}))
	if sess.Title != "titleone" {
		t.Fatalf("CreateSession title = %q, want %q", sess.Title, "titleone")
	}
	jsonEqual(t, sess.Settings, json.RawMessage(`{"note":"ab","escaped":"a\\u0000b"}`))
	jsonEqual(t, sess.RuntimeState, json.RawMessage(`{"state":"st"}`))

	callerTitle := "new\x00title"
	sess = must(s.UpdateSession(c, scope, sess.ID, store.SessionUpdate{
		Title:        &callerTitle,
		Settings:     json.RawMessage(`{"k\u00001":"v\u00001"}`),
		RuntimeState: json.RawMessage(`{"r":"x\u0000y"}`),
	}))
	if callerTitle != "new\x00title" {
		t.Fatalf("UpdateSession mutated caller title pointer to %q", callerTitle)
	}
	if sess.Title != "newtitle" {
		t.Fatalf("UpdateSession title = %q, want %q", sess.Title, "newtitle")
	}
	jsonEqual(t, sess.Settings, json.RawMessage(`{"k1":"v1"}`))
	jsonEqual(t, sess.RuntimeState, json.RawMessage(`{"r":"xy"}`))

	tr, _ := must3(s.CreateTurn(c, assistant.Turn{
		Cluster:    scope.Cluster,
		SessionID:  sess.ID,
		Actor:      "alice",
		Checkpoint: json.RawMessage(`{"cp":"a\u0000b"}`),
		Result:     json.RawMessage(`{"res":"c\u0000d"}`),
		Error:      json.RawMessage(`{"err":"e\u0000f"}`),
	}))
	jsonEqual(t, tr.Checkpoint, json.RawMessage(`{"cp":"ab"}`))
	jsonEqual(t, tr.Result, json.RawMessage(`{"res":"cd"}`))
	jsonEqual(t, tr.Error, json.RawMessage(`{"err":"ef"}`))

	tr.Checkpoint = json.RawMessage(`{"cp":"1\u00002"}`)
	tr.Result = json.RawMessage(`{"res":"3\u00004"}`)
	tr.Error = json.RawMessage(`{"err":"5\u00006"}`)
	tr = must(s.UpdateTurn(c, tr))
	jsonEqual(t, tr.Checkpoint, json.RawMessage(`{"cp":"12"}`))
	jsonEqual(t, tr.Result, json.RawMessage(`{"res":"34"}`))
	jsonEqual(t, tr.Error, json.RawMessage(`{"err":"56"}`))

	const viteOut = "transforming (3) \x00vite/modulepreload-polyfill.js"
	const wantViteOut = "transforming (3) vite/modulepreload-polyfill.js"
	it := must(s.AppendItem(c, assistant.Item{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    tr.ID,
		Type:      assistant.ItemToolCall,
		Status:    assistant.ItemInProgress,
		Content:   viteOut,
		Data:      json.RawMessage(`{"output":"a\u0000b","escaped":"a\\u0000b"}`),
	}))
	if it.Content != wantViteOut {
		t.Fatalf("AppendItem content = %q, want %q", it.Content, wantViteOut)
	}
	jsonEqual(t, it.Data, json.RawMessage(`{"output":"ab","escaped":"a\\u0000b"}`))

	it.Status = assistant.ItemCompleted
	it.Content = viteOut
	it.Data = json.RawMessage(`{"output":"c\u0000d","escaped":"c\\u0000d"}`)
	it = must(s.UpdateItem(c, it))
	if it.Content != wantViteOut {
		t.Fatalf("UpdateItem content = %q, want %q", it.Content, wantViteOut)
	}
	jsonEqual(t, it.Data, json.RawMessage(`{"output":"cd","escaped":"c\\u0000d"}`))

	ev := must(s.AppendEvent(c, assistant.Event{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    tr.ID,
		ItemID:    it.ID,
		Type:      assistant.EventItemCompleted,
		Data:      json.RawMessage(`{"output":"e\u0000f","escaped":"e\\u0000f"}`),
	}))
	jsonEqual(t, ev.Data, json.RawMessage(`{"output":"ef","escaped":"e\\u0000f"}`))

	// Ephemeral events go over pg_notify as TEXT (never jsonb), so JSON \u0000 escapes are preserved.
	ephCh, cancelEph := must3(s.WatchEphemeral(c, scope.Cluster, sess.ID))
	defer cancelEph()
	if err := s.PublishEphemeral(c, assistant.Event{
		Cluster:   scope.Cluster,
		SessionID: sess.ID,
		TurnID:    tr.ID,
		ItemID:    it.ID,
		Type:      assistant.EventItemDelta,
		Data:      json.RawMessage(`{"delta":"g\u0000h","escaped":"g\\u0000h"}`),
	}); err != nil {
		t.Fatalf("PublishEphemeral: %v", err)
	}
	select {
	case got := <-ephCh:
		jsonEqual(t, got.Data, json.RawMessage(`{"delta":"g\u0000h","escaped":"g\\u0000h"}`))
	case <-time.After(5 * time.Second):
		t.Fatal("did not receive ephemeral event")
	}

	rawArgs := json.RawMessage(`{"cmd":"echo\u0000hi","lit":"\\u0000"}`)
	_, wantDigest, err := assistant.ArgsDigest("exec", rawArgs)
	if err != nil {
		t.Fatalf("ArgsDigest: %v", err)
	}
	call, _ := must3(s.BeginToolCall(c, assistant.ToolCall{
		Cluster: scope.Cluster,
		TurnID:  tr.ID,
		CallID:  "call-nul",
		Tool:    "exec",
		Effect:  assistant.ToolWrite,
		Args:    rawArgs,
	}))
	if call.ArgsDigest != wantDigest {
		t.Fatalf("BeginToolCall digest = %q, want raw digest %q", call.ArgsDigest, wantDigest)
	}
	jsonEqual(t, call.Args, json.RawMessage(`{"cmd":"echohi","lit":"\\u0000"}`))

	call = must(s.FinishToolCall(c, assistant.ToolCall{
		Cluster:    scope.Cluster,
		TurnID:     tr.ID,
		CallID:     "call-nul",
		ArgsDigest: wantDigest,
		State:      assistant.ToolCallSucceeded,
		Result:     viteOut,
		Error:      "err\x00msg",
	}))
	if call.Result != wantViteOut || call.Error != "errmsg" {
		t.Fatalf("FinishToolCall got result=%q error=%q", call.Result, call.Error)
	}

	req := must(s.CreateRequest(c, assistant.Request{
		Scope:     scope,
		SessionID: sess.ID,
		TurnID:    tr.ID,
		Kind:      assistant.RequestInput,
		Prompt:    "ask\x00me",
		Payload:   json.RawMessage(`{"q":"why\u0000?"}`),
	}))
	if req.Prompt != "askme" {
		t.Fatalf("CreateRequest prompt = %q, want %q", req.Prompt, "askme")
	}
	jsonEqual(t, req.Payload, json.RawMessage(`{"q":"why?"}`))

	req = must(s.ResolveRequest(c, scope, req.ID, store.Resolution{
		State:      assistant.RequestResolved,
		Response:   json.RawMessage(`{"ans":"ok\u0000!"}`),
		ResolvedBy: "alice",
	}))
	jsonEqual(t, req.Response, json.RawMessage(`{"ans":"ok!"}`))

	att := must(s.PutAttachment(c, assistant.Attachment{
		Scope:     scope,
		CreatedBy: "alice",
		Filename:  "vite\x00.log",
		MediaType: "text/plain",
		Size:      1,
		SHA256:    "abc",
		BlobRef:   "blob-nul",
	}))
	if att.Filename != "vite.log" {
		t.Fatalf("PutAttachment filename = %q, want %q", att.Filename, "vite.log")
	}
}
