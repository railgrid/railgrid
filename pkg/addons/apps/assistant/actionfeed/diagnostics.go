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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// MutationFailure is a typed file mutation's bounded failure.
type MutationFailure struct {
	ChangedFiles []string `json:"changedFiles,omitempty"`
	Code         string   `json:"code"`
	Operation    string   `json:"operation"`
	Path         string   `json:"path,omitempty"`
	Guidance     string   `json:"guidance"`
	RecoveryOf   string   `json:"recoveryOf,omitempty"`
}

func referenceID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "action-" + hex.EncodeToString(sum[:6])
}

// diagnostic classifies an error text; the text itself is never shown.
func diagnostic(id, rawError string) *Diagnostic {
	category := diagnosticCategory(rawError)
	return &Diagnostic{Category: category, Message: diagnosticMessage(category, rawError), ReferenceID: referenceID(id)}
}

// diagnosticForTool adds what the tool's contract says to a classified
// error: a provider read's terse error is the provider's, not unknown.
func diagnosticForTool(id, name, rawError string) *Diagnostic {
	d := diagnostic(id, rawError)
	if providerReadTool(name) {
		d.Category = "provider"
		d.Message = diagnosticMessage("provider", rawError)
	}
	return d
}

// diagnosticFromTypedResult classifies a result that reports its own
// failure (a status, phase or outcome) in an otherwise answered call.
func diagnosticFromTypedResult(id, name, result string) *Diagnostic {
	var payload struct {
		Status      string          `json:"status"`
		Phase       string          `json:"phase"`
		Outcome     string          `json:"outcome"`
		Code        string          `json:"code"`
		Error       json.RawMessage `json:"error"`
		IsError     bool            `json:"isError"`
		Successful  bool            `json:"successful"`
		SourceStale bool            `json:"sourceStale"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(result)), &payload); err != nil {
		return nil
	}
	status := ""
	for _, candidate := range []string{payload.Status, payload.Phase, payload.Outcome} {
		if strings.TrimSpace(candidate) != "" {
			status = strings.ToLower(strings.TrimSpace(candidate))
			break
		}
	}
	if payload.Successful && !payload.SourceStale || !typedFailureStatus(status) && !payload.IsError && !payload.SourceStale {
		return nil
	}
	category := "runtime"
	code := safeCode(payload.Code)
	message := "The action could not be completed."
	guidance := "Review the current state and retry only when the blocker is resolved."
	base := baseName(name)
	switch {
	case base == toolExecCommand && (status == "stale" || payload.SourceStale):
		category, code = "validation", "source_revision_stale"
		message = "The command ran against an older source revision; its result does not verify the current workspace."
		guidance = "Rerun the check against the current workspace revision before reporting its result."
	case base == toolExecCommand && (status == "outcome_unknown" || status == "unverifiable"):
		code = "command_outcome_unobserved"
		message = "The command outcome could not be confirmed; inspect the process and current workspace state before retrying."
		guidance = "Inspect the process and current workspace state before retrying."
	case base == toolExecCommand && status == "blocked" && code == "invalid_workdir":
		category, code = "validation", "command_workdir_blocked"
		message = "Command execution was blocked by its working-directory boundary."
		guidance = "Use a relative directory inside the selected component root, or omit workdir."
	case status == "timed_out":
		category, code = "timeout", defaultCode(code, "action_timed_out")
		message = "The action did not finish before its time limit."
	case status == "denied" || status == "rejected":
		category, code = "permission", defaultCode(code, "action_rejected")
		message = "App Studio did not permit this action to run."
	case mutationTool(name):
		category = "validation"
		if failure := mutationFailureFromResult(name, result); failure != nil {
			code = defaultCode(code, failure.Code)
			guidance = failure.Guidance
		}
		message = "The file mutation could not be completed."
	case providerReadTool(name):
		category, code = "provider", defaultCode(code, "provider_action_failed")
		message = "A connected provider could not complete this action."
	case status == "outcome_unknown" || status == "unverifiable":
		code = defaultCode(code, "action_outcome_unverified")
		message = "The action outcome could not be confirmed; inspect the current state before retrying."
	case status == "not_executed":
		code = defaultCode(code, "action_not_executed")
		message = "The action did not start."
	case status == "partial_failure":
		code = defaultCode(code, "action_partially_failed")
		message = "The action stopped after making partial progress."
	default:
		code = defaultCode(code, "action_failed")
	}
	return &Diagnostic{
		Category:    category,
		Message:     message,
		ReferenceID: referenceID(id),
		Code:        code,
		Operation:   boundedField(base, 64),
		Guidance:    boundedField(guidance, 320),
	}
}

func typedFailureStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "failure", "error", "partial_failure", "timed_out", "not_executed", "outcome_unknown", "unverifiable",
		"blocked", "denied", "not_configured", "not_ready", "rejected", "unavailable", "canceled", "cancelled", "stale":
		return true
	}
	return false
}

// safeCode is value if it reads as a code: lower-case, short, plain.
func safeCode(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) == 0 || len(value) > 64 {
		return ""
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' && r != '.' {
			return ""
		}
	}
	return value
}

func defaultCode(value, fallback string) string {
	if safe := safeCode(value); safe != "" {
		return safe
	}
	return fallback
}

// MutationFailureFromResult is the failure a typed mutation result reports,
// or nil.
func mutationFailureFromResult(name, result string) *MutationFailure {
	if !mutationTool(name) {
		return nil
	}
	var payload struct {
		Status       string          `json:"status"`
		Code         string          `json:"code"`
		Operation    string          `json:"operation"`
		Path         string          `json:"path"`
		ChangedFiles []string        `json:"changedFiles"`
		RecoveryOf   string          `json:"recoveryOf"`
		Guidance     string          `json:"guidance"`
		Error        json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(result)), &payload); err != nil || !typedFailureStatus(payload.Status) {
		return nil
	}
	var nested MutationFailure
	if len(payload.Error) > 0 && json.Unmarshal(payload.Error, &nested) == nil {
		if len(payload.ChangedFiles) == 0 {
			payload.ChangedFiles = nested.ChangedFiles
		}
		payload.Code = firstNonEmpty(payload.Code, nested.Code)
		payload.Operation = firstNonEmpty(payload.Operation, nested.Operation)
		payload.Path = firstNonEmpty(payload.Path, nested.Path)
		payload.RecoveryOf = firstNonEmpty(payload.RecoveryOf, nested.RecoveryOf)
	} else if len(payload.Error) > 0 {
		var text string
		if json.Unmarshal(payload.Error, &text) == nil && payload.Code == "" {
			payload.Code = mutationErrorCode(text)
		}
	}
	code := safeCode(payload.Code)
	if code == "" {
		code = "mutation_failed"
	}
	operation := baseName(name)
	if candidate := baseName(payload.Operation); candidate != "" && mutationTool(candidate) {
		operation = candidate
	}
	path := ""
	if strings.TrimSpace(payload.Path) != "" {
		if clean, err := workspace.CleanProjectPath(payload.Path); err == nil {
			path = safeTarget(clean)
		}
	}
	return &MutationFailure{
		ChangedFiles: sanitizedChangedFiles(payload.ChangedFiles),
		Code:         boundedField(code, 64),
		Operation:    boundedField(operation, 64),
		Path:         path,
		Guidance:     boundedField(recoveryGuidance(operation, code), 320),
		RecoveryOf:   boundedField(payload.RecoveryOf, 120),
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func sanitizedChangedFiles(paths []string) []string {
	const maxChangedFiles = 32
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		clean, err := workspace.CleanProjectPath(p)
		if err != nil {
			continue
		}
		safe := safeTarget(clean)
		if safe == "" || seen[safe] {
			continue
		}
		seen[safe] = true
		out = append(out, safe)
		if len(out) == maxChangedFiles {
			break
		}
	}
	return out
}

func recoveryGuidance(operation, code string) string {
	switch {
	case operation == toolCreateFile && code == string(workspace.MutationErrorTargetExists):
		return "The create target already exists. Read the complete file, then retry with replace_file and its current expectedVersion, or choose a different path."
	case operation == toolMoveFile && code == string(workspace.MutationErrorTargetExists):
		return "The move destination already exists. Read the current workspace and choose a different destination; do not overwrite it implicitly."
	case (operation == toolReplaceFile || operation == toolEditFile) && code == string(workspace.MutationErrorStale):
		return "The source is stale. Read the complete current file, then retry with its current expectedVersion; edit_file also needs an exact current oldString."
	case operation == toolEditFile && code == string(workspace.MutationErrorInvalidEditText):
		return "The edit's text is not the file's characters: it holds control characters absent from the file, or it was escaped twice (the two characters \\n or \\t where the file has a line break or tab). Copy oldString exactly from read_file content, with real line breaks and tabs and literal source characters such as < and >; for a change to most of a file use replace_file. This edit changed no files."
	case operation == toolEditFile && code == string(workspace.MutationErrorTextNotFound):
		return "oldString did not match the file. Read the relevant source and copy a unique exact substring, including whitespace and punctuation; do not include search line numbers. Retry with that oldString. This edit changed no files."
	case (operation == toolDeleteFile || operation == toolMoveFile) && code == string(workspace.MutationErrorTargetNotFound):
		return "The source file is missing. Re-read the workspace and retry only with an existing source path."
	case operation == toolEditFile && code == string(workspace.MutationErrorAmbiguous):
		return "The edit matched multiple locations. Re-read the file and provide a narrower exact oldString, or set replaceAll when every match should change."
	case code == string(workspace.MutationErrorConflict):
		return "The workspace changed during the mutation. Re-read the affected file and retry against the current version."
	case code == string(workspace.MutationErrorVersionRequired):
		return "Read the complete current file and pass its opaque version as expectedVersion before retrying."
	case code == string(workspace.MutationErrorNoChanges):
		return "The requested mutation would not change the file; reread the current content and choose a meaningful update."
	}
	return "Reread the current workspace state and retry the bounded mutation only after confirming the target and expectedVersion."
}

// cloneDiagnostic is d with every field bounded and its category known.
func cloneDiagnostic(d *Diagnostic) *Diagnostic {
	if d == nil {
		return nil
	}
	category := strings.TrimSpace(d.Category)
	switch category {
	case "configuration", "permission", "timeout", "validation", "runtime", "provider", "unknown":
	default:
		category = "unknown"
	}
	message := boundedField(safeText(d.Message), 240)
	if message == "" {
		message = "App Studio could not complete this action."
	}
	return &Diagnostic{
		Category:    category,
		Message:     message,
		ReferenceID: boundedField(d.ReferenceID, 48),
		Code:        safeCode(d.Code),
		Operation:   boundedField(d.Operation, 64),
		Path:        boundedField(d.Path, 240),
		Guidance:    boundedField(safeText(d.Guidance), 320),
	}
}

// safeText drops control characters other than whitespace.
func safeText(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, value)
}

// mergeDiagnostics keeps the more specific of two diagnostics, filling its
// gaps from the other.
func mergeDiagnostics(existing, next *Diagnostic) *Diagnostic {
	if existing == nil {
		return cloneDiagnostic(next)
	}
	merged := cloneDiagnostic(next)
	if merged == nil {
		return existing
	}
	if existing.Category == "unknown" && merged.Category != "unknown" {
		merged.Operation = firstNonEmpty(merged.Operation, existing.Operation)
		merged.Path = firstNonEmpty(merged.Path, existing.Path)
		merged.Guidance = firstNonEmpty(merged.Guidance, existing.Guidance)
		return merged
	}
	existing.Operation = firstNonEmpty(existing.Operation, merged.Operation)
	existing.Path = firstNonEmpty(existing.Path, merged.Path)
	existing.Guidance = firstNonEmpty(existing.Guidance, merged.Guidance)
	return existing
}

func applyPreviewPresentation(item *Item, id string, preview *PreviewInspection) {
	if item == nil || preview == nil {
		return
	}
	if preview.Interaction {
		item.Outcome = previewInteractionOutcome(preview)
	}
	d := diagnostic(id, "")
	d.Operation = toolInspectPreview
	if preview.Interaction {
		d.Operation = toolInteractPreview
	}
	switch preview.FailureKind {
	case "assertion":
		item.Title = "Preview assertions did not match"
		if preview.Interaction {
			item.Title = "Preview interaction failed"
		}
		item.Severity = SeverityAttention
		d.Category, d.Code = "validation", "preview_assertion_mismatch"
		d.Message = "One or more preview assertions did not match."
		if preview.AssertionCount > 0 && preview.FailedAssertionCount > 0 && preview.FailedAssertionCount <= preview.AssertionCount {
			d.Message = fmt.Sprintf("%d of %d preview assertions did not match.", preview.FailedAssertionCount, preview.AssertionCount)
		}
		d.Guidance = "Review the rendered accessibility evidence, correct the preview or assertion, and inspect again."
	case "application":
		item.Title, item.Severity = "Preview rendered with application errors", SeverityError
		d.Category, d.Code = "runtime", "preview_application_error"
		d.Message = "The preview rendered, but the browser detected application errors."
		d.Guidance = "Review the browser console and failed document or script requests."
	case "navigation":
		item.Title, item.Severity = "Preview could not be opened", SeverityError
		d.Category, d.Code = "runtime", "preview_navigation_failed"
		d.Message = "The browser could not open the development preview."
		d.Guidance = "Confirm the preview is ready and reachable, then inspect again."
	case "worker_unavailable":
		item.Title, item.Status, item.Severity = "Preview inspection unavailable", StatusFailed, SeverityError
		d.Category, d.Code = "runtime", "preview_worker_unavailable"
		d.Message = "The browser inspection service was unavailable."
		d.Guidance = "Restore the browser inspection service, then inspect again."
	case "not_current":
		item.Title, item.Status, item.Severity = "Waiting for the latest preview", StatusWaiting, SeverityAttention
		d.Category, d.Code = "runtime", "preview_not_current"
		d.Message = "The latest workspace changes had not reached the development preview yet."
		d.Guidance = "Wait for synchronization to finish, then inspect again."
	default:
		return
	}
	item.Diagnostic = d
}

func previewInteractionOutcome(preview *PreviewInspection) string {
	if preview == nil || !preview.Interaction {
		return ""
	}
	var parts []string
	if preview.InteractionStepCount > 0 {
		applied := min(max(preview.AppliedInteractionStepCount, 0), preview.InteractionStepCount)
		if applied == preview.InteractionStepCount {
			parts = append(parts, fmt.Sprintf("%d actions applied", applied))
		} else {
			parts = append(parts, fmt.Sprintf("%d/%d actions applied", applied, preview.InteractionStepCount))
		}
	}
	if preview.AssertionCount > 0 {
		failed := min(max(preview.FailedAssertionCount, 0), preview.AssertionCount)
		parts = append(parts, fmt.Sprintf("%d/%d assertions matched", preview.AssertionCount-failed, preview.AssertionCount))
	}
	return strings.Join(parts, " · ")
}

func mutationDiagnostic(id, name string, mutation *Mutation, failure *MutationFailure, rawError string) *Diagnostic {
	operation := baseName(name)
	code, path, guidance := "", "", ""
	if mutation != nil {
		operation = firstNonEmpty(boundedField(mutation.Operation, 64), operation)
		path = boundedField(mutation.Path, 240)
	}
	if failure != nil {
		code = boundedField(failure.Code, 64)
		operation = firstNonEmpty(boundedField(failure.Operation, 64), operation)
		path = firstNonEmpty(boundedField(failure.Path, 240), path)
		guidance = boundedField(failure.Guidance, 320)
	}
	if code == "" {
		code = mutationErrorCode(rawError)
	}
	if guidance == "" {
		guidance = recoveryGuidance(operation, code)
	}
	if path == "" {
		path = mutationErrorPath(rawError)
	}
	d := diagnostic(id, rawError)
	d.Code = boundedField(code, 64)
	d.Operation = boundedField(operation, 64)
	d.Path = boundedField(path, 240)
	d.Guidance = boundedField(guidance, 320)
	if message := mutationDiagnosticMessage(operation, code); message != "" {
		d.Message = message
	}
	return d
}

func mutationDiagnosticMessage(operation, code string) string {
	switch {
	case operation == toolCreateFile && code == string(workspace.MutationErrorTargetExists):
		return "The create target already exists."
	case operation == toolMoveFile && code == string(workspace.MutationErrorTargetExists):
		return "The move destination already exists."
	case (operation == toolReplaceFile || operation == toolEditFile) && code == string(workspace.MutationErrorStale):
		return "The file changed before this update was applied."
	case operation == toolEditFile && code == string(workspace.MutationErrorInvalidEditText):
		return "The edit contained unexpected characters. This edit changed no files."
	case operation == toolEditFile && code == string(workspace.MutationErrorTextNotFound):
		return "The text to replace did not match the file. This edit changed no files."
	case (operation == toolDeleteFile || operation == toolMoveFile) && code == string(workspace.MutationErrorTargetNotFound):
		return "The source file no longer exists."
	case operation == toolEditFile && code == string(workspace.MutationErrorAmbiguous):
		return "The requested text matched multiple locations."
	case code == string(workspace.MutationErrorConflict):
		return "The workspace changed during this mutation."
	case code == string(workspace.MutationErrorVersionRequired):
		return "This mutation needs the file's current version."
	case code == string(workspace.MutationErrorNoChanges):
		return "The requested update would not change the file."
	case code == string(workspace.MutationErrorInvalid):
		return "The mutation input was invalid."
	case code == "mutation_failed":
		return "The file mutation could not be completed."
	}
	return ""
}

var mutationErrorCodes = []workspace.MutationErrorCode{
	workspace.MutationErrorInvalid,
	workspace.MutationErrorTargetExists,
	workspace.MutationErrorTargetNotFound,
	workspace.MutationErrorVersionRequired,
	workspace.MutationErrorStale,
	workspace.MutationErrorTextNotFound,
	workspace.MutationErrorInvalidEditText,
	workspace.MutationErrorAmbiguous,
	workspace.MutationErrorNoChanges,
	workspace.MutationErrorConflict,
}

func mutationErrorCode(raw string) string {
	value := strings.ToLower(raw)
	for _, code := range mutationErrorCodes {
		if strings.Contains(value, string(code)) {
			return string(code)
		}
	}
	return ""
}

func mutationErrorPath(raw string) string {
	const marker = `path "`
	start := strings.Index(raw, marker)
	if start < 0 {
		return ""
	}
	start += len(marker)
	end := strings.Index(raw[start:], `"`)
	if end < 0 {
		return ""
	}
	path, err := workspace.CleanProjectPath(raw[start : start+end])
	if err != nil {
		return ""
	}
	return safeTarget(path)
}

func diagnosticMessage(category, raw string) string {
	value := strings.ToLower(raw)
	if category == "validation" {
		switch {
		case strings.Contains(value, string(workspace.MutationErrorInvalidEditText)):
			return mutationDiagnosticMessage(toolEditFile, string(workspace.MutationErrorInvalidEditText))
		case strings.Contains(value, string(workspace.MutationErrorTextNotFound)):
			return mutationDiagnosticMessage(toolEditFile, string(workspace.MutationErrorTextNotFound))
		case strings.Contains(value, string(workspace.MutationErrorStale)):
			return "The file changed or the requested source text was not present. App Studio will reread it before retrying."
		case strings.Contains(value, string(workspace.MutationErrorAmbiguous)):
			return "The requested source text matched more than one location; provide a narrower exact string or explicitly replace all."
		}
	}
	if category == "runtime" && hubOriginUnconfigured(value) {
		return "Private preview inspection is unavailable: this App Studio deployment has no usable public hub URL. Ask the platform operator to set it."
	}
	return map[string]string{
		"configuration": "The action was blocked by its configuration or workspace boundary.",
		"timeout":       "The action did not finish before its time limit.",
		"permission":    "App Studio did not have permission to complete this action.",
		"validation":    "The action could not run because its input was not valid.",
		"runtime":       "The development runtime could not complete this action.",
		"provider":      "A connected provider could not complete this action.",
		"unknown":       "App Studio could not complete this action.",
	}[category]
}

// hubOriginUnconfigured recognizes the preview tools' error for a
// deployment with no public hub origin: a configuration gap that surfaces
// as a preview failure.
func hubOriginUnconfigured(value string) bool {
	return strings.Contains(value, "no usable public hub url")
}

func diagnosticCategory(raw string) string {
	value := strings.ToLower(raw)
	switch {
	case hubOriginUnconfigured(value):
		return "runtime"
	case strings.Contains(value, "timeout"), strings.Contains(value, "timed out"), strings.Contains(value, "deadline exceeded"):
		return "timeout"
	case strings.Contains(value, "permission"), strings.Contains(value, "forbidden"), strings.Contains(value, "unauthorized"), strings.Contains(value, "access denied"),
		strings.Contains(value, "denied:"),
		strings.Contains(value, "plan approval required"), strings.Contains(value, "execution plan revision required"):
		return "permission"
	case strings.Contains(value, "validation"), strings.Contains(value, "invalid"), strings.Contains(value, "malformed"),
		strings.Contains(value, "required"), strings.Contains(value, "repository binding"),
		strings.Contains(value, string(workspace.MutationErrorStale)),
		strings.Contains(value, string(workspace.MutationErrorTextNotFound)),
		strings.Contains(value, string(workspace.MutationErrorAmbiguous)),
		strings.Contains(value, string(workspace.MutationErrorTargetExists)),
		strings.Contains(value, string(workspace.MutationErrorTargetNotFound)),
		strings.Contains(value, string(workspace.MutationErrorConflict)),
		strings.Contains(value, string(workspace.MutationErrorNoChanges)):
		return "validation"
	case strings.Contains(value, "runtime"), strings.Contains(value, "preview"), strings.Contains(value, "process exited"), strings.Contains(value, "server did not"):
		return "runtime"
	case strings.Contains(value, "provider"), strings.Contains(value, "mcp"), strings.Contains(value, "upstream"):
		return "provider"
	}
	return "unknown"
}
