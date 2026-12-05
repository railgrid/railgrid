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

package actionfeed

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// diffMaxBytes bounds the diff a mutation payload carries.
const diffMaxBytes = 16 << 10

// Renderer projects tool calls into the feed's payloads. Its zero value is
// ready.
type Renderer struct {
	// Minimal withholds targets and outcomes: the feed shows what kind of
	// work ran and how it ended, nothing about what it touched.
	Minimal bool
	// Exec is the exec disclosure of an exec_command call, owned by the
	// exec tool; nil shows none.
	Exec func(call Call) json.RawMessage
}

// ToolCall is App Studio's tool-call event, the typed detail beside the
// action row.
type ToolCall struct {
	ID                string             `json:"id"`
	Name              string             `json:"name,omitempty"`
	Status            string             `json:"status"`
	Arguments         string             `json:"arguments,omitempty"`
	Summary           string             `json:"summary,omitempty"`
	Error             string             `json:"error,omitempty"`
	Exec              json.RawMessage    `json:"exec,omitempty"`
	Mutation          *Mutation          `json:"mutation,omitempty"`
	PreviewInspection *PreviewInspection `json:"previewInspection,omitempty"`
	FailureDiagnostic *Diagnostic        `json:"failureDiagnostic,omitempty"`
	Sequence          int                `json:"sequence,omitempty"`
}

// Mutation is a file change and its diff.
type Mutation struct {
	Operation     string   `json:"operation,omitempty"`
	Changed       bool     `json:"changed,omitempty"`
	Path          string   `json:"path,omitempty"`
	PreviousPath  string   `json:"previousPath,omitempty"`
	Paths         []string `json:"paths,omitempty"`
	Additions     int      `json:"additions,omitempty"`
	Deletions     int      `json:"deletions,omitempty"`
	Replacements  int      `json:"replacements,omitempty"`
	Diff          string   `json:"diff,omitempty"`
	DiffTruncated bool     `json:"diffTruncated,omitempty"`
	RecoveryOf    string   `json:"recoveryOf,omitempty"`
}

// PreviewInspection is a preview check's bounded classification. Page
// output (snapshots, console, network, titles, assertion text) is
// application data and never part of it.
type PreviewInspection struct {
	FailureKind                 string `json:"failureKind,omitempty"`
	AssertionCount              int    `json:"assertionCount,omitempty"`
	FailedAssertionCount        int    `json:"failedAssertionCount,omitempty"`
	Interaction                 bool   `json:"interaction,omitempty"`
	InteractionStepCount        int    `json:"interactionStepCount,omitempty"`
	AppliedInteractionStepCount int    `json:"appliedInteractionStepCount,omitempty"`
}

// Capture is a stored preview screenshot.
type Capture struct {
	AttachmentID string `json:"attachmentID"`
	MIMEType     string `json:"mimeType,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
	Bytes        int    `json:"bytes,omitempty"`
}

// Payload is what Item adds to an item's Data.
type Payload struct {
	Action   *Item     `json:"action,omitempty"`
	ToolCall *ToolCall `json:"toolCall,omitempty"`
	Capture  *Capture  `json:"capture,omitempty"`
}

// toolData is the engine's Data of a tool_call item.
type toolData struct {
	CallID    string `json:"callID"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
	Error     bool   `json:"error,omitempty"`
}

// approvalData is the Data of an approval item: the assistant.Request the
// turn waits on, whose Payload is tools.ApprovalPayload.
type approvalData struct {
	ID       string                 `json:"id"`
	State    assistant.RequestState `json:"state"`
	Payload  approvalPayload        `json:"payload"`
	Response struct {
		Approved bool `json:"approved"`
	} `json:"response"`
}

// approvalPayload is tools.ApprovalPayload.
type approvalPayload struct {
	Tool   string          `json:"tool"`
	CallID string          `json:"callID"`
	Args   json.RawMessage `json:"args,omitempty"`
	Reason string          `json:"reason,omitempty"`
}

// approvalIDPrefix keeps an approval's row apart from the row of the call
// it authorizes, which has the same call id.
const approvalIDPrefix = "approval:"

// CallOf reads a tool_call or approval item as a Call; ok is false for any
// other item, and for an approved approval: the call's own row follows it.
func CallOf(it assistant.Item) (Call, bool) {
	switch it.Type {
	case assistant.ItemToolCall:
		var d toolData
		if json.Unmarshal(it.Data, &d) != nil || d.Name == "" {
			return Call{}, false
		}
		call := Call{ID: d.CallID, Name: d.Name, Arguments: d.Arguments}
		switch {
		case it.Status == assistant.ItemInProgress:
			call.Status = "running"
		case it.Status == assistant.ItemFailed || d.Error:
			call.Status, call.Error = "failed", it.Content
		default:
			call.Result = it.Content
			call.Status = resultStatus(d.Name, it.Content)
		}
		return call, true
	case assistant.ItemApproval:
		var d approvalData
		if json.Unmarshal(it.Data, &d) != nil || d.Payload.Tool == "" {
			return Call{}, false
		}
		call := Call{ID: approvalIDPrefix + firstNonEmpty(d.Payload.CallID, d.ID), Name: d.Payload.Tool, Arguments: string(d.Payload.Args), Summary: d.Payload.Reason}
		switch d.State {
		case assistant.RequestCanceled:
			call.Status = "canceled"
		case assistant.RequestResolved:
			if d.Response.Approved {
				return Call{}, false
			}
			call.Status = "rejected"
		default:
			call.Status = "permission_required"
		}
		return call, true
	}
	return Call{}, false
}

// resultStatus is a succeeded call's status as its typed result reports it.
func resultStatus(name, result string) string {
	decoded := map[string]any{}
	if json.Unmarshal([]byte(strings.TrimSpace(result)), &decoded) != nil {
		return "succeeded"
	}
	switch strings.ToLower(stringArg(decoded["status"])) {
	case "pending", "running":
		return "running"
	case "canceled", "cancelled":
		return "canceled"
	case "failed", "partial_failure", "error", "timed_out", "outcome_unknown", "unverifiable":
		return "failed"
	case "not_executed":
		return "not_executed"
	}
	base := baseName(name)
	if base != toolCommitFiles && base != toolCommitProjectFiles {
		return "succeeded"
	}
	switch strings.ToLower(stringArg(decoded["phase"])) {
	case "pending", "running":
		return "running"
	case "failed":
		return "failed"
	}
	return "succeeded"
}

// Render is the payloads of call.
func (r Renderer) Render(call Call) Payload {
	if call.Summary == "" {
		call.Summary = Summarize(call.Name, call.Result)
	}
	action := r.Present(call)
	if authenticationTool(call.Name) {
		return Payload{Action: &action}
	}
	tc := &ToolCall{
		ID:        call.ID,
		Name:      call.Name,
		Status:    call.Status,
		Arguments: call.Arguments,
		Summary:   boundedField(safeText(call.Summary), 1000),
		Exec:      action.Exec,
		Sequence:  call.Sequence,
	}
	if call.Error != "" {
		tc.Error = boundedField(safeText(call.Error), 1000)
	}
	if _, browser := browserTool(call.Name); browser {
		// Native browser arguments and receipts are application data.
		tc.Arguments, tc.Summary, tc.Error = "", "", ""
	} else {
		tc.Mutation = mutationFromResult(call.Name, call.Result)
		tc.PreviewInspection = PreviewInspectionFromResult(call.Name, call.Result)
	}
	if action.Status == StatusFailed || action.Status == StatusRejected {
		tc.FailureDiagnostic = diagnosticFromTypedResult(call.ID, call.Name, call.Result)
	}
	if r.Minimal {
		tc.Arguments, tc.Summary, tc.Mutation = "", "", nil
	}
	return Payload{Action: &action, ToolCall: tc, Capture: captureFromResult(call.Name, call.Result)}
}

// Item is it with the payloads added to its Data, or it unchanged when it
// is not a tool call or an approval.
func (r Renderer) Item(it assistant.Item) assistant.Item {
	call, ok := CallOf(it)
	if !ok {
		return it
	}
	data := map[string]json.RawMessage{}
	if json.Unmarshal(it.Data, &data) != nil {
		return it
	}
	payload := r.Render(call)
	for key, value := range map[string]any{"action": payload.Action, "toolCall": payload.ToolCall, "capture": payload.Capture} {
		if raw, err := json.Marshal(value); err == nil && string(raw) != "null" {
			data[key] = raw
		}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return it
	}
	it.Data = raw
	return it
}

// Event is ev with the item it carries decorated (item.started and
// item.completed), or ev unchanged.
func (r Renderer) Event(ev assistant.Event) assistant.Event {
	if ev.Type != assistant.EventItemStarted && ev.Type != assistant.EventItemCompleted {
		return ev
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(ev.Data, &body) != nil || body["item"] == nil {
		return ev
	}
	var it assistant.Item
	if json.Unmarshal(body["item"], &it) != nil {
		return ev
	}
	decorated := r.Item(it)
	raw, err := json.Marshal(decorated)
	if err != nil {
		return ev
	}
	body["item"] = raw
	if data, err := json.Marshal(body); err == nil {
		ev.Data = data
	}
	return ev
}

// mutationFromResult is the file change a mutation tool's result reports.
func mutationFromResult(name, result string) *Mutation {
	if !mutationTool(name) {
		return nil
	}
	var decoded struct {
		workspace.MutationResult
		Changed    *bool  `json:"changed"`
		Status     string `json:"status"`
		Phase      string `json:"phase"`
		RecoveryOf string `json:"recoveryOf"`
	}
	if json.Unmarshal([]byte(result), &decoded) != nil {
		return nil
	}
	if decoded.Operation != "" && decoded.Operation != baseName(name) {
		return nil
	}
	status := firstNonEmpty(strings.TrimSpace(decoded.Status), strings.TrimSpace(decoded.Phase))
	changed := !typedFailureStatus(status)
	if decoded.Changed != nil {
		changed = *decoded.Changed
	}
	diff, truncated := boundedDiff(decoded.Diff)
	return &Mutation{
		Operation:     decoded.Operation,
		Changed:       changed,
		Path:          decoded.Path,
		PreviousPath:  decoded.PreviousPath,
		Paths:         append([]string(nil), decoded.Paths...),
		Additions:     decoded.Additions,
		Deletions:     decoded.Deletions,
		Replacements:  decoded.Replacements,
		Diff:          diff,
		DiffTruncated: truncated,
		RecoveryOf:    boundedField(decoded.RecoveryOf, 120),
	}
}

func boundedDiff(diff string) (string, bool) {
	if len(diff) <= diffMaxBytes {
		return diff, false
	}
	raw := []byte(diff)[:diffMaxBytes]
	for len(raw) > 0 && !utf8.Valid(raw) {
		raw = raw[:len(raw)-1]
	}
	return string(raw), true
}

// mutationTargetFromResult prefers the normalized paths the working copy
// returned over the model's arguments.
func mutationTargetFromResult(m *Mutation, tool string) string {
	if m == nil {
		return ""
	}
	if tool == toolMoveFile {
		source, destination := cleanPath(m.PreviousPath), cleanPath(m.Path)
		switch {
		case source == "":
			return destination
		case destination == "":
			return source
		}
		return source + " -> " + destination
	}
	return cleanPath(m.Path)
}

func cleanPath(raw string) string {
	clean, err := workspace.CleanProjectPath(raw)
	if err != nil {
		return ""
	}
	return safeTarget(clean)
}

// PreviewInspectionFromResult classifies a preview tool's result, or nil.
func PreviewInspectionFromResult(name, raw string) *PreviewInspection {
	if !previewTool(name) {
		return nil
	}
	var result struct {
		FailureKind string `json:"failureKind"`
		Assertions  []struct {
			Passed bool `json:"passed"`
		} `json:"assertions"`
		Steps []struct {
			Applied bool `json:"applied"`
		} `json:"steps"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &result) != nil {
		return nil
	}
	var p *PreviewInspection
	switch kind := strings.TrimSpace(result.FailureKind); kind {
	case "assertion", "application", "navigation", "worker_unavailable", "not_current":
		p = &PreviewInspection{FailureKind: kind}
	}
	countAssertions := func(p *PreviewInspection) {
		p.AssertionCount = len(result.Assertions)
		p.FailedAssertionCount = 0
		for _, a := range result.Assertions {
			if !a.Passed {
				p.FailedAssertionCount++
			}
		}
	}
	if baseName(name) != toolInteractPreview {
		if p != nil && p.FailureKind == "assertion" {
			countAssertions(p)
		}
		return p
	}
	if p == nil {
		p = &PreviewInspection{}
	}
	p.Interaction = true
	countAssertions(p)
	p.InteractionStepCount = len(result.Steps)
	for _, step := range result.Steps {
		if step.Applied {
			p.AppliedInteractionStepCount++
		}
	}
	return p
}

// captureFromResult is the screenshot a preview tool stored.
func captureFromResult(name, raw string) *Capture {
	if !previewTool(name) && baseName(name) != "browser_take_screenshot" {
		return nil
	}
	var result struct {
		Screenshot *Capture `json:"screenshot"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &result) != nil || result.Screenshot == nil {
		return nil
	}
	c := *result.Screenshot
	c.AttachmentID = boundedField(c.AttachmentID, 128)
	if c.AttachmentID == "" {
		return nil
	}
	c.MIMEType = boundedField(c.MIMEType, 64)
	c.SHA256 = safeCode(c.SHA256)
	return &c
}
