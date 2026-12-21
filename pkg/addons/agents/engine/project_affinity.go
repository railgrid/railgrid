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

package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

type toolProjectSignal struct {
	project string
	mutated bool
	created bool
}

var appsMutatingTools = map[string]bool{
	"write_file":          true,
	"edit_file":           true,
	"delete_file":         true,
	"sync_development":    true,
	"restart_development": true,
	"promote_project":     true,
	"exec_development":    true,
}

var appsReadProjectTools = map[string]bool{
	"get_project":        true,
	"list_files":         true,
	"read_file":          true,
	"development_status": true,
	"development_logs":   true,
	"list_checkpoints":   true,
}

func (a *Adapter) syncSessionProjects(ctx context.Context, session assistant.Session, turn assistant.Turn) {
	if a.store == nil || a.engine == nil || Background(turn.Trigger) {
		return
	}
	if _, isSQ := parseSideQuestionSettings(session.Settings); isSQ {
		return
	}
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	unlock := a.lockSessionProject(session.Scope.Cluster, session.ID)
	defer unlock()
	current, err := a.engine.Session(syncCtx, session.Scope, system("system"), session.ID)
	if err != nil || current.ItemSeq <= 0 {
		return
	}
	if _, isSQ := parseSideQuestionSettings(current.Settings); isSQ || HasEdgeWorkspace(current) {
		return
	}
	signals, err := a.turnProjectSignals(syncCtx, session.Scope.Cluster, session.ID, turn.ID, current.ItemSeq)
	if err != nil || len(signals) == 0 {
		return
	}
	nextRaw, changed := mergeSessionProjectSettings(current.Settings, signals)
	if !changed {
		return
	}
	if _, err := a.engine.EditSession(syncCtx, current.Scope, system("system"), current.ID, assistantstore.SessionUpdate{
		Settings: nextRaw,
	}); err != nil {
		klog.FromContext(syncCtx).V(4).Info("Failed to sync session project settings", "cluster", current.Scope.Cluster, "sessionID", current.ID, "err", err)
	}
}

func (a *Adapter) lockSessionProject(cluster, sessionID string) func() {
	key := cluster + "\x00" + sessionID
	a.projectLockMu.Lock()
	if a.projectLocks == nil {
		a.projectLocks = map[string]*sessionProjectLock{}
	}
	entry := a.projectLocks[key]
	if entry == nil {
		entry = &sessionProjectLock{}
		a.projectLocks[key] = entry
	}
	entry.refs++
	a.projectLockMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		a.projectLockMu.Lock()
		entry.refs--
		if entry.refs == 0 && a.projectLocks[key] == entry {
			delete(a.projectLocks, key)
		}
		a.projectLockMu.Unlock()
	}
}

func (a *Adapter) turnProjectSignals(ctx context.Context, cluster, sessionID, turnID string, itemSeq int64) ([]toolProjectSignal, error) {
	const pageLimit = 200
	before := itemSeq + 1
	var reversedPages [][]toolProjectSignal
	seenTurn := false
	for {
		items, err := a.store.ListItems(ctx, cluster, sessionID, assistantstore.ListOptions{
			Before: before,
			Limit:  pageLimit,
		})
		if err != nil || len(items) == 0 {
			return flattenReversedSignalPages(reversedPages), err
		}
		var pageSignals []toolProjectSignal
		for _, item := range items {
			if item.TurnID != turnID {
				continue
			}
			seenTurn = true
			if sig, ok := extractProjectSignalFromItem(item); ok {
				pageSignals = append(pageSignals, sig)
			}
		}
		if len(pageSignals) > 0 {
			reversedPages = append(reversedPages, pageSignals)
		}
		firstSeq := items[0].Seq
		oldestTurn := items[0].TurnID
		if len(items) < pageLimit || firstSeq <= 1 || firstSeq >= before || (seenTurn && oldestTurn != "" && oldestTurn != turnID) {
			break
		}
		before = firstSeq
	}
	return flattenReversedSignalPages(reversedPages), nil
}

func flattenReversedSignalPages(pages [][]toolProjectSignal) []toolProjectSignal {
	if len(pages) == 0 {
		return nil
	}
	total := 0
	for _, p := range pages {
		total += len(p)
	}
	out := make([]toolProjectSignal, 0, total)
	for i := len(pages) - 1; i >= 0; i-- {
		out = append(out, pages[i]...)
	}
	return out
}

// RecordHarnessProjectToolCall persists thread <-> Railgrid Project affinity
// immediately when an apps__* tool executes successfully through the harness
// MCP gateway, independent of how each ACP harness formats tool-call events.
func (a *Adapter) RecordHarnessProjectToolCall(ctx context.Context, scope assistant.Scope, turn assistant.Turn, toolName string, args json.RawMessage, result string) {
	if a.engine == nil || Background(turn.Trigger) {
		return
	}
	sig, ok := extractProjectSignal(toolName, string(args), result)
	if !ok {
		return
	}
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	unlock := a.lockSessionProject(scope.Cluster, turn.SessionID)
	defer unlock()
	current, err := a.engine.Session(syncCtx, scope, system("system"), turn.SessionID)
	if err != nil {
		return
	}
	if _, isSQ := parseSideQuestionSettings(current.Settings); isSQ || HasEdgeWorkspace(current) {
		return
	}
	nextRaw, changed := mergeSessionProjectSettings(current.Settings, []toolProjectSignal{sig})
	if !changed {
		return
	}
	if _, err := a.engine.EditSession(syncCtx, current.Scope, system("system"), current.ID, assistantstore.SessionUpdate{
		Settings: nextRaw,
	}); err != nil {
		klog.FromContext(syncCtx).V(4).Info("Failed to record harness project tool call", "cluster", current.Scope.Cluster, "sessionID", current.ID, "tool", toolName, "err", err)
	}
}

func appsToolShortName(rawName string) (string, bool) {
	name := strings.TrimSpace(rawName)
	lower := strings.ToLower(name)
	for _, prefix := range []string{
		"apps__",
		"platform: apps__",
		"platform:apps__",
		"mcp__platform__apps__",
		"mcp tool apps__",
	} {
		if strings.HasPrefix(lower, prefix) {
			short := strings.TrimSpace(name[len(prefix):])
			return short, short != ""
		}
	}
	return "", false
}

func unwrapToolArguments(obj map[string]any) map[string]any {
	if obj == nil {
		return nil
	}
	for _, key := range []string{"arguments", "Arguments"} {
		if nested, ok := obj[key]; ok {
			if decoded := decodeToolObject(nested); decoded != nil {
				return decoded
			}
		}
	}
	return obj
}

func extractProjectSignal(rawName string, args any, result any) (toolProjectSignal, bool) {
	shortName, ok := appsToolShortName(rawName)
	if !ok {
		return toolProjectSignal{}, false
	}
	parsedArgs := unwrapToolArguments(decodeToolObject(args))
	parsedResult := decodeToolObject(result)

	if shortName == "create_project" {
		project := projectNameFromMap(parsedResult)
		if project == "" {
			project = projectNameFromMap(parsedArgs)
		}
		if project == "" {
			return toolProjectSignal{}, false
		}
		return toolProjectSignal{project: project, mutated: true, created: true}, true
	}

	if appsMutatingTools[shortName] {
		project := projectNameFromMap(parsedArgs)
		if project == "" {
			project = projectNameFromMap(parsedResult)
		}
		if project == "" {
			return toolProjectSignal{}, false
		}
		return toolProjectSignal{project: project, mutated: true}, true
	}

	if appsReadProjectTools[shortName] {
		project := projectNameFromMap(parsedArgs)
		if project == "" {
			project = projectNameFromMap(parsedResult)
		}
		if project == "" {
			return toolProjectSignal{}, false
		}
		return toolProjectSignal{project: project}, true
	}

	return toolProjectSignal{}, false
}

func extractProjectSignalFromItem(item assistant.Item) (toolProjectSignal, bool) {
	if item.Type != assistant.ItemToolCall || item.Status != assistant.ItemCompleted || len(item.Data) == 0 {
		return toolProjectSignal{}, false
	}
	var data map[string]any
	if err := json.Unmarshal(item.Data, &data); err != nil || data == nil {
		return toolProjectSignal{}, false
	}
	rawName, _ := data["name"].(string)
	return extractProjectSignal(rawName, data["arguments"], item.Content)
}

func decodeToolObject(raw any) map[string]any {
	switch v := raw.(type) {
	case map[string]any:
		return v
	case string:
		trimmed := strings.TrimSpace(v)
		if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
			return nil
		}
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return nil
		}
		switch m := parsed.(type) {
		case map[string]any:
			return m
		case []any:
			for _, entry := range m {
				obj, _ := entry.(map[string]any)
				if obj == nil {
					continue
				}
				if text, ok := obj["text"].(string); ok {
					if nested := decodeToolObject(text); nested != nil {
						return nested
					}
				}
			}
		}
	}
	return nil
}

func projectNameFromMap(obj map[string]any) string {
	if obj == nil {
		return ""
	}
	for _, key := range []string{"project", "name"} {
		val, ok := obj[key]
		if !ok || val == nil {
			continue
		}
		switch typed := val.(type) {
		case string:
			if trimmed := strings.TrimSpace(typed); trimmed != "" {
				return trimmed
			}
		case map[string]any:
			if nested, ok := typed["name"].(string); ok {
				if trimmed := strings.TrimSpace(nested); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func mergeSessionProjectSettings(raw json.RawMessage, signals []toolProjectSignal) (json.RawMessage, bool) {
	if len(signals) == 0 {
		return nil, false
	}
	settings := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
			settings = map[string]any{}
		}
	}

	unlinked, _ := settings["projectUnlinked"].(bool)
	hasMutation := false
	for _, sig := range signals {
		if sig.created || sig.mutated {
			hasMutation = true
			break
		}
	}
	if unlinked && !hasMutation {
		return nil, false
	}

	prevPrimary, _ := settings["project"].(string)
	prevPrimary = strings.TrimSpace(prevPrimary)
	prevList := existingSessionProjects(settings)

	merged := make([]string, len(prevList))
	copy(merged, prevList)
	for _, sig := range signals {
		clean := strings.TrimSpace(sig.project)
		if clean == "" {
			continue
		}
		promote := sig.created || sig.mutated || len(merged) == 0
		merged = mergeProjectIntoList(merged, clean, promote)
	}
	if len(merged) == 0 {
		return nil, false
	}

	if !unlinked && prevPrimary == merged[0] && reflect.DeepEqual(prevList, merged) {
		return nil, false
	}

	delete(settings, "projectUnlinked")
	settings["project"] = merged[0]
	settings["projects"] = merged

	encoded, err := json.Marshal(settings)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func existingSessionProjects(settings map[string]any) []string {
	var out []string
	seen := map[string]struct{}{}
	appendUnique := func(raw string) {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	if primary, ok := settings["project"].(string); ok {
		appendUnique(primary)
	}
	if rawList, ok := settings["projects"].([]any); ok {
		for _, item := range rawList {
			if s, ok := item.(string); ok {
				appendUnique(s)
			}
		}
	}
	return out
}

func mergeProjectIntoList(list []string, project string, promoteFront bool) []string {
	if project == "" {
		return list
	}
	if !promoteFront {
		for _, existing := range list {
			if existing == project {
				return list
			}
		}
		return append(list, project)
	}
	next := make([]string, 0, len(list)+1)
	next = append(next, project)
	for _, existing := range list {
		if existing != project {
			next = append(next, existing)
		}
	}
	return next
}
