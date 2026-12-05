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
	notes, err := s.ListMemories(ctx, "c1", "uid", 0)
	if err != nil || len(notes) != 1 || notes[0].Body != "likes coffee" {
		t.Fatalf("ListMemories = %+v, %v; want the one note, updated", notes, err)
	}
	if notes, _ := s.ListMemories(ctx, "c1", "other-uid", 0); len(notes) != 0 {
		t.Errorf("another incarnation of the agent sees %d notes", len(notes))
	}
	if err := s.DeleteMemory(ctx, "c1", "uid", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMemory(ctx, "c1", "uid", first.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleting it again: %v, want ErrNotFound", err)
	}
}

func deliveries(t *testing.T, s store.Store) {
	ctx := context.Background()
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	record := func(id, sender, outcome, trigger string) {
		t.Helper()
		err := s.RecordWebhookDelivery(ctx, "c1", store.WebhookDelivery{
			ID: id, WebhookName: "gh", WebhookUID: "w1", DeliveryID: sender, ReceivedAt: at, Outcome: outcome,
			Headers: map[string]string{"X-Github-Event": "push"}, Body: strings.Repeat("x", 600),
			Routes: []store.WebhookRoute{{Trigger: trigger, Outcome: outcome}},
		}, 3)
		if err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
	}
	record("d1", "s1", "fired", "review")
	record("d2", "s2", "filtered", "release")
	record("d3", "s3", "fired", "review")
	record("d4", "s4", "filtered", "review")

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
	if err != nil || !ok || len(d.Body) != 600 || d.Headers["X-Github-Event"] != "push" || len(d.Routes) != 1 {
		t.Errorf("GetWebhookDelivery = %+v, %v, %v; want it whole", d, ok, err)
	}
	if _, ok, _ := s.GetWebhookDelivery(ctx, "c2", "w1", "d3"); ok {
		t.Error("another workspace reads the delivery")
	}
	if err := s.RecordWebhookDelivery(ctx, "c1", store.WebhookDelivery{ID: "none", WebhookUID: "w1"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetWebhookDelivery(ctx, "c1", "w1", "none"); ok {
		t.Error("a webhook that keeps nothing kept a delivery")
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
	for i, want := range []bool{true, false} {
		first, err := s.FirstInbound(ctx, "c1", "tg", "update-7")
		if err != nil || first != want {
			t.Errorf("FirstInbound #%d = %v, %v; want %v", i, first, err, want)
		}
	}
	if first, _ := s.FirstInbound(ctx, "c2", "tg", "update-7"); !first {
		t.Error("another workspace's message update-7 counts as seen")
	}
}
