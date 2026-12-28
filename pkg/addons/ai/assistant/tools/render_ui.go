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
	"fmt"
	"regexp"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

const (
	// RenderUIName renders an interactive HTML widget inline or in the Workbench.
	RenderUIName = "render_ui"
	// ReadUIName retrieves the latest HTML receipt of a rendered UI mock by id.
	ReadUIName = "read_ui"
	// MaxRenderUIHTMLBytes bounds the HTML payload persisted in a UIReceipt.
	MaxRenderUIHTMLBytes = 256 << 10

	maxUnparsedRenderUIArgBytes = 512
	renderUIRedactedNote        = "[rendered HTML omitted from history; call read_ui with id to inspect]"
)

// UILookup resolves the latest UIReceipt rendered in the current session by id.
type UILookup func(ctx context.Context, id string) (*UIReceipt, error)

var nonUISlugChars = regexp.MustCompile(`[^a-z0-9_-]+`)

func normalizeUIID(raw, fallbackTitle string) string {
	candidate := strings.ToLower(strings.TrimSpace(raw))
	if candidate == "" {
		candidate = strings.ToLower(strings.TrimSpace(fallbackTitle))
	}
	candidate = nonUISlugChars.ReplaceAllString(candidate, "-")
	candidate = strings.Trim(candidate, "-_")
	for len(candidate) > 0 && (candidate[0] < 'a' || candidate[0] > 'z') && (candidate[0] < '0' || candidate[0] > '9') {
		candidate = strings.TrimLeft(candidate, "-_")
	}
	if len(candidate) > 64 {
		candidate = strings.TrimRight(candidate[:64], "-_")
	}
	if candidate == "" {
		return "ui"
	}
	return candidate
}

func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == max {
			return strings.TrimSpace(s[:i])
		}
		count++
	}
	return s
}

func normalizeUIPlacement(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "inline") {
		return "inline"
	}
	return "workbench"
}

func redactUIHTMLJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return raw
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil || payload == nil {
		lower := strings.ToLower(trimmed)
		if len(trimmed) > maxUnparsedRenderUIArgBytes || strings.Contains(lower, `"html"`) || strings.Contains(lower, `\"html\"`) {
			stub, marshalErr := json.Marshal(map[string]string{"html": renderUIRedactedNote})
			if marshalErr == nil {
				return string(stub)
			}
			return `{"html":"[redacted]"}`
		}
		return raw
	}
	if !redactUIHTMLMap(payload) {
		return raw
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return raw
	}
	return string(out)
}

func redactUIHTMLMap(m map[string]any) bool {
	redacted := false
	for k, v := range m {
		if strings.EqualFold(k, "html") {
			if htmlVal, ok := v.(string); ok && strings.TrimSpace(htmlVal) != "" {
				m[k] = renderUIRedactedNote
				redacted = true
			}
			continue
		}
		if strings.EqualFold(k, "arguments") {
			switch typed := v.(type) {
			case map[string]any:
				if redactUIHTMLMap(typed) {
					redacted = true
				}
			case string:
				if strings.TrimSpace(typed) != "" {
					if redactedStr := redactUIHTMLJSON(typed); redactedStr != typed {
						m[k] = redactedStr
						redacted = true
					}
				}
			}
		}
	}
	return redacted
}

// RedactRenderUIArguments removes bulky raw HTML from render_ui arguments so
// later turns and tool-trace views retain id/title/placement without bloating
// the prompt or duplicating HTML payloads.
func RedactRenderUIArguments(raw string) string {
	return redactUIHTMLJSON(raw)
}

// RedactReadUIResult removes raw HTML from persisted read_ui tool results so
// subsequent turns and transcript replays retain metadata without re-injecting
// up to 256 KiB of HTML into every future model request.
func RedactReadUIResult(raw string) string {
	return redactUIHTMLJSON(raw)
}

// GenerativeUI returns a Source providing render_ui (and read_ui when lookup is non-nil).
func GenerativeUI(lookup UILookup) Source {
	toolDefs := []Tool{
		{
			Name: RenderUIName,
			Description: "Render a self-contained, interactive HTML/CSS/JS widget inline in chat or full-height as an interactive prototype mock in the Workbench. " +
				"Reuse the same `id` to update an existing mock in-place across iterations. Never paste raw HTML into your message reply.",
			Schema: json.RawMessage(`{
				"type": "object",
				"required": ["title", "html"],
				"properties": {
					"id": {
						"type": "string",
						"description": "Optional stable lowercase slug (e.g. checkout-flow) to update or replace an existing mock in place."
					},
					"title": {
						"type": "string",
						"description": "Short human title shown in the Workbench tab and inline card header."
					},
					"placement": {
						"type": "string",
						"enum": ["workbench", "inline"],
						"description": "Defaults to 'workbench'. Use 'workbench' (clickable card in chat that opens full-height in the Workbench side pane) for forms, hi-fi app mocks, multi-tab dashboards, wide tables, or anything >450px tall. Use 'inline' ONLY for compact single-purpose visuals <=450px tall with at most one compact control row."
					},
					"html": {
						"type": "string",
						"description": "Self-contained HTML document or fragment using inline CSS/JS and semantic host theme variables (no external CDNs)."
					},
					"summary": {
						"type": "string",
						"description": "Concise 1-3 sentence description of what the UI mockup displays and its key interactive capabilities (shown on the clickable chat artifact card for workbench mocks)."
					}
				}
			}`),
			Effect:   assistant.ToolRead,
			Approval: ApprovalNever,
			Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					ID        string `json:"id"`
					Title     string `json:"title"`
					Placement string `json:"placement"`
					HTML      string `json:"html"`
					Summary   string `json:"summary"`
				}
				if err := json.Unmarshal(raw, &args); err != nil {
					return "", fmt.Errorf("arguments: %w", err)
				}
				title := clipRunes(strings.TrimSpace(args.Title), 120)
				if title == "" {
					return "", errors.New("title is required")
				}
				html := strings.TrimSpace(args.HTML)
				if html == "" {
					return "", errors.New("html is required")
				}
				if len(html) > MaxRenderUIHTMLBytes {
					return "", fmt.Errorf("html exceeds maximum size (%d bytes > %d bytes)", len(html), MaxRenderUIHTMLBytes)
				}
				id := normalizeUIID(args.ID, title)
				placement := normalizeUIPlacement(args.Placement)
				summary := clipRunes(strings.TrimSpace(args.Summary), 400)
				Record(ctx, Receipt{
					UI: &UIReceipt{
						ID:        id,
						Title:     title,
						Placement: placement,
						Summary:   summary,
						HTML:      html,
					},
				})
				return fmt.Sprintf("Rendered interactive UI %q (id=%s, placement=%s, %d bytes). The user can now interact with it directly in Railgrid. Do not paste the raw HTML into your reply.", title, id, placement, len(html)), nil
			},
		},
	}

	if lookup != nil {
		toolDefs = append(toolDefs, readUITool(lookup))
	}

	return Static(toolDefs...)
}

// ReadUI returns a read-only Source providing only read_ui (for delegated runs
// that should inspect parent UI mocks without exposing render_ui).
func ReadUI(lookup UILookup) Source {
	if lookup == nil {
		return Static()
	}
	return Static(readUITool(lookup))
}

func readUITool(lookup UILookup) Tool {
	return Tool{
		Name:        ReadUIName,
		Description: "Inspect the exact HTML and metadata of a UI mock or widget previously rendered in this conversation via render_ui.",
		Schema: json.RawMessage(`{
			"type": "object",
			"required": ["id"],
			"properties": {
				"id": {
					"type": "string",
					"description": "Identifier of the previously rendered UI widget or mock."
				}
			}
		}`),
		Effect:   assistant.ToolRead,
		Approval: ApprovalNever,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
			id := normalizeUIID(args.ID, "")
			if strings.TrimSpace(args.ID) == "" {
				return "", errors.New("id is required")
			}
			receipt, err := lookup(ctx, id)
			if err != nil {
				return "", err
			}
			if receipt == nil {
				return "", fmt.Errorf("no rendered UI found for id %q in this conversation", id)
			}
			encoded, err := json.Marshal(receipt)
			if err != nil {
				return "", err
			}
			return string(encoded), nil
		},
	}
}
