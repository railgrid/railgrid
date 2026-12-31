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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

const (
	// ToolSearchName is the meta-tool that searches and loads deferred tool
	// schemas into the conversation without mutating Request.Tools.
	ToolSearchName = "tool_search"
	// CallToolName is the meta-tool that invokes a deferred tool already
	// assembled with approval, middleware, and ledger wrappers.
	CallToolName = "call_tool"

	defaultDeferredMinTools    = 20
	defaultDeferredMinTokens   = 6000
	defaultToolSearchLimit     = 8
	maxToolSearchLimit         = 20
	maxCatalogShortNamesPerGrp = 16
)

// DeferredConfig controls when deferrable tools move behind tool_search and
// call_tool. Deferral activates when deferrable tool count reaches MinTools OR
// their estimated schema+description+instruction tokens reach MinTokens.
type DeferredConfig struct {
	MinTools  int
	MinTokens int
}

// DefaultDeferredConfig returns the default auto-activation thresholds.
func DefaultDeferredConfig() DeferredConfig {
	return DeferredConfig{
		MinTools:  defaultDeferredMinTools,
		MinTokens: defaultDeferredMinTokens,
	}
}

func estTokens(s string) int { return (utf8.RuneCountInString(s) + 3) / 4 }

// PartitionDeferred splits already-assembled tools into eager tools and
// prefix-stable deferred tools behind tool_search and call_tool.
//
// Call this AFTER AssembleUsable so every deferred tool keeps its approval,
// middleware, and ledger wrappers; tool_search and call_tool themselves are
// intentionally left unwrapped so ledger entries are never double-recorded.
func PartitionDeferred(assembled []Tool, groupInstructions map[string][]string, cfg DeferredConfig) (toolsOut []Tool, systemParts []string) {
	if cfg.MinTools <= 0 {
		cfg.MinTools = defaultDeferredMinTools
	}
	if cfg.MinTokens <= 0 {
		cfg.MinTokens = defaultDeferredMinTokens
	}

	var eager []Tool
	var deferrable []Tool
	deferredGroups := map[string][]Tool{}
	deferrableTokens := 0

	for _, t := range assembled {
		if t.DeferredGroup == "" {
			eager = append(eager, t)
			continue
		}
		deferrable = append(deferrable, t)
		deferredGroups[t.DeferredGroup] = append(deferredGroups[t.DeferredGroup], t)
		deferrableTokens += estTokens(t.Name) + estTokens(t.Description) + estTokens(string(t.Schema))
	}
	for grp := range deferredGroups {
		for _, line := range groupInstructions[grp] {
			deferrableTokens += estTokens(line)
		}
	}

	hasMetaCollision := false
	for _, t := range eager {
		if t.Name == ToolSearchName || t.Name == CallToolName {
			hasMetaCollision = true
			break
		}
	}
	if len(deferrable) == 0 || hasMetaCollision || (len(deferrable) < cfg.MinTools && deferrableTokens < cfg.MinTokens) {
		return assembled, sortedGroupInstructionsFor(groupInstructions, deferredGroups)
	}

	// Deterministic indexing for cache-stable catalog output and search ties.
	byName := make(map[string]Tool, len(deferrable))
	eagerNames := make(map[string]bool, len(eager))
	anyWrite := false
	for _, t := range eager {
		eagerNames[t.Name] = true
	}
	for _, t := range deferrable {
		byName[t.Name] = t
		if t.Effect == assistant.ToolWrite {
			anyWrite = true
		}
	}

	groupNames := make([]string, 0, len(deferredGroups))
	for grp := range deferredGroups {
		sort.Slice(deferredGroups[grp], func(i, j int) bool {
			return deferredGroups[grp][i].Name < deferredGroups[grp][j].Name
		})
		groupNames = append(groupNames, grp)
	}
	sort.Strings(groupNames)

	sortedDeferred := make([]Tool, 0, len(deferrable))
	for _, grp := range groupNames {
		sortedDeferred = append(sortedDeferred, deferredGroups[grp]...)
	}

	catalog := buildDeferredCatalog(groupNames, deferredGroups)
	systemParts = append(systemParts, catalog)

	toolSearch := buildToolSearchTool(sortedDeferred, byName, groupInstructions)
	callTool := buildCallTool(byName, eagerNames, anyWrite)

	out := make([]Tool, 0, len(eager)+2)
	out = append(out, eager...)
	out = append(out, toolSearch, callTool)
	return out, systemParts
}

// sortedGroupInstructionsFor returns instructions in deterministic sorted
// group order for groups present in include (non-empty deferred groups).
func sortedGroupInstructionsFor(all map[string][]string, include map[string][]Tool) []string {
	if len(all) == 0 || len(include) == 0 {
		return nil
	}
	keys := make([]string, 0, len(include))
	for k := range include {
		if len(all[k]) == 0 {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		out = append(out, all[k]...)
	}
	return out
}

func shortToolName(group, full string) string {
	prefix := group + "__"
	if strings.HasPrefix(full, prefix) {
		return strings.TrimPrefix(full, prefix)
	}
	if idx := strings.Index(full, "__"); idx >= 0 && idx+2 < len(full) {
		return full[idx+2:]
	}
	return full
}

func buildDeferredCatalog(groupNames []string, byGroup map[string][]Tool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Additional workspace tools are deferred behind `%s` and `%s` to keep context lean.\n", ToolSearchName, CallToolName)
	fmt.Fprintf(&b, "Always call `%s` to inspect a tool's exact inputSchema before calling `%s`; never guess arguments.\n\n", ToolSearchName, CallToolName)
	b.WriteString("Deferred tool groups:")
	for _, grp := range groupNames {
		list := byGroup[grp]
		names := make([]string, 0, min(len(list), maxCatalogShortNamesPerGrp))
		for i, t := range list {
			if i >= maxCatalogShortNamesPerGrp {
				break
			}
			names = append(names, shortToolName(grp, t.Name))
		}
		fmt.Fprintf(&b, "\n- %s (%d tools): %s", grp, len(list), strings.Join(names, ", "))
		if extra := len(list) - len(names); extra > 0 {
			fmt.Fprintf(&b, " … (+%d more)", extra)
		}
	}
	return b.String()
}

type toolSearchSchemaItem struct {
	Name        string          `json:"name"`
	Group       string          `json:"group"`
	Effect      string          `json:"effect"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func tokenizeSearch(s string) []string {
	s = strings.ToLower(s)
	return strings.FieldsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
}

func buildToolSearchTool(sortedDeferred []Tool, byName map[string]Tool, groupInstructions map[string][]string) Tool {
	return Tool{
		Name:        ToolSearchName,
		Description: "Search deferred workspace tools by keyword, group, or exact name and return their exact descriptions, inputSchemas, and group instructions. Call this before using call_tool.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"query":{"type":"string","description":"Keyword search across tool names, groups, and descriptions"},` +
			`"group":{"type":"string","description":"Optional exact deferred group name to filter by"},` +
			`"names":{"type":"array","items":{"type":"string"},"description":"Optional exact full tool names to load schemas for"},` +
			`"limit":{"type":"integer","description":"Maximum tools to return (default 8, max 20)"}}}`),
		Effect:   assistant.ToolRead,
		Approval: ApprovalNever,
		Exec: func(_ context.Context, rawArgs json.RawMessage) (string, error) {
			var in struct {
				Query string   `json:"query"`
				Group string   `json:"group"`
				Names []string `json:"names"`
				Limit int      `json:"limit"`
			}
			if len(bytes.TrimSpace(rawArgs)) > 0 {
				if err := json.Unmarshal(rawArgs, &in); err != nil {
					return "", fmt.Errorf("invalid tool_search arguments: %w", err)
				}
			}
			limit := in.Limit
			if limit <= 0 {
				limit = defaultToolSearchLimit
			}
			if limit > maxToolSearchLimit {
				limit = maxToolSearchLimit
			}

			query := strings.TrimSpace(in.Query)
			queryLower := strings.ToLower(query)
			tokens := tokenizeSearch(query)
			groupFilter := strings.TrimSpace(in.Group)

			type scored struct {
				tool  Tool
				score int
			}
			selected := make(map[string]bool)
			var matches []scored

			// Exact requested names first.
			for _, rawName := range in.Names {
				n := strings.TrimSpace(rawName)
				if t, ok := byName[n]; ok && !selected[t.Name] {
					selected[t.Name] = true
					matches = append(matches, scored{tool: t, score: 1000})
				}
			}

			hasCriteria := query != "" || groupFilter != "" || len(in.Names) > 0
			if !hasCriteria {
				for _, t := range sortedDeferred {
					matches = append(matches, scored{tool: t, score: 1})
				}
			} else if query != "" || groupFilter != "" {
				for _, t := range sortedDeferred {
					if selected[t.Name] {
						continue
					}
					if groupFilter != "" && !strings.EqualFold(t.DeferredGroup, groupFilter) {
						continue
					}
					score := 0
					queryScore := 0
					if groupFilter != "" && strings.EqualFold(t.DeferredGroup, groupFilter) {
						score += 50
					}
					if query != "" {
						nameLower := strings.ToLower(t.Name)
						shortLower := strings.ToLower(shortToolName(t.DeferredGroup, t.Name))
						grpLower := strings.ToLower(t.DeferredGroup)
						descLower := strings.ToLower(t.Description)
						switch {
						case nameLower == queryLower:
							queryScore += 100
						case shortLower == queryLower:
							queryScore += 80
						}
						for _, tok := range tokens {
							if strings.Contains(nameLower, tok) || strings.Contains(grpLower, tok) {
								queryScore += 40
							}
							if strings.Contains(descLower, tok) {
								queryScore += 15
							}
						}
						score += queryScore
					}
					if (groupFilter != "" && query != "" && queryScore == 0) || score == 0 {
						continue
					}
					selected[t.Name] = true
					matches = append(matches, scored{tool: t, score: score})
				}
			}

			sort.Slice(matches, func(i, j int) bool {
				if matches[i].score != matches[j].score {
					return matches[i].score > matches[j].score
				}
				return matches[i].tool.Name < matches[j].tool.Name
			})

			total := len(matches)
			if total > 0 {
				recordToolSearch("hit")
			} else {
				recordToolSearch("miss")
			}
			if len(matches) > limit {
				matches = matches[:limit]
			}

			items := make([]toolSearchSchemaItem, 0, len(matches))
			instrOut := map[string]string{}
			for _, m := range matches {
				t := m.tool
				items = append(items, toolSearchSchemaItem{
					Name:        t.Name,
					Group:       t.DeferredGroup,
					Effect:      string(t.Effect),
					Description: t.Description,
					InputSchema: t.SchemaOrEmpty(),
				})
				if lines := groupInstructions[t.DeferredGroup]; len(lines) > 0 {
					if _, exists := instrOut[t.DeferredGroup]; !exists {
						instrOut[t.DeferredGroup] = strings.Join(lines, "\n\n")
					}
				}
			}

			res := map[string]any{
				"totalMatches": total,
				"tools":        items,
			}
			if len(instrOut) > 0 {
				res["groupInstructions"] = instrOut
			}
			data, err := json.Marshal(res)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	}
}

func buildCallTool(byName map[string]Tool, eagerNames map[string]bool, anyWrite bool) Tool {
	effect := assistant.ToolRead
	if anyWrite {
		effect = assistant.ToolWrite
	}
	return Tool{
		Name:        CallToolName,
		Description: "Invoke a deferred workspace tool by exact full name (discovered via tool_search) with its JSON arguments.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"name":{"type":"string","description":"Exact full name of the deferred tool (e.g. 'worksuite__slides_edit')"},` +
			`"arguments":{"type":"object","description":"JSON object of arguments matching the tool's inputSchema"}},"required":["name"]}`),
		Effect:   effect,
		Approval: ApprovalNever,
		EffectForArgs: func(rawArgs string) assistant.ToolEffect {
			var in struct {
				Name string `json:"name"`
			}
			if json.Unmarshal([]byte(rawArgs), &in) != nil {
				return ""
			}
			if target, ok := byName[strings.TrimSpace(in.Name)]; ok {
				return target.Effect
			}
			return ""
		},
		Exec: func(ctx context.Context, rawArgs json.RawMessage) (string, error) {
			var in struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(rawArgs, &in); err != nil {
				return "", fmt.Errorf("invalid call_tool arguments: %w", err)
			}
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return "", fmt.Errorf("call_tool requires name; call %s first to discover tools", ToolSearchName)
			}
			if eagerNames[name] {
				return "", fmt.Errorf("tool %q is directly available — call it directly instead of via %s", name, CallToolName)
			}
			target, ok := byName[name]
			if !ok {
				return "", fmt.Errorf("unknown deferred tool %q; call %s to find the exact tool name and schema", name, ToolSearchName)
			}
			targetArgs := json.RawMessage(bytes.TrimSpace(in.Arguments))
			if len(targetArgs) == 0 || bytes.Equal(targetArgs, []byte("null")) {
				targetArgs = json.RawMessage("{}")
			}
			outerCall, _ := CallFrom(ctx)
			ctx = WithCall(ctx, Call{ID: outerCall.ID, Name: target.Name, Args: targetArgs})
			return target.Exec(ctx, targetArgs)
		},
	}
}
