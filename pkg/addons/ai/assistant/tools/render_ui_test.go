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
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestGenerativeUITools(t *testing.T) {
	ctx := context.Background()

	t.Run("render_ui validates inputs, normalizes id/placement, and records UIReceipt", func(t *testing.T) {
		receipts := NewReceipts()
		runCtx := WithReceipts(WithCall(ctx, Call{ID: "call-1", Name: RenderUIName}), receipts)

		set, err := GenerativeUI(nil).Open(ctx, TurnInfo{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if len(set.Tools) != 1 || set.Tools[0].Name != RenderUIName {
			t.Fatalf("expected only render_ui when lookup is nil, got %+v", set.Tools)
		}
		renderTool := set.Tools[0]

		if _, err := renderTool.Exec(runCtx, json.RawMessage(`{"title":"Missing HTML"}`)); err == nil {
			t.Fatal("expected error when html is missing")
		}
		if _, err := renderTool.Exec(runCtx, json.RawMessage(`{"html":"<div>hi</div>"}`)); err == nil {
			t.Fatal("expected error when title is missing")
		}
		tooBig := strings.Repeat("a", MaxRenderUIHTMLBytes+1)
		if _, err := renderTool.Exec(runCtx, json.RawMessage(`{"title":"Too Big","html":"`+tooBig+`"}`)); err == nil {
			t.Fatal("expected size cap error")
		}

		out, err := renderTool.Exec(runCtx, json.RawMessage(`{
			"title": "Checkout Flow Prototype",
			"placement": "WorkBench",
			"summary": "Multi-step payment mock",
			"html": "<div>Hello</div>"
		}`))
		if err != nil {
			t.Fatalf("render_ui failed: %v", err)
		}
		if !strings.Contains(out, `id=checkout-flow-prototype`) || !strings.Contains(out, `placement=workbench`) {
			t.Fatalf("unexpected render_ui result: %q", out)
		}
		if strings.Contains(out, `<div>Hello</div>`) {
			t.Fatalf("render_ui result must not echo raw html: %q", out)
		}

		rec, ok := receipts.Take("call-1")
		if !ok || rec.UI == nil {
			t.Fatalf("expected UIReceipt to be recorded, got ok=%v rec=%+v", ok, rec)
		}
		if rec.UI.ID != "checkout-flow-prototype" || rec.UI.Placement != "workbench" || rec.UI.HTML != "<div>Hello</div>" {
			t.Fatalf("unexpected UIReceipt: %+v", rec.UI)
		}

		// Omitted placement defaults to workbench; explicit "inline" normalizes to inline.
		defaultOut, err := renderTool.Exec(runCtx, json.RawMessage(`{"title":"Sample Form Mock","html":"<form/>"}`))
		if err != nil {
			t.Fatalf("default placement render_ui failed: %v", err)
		}
		if !strings.Contains(defaultOut, `placement=workbench`) {
			t.Fatalf("expected omitted placement to default to workbench, got %q", defaultOut)
		}
		inlineOut, err := renderTool.Exec(runCtx, json.RawMessage(`{"title":"Mini Chart","placement":"InLiNe","html":"<svg/>"}`))
		if err != nil {
			t.Fatalf("inline placement render_ui failed: %v", err)
		}
		if !strings.Contains(inlineOut, `placement=inline`) {
			t.Fatalf("expected explicit inline placement to normalize to inline, got %q", inlineOut)
		}
	})

	t.Run("read_ui resolves stored mock by normalized id and errors cleanly when missing", func(t *testing.T) {
		stored := &UIReceipt{
			ID:        "pricing-widget",
			Title:     "Pricing Tier Card",
			Placement: "inline",
			HTML:      "<div>Pricing</div>",
		}
		set, err := GenerativeUI(func(_ context.Context, id string) (*UIReceipt, error) {
			if id == stored.ID {
				return stored, nil
			}
			return nil, nil
		}).Open(ctx, TurnInfo{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if len(set.Tools) != 2 || set.Tools[1].Name != ReadUIName {
			t.Fatalf("expected render_ui + read_ui tools, got %+v", set.Tools)
		}
		readTool := set.Tools[1]

		res, err := readTool.Exec(ctx, json.RawMessage(`{"id":"Pricing Widget"}`))
		if err != nil {
			t.Fatalf("read_ui failed: %v", err)
		}
		var got UIReceipt
		if err := json.Unmarshal([]byte(res), &got); err != nil {
			t.Fatalf("unmarshal read_ui result: %v", err)
		}
		if got.ID != stored.ID || got.HTML != stored.HTML {
			t.Fatalf("unexpected read_ui receipt: %+v", got)
		}

		if _, err := readTool.Exec(ctx, json.RawMessage(`{"id":"missing-id"}`)); err == nil {
			t.Fatal("expected error for missing UI id")
		}

		setErr, _ := GenerativeUI(func(context.Context, string) (*UIReceipt, error) {
			return nil, errors.New("store unavailable")
		}).Open(ctx, TurnInfo{})
		if _, err := setErr.Tools[1].Exec(ctx, json.RawMessage(`{"id":"pricing-widget"}`)); err == nil {
			t.Fatal("expected lookup error to propagate")
		}
	})

	t.Run("RedactRenderUIArguments omits raw html while preserving metadata", func(t *testing.T) {
		redacted := RedactRenderUIArguments(`{"id":"hero","title":"Hero","placement":"workbench","html":"<html><body>Big HTML</body></html>"}`)
		if strings.Contains(redacted, "Big HTML") {
			t.Fatalf("expected raw html to be redacted, got %s", redacted)
		}
		var parsed map[string]string
		if err := json.Unmarshal([]byte(redacted), &parsed); err != nil {
			t.Fatalf("unmarshal redacted args: %v", err)
		}
		if parsed["id"] != "hero" || parsed["title"] != "Hero" || parsed["placement"] != "workbench" {
			t.Fatalf("metadata lost during redaction: %+v", parsed)
		}

		// Truncated / malformed JSON containing raw HTML or oversized unparsed args must still redact.
		truncated := `{"id":"cut","title":"Cut","html":"<html><body>TRUNCATED_RAW_HTML`
		redactedTruncated := RedactRenderUIArguments(truncated)
		if strings.Contains(redactedTruncated, "TRUNCATED_RAW_HTML") {
			t.Fatalf("expected truncated malformed render_ui JSON to redact HTML, got %s", redactedTruncated)
		}
		oversized := strings.Repeat("x", maxUnparsedRenderUIArgBytes+10)
		if redactedOver := RedactRenderUIArguments(oversized); strings.Contains(redactedOver, oversized) {
			t.Fatalf("expected oversized unparsed render_ui payload to redact, got %s", redactedOver)
		}

		// RedactReadUIResult omits raw HTML while preserving receipt metadata.
		readJSON := `{"id":"checkout","title":"Checkout Flow","placement":"workbench","summary":"Payment mock","html":"<html><body>SECRET_READ_HTML</body></html>"}`
		redactedRead := RedactReadUIResult(readJSON)
		if strings.Contains(redactedRead, "SECRET_READ_HTML") {
			t.Fatalf("expected read_ui HTML redacted, got %s", redactedRead)
		}
		var readMeta map[string]string
		if err := json.Unmarshal([]byte(redactedRead), &readMeta); err != nil {
			t.Fatalf("unmarshal redacted read_ui result: %v", err)
		}
		if readMeta["id"] != "checkout" || readMeta["title"] != "Checkout Flow" || readMeta["placement"] != "workbench" || readMeta["summary"] != "Payment mock" {
			t.Fatalf("expected read_ui metadata preserved, got %+v", readMeta)
		}

		// Nested MCP envelope (Codex) redacts arguments.html while preserving envelope metadata.
		nestedJSON := `{"server":"platform","tool":"render_ui","arguments":{"id":"demo","title":"Demo","html":"<div>secret</div>"}}`
		redactedNested := RedactRenderUIArguments(nestedJSON)
		if strings.Contains(redactedNested, "<div>secret</div>") {
			t.Fatalf("expected nested MCP html redacted, got %s", redactedNested)
		}
		var nestedParsed struct {
			Server    string            `json:"server"`
			Tool      string            `json:"tool"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(redactedNested), &nestedParsed); err != nil {
			t.Fatalf("unmarshal nested redacted args: %v", err)
		}
		if nestedParsed.Server != "platform" || nestedParsed.Tool != "render_ui" || nestedParsed.Arguments["id"] != "demo" || nestedParsed.Arguments["title"] != "Demo" {
			t.Fatalf("expected nested MCP metadata preserved, got %+v", nestedParsed)
		}

		// Stringified JSON inside nested arguments must also redact HTML while preserving metadata.
		stringifiedNested := `{"server":"platform","tool":"render_ui","arguments":"{\"id\":\"str\",\"title\":\"Str\",\"html\":\"<div>secret-str</div>\"}"}`
		redactedStringified := RedactRenderUIArguments(stringifiedNested)
		if strings.Contains(redactedStringified, "secret-str") {
			t.Fatalf("expected stringified nested arguments.html redacted, got %s", redactedStringified)
		}
		if !strings.Contains(redactedStringified, `"id":"str"`) && !strings.Contains(redactedStringified, `\"id\":\"str\"`) {
			t.Fatalf("expected metadata preserved in stringified nested arguments, got %s", redactedStringified)
		}

		// Uppercase HTML key bypass.
		upperHTML := `{"id":"u","title":"Upper","HTML":"<div>secret-upper</div>"}`
		if got := RedactRenderUIArguments(upperHTML); strings.Contains(got, "secret-upper") {
			t.Fatalf("expected uppercase HTML key redacted, got %s", got)
		}

		// Double-nested arguments map bypass.
		doubleNested := `{"arguments":{"arguments":{"id":"dn","html":"<div>secret-dn</div>"}}}`
		if got := RedactRenderUIArguments(doubleNested); strings.Contains(got, "secret-dn") {
			t.Fatalf("expected double-nested arguments.arguments.html redacted, got %s", got)
		}

		// Small escaped double-encoded JSON string bypass.
		smallEscaped := `"{\"id\":\"esc\",\"html\":\"<div>secret-esc</div>\"}"`
		if got := RedactRenderUIArguments(smallEscaped); strings.Contains(got, "secret-esc") {
			t.Fatalf("expected small escaped html JSON redacted, got %s", got)
		}
	})
}
