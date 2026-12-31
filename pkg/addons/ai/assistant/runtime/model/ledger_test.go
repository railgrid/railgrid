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

package model

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func TestBuildCompactionLedgerExtractsAllSections(t *testing.T) {
	msgs := []runtime.Message{
		{Role: runtime.RoleUser, Content: "refactor pkg"},
		// Direct read + spill handle.
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{
			{ID: "c1", Name: "read_file", Arguments: `{"path":"pkg/a.go"}`},
			{ID: "c2", Name: "view_file", Arguments: `{"file_path":"pkg/b.go"}`},
		}},
		{Role: runtime.RoleTool, ToolCallID: "c1", Name: "read_file", Content: "output spilled to toolout-alpha_1"},
		{Role: runtime.RoleTool, ToolCallID: "c2", Name: "view_file", Content: "contents of b.go"},
		// Deferred call_tool: edit pkg/a.go (promotes from read to modified) and read pkg/c.go.
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{
			{ID: "c3", Name: "call_tool", Arguments: `{"name":"code__edit_file","arguments":{"filePath":"pkg/a.go"}}`},
			{ID: "c4", Name: "call_tool", Arguments: `{"name":"code__get_file","arguments":{"path":"pkg/c.go"}}`},
			{ID: "c5", Name: "call_tool", Arguments: `{"name":"code__delete_file","arguments":{"path":"pkg/failed.go"}}`},
		}},
		{Role: runtime.RoleTool, ToolCallID: "c3", Name: "call_tool", Content: "edited ok (see toolout-beta-2)"},
		{Role: runtime.RoleTool, ToolCallID: "c4", Name: "call_tool", Content: "ok"},
		// Failed call_tool must NOT record deferred tool or modified file.
		{Role: runtime.RoleTool, ToolCallID: "c5", Name: "call_tool", Content: "error: permission denied"},
	}

	ledger, stats := buildCompactionLedgerWithStats(msgs)
	if !strings.HasPrefix(ledger, compactionLedgerHeader) {
		t.Fatalf("missing header: %q", ledger)
	}
	if !strings.Contains(ledger, "read_chat_attachment") {
		t.Fatalf("expected read_chat_attachment hint in ledger:\n%s", ledger)
	}
	if stats.spillHandles != 2 || stats.filesModified != 1 || stats.filesRead != 2 || stats.deferredTools != 2 {
		t.Fatalf("unexpected stats %+v\nledger:\n%s", stats, ledger)
	}

	// Most recent first ordering: toolout-beta-2 before toolout-alpha_1; pkg/c.go before pkg/b.go.
	if strings.Index(ledger, "toolout-beta-2") > strings.Index(ledger, "toolout-alpha_1") {
		t.Errorf("expected toolout-beta-2 before toolout-alpha_1:\n%s", ledger)
	}
	if strings.Index(ledger, "pkg/c.go") > strings.Index(ledger, "pkg/b.go") {
		t.Errorf("expected pkg/c.go before pkg/b.go:\n%s", ledger)
	}

	// pkg/a.go was both read and modified -> must appear only under modified, not read.
	parsed := parsePriorLedger(ledger)
	if strings.Join(parsed.modified, ",") != "pkg/a.go" {
		t.Errorf("modified = %v, want [pkg/a.go]", parsed.modified)
	}
	if strings.Join(parsed.read, ",") != "pkg/c.go,pkg/b.go" {
		t.Errorf("read = %v, want [pkg/c.go pkg/b.go]", parsed.read)
	}
	if strings.Join(parsed.deferred, ",") != "code__get_file,code__edit_file" {
		t.Errorf("deferred = %v, want [code__get_file code__edit_file]", parsed.deferred)
	}
	if strings.Contains(ledger, "pkg/failed.go") || strings.Contains(ledger, "code__delete_file") {
		t.Errorf("failed tool call leaked into ledger:\n%s", ledger)
	}
}

func TestCompactionLedgerSurvivesChainedCompactionsWithoutDuplicates(t *testing.T) {
	var runs atomic.Int32
	large := strings.Repeat("body ", 450)
	ts := ledgered(t,
		tool("read_file", assistant.ToolRead, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			return "spilled: toolout-first111 " + large, nil
		}),
		tool("write_file", assistant.ToolWrite, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			return "wrote " + large, nil
		}),
		tool("call_tool", assistant.ToolWrite, tools.ApprovalNever, &runs, func(json.RawMessage) (string, error) {
			return "deferred ok " + large, nil
		}),
	)

	// Window=1000 => budget=750 tokens, enough for summary+ledger+retained user message while
	// forcing compaction after each large tool result.
	model := &scripted{window: 1000, steps: []func(llm.Request) (llm.Response, error){
		// Round 1: read a.go (with spill toolout-first111) and call deferred tool code__open_file on b.go.
		calls(
			runtime.ToolCall{ID: "r1", Name: "read_file", Arguments: `{"path":"pkg/a.go"}`},
			runtime.ToolCall{ID: "d1", Name: "call_tool", Arguments: `{"name":"code__open_file","arguments":{"path":"pkg/b.go"}}`},
		),
		compactStep("summary one"),
		// Round 2: verify ledger present after compaction #1, then modify pkg/a.go.
		func(req llm.Request) (llm.Response, error) {
			if err := runtime.ValidatePairing(req.Messages); err != nil {
				return llm.Response{}, err
			}
			var summaryMsg string
			for _, m := range req.Messages {
				if runtime.IsSummary(m) {
					summaryMsg = m.Content
				}
			}
			if !strings.Contains(summaryMsg, compactionLedgerHeader) ||
				!strings.Contains(summaryMsg, "toolout-first111") ||
				!strings.Contains(summaryMsg, "pkg/a.go") ||
				!strings.Contains(summaryMsg, "pkg/b.go") ||
				!strings.Contains(summaryMsg, "code__open_file") {
				return llm.Response{}, fmt.Errorf("compaction #1 summary missing ledger entries:\n%s", summaryMsg)
			}
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "w1", Name: "write_file", Arguments: `{"path":"pkg/a.go"}`}}}, nil
		},
		// Compaction #2: LLM echoes the old Working Memory Ledger block in its summary.
		compactStep("summary two\n\n" + compactionLedgerHeader + "\n### Files read/inspected\n- stale.go"),
		// Round 3: verify prior facts survived, pkg/a.go promoted to modified, and header is not duplicated.
		func(req llm.Request) (llm.Response, error) {
			if err := runtime.ValidatePairing(req.Messages); err != nil {
				return llm.Response{}, err
			}
			var summaryMsg string
			for _, m := range req.Messages {
				if runtime.IsSummary(m) {
					summaryMsg = m.Content
				}
			}
			if count := strings.Count(summaryMsg, compactionLedgerHeader); count != 1 {
				return llm.Response{}, fmt.Errorf("expected exactly 1 ledger header, got %d:\n%s", count, summaryMsg)
			}
			if strings.Contains(summaryMsg, "stale.go") {
				return llm.Response{}, fmt.Errorf("echoed stale ledger was not stripped:\n%s", summaryMsg)
			}
			parsed := parsePriorLedger(summaryMsg)
			if strings.Join(parsed.spills, ",") != "toolout-first111" {
				return llm.Response{}, fmt.Errorf("prior spill lost across chained compaction: %v", parsed.spills)
			}
			if strings.Join(parsed.modified, ",") != "pkg/a.go" {
				return llm.Response{}, fmt.Errorf("modified files = %v, want [pkg/a.go]", parsed.modified)
			}
			if strings.Join(parsed.read, ",") != "pkg/b.go" {
				return llm.Response{}, fmt.Errorf("read files = %v, want [pkg/b.go] (a.go promoted to modified)", parsed.read)
			}
			if strings.Join(parsed.deferred, ",") != "code__open_file" {
				return llm.Response{}, fmt.Errorf("deferred tools = %v, want [code__open_file]", parsed.deferred)
			}
			return llm.Response{Content: "all facts survived"}, nil
		},
	}}

	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, input(ts), s)
	if err != nil || out.Status != runtime.StatusCompleted || out.Final != "all facts survived" {
		t.Fatalf("outcome %+v err=%v", out, err)
	}
	if len(s.compacted) != 2 {
		t.Fatalf("expected 2 compactions, got %d", len(s.compacted))
	}
	if !strings.Contains(s.compacted[1], "toolout-first111") || strings.Count(s.compacted[1], compactionLedgerHeader) != 1 {
		t.Fatalf("sink compacted[1] unexpected:\n%s", s.compacted[1])
	}
}

func TestBuildCompactionLedgerEnforcesByteBudgetUTF8Safe(t *testing.T) {
	var msgs []runtime.Message
	// Create 30 modified files, 30 read files, 25 deferred tools, and 15 spills with long UTF-8 paths.
	for i := 1; i <= 30; i++ {
		id := fmt.Sprintf("m%d", i)
		path := fmt.Sprintf("pkg/very/long/directory/日本語/module_%02d/%s.go", i, strings.Repeat("segment_", 6))
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "write_file", Arguments: fmt.Sprintf(`{"path":%q}`, path)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "write_file", Content: fmt.Sprintf("ok toolout-spill_%02d", i)},
		)
	}
	for i := 1; i <= 30; i++ {
		id := fmt.Sprintf("r%d", i)
		path := fmt.Sprintf("docs/very/long/directory/αβγδ/file_%02d/%s.md", i, strings.Repeat("nested_", 6))
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read_file", Arguments: fmt.Sprintf(`{"path":%q}`, path)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read_file", Content: "ok"},
		)
	}
	for i := 1; i <= 25; i++ {
		id := fmt.Sprintf("d%d", i)
		name := fmt.Sprintf("mcp_server_long_prefix__deferred_operation_%02d_%s", i, strings.Repeat("x", 30))
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "call_tool", Arguments: fmt.Sprintf(`{"name":%q,"arguments":{}}`, name)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "call_tool", Content: "ok"},
		)
	}

	ledger, stats := buildCompactionLedgerWithStats(msgs)
	if len(ledger) > maxLedgerBytes {
		t.Fatalf("ledger len = %d bytes, exceeds maxLedgerBytes %d", len(ledger), maxLedgerBytes)
	}
	if !utf8.ValidString(ledger) {
		t.Fatalf("ledger is not valid UTF-8")
	}
	if stats.spillHandles > maxLedgerSpills || stats.filesModified > maxLedgerFilesModified || stats.filesRead > maxLedgerFilesRead || stats.deferredTools > maxLedgerDeferredTools {
		t.Fatalf("stats exceeded per-section caps: %+v", stats)
	}
	// Newest items should be kept while oldest items are dropped.
	if !strings.Contains(ledger, "module_30") {
		t.Errorf("expected newest modified file module_30 kept:\n%s", ledger)
	}
	if !strings.Contains(ledger, "toolout-spill_30") {
		t.Errorf("expected newest spill toolout-spill_30 kept:\n%s", ledger)
	}
	if strings.Contains(ledger, "file_01") {
		t.Errorf("expected oldest read file_01 dropped under byte budget:\n%s", ledger)
	}
}

func TestStripCompactionLedgerPreservesFollowingSections(t *testing.T) {
	in := "Summary intro.\n\n" + compactionLedgerHeader + "\n### Files read/inspected\n- a.go\n\n## Next Steps\nContinue work."
	got := stripCompactionLedger(in)
	want := "Summary intro.\n\n## Next Steps\nContinue work."
	if got != want {
		t.Fatalf("stripCompactionLedger = %q, want %q", got, want)
	}
}

func TestPruneToolResultsPreservesSpillHandles(t *testing.T) {
	var msgs []runtime.Message
	// 1st group: spilled output (> pruneMinToolBytes) mentioning the same handle twice and a second handle once.
	spilled := "HEADER\n" + strings.Repeat("log line padding for pruning test\n", 120) +
		"\n[Full output saved as attachmentID \"toolout-abc123\"; call read_chat_attachment with attachmentID=\"toolout-abc123\". Also saw toolout-xyz789.]"
	msgs = append(msgs,
		runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c0", Name: "call_tool", Arguments: `{"name":"mcp__fetch_large_log","arguments":{}}`}}},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "c0", Name: "call_tool", Content: spilled},
	)
	// Add pruneRetainToolRounds newer groups so group 0 is eligible for Tier-1 pruning.
	for i := 1; i <= pruneRetainToolRounds; i++ {
		id := fmt.Sprintf("c%d", i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read", Arguments: fmt.Sprintf(`{"id":%d}`, i)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read", Content: "ok"},
		)
	}
	l := &loop{st: &state{Messages: msgs}, r: New(Options{ContextWindow: 10_000}), client: &scripted{window: 10_000}}
	if n := l.pruneToolResults(1); n != 1 {
		t.Fatalf("pruneToolResults = %d, want 1", n)
	}
	stub := l.st.Messages[1].Content
	if !strings.HasPrefix(stub, prunedToolOutputPrefix) {
		t.Fatalf("expected pruned stub prefix, got %q", stub)
	}
	if strings.Count(stub, "toolout-abc123") != 1 || strings.Count(stub, "toolout-xyz789") != 1 {
		t.Fatalf("expected deduplicated spill handles preserved in stub, got %q", stub)
	}
	if !strings.Contains(stub, "read_chat_attachment") {
		t.Fatalf("expected read_chat_attachment hint in stub, got %q", stub)
	}
}

func TestCompactionLedgerPreservesSpillHandleAfterTier1Prune(t *testing.T) {
	var msgs []runtime.Message
	spilled := "HEADER\n" + strings.Repeat("large diagnostic log body\n", 150) +
		"\n[Full output saved as attachmentID \"toolout-survive99\"; call read_chat_attachment with attachmentID=\"toolout-survive99\".]"
	msgs = append(msgs,
		runtime.Message{Role: runtime.RoleUser, Content: "inspect large log and report needle"},
		runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "s0", Name: "call_tool", Arguments: `{"name":"mcp__fetch_large_log","arguments":{}}`}}},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "s0", Name: "call_tool", Content: spilled},
	)
	for i := 1; i <= pruneRetainToolRounds; i++ {
		id := fmt.Sprintf("s%d", i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read_chunk", Arguments: fmt.Sprintf(`{"id":"r%d"}`, i)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read_chunk", Content: "ok"},
		)
	}

	s := &sink{}
	l := &loop{
		st:     &state{Messages: msgs},
		r:      New(Options{ContextWindow: 10_000}),
		client: &scripted{window: 10_000, steps: []func(llm.Request) (llm.Response, error){compactStep("Handoff summary without ID.")}},
		sink:   s,
	}
	if n := l.pruneToolResults(1); n != 1 {
		t.Fatalf("pruneToolResults = %d, want 1", n)
	}
	if err := l.compact(context.Background(), false); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if len(s.compacted) != 1 {
		t.Fatalf("expected 1 compaction, got %d", len(s.compacted))
	}
	if !strings.Contains(s.compacted[0], compactionLedgerHeader) || !strings.Contains(s.compacted[0], "toolout-survive99") {
		t.Fatalf("compaction ledger lost spill handle after Tier-1 prune:\n%s", s.compacted[0])
	}
}

func TestTier1PrunePreservesFailedToolStatusForTier2Ledger(t *testing.T) {
	// > 2 KiB error from a failed deferred write tool mentioning a bogus toolout-* handle.
	bigErr := "error: patch rejected on pkg/broken.go (bogus toolout-nonexistent999)\n" + strings.Repeat("diff context line\n", 140)
	msgs := []runtime.Message{
		{Role: runtime.RoleUser, Content: "edit pkg/broken.go"},
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{
			{ID: "e0", Name: "call_tool", Arguments: `{"name":"code__edit_file","arguments":{"path":"pkg/broken.go"}}`},
		}},
		{Role: runtime.RoleTool, ToolCallID: "e0", Name: "call_tool", Content: bigErr},
	}
	for i := 1; i <= pruneRetainToolRounds; i++ {
		id := fmt.Sprintf("r%d", i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read_file", Arguments: fmt.Sprintf(`{"path":"pkg/ok_%d.go"}`, i)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read_file", Content: "ok"},
		)
	}

	l := &loop{st: &state{Messages: msgs}, r: New(Options{ContextWindow: 10_000}), client: &scripted{window: 10_000}}
	if n := l.pruneToolResults(1); n != 1 {
		t.Fatalf("pruneToolResults = %d, want 1", n)
	}
	stub := l.st.Messages[2].Content
	if !strings.HasPrefix(stub, prunedToolErrorPrefix) {
		t.Fatalf("expected pruned error stub prefix %q, got %q", prunedToolErrorPrefix, stub)
	}
	if strings.Contains(stub, "toolout-nonexistent999") {
		t.Fatalf("pruned error stub must not advertise bogus spill handle: %q", stub)
	}
	if !isFailedToolMessage(l.st.Messages[2]) {
		t.Fatalf("expected pruned error stub recognized by isFailedToolMessage: %q", stub)
	}
	// Second prune pass must skip already-pruned error stub.
	if n := l.pruneToolResults(1); n != 0 {
		t.Fatalf("second pruneToolResults = %d, want 0", n)
	}

	// Tier-2 ledger must NOT record pkg/broken.go, code__edit_file, or toolout-nonexistent999.
	ledger, stats := buildCompactionLedgerWithStats(l.st.Messages)
	if strings.Contains(ledger, "pkg/broken.go") || strings.Contains(ledger, "code__edit_file") || strings.Contains(ledger, "toolout-nonexistent999") {
		t.Fatalf("pruned failed tool leaked into Tier-2 ledger:\n%s", ledger)
	}
	if stats.filesModified != 0 || stats.deferredTools != 0 || stats.spillHandles != 0 || stats.filesRead != pruneRetainToolRounds {
		t.Fatalf("unexpected ledger stats %+v\nledger:\n%s", stats, ledger)
	}
}

func TestTier1PruneSpillHandleBoundaryCapAndImageOnlyFallback(t *testing.T) {
	t.Run("caps handles to 6 and ignores identifier/hyphen-prefixed and overlong toolout tokens", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("ignored foo_toolout-bad1 and xtoolout-bad2 and 9toolout-bad3 and my-toolout-helper and --toolout-dir\n")
		for i := 1; i <= 12; i++ {
			fmt.Fprintf(&b, "line %02d padding padding padding padding toolout-handle_%02d\n", i, i)
		}
		// Include an overly long handle (>120 chars after toolout-) that must be rejected rather than truncated.
		b.WriteString("huge toolout-" + strings.Repeat("a", 250) + "\n")
		b.WriteString(strings.Repeat("body padding text for prune threshold\n", 80))

		msgs := []runtime.Message{
			{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c0", Name: "read_file", Arguments: `{"path":"log.txt"}`}}},
			{Role: runtime.RoleTool, ToolCallID: "c0", Name: "read_file", Content: b.String()},
		}
		for i := 1; i <= pruneRetainToolRounds; i++ {
			id := fmt.Sprintf("r%d", i)
			msgs = append(msgs,
				runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read", Arguments: `{}`}}},
				runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read", Content: "ok"},
			)
		}
		l := &loop{st: &state{Messages: msgs}}
		if n := l.pruneToolResults(1); n != 1 {
			t.Fatalf("pruneToolResults = %d, want 1", n)
		}
		stub := l.st.Messages[1].Content
		if !strings.HasPrefix(stub, prunedToolOutputPrefix) {
			t.Fatalf("expected pruned stub, got %q", stub)
		}
		for _, bad := range []string{"toolout-bad1", "toolout-bad2", "toolout-bad3", "toolout-helper", "toolout-dir", "toolout-aaa"} {
			if strings.Contains(stub, bad) {
				t.Errorf("stub matched rejected token %q: %q", bad, stub)
			}
		}
		handles := extractSpillHandles(stub)
		want := []string{
			"toolout-handle_07",
			"toolout-handle_08",
			"toolout-handle_09",
			"toolout-handle_10",
			"toolout-handle_11",
			"toolout-handle_12",
		}
		if strings.Join(handles, ",") != strings.Join(want, ",") {
			t.Fatalf("stub handles = %v, want %v", handles, want)
		}
	})

	t.Run("falls back to image-only clearing when stub tokens >= original tokens", func(t *testing.T) {
		// > 2 KiB in bytes using 4-byte UTF-8 runes plus 6 long 128-byte handles and a long tool name,
		// so the text stub would have >= as many tokens as original content while an image is attached.
		var b strings.Builder
		for i := 1; i <= 6; i++ {
			fmt.Fprintf(&b, "toolout-%d_%s ", i, strings.Repeat("z", 118))
		}
		b.WriteString(strings.Repeat("😀", 325)) // 325 * 4 = 1300 bytes => total > 2048 bytes, ~1100 runes
		content := b.String()
		longToolName := "mcp_very_long_server_namespace__" + strings.Repeat("tool_segment_", 30) // ~420 runes -> stub > content tokens!

		msgs := []runtime.Message{
			{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "img0", Name: longToolName, Arguments: `{"path":"` + strings.Repeat("p", 80) + `"}`}}},
			{Role: runtime.RoleTool, ToolCallID: "img0", Name: longToolName, Content: content, Images: []runtime.Image{{MediaType: "image/png", Data: []byte("PNG")}}},
		}
		for i := 1; i <= pruneRetainToolRounds; i++ {
			id := fmt.Sprintf("r%d", i)
			msgs = append(msgs,
				runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read", Arguments: `{}`}}},
				runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read", Content: "ok"},
			)
		}

		l := &loop{st: &state{Messages: msgs}}
		if n := l.pruneToolResults(500); n != 1 {
			t.Fatalf("pruneToolResults = %d, want 1", n)
		}
		got := l.st.Messages[1]
		if len(got.Images) != 0 {
			t.Fatalf("expected images cleared, got %d", len(got.Images))
		}
		if strings.HasPrefix(got.Content, prunedToolOutputPrefix) {
			t.Fatalf("expected image-only fallback instead of larger text stub, got %q", got.Content[:min(120, len(got.Content))])
		}
		if !strings.HasPrefix(got.Content, content) || !strings.Contains(got.Content, clearedToolImageNotice) {
			t.Fatalf("expected original content + clearedToolImageNotice, got len=%d", len(got.Content))
		}
	})
}

func TestStripAndParseLedgerLineAnchoredAndStopsOnH1(t *testing.T) {
	inline := "Do not alter " + compactionLedgerHeader + " inline.\n### Files read/inspected\n- fake.go"
	if got := stripCompactionLedger(inline); got != inline {
		t.Fatalf("inline ledger header was stripped: got %q, want %q", got, inline)
	}
	if parsed := parsePriorLedger(inline); len(parsed.read) != 0 {
		t.Fatalf("inline ledger header was parsed: %+v", parsed)
	}

	// Real ledger block after an inline mention, followed by a level-1 heading.
	mixed := "Note about " + compactionLedgerHeader + " inline.\n\n" +
		compactionLedgerHeader + "\n### Files read/inspected\n- real.go\n\n# Top Level Section\n- keep-me"
	parsed := parsePriorLedger(mixed)
	if strings.Join(parsed.read, ",") != "real.go" {
		t.Fatalf("parsed.read = %v, want [real.go] (must skip inline match and stop at # )", parsed.read)
	}
	stripped := stripCompactionLedger(mixed)
	wantStripped := "Note about " + compactionLedgerHeader + " inline.\n\n# Top Level Section\n- keep-me"
	if stripped != wantStripped {
		t.Fatalf("stripCompactionLedger = %q, want %q", stripped, wantStripped)
	}
}

func TestBuildCompactionLedgerPriorityEviction(t *testing.T) {
	var msgs []runtime.Message
	// 12 short spill handles (~240 bytes total) — highest count, highest priority (must survive!).
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("s%d", i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "cmd", Arguments: `{}`}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "cmd", Content: fmt.Sprintf("ok toolout-sp%02d", i)},
		)
	}
	// 10 long modified paths (~1200 bytes) — second highest priority.
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("m%d", i)
		path := fmt.Sprintf("pkg/modified/%s/file_%02d.go", strings.Repeat("dir/", 20), i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "write_file", Arguments: fmt.Sprintf(`{"path":%q}`, path)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "write_file", Content: "ok"},
		)
	}
	// 6 long deferred tools (~700 bytes) — third priority.
	for i := 1; i <= 6; i++ {
		id := fmt.Sprintf("d%d", i)
		name := fmt.Sprintf("mcp_provider__long_deferred_tool_%s_%02d", strings.Repeat("x", 60), i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "call_tool", Arguments: fmt.Sprintf(`{"name":%q,"arguments":{}}`, name)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "call_tool", Content: "ok"},
		)
	}
	// 10 long read paths (~1200 bytes) — lowest priority (must be evicted FIRST before spills/modified/deferred!).
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("r%d", i)
		path := fmt.Sprintf("docs/read/%s/doc_%02d.md", strings.Repeat("sub/", 20), i)
		msgs = append(msgs,
			runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: id, Name: "read_file", Arguments: fmt.Sprintf(`{"path":%q}`, path)}}},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: id, Name: "read_file", Content: "ok"},
		)
	}

	// Budget of 2000 bytes: fits all 12 spills (~240B) + all 10 modified (~1000B) + some deferred,
	// forcing all read entries to be evicted first while ALL 12 spills survive.
	ledger, stats := buildCompactionLedgerWithBudget(msgs, 2000)
	if len(ledger) > 2000 {
		t.Fatalf("ledger len = %d > 2000", len(ledger))
	}
	if stats.spillHandles != 12 {
		t.Fatalf("expected all 12 spill handles preserved under priority eviction, got %d (stats=%+v)", stats.spillHandles, stats)
	}
	if stats.filesModified != 10 {
		t.Fatalf("expected all 10 modified files preserved before evicting modified, got %d (stats=%+v)", stats.filesModified, stats)
	}
	if stats.filesRead != 0 {
		t.Fatalf("expected all read files evicted first, got %d remaining (stats=%+v)", stats.filesRead, stats)
	}
}

func TestFailedToolMentioningSpillHandleNotAddedToLedger(t *testing.T) {
	msgs := []runtime.Message{
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{
			{ID: "f1", Name: "read_chat_attachment", Arguments: `{"attachmentID":"toolout-doesnotexist"}`},
			{ID: "ok1", Name: "read_file", Arguments: `{"path":"pkg/real.go"}`},
		}},
		{Role: runtime.RoleTool, ToolCallID: "f1", Name: "read_chat_attachment", Content: `error: attachment "toolout-doesnotexist" not found`},
		{Role: runtime.RoleTool, ToolCallID: "ok1", Name: "read_file", Content: "ok"},
	}

	ledger, stats := buildCompactionLedgerWithStats(msgs)
	if strings.Contains(ledger, "toolout-doesnotexist") {
		t.Fatalf("failed tool call polluted ledger with bogus spill handle:\n%s", ledger)
	}
	if stats.spillHandles != 0 || stats.filesRead != 1 {
		t.Fatalf("unexpected stats %+v", stats)
	}
}

func TestLedgerIgnoresFencedCodeBlocks(t *testing.T) {
	t.Run("repro A: hash comment inside fenced block in echoed ledger does not truncate strip", func(t *testing.T) {
		in := strings.Join([]string{
			"Summary intro.",
			"",
			compactionLedgerHeader,
			"### Files read/inspected",
			"- a.go",
			"",
			"```bash",
			"# run tests",
			"go test ./...",
			"```",
			"",
			"## Next Steps",
			"Ship it.",
		}, "\n")

		got := stripCompactionLedger(in)
		want := "Summary intro.\n\n## Next Steps\nShip it."
		if got != want {
			t.Fatalf("stripCompactionLedger (with trailing section) =\n%q\nwant:\n%q", got, want)
		}

		// Same without a trailing heading: must strip through closing fence to EOF without leaving unmatched fence.
		inEOF := strings.Join([]string{
			"Summary intro.",
			"",
			compactionLedgerHeader,
			"### Files read/inspected",
			"- a.go",
			"",
			"   ~~~yaml",
			"# yaml comment",
			"key: val",
			"   ~~~~",
		}, "\n")
		if gotEOF := stripCompactionLedger(inEOF); gotEOF != "Summary intro." {
			t.Fatalf("stripCompactionLedger (to EOF) = %q, want %q", gotEOF, "Summary intro.")
		}

		// parsePriorLedger also ignores # comments inside fenced blocks within the ledger.
		inParse := strings.Join([]string{
			compactionLedgerHeader,
			"### Files read/inspected",
			"- first.go",
			"```sh",
			"# comment should not terminate",
			"- not-a-file.go",
			"```",
			"### Files modified/created/deleted",
			"- second.go",
		}, "\n")
		parsed := parsePriorLedger(inParse)
		if strings.Join(parsed.read, ",") != "first.go" || strings.Join(parsed.modified, ",") != "second.go" {
			t.Fatalf("parsePriorLedger = %+v, want read=[first.go] modified=[second.go]", parsed)
		}
	})

	t.Run("repro B: quoted ledger header inside fenced block preserves prose and real prior ledger", func(t *testing.T) {
		in := strings.Join([]string{
			"Discussing the ledger format:",
			"",
			"````markdown",
			"```",
			compactionLedgerHeader,
			"### Files read/inspected",
			"- fake.go",
			"```",
			"````",
			"",
			"Trailing summary prose.",
			"",
			compactionLedgerHeader,
			"### Spilled tool outputs (inspect with `read_chat_attachment`)",
			"- toolout-real99",
			"### Files read/inspected",
			"- real.go",
		}, "\n")

		parsed := parsePriorLedger(in)
		if strings.Join(parsed.spills, ",") != "toolout-real99" || strings.Join(parsed.read, ",") != "real.go" {
			t.Fatalf("parsePriorLedger = %+v, want spills=[toolout-real99] read=[real.go]", parsed)
		}

		stripped := stripCompactionLedger(in)
		wantStripped := strings.Join([]string{
			"Discussing the ledger format:",
			"",
			"````markdown",
			"```",
			compactionLedgerHeader,
			"### Files read/inspected",
			"- fake.go",
			"```",
			"````",
			"",
			"Trailing summary prose.",
		}, "\n")
		if stripped != wantStripped {
			t.Fatalf("stripCompactionLedger =\n%q\nwant:\n%q", stripped, wantStripped)
		}
	})
}

func TestExtractSpillHandlesBoundariesAndLength(t *testing.T) {
	exact120 := "toolout-" + strings.Repeat("x", 120)
	over121 := "toolout-" + strings.Repeat("y", 121)

	in := strings.Join([]string{
		"ok toolout-abc123 toolout-alpha_1,toolout-beta-2",
		`"toolout-quoted9" (toolout-paren8) toolout-end.`,
		"prose toolout-emdash7--note and toolout-emend6--",
		"exact " + exact120,
		"rejected: my-toolout-helper --toolout-dir foo_toolout-bad1 xtoolout-bad2 9toolout-bad3",
		"rejected2: " + over121 + " toolout--double toolout-trailing- toolout-_lead toolout-",
	}, "\n")

	got := extractSpillHandles(in)
	want := []string{
		"toolout-abc123",
		"toolout-alpha_1",
		"toolout-beta-2",
		"toolout-quoted9",
		"toolout-paren8",
		"toolout-end",
		"toolout-emdash7",
		"toolout-emend6",
		exact120,
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("extractSpillHandles =\n%v\nwant:\n%v", got, want)
	}
}

func TestUnfinishedToolProjectionExcludedFromLedger(t *testing.T) {
	msgs := []runtime.Message{
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{
			{ID: "u1", Name: "write_file", Arguments: `{"path":"pkg/interrupted.go"}`},
			{ID: "u2", Name: "call_tool", Arguments: `{"name":"code__edit_file","arguments":{"path":"pkg/interrupted_deferred.go"}}`},
			{ID: "ok1", Name: "write_file", Arguments: `{"path":"pkg/committed.go"}`},
		}},
		{Role: runtime.RoleTool, ToolCallID: "u1", Name: "write_file", Content: unfinishedToolResult},
		{Role: runtime.RoleTool, ToolCallID: "u2", Name: "call_tool", Content: unfinishedToolResult},
		{Role: runtime.RoleTool, ToolCallID: "ok1", Name: "write_file", Content: "wrote 42 bytes"},
	}

	if !isFailedToolMessage(msgs[1]) {
		t.Fatalf("expected %q to be treated as failed tool message", unfinishedToolResult)
	}
	ledger, stats := buildCompactionLedgerWithStats(msgs)
	if strings.Contains(ledger, "pkg/interrupted.go") || strings.Contains(ledger, "pkg/interrupted_deferred.go") || strings.Contains(ledger, "code__edit_file") {
		t.Fatalf("unfinished tool call leaked into ledger:\n%s", ledger)
	}
	if stats.filesModified != 1 || stats.deferredTools != 0 || !strings.Contains(ledger, "pkg/committed.go") {
		t.Fatalf("unexpected stats %+v\nledger:\n%s", stats, ledger)
	}
}
