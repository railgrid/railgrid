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

// Package channels talks to the chat services a Channel names: Send is the
// outbound half (a run's answer, an approval request, a test message), and
// inbound.go checks and reads what Telegram and Slack post to a Channel's
// inbound URL. credential.go reads a Channel's Secret, through whatever client
// the caller acts with.
package channels

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/agents/internal/redact"
)

// ErrChannelMisconfigured marks a permanent Channel configuration error (such
// as missing token/host/from, invalid webhook URL, unsupported channel type, or
// header control characters) that callers should not retry without fixing the
// Channel spec or credential.
var ErrChannelMisconfigured = errors.New("channel is misconfigured")

// Message is one outbound notification.
type Message struct {
	// Type is the channel type: "telegram", "slack", "smtp", or "discord".
	Type string
	// Token is the channel credential (bot token, OAuth token, or SMTP
	// password). Read from the connection Secret by the caller.
	Token string
	// Target is the destination: a Telegram chat id, Slack channel id, or an
	// email address.
	Target string
	// Config carries type-specific non-secret settings (e.g. smtp host/port/from).
	Config map[string]string
	// Subject optionally overrides the SMTP Subject header (config["subject"])
	// for this message without mutating Config.
	Subject string
	// Text is the message body.
	Text string
}

const defaultDeliveryTimeout = 15 * time.Second

var httpClient = &http.Client{
	Timeout: defaultDeliveryTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// DiscordAPI is Discord's REST API root; tests may override it.
var DiscordAPI = "https://discord.com/api/v10"

// SMTPSendMail sends an SMTP message honoring ctx cancellation and deadlines;
// tests may override it.
var SMTPSendMail = sendMailContext

// Send delivers m to its channel. Returns an error describing any delivery
// failure (surfaced to the user on a "test" send).
// messageLimit is the largest message one backend accepts. 0 means no practical
// limit (email), so the text is sent whole.
func messageLimit(typ string) int {
	switch typ {
	case "discord":
		return 2000
	case "telegram":
		return 4096
	case "slack":
		return 3000
	default:
		return 0
	}
}

// Send delivers text to a chat backend, splitting it across several messages
// when it exceeds what that backend accepts.
//
// Splitting rather than truncating: an agent's answer can run far past any chat
// limit — a research report is tens of thousands of characters — and cutting it
// at the limit silently discards almost all of the work, with nothing to tell the
// reader more existed. Parts go in order and stop at the first failure, so a
// partial delivery is still a prefix of the real answer rather than a mix.
func Send(ctx context.Context, m Message) error {
	typ := strings.TrimSpace(m.Type)
	for _, part := range Split(typ, m.Text) {
		if strings.TrimSpace(part) == "" {
			continue
		}
		one := m
		one.Text = part
		if err := sendOne(ctx, typ, one); err != nil {
			return err
		}
	}
	return nil
}

// Split cuts text into the messages a channel type accepts, the way Send
// does. It is for a caller that delivers on its own transport — the Discord
// gateway session replying to a command — but must honour the same limit.
func Split(typ, text string) []string {
	return chunkMessage(plainResourceCitations(text), messageLimit(strings.TrimSpace(typ)))
}

// resourceCitation matches a portal resource citation,
// [name](#resource=o_<12 hex>) (see resulttypes.CitationLinkPrefix).
var resourceCitation = regexp.MustCompile(`\[([^\]\n]{1,256})\]\(#resource=o_[0-9a-f]{12}\)`)

// plainResourceCitations keeps a cited name and drops its link: the
// reference only resolves inside the portal, so elsewhere it is noise.
func plainResourceCitations(text string) string {
	return resourceCitation.ReplaceAllString(text, "$1")
}

func sendOne(ctx context.Context, typ string, m Message) error {
	switch typ {
	case "telegram":
		return sendTelegram(ctx, m)
	case "slack":
		return sendSlack(ctx, m)
	case "smtp":
		return sendSMTP(ctx, m)
	case "discord":
		return sendDiscord(ctx, m)
	default:
		return fmt.Errorf("%w: channel type %q is not a messaging type", ErrChannelMisconfigured, m.Type)
	}
}

// sendDiscord delivers to Discord in one of two modes:
//   - Bot: Token is a bot token and Target is a channel id → REST message on
//     that channel (the mode gateway-bot chat replies use).
//   - Webhook: Target is an incoming-webhook URL → post directly (outbound
//     notify only, no token).
//
// Discord caps message content at 2000 chars; Send has already split the text
// into pieces that fit, so this posts exactly what it is given.
func sendDiscord(ctx context.Context, m Message) error {
	target := strings.TrimSpace(m.Target)
	if target == "" {
		return fmt.Errorf("%w: discord needs a bot token + channel id, or an incoming-webhook URL", ErrChannelMisconfigured)
	}
	body, _ := json.Marshal(map[string]string{"content": m.Text})

	var req *http.Request
	var err error
	if looksLikeURL(target) {
		if !isDiscordWebhookURL(target) {
			return fmt.Errorf("%w: discord webhook URL must use https://discord.com/api/webhooks/ or https://discordapp.com/api/webhooks/", ErrChannelMisconfigured)
		}
		// Webhook URL mode.
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	} else {
		// Bot mode: POST a message to the channel id as the bot.
		if m.Token == "" {
			return fmt.Errorf("%w: discord channel id needs a bot token", ErrChannelMisconfigured)
		}
		endpoint := strings.TrimSuffix(DiscordAPI, "/") + "/channels/" + url.PathEscape(target) + "/messages"
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if req != nil {
			req.Header.Set("Authorization", "Bot "+m.Token)
		}
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrChannelMisconfigured, scrubSecrets(redact.Transport(err), m.Token, webhookSecret(target)))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return scrubSecrets(redact.Transport(err), m.Token, webhookSecret(target))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("discord send: HTTP %d", resp.StatusCode)
	}
	return nil
}

func sendTelegram(ctx context.Context, m Message) error {
	target := strings.TrimSpace(m.Target)
	if m.Token == "" || target == "" {
		return fmt.Errorf("%w: telegram needs a bot token (secret) and a chat id (channel)", ErrChannelMisconfigured)
	}
	api := TelegramAPI + "/bot" + m.Token + "/sendMessage"
	body, _ := json.Marshal(map[string]any{"chat_id": target, "text": m.Text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrChannelMisconfigured, scrubSecrets(redact.Transport(err), m.Token))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return scrubSecrets(redact.Transport(err), m.Token)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("telegram sendMessage: HTTP %d", resp.StatusCode)
	}
	return nil
}

func sendSlack(ctx context.Context, m Message) error {
	// Two modes: an incoming-webhook URL (target is the URL) or the Web API
	// with a bot token + channel id.
	target := strings.TrimSpace(m.Target)
	if target == "" {
		return fmt.Errorf("%w: slack needs a bot token (secret) + channel id, or an incoming-webhook URL as the channel", ErrChannelMisconfigured)
	}
	if looksLikeURL(target) {
		if !isSlackWebhookURL(target) {
			return fmt.Errorf("%w: slack webhook URL must use https://hooks.slack.com/", ErrChannelMisconfigured)
		}
		body, _ := json.Marshal(map[string]string{"text": m.Text})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("%w: %v", ErrChannelMisconfigured, scrubSecrets(redact.Transport(err), target))
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			return scrubSecrets(redact.Transport(err), target)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("slack webhook: HTTP %d", resp.StatusCode)
		}
		return nil
	}
	if m.Token == "" {
		return fmt.Errorf("%w: slack needs a bot token (secret) + channel id, or an incoming-webhook URL as the channel", ErrChannelMisconfigured)
	}
	form := url.Values{"channel": {target}, "text": {m.Text}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://slack.com/api/chat.postMessage", strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrChannelMisconfigured, scrubSecrets(redact.Transport(err), m.Token))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+m.Token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return scrubSecrets(redact.Transport(err), m.Token)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&out)
	if !out.OK {
		if out.Error == "" && resp.StatusCode/100 != 2 {
			return fmt.Errorf("slack chat.postMessage: HTTP %d", resp.StatusCode)
		}
		return scrubSecrets(fmt.Errorf("slack chat.postMessage: %s", out.Error), m.Token)
	}
	return nil
}

func sendSMTP(ctx context.Context, m Message) error {
	host := strings.TrimSpace(m.Config["host"])
	port := strings.TrimSpace(m.Config["port"])
	from := strings.TrimSpace(m.Config["from"])
	user := strings.TrimSpace(m.Config["username"])
	target := strings.TrimSpace(m.Target)
	if host == "" || from == "" || target == "" {
		return fmt.Errorf("%w: smtp needs config host, from, and a recipient (channel)", ErrChannelMisconfigured)
	}
	if hasHeaderControlChars(host) || hasHeaderControlChars(port) {
		return fmt.Errorf("%w: smtp host and port must not contain control characters", ErrChannelMisconfigured)
	}
	if hasHeaderControlChars(from) || hasHeaderControlChars(target) {
		return fmt.Errorf("%w: smtp address must not contain control characters", ErrChannelMisconfigured)
	}
	subject := strings.TrimSpace(firstNonEmpty(m.Subject, firstNonEmpty(m.Config["subject"], "Message from your agent")))
	if hasHeaderControlChars(subject) {
		return fmt.Errorf("%w: smtp subject must not contain control characters", ErrChannelMisconfigured)
	}
	if port == "" {
		port = "587"
	}
	if user == "" {
		user = from
	}
	addr := net.JoinHostPort(host, port)
	msg := "From: " + from + "\r\nTo: " + target + "\r\nSubject: " + subject + "\r\n\r\n" + m.Text
	auth := smtp.PlainAuth("", user, m.Token, host)
	if err := SMTPSendMail(ctx, addr, auth, from, []string{target}, []byte(msg)); err != nil {
		var secrets []string
		if m.Token != "" {
			secrets = append(secrets,
				m.Token,
				base64.StdEncoding.EncodeToString([]byte(m.Token)),
				base64.StdEncoding.EncodeToString([]byte("\x00"+user+"\x00"+m.Token)),
			)
		}
		return scrubSecrets(redact.Transport(err), secrets...)
	}
	return nil
}

func sendMailContext(ctx context.Context, addr string, a smtp.Auth, from string, to []string, msg []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(defaultDeliveryTimeout)
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%w: invalid smtp address: %v", ErrChannelMisconfigured, err)
	}
	dialer := &net.Dialer{Timeout: defaultDeliveryTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return err
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return smtpConnErr(ctx, err)
	}
	defer func() { _ = c.Close() }()

	if err := c.Hello("localhost"); err != nil {
		return smtpConnErr(ctx, err)
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return smtpConnErr(ctx, err)
		}
	}
	if a != nil {
		if ok, _ := c.Extension("AUTH"); ok {
			if err := c.Auth(a); err != nil {
				return smtpConnErr(ctx, err)
			}
		}
	}
	if err := c.Mail(from); err != nil {
		return smtpConnErr(ctx, err)
	}
	for _, recipient := range to {
		if err := c.Rcpt(recipient); err != nil {
			return smtpConnErr(ctx, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return smtpConnErr(ctx, err)
	}
	if _, err := w.Write(msg); err != nil {
		_ = w.Close()
		return smtpConnErr(ctx, err)
	}
	if err := w.Close(); err != nil {
		return smtpConnErr(ctx, err)
	}
	if err := c.Quit(); err != nil {
		return smtpConnErr(ctx, err)
	}
	return nil
}

func smtpConnErr(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
	}
	return err
}

func looksLikeURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") || strings.Contains(s, "://")
}

func isDiscordWebhookURL(raw string) bool {
	if !strings.HasPrefix(raw, "https://discord.com/api/webhooks/") && !strings.HasPrefix(raw, "https://discordapp.com/api/webhooks/") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	if u.Host != "discord.com" && u.Host != "discordapp.com" {
		return false
	}
	if !strings.HasPrefix(u.Path, "/api/webhooks/") || strings.Contains(u.Path, "..") {
		return false
	}
	return len(strings.TrimPrefix(u.Path, "/api/webhooks/")) > 0
}

func isSlackWebhookURL(raw string) bool {
	if !strings.HasPrefix(raw, "https://hooks.slack.com/") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != "hooks.slack.com" {
		return false
	}
	if !strings.HasPrefix(u.Path, "/") || len(u.Path) <= 1 || strings.Contains(u.Path, "..") {
		return false
	}
	return true
}

func hasHeaderControlChars(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func webhookSecret(target string) string {
	if strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "http://") {
		return target
	}
	return ""
}

func scrubSecrets(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	redacted := msg
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		redacted = strings.ReplaceAll(redacted, secret, "[redacted]")
	}
	if redacted == msg {
		return err
	}
	return errors.New(redacted)
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
