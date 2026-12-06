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

package discord

import (
	"context"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/chat"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
)

type fakeConn struct {
	mu     sync.Mutex
	token  string
	closed bool
	sent   []string
	typing int
}

func (f *fakeConn) Close() error  { f.mu.Lock(); defer f.mu.Unlock(); f.closed = true; return nil }
func (f *fakeConn) BotID() string { return "bot" }
func (f *fakeConn) Send(_, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, text)
	return nil
}
func (f *fakeConn) Typing(string) error { f.mu.Lock(); defer f.mu.Unlock(); f.typing++; return nil }

func TestEnsureFollowsTheToken(t *testing.T) {
	var dialed []*fakeConn
	g := &Gateway{Dial: func(token string, _ func(Conn, Message)) (Conn, error) {
		conn := &fakeConn{token: token}
		dialed = append(dialed, conn)
		return conn, nil
	}}
	ctx := context.Background()
	for range 2 {
		if err := g.Ensure(ctx, nil, "c", "dc", "one"); err != nil {
			t.Fatal(err)
		}
	}
	if len(dialed) != 1 || !g.Connected("c", "dc") {
		t.Fatalf("the same token dialed %d times", len(dialed))
	}
	if err := g.Ensure(ctx, nil, "c", "dc", "two"); err != nil {
		t.Fatal(err)
	}
	if len(dialed) != 2 || !dialed[0].closed || dialed[1].token != "two" {
		t.Errorf("a rotated token: %+v", dialed)
	}
	g.Remove("c", "dc")
	if !dialed[1].closed || g.Connected("c", "dc") {
		t.Errorf("Remove left it open")
	}
	_ = g.Ensure(ctx, nil, "c", "a", "x")
	g.CloseAll()
	if g.Connected("c", "a") || !dialed[2].closed {
		t.Errorf("CloseAll left it open")
	}
}

func TestHandle(t *testing.T) {
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "dc", UID: "ch-uid"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelDiscord, Target: "general"}}
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "a-uid"},
		Spec: agentsv1alpha1.AgentSpec{Channels: []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "dc"}}}}}
	c := fakes.Client(ch, agent)
	g := &Gateway{Chat: &chat.Receiver{Store: memory.New()}}
	conn := &fakeConn{}
	ctx := context.Background()

	// In a server, a message elsewhere that does not mention the bot is not
	// its business.
	g.Handle(ctx, c, fakes.Cluster, "dc", conn, Message{ID: "1", ChannelID: "random", GuildID: "g", AuthorID: "ann", Content: "hello"})
	// The bot's own message, and another bot's, are not either.
	g.Handle(ctx, c, fakes.Cluster, "dc", conn, Message{ID: "2", ChannelID: "general", GuildID: "g", AuthorID: "bot", Content: "hello"})
	g.Handle(ctx, c, fakes.Cluster, "dc", conn, Message{ID: "3", ChannelID: "general", GuildID: "g", AuthorID: "x", AuthorBot: true, Content: "hello"})
	// A mention anywhere, twice (a resumed session replays it).
	for range 2 {
		g.Handle(ctx, c, fakes.Cluster, "dc", conn, Message{ID: "4", ChannelID: "random", GuildID: "g", AuthorID: "ann", Content: "<@bot> summarize", Mentions: []string{"bot"}})
	}
	var runs agentsv1alpha1.RunList
	_ = c.List(ctx, &runs)
	if len(runs.Items) != 1 {
		t.Fatalf("%d runs, want one", len(runs.Items))
	}
	run := runs.Items[0]
	if d := run.Spec.Delivery; d == nil || d.ReplyTarget != "random" || d.SourceName != "dc" {
		t.Errorf("delivery = %+v", run.Spec.Delivery)
	}
	if input, _, _ := g.Chat.Store.GetRunInput(ctx, fakes.Cluster, run.Name); input != "summarize" {
		t.Errorf("input = %q, the mention stripped", input)
	}
	// The replay names the Run the first one created, and shows typing again.
	if conn.typing != 2 {
		t.Errorf("typing %d times", conn.typing)
	}
	// A command in a direct message is answered there.
	g.Handle(ctx, c, fakes.Cluster, "dc", conn, Message{ID: "5", ChannelID: "dm", AuthorID: "ann", Content: "/help"})
	if len(conn.sent) != 1 || !strings.HasPrefix(conn.sent[0], "Commands:") {
		t.Errorf("sent %q", conn.sent)
	}
}
