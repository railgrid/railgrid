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

// Package notifications dispatches signed lifecycle event webhooks (starting
// with member.invited) to an external notification service such as Railgrid
// Cloud's mailer. Delivery is asynchronous and best-effort so webhook outages
// never block or fail API mutations.
package notifications

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"k8s.io/klog/v2"
)

const (
	// EventMemberInvited is emitted when a pending email invitation is created
	// or explicitly resent.
	EventMemberInvited = "member.invited"

	// HeaderSignature carries the replay-resistant HMAC signature:
	// "t=<unix>,v1=<hex-hmac-sha256(t + '.' + body)>".
	HeaderSignature = "X-Railgrid-Signature"
	// HeaderEvent carries the event type (e.g. "member.invited").
	HeaderEvent = "X-Railgrid-Event"
	// HeaderDelivery carries the unique event ID for downstream deduplication.
	HeaderDelivery = "X-Railgrid-Delivery"

	// WebhookSecretEnv is the fallback environment variable for the signing secret
	// when --notification-webhook-secret-file is not set.
	WebhookSecretEnv = "RAILGRID_NOTIFICATION_WEBHOOK_SECRET"

	queueSize            = 256
	workerCount          = 4
	requestTimeout       = 10 * time.Second
	shutdownDrainTimeout = 5 * time.Second
	maxAttempts          = 3
)

var defaultBackoff = []time.Duration{500 * time.Millisecond, 2 * time.Second}

// Config configures the hub's optional outbound notification webhook.
type Config struct {
	// WebhookURL is the HTTP(S) endpoint receiving signed event envelopes.
	WebhookURL string
	// WebhookSecretFile is a path to a file containing the HMAC signing secret.
	WebhookSecretFile string
	// WebhookSecret is the HMAC signing secret (typically read from WebhookSecretEnv).
	WebhookSecret string
}

// ValidateWebhookURL checks that raw is a valid http(s) webhook URL with a
// non-empty hostname and without whitespace, userinfo, or fragment. Error
// messages never echo raw credentials or query parameters.
func ValidateWebhookURL(raw string) error {
	urlStr := strings.TrimSpace(raw)
	if urlStr == "" {
		return errors.New("webhook URL must not be empty")
	}
	if strings.IndexFunc(urlStr, unicode.IsSpace) >= 0 {
		return errors.New("webhook URL must not contain whitespace")
	}
	u, err := url.Parse(urlStr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("webhook URL must be an http(s) URL with a valid host")
	}
	if u.User != nil {
		return errors.New("webhook URL must not contain userinfo")
	}
	if u.Fragment != "" {
		return errors.New("webhook URL must not contain a fragment")
	}
	return nil
}

// Validate checks that Config is either completely unset or fully configured
// with a valid HTTP(S) URL and a signing secret source.
func (c Config) Validate() error {
	urlStr := strings.TrimSpace(c.WebhookURL)
	secretFile := strings.TrimSpace(c.WebhookSecretFile)
	secret := strings.TrimSpace(c.WebhookSecret)
	if urlStr == "" {
		if secretFile != "" {
			return errors.New("--notification-webhook-secret-file is set without --notification-webhook-url")
		}
		if secret != "" {
			return errors.New(WebhookSecretEnv + " is set without --notification-webhook-url")
		}
		return nil
	}
	if err := ValidateWebhookURL(urlStr); err != nil {
		return fmt.Errorf("--notification-webhook-url: %w", err)
	}
	if secretFile == "" && secret == "" {
		return errors.New("--notification-webhook-url requires --notification-webhook-secret-file or " + WebhookSecretEnv)
	}
	return nil
}

// ResolveSecret loads the trimmed signing secret from file or memory.
func (c Config) ResolveSecret() (string, error) {
	if path := strings.TrimSpace(c.WebhookSecretFile); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("reading notification webhook secret file: %w", err)
		}
		s := strings.TrimSpace(string(data))
		if s == "" {
			return "", errors.New("notification webhook secret file is empty")
		}
		return s, nil
	}
	s := strings.TrimSpace(c.WebhookSecret)
	if s == "" {
		return "", errors.New("notification webhook secret is empty")
	}
	return s, nil
}

// Event is the versioned envelope posted to the notification webhook.
type Event struct {
	ID         string    `json:"id"`
	Type       string    `json:"type"`
	OccurredAt time.Time `json:"occurredAt"`
	Data       any       `json:"data"`
}

// NamedRef identifies an organization or workspace by UUID and display name.
type NamedRef struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

// ActorRef identifies who initiated an event.
type ActorRef struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// MemberInvitedData is the payload for EventMemberInvited.
type MemberInvitedData struct {
	Email        string    `json:"email"`
	Role         string    `json:"role"`
	Organization NamedRef  `json:"organization"`
	Workspace    *NamedRef `json:"workspace,omitempty"`
	InvitedBy    ActorRef  `json:"invitedBy"`
	JoinURL      string    `json:"joinUrl"`
	ExpiresAt    time.Time `json:"expiresAt"`
	Resend       bool      `json:"resend"`
}

// SanitizedURL returns WebhookURL with query strings and fragments stripped
// so secret query parameters are never written to logs.
func (c Config) SanitizedURL() string {
	return sanitizeURLString(strings.TrimSpace(c.WebhookURL))
}

func sanitizeURLString(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

func sanitizeDeliveryErr(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Sprintf("%s %s: %v", urlErr.Op, sanitizeURLString(urlErr.URL), urlErr.Err)
	}
	return err.Error()
}

// Sign computes the X-Railgrid-Signature header value for body at unix ts.
func Sign(secret []byte, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprintf(mac, "%d.", ts)
	mac.Write(body)
	return fmt.Sprintf("t=%d,v1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

// Dispatcher queues and delivers signed webhook events asynchronously.
type Dispatcher struct {
	url     string
	secret  []byte
	client  *http.Client
	queue   chan Event
	now     func() time.Time
	backoff []time.Duration
}

// NewDispatcher validates cfg and returns a Dispatcher, or (nil, nil) when no
// webhook URL is configured.
func NewDispatcher(cfg Config, httpClient *http.Client) (*Dispatcher, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.WebhookURL) == "" {
		return nil, nil
	}
	secret, err := cfg.ResolveSecret()
	if err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: requestTimeout,
			// Never follow redirects: a 307/308 would replay the signed body,
			// recipient emails, and /join/<token> link to an unintended host,
			// and 301/302/303 could pivot into internal endpoints (SSRF).
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Dispatcher{
		url:     strings.TrimSpace(cfg.WebhookURL),
		secret:  []byte(secret),
		client:  httpClient,
		queue:   make(chan Event, queueSize),
		now:     time.Now,
		backoff: defaultBackoff,
	}, nil
}

// Enabled reports whether webhook delivery is active. Safe on a nil receiver.
func (d *Dispatcher) Enabled() bool {
	return d != nil
}

// Emit enqueues an event without blocking. Returns false if the dispatcher is
// disabled or the queue is full.
func (d *Dispatcher) Emit(e Event) bool {
	if d == nil {
		return false
	}
	if e.ID == "" {
		e.ID = uuid.NewString()
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = d.now().UTC()
	}
	select {
	case d.queue <- e:
		return true
	default:
		klog.Warningf("notification webhook queue full; dropping event type=%s id=%s", e.Type, e.ID)
		return false
	}
}

// Run drains queued events across a small worker pool until ctx is canceled,
// then performs a bounded best-effort drain so already-queued invites are not
// silently dropped on rollout.
func (d *Dispatcher) Run(ctx context.Context) {
	if d == nil {
		return
	}
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			drain := func(first *Event) {
				drainCtx, cancel := context.WithTimeout(context.Background(), shutdownDrainTimeout)
				defer cancel()
				if first != nil {
					d.deliver(drainCtx, *first)
				}
				for {
					if drainCtx.Err() != nil {
						return
					}
					select {
					case e := <-d.queue:
						d.deliver(drainCtx, e)
					default:
						return
					}
				}
			}
			for {
				if ctx.Err() != nil {
					drain(nil)
					return
				}
				select {
				case <-ctx.Done():
					drain(nil)
					return
				case e := <-d.queue:
					if ctx.Err() != nil {
						drain(&e)
						return
					}
					d.deliver(ctx, e)
				}
			}
		}()
	}
	wg.Wait()
}

func (d *Dispatcher) deliver(ctx context.Context, e Event) {
	body, err := json.Marshal(e)
	if err != nil {
		klog.Warningf("failed to marshal notification event type=%s id=%s: %v", e.Type, e.ID, err)
		return
	}
	for attempt := range maxAttempts {
		retryable, err := d.postOnce(ctx, e, body)
		if err == nil {
			return
		}
		if !retryable || attempt == maxAttempts-1 {
			klog.Warningf("notification webhook delivery failed type=%s id=%s attempts=%d: %s", e.Type, e.ID, attempt+1, sanitizeDeliveryErr(err))
			return
		}
		delay := time.Second
		if attempt < len(d.backoff) {
			delay = d.backoff[attempt]
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (d *Dispatcher) postOnce(ctx context.Context, e Event, body []byte) (retryable bool, err error) {
	timeout := requestTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem < timeout {
			if rem <= 0 {
				return false, context.DeadlineExceeded
			}
			timeout = rem
		}
	}
	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, d.url, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	ts := d.now().Unix()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "railgrid-hub")
	req.Header.Set(HeaderEvent, e.Type)
	req.Header.Set(HeaderDelivery, e.ID)
	req.Header.Set(HeaderSignature, Sign(d.secret, ts, body))

	resp, err := d.client.Do(req)
	if err != nil {
		return true, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, nil
	}
	retryable = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	return retryable, fmt.Errorf("unexpected status %d", resp.StatusCode)
}
