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
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	maxSchemaWalkDepth  = 128
	maxSchemaWalkVisits = 4096
)

var emptyObjectSchema = json.RawMessage(`{"type":"object","properties":{}}`)

// PrepareSchema validates a tool's parameter JSON Schema and repairs recursive
// $ref cycles that lack an optional, nullable, or zero-minItems/minProperties
// edge so model APIs (such as Gemini) do not reject the entire request. Valid
// schemas that need no repair are returned byte-for-byte unchanged.
func PrepareSchema(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return emptyObjectSchema, nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("schema is not a JSON object: %w", err)
	}
	if root == nil {
		return nil, errors.New("schema must be a JSON object")
	}
	changed := false
	switch typ, hasType := root["type"]; {
	case !hasType:
		root["type"] = "object"
		changed = true
	default:
		s, ok := typ.(string)
		if !ok || s != "object" {
			return nil, fmt.Errorf("root schema type must be \"object\", got %v", typ)
		}
	}
	if propsRaw, hasProps := root["properties"]; !hasProps || propsRaw == nil {
		root["properties"] = map[string]any{}
		changed = true
	} else if _, ok := propsRaw.(map[string]any); !ok {
		return nil, errors.New(`root schema "properties" must be a JSON object`)
	}
	for _, section := range []string{"$defs", "definitions"} {
		if v, has := root[section]; has && v == nil {
			delete(root, section)
			changed = true
		}
	}

	w := &schemaWalker{
		root:    root,
		visited: map[string]bool{"#": true},
		done:    map[string]bool{},
	}
	if _, err := w.walk(root, []refFrame{{ptr: "#", edgeStart: 0}}, nil, 0); err != nil {
		return nil, err
	}
	// Also validate/repair definitions that were not reachable from root.
	for _, section := range []string{"$defs", "definitions"} {
		defs, ok := root[section].(map[string]any)
		if !ok {
			continue
		}
		for _, name := range sortedMapKeys(defs) {
			ptr := "#/" + escapePointerToken(section) + "/" + escapePointerToken(name)
			if w.visited[ptr] {
				continue
			}
			defNode, ok := defs[name].(map[string]any)
			if !ok {
				continue
			}
			w.visited[ptr] = true
			if _, err := w.walk(defNode, []refFrame{{ptr: ptr, edgeStart: 0}}, nil, 0); err != nil {
				return nil, err
			}
		}
	}
	if w.changed {
		changed = true
	}
	if !changed {
		return raw, nil
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("marshal normalized schema: %w", err)
	}
	return out, nil
}

type refFrame struct {
	ptr       string
	edgeStart int
}

type schemaEdgeKind int

const (
	edgeWrapper schemaEdgeKind = iota
	edgeProperty
	edgeArrayItems
	edgeMapValues
)

type schemaEdge struct {
	kind          schemaEdgeKind
	obj           map[string]any
	propName      string
	optional      bool
	nullable      bool
	arr           map[string]any
	minItems      float64
	minProperties float64
}

func (e *schemaEdge) breaksCycle() bool {
	switch e.kind {
	case edgeProperty:
		return e.optional || e.nullable
	case edgeArrayItems:
		return e.minItems <= 0
	case edgeMapValues:
		return e.minProperties <= 0
	default:
		return false
	}
}

type schemaWalker struct {
	root    map[string]any
	visited map[string]bool
	done    map[string]bool
	visits  int
	changed bool
}

func (w *schemaWalker) walk(node map[string]any, refs []refFrame, edges []schemaEdge, depth int) (int, error) {
	minBackIdx := len(refs)
	if node == nil {
		return minBackIdx, nil
	}
	if depth > maxSchemaWalkDepth {
		return minBackIdx, fmt.Errorf("schema nesting exceeds maximum depth of %d", maxSchemaWalkDepth)
	}
	w.visits++
	if w.visits > maxSchemaWalkVisits {
		return minBackIdx, fmt.Errorf("schema graph exceeds maximum complexity of %d nodes", maxSchemaWalkVisits)
	}

	if reqRaw, hasReq := node["required"]; hasReq && reqRaw == nil {
		delete(node, "required")
		w.changed = true
	}
	if typeIncludes(node["type"], "array") {
		itemsRaw, hasItems := node["items"]
		_, hasPrefix := node["prefixItems"]
		if (!hasItems || itemsRaw == nil) && !hasPrefix {
			node["items"] = map[string]any{}
			w.changed = true
		}
	}

	if rawRef, hasRef := node["$ref"]; hasRef {
		ref, ok := rawRef.(string)
		if !ok || ref == "" {
			return minBackIdx, errors.New("$ref must be a non-empty string")
		}
		if !strings.HasPrefix(ref, "#") {
			return minBackIdx, fmt.Errorf("external $ref %q is unsupported", ref)
		}
		target, err := resolveLocalRef(w.root, ref)
		if err != nil {
			return minBackIdx, err
		}
		if idx := findRefFrame(refs, ref); idx >= 0 {
			if err := w.ensureCycleBreaker(ref, edges[refs[idx].edgeStart:]); err != nil {
				return minBackIdx, err
			}
			minBackIdx = min(minBackIdx, idx)
		} else if !w.done[ref] {
			w.visited[ref] = true
			myIdx := len(refs)
			nextRefs := append(refs, refFrame{ptr: ref, edgeStart: len(edges)})
			subMin, err := w.walk(target, nextRefs, edges, depth+1)
			if err != nil {
				return minBackIdx, err
			}
			if subMin >= myIdx {
				w.done[ref] = true
			}
			minBackIdx = min(minBackIdx, subMin)
		}
	}

	if propsRaw, hasProps := node["properties"]; hasProps {
		if propsRaw == nil {
			delete(node, "properties")
			w.changed = true
		} else {
			props, ok := propsRaw.(map[string]any)
			if !ok {
				return minBackIdx, errors.New(`schema "properties" must be a JSON object`)
			}
			for _, name := range sortedMapKeys(props) {
				propNode, ok := props[name].(map[string]any)
				if !ok {
					continue
				}
				edge := schemaEdge{
					kind:     edgeProperty,
					obj:      node,
					propName: name,
					optional: !isPropertyRequired(node, name),
					nullable: isSchemaNullable(propNode),
				}
				subMin, err := w.walk(propNode, refs, append(edges, edge), depth+1)
				if err != nil {
					return minBackIdx, err
				}
				minBackIdx = min(minBackIdx, subMin)
			}
		}
	}

	if items, ok := node["items"].(map[string]any); ok {
		minItems, _ := asFloat(node["minItems"])
		edge := schemaEdge{
			kind:     edgeArrayItems,
			arr:      node,
			minItems: minItems,
		}
		subMin, err := w.walk(items, refs, append(edges, edge), depth+1)
		if err != nil {
			return minBackIdx, err
		}
		minBackIdx = min(minBackIdx, subMin)
	} else if tupleItems, ok := node["items"].([]any); ok {
		for _, item := range tupleItems {
			itemMap, ok := item.(map[string]any)
			if !ok {
				continue
			}
			subMin, err := w.walk(itemMap, refs, append(edges, schemaEdge{kind: edgeWrapper}), depth+1)
			if err != nil {
				return minBackIdx, err
			}
			minBackIdx = min(minBackIdx, subMin)
		}
	}

	if prefixItems, ok := node["prefixItems"].([]any); ok {
		for _, item := range prefixItems {
			itemMap, ok := item.(map[string]any)
			if !ok {
				continue
			}
			subMin, err := w.walk(itemMap, refs, append(edges, schemaEdge{kind: edgeWrapper}), depth+1)
			if err != nil {
				return minBackIdx, err
			}
			minBackIdx = min(minBackIdx, subMin)
		}
	}

	if addProps, ok := node["additionalProperties"].(map[string]any); ok {
		minProps, _ := asFloat(node["minProperties"])
		edge := schemaEdge{
			kind:          edgeMapValues,
			obj:           node,
			minProperties: minProps,
		}
		subMin, err := w.walk(addProps, refs, append(edges, edge), depth+1)
		if err != nil {
			return minBackIdx, err
		}
		minBackIdx = min(minBackIdx, subMin)
	}

	if patProps, ok := node["patternProperties"].(map[string]any); ok {
		minProps, _ := asFloat(node["minProperties"])
		for _, pat := range sortedMapKeys(patProps) {
			patSchema, ok := patProps[pat].(map[string]any)
			if !ok {
				continue
			}
			edge := schemaEdge{
				kind:          edgeMapValues,
				obj:           node,
				minProperties: minProps,
			}
			subMin, err := w.walk(patSchema, refs, append(edges, edge), depth+1)
			if err != nil {
				return minBackIdx, err
			}
			minBackIdx = min(minBackIdx, subMin)
		}
	}

	for _, kw := range []string{"oneOf", "anyOf", "allOf"} {
		variants, ok := node[kw].([]any)
		if !ok {
			continue
		}
		for _, v := range variants {
			variantMap, ok := v.(map[string]any)
			if !ok {
				continue
			}
			subMin, err := w.walk(variantMap, refs, append(edges, schemaEdge{kind: edgeWrapper}), depth+1)
			if err != nil {
				return minBackIdx, err
			}
			minBackIdx = min(minBackIdx, subMin)
		}
	}
	if notSchema, ok := node["not"].(map[string]any); ok {
		subMin, err := w.walk(notSchema, refs, append(edges, schemaEdge{kind: edgeWrapper}), depth+1)
		if err != nil {
			return minBackIdx, err
		}
		minBackIdx = min(minBackIdx, subMin)
	}
	return minBackIdx, nil
}

func (w *schemaWalker) ensureCycleBreaker(ref string, cycleEdges []schemaEdge) error {
	for i := range cycleEdges {
		if cycleEdges[i].breaksCycle() {
			return nil
		}
	}
	// Prefer relaxing a non-empty array minItems constraint inside the cycle.
	for i := len(cycleEdges) - 1; i >= 0; i-- {
		e := &cycleEdges[i]
		if e.kind == edgeArrayItems && e.minItems >= 1 {
			delete(e.arr, "minItems")
			e.minItems = 0
			w.changed = true
			return nil
		}
	}
	// Next relax a non-empty object minProperties constraint inside a map-value cycle.
	for i := len(cycleEdges) - 1; i >= 0; i-- {
		e := &cycleEdges[i]
		if e.kind == edgeMapValues && e.minProperties >= 1 {
			delete(e.obj, "minProperties")
			e.minProperties = 0
			w.changed = true
			return nil
		}
	}
	// Otherwise make a required property inside the cycle optional.
	for i := len(cycleEdges) - 1; i >= 0; i-- {
		e := &cycleEdges[i]
		if e.kind == edgeProperty && !e.optional {
			removeRequiredProperty(e.obj, e.propName)
			e.optional = true
			w.changed = true
			return nil
		}
	}
	return fmt.Errorf("unbreakable recursive $ref cycle at %s", ref)
}

func findRefFrame(refs []refFrame, ptr string) int {
	for i := len(refs) - 1; i >= 0; i-- {
		if refs[i].ptr == ptr {
			return i
		}
	}
	return -1
}

func resolveLocalRef(root map[string]any, ref string) (map[string]any, error) {
	if ref == "#" {
		return root, nil
	}
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("invalid local $ref %q", ref)
	}
	var cur any = root
	for _, rawToken := range strings.Split(ref[2:], "/") {
		token := unescapePointerToken(rawToken)
		switch container := cur.(type) {
		case map[string]any:
			next, ok := container[token]
			if !ok {
				return nil, fmt.Errorf("unresolved $ref %q", ref)
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(token)
			if err != nil || idx < 0 || idx >= len(container) {
				return nil, fmt.Errorf("unresolved $ref %q", ref)
			}
			cur = container[idx]
		default:
			return nil, fmt.Errorf("unresolved $ref %q", ref)
		}
	}
	target, ok := cur.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("$ref %q does not target a schema object", ref)
	}
	return target, nil
}

func escapePointerToken(token string) string {
	token = strings.ReplaceAll(token, "~", "~0")
	return strings.ReplaceAll(token, "/", "~1")
}

func unescapePointerToken(token string) string {
	token = strings.ReplaceAll(token, "~1", "/")
	return strings.ReplaceAll(token, "~0", "~")
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func isPropertyRequired(obj map[string]any, name string) bool {
	switch req := obj["required"].(type) {
	case []any:
		for _, item := range req {
			if s, ok := item.(string); ok && s == name {
				return true
			}
		}
	case []string:
		return slices.Contains(req, name)
	}
	return false
}

func removeRequiredProperty(obj map[string]any, name string) {
	switch req := obj["required"].(type) {
	case []any:
		kept := make([]any, 0, len(req))
		for _, item := range req {
			if s, ok := item.(string); ok && s == name {
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) == 0 {
			delete(obj, "required")
			return
		}
		obj["required"] = kept
	case []string:
		kept := make([]string, 0, len(req))
		for _, item := range req {
			if item != name {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			delete(obj, "required")
			return
		}
		obj["required"] = kept
	}
}

func isSchemaNullable(node map[string]any) bool {
	if v, ok := node["nullable"].(bool); ok && v {
		return true
	}
	if typeAllowsNull(node["type"]) {
		return true
	}
	for _, kw := range []string{"anyOf", "oneOf"} {
		variants, ok := node[kw].([]any)
		if !ok {
			continue
		}
		for _, v := range variants {
			variantMap, ok := v.(map[string]any)
			if !ok {
				continue
			}
			if typeAllowsNull(variantMap["type"]) {
				return true
			}
		}
	}
	return false
}

func typeAllowsNull(v any) bool {
	return typeIncludes(v, "null")
}

func typeIncludes(v any, want string) bool {
	switch t := v.(type) {
	case string:
		return t == want
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
	case []string:
		return slices.Contains(t, want)
	}
	return false
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// SchemaRef identifies a tool declaration sent to a model for error
// attribution when a provider rejects one or more tool schemas.
type SchemaRef struct {
	Name   string
	Schema json.RawMessage
}

var (
	reFuncDeclIdx   = regexp.MustCompile(`function_declarations\[(\d+)\]`)
	reToolsBracket  = regexp.MustCompile(`tools\[(\d+)\]`)
	reToolsDot      = regexp.MustCompile(`tools\.(\d+)\.`)
	reQuotedFnName  = regexp.MustCompile(`(?i)(?:function|tool)\s+['"` + "`" + `]([A-Za-z0-9_-]{1,64})['"` + "`" + `]`)
	reDefDotKey     = regexp.MustCompile(`(?:\$defs|definitions)\.([A-Za-z0-9_-]+)`)
	reDefPointerKey = regexp.MustCompile(`#/(?:\$defs|definitions)/([A-Za-z0-9_-]+)`)

	reasonSecretPatterns = []struct {
		pattern     *regexp.Regexp
		replacement string
	}{
		{regexp.MustCompile(`(?i)(\\?["']?\bauthorization\b\\?["']?[ \t]*:[ \t]*\\?["']?(?:bearer|basic)[ \t]+)[^ \t\r\n,;\\"'}]+`), `${1}[REDACTED]`},
		{regexp.MustCompile(`(?i)(\bbearer[ \t]+)[^ \t\r\n,;]+`), `${1}[REDACTED]`},
		{regexp.MustCompile(`(?i)(\b(?:set-cookie|cookie)\b[ \t]*:[ \t]*)[^\r\n]+`), `${1}[REDACTED]`},
		{regexp.MustCompile(`(?i)(\\?["']?\b(?:api[_-]?key|access[_-]?token|token|secret|password)\b\\?["']?[ \t]*[:=][ \t]*)(?:\\"(?:[^"\\\r\n]|\\.)*\\"|\\'(?:[^'\\\r\n]|\\.)*\\'|"[^"\r\n]*"|'[^'\r\n]*'|[^ \t\r\n&,;]+)`), `${1}[REDACTED]`},
		{regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^:/@\s]+:)[^@/\s]+(@)`), `${1}[REDACTED]${2}`},
		{regexp.MustCompile(`\bsk-[A-Za-z0-9][A-Za-z0-9_-]*\b`), `[REDACTED]`},
	}
)

// MatchSchemaRejection reports whether an HTTP/API error from a model provider
// rejected a tool declaration's schema, and returns the sorted, deduplicated
// indices in specs that can be attributed to the error.
func MatchSchemaRejection(status int, message string, specs []SchemaRef) (isToolSchemaErr bool, matchedIndices []int) {
	if len(specs) == 0 {
		return false, nil
	}
	if status != 0 && status != 400 && status != 422 {
		return false, nil
	}
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return false, nil
	}
	lower := strings.ToLower(trimmed)
	if isNonSchemaRejection(lower) {
		return false, nil
	}
	explicit, schemaOnly := classifyToolSchemaError(lower)
	if !explicit && !schemaOnly {
		return false, nil
	}

	matched := map[int]bool{}
	// Gemini wraps all FunctionDeclarations inside tools[0], so
	// tools[0].function_declarations[N] names spec N rather than spec 0.
	funcDeclMatches := reFuncDeclIdx.FindAllStringSubmatch(lower, -1)
	if len(funcDeclMatches) > 0 {
		for _, m := range funcDeclMatches {
			addParsedIndex(matched, m[1], len(specs))
		}
	} else {
		for _, re := range []*regexp.Regexp{reToolsBracket, reToolsDot} {
			for _, m := range re.FindAllStringSubmatch(lower, -1) {
				addParsedIndex(matched, m[1], len(specs))
			}
		}
	}

	nameToIndex := make(map[string]int, len(specs))
	for i, s := range specs {
		if s.Name != "" {
			nameToIndex[s.Name] = i
		}
	}
	for _, m := range reQuotedFnName.FindAllStringSubmatch(trimmed, -1) {
		if idx, ok := nameToIndex[m[1]]; ok {
			matched[idx] = true
		}
	}

	if len(matched) == 0 {
		var defKeys []string
		for _, re := range []*regexp.Regexp{reDefDotKey, reDefPointerKey} {
			for _, m := range re.FindAllStringSubmatch(trimmed, -1) {
				defKeys = append(defKeys, m[1])
			}
		}
		if len(defKeys) > 0 {
			for i, s := range specs {
				if schemaDefinesAnyKey(s.Schema, defKeys) {
					matched[i] = true
				}
			}
		}
	}

	if len(matched) == 0 {
		for i, s := range specs {
			if strings.Contains(s.Name, "__") && containsIdentifier(trimmed, s.Name) {
				matched[i] = true
			}
		}
	}

	if len(matched) == 0 {
		if !explicit {
			return false, nil
		}
		return true, nil
	}
	out := make([]int, 0, len(matched))
	for idx := range matched {
		out = append(out, idx)
	}
	sort.Ints(out)
	return true, out
}

func isNonSchemaRejection(lower string) bool {
	if strings.Contains(lower, "thought_signature") {
		return true
	}
	for _, phrase := range []string{
		"context window", "context length", "maximum context",
		"too many tokens", "prompt is too long", "input is too long",
		"context_length_exceeded",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return strings.Contains(lower, "token") && (strings.Contains(lower, "limit") || strings.Contains(lower, "maximum"))
}

func classifyToolSchemaError(lower string) (explicit, schemaOnly bool) {
	explicitPhrases := []string{
		"invalid schema for function",
		"function_declarations",
		"function.parameters",
		"input_schema",
		"parametersjsonschema",
		"tool_declarations",
		"tool schema",
	}
	for _, phrase := range explicitPhrases {
		if strings.Contains(lower, phrase) {
			return true, false
		}
	}
	if strings.Contains(lower, "tools[") || strings.Contains(lower, "tools.") {
		for _, detail := range []string{
			"schema", "parameter", "properties", "items",
			"oneof", "anyof", "allof", "additionalproperties",
			"$defs", "definitions", "ref loop",
		} {
			if strings.Contains(lower, detail) {
				return true, false
			}
		}
	}
	schemaOnlyPhrases := []string{
		"ref loops are only supported",
		"ref loop",
		"$defs.",
		"#/$defs/",
		"definitions.",
	}
	for _, phrase := range schemaOnlyPhrases {
		if strings.Contains(lower, phrase) {
			return false, true
		}
	}
	return false, false
}

func addParsedIndex(matched map[int]bool, raw string, length int) {
	idx, err := strconv.Atoi(raw)
	if err != nil || idx < 0 || idx >= length {
		return
	}
	matched[idx] = true
}

func containsIdentifier(haystack, ident string) bool {
	start := 0
	for start < len(haystack) {
		pos := strings.Index(haystack[start:], ident)
		if pos < 0 {
			return false
		}
		abs := start + pos
		end := abs + len(ident)
		leftOK := abs == 0 || !isIdentByte(haystack[abs-1])
		rightOK := end == len(haystack) || !isIdentByte(haystack[end])
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
	return false
}

func isIdentByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func schemaDefinesAnyKey(raw json.RawMessage, keys []string) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return false
	}
	for _, section := range []string{"$defs", "definitions"} {
		defs, ok := doc[section].(map[string]any)
		if !ok {
			continue
		}
		for _, k := range keys {
			if _, found := defs[k]; found {
				return true
			}
		}
	}
	return false
}

// SelectFallbackDrop chooses indices to disable when a provider rejected a tool
// schema without identifying which tool caused it. External/add-on tools
// (named with "__") are dropped before built-ins; if none remain, all tools
// are dropped so the conversation can still proceed without tools.
func SelectFallbackDrop(specs []SchemaRef) []int {
	if len(specs) == 0 {
		return nil
	}
	var prefixed, unprefixed []int
	for i, s := range specs {
		if strings.Contains(s.Name, "__") {
			prefixed = append(prefixed, i)
		} else {
			unprefixed = append(unprefixed, i)
		}
	}
	if len(prefixed) > 0 && len(unprefixed) > 0 {
		return prefixed
	}
	all := make([]int, len(specs))
	for i := range specs {
		all[i] = i
	}
	return all
}

// FormatDisabledToolsNotice formats a concise, bounded transcript notice when
// tools are disabled because the model provider rejected their schema.
func FormatDisabledToolsNotice(names []string, reason string) string {
	unique := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		unique = append(unique, n)
	}
	const maxListed = 5
	var summary string
	switch {
	case len(unique) == 0:
		summary = "some tools"
	case len(unique) <= maxListed:
		summary = strings.Join(unique, ", ")
	default:
		summary = fmt.Sprintf("%s, and %d more", strings.Join(unique[:maxListed], ", "), len(unique)-maxListed)
	}
	clean := clipReason(reason, 200)
	if clean == "" {
		return fmt.Sprintf("Disabled incompatible tools for this turn: %s.", summary)
	}
	return fmt.Sprintf("Disabled incompatible tools for this turn (%s): %s.", summary, clean)
}

// FormatSkippedToolsNotice formats a concise, bounded transcript notice when
// tools are omitted during turn preparation due to invalid definitions or schemas.
func FormatSkippedToolsNotice(entries []string) string {
	if len(entries) == 0 {
		return ""
	}
	const maxListed = 5
	limit := min(len(entries), maxListed)
	listed := make([]string, 0, limit)
	for _, entry := range entries[:limit] {
		if clean := clipReason(entry, 200); clean != "" {
			listed = append(listed, clean)
		}
	}
	if len(listed) == 0 {
		return "Some tools are unavailable for this turn."
	}
	suffix := ""
	if len(entries) > maxListed {
		suffix = fmt.Sprintf(" (and %d more)", len(entries)-maxListed)
	}
	return fmt.Sprintf("Some tools are unavailable for this turn: %s%s", strings.Join(listed, "; "), suffix)
}

func clipReason(text string, limit int) string {
	for _, p := range reasonSecretPatterns {
		text = p.pattern.ReplaceAllString(text, p.replacement)
	}
	single := strings.Join(strings.Fields(text), " ")
	if single == "" {
		return ""
	}
	if len(single) > limit {
		cut := limit - 3
		for cut > 0 && (single[cut]&0xC0) == 0x80 {
			cut--
		}
		single = single[:cut] + "..."
	}
	return single
}
