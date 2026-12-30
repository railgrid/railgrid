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

package verbs

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

func makeSnapshotFixture(count, payloadSize int, activeTurnID string) assistant.SessionSnapshot {
	items := make([]assistant.Item, count)
	turns := make([]assistant.Turn, count)
	for i := range count {
		seq := int64(i + 1)
		turnID := "t-" + string(rune('a'+i))
		items[i] = assistant.Item{
			SessionID: "s-1",
			Seq:       seq,
			ID:        "i-" + string(rune('a'+i)),
			TurnID:    turnID,
			Type:      assistant.ItemToolCall,
			Status:    assistant.ItemCompleted,
			Content:   strings.Repeat("x", payloadSize),
		}
		turns[i] = assistant.Turn{
			ID:        turnID,
			SessionID: "s-1",
			Status:    assistant.TurnCompleted,
		}
	}
	return assistant.SessionSnapshot{
		Session:  assistant.Session{ID: "s-1", ActiveTurnID: activeTurnID},
		Items:    items,
		Turns:    turns,
		EventSeq: int64(count),
	}
}

func decodeSnapshot(t *testing.T, raw json.RawMessage) snapshotResponse {
	t.Helper()
	var out snapshotResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal snapshotResponse: %v", err)
	}
	return out
}

func TestFitSnapshotResponse(t *testing.T) {
	t.Run("small session passes untrimmed", func(t *testing.T) {
		snap := makeSnapshotFixture(3, 16, "")
		raw, err := fitSnapshotResponse(snap, itemsInput{SessionID: "s-1", Limit: 100}, 64<<10)
		if err != nil {
			t.Fatal(err)
		}
		got := decodeSnapshot(t, raw)
		if len(got.Items) != 3 || len(got.Turns) != 3 || got.HasEarlier || got.Truncated {
			t.Fatalf("unexpected untrimmed snapshot: items=%d turns=%d hasEarlier=%v truncated=%v",
				len(got.Items), len(got.Turns), got.HasEarlier, got.Truncated)
		}
	})

	t.Run("tail mode trims oldest items and preserves active turn", func(t *testing.T) {
		snap := makeSnapshotFixture(6, 400, "t-a")
		maxBytes := 1900
		raw, err := fitSnapshotResponse(snap, itemsInput{SessionID: "s-1", Limit: 100}, maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxBytes {
			t.Fatalf("encoded len %d > maxBytes %d", len(raw), maxBytes)
		}
		got := decodeSnapshot(t, raw)
		if !got.HasEarlier || !got.Truncated {
			t.Fatalf("expected hasEarlier=true truncated=true, got hasEarlier=%v truncated=%v", got.HasEarlier, got.Truncated)
		}
		if len(got.Items) == 0 || len(got.Items) >= 6 {
			t.Fatalf("expected trimmed subset, got %d items", len(got.Items))
		}
		// Newest item must remain at the end.
		if got.Items[len(got.Items)-1].Seq != 6 {
			t.Fatalf("expected newest seq 6, got %d", got.Items[len(got.Items)-1].Seq)
		}
		turnSet := map[string]bool{}
		for _, tr := range got.Turns {
			turnSet[tr.ID] = true
		}
		if !turnSet["t-a"] {
			t.Fatalf("expected active turn t-a preserved, got %+v", got.Turns)
		}
		for _, it := range got.Items {
			if !turnSet[it.TurnID] {
				t.Fatalf("kept item %s missing turn %s", it.ID, it.TurnID)
			}
		}
		if len(got.Turns) >= len(snap.Turns) {
			t.Fatalf("expected dropped turns filtered out, got %d of %d", len(got.Turns), len(snap.Turns))
		}
	})

	t.Run("backward pagination trims oldest items with no gap before cursor", func(t *testing.T) {
		snap := makeSnapshotFixture(6, 400, "")
		maxBytes := 1800
		raw, err := fitSnapshotResponse(snap, itemsInput{SessionID: "s-1", Before: 7, Limit: 100}, maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxBytes {
			t.Fatalf("encoded len %d > maxBytes %d", len(raw), maxBytes)
		}
		got := decodeSnapshot(t, raw)
		if !got.HasEarlier || !got.Truncated {
			t.Fatalf("expected hasEarlier=true truncated=true, got hasEarlier=%v truncated=%v", got.HasEarlier, got.Truncated)
		}
		if got.Items[len(got.Items)-1].Seq != 6 {
			t.Fatalf("expected contiguous tail ending at seq 6, got %d", got.Items[len(got.Items)-1].Seq)
		}
	})

	t.Run("forward pagination trims newest items with no gap after cursor", func(t *testing.T) {
		snap := makeSnapshotFixture(6, 400, "")
		maxBytes := 1800
		raw, err := fitSnapshotResponse(snap, itemsInput{SessionID: "s-1", After: 1, Limit: 100}, maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxBytes {
			t.Fatalf("encoded len %d > maxBytes %d", len(raw), maxBytes)
		}
		got := decodeSnapshot(t, raw)
		if got.HasEarlier || !got.Truncated {
			t.Fatalf("expected hasEarlier=false truncated=true, got hasEarlier=%v truncated=%v", got.HasEarlier, got.Truncated)
		}
		if got.Items[0].Seq != 1 {
			t.Fatalf("expected contiguous head starting at seq 1, got %d", got.Items[0].Seq)
		}
	})

	t.Run("single oversized item truncates on UTF-8 boundary within budget", func(t *testing.T) {
		snap := assistant.SessionSnapshot{
			Session: assistant.Session{ID: "s-1"},
			Items: []assistant.Item{{
				SessionID: "s-1",
				Seq:       5,
				ID:        "big-1",
				TurnID:    "t-1",
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Content:   strings.Repeat("é", 1200),
				Data:      json.RawMessage(`{"name":"read_file","callID":"c1","content":"` + strings.Repeat("z", 2000) + `"}`),
			}},
			Turns:    []assistant.Turn{{ID: "t-1", SessionID: "s-1", Status: assistant.TurnCompleted}},
			EventSeq: 5,
		}
		maxBytes := 900
		raw, err := fitSnapshotResponse(snap, itemsInput{SessionID: "s-1", Limit: 10}, maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxBytes {
			t.Fatalf("encoded len %d > maxBytes %d", len(raw), maxBytes)
		}
		got := decodeSnapshot(t, raw)
		if len(got.Items) != 1 || !got.Truncated {
			t.Fatalf("expected 1 truncated item, got %d truncated=%v", len(got.Items), got.Truncated)
		}
		if !utf8.ValidString(got.Items[0].Content) {
			t.Fatalf("truncated content is not valid UTF-8")
		}
		if !strings.Contains(got.Items[0].Content, truncatedContentSuffix) {
			t.Fatalf("expected truncation marker in content: %q", got.Items[0].Content)
		}
		if !strings.Contains(string(got.Items[0].Data), `"_truncated":true`) || !strings.Contains(string(got.Items[0].Data), `"name":"read_file"`) {
			t.Fatalf("expected trimmed data with preserved metadata, got %s", got.Items[0].Data)
		}
	})

	t.Run("trimItemDataForBudget drops oversized nested objects under scalar keys", func(t *testing.T) {
		snap := assistant.SessionSnapshot{
			Session: assistant.Session{ID: "s-1"},
			Items: []assistant.Item{{
				SessionID: "s-1",
				Seq:       2,
				ID:        "nested-1",
				TurnID:    "t-1",
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemFailed,
				Content:   "failed",
				Data:      json.RawMessage(`{"name":"exec","error":{"message":"` + strings.Repeat("e", 3000) + `"},"status":["a","b"],"exitCode":2}`),
			}},
			Turns:    []assistant.Turn{{ID: "t-1", SessionID: "s-1", Status: assistant.TurnFailed}},
			EventSeq: 2,
		}
		maxBytes := 900
		raw, err := fitSnapshotResponse(snap, itemsInput{SessionID: "s-1", Limit: 10}, maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxBytes {
			t.Fatalf("encoded len %d > maxBytes %d", len(raw), maxBytes)
		}
		got := decodeSnapshot(t, raw)
		dataStr := string(got.Items[0].Data)
		if strings.Contains(dataStr, `"error"`) || strings.Contains(dataStr, `"status"`) {
			t.Fatalf("expected non-scalar nested fields dropped, got %s", dataStr)
		}
		if !strings.Contains(dataStr, `"name":"exec"`) || !strings.Contains(dataStr, `"exitCode":2`) || !strings.Contains(dataStr, `"_truncated":true`) {
			t.Fatalf("expected scalar metadata preserved, got %s", dataStr)
		}
	})

	t.Run("before takes precedence over after when both cursors are set", func(t *testing.T) {
		snap := makeSnapshotFixture(6, 400, "")
		maxBytes := 1800
		raw, err := fitSnapshotResponse(snap, itemsInput{SessionID: "s-1", After: 1, Before: 7, Limit: 100}, maxBytes)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxBytes {
			t.Fatalf("encoded len %d > maxBytes %d", len(raw), maxBytes)
		}
		got := decodeSnapshot(t, raw)
		if !got.HasEarlier || !got.Truncated {
			t.Fatalf("expected backward precedence hasEarlier=true truncated=true, got %+v", got)
		}
		if got.Items[len(got.Items)-1].Seq != 6 {
			t.Fatalf("expected contiguous tail ending at seq 6, got %d", got.Items[len(got.Items)-1].Seq)
		}
	})
}
