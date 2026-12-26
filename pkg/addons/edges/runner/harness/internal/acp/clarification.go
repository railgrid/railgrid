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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// ClarificationPreamble instructs the model to prefer its native interactive
// question/elicitation tool and fall back to delimited markers only when no
// interactive question tool is available.
const ClarificationPreamble = "Runner protocol: when asking the user a question that needs a reply, prefer your native interactive question or elicitation tool " +
	"(such as AskUserQuestion, request_user_input, ask_question, or ACP elicitation) with structured options whenever available. " +
	"Only if you have no interactive question tool available, delimit the question using " +
	harness.ClarificationOpen + " and " + harness.ClarificationClose + ". " +
	harness.ClarificationGuidance + "\n\nTask:\n"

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
	if HasID(msg.ID) && s.Conn != nil {
		// Decline/cancel in-band so the turn parks durably in Railgrid and
		// resumes cleanly on the next turn with the user's answer.
		_ = s.Conn.Respond(msg.ID, map[string]any{"action": "cancel"})
		if s.SessionID != "" {
			_ = s.Conn.Notify("session/cancel", map[string]any{"sessionId": s.SessionID})
		}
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
	clarification := &harness.Clarification{
		ID:        StableClarificationID(s.SessionID, s.AttemptID, text, questions...),
		Text:      BoundedText(text),
		Questions: questions,
	}
	if s.PendingText.Len() > 0 {
		if err := s.FlushCommentary(); err != nil {
			return err
		}
	}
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

// ParseClarificationMarker extracts a delimited clarification request from text.
func ParseClarificationMarker(sessionID, text string) *harness.Clarification {
	open := strings.Index(text, harness.ClarificationOpen)
	if open < 0 {
		return nil
	}
	rest := text[open+len(harness.ClarificationOpen):]
	closer := strings.Index(rest, harness.ClarificationClose)
	if closer < 0 {
		return nil
	}
	body := strings.TrimSpace(rest[:closer])
	if body == "" {
		return nil
	}
	return &harness.Clarification{
		ID:   StableClarificationID(sessionID, "", body),
		Text: BoundedText(body),
	}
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
