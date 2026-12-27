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

package harness

import (
	"context"
	"encoding/json"
	"errors"
)

// ErrElicitationParkExpired signals that an in-band elicitation park exceeded
// its live-process timeout and must fall back to durable parking so the edge
// process can be freed while the user responds later.
var ErrElicitationParkExpired = errors.New("in-band elicitation park expired")

// ElicitationRequest is one interactive ACP elicitation waiting on a human.
// RequestedSchema stays runner-internal and is never serialized onto runner/v1
// Receipts.
type ElicitationRequest struct {
	ID              string
	Clarification   Clarification
	RequestedSchema json.RawMessage
}

// ElicitationAnswer is the structured response delivered back into a blocked
// ACP elicitation/create or session/request_input RPC.
type ElicitationAnswer struct {
	Action  string         // "accept" | "decline" | "cancel"
	Content map[string]any // schema-keyed values when Action == "accept"
	RawText string
}

// ElicitationAsker parks the current turn on an interactive question and blocks
// until a human answers, the park TTL expires (ErrElicitationParkExpired), or
// ctx is cancelled.
type ElicitationAsker interface {
	AskElicitation(ctx context.Context, req ElicitationRequest) (ElicitationAnswer, error)
}
