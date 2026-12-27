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

package acp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// NeedsInputError signals that an ACP turn must park durably for user input.
type NeedsInputError struct {
	Method        string
	Message       string
	Clarification *harness.Clarification
}

func (e *NeedsInputError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "agent requires user input"
}

// NeedsInput reports whether err is a NeedsInputError.
func NeedsInput(err error) bool {
	var target *NeedsInputError
	return errors.As(err, &target)
}

type elicitationParams struct {
	SessionID       string          `json:"sessionId"`
	Message         string          `json:"message"`
	Prompt          string          `json:"prompt"`
	RequestedSchema json.RawMessage `json:"requestedSchema"`
	Questions       []struct {
		ID       string `json:"id"`
		Prompt   string `json:"prompt"`
		Question string `json:"question"`
		Options  []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
	} `json:"questions"`
}

func jsonScalarString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return s
	}
	switch trimmed[0] {
	case '{', '[':
		return ""
	default:
		return string(trimmed)
	}
}

type schemaChoice struct {
	Const       json.RawMessage `json:"const"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
}

type schemaProperty struct {
	Type        string            `json:"type"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Enum        []json.RawMessage `json:"enum"`
	EnumNames   []string          `json:"enumNames"`
	OneOf       []schemaChoice    `json:"oneOf"`
	AnyOf       []schemaChoice    `json:"anyOf"`
	Items       *schemaProperty   `json:"items"`
}

type orderedSchemaEntry struct {
	id   string
	prop schemaProperty
}

func decodeOrderedProperties(raw json.RawMessage) ([]orderedSchemaEntry, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, false
	}
	var out []orderedSchemaEntry
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, false
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, false
		}
		var prop schemaProperty
		if json.Unmarshal(val, &prop) != nil {
			continue
		}
		out = append(out, orderedSchemaEntry{id: key, prop: prop})
	}
	return out, true
}

func optionsFromChoices(choices []schemaChoice) []harness.QuestionOption {
	if len(choices) == 0 {
		return nil
	}
	out := make([]harness.QuestionOption, 0, len(choices))
	for _, ch := range choices {
		label := strings.TrimSpace(FirstNonEmpty(ch.Title, jsonScalarString(ch.Const)))
		desc := strings.TrimSpace(ch.Description)
		if label == "" {
			continue
		}
		if strings.EqualFold(label, "None of the above") && strings.Contains(strings.ToLower(desc), "note field") {
			continue
		}
		out = append(out, harness.QuestionOption{
			Label:       label,
			Description: desc,
		})
	}
	return out
}

func optionsFromEnum(values []json.RawMessage, names []string) []harness.QuestionOption {
	if len(values) == 0 {
		return nil
	}
	out := make([]harness.QuestionOption, 0, len(values))
	for i, val := range values {
		label := jsonScalarString(val)
		if i < len(names) && strings.TrimSpace(names[i]) != "" {
			label = names[i]
		}
		label = strings.TrimSpace(label)
		if label == "" {
			continue
		}
		out = append(out, harness.QuestionOption{Label: label})
	}
	return out
}

func extractPropertyOptions(prop schemaProperty) []harness.QuestionOption {
	if opts := optionsFromChoices(prop.OneOf); len(opts) > 0 {
		return opts
	}
	if opts := optionsFromChoices(prop.AnyOf); len(opts) > 0 {
		return opts
	}
	if opts := optionsFromEnum(prop.Enum, prop.EnumNames); len(opts) > 0 {
		return opts
	}
	if prop.Items != nil {
		return extractPropertyOptions(*prop.Items)
	}
	return nil
}

func isCompanionNoteField(id string, prop schemaProperty, choiceIDs map[string]bool) bool {
	if len(choiceIDs) == 0 {
		return false
	}
	for cid := range choiceIDs {
		for _, suffix := range []string{"_note", "_custom", "_other"} {
			prefix := cid + suffix
			if strings.HasPrefix(id, prefix) {
				rest := id[len(prefix):]
				if rest == "" || isAllDigits(rest) {
					return true
				}
			}
		}
	}
	return strings.EqualFold(strings.TrimSpace(prop.Title), "Other") &&
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(prop.Description)), "type your own answer")
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func isGenericElicitationMessage(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	return low == "" ||
		low == "the agent has a question." ||
		low == "the agent has a question" ||
		low == "codex needs your input to continue." ||
		low == "please answer the following questions." ||
		strings.HasSuffix(low, "requested user input")
}

func selectPropertyPrompt(prop schemaProperty, top string, single bool, id string) string {
	title := strings.TrimSpace(prop.Title)
	desc := strings.TrimSpace(prop.Description)
	top = strings.TrimSpace(top)
	if single && !isGenericElicitationMessage(top) && desc == "" {
		return top
	}
	if title != "" && desc != "" {
		if strings.HasSuffix(title, "?") || (len(title) > len(desc) && !strings.HasSuffix(desc, "?")) {
			return title
		}
		return desc
	}
	return FirstNonEmpty(desc, title, top, id)
}

func extractSchemaQuestions(raw json.RawMessage, topMessage string) []harness.Question {
	if len(raw) == 0 {
		return nil
	}
	var schema struct {
		Properties json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(raw, &schema) != nil || len(bytes.TrimSpace(schema.Properties)) == 0 {
		return nil
	}
	entries, ok := decodeOrderedProperties(schema.Properties)
	if !ok || len(entries) == 0 {
		return nil
	}
	choiceIDs := map[string]bool{}
	optsByID := make(map[string][]harness.QuestionOption, len(entries))
	for _, entry := range entries {
		opts := extractPropertyOptions(entry.prop)
		if len(opts) > 0 {
			choiceIDs[entry.id] = true
			optsByID[entry.id] = opts
		}
	}
	var kept []orderedSchemaEntry
	for _, entry := range entries {
		if len(optsByID[entry.id]) == 0 && isCompanionNoteField(entry.id, entry.prop, choiceIDs) {
			continue
		}
		kept = append(kept, entry)
	}
	if len(kept) == 0 {
		return nil
	}
	single := len(kept) == 1
	top := strings.TrimSpace(topMessage)
	out := make([]harness.Question, 0, len(kept))
	for _, entry := range kept {
		prop := entry.prop
		prompt := selectPropertyPrompt(prop, top, single, entry.id)
		out = append(out, harness.Question{
			ID:      entry.id,
			Prompt:  prompt,
			Options: optsByID[entry.id],
		})
	}
	return out
}

func (s *RunState) handleClarificationRequest(msg WireMessage) error {
	var params elicitationParams
	if len(msg.Params) > 0 {
		_ = json.Unmarshal(msg.Params, &params)
	}
	if params.SessionID != "" && s.SessionID != "" && params.SessionID != s.SessionID && !s.IsKnownChildSession(params.SessionID) {
		if HasID(msg.ID) && s.Conn != nil {
			_ = s.Conn.Respond(msg.ID, map[string]any{"action": "cancel"})
		}
		return fmt.Errorf("%s clarification request referenced foreign session %q", s.shortName(), params.SessionID)
	}
	text := FirstNonEmpty(params.Message, params.Prompt)
	var questions []harness.Question
	for _, q := range params.Questions {
		prompt := strings.TrimSpace(FirstNonEmpty(q.Prompt, q.Question))
		if prompt == "" {
			continue
		}
		hq := harness.Question{ID: q.ID, Prompt: prompt}
		for _, opt := range q.Options {
			hq.Options = append(hq.Options, harness.QuestionOption{Label: opt.Label, Description: opt.Description})
		}
		questions = append(questions, hq)
		if text == "" {
			text = prompt
		}
	}
	if len(questions) == 0 && len(params.RequestedSchema) > 0 {
		questions = extractSchemaQuestions(params.RequestedSchema, text)
		if (text == "" || isGenericElicitationMessage(text)) && len(questions) > 0 && !isGenericElicitationMessage(questions[0].Prompt) {
			text = questions[0].Prompt
		}
	}
	if text == "" {
		text = s.displayName() + " requested user input"
	}
	text = s.redactText(text)
	for i := range questions {
		questions[i].Prompt = s.redactText(questions[i].Prompt)
		for j := range questions[i].Options {
			questions[i].Options[j].Label = s.redactText(questions[i].Options[j].Label)
			questions[i].Options[j].Description = s.redactText(questions[i].Options[j].Description)
		}
	}
	s.elicitationSeq++
	attemptKey := s.AttemptID
	if s.Elicitations != nil && s.elicitationSeq > 0 {
		attemptKey = fmt.Sprintf("%s#%d", s.AttemptID, s.elicitationSeq)
	}
	clarification := &harness.Clarification{
		ID:        StableClarificationID(s.SessionID, attemptKey, text, questions...),
		Text:      BoundedText(text),
		Questions: questions,
	}
	if s.PendingText.Len() > 0 {
		if err := s.FlushCommentary(); err != nil {
			return err
		}
	}
	emitPartialUsage := func() error {
		if s.Usage.InputTokens > 0 || s.Usage.OutputTokens > 0 {
			resultPayload, err := json.Marshal(map[string]any{
				"type":  "result",
				"usage": s.Usage,
			})
			if err != nil {
				return err
			}
			if err := s.EmitEvent(harness.Event{
				Type:      "result",
				SessionID: s.SessionID,
				TurnID:    s.AttemptID,
				Data:      BoundedData(resultPayload),
			}); err != nil {
				return err
			}
		}
		return nil
	}

	// Hybrid in-band elicitation: when an interactive asker is attached, keep
	// the ACP RPC open until the user responds, falling back to durable cancel
	// + NeedsInputError only when the in-band park TTL expires.
	if s.Elicitations != nil && HasID(msg.ID) && s.Conn != nil {
		ctx := s.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		elicCtx, cancelElic := context.WithCancel(ctx)
		stopWatch := make(chan struct{})
		defer close(stopWatch)
		connDone := s.Conn.Done()
		go func() {
			select {
			case <-connDone:
				cancelElic()
			case <-stopWatch:
			}
		}()
		ans, err := s.Elicitations.AskElicitation(elicCtx, harness.ElicitationRequest{
			ID:              clarification.ID,
			Clarification:   *clarification,
			RequestedSchema: append(json.RawMessage(nil), params.RequestedSchema...),
		})
		elicErr := elicCtx.Err()
		cancelElic()
		if elicErr != nil {
			_ = s.Conn.Respond(msg.ID, map[string]any{"action": "cancel"})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if readErr := s.Conn.getReadErr(); readErr != nil {
				return readErr
			}
			return elicErr
		}
		if err == nil {
			action := strings.ToLower(strings.TrimSpace(ans.Action))
			if action == "" {
				action = "accept"
			}
			if action == "accept" {
				content := ans.Content
				if content == nil {
					content = MapElicitationContent(params.RequestedSchema, clarification.Questions, ans.RawText)
				}
				return s.Conn.Respond(msg.ID, map[string]any{
					"action":  "accept",
					"content": content,
				})
			}
			return s.Conn.Respond(msg.ID, map[string]any{"action": action})
		}
		if !errors.Is(err, harness.ErrElicitationParkExpired) {
			// Concurrent permission park / missing gate / busy gate: fall back
			// to a durable NeedsInputError park rather than failing the whole turn.
			if err := emitPartialUsage(); err != nil {
				return err
			}
			_ = s.Conn.Respond(msg.ID, map[string]any{"action": "cancel"})
			if s.SessionID != "" {
				_ = s.Conn.Notify("session/cancel", map[string]any{"sessionId": s.SessionID})
			}
			return &NeedsInputError{
				Method:        msg.Method,
				Message:       s.displayName() + " asked a product question",
				Clarification: clarification,
			}
		}
		// Park TTL expired: emit partial usage, cancel the live RPC, and fall
		// through to durable park.
		if err := emitPartialUsage(); err != nil {
			return err
		}
		_ = s.Conn.Respond(msg.ID, map[string]any{"action": "cancel"})
		if s.SessionID != "" {
			_ = s.Conn.Notify("session/cancel", map[string]any{"sessionId": s.SessionID})
		}
		return &NeedsInputError{
			Method:        msg.Method,
			Message:       s.displayName() + " asked a product question",
			Clarification: clarification,
		}
	}

	if err := emitPartialUsage(); err != nil {
		return err
	}
	if HasID(msg.ID) && s.Conn != nil {
		// Unattended run: cancel in-band and park durably.
		_ = s.Conn.Respond(msg.ID, map[string]any{"action": "cancel"})
		if s.SessionID != "" {
			_ = s.Conn.Notify("session/cancel", map[string]any{"sessionId": s.SessionID})
		}
	}
	if err := s.EmitEvent(harness.Event{
		Type:          "needs_input",
		SessionID:     s.SessionID,
		TurnID:        s.AttemptID,
		Message:       clarification.Text,
		Clarification: clarification,
	}); err != nil {
		return err
	}
	return &NeedsInputError{
		Method:        msg.Method,
		Message:       s.displayName() + " asked a product question",
		Clarification: clarification,
	}
}

// MapElicitationContent maps a user's resolution string (either plain text or a
// JSON object keyed by question ID, matching portal replyAnswer) back onto the
// elicitation requestedSchema properties, including label->const lookup and
// companion _note/_other/_custom fields for free-text overrides.
func MapElicitationContent(rawSchema json.RawMessage, questions []harness.Question, resolution string) map[string]any {
	out := map[string]any{}
	trimmed := strings.TrimSpace(resolution)
	var byID map[string]any
	if strings.HasPrefix(trimmed, "{") {
		_ = json.Unmarshal([]byte(trimmed), &byID)
	}
	var schema struct {
		Properties json.RawMessage `json:"properties"`
	}
	if len(rawSchema) == 0 || json.Unmarshal(rawSchema, &schema) != nil || len(bytes.TrimSpace(schema.Properties)) == 0 {
		if len(byID) > 0 {
			return byID
		}
		if len(questions) == 1 && questions[0].ID != "" {
			out[questions[0].ID] = trimmed
			return out
		}
		if trimmed != "" {
			out["answer"] = trimmed
		}
		return out
	}
	entries, ok := decodeOrderedProperties(schema.Properties)
	if !ok || len(entries) == 0 {
		if len(byID) > 0 {
			return byID
		}
		return out
	}
	choiceIDs := map[string]bool{}
	var choiceOrder []string
	optsByID := make(map[string][]harness.QuestionOption, len(entries))
	for _, e := range entries {
		if opts := extractPropertyOptions(e.prop); len(opts) > 0 {
			choiceIDs[e.id] = true
			choiceOrder = append(choiceOrder, e.id)
			optsByID[e.id] = opts
		}
	}
	var primary []orderedSchemaEntry
	companionFor := map[string]string{}
	companionIDs := map[string]bool{}
	lastChoiceID := ""
	for _, e := range entries {
		if len(optsByID[e.id]) == 0 && isCompanionNoteField(e.id, e.prop, choiceIDs) {
			companionIDs[e.id] = true
			matched := false
			for _, cid := range choiceOrder {
				for _, suffix := range []string{"_note", "_custom", "_other"} {
					prefix := cid + suffix
					if strings.HasPrefix(e.id, prefix) {
						rest := e.id[len(prefix):]
						if rest == "" || isAllDigits(rest) {
							companionFor[cid] = e.id
							matched = true
							break
						}
					}
				}
				if matched {
					break
				}
			}
			if !matched && lastChoiceID != "" {
				companionFor[lastChoiceID] = e.id
			}
			continue
		}
		if choiceIDs[e.id] {
			lastChoiceID = e.id
		}
		primary = append(primary, e)
	}
	for idx, e := range primary {
		var rawVal any
		hasVal := false
		if byID != nil {
			if v, ok := byID[e.id]; ok {
				rawVal = v
				hasVal = true
			} else if v, ok := byID[strconv.Itoa(idx)]; ok {
				rawVal = v
				hasVal = true
			} else if prompt := strings.TrimSpace(FirstNonEmpty(e.prop.Title, e.prop.Description)); prompt != "" {
				if v, ok := byID[prompt]; ok {
					rawVal = v
					hasVal = true
				}
			}
			if !hasVal && len(primary) == 1 && len(byID) == 1 {
				for _, v := range byID {
					rawVal = v
					hasVal = true
					break
				}
			}
		} else if trimmed != "" && (len(primary) == 1 || idx == 0) {
			rawVal = trimmed
			hasVal = true
		}
		if !hasVal {
			continue
		}
		val, customText, matched := coerceSchemaValue(e.prop, rawVal)
		if !matched {
			if noteID := companionFor[e.id]; noteID != "" && customText != "" {
				if otherVal, ok := findOtherChoiceValue(e.prop); ok {
					out[e.id] = otherVal
				}
				if _, explicit := byID[noteID]; !explicit {
					out[noteID] = customText
				}
				continue
			}
		} else if customText != "" {
			if noteID := companionFor[e.id]; noteID != "" {
				if _, explicit := byID[noteID]; !explicit {
					out[noteID] = customText
				}
			}
		}
		out[e.id] = val
	}
	// Preserve explicit companion note values supplied directly in JSON answers.
	if byID != nil {
		for cid := range companionIDs {
			if v, ok := byID[cid]; ok {
				if _, exists := out[cid]; !exists {
					out[cid] = v
				}
			}
		}
	}
	return out
}

func findOtherChoiceValue(prop schemaProperty) (any, bool) {
	checkChoices := func(choices []schemaChoice) (any, bool) {
		for _, ch := range choices {
			label := strings.ToLower(strings.TrimSpace(FirstNonEmpty(ch.Title, jsonScalarString(ch.Const))))
			desc := strings.ToLower(strings.TrimSpace(ch.Description))
			if label == "none of the above" || label == "other" || strings.Contains(desc, "note field") {
				return decodeScalar(ch.Const, ch.Title), true
			}
		}
		return nil, false
	}
	if v, ok := checkChoices(prop.OneOf); ok {
		return v, true
	}
	if v, ok := checkChoices(prop.AnyOf); ok {
		return v, true
	}
	for i, raw := range prop.Enum {
		label := strings.ToLower(jsonScalarString(raw))
		if i < len(prop.EnumNames) && strings.TrimSpace(prop.EnumNames[i]) != "" {
			label = strings.ToLower(strings.TrimSpace(prop.EnumNames[i]))
		}
		if label == "none of the above" || label == "other" {
			return decodeScalar(raw, label), true
		}
	}
	return nil, false
}

func decodeScalar(raw json.RawMessage, fallback string) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fallback
	}
	var v any
	if json.Unmarshal(trimmed, &v) == nil {
		return v
	}
	return strings.TrimSpace(string(trimmed))
}

func coerceSchemaValue(prop schemaProperty, raw any) (val any, customText string, matched bool) {
	strVal, isStr := raw.(string)
	if isStr {
		strVal = strings.TrimSpace(strVal)
	}
	matchChoice := func(choices []schemaChoice) (any, bool) {
		cmpVal := strVal
		if !isStr {
			if raw == nil {
				return nil, false
			}
			cmpVal = strings.TrimSpace(fmt.Sprint(raw))
		}
		for _, ch := range choices {
			title := strings.TrimSpace(ch.Title)
			cStr := strings.TrimSpace(jsonScalarString(ch.Const))
			if (isStr && title != "" && strings.EqualFold(title, cmpVal)) || (cStr != "" && strings.EqualFold(cStr, cmpVal)) {
				return decodeScalar(ch.Const, FirstNonEmpty(cStr, title)), true
			}
		}
		return nil, false
	}
	if len(prop.OneOf) > 0 {
		if v, ok := matchChoice(prop.OneOf); ok {
			return v, "", true
		}
		return raw, strVal, false
	}
	if len(prop.AnyOf) > 0 {
		if v, ok := matchChoice(prop.AnyOf); ok {
			return v, "", true
		}
		return raw, strVal, false
	}
	if len(prop.Enum) > 0 {
		cmpVal := strVal
		if !isStr && raw != nil {
			cmpVal = strings.TrimSpace(fmt.Sprint(raw))
		}
		if cmpVal != "" {
			for i, ev := range prop.Enum {
				name := ""
				if i < len(prop.EnumNames) {
					name = strings.TrimSpace(prop.EnumNames[i])
				}
				eStr := strings.TrimSpace(jsonScalarString(ev))
				if (isStr && name != "" && strings.EqualFold(name, cmpVal)) || (eStr != "" && strings.EqualFold(eStr, cmpVal)) {
					return decodeScalar(ev, FirstNonEmpty(eStr, name)), "", true
				}
			}
		}
		return raw, FirstNonEmpty(strVal, cmpVal), false
	}
	switch strings.ToLower(strings.TrimSpace(prop.Type)) {
	case "boolean":
		if b, ok := raw.(bool); ok {
			return b, "", true
		}
		if isStr {
			switch strings.ToLower(strVal) {
			case "true", "yes", "1":
				return true, "", true
			case "false", "no", "0":
				return false, "", true
			}
		}
	case "integer":
		switch n := raw.(type) {
		case int, int64:
			return n, "", true
		case float64:
			if n == float64(int64(n)) {
				return int64(n), "", true
			}
		case string:
			if parsed, err := strconv.ParseInt(strVal, 10, 64); err == nil {
				return parsed, "", true
			}
		}
	case "number":
		switch n := raw.(type) {
		case float64, int, int64:
			return n, "", true
		case string:
			if parsed, err := strconv.ParseFloat(strVal, 64); err == nil {
				return parsed, "", true
			}
		}
	case "array":
		var rawItems []any
		switch arr := raw.(type) {
		case []any:
			rawItems = arr
		case []string:
			for _, item := range arr {
				rawItems = append(rawItems, item)
			}
		case string:
			if strVal == "" {
				return []any{}, "", true
			}
			if strings.Contains(strVal, ",") {
				if prop.Items != nil && (len(prop.Items.OneOf) > 0 || len(prop.Items.AnyOf) > 0 || len(prop.Items.Enum) > 0) {
					if _, _, exact := coerceSchemaValue(*prop.Items, strVal); exact {
						rawItems = []any{strVal}
						break
					}
				}
				for _, part := range strings.Split(strVal, ",") {
					if p := strings.TrimSpace(part); p != "" {
						rawItems = append(rawItems, p)
					}
				}
			} else {
				rawItems = []any{strVal}
			}
		}
		if rawItems != nil {
			if prop.Items != nil && (len(prop.Items.OneOf) > 0 || len(prop.Items.AnyOf) > 0 || len(prop.Items.Enum) > 0) {
				out := make([]any, 0, len(rawItems))
				var unmatched []string
				for _, elem := range rawItems {
					mv, ct, ok := coerceSchemaValue(*prop.Items, elem)
					if ok {
						out = append(out, mv)
					} else if ct != "" {
						unmatched = append(unmatched, ct)
					}
				}
				if len(unmatched) > 0 && len(out) == 0 {
					return rawItems, strings.Join(unmatched, ", "), false
				}
				if len(unmatched) > 0 {
					return out, strings.Join(unmatched, ", "), true
				}
				return out, "", true
			}
			return rawItems, "", true
		}
	}
	return raw, strVal, true
}

// StableClarificationID computes a deterministic ID for a clarification prompt,
// incorporating any structured question prompts and options so distinct rounds
// sharing a generic top-level prompt inside the same attempt do not collide.
func StableClarificationID(sessionID, attemptID, text string, questions ...harness.Question) string {
	h := sha256.New()
	_, _ = h.Write([]byte(sessionID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(attemptID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(text))
	for _, q := range questions {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(q.ID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(q.Prompt))
		for _, opt := range q.Options {
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(opt.Label))
		}
	}
	return "clarification-" + hex.EncodeToString(h.Sum(nil))
}
