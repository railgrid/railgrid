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

// Package storetest is the conformance suite every agents store passes.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
)

// Run runs the suite against stores newStore returns, one per subtest.
func Run(t *testing.T, newStore func(t *testing.T) store.Store) {
	t.Run("memories", func(t *testing.T) { memories(t, newStore(t)) })
	t.Run("deliveries", func(t *testing.T) { deliveries(t, newStore(t)) })
	t.Run("run inputs", func(t *testing.T) { runInputs(t, newStore(t)) })
	t.Run("run options", func(t *testing.T) { runOptions(t, newStore(t)) })
	t.Run("channels", func(t *testing.T) { channels(t, newStore(t)) })
	t.Run("delegation grants", func(t *testing.T) { delegationGrants(t, newStore(t)) })
	t.Run("session pull requests", func(t *testing.T) { sessionPullRequests(t, newStore(t)) })
}

func memories(t *testing.T, s store.Store) {
	ctx := context.Background()
	if _, err := s.PutMemory(ctx, "c1", "uid", store.Memory{}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("a note with no body: %v, want ErrInvalid", err)
	}
	first, err := s.PutMemory(ctx, "c1", "uid", store.Memory{Title: "t", Body: "likes tea"})
	if err != nil || first.ID == "" || first.CreatedAt.IsZero() {
		t.Fatalf("PutMemory = %+v, %v", first, err)
	}
	first.Body = "likes coffee"
	if _, err := s.PutMemory(ctx, "c1", "uid", first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutMemory(ctx, "c2", "uid", store.Memory{Body: "another workspace"}); err != nil {
		t.Fatal(err)
	}
	notes, err := s.ListMemories(ctx, "c1", "uid", store.MemoryQuery{})
	if err != nil || len(notes) != 1 || notes[0].Body != "likes coffee" {
		t.Fatalf("ListMemories = %+v, %v; want the one note, updated", notes, err)
	}
	if notes, _ := s.ListMemories(ctx, "c1", "other-uid", store.MemoryQuery{}); len(notes) != 0 {
		t.Errorf("another incarnation of the agent sees %d notes", len(notes))
	}
	if err := s.DeleteMemory(ctx, "c1", "uid", "", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMemory(ctx, "c1", "uid", "", first.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleting it again: %v, want ErrNotFound", err)
	}

	// Per-user private notes stay isolated from shared and other users.
	sharedNote, err := s.PutMemory(ctx, "c1", "uid", store.Memory{Title: "team", Body: "shared context"})
	if err != nil {
		t.Fatal(err)
	}
	aliceNote, err := s.PutMemory(ctx, "c1", "uid", store.Memory{OwnerUser: "alice", Title: "alice", Body: "alice private"})
	if err != nil {
		t.Fatal(err)
	}
	bobNote, err := s.PutMemory(ctx, "c1", "uid", store.Memory{OwnerUser: "bob", Title: "bob", Body: "bob private"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListMemories(ctx, "c1", "uid", store.MemoryQuery{}); len(got) != 1 || got[0].ID != sharedNote.ID {
		t.Fatalf("shared list = %+v, want only sharedNote", got)
	}
	if got, _ := s.ListMemories(ctx, "c1", "uid", store.MemoryQuery{OwnerUser: "alice"}); len(got) != 1 || got[0].ID != aliceNote.ID {
		t.Fatalf("alice private list = %+v, want only aliceNote", got)
	}
	if got, _ := s.ListMemories(ctx, "c1", "uid", store.MemoryQuery{OwnerUser: "alice", IncludeShared: true}); len(got) != 2 {
		t.Fatalf("alice+shared list = %+v, want 2 notes", got)
	}
	if _, err := s.PutMemory(ctx, "c1", "uid", store.Memory{ID: sharedNote.ID, OwnerUser: "alice", Body: "hijack"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("alice overwriting shared note = %v, want ErrNotFound", err)
	}
	if _, err := s.PutMemory(ctx, "c1", "uid", store.Memory{ID: bobNote.ID, OwnerUser: "alice", Body: "hijack"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("alice overwriting bob note = %v, want ErrNotFound", err)
	}
	if err := s.DeleteMemory(ctx, "c1", "uid", "alice", sharedNote.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("alice deleting shared note = %v, want ErrNotFound", err)
	}
	if err := s.DeleteMemory(ctx, "c1", "uid", "alice", bobNote.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("alice deleting bob note = %v, want ErrNotFound", err)
	}

	if err := s.DeleteMemories(ctx, "c1", "uid"); err != nil {
		t.Fatal(err)
	}
	if notes, _ := s.ListMemories(ctx, "c1", "uid", store.MemoryQuery{OwnerUser: "alice", IncludeShared: true}); len(notes) != 0 {
		t.Errorf("%d notes after the agent's purge", len(notes))
	}
	if notes, _ := s.ListMemories(ctx, "c2", "uid", store.MemoryQuery{}); len(notes) != 1 {
		t.Errorf("another workspace has %d notes after the purge, want 1", len(notes))
	}
}

func deliveries(t *testing.T, s store.Store) {
	ctx := context.Background()
	notices, cancel, err := s.WatchWebhookDeliveries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	next := func() store.WebhookDeliveryNotice {
		t.Helper()
		for {
			select {
			case n := <-notices:
				if n.Resync || n.Cluster != "c1" {
					continue
				}
				return n
			case <-time.After(10 * time.Second):
				t.Fatal("no delivery notice")
			}
		}
	}
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	record := func(id, sender, outcome, trigger string, retain int) {
		t.Helper()
		err := s.RecordWebhookDelivery(ctx, "c1", store.WebhookDelivery{
			ID: id, WebhookName: "gh", WebhookUID: "w1", DeliveryID: sender, ReceivedAt: at,
			Headers: map[string]string{"X-Github-Event": "push"}, Body: strings.Repeat("x", 600),
		})
		if err != nil {
			t.Fatal(err)
		}
		if n := next(); n.ID != id || !n.Pending || n.WebhookName != "gh" || n.WebhookUID != "w1" {
			t.Fatalf("recording %s announced %+v", id, n)
		}
		pending, err := s.PendingWebhookDeliveries(ctx, "c1", "w1", 0)
		if err != nil || len(pending) != 1 || pending[0].ID != id || len(pending[0].Body) != 600 || pending[0].Outcome != store.OutcomePending {
			t.Fatalf("PendingWebhookDeliveries = %+v, %v; want %s whole", pending, err, id)
		}
		err = s.SettleWebhookDelivery(ctx, "c1", store.WebhookDelivery{ID: id, WebhookUID: "w1", Outcome: outcome, Body: pending[0].Body,
			Routes: []store.WebhookRoute{{Trigger: trigger, Outcome: outcome}}}, retain)
		if err != nil {
			t.Fatal(err)
		}
		if n := next(); n.ID != id || n.Pending {
			t.Fatalf("settling %s announced %+v", id, n)
		}
		at = at.Add(time.Second)
	}
	record("d1", "s1", "fired", "review", 3)
	record("d2", "s2", "filtered", "release", 3)
	record("d3", "s3", "fired", "review", 3)
	record("d4", "s4", "filtered", "review", 3)

	all, err := s.ListWebhookDeliveries(ctx, "c1", "w1", store.WebhookDeliveryQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(all); got != "d4,d3,d2" {
		t.Errorf("listing = %s, want the newest three, newest first", got)
	}
	if len(all[0].Body) != store.WebhookDeliveryPreviewBytes || all[0].BodySize != 600 {
		t.Errorf("a listed body is %d bytes of %d, want the preview", len(all[0].Body), all[0].BodySize)
	}
	for q, want := range map[store.WebhookDeliveryQuery]string{
		{Outcome: "fired"}:   "d3",
		{Trigger: "release"}: "d2",
		{DeliveryID: "s4"}:   "d4",
		{Limit: 1}:           "d4",
	} {
		got, err := s.ListWebhookDeliveries(ctx, "c1", "w1", q)
		if err != nil || ids(got) != want {
			t.Errorf("%+v = %s, %v; want %s", q, ids(got), err, want)
		}
	}
	d, ok, err := s.GetWebhookDelivery(ctx, "c1", "w1", "d3")
	if err != nil || !ok || len(d.Body) != 600 || d.Headers["X-Github-Event"] != "push" || len(d.Routes) != 1 || d.Pending {
		t.Errorf("GetWebhookDelivery = %+v, %v, %v; want it whole", d, ok, err)
	}
	if _, ok, _ := s.GetWebhookDelivery(ctx, "c2", "w1", "d3"); ok {
		t.Error("another workspace reads the delivery")
	}

	// A pending delivery survives pruning; one settled with retention zero
	// is not kept.
	if err := s.RecordWebhookDelivery(ctx, "c1", store.WebhookDelivery{ID: "waiting", WebhookName: "gh", WebhookUID: "w1", ReceivedAt: at,
		ReplayOf: "d4", ReplayTrigger: "review"}); err != nil {
		t.Fatal(err)
	}
	next()
	if pending, _ := s.PendingWebhookDeliveries(ctx, "c1", "w1", 0); len(pending) != 1 || pending[0].ReplayOf != "d4" || pending[0].ReplayTrigger != "review" {
		t.Errorf("a pending replay = %+v; want its replayOf and replayTrigger", pending)
	}
	if err := s.SettleWebhookDelivery(ctx, "c1", store.WebhookDelivery{ID: "d3", WebhookUID: "w1", Outcome: "fired"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetWebhookDelivery(ctx, "c1", "w1", "d3"); ok {
		t.Error("a webhook that keeps nothing kept a settled delivery")
	}
	if d, ok, _ := s.GetWebhookDelivery(ctx, "c1", "w1", "waiting"); !ok || !d.Pending {
		t.Errorf("the pending delivery = %+v, %v; want it kept through pruning, pending", d, ok)
	}
	if err := s.SettleWebhookDelivery(ctx, "c1", store.WebhookDelivery{ID: "gone", WebhookUID: "w1", Outcome: "fired"}, 3); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("settling a delivery that is not there: %v, want ErrNotFound", err)
	}
	if err := s.PurgeWebhookDeliveries(ctx, "c1", "w1"); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListWebhookDeliveries(ctx, "c1", "w1", store.WebhookDeliveryQuery{}); len(all) != 0 {
		t.Errorf("%d deliveries after the purge", len(all))
	}
}

func ids(ds []store.WebhookDelivery) string {
	var out []string
	for _, d := range ds {
		out = append(out, d.ID)
	}
	return strings.Join(out, ",")
}

func runInputs(t *testing.T, s store.Store) {
	ctx := context.Background()
	if _, ok, err := s.GetRunInput(ctx, "c1", "r1"); ok || err != nil {
		t.Fatalf("an input nobody put: %v, %v", ok, err)
	}
	for _, input := range []string{"first", "second"} {
		if err := s.PutRunInput(ctx, "c1", "r1", input); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok, err := s.GetRunInput(ctx, "c1", "r1"); !ok || err != nil || got != "second" {
		t.Errorf("GetRunInput = %q, %v, %v", got, ok, err)
	}
	if err := s.DeleteRunInput(ctx, "c1", "r1"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRunInput(ctx, "c1", "r1"); err != nil {
		t.Errorf("deleting it again: %v", err)
	}
	if _, ok, _ := s.GetRunInput(ctx, "c1", "r1"); ok {
		t.Error("the input outlived its delete")
	}
}

func runOptions(t *testing.T, s store.Store) {
	ctx := context.Background()
	if _, ok, err := s.GetRunOptions(ctx, "c1", "r1"); ok || err != nil {
		t.Fatalf("options nobody put: %v, %v", ok, err)
	}
	want := store.RunOptions{ResultSchema: []byte(`{"type":"object"}`), Callback: &store.RunCallback{URL: "https://example.com/done", Secret: "s"}}
	if err := s.PutRunOptions(ctx, "c1", "r1", store.RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRunOptions(ctx, "c1", "r1", want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetRunOptions(ctx, "c1", "r1")
	if !ok || err != nil || string(got.ResultSchema) != `{"type":"object"}` || got.Callback == nil || *got.Callback != *want.Callback {
		t.Fatalf("GetRunOptions = %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := s.GetRunOptions(ctx, "c2", "r1"); ok {
		t.Error("another workspace sees the options")
	}
	if err := s.DeleteRunOptions(ctx, "c1", "r1"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRunOptions(ctx, "c1", "r1"); err != nil {
		t.Errorf("deleting them again: %v", err)
	}
	if _, ok, _ := s.GetRunOptions(ctx, "c1", "r1"); ok {
		t.Error("the options outlived their delete")
	}
}

func channels(t *testing.T, s store.Store) {
	ctx := context.Background()
	if _, ok, _ := s.ChannelSession(ctx, "c1", "tg", "42"); ok {
		t.Fatal("a chat nobody wrote in has a session")
	}
	for _, id := range []string{"s1", "s2"} {
		if err := s.SetChannelSession(ctx, "c1", "tg", "42", id); err != nil {
			t.Fatal(err)
		}
	}
	if id, ok, err := s.ChannelSession(ctx, "c1", "tg", "42"); !ok || err != nil || id != "s2" {
		t.Errorf("ChannelSession = %q, %v, %v", id, ok, err)
	}
	if err := s.SetChannelSession(ctx, "c1", "slack", "42", "s3"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteChannelSessions(ctx, "c1", "tg"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ChannelSession(ctx, "c1", "tg", "42"); ok {
		t.Error("a chat of a purged channel still has a session")
	}
	if id, ok, _ := s.ChannelSession(ctx, "c1", "slack", "42"); !ok || id != "s3" {
		t.Errorf("another channel's chat = %q, %v; want it kept", id, ok)
	}

	if seen, err := s.CommandHandled(ctx, "c1", "ch-uid", "update-7"); seen || err != nil {
		t.Fatalf("a command nobody handled: %v %v", seen, err)
	}
	for range 2 {
		if err := s.MarkCommandHandled(ctx, "c1", "ch-uid", "update-7"); err != nil {
			t.Fatal(err)
		}
	}
	if seen, _ := s.CommandHandled(ctx, "c1", "ch-uid", "update-7"); !seen {
		t.Error("a handled command is not marked")
	}
	if seen, _ := s.CommandHandled(ctx, "c1", "other-uid", "update-7"); seen {
		t.Error("another channel incarnation sees the mark")
	}
	if err := s.DeleteCommandMarks(ctx, "c1", "ch-uid"); err != nil {
		t.Fatal(err)
	}
	if seen, _ := s.CommandHandled(ctx, "c1", "ch-uid", "update-7"); seen {
		t.Error("a purged channel's mark is still there")
	}
}

func delegationGrants(t *testing.T, s store.Store) {
	ctx := context.Background()
	if err := s.PutDelegationGrant(ctx, "", "g", "a", "s", "o"); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty cluster grant: %v, want ErrInvalid", err)
	}
	if err := s.PutDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "coord", "s-1", "alice"); err != nil {
		t.Fatal(err)
	}
	// Idempotent insert.
	if err := s.PutDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "coord", "s-1", "alice"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "coord", "s-1", "alice"); err != nil || !ok {
		t.Fatalf("HasDelegationGrant = %v, %v; want true", ok, err)
	}
	if ok, err := s.HasDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "coord", "s-1", "bob"); err != nil || ok {
		t.Fatalf("wrong owner HasDelegationGrant = %v, %v; want false", ok, err)
	}
	if ok, err := s.HasDelegationGrant(ctx, "c2", "system:serviceaccount:ns:sa", "coord", "s-1", "alice"); err != nil || ok {
		t.Fatalf("wrong cluster HasDelegationGrant = %v, %v; want false", ok, err)
	}
	// Keep another agent's grant intact when purging coord.
	if err := s.PutDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "other", "s-2", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDelegationGrantsByAgent(ctx, "c1", "coord"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "coord", "s-1", "alice"); err != nil || ok {
		t.Fatalf("purged grant still present: %v, %v", ok, err)
	}
	if ok, err := s.HasDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "other", "s-2", "alice"); err != nil || !ok {
		t.Fatalf("other agent grant lost: %v, %v", ok, err)
	}
	// A session's deletion takes its grants, and only its grants.
	if err := s.PutDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "other", "s-3", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.PutDelegationGrant(ctx, "c1", "system:serviceaccount:ns:other-sa", "other", "s-2", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDelegationGrantsBySession(ctx, "", "other", "s-2"); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty cluster session delete: %v, want ErrInvalid", err)
	}
	if err := s.DeleteDelegationGrantsBySession(ctx, "c1", "other", "s-2"); err != nil {
		t.Fatal(err)
	}
	for _, g := range []struct{ grantee, owner string }{{"system:serviceaccount:ns:sa", "alice"}, {"system:serviceaccount:ns:other-sa", "bob"}} {
		if ok, err := s.HasDelegationGrant(ctx, "c1", g.grantee, "other", "s-2", g.owner); err != nil || ok {
			t.Fatalf("grant of %s on deleted session s-2 still present: %v, %v", g.grantee, ok, err)
		}
	}
	if ok, err := s.HasDelegationGrant(ctx, "c1", "system:serviceaccount:ns:sa", "other", "s-3", "alice"); err != nil || !ok {
		t.Fatalf("grant on another session lost: %v, %v", ok, err)
	}
}

func sessionPullRequests(t *testing.T, s store.Store) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	if _, err := s.UpsertSessionPullRequests(ctx, "", "a", "s", nil); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("empty cluster upsert: %v, want ErrInvalid", err)
	}
	if _, err := s.ListSessionPullRequests(ctx, "c1", "", "s", false); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("empty agent list: %v, want ErrInvalid", err)
	}
	if err := s.DismissSessionPullRequest(ctx, "c1", "a", "s", store.SessionPullRequest{}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("empty pr key dismiss: %v, want ErrInvalid", err)
	}
	if err := s.DismissSessionPullRequest(ctx, "c1", "a", "s", store.SessionPullRequest{Key: strings.Repeat("k", store.MaxPullRequestKeyLength+1)}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("oversized pr key dismiss: %v, want ErrInvalid", err)
	}

	// Non-http(s) URLs and oversized keys are rejected on upsert.
	if changed, err := s.UpsertSessionPullRequests(ctx, "c1", "bad-agent", "s-bad", []store.SessionPullRequest{
		{Key: "github:github.com/acme/app#1", URL: "javascript:alert(1)", Provider: "github", Host: "github.com", Owner: "acme", Repo: "app", Number: 1},
		{Key: strings.Repeat("x", store.MaxPullRequestKeyLength+1), URL: "https://github.com/acme/app/pull/2", Provider: "github", Host: "github.com", Owner: "acme", Repo: "app", Number: 2},
	}); err != nil || changed {
		t.Fatalf("invalid upsert = %v, %v; want false, nil", changed, err)
	}
	if got, err := s.ListSessionPullRequests(ctx, "c1", "bad-agent", "s-bad", true); err != nil || len(got) != 0 {
		t.Fatalf("expected invalid upserts dropped, got %+v err=%v", got, err)
	}

	prKey := "github:github.com/acme/app#42"
	pr1 := store.SessionPullRequest{
		Key:           prKey,
		URL:           "https://github.com/acme/app/pull/42",
		Provider:      "github",
		Host:          "github.com",
		Owner:         "acme",
		Repo:          "app",
		Number:        42,
		Title:         "Link title",
		TitlePriority: 1,
		State:         "open",
		Source:        "message",
		LastSeenSeq:   10,
		UpdatedAt:     t0,
	}
	changed, err := s.UpsertSessionPullRequests(ctx, "c1", "coder", "s-1", []store.SessionPullRequest{pr1})
	if err != nil || !changed {
		t.Fatalf("first upsert = %v, %v; want true, nil", changed, err)
	}
	// Identical repeat is idempotent.
	changed, err = s.UpsertSessionPullRequests(ctx, "c1", "coder", "s-1", []store.SessionPullRequest{pr1})
	if err != nil || changed {
		t.Fatalf("idempotent upsert = %v, %v; want false, nil", changed, err)
	}
	// Zero UpdatedAt repeat with identical semantic fields is still idempotent.
	noTime := pr1
	noTime.UpdatedAt = time.Time{}
	changed, err = s.UpsertSessionPullRequests(ctx, "c1", "coder", "s-1", []store.SessionPullRequest{noTime})
	if err != nil || changed {
		t.Fatalf("zero-time idempotent upsert = %v, %v; want false, nil", changed, err)
	}
	// Structured title and tool source overwrite link/message; state progresses.
	pr2 := pr1
	pr2.Title = "Structured title"
	pr2.TitlePriority = 2
	pr2.State = "merged"
	pr2.Source = "tool"
	pr2.LastSeenSeq = 12
	pr2.UpdatedAt = t0.Add(time.Second)
	changed, err = s.UpsertSessionPullRequests(ctx, "c1", "coder", "s-1", []store.SessionPullRequest{pr2})
	if err != nil || !changed {
		t.Fatalf("upgrade upsert = %v, %v; want true, nil", changed, err)
	}
	// Lower priority title and lower-rank source must NOT regress.
	pr3 := pr1
	pr3.Title = "Should not replace"
	pr3.TitlePriority = 1
	pr3.State = ""
	pr3.Source = "message"
	pr3.LastSeenSeq = 11
	pr3.UpdatedAt = t0.Add(2 * time.Second)
	changed, err = s.UpsertSessionPullRequests(ctx, "c1", "coder", "s-1", []store.SessionPullRequest{pr3})
	if err != nil || changed {
		t.Fatalf("lower-priority upsert = %v, %v; want false, nil", changed, err)
	}
	listed, err := s.ListSessionPullRequests(ctx, "c1", "coder", "s-1", false)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list = %+v, %v", listed, err)
	}
	if listed[0].Title != "Structured title" || listed[0].State != "merged" || listed[0].Source != "tool" || listed[0].LastSeenSeq != 12 {
		t.Fatalf("unexpected row: %+v", listed[0])
	}

	// Additional session/cluster isolation.
	other := pr1
	other.UpdatedAt = t0.Add(5 * time.Second)
	if _, err := s.UpsertSessionPullRequests(ctx, "c1", "reviewer", "s-2", []store.SessionPullRequest{other}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertSessionPullRequests(ctx, "c2", "reviewer", "s-3", []store.SessionPullRequest{other}); err != nil {
		t.Fatal(err)
	}

	// Dismiss prevents resurrection.
	if err := s.DismissSessionPullRequest(ctx, "c1", "coder", "s-1", store.SessionPullRequest{Key: prKey}); err != nil {
		t.Fatal(err)
	}
	changed, err = s.UpsertSessionPullRequests(ctx, "c1", "coder", "s-1", []store.SessionPullRequest{{
		Key: prKey, URL: pr1.URL, Provider: "github", Host: "github.com", Owner: "acme", Repo: "app", Number: 42,
		Title: "Resurrect?", TitlePriority: 2, State: "open", Source: "code", LastSeenSeq: 99, UpdatedAt: t0.Add(time.Minute),
	}})
	if err != nil || changed {
		t.Fatalf("upsert after dismiss = %v, %v; want false, nil", changed, err)
	}
	if active, _ := s.ListSessionPullRequests(ctx, "c1", "coder", "s-1", false); len(active) != 0 {
		t.Fatalf("dismissed PR returned as active: %+v", active)
	}
	if all, _ := s.ListSessionPullRequests(ctx, "c1", "coder", "s-1", true); len(all) != 1 || !all[0].Dismissed {
		t.Fatalf("expected dismissed tombstone, got %+v", all)
	}
	// Dismissing a previously unseen PR creates a tombstone.
	unseenKey := "github:github.com/acme/app#77"
	if err := s.DismissSessionPullRequest(ctx, "c1", "coder", "s-1", store.SessionPullRequest{Key: unseenKey}); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListSessionPullRequests(ctx, "c1", "coder", "s-1", true); len(all) != 2 {
		t.Fatalf("expected 2 tombstones, got %+v", all)
	}

	// Cap dismissed tombstones per session at MaxDismissedPullRequests.
	for i := 1; i <= store.MaxDismissedPullRequests+5; i++ {
		if err := s.DismissSessionPullRequest(ctx, "c1", "tomb-agent", "s-tomb", store.SessionPullRequest{
			Key: fmt.Sprintf("github:github.com/acme/tomb#%d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	tombs, err := s.ListSessionPullRequests(ctx, "c1", "tomb-agent", "s-tomb", true)
	if err != nil || len(tombs) != store.MaxDismissedPullRequests {
		t.Fatalf("dismissed tombstones len = %d, err = %v; want %d", len(tombs), err, store.MaxDismissedPullRequests)
	}

	// Cap active PRs at MaxTrackedPullRequests (50) newest.
	var batch []store.SessionPullRequest
	for i := 1; i <= store.MaxTrackedPullRequests+5; i++ {
		batch = append(batch, store.SessionPullRequest{
			Key:         fmt.Sprintf("github:github.com/acme/cap#%d", i),
			URL:         fmt.Sprintf("https://github.com/acme/cap/pull/%d", i),
			Provider:    "github",
			Host:        "github.com",
			Owner:       "acme",
			Repo:        "cap",
			Number:      i,
			Source:      "tool",
			LastSeenSeq: int64(i),
			UpdatedAt:   t0.Add(time.Duration(i) * time.Second),
		})
	}
	if changed, err := s.UpsertSessionPullRequests(ctx, "c1", "cap-agent", "s-cap", batch); err != nil || !changed {
		t.Fatalf("cap upsert = %v, %v", changed, err)
	}
	capped, err := s.ListSessionPullRequests(ctx, "c1", "cap-agent", "s-cap", false)
	if err != nil || len(capped) != store.MaxTrackedPullRequests {
		t.Fatalf("capped len = %d, err = %v; want %d", len(capped), err, store.MaxTrackedPullRequests)
	}
	if capped[0].Number != store.MaxTrackedPullRequests+5 || capped[len(capped)-1].Number != 6 {
		t.Fatalf("unexpected cap ordering: first=%d last=%d", capped[0].Number, capped[len(capped)-1].Number)
	}

	// Delete by session and by agent.
	if err := s.DeleteSessionPullRequestsBySession(ctx, "c1", "cap-agent", "s-cap"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListSessionPullRequests(ctx, "c1", "cap-agent", "s-cap", true); len(got) != 0 {
		t.Fatalf("deleted session PRs remain: %+v", got)
	}
	if err := s.DeleteSessionPullRequestsByAgent(ctx, "c1", "reviewer"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListSessionPullRequests(ctx, "c1", "reviewer", "s-2", true); len(got) != 0 {
		t.Fatalf("deleted agent PRs remain: %+v", got)
	}
}
