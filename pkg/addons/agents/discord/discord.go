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

// Package discord is the Discord gateway: how a discord Channel receives what
// people write. Telegram and Slack post their messages to the public
// listener; Discord delivers ordinary messages only over a WebSocket the bot
// holds open. Gateway keeps one such connection per discord Channel with a
// bot token, reads MESSAGE_CREATE events, and hands each to package chat,
// the way the listener does: a command is answered in the channel, anything
// else becomes a Run whose answer goes back to the Discord channel it came
// from. It needs the privileged MESSAGE CONTENT intent on the application.
//
// Which connections exist is the Channel reconciler's decision: it calls
// Ensure and Remove as Channels and their tokens come and go. It runs on the
// leader, so there is one connection per bot, and the controllers close
// every connection when the leader's term ends (CloseAll); the next leader
// opens its own.
package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/chat"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/redact"
)

// Message is one MESSAGE_CREATE, as much of it as a Channel reads.
type Message struct {
	ID        string
	ChannelID string
	// GuildID is empty in a direct message.
	GuildID   string
	AuthorID  string
	AuthorBot bool
	Content   string
	// Mentions are the ids of the users the message mentions.
	Mentions []string
}

// Conn is one open gateway connection: what Ensure keeps, and how a reply
// and the typing indicator reach Discord.
type Conn interface {
	io.Closer
	// BotID is the bot's own user id, once the gateway said it.
	BotID() string
	Send(channelID, text string) error
	Typing(channelID string) error
}

// Dialer opens a connection with token that hands every message to
// handle. The default is discordgo's gateway.
type Dialer func(token string, handle func(Conn, Message)) (Conn, error)

// Gateway owns the open connections, keyed by "<cluster>/<channel>".
type Gateway struct {
	// Chat handles what arrives.
	Chat *chat.Receiver
	// Dial opens a connection; nil is discordgo's.
	Dial Dialer

	mu    sync.Mutex
	conns map[string]*open
}

type open struct {
	conn Conn
	// fingerprint is the token's, so a rotated token replaces the
	// connection.
	fingerprint string
}

func key(cluster, name string) string { return cluster + "/" + name }

func fingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])[:12]
}

// Ensure brings the connection of one Channel in line with its token: none
// is opened, the same token kept, a rotated one replaced. c is the leader's
// client in the Channel's workspace, which the connection acts through for
// as long as it is open. Idempotent: the reconciler calls it on every pass.
func (g *Gateway) Ensure(_ context.Context, c client.Client, cluster, name, token string) error {
	k, fp := key(cluster, name), fingerprint(token)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conns == nil {
		g.conns = map[string]*open{}
	}
	if o, ok := g.conns[k]; ok {
		if o.fingerprint == fp {
			return nil
		}
		_ = o.conn.Close()
		delete(g.conns, k)
	}
	dial := g.Dial
	if dial == nil {
		dial = dialDiscord
	}
	conn, err := dial(token, func(conn Conn, m Message) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		g.Handle(ctx, c, cluster, name, conn, m)
	})
	if err != nil {
		// The usual failure is the MESSAGE CONTENT intent not being enabled.
		return fmt.Errorf("opening the Discord gateway: %w (enable the MESSAGE CONTENT intent on the bot in the Discord developer portal)", err)
	}
	g.conns[k] = &open{conn: conn, fingerprint: fp}
	return nil
}

// Remove closes the connection of one Channel, if it has one.
func (g *Gateway) Remove(cluster, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if o, ok := g.conns[key(cluster, name)]; ok {
		_ = o.conn.Close()
		delete(g.conns, key(cluster, name))
	}
}

// Connected reports whether the Channel has an open connection.
func (g *Gateway) Connected(cluster, name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.conns[key(cluster, name)]
	return ok
}

// CloseAll closes every connection: the end of a leader's term.
func (g *Gateway) CloseAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, o := range g.conns {
		_ = o.conn.Close()
		delete(g.conns, k)
	}
}

// Handle is one message on the Channel's connection. The bot answers in a
// direct message, where it is mentioned, and in the Channel's own
// spec.target channel, and stays quiet in the rest of a busy server. The
// connection is authenticated by the bot token, so there is no signature to
// check; a resumed session can replay a message, so its id is
// de-duplicated.
func (g *Gateway) Handle(ctx context.Context, c client.Client, cluster, name string, conn Conn, m Message) {
	logger := klog.FromContext(ctx).WithValues("channel", name, "cluster", cluster)
	botID := conn.BotID()
	if m.AuthorBot || (botID != "" && m.AuthorID == botID) {
		return
	}
	text := strings.TrimSpace(m.Content)
	if text == "" {
		return
	}
	var ch agentsv1alpha1.Channel
	if err := c.Get(ctx, types.NamespacedName{Name: name}, &ch); err != nil {
		return
	}
	mentioned := false
	for _, id := range m.Mentions {
		if botID != "" && id == botID {
			mentioned = true
		}
	}
	configured := strings.TrimSpace(ch.Spec.Target) != "" && ch.Spec.Target == m.ChannelID
	if m.GuildID != "" && !mentioned && !configured {
		return
	}
	if mentioned {
		text = strings.TrimSpace(strings.NewReplacer("<@"+botID+">", "", "<@!"+botID+">", "").Replace(text))
		if text == "" {
			return
		}
	}
	// A message the gateway delivers again names the Run the first delivery
	// created (chat.Receive derives its name from the message id).
	reply, err := g.Chat.Receive(ctx, c, cluster, &ch, channels.Inbound{Text: text, Chat: m.ChannelID, ID: m.ID, Sender: m.AuthorID})
	switch {
	case errors.Is(err, chat.ErrNoAgent):
		reply = "No agent talks on this Discord channel yet: name it in an agent's spec.channels."
	case err != nil:
		logger.Error(err, "a Discord message has no Run")
		reply = "⚠️ couldn't queue that right now — try again in a moment."
	case reply == "":
		_ = conn.Typing(m.ChannelID) // the run answers when it ends
		return
	}
	for _, part := range channels.Split(agentsv1alpha1.ChannelDiscord, reply) {
		if strings.TrimSpace(part) == "" {
			continue
		}
		if err := conn.Send(m.ChannelID, part); err != nil {
			logger.Error(err, "answering in Discord")
			return
		}
	}
}

// dialDiscord opens discordgo's gateway.
func dialDiscord(token string, handle func(Conn, Message)) (Conn, error) {
	dg, err := discordgo.New("Bot " + token)
	if err != nil {
		return nil, err
	}
	dg.Identify.Intents = discordgo.IntentGuilds | discordgo.IntentGuildMessages |
		discordgo.IntentDirectMessages | discordgo.IntentMessageContent
	conn := &discordConn{s: dg}
	dg.AddHandler(func(_ *discordgo.Session, mc *discordgo.MessageCreate) {
		if mc.Message == nil {
			return
		}
		m := Message{ID: mc.ID, ChannelID: mc.ChannelID, GuildID: mc.GuildID, Content: mc.Content}
		if mc.Author != nil {
			m.AuthorID, m.AuthorBot = mc.Author.ID, mc.Author.Bot
		}
		for _, u := range mc.Mentions {
			if u != nil {
				m.Mentions = append(m.Mentions, u.ID)
			}
		}
		handle(conn, m)
	})
	if err := dg.Open(); err != nil {
		return nil, err
	}
	return conn, nil
}

type discordConn struct{ s *discordgo.Session }

func (d *discordConn) Close() error { return d.s.Close() }

func (d *discordConn) BotID() string {
	if d.s.State != nil && d.s.State.User != nil {
		return d.s.State.User.ID
	}
	return ""
}

func (d *discordConn) Send(channelID, text string) error {
	_, err := d.s.ChannelMessageSend(channelID, text)
	return redact.Transport(err)
}

func (d *discordConn) Typing(channelID string) error { return d.s.ChannelTyping(channelID) }
