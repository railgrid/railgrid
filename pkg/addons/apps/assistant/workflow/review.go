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

package workflow

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// A review is a turn of its own with an explicit target, never an implicit
// gate on another turn's completion: App Studio's adaptation of Codex's
// review/start. The review verb validates its target here and starts the
// turn, read-only, with the content ReviewContent returns.

// ReviewTargetCurrentWorkspace is the one review target: the project's
// working copy as it is now.
const ReviewTargetCurrentWorkspace = "current_workspace"

// reviewInstructionsMaxBytes bounds a review's instructions.
const reviewInstructionsMaxBytes = 8 << 10

// ReviewTarget is what a review looks at.
type ReviewTarget struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions,omitempty"`
}

// ReviewContent validates target and returns the user message the review
// turn starts with: its instructions, or the default ask.
func ReviewContent(target ReviewTarget) (string, error) {
	kind := strings.ToLower(strings.TrimSpace(target.Type))
	instructions := strings.TrimSpace(target.Instructions)
	if kind != ReviewTargetCurrentWorkspace {
		return "", fmt.Errorf("review target.type must be %s", ReviewTargetCurrentWorkspace)
	}
	if !utf8.ValidString(instructions) || len(instructions) > reviewInstructionsMaxBytes {
		return "", fmt.Errorf("review target.instructions must be valid UTF-8 and at most %d bytes", reviewInstructionsMaxBytes)
	}
	if instructions == "" {
		return "Review the current Project workspace.", nil
	}
	return instructions, nil
}
