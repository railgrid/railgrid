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
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

const truncatedContentSuffix = "\n… [truncated: exceeded snapshot size limit]"

type snapshotResponse struct {
	Session    assistant.Session   `json:"session"`
	Items      []assistant.Item    `json:"items"`
	Turns      []assistant.Turn    `json:"turns"`
	Requests   []assistant.Request `json:"requests"`
	Events     []assistant.Event   `json:"events"`
	EventSeq   int64               `json:"eventSeq"`
	HasEarlier bool                `json:"hasEarlier"`
	Truncated  bool                `json:"truncated,omitempty"`
}

func filterTurnsForItems(turns []assistant.Turn, items []assistant.Item, activeTurnID string) []assistant.Turn {
	if len(turns) == 0 {
		return []assistant.Turn{}
	}
	keep := make(map[string]struct{}, len(items)+1)
	if activeTurnID != "" {
		keep[activeTurnID] = struct{}{}
	}
	for i := range items {
		if items[i].TurnID != "" {
			keep[items[i].TurnID] = struct{}{}
		}
	}
	out := make([]assistant.Turn, 0, min(len(turns), len(keep)))
	for _, t := range turns {
		if _, ok := keep[t.ID]; ok {
			out = append(out, t)
		}
	}
	return out
}

func trimItemDataForBudget(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil
	}
	trimmed := map[string]any{"_truncated": true}
	for _, key := range []string{"name", "callID", "error", "exitCode", "durationMS", "kind", "title", "status"} {
		v, ok := obj[key]
		if !ok {
			continue
		}
		switch typed := v.(type) {
		case bool, float64:
			trimmed[key] = typed
		case string:
			if len(typed) <= 256 {
				trimmed[key] = typed
			}
		}
	}
	data, err := json.Marshal(trimmed)
	if err != nil {
		return nil
	}
	return data
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// fitSnapshotResponse marshals snap for the items verb, trimming items to fit
// within maxBytes so long or tool-heavy threads keep loading instead of
// failing with result_limit.
func fitSnapshotResponse(snap assistant.SessionSnapshot, in itemsInput, maxBytes int) (json.RawMessage, error) {
	limit := store.ClampLimit(in.Limit)
	// Match store.ListOptions precedence: Before > 0 takes priority over After > 0.
	forward := in.After > 0 && in.Before == 0
	marshal := func(items []assistant.Item, trimmedFront, truncated bool) ([]byte, error) {
		hasEarlier := !forward && len(items) > 0 && items[0].Seq > 1 && (trimmedFront || len(snap.Items) >= limit)
		turns := snap.Turns
		if truncated {
			turns = filterTurnsForItems(snap.Turns, items, snap.Session.ActiveTurnID)
		}
		return json.Marshal(snapshotResponse{
			Session:    snap.Session,
			Items:      nonNil(items),
			Turns:      nonNil(turns),
			Requests:   nonNil(snap.Requests),
			Events:     nonNil(snap.Events),
			EventSeq:   snap.EventSeq,
			HasEarlier: hasEarlier,
			Truncated:  truncated,
		})
	}

	raw, err := marshal(snap.Items, false, false)
	if err != nil || len(raw) <= maxBytes || len(snap.Items) == 0 {
		return json.RawMessage(raw), err
	}

	n := len(snap.Items)
	if !forward {
		// Tail or backward pagination: drop the oldest items so the newest stay contiguous.
		var bestRaw []byte
		lo, hi := 1, n-1
		for lo <= hi {
			mid := lo + (hi-lo)/2
			cand, err := marshal(snap.Items[mid:], true, true)
			if err == nil && len(cand) <= maxBytes {
				bestRaw = cand
				hi = mid - 1
			} else {
				lo = mid + 1
			}
		}
		if len(bestRaw) > 0 {
			return json.RawMessage(bestRaw), nil
		}
	} else {
		// Forward pagination: drop the newest items so there is no gap after in.After.
		var bestRaw []byte
		lo, hi := 1, n-1
		for lo <= hi {
			mid := lo + (hi-lo)/2
			cand, err := marshal(snap.Items[:mid], false, true)
			if err == nil && len(cand) <= maxBytes {
				bestRaw = cand
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if len(bestRaw) > 0 {
			return json.RawMessage(bestRaw), nil
		}
	}

	// Even a single boundary item exceeds maxBytes: trim its Data and Content
	// on a valid UTF-8 boundary so the thread remains readable.
	trimmed := snap.Items[n-1]
	trimmedFront := true
	if forward {
		trimmed = snap.Items[0]
		trimmedFront = false
	} else if n == 1 {
		trimmedFront = false
	}
	trimmed.Data = trimItemDataForBudget(trimmed.Data)

	origContent := trimmed.Content
	cand, err := marshal([]assistant.Item{trimmed}, trimmedFront, true)
	if err == nil && len(cand) <= maxBytes {
		return json.RawMessage(cand), nil
	}

	if len(origContent) > 0 {
		// Binary search the longest UTF-8 prefix of Content that fits with the suffix.
		var bestSingle []byte
		lo, hi := 0, len(origContent)-1
		for lo <= hi {
			mid := lo + (hi-lo)/2
			trimmed.Content = truncateUTF8(origContent, mid) + truncatedContentSuffix
			c, cErr := marshal([]assistant.Item{trimmed}, trimmedFront, true)
			if cErr == nil && len(c) <= maxBytes {
				bestSingle = c
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if len(bestSingle) > 0 {
			return json.RawMessage(bestSingle), nil
		}
	}

	// If even empty content with trimmed data does not fit, drop the suffix too.
	trimmed.Content = ""
	if c, cErr := marshal([]assistant.Item{trimmed}, trimmedFront, true); cErr == nil && len(c) <= maxBytes {
		return json.RawMessage(c), nil
	}
	// Fall back to the original payload so serve() returns result_limit.
	return json.RawMessage(raw), nil
}
