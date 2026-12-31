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
	"regexp"
	"strings"
	"time"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

type toolProjectSignal struct {
	project string
	mutated bool
	created bool
}

var appsMutatingTools = map[string]bool{
	"select_project_template": true,
	"write_file":              true,
	"edit_file":               true,
	"delete_file":             true,
	"sync_development":        true,
	"restart_development":     true,
	"promote_project":         true,
	"exec_development":        true,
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

func extractProjectSignals(items []assistant.Item) []toolProjectSignal {
	var signals []toolProjectSignal
	for _, item := range items {
		if sig, ok := extractProjectSignalFromItem(item); ok {
			signals = append(signals, sig)
		}
	}
	return signals
}

// RecordHarnessProjectToolCall persists thread <-> Railgrid Project affinity
// immediately when a mutating or creating apps__* tool executes successfully
// through the harness MCP gateway, independent of how each ACP harness formats
// tool-call events.
func (a *Adapter) RecordHarnessProjectToolCall(ctx context.Context, scope assistant.Scope, turn assistant.Turn, toolName string, args json.RawMessage, result string) {
	a.RecordProjectToolCall(ctx, scope, turn, toolName, args, result)
}

// RecordProjectToolCall persists thread <-> Railgrid Project affinity
// immediately when a mutating or creating apps__* tool executes successfully
// for either Harness or Model runtimes.
func (a *Adapter) RecordProjectToolCall(ctx context.Context, scope assistant.Scope, turn assistant.Turn, toolName string, args json.RawMessage, result string) {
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
	if IsHiddenChildSession(current.Settings) || HasEdgeWorkspace(current) {
		return
	}
	nextRaw, changed := mergeSessionProjectSettings(current.Settings, []toolProjectSignal{sig})
	if !changed {
		return
	}
	patch, ok := buildProjectAffinityPatch(current.Settings, nextRaw)
	if !ok {
		return
	}
	if _, err := a.engine.EditSession(syncCtx, current.Scope, system("system"), current.ID, assistantstore.SessionUpdate{
		SettingsPatch: patch,
	}); err != nil {
		klog.FromContext(syncCtx).V(4).Info("Failed to record project tool call", "cluster", current.Scope.Cluster, "sessionID", current.ID, "tool", toolName, "err", err)
	}
}

// projectToolMiddleware wraps approved, non-replayed Model runtime tool calls
// so creating/mutating apps__* tools immediately persist affinity and journal
// EventSessionUpdated mid-turn.
func (a *Adapter) projectToolMiddleware(scope assistant.Scope, turn assistant.Turn) tools.Middleware {
	return func(t tools.Tool) tools.Tool {
		if _, ok := appsToolShortName(t.Name); !ok {
			return t
		}
		orig := t.Exec
		t.Exec = func(ctx context.Context, args json.RawMessage) (string, error) {
			out, err := orig(ctx, args)
			if err == nil {
				a.RecordProjectToolCall(ctx, scope, turn, t.Name, args, out)
			}
			return out, err
		}
		return t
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

var httpErrorStatusRE = regexp.MustCompile(`(?i)\bHTTP\s+[45]\d\d\b`)

func extractProjectSignal(rawName string, args any, result any) (toolProjectSignal, bool) {
	shortName, ok := appsToolShortName(rawName)
	if !ok {
		return toolProjectSignal{}, false
	}
	parsedArgs := unwrapToolArguments(decodeToolObject(args))
	parsedResult := decodeToolObject(result)

	if shortName == "create_project" {
		if isProjectToolResultError(result, parsedResult) {
			return toolProjectSignal{}, false
		}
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
		if isProjectToolResultError(result, parsedResult) {
			return toolProjectSignal{}, false
		}
		project := projectNameFromMap(parsedArgs)
		if project == "" {
			project = projectNameFromMap(parsedResult)
		}
		if project == "" {
			return toolProjectSignal{}, false
		}
		return toolProjectSignal{project: project, mutated: true}, true
	}

	return toolProjectSignal{}, false
}

func isProjectConflictCode(code string) bool {
	switch strings.TrimSpace(code) {
	case "OwnedBySiblingProject", "OutsideProjectClosure":
		return true
	default:
		return false
	}
}

func isProjectToolResultErrorText(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if httpErrorStatusRE.MatchString(trimmed) {
		return true
	}
	return strings.Contains(trimmed, "OwnedBySiblingProject") ||
		strings.Contains(trimmed, "OutsideProjectClosure")
}

func extractMCPText(raw any) string {
	s, ok := raw.(string)
	if !ok {
		return ""
	}
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "[") {
		return trimmed
	}
	var entries []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
		return trimmed
	}
	var parts []string
	for _, entry := range entries {
		if text, ok := entry["text"].(string); ok && strings.TrimSpace(text) != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

func isProjectToolResultError(raw any, obj map[string]any) bool {
	if obj == nil {
		return isProjectToolResultErrorText(extractMCPText(raw))
	}
	if errVal, ok := obj["error"]; ok && errVal != nil {
		switch v := errVal.(type) {
		case bool:
			if v {
				return true
			}
		case string:
			if strings.TrimSpace(v) != "" {
				return true
			}
		case map[string]any:
			return true
		}
	}
	if conflict, ok := obj["conflict"].(map[string]any); ok {
		if code, _ := conflict["code"].(string); isProjectConflictCode(code) {
			return true
		}
	}
	if details, ok := obj["details"].(map[string]any); ok {
		if conflict, ok := details["conflict"].(map[string]any); ok {
			if code, _ := conflict["code"].(string); isProjectConflictCode(code) {
				return true
			}
		}
	}
	return false
}

func extractProjectSignalFromItem(item assistant.Item) (toolProjectSignal, bool) {
	if item.Type != assistant.ItemToolCall || item.Status != assistant.ItemCompleted || len(item.Data) == 0 {
		return toolProjectSignal{}, false
	}
	var data map[string]any
	if err := json.Unmarshal(item.Data, &data); err != nil || data == nil {
		return toolProjectSignal{}, false
	}
	if errFlag, _ := data["error"].(bool); errFlag {
		return toolProjectSignal{}, false
	}
	if errStr, _ := data["error"].(string); strings.TrimSpace(errStr) != "" {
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
	var actionable []toolProjectSignal
	for _, sig := range signals {
		if !sig.created && !sig.mutated {
			continue
		}
		clean := strings.TrimSpace(sig.project)
		if clean == "" {
			continue
		}
		sig.project = clean
		actionable = append(actionable, sig)
	}
	if len(actionable) == 0 {
		return nil, false
	}

	settings := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
			settings = map[string]any{}
		}
	}

	prevProject, _ := settings["project"].(string)
	prevProject = strings.TrimSpace(prevProject)
	prevFolder, _ := settings["folder"].(string)
	prevFolder = strings.TrimSpace(prevFolder)
	unlinked, _ := settings["projectUnlinked"].(bool)
	prevTouched := existingTouchedProjects(settings)

	nextProject := prevProject
	if prevProject == "" && !unlinked && prevFolder == "" {
		for _, sig := range actionable {
			if sig.created {
				nextProject = sig.project
				break
			}
		}
	}

	nextTouched := make([]string, len(prevTouched))
	copy(nextTouched, prevTouched)
	for _, sig := range actionable {
		nextTouched = appendUniqueProject(nextTouched, sig.project)
	}

	projectChanged := nextProject != prevProject
	touchedChanged := !reflect.DeepEqual(prevTouched, nextTouched)
	if !projectChanged && !touchedChanged {
		return nil, false
	}

	if projectChanged {
		settings["project"] = nextProject
	}
	if touchedChanged {
		settings["touchedProjects"] = nextTouched
	}

	encoded, err := json.Marshal(settings)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

// buildProjectAffinityPatch builds a SettingsPatch containing only the keys
// that changed (project and/or touchedProjects), preserving all sibling keys
// (folder, projectUnlinked, reasoningEffortByModel, hidden, etc.).
func buildProjectAffinityPatch(currentRaw, mergedRaw json.RawMessage) (json.RawMessage, bool) {
	var mergedObj map[string]any
	if err := json.Unmarshal(mergedRaw, &mergedObj); err != nil || mergedObj == nil {
		return nil, false
	}
	currentObj := map[string]any{}
	if len(currentRaw) > 0 {
		if err := json.Unmarshal(currentRaw, &currentObj); err != nil || currentObj == nil {
			currentObj = map[string]any{}
		}
	}
	patchObj := map[string]any{}

	prevProject, _ := currentObj["project"].(string)
	prevProject = strings.TrimSpace(prevProject)
	nextProject, _ := mergedObj["project"].(string)
	nextProject = strings.TrimSpace(nextProject)
	if nextProject != "" && nextProject != prevProject {
		patchObj["project"] = nextProject
	}

	prevTouched := existingTouchedProjects(currentObj)
	nextTouched := existingTouchedProjects(mergedObj)
	if !reflect.DeepEqual(prevTouched, nextTouched) {
		patchObj["touchedProjects"] = nextTouched
	}

	if len(patchObj) == 0 {
		return nil, false
	}
	encoded, err := json.Marshal(patchObj)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func existingTouchedProjects(settings map[string]any) []string {
	var out []string
	rawList, ok := settings["touchedProjects"].([]any)
	if !ok {
		return out
	}
	for _, item := range rawList {
		if s, ok := item.(string); ok {
			out = appendUniqueProject(out, s)
		}
	}
	return out
}

func appendUniqueProject(list []string, project string) []string {
	clean := strings.TrimSpace(project)
	if clean == "" {
		return list
	}
	for _, existing := range list {
		if existing == clean {
			return list
		}
	}
	return append(list, clean)
}
