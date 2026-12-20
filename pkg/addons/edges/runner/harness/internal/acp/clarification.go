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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// ClarificationPreamble instructs the model to emit delimited clarification
// markers or use ACP elicitation forms when it needs a user reply.
const ClarificationPreamble = "Runner protocol: when asking the user a question that needs a reply, delimit it using " +
	harness.ClarificationOpen + " and " + harness.ClarificationClose + " or ask through the elicitation form. " +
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

func extractSchemaQuestions(raw json.RawMessage) []harness.Question {
	if len(raw) == 0 {
		return nil
	}
	var schema struct {
		Properties map[string]struct {
			Title       string   `json:"title"`
			Description string   `json:"description"`
			Enum        []string `json:"enum"`
		} `json:"properties"`
	}
	if json.Unmarshal(raw, &schema) != nil || len(schema.Properties) == 0 {
		return nil
	}
	var out []harness.Question
	for id, prop := range schema.Properties {
		prompt := FirstNonEmpty(prop.Description, prop.Title, id)
		hq := harness.Question{ID: id, Prompt: prompt}
		for _, val := range prop.Enum {
			hq.Options = append(hq.Options, harness.QuestionOption{Label: val})
		}
		out = append(out, hq)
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
		questions = extractSchemaQuestions(params.RequestedSchema)
		if text == "" && len(questions) > 0 {
			text = questions[0].Prompt
		}
	}
	if text == "" {
		text = s.displayName() + " requested user input"
	}
	clarification := &harness.Clarification{
		ID:        StableClarificationID(s.SessionID, s.AttemptID, text),
		Text:      BoundedText(text),
		Questions: questions,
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

// StableClarificationID computes a deterministic ID for a clarification prompt.
func StableClarificationID(sessionID, attemptID, text string) string {
	digest := sha256.Sum256([]byte(sessionID + "\x00" + attemptID + "\x00" + text))
	return "clarification-" + hex.EncodeToString(digest[:])
}
