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

package antigravity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const clarificationSystemPrompt = "Runner protocol: when asking the user a question that needs a reply, delimit it using " +
	harness.ClarificationOpen + " and " + harness.ClarificationClose + " or ask through the elicitation form. " +
	harness.ClarificationGuidance

const clarificationPreamble = clarificationSystemPrompt + "\n\nTask:\n"

type elicitationParams struct {
	SessionID       string          `json:"sessionId"`
	Message         string          `json:"message"`
	Prompt          string          `json:"prompt"`
	RequestedSchema json.RawMessage `json:"requestedSchema"`
	Questions       []struct {
		ID      string `json:"id"`
		Prompt  string `json:"prompt"`
		Options []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
	} `json:"questions"`
}

func (s *runState) handleClarificationRequest(msg wireMessage) error {
	var params elicitationParams
	if len(msg.Params) > 0 {
		_ = json.Unmarshal(msg.Params, &params)
	}
	if hasID(msg.ID) && s.conn != nil {
		// Decline/cancel in-band so the turn parks durably in Railgrid and
		// resumes cleanly on the next turn with the user's answer.
		_ = s.conn.respond(msg.ID, map[string]any{"action": "cancel"})
	}
	text := firstNonEmpty(params.Message, params.Prompt)
	var questions []harness.Question
	for _, q := range params.Questions {
		prompt := strings.TrimSpace(q.Prompt)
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
	if text == "" {
		text = "Antigravity requested user input"
	}
	clarification := &harness.Clarification{
		ID:        stableClarificationID(s.sessionID, s.attemptID, text),
		Text:      boundedText(text),
		Questions: questions,
	}
	if err := s.emitEvent(harness.Event{
		Type:          "needs_input",
		SessionID:     s.sessionID,
		TurnID:        s.attemptID,
		Message:       clarification.Text,
		Clarification: clarification,
	}); err != nil {
		return err
	}
	return &needsInputError{
		method:        msg.Method,
		message:       "Antigravity asked a product question",
		clarification: clarification,
	}
}

func parseClarificationMarker(sessionID, text string) *harness.Clarification {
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
		ID:   stableClarificationID(sessionID, "", body),
		Text: boundedText(body),
	}
}

func stableClarificationID(sessionID, attemptID, text string) string {
	digest := sha256.Sum256([]byte(sessionID + "\x00" + attemptID + "\x00" + text))
	return "clarification-" + hex.EncodeToString(digest[:])
}
