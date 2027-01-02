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

package tools

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
)

// Only an MCP source that asks for it names the turn, and it keeps the
// endpoint's own query.
func TestMCPEndpointNamesTheTurnWhenAsked(t *testing.T) {
	turn := TurnInfo{TurnID: "t 1"}
	plain := MCP{Endpoint: "https://kcp/clusters/c/apis/apps.ai.railgrid.ai/v1alpha1/mcp?x=1"}
	if got := plain.endpointFor(turn); got != plain.Endpoint {
		t.Errorf("unasked: %s", got)
	}
	named := plain
	named.NameTurn = true
	if got := named.endpointFor(turn); got != "https://kcp/clusters/c/apis/apps.ai.railgrid.ai/v1alpha1/mcp?turn=t+1&x=1" {
		t.Errorf("asked: %s", got)
	}
	if got := named.endpointFor(TurnInfo{}); got != plain.Endpoint {
		t.Errorf("no turn: %s", got)
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type bodyTracker struct {
	io.Reader
	closed atomic.Bool
}

func (b *bodyTracker) Close() error {
	b.closed.Store(true)
	return nil
}

func TestTurnAssertionTransport(t *testing.T) {
	var seenHeader string
	var signCalls int
	base := rtFunc(func(r *http.Request) (*http.Response, error) {
		seenHeader = r.Header.Get(turnauth.HeaderTurnAssertion)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	signer := func(context.Context) (string, error) {
		signCalls++
		return "signed-jwt", nil
	}

	// Default port normalization (:443 == implicit https, :80 == implicit http).
	rt := NewTurnAssertionTransport("HTTPS://HUB.EXAMPLE:443/clusters/c/mcp", signer, base)
	req, _ := http.NewRequest(http.MethodPost, "https://hub.example/clusters/c/mcp", nil)
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatalf("default port match failed: %v", err)
	}
	if seenHeader != "signed-jwt" || signCalls != 1 {
		t.Fatalf("got header=%q signCalls=%d, want signed-jwt and 1", seenHeader, signCalls)
	}

	// Origin mismatch strips pre-existing header and does not call signer.
	seenHeader = ""
	reqMismatch, _ := http.NewRequest(http.MethodPost, "https://other.example/mcp", nil)
	reqMismatch.Header.Set(turnauth.HeaderTurnAssertion, "spoofed")
	if _, err := rt.RoundTrip(reqMismatch); err != nil {
		t.Fatalf("origin mismatch failed: %v", err)
	}
	if seenHeader != "" || signCalls != 1 {
		t.Fatalf("origin mismatch leaked header=%q or called signer (calls=%d)", seenHeader, signCalls)
	}
	if reqMismatch.Header.Get(turnauth.HeaderTurnAssertion) != "spoofed" {
		t.Fatal("expected original request headers not to be mutated")
	}

	// Invalid target origin fails closed and closes body.
	invalidRT := NewTurnAssertionTransport("not-a-url", signer, base)
	tb := &bodyTracker{Reader: strings.NewReader("payload")}
	reqInvalid, _ := http.NewRequest(http.MethodPost, "https://hub.example/mcp", tb)
	if _, err := invalidRT.RoundTrip(reqInvalid); err == nil || !tb.closed.Load() {
		t.Fatalf("invalid origin: err=%v closed=%v, want error and closed body", err, tb.closed.Load())
	}

	// Signer error closes body and returns error.
	tb2 := &bodyTracker{Reader: strings.NewReader("payload")}
	errRT := NewTurnAssertionTransport("https://hub.example/mcp", func(context.Context) (string, error) {
		return "", errors.New("boom")
	}, base)
	reqErr, _ := http.NewRequest(http.MethodPost, "https://hub.example/mcp", tb2)
	if _, err := errRT.RoundTrip(reqErr); err == nil || !tb2.closed.Load() {
		t.Fatalf("signer error: err=%v closed=%v, want error and closed body", err, tb2.closed.Load())
	}

	// Empty/blank token closes body and fails closed.
	tb3 := &bodyTracker{Reader: strings.NewReader("payload")}
	emptyRT := NewTurnAssertionTransport("https://hub.example/mcp", func(context.Context) (string, error) {
		return "   ", nil
	}, base)
	reqEmpty, _ := http.NewRequest(http.MethodPost, "https://hub.example/mcp", tb3)
	if _, err := emptyRT.RoundTrip(reqEmpty); err == nil || !tb3.closed.Load() {
		t.Fatalf("empty token: err=%v closed=%v, want error and closed body", err, tb3.closed.Load())
	}

	// headerTransport skips X-Railgrid-Turn-Assertion and cannot override signed assertion.
	seenHeader = ""
	inner := NewTurnAssertionTransport("https://hub.example/mcp", signer, base)
	outer := headerTransport{
		headers: http.Header{turnauth.HeaderTurnAssertion: {"evil"}, "X-Custom": {"ok"}},
		scheme:  "https",
		host:    "hub.example",
		base:    inner,
	}
	reqHeader, _ := http.NewRequest(http.MethodPost, "https://hub.example/mcp", nil)
	if _, err := outer.RoundTrip(reqHeader); err != nil {
		t.Fatalf("headerTransport+turnAssertionTransport failed: %v", err)
	}
	if seenHeader != "signed-jwt" {
		t.Fatalf("headerTransport overwrote assertion: got %q, want signed-jwt", seenHeader)
	}
}
