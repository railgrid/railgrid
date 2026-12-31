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
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

func makeDeferredTool(name, group, desc string, effect assistant.ToolEffect, exec func(context.Context, json.RawMessage) (string, error)) Tool {
	if exec == nil {
		exec = func(context.Context, json.RawMessage) (string, error) { return "ok:" + name, nil }
	}
	return Tool{
		Name:          name,
		DeferredGroup: group,
		Description:   desc,
		Schema:        json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer"}}}`),
		Effect:        effect,
		Approval:      ApprovalOnRequest,
		Exec:          exec,
	}
}

func TestPartitionDeferredBelowThreshold(t *testing.T) {
	assembled, _ := AssembleUsable([]Tool{
		{Name: "eager_a", Description: "eager", Effect: assistant.ToolRead, Approval: ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "a", nil }},
		makeDeferredTool("grp__t1", "grp", "tool one", assistant.ToolRead, nil),
	}, Assembly{})
	instr := map[string][]string{"grp": {"Instructions of the grp tools:\nbe polite"}}

	out, sys := PartitionDeferred(assembled, instr, DefaultDeferredConfig())
	if len(out) != 2 {
		t.Fatalf("expected all tools eager below threshold, got %d", len(out))
	}
	if len(sys) != 1 || !strings.Contains(sys[0], "be polite") {
		t.Fatalf("expected group instructions merged eagerly, got %+v", sys)
	}
}

func TestPartitionDeferredSearchAndCatalog(t *testing.T) {
	var raw []Tool
	raw = append(raw, Tool{
		Name: "update_focus", Description: "update focus", Effect: assistant.ToolRead, Approval: ApprovalNever,
		Exec: func(context.Context, json.RawMessage) (string, error) { return "ok", nil },
	})
	for i := range 22 {
		raw = append(raw, makeDeferredTool(fmt.Sprintf("alpha__tool_%02d", i), "alpha", "alpha helper tool", assistant.ToolRead, nil))
	}
	raw = append(raw, makeDeferredTool("worksuite__slides_edit", "worksuite", "Edit slides in a presentation deck", assistant.ToolWrite, nil))

	assembled, skipped := AssembleUsable(raw, Assembly{})
	if len(skipped) != 0 {
		t.Fatalf("unexpected skipped: %+v", skipped)
	}
	instr := map[string][]string{"worksuite": {"Instructions of the worksuite tools:\nuse recipes"}}

	out, sys := PartitionDeferred(assembled, instr, DefaultDeferredConfig())
	// [update_focus, tool_search, call_tool]
	if len(out) != 3 {
		t.Fatalf("expected 3 top-level tools, got %d", len(out))
	}
	if len(sys) != 1 || !strings.Contains(sys[0], "worksuite (1 tools)") || !strings.Contains(sys[0], "alpha (22 tools)") || !strings.Contains(sys[0], "+6 more") {
		t.Fatalf("unexpected catalog prompt:\n%s", sys)
	}

	var searchTool Tool
	for _, tl := range out {
		if tl.Name == ToolSearchName {
			searchTool = tl
		}
	}
	rawRes, err := searchTool.Exec(context.Background(), json.RawMessage(`{"query":"slides edit"}`))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		TotalMatches      int                    `json:"totalMatches"`
		Tools             []toolSearchSchemaItem `json:"tools"`
		GroupInstructions map[string]string      `json:"groupInstructions"`
	}
	if err := json.Unmarshal([]byte(rawRes), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.TotalMatches < 1 || parsed.Tools[0].Name != "worksuite__slides_edit" || parsed.Tools[0].Effect != "write" {
		t.Fatalf("unexpected search result: %+v", parsed)
	}
	if !strings.Contains(parsed.GroupInstructions["worksuite"], "use recipes") {
		t.Fatalf("expected group instructions returned on search, got %+v", parsed.GroupInstructions)
	}
}

func TestCallToolPreservesApprovalLedgerReceiptsImagesAndIntegers(t *testing.T) {
	var writeRuns, readRuns atomic.Int32
	var seenWriteArgs string
	store := memory.New()
	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "a", OwnerUID: "u1"}
	sess, err := store.CreateSession(context.Background(), assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turnRec, _, err := store.CreateTurn(context.Background(), assistant.Turn{Cluster: "c1", SessionID: sess.ID, Actor: "alice", Status: assistant.TurnRunning})
	if err != nil {
		t.Fatal(err)
	}
	ledger := &Ledger{Store: store, Cluster: "c1", TurnID: turnRec.ID}

	raw := []Tool{
		{Name: "eager_tool", Description: "direct", Effect: assistant.ToolRead, Approval: ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "direct", nil }},
		makeDeferredTool("grp__read_item", "grp", "read item", assistant.ToolRead, func(ctx context.Context, args json.RawMessage) (string, error) {
			readRuns.Add(1)
			Show(ctx, Image{MediaType: "image/png", Data: []byte("png")})
			Record(ctx, Receipt{App: &AppReceipt{Connection: "grp", ResourceURI: "ui://x"}})
			return string(args), nil
		}),
		makeDeferredTool("grp__delete_item", "grp", "delete item", assistant.ToolWrite, func(_ context.Context, args json.RawMessage) (string, error) {
			writeRuns.Add(1)
			seenWriteArgs = string(args)
			return "deleted", nil
		}),
	}
	assembled, skipped := AssembleUsable(raw, Assembly{
		Approver: DefaultApprover,
		Ledger:   ledger,
	})
	if len(skipped) != 0 {
		t.Fatalf("unexpected skipped: %+v", skipped)
	}
	out, _ := PartitionDeferred(assembled, nil, DeferredConfig{MinTools: 2, MinTokens: 1})
	var callTool Tool
	for _, tl := range out {
		if tl.Name == CallToolName {
			callTool = tl
		}
	}

	// EffectForArgs matches target effect.
	if got := callTool.EffectForArgs(`{"name":"grp__read_item"}`); got != assistant.ToolRead {
		t.Fatalf("EffectForArgs read = %q, want read", got)
	}
	if got := callTool.EffectForArgs(`{"name":"grp__delete_item"}`); got != assistant.ToolWrite {
		t.Fatalf("EffectForArgs write = %q, want write", got)
	}

	// Eager tool rejected with direct-call hint.
	if _, err := callTool.Exec(context.Background(), json.RawMessage(`{"name":"eager_tool"}`)); err == nil || !strings.Contains(err.Error(), "directly") {
		t.Fatalf("expected direct-call hint for eager tool, got %v", err)
	}

	// Read tool preserves receipts, images, large integer precision, and ledger replay.
	receipts := NewReceipts()
	ctxRead := WithReceipts(context.Background(), receipts)
	ctxRead, shown := WithShown(ctxRead)
	ctxRead = WithCall(ctxRead, Call{ID: "c-read", Name: CallToolName})
	gotRead, err := callTool.Exec(ctxRead, json.RawMessage(`{"name":"grp__read_item","arguments":{"id":9007199254740993}}`))
	if err != nil {
		t.Fatalf("read exec failed: %v", err)
	}
	if !strings.Contains(gotRead, "9007199254740993") {
		t.Fatalf("large integer corrupted: %s", gotRead)
	}
	if len(shown.Take()) != 1 {
		t.Fatal("expected image passed through Show")
	}
	if rec, ok := receipts.Take("c-read"); !ok || rec.App == nil || rec.App.Connection != "grp" {
		t.Fatalf("expected receipt recorded for c-read, got ok=%v rec=%+v", ok, rec)
	}
	// Replay same CallID does not re-run target.
	if _, err := callTool.Exec(ctxRead, json.RawMessage(`{"name":"grp__read_item","arguments":{"id":9007199254740993}}`)); err != nil {
		t.Fatal(err)
	}
	if readRuns.Load() != 1 {
		t.Fatalf("expected ledger replay to run read once, ran %d", readRuns.Load())
	}

	// Write tool parks with target's real name and arguments, then runs when approved.
	ctxWrite := WithCall(context.Background(), Call{ID: "c-del", Name: CallToolName})
	_, err = callTool.Exec(ctxWrite, json.RawMessage(`{"name":"grp__delete_item","arguments":{"id":42}}`))
	park := AsPark(err)
	if park == nil {
		t.Fatalf("expected approval Park, got %v", err)
	}
	var payload ApprovalPayload
	if err := json.Unmarshal(park.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Tool != "grp__delete_item" || string(payload.Args) != `{"id":42}` || !strings.Contains(park.Prompt, "grp__delete_item") {
		t.Fatalf("unexpected approval payload/prompt: prompt=%q payload=%+v", park.Prompt, payload)
	}
	gotDel, err := callTool.Exec(WithApproved(ctxWrite, "c-del"), json.RawMessage(`{"name":"grp__delete_item","arguments":{"id":42}}`))
	if err != nil || gotDel != "deleted" || writeRuns.Load() != 1 || seenWriteArgs != `{"id":42}` {
		t.Fatalf("approved write failed: got=%q err=%v runs=%d args=%q", gotDel, err, writeRuns.Load(), seenWriteArgs)
	}
}

func TestPartitionDeferredOmitsOrphanGroupInstructions(t *testing.T) {
	instr := map[string][]string{
		"grp":    {"Instructions for grp"},
		"orphan": {"Orphan server instructions"},
	}

	t.Run("below threshold", func(t *testing.T) {
		assembled, _ := AssembleUsable([]Tool{
			{Name: "eager_a", Description: "eager", Effect: assistant.ToolRead, Approval: ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "a", nil }},
			makeDeferredTool("grp__t1", "grp", "tool one", assistant.ToolRead, nil),
		}, Assembly{})
		out, sys := PartitionDeferred(assembled, instr, DefaultDeferredConfig())
		if len(out) != 2 {
			t.Fatalf("expected 2 eager tools, got %d", len(out))
		}
		joined := strings.Join(sys, "\n")
		if !strings.Contains(joined, "Instructions for grp") {
			t.Fatalf("expected active group instructions, got %+v", sys)
		}
		if strings.Contains(joined, "Orphan server instructions") {
			t.Fatalf("orphan group instructions leaked into system prompt: %+v", sys)
		}
	})

	t.Run("active deferral", func(t *testing.T) {
		assembled, _ := AssembleUsable([]Tool{
			makeDeferredTool("grp__t1", "grp", "tool one", assistant.ToolRead, nil),
			makeDeferredTool("grp__t2", "grp", "tool two", assistant.ToolRead, nil),
		}, Assembly{})
		out, sys := PartitionDeferred(assembled, instr, DeferredConfig{MinTools: 2, MinTokens: 1})
		if len(out) != 2 || out[0].Name != ToolSearchName || out[1].Name != CallToolName {
			t.Fatalf("expected [tool_search, call_tool], got %+v", out)
		}
		if len(sys) != 1 {
			t.Fatalf("expected only deferred catalog in system prompt, got %+v", sys)
		}
		if strings.Contains(sys[0], "Orphan server instructions") || strings.Contains(sys[0], "Instructions for grp") {
			t.Fatalf("group instructions leaked into eager system prompt: %+v", sys)
		}
	})

	t.Run("zero deferrable tools", func(t *testing.T) {
		assembled, _ := AssembleUsable([]Tool{
			{Name: "eager_a", Description: "eager", Effect: assistant.ToolRead, Approval: ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "a", nil }},
		}, Assembly{})
		_, sys := PartitionDeferred(assembled, instr, DefaultDeferredConfig())
		if len(sys) != 0 {
			t.Fatalf("expected no group instructions when no deferrable tools exist, got %+v", sys)
		}
	})
}

func TestPartitionDeferredMetaToolCollisionFallsBackToEager(t *testing.T) {
	for _, metaName := range []string{ToolSearchName, CallToolName} {
		t.Run(metaName, func(t *testing.T) {
			assembled, _ := AssembleUsable([]Tool{
				{Name: metaName, Description: "user tool", Effect: assistant.ToolRead, Approval: ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) { return "custom", nil }},
				makeDeferredTool("grp__t1", "grp", "tool one", assistant.ToolRead, nil),
				makeDeferredTool("grp__t2", "grp", "tool two", assistant.ToolRead, nil),
			}, Assembly{})
			instr := map[string][]string{
				"grp":    {"Instructions for grp"},
				"orphan": {"Orphan server instructions"},
			}

			out, sys := PartitionDeferred(assembled, instr, DeferredConfig{MinTools: 2, MinTokens: 1})
			if len(out) != 3 {
				t.Fatalf("expected fallback to all 3 assembled tools, got %d", len(out))
			}
			seen := map[string]int{}
			for _, tl := range out {
				seen[tl.Name]++
			}
			if seen[metaName] != 1 {
				t.Fatalf("expected %q exactly once, got counts %+v", metaName, seen)
			}
			other := CallToolName
			if metaName == CallToolName {
				other = ToolSearchName
			}
			if seen[other] != 0 {
				t.Fatalf("did not expect meta tool %q when falling back to eager, got counts %+v", other, seen)
			}
			joined := strings.Join(sys, "\n")
			if !strings.Contains(joined, "Instructions for grp") {
				t.Fatalf("expected non-empty group instructions in fallback, got %+v", sys)
			}
			if strings.Contains(joined, "Orphan server instructions") {
				t.Fatalf("orphan group instructions leaked on collision fallback: %+v", sys)
			}
		})
	}
}

func TestToolSearchGroupAndQueryRequiresQueryMatch(t *testing.T) {
	var raw []Tool
	for i := range 20 {
		raw = append(raw, makeDeferredTool(fmt.Sprintf("alpha__tool_%02d", i), "alpha", "alpha helper tool", assistant.ToolRead, nil))
	}
	raw = append(raw, makeDeferredTool("alpha__special_finder", "alpha", "find special records", assistant.ToolRead, nil))
	raw = append(raw, makeDeferredTool("beta__special_finder", "beta", "find special records", assistant.ToolRead, nil))
	assembled, _ := AssembleUsable(raw, Assembly{})
	out, _ := PartitionDeferred(assembled, nil, DefaultDeferredConfig())

	var searchTool Tool
	for _, tl := range out {
		if tl.Name == ToolSearchName {
			searchTool = tl
			break
		}
	}

	run := func(args string) (int, []string) {
		t.Helper()
		res, err := searchTool.Exec(context.Background(), json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		var parsed struct {
			TotalMatches int                    `json:"totalMatches"`
			Tools        []toolSearchSchemaItem `json:"tools"`
		}
		if err := json.Unmarshal([]byte(res), &parsed); err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(parsed.Tools))
		for _, it := range parsed.Tools {
			names = append(names, it.Name)
		}
		return parsed.TotalMatches, names
	}

	if total, names := run(`{"group":"alpha","query":"nonexistent"}`); total != 0 || len(names) != 0 {
		t.Fatalf("group+nonexistent query returned total=%d names=%v, want 0", total, names)
	}
	if total, names := run(`{"group":"alpha","query":"special"}`); total != 1 || names[0] != "alpha__special_finder" {
		t.Fatalf("group+special returned total=%d names=%v, want [alpha__special_finder]", total, names)
	}
	if total, _ := run(`{"group":"alpha"}`); total != 21 {
		t.Fatalf("group-only returned total=%d, want 21", total)
	}
}
