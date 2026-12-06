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

package channels

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/agents/internal/redact"
)

// The proof a chat service sends with each delivery, beyond the URL's token:
// the URL is shown in the portal, so it alone is not authentication.
var (
	ErrNoSecret         = errors.New("the channel has no verification secret")
	ErrSignatureStale   = errors.New("the request timestamp is missing or outside the allowed window")
	ErrSignatureInvalid = errors.New("the request signature does not verify")
)

// slackMaxSkew is how far a Slack request's timestamp may be from now.
const slackMaxSkew = 5 * time.Minute

// Inbound is the one message a delivery carries: its text, the chat it came
// from and the service's id for the delivery, which de-duplicates
// redeliveries. Empty Text is nothing to do (a bot's message, an edit, a
// join).
type Inbound struct {
	Text string
	Chat string
	ID   string
	// Sender is who wrote it, as the service names them: a label for what
	// they decided (an approval answered from the chat), never a credential.
	Sender string
}

// VerifyTelegram checks the X-Telegram-Bot-Api-Secret-Token header Telegram
// sends with every update once the webhook was registered with secret.
func VerifyTelegram(secret string, r *http.Request) error {
	if strings.TrimSpace(secret) == "" {
		return ErrNoSecret
	}
	if !hmac.Equal([]byte(secret), []byte(strings.TrimSpace(r.Header.Get("X-Telegram-Bot-Api-Secret-Token")))) {
		return ErrSignatureInvalid
	}
	return nil
}

// SlackSignature is Slack's v0 request signature over the raw body.
func SlackSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifySlack checks X-Slack-Request-Timestamp and X-Slack-Signature against
// the app's signing secret. The timestamp is bound first, so a captured
// request cannot be replayed after the window.
func VerifySlack(secret string, r *http.Request, body []byte, now time.Time) error {
	if strings.TrimSpace(secret) == "" {
		return ErrNoSecret
	}
	timestamp := strings.TrimSpace(r.Header.Get("X-Slack-Request-Timestamp"))
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return ErrSignatureStale
	}
	if d := now.Sub(time.Unix(ts, 0)); d > slackMaxSkew || d < -slackMaxSkew {
		return ErrSignatureStale
	}
	if !hmac.Equal([]byte(SlackSignature(secret, timestamp, body)), []byte(strings.TrimSpace(r.Header.Get("X-Slack-Signature")))) {
		return ErrSignatureInvalid
	}
	return nil
}

// ParseTelegram reads the message of a Telegram update. update_id is unique
// per bot, so it is the delivery's id.
func ParseTelegram(body []byte) Inbound {
	var upd struct {
		UpdateID int64 `json:"update_id"`
		Message  struct {
			Text string `json:"text"`
			Chat struct {
				ID int64 `json:"id"`
			} `json:"chat"`
			From struct {
				ID       int64  `json:"id"`
				IsBot    bool   `json:"is_bot"`
				Username string `json:"username"`
			} `json:"from"`
		} `json:"message"`
	}
	if json.Unmarshal(body, &upd) != nil || upd.Message.From.IsBot || upd.Message.Text == "" {
		return Inbound{}
	}
	id := ""
	if upd.UpdateID != 0 {
		id = strconv.FormatInt(upd.UpdateID, 10)
	}
	sender := upd.Message.From.Username
	if sender == "" && upd.Message.From.ID != 0 {
		sender = strconv.FormatInt(upd.Message.From.ID, 10)
	}
	return Inbound{Text: upd.Message.Text, Chat: strconv.FormatInt(upd.Message.Chat.ID, 10), ID: id, Sender: sender}
}

// SlackChallenge is the challenge of Slack's URL verification handshake, or
// "" for any other event.
func SlackChallenge(body []byte) string {
	var probe struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}
	if json.Unmarshal(body, &probe) != nil || probe.Type != "url_verification" {
		return ""
	}
	return probe.Challenge
}

// ParseSlack reads the message of a Slack Events API callback, ignoring bot
// messages (the agent's own replies among them). The envelope's event_id is
// stable across Slack's retries.
func ParseSlack(body []byte) Inbound {
	var evt struct {
		Type    string `json:"type"`
		EventID string `json:"event_id"`
		Event   struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			BotID   string `json:"bot_id"`
			User    string `json:"user"`
			Text    string `json:"text"`
			Channel string `json:"channel"`
			TS      string `json:"ts"`
		} `json:"event"`
	}
	if json.Unmarshal(body, &evt) != nil {
		return Inbound{}
	}
	e := evt.Event
	if evt.Type != "event_callback" || e.Type != "message" || e.BotID != "" || e.Subtype != "" || e.Text == "" {
		return Inbound{}
	}
	id := evt.EventID
	if id == "" && e.TS != "" {
		id = e.TS + "@" + e.Channel
	}
	return Inbound{Text: e.Text, Chat: e.Channel, ID: id, Sender: e.User}
}

// TelegramAPI is Telegram's Bot API root; tests point it elsewhere.
var TelegramAPI = "https://api.telegram.org"

// ErrTelegramUnauthorized is a bot token Telegram no longer takes: the bot's
// webhook cannot be changed with it, and there is nothing it could undo.
var ErrTelegramUnauthorized = errors.New("telegram refused the bot token")

// SetTelegramWebhook points a bot's updates at url, with secret as the token
// Telegram sends back on each one.
func SetTelegramWebhook(ctx context.Context, botToken, url, secret string) error {
	return telegramCall(ctx, botToken, "setWebhook", map[string]any{
		"url":             url,
		"secret_token":    secret,
		"allowed_updates": []string{"message"},
	})
}

// DeleteTelegramWebhook stops a bot's updates going to a webhook: what a
// channel that no longer receives, or is deleted, undoes.
func DeleteTelegramWebhook(ctx context.Context, botToken string) error {
	return telegramCall(ctx, botToken, "deleteWebhook", map[string]any{})
}

func telegramCall(ctx context.Context, botToken, method string, args map[string]any) error {
	body, _ := json.Marshal(args)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, TelegramAPI+"/bot"+botToken+"/"+method, bytes.NewReader(body))
	if err != nil {
		return redact.Transport(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return redact.Transport(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound {
		// Telegram answers 404 for a token that names no bot.
		return fmt.Errorf("%w: telegram %s: HTTP %d %s", ErrTelegramUnauthorized, method, resp.StatusCode, out.Description)
	}
	if resp.StatusCode/100 != 2 || !out.OK {
		return fmt.Errorf("telegram %s: HTTP %d %s", method, resp.StatusCode, out.Description)
	}
	return nil
}
