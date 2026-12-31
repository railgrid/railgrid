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
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

const (
	compactionLedgerHeader = "## Working Memory Ledger (auto-preserved)"

	ledgerSecSpills   = "### Spilled tool outputs (inspect with `read_chat_attachment`)"
	ledgerSecModified = "### Files modified/created/deleted"
	ledgerSecRead     = "### Files read/inspected"
	ledgerSecDeferred = "### Deferred tools used (`call_tool`)"

	maxLedgerBytes         = 3200
	maxLedgerItemBytes     = 240
	maxLedgerSpills        = 12
	maxLedgerFilesModified = 25
	maxLedgerFilesRead     = 25
	maxLedgerDeferredTools = 20
)

var spillHandlePattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(toolout-[A-Za-z0-9_-]{1,120})`)

func extractSpillHandles(content string) []string {
	matches := spillHandlePattern.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 && m[1] != "" {
			out = append(out, m[1])
		}
	}
	return out
}

type ledgerStats struct {
	spillHandles  int
	filesModified int
	filesRead     int
	deferredTools int
}

// buildCompactionLedgerWithStats builds a deterministic, token-bounded
// working-memory ledger from messages (including any prior ledger embedded in
// an earlier compaction summary) so spill handles, file paths, and deferred
// tool names survive compaction intact.
func buildCompactionLedgerWithStats(messages []runtime.Message) (string, ledgerStats) {
	return buildCompactionLedgerWithBudget(messages, maxLedgerBytes)
}

func buildCompactionLedgerWithBudget(messages []runtime.Message, maxBytes int) (string, ledgerStats) {
	if maxBytes <= 0 {
		return "", ledgerStats{}
	}
	var spillsChrono, modifiedChrono, readChrono, deferredChrono []string
	callByID := map[string]runtime.ToolCall{}

	for _, m := range messages {
		if runtime.IsSummary(m) {
			prior := parsePriorLedger(m.Content)
			// Prior ledger sections are stored newest-first; append in reverse
			// so chronological order is preserved when newer calls follow.
			for i := len(prior.spills) - 1; i >= 0; i-- {
				spillsChrono = append(spillsChrono, prior.spills[i])
			}
			for i := len(prior.modified) - 1; i >= 0; i-- {
				modifiedChrono = append(modifiedChrono, prior.modified[i])
			}
			for i := len(prior.read) - 1; i >= 0; i-- {
				readChrono = append(readChrono, prior.read[i])
			}
			for i := len(prior.deferred) - 1; i >= 0; i-- {
				deferredChrono = append(deferredChrono, prior.deferred[i])
			}
			continue
		}
		if m.Role == runtime.RoleAssistant {
			for _, c := range m.ToolCalls {
				if c.ID != "" {
					callByID[c.ID] = c
				}
			}
			continue
		}
		if m.Role != runtime.RoleTool {
			continue
		}
		if isFailedToolMessage(m) {
			continue
		}
		spillsChrono = append(spillsChrono, extractSpillHandles(m.Content)...)
		call, ok := callByID[m.ToolCallID]
		if !ok {
			call = runtime.ToolCall{ID: m.ToolCallID, Name: m.Name}
		}
		effName, effArgs, deferredName := unwrapToolCall(call)
		if deferredName != "" {
			deferredChrono = append(deferredChrono, deferredName)
		}
		if path := extractPathArg(effArgs); path != "" {
			switch classifyFileTool(effName) {
			case fileToolWrite:
				modifiedChrono = append(modifiedChrono, path)
			case fileToolRead:
				readChrono = append(readChrono, path)
			}
		}
	}

	spills := dedupeMostRecent(spillsChrono, maxLedgerSpills, nil)
	modified := dedupeMostRecent(modifiedChrono, maxLedgerFilesModified, nil)
	modSet := make(map[string]bool, len(modified))
	for _, p := range modified {
		modSet[p] = true
	}
	read := dedupeMostRecent(readChrono, maxLedgerFilesRead, modSet)
	deferred := dedupeMostRecent(deferredChrono, maxLedgerDeferredTools, nil)

	if len(spills) == 0 && len(modified) == 0 && len(read) == 0 && len(deferred) == 0 {
		return "", ledgerStats{}
	}

	// Enforce total byte budget by dropping the oldest entry (slice tail) in
	// priority order (read -> deferred -> modified -> spills) so high-value
	// spill handles and modified files survive longest.
	sections := []*[]string{&read, &deferred, &modified, &spills}
	rendered := renderLedger(spills, modified, read, deferred)
	for len(rendered) > maxBytes {
		var victim *[]string
		for _, sec := range sections {
			if len(*sec) > 0 {
				victim = sec
				break
			}
		}
		if victim == nil {
			break
		}
		*victim = (*victim)[:len(*victim)-1]
		rendered = renderLedger(spills, modified, read, deferred)
	}
	if len(rendered) > maxBytes {
		rendered = truncateUTF8Bytes(rendered, maxBytes)
	}

	stats := ledgerStats{
		spillHandles:  len(spills),
		filesModified: len(modified),
		filesRead:     len(read),
		deferredTools: len(deferred),
	}
	return rendered, stats
}

func renderLedger(spills, modified, read, deferred []string) string {
	if len(spills) == 0 && len(modified) == 0 && len(read) == 0 && len(deferred) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(compactionLedgerHeader)
	writeSection := func(heading string, items []string) {
		if len(items) == 0 {
			return
		}
		b.WriteByte('\n')
		b.WriteString(heading)
		for _, item := range items {
			b.WriteString("\n- ")
			b.WriteString(item)
		}
	}
	writeSection(ledgerSecSpills, spills)
	writeSection(ledgerSecModified, modified)
	writeSection(ledgerSecRead, read)
	writeSection(ledgerSecDeferred, deferred)
	return b.String()
}

type parsedLedger struct {
	spills   []string
	modified []string
	read     []string
	deferred []string
}

func isLedgerHeaderLine(line string) bool {
	return strings.TrimSpace(line) == compactionLedgerHeader
}

func isLedgerTerminatingHeading(trimmed string) bool {
	return strings.HasPrefix(trimmed, "# ") || (strings.HasPrefix(trimmed, "## ") && !strings.HasPrefix(trimmed, "### "))
}

func parsePriorLedger(content string) parsedLedger {
	var out parsedLedger
	var current *[]string
	inLedger := false
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inLedger {
			if isLedgerHeaderLine(trimmed) {
				inLedger = true
			}
			continue
		}
		if trimmed == "" {
			continue
		}
		if isLedgerTerminatingHeading(trimmed) {
			break
		}
		if strings.HasPrefix(trimmed, "### ") {
			lower := strings.ToLower(trimmed)
			switch {
			case strings.Contains(lower, "spilled"):
				current = &out.spills
			case strings.Contains(lower, "modified"):
				current = &out.modified
			case strings.Contains(lower, "read"):
				current = &out.read
			case strings.Contains(lower, "deferred"):
				current = &out.deferred
			default:
				current = nil
			}
			continue
		}
		if current != nil && strings.HasPrefix(trimmed, "- ") {
			item := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			item = strings.Trim(item, "`")
			if item != "" {
				*current = append(*current, item)
			}
		}
	}
	return out
}

func findLedgerHeaderSpan(s string) (start, afterHeader int, ok bool) {
	offset := 0
	for offset < len(s) {
		nl := strings.IndexByte(s[offset:], '\n')
		var line string
		var nextOffset int
		if nl < 0 {
			line = s[offset:]
			nextOffset = len(s)
		} else {
			line = s[offset : offset+nl]
			nextOffset = offset + nl + 1
		}
		if isLedgerHeaderLine(line) {
			return offset, nextOffset, true
		}
		offset = nextOffset
	}
	return 0, 0, false
}

// stripCompactionLedger removes any prior Working Memory Ledger block that an
// LLM may have echoed into a compaction summary.
func stripCompactionLedger(summary string) string {
	s := summary
	for {
		start, afterHeader, ok := findLedgerHeaderSpan(s)
		if !ok {
			break
		}
		before := strings.TrimRight(s[:start], " \t\r\n")
		rest := s[afterHeader:]
		// Advance until the next level-1 or level-2 heading (not ###), or end of string.
		after := ""
		offset := 0
		for offset < len(rest) {
			nl := strings.IndexByte(rest[offset:], '\n')
			var line string
			var nextOffset int
			if nl < 0 {
				line = rest[offset:]
				nextOffset = len(rest)
			} else {
				line = rest[offset : offset+nl]
				nextOffset = offset + nl + 1
			}
			trimmed := strings.TrimSpace(line)
			if isLedgerTerminatingHeading(trimmed) {
				after = strings.TrimLeft(rest[offset:], "\r\n")
				break
			}
			offset = nextOffset
		}
		switch {
		case before != "" && after != "":
			s = before + "\n\n" + after
		case before != "":
			s = before
		default:
			s = after
		}
	}
	return strings.TrimSpace(s)
}

func isFailedToolMessage(m runtime.Message) bool {
	return strings.HasPrefix(m.Content, "error: ") ||
		strings.HasPrefix(m.Content, "the user denied this tool call") ||
		strings.HasPrefix(m.Content, prunedToolErrorPrefix)
}

func unwrapToolCall(call runtime.ToolCall) (effName string, effArgs map[string]any, deferredName string) {
	effName = strings.TrimSpace(call.Name)
	var top map[string]any
	if trimmed := strings.TrimSpace(call.Arguments); trimmed != "" {
		_ = json.Unmarshal([]byte(trimmed), &top)
	}
	if effName != tools.CallToolName || len(top) == 0 {
		return effName, top, ""
	}
	innerName, _ := top["name"].(string)
	innerName = strings.TrimSpace(innerName)
	if innerName == "" {
		return effName, top, ""
	}
	var innerArgs map[string]any
	switch raw := top["arguments"].(type) {
	case map[string]any:
		innerArgs = raw
	case string:
		_ = json.Unmarshal([]byte(strings.TrimSpace(raw)), &innerArgs)
	}
	return innerName, innerArgs, innerName
}

func extractPathArg(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	for _, key := range []string{"path", "file_path", "filePath"} {
		if v, ok := args[key].(string); ok {
			v = sanitizeLedgerItem(v)
			if v != "" {
				return v
			}
		}
	}
	return ""
}

type fileToolKind int

const (
	fileToolNone fileToolKind = iota
	fileToolWrite
	fileToolRead
)

func classifyFileTool(name string) fileToolKind {
	name = strings.TrimSpace(name)
	if name == "" {
		return fileToolNone
	}
	if idx := strings.LastIndex(name, "__"); idx >= 0 {
		name = name[idx+2:]
	}
	tokens := splitIdentifierTokens(name)
	if len(tokens) == 0 {
		return fileToolNone
	}
	for _, tok := range tokens {
		switch tok {
		case "write", "edit", "create", "delete", "patch", "move", "rename":
			return fileToolWrite
		}
	}
	for _, tok := range tokens {
		switch tok {
		case "read", "view", "open":
			return fileToolRead
		}
	}
	if slices.Contains(tokens, "get") && slices.Contains(tokens, "file") {
		return fileToolRead
	}
	return fileToolNone
}

// splitIdentifierTokens splits snake_case, kebab-case, dotted, slashed, and
// camelCase tool names into lowercase word tokens.
func splitIdentifierTokens(name string) []string {
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(name)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if i > 0 && unicode.IsUpper(r) && len(cur) > 0 {
			prev := runes[i-1]
			if unicode.IsLower(prev) || unicode.IsDigit(prev) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return tokens
}

func sanitizeLedgerItem(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxLedgerItemBytes {
		s = truncateUTF8Bytes(s, maxLedgerItemBytes)
	}
	return s
}

func dedupeMostRecent(chrono []string, limit int, exclude map[string]bool) []string {
	if len(chrono) == 0 || limit <= 0 {
		return nil
	}
	seen := make(map[string]bool, min(len(chrono), limit))
	out := make([]string, 0, min(len(chrono), limit))
	for i := len(chrono) - 1; i >= 0 && len(out) < limit; i-- {
		item := sanitizeLedgerItem(chrono[i])
		if item == "" || seen[item] || exclude[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func truncateUTF8Bytes(s string, maxBytes int) string {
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
