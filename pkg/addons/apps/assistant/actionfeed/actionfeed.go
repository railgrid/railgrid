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

// Package actionfeed turns the App Studio assistant's tool calls into what
// the App Studio console shows of them: a bounded, server-owned action row
// (what kind of work, its lifecycle, a safe target and outcome, and a
// classified diagnostic when it failed) and the typed details its renderers
// draw (a file change and its diff, a command's execution, a preview check,
// a screenshot). Tool arguments and results are application data: only what
// the rules below derive from them reaches a person, never the raw payload.
//
// # How it is applied
//
// The engine records a tool call as a tool_call item whose Data is
// {callID, name, arguments, error}, its Content the result. Renderer.Item
// decorates such an item before it is served, and Renderer.Event an
// item.started or item.completed event that carries one, by adding the
// payloads below to the item's Data. It is a projection: nothing is stored,
// so a reload renders what a live stream did, and an item written before a
// rule changed renders by the new rule. An approval item (Data is the
// assistant.Request, its Payload tools.ApprovalPayload) gets the call's row
// as the request stands: waiting while pending, rejected when refused,
// canceled when its turn ended first, and none once approved, since the
// call's own row follows. Its id is its own, never the call's.
//
// It needs nothing injected. Renderer.Exec, when set, supplies the exec
// disclosure of a command call; the exec tool owns that shape.
// Renderer.Minimal withholds targets and outcomes.
//
// # Payloads
//
// Added to a tool_call or approval item's Data; the shapes are App Studio's,
// field names and all, so its renderers port unchanged:
//
//	action      Item: the action row.
//	              id          "feed-" + 24 hex of the call id's SHA-256
//	              kind        inspect | clarify | edit | run | commit | plan | other
//	              mediaKind   "image" for a viewed image, else omitted
//	              status      running | waiting | succeeded | canceled | skipped |
//	                          failed | rejected | retrying | recovered
//	              title       lifecycle copy ("Reading file", "Read file", ...)
//	              target      a safe path, component, ref or route; omitted when
//	                          minimal
//	              outcome     "+12 -3", "3 project files", "2 actions applied · 1/1
//	                          assertions matched"
//	              count       the number the outcome counts
//	              severity    normal | attention | error
//	              groupKey    inspect:files | inspect:search | edit:files |
//	                          run:checks, on succeeded rows a client may fold
//	              groupTitle  the folded row's title
//	              sequence    the call's order in the turn, when known
//	              recoveryOf  the action id a mutation retried
//	              diagnostic  Diagnostic, on failed and rejected rows
//	              exec        the exec disclosure, opaque here (Renderer.Exec)
//	Diagnostic  {category, message, referenceID, code, operation, path,
//	            guidance}: category is configuration | permission | timeout |
//	            validation | runtime | provider | unknown; referenceID is
//	            "action-" + 12 hex of the call id's SHA-256.
//	toolCall    ToolCall: App Studio's tool-call event,
//	            {id, name, status, arguments, summary, error, exec, mutation,
//	            previewInspection, failureDiagnostic, sequence}, with
//	              mutation           Mutation {operation, changed, path,
//	                                 previousPath, paths, additions, deletions,
//	                                 replacements, diff (at most 16 KiB),
//	                                 diffTruncated, recoveryOf}: the file change
//	              previewInspection  PreviewInspection {failureKind,
//	                                 assertionCount, failedAssertionCount,
//	                                 interaction, interactionStepCount,
//	                                 appliedInteractionStepCount}: never page
//	                                 output
//	              failureDiagnostic  Diagnostic from a typed failed result
//	capture     Capture {attachmentID, mimeType, sha256, bytes}: the screenshot
//	            a preview tool stored, new in v2 (App Studio never kept the
//	            pixels). A client renders it from the attachment.
//
// Plan steps are not here: write_todos updates are journaled as
// x.apps.plan by the ADK runtime.
//
// # Provenance
//
// Ported from providers/app-studio/api/assistant_action_feed.go (1636
// lines) with the result summaries of llm.go it reads. Changed: the
// disclosure switch is Renderer.Minimal instead of APP_STUDIO_TOOL_DISCLOSURE;
// the live and the replayed projection are one (v1 had one per source, with
// run-state metadata on the live one); a browser tool the approved catalog
// lists but the presentation table does not is hidden instead of given a
// generic row, since the table covers the catalog. Dropped: the mutation
// recovery-reference validation against run state
// (projectAssistantValidatedMutationRecoveryOf and the identity checks),
// which is the file tools' to do before a recoveryOf reaches a result; the
// action-feed update and finalize bookkeeping and the image-view row
// (projectAssistantActionFeedItemFromModelInput), which v2's items and
// attachments replace; and the follow-up and permission constructors, whose
// v2 counterparts are input and approval items.
package actionfeed

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kinds of action.
const (
	KindInspect = "inspect"
	KindClarify = "clarify"
	KindEdit    = "edit"
	KindRun     = "run"
	KindCommit  = "commit"
	KindPlan    = "plan"
	KindOther   = "other"
)

// Statuses of an action.
const (
	StatusRunning   = "running"
	StatusWaiting   = "waiting"
	StatusSucceeded = "succeeded"
	StatusCanceled  = "canceled"
	StatusSkipped   = "skipped"
	StatusFailed    = "failed"
	StatusRejected  = "rejected"
	StatusRetrying  = "retrying"
	StatusRecovered = "recovered"
)

// Severities of an action.
const (
	SeverityNormal    = "normal"
	SeverityAttention = "attention"
	SeverityError     = "error"
)

// The App Studio tools the feed knows by name.
const (
	toolReadFile                 = "read_file"
	toolLS                       = "ls"
	toolGlob                     = "glob"
	toolGrep                     = "grep"
	toolLoadSkill                = "load_skill"
	toolReadSkillResource        = "read_skill_resource"
	toolCreateFile               = "create_file"
	toolReplaceFile              = "replace_file"
	toolEditFile                 = "edit_file"
	toolDeleteFile               = "delete_file"
	toolMoveFile                 = "move_file"
	toolImportAttachment         = "import_attachment"
	toolDownloadFile             = "download_file"
	toolPlanProjectChanges       = "plan_project_changes"
	toolCheckProjectReadiness    = "check_project_readiness"
	toolPrepareProjectDeployment = "prepare_project_deployment"
	toolGetRuntimeStatus         = "get_runtime_status"
	toolGetPreviewURL            = "get_preview_url"
	toolInspectPreview           = "inspect_development_preview"
	toolInteractPreview          = "interact_development_preview"
	toolGetRuntimeLogs           = "get_runtime_logs"
	toolVerifyRuntime            = "verify_development_runtime"
	toolRestartRuntime           = "restart_runtime"
	toolSetRuntimeEnv            = "set_runtime_env"
	toolExecCommand              = "exec_command"
	toolAskFollowUp              = "ask_follow_up"
	toolHydrateWorkspace         = "hydrate_workspace"
	toolCommitFiles              = "commit_files"
	toolCommitProjectFiles       = "commit_project_files"
	toolGetAuthentication        = "get_project_authentication"
	toolConfigureAuthentication  = "configure_project_authentication"
)

// Item is one action row.
type Item struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	MediaKind  string          `json:"mediaKind,omitempty"`
	Status     string          `json:"status"`
	Title      string          `json:"title"`
	Target     string          `json:"target,omitempty"`
	Outcome    string          `json:"outcome,omitempty"`
	Count      int             `json:"count,omitempty"`
	Severity   string          `json:"severity"`
	GroupKey   string          `json:"groupKey,omitempty"`
	GroupTitle string          `json:"groupTitle,omitempty"`
	Sequence   int             `json:"sequence,omitempty"`
	RecoveryOf string          `json:"recoveryOf,omitempty"`
	Diagnostic *Diagnostic     `json:"diagnostic,omitempty"`
	Exec       json.RawMessage `json:"exec,omitempty"`
}

// Diagnostic is a failed action's classified, bounded cause.
type Diagnostic struct {
	Category    string `json:"category"`
	Message     string `json:"message"`
	ReferenceID string `json:"referenceID"`
	Code        string `json:"code,omitempty"`
	Operation   string `json:"operation,omitempty"`
	Path        string `json:"path,omitempty"`
	Guidance    string `json:"guidance,omitempty"`
}

// Call is a tool call as the feed reads it.
type Call struct {
	ID   string
	Name string
	// Status is App Studio's lifecycle: requested or running, succeeded or
	// completed, failed, rejected, canceled, skipped, permission_required,
	// input_required, and the typed failures (timed_out, stale, ...).
	Status    string
	Arguments string
	// Summary is the result summary; Present derives it from Result when
	// empty.
	Summary  string
	Error    string
	Result   string
	Sequence int
}

// browserPresentation is the bounded product copy of one approved native
// browser operation. Its names, arguments and receipts never reach the feed.
type browserPresentation struct {
	kind, active, succeeded, failed string
}

// browserPresentations covers the approved native browser catalog. A
// browser_* name not in it (another catalog, a namespaced tool) stays an
// ordinary unknown tool.
var browserPresentations = map[string]browserPresentation{
	"browser_navigate":         {KindInspect, "Opening preview", "Opened preview", "Preview navigation failed"},
	"browser_navigate_back":    {KindInspect, "Going back in preview", "Went back in preview", "Preview back navigation failed"},
	"browser_navigate_forward": {KindInspect, "Going forward in preview", "Went forward in preview", "Preview forward navigation failed"},
	"browser_snapshot":         {KindInspect, "Inspecting preview", "Inspected preview", "Preview inspection failed"},
	"browser_console_messages": {KindInspect, "Reviewing browser console", "Reviewed browser console", "Browser console review failed"},
	"browser_network_requests": {KindInspect, "Reviewing preview network", "Reviewed preview network", "Preview network review failed"},
	"browser_take_screenshot":  {KindInspect, "Capturing preview screenshot", "Captured preview screenshot", "Preview screenshot failed"},
	"browser_wait_for":         {KindInspect, "Waiting for preview", "Waited for preview", "Preview wait failed"},
	"browser_click":            {KindRun, "Interacting with preview", "Interacted with preview", "Preview interaction failed"},
	"browser_drag":             {KindRun, "Dragging in preview", "Dragged in preview", "Preview drag failed"},
	"browser_fill_form":        {KindRun, "Filling preview form", "Filled preview form", "Preview form fill failed"},
	"browser_handle_dialog":    {KindRun, "Handling preview dialog", "Handled preview dialog", "Preview dialog handling failed"},
	"browser_hover":            {KindRun, "Hovering in preview", "Hovered in preview", "Preview hover failed"},
	"browser_press_key":        {KindRun, "Pressing a preview key", "Pressed a preview key", "Preview key press failed"},
	"browser_resize":           {KindRun, "Resizing preview", "Resized preview", "Preview resize failed"},
	"browser_select_option":    {KindRun, "Selecting a preview option", "Selected a preview option", "Preview option selection failed"},
	"browser_type":             {KindRun, "Typing in preview", "Typed in preview", "Preview typing failed"},
	"browser_close":            {KindRun, "Closing preview browser", "Closed preview browser", "Preview browser close failed"},
}

// browserTool is the presentation of an approved native browser tool. Its
// exact name is matched: a provider namespace ending in an approved name is
// still unknown.
func browserTool(name string) (browserPresentation, bool) {
	p, ok := browserPresentations[strings.ToLower(strings.TrimSpace(name))]
	return p, ok
}

// baseName is a tool name without its provider namespace.
func baseName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if idx := strings.LastIndex(name, "__"); idx >= 0 {
		return name[idx+2:]
	}
	return name
}

func mutationTool(name string) bool {
	switch baseName(name) {
	case toolCreateFile, toolReplaceFile, toolEditFile, toolDeleteFile, toolMoveFile, toolImportAttachment, toolDownloadFile:
		return true
	}
	return false
}

func previewTool(name string) bool {
	base := baseName(name)
	return base == toolInspectPreview || base == toolInteractPreview
}

// providerReadTool is a read of another add-on through its MCP tools.
func providerReadTool(name string) bool {
	switch baseName(name) {
	case "list_templates", "describe_template", "list_instances", "get_instance", "list_tables", "describe_table", "list_runs", "get_run", "list_agents":
		return strings.Contains(name, "__")
	}
	return false
}

// Present is a call's action row: v1's presentProjectAssistantAction with
// the typed diagnostics and preview presentation folded in.
func (r Renderer) Present(call Call) Item {
	if call.Summary == "" {
		call.Summary = Summarize(call.Name, call.Result)
	}
	_, browser := browserTool(call.Name)
	item := r.present(call)
	item.Sequence = call.Sequence
	if authenticationTool(call.Name) {
		return item
	}
	failed := item.Status == StatusFailed || item.Status == StatusRejected
	if browser {
		// A native browser action has its own bounded row: no exec
		// disclosure, no mutation linkage, whatever its result says.
		if failed {
			item.Diagnostic = mergeDiagnostics(item.Diagnostic, diagnosticFromTypedResult(call.ID, call.Name, call.Result))
		}
		return item
	}
	if r.Exec != nil && baseName(call.Name) == toolExecCommand {
		item.Exec = r.Exec(call)
	}
	mutation := mutationFromResult(call.Name, call.Result)
	if mutation != nil {
		item.RecoveryOf = boundedField(mutation.RecoveryOf, 120)
	}
	switch {
	case failed && mutationTool(call.Name):
		item.Diagnostic = mutationDiagnostic(call.ID, call.Name, mutation, mutationFailureFromResult(call.Name, call.Result), call.Error)
	case failed && providerReadTool(call.Name):
		item.Diagnostic = diagnosticForTool(call.ID, call.Name, call.Error)
	}
	if previewTool(call.Name) {
		applyPreviewPresentation(&item, call.ID, PreviewInspectionFromResult(call.Name, call.Result))
	}
	if item.Status == StatusFailed || item.Status == StatusRejected {
		item.Diagnostic = mergeDiagnostics(item.Diagnostic, diagnosticFromTypedResult(call.ID, call.Name, call.Result))
	}
	if mutation != nil && !r.Minimal && item.Status == StatusSucceeded {
		if target := safeTarget(mutationTargetFromResult(mutation, baseName(call.Name))); target != "" {
			item.Target = target
		}
	}
	return item
}

func (r Renderer) present(call Call) Item {
	kind := itemKind(call.Name)
	status := ItemStatus(call.Status)
	browser, isBrowser := browserTool(call.Name)
	item := Item{
		ID:       PublicID(call.ID),
		Kind:     kind,
		Status:   status,
		Title:    itemTitle(kind, status),
		Severity: itemSeverity(status),
	}
	if _, title, ok := authenticationPresentation(call.Name, status); ok {
		// Authentication results carry account and runtime details: the
		// row is a lifecycle label only.
		item.Title = title
		return item
	}
	if isBrowser {
		item.Title = browserLifecycleTitle(status, browser)
	}
	if status == StatusFailed || status == StatusRejected {
		item.Diagnostic = diagnostic(call.ID, call.Error)
		if baseName(call.Name) == toolInspectPreview && strings.TrimSpace(call.Error) == "" {
			item.Diagnostic.Category = "runtime"
			item.Diagnostic.Message = "Browser inspection did not verify the preview. Review the rendered, console, and assertion evidence."
		}
	}
	if r.Minimal || isBrowser {
		return item
	}
	args := arguments(call.Arguments)
	summary := call.Summary
	base := baseName(call.Name)
	switch base {
	case toolReadFile:
		item.Target = safeTarget(argument(args, call.Arguments, "file_path", "path"))
		item.Title = lifecycleTitle(status, "Reading file", "Read file", "File read failed")
	case toolLoadSkill:
		item.Target = skillTarget(args)
		item.Title = lifecycleTitle(status, "Loading skill", "Loaded skill", "Skill load failed")
	case toolReadSkillResource:
		item.Target = skillTarget(args)
		item.Title = lifecycleTitle(status, "Reading skill resource", "Read skill resource", "Skill resource read failed")
	case toolLS, toolGlob:
		item.Title = lifecycleTitle(status, "Reading project files", "Read project files", "Project inspection failed")
		if count, ok := summaryCount(summary, "path(s)"); ok {
			item.Count, item.Outcome = count, countOutcome(count, "project file", "project files")
		}
	case toolGrep:
		item.Title = lifecycleTitle(status, "Searching project", "Searched project", "Project search failed")
		if count, ok := summaryCount(summary, "result line(s)"); ok {
			item.Count, item.Outcome = count, countOutcome(count, "reference", "references")
		}
	case toolCreateFile, toolReplaceFile, toolEditFile, toolDeleteFile, toolMoveFile, toolImportAttachment, toolDownloadFile:
		item.Target = safeTarget(mutationTarget(args, call.Arguments, base))
		item.Title = lifecycleTitle(status, "Updating files", "Updated files", "File update failed")
		if status == StatusSucceeded {
			item.Outcome = mutationOutcome(summary)
		}
	case toolVerifyRuntime:
		item.Title = lifecycleTitle(status, "Checking development preview", "Checked development preview", "Preview check failed")
	case toolGetPreviewURL:
		item.Title = lifecycleTitle(status, "Checking preview", "Checked preview", "Preview check failed")
	case toolInspectPreview:
		item.Target = safeTarget(argument(args, call.Arguments, "path", "path"))
		item.Title = lifecycleTitle(status, "Inspecting development preview", "Inspected development preview", "Preview inspection failed")
	case toolInteractPreview:
		item.Target = safeTarget(argument(args, call.Arguments, "path", "path"))
		item.Title = lifecycleTitle(status, "Interacting with preview", "Interacted with preview", "Preview interaction failed")
	case toolCheckProjectReadiness:
		item.Title = lifecycleTitle(status, "Checking project readiness", "Checked project readiness", "Readiness check failed")
	case toolPrepareProjectDeployment:
		item.Title = lifecycleTitle(status, "Preparing development preview", "Prepared development preview", "Preview preparation failed")
	case toolGetRuntimeStatus:
		item.Title = lifecycleTitle(status, "Checking development runtime", "Checked development runtime", "Runtime check failed")
	case toolGetRuntimeLogs:
		item.Title = lifecycleTitle(status, "Reviewing runtime logs", "Reviewed runtime logs", "Runtime log review failed")
		if count, ok := summaryCount(summary, "log line(s)"); ok {
			item.Count, item.Outcome = count, countOutcome(count, "log line", "log lines")
		}
	case toolRestartRuntime:
		item.Title = lifecycleTitle(status, "Restarting development runtime", "Restarted development runtime", "Runtime restart failed")
	case toolSetRuntimeEnv:
		item.Title = lifecycleTitle(status, "Updating environment", "Updated environment", "Environment update failed")
		if env, ok := args["env"].(map[string]any); ok {
			item.Count, item.Outcome = len(env), countOutcome(len(env), "environment variable", "environment variables")
		}
	case toolExecCommand:
		item.Title = lifecycleTitle(status, "Running command", "Ran command", "Command failed")
		if component := stringArg(args["component"]); component != "" {
			item.Target = safeTarget(component)
		}
	case toolHydrateWorkspace:
		item.Title = lifecycleTitle(status, "Loading workspace from git", "Loaded workspace from git", "Workspace load failed")
		if ref := stringArg(args["ref"]); ref != "" {
			item.Target = safeTarget(ref)
		}
	case toolCommitFiles, toolCommitProjectFiles:
		item.Title = lifecycleTitle(status, "Committing changes", "Committed changes", "Commit failed")
		paths := filePaths(args["files"])
		if len(paths) == 0 {
			paths = stringList(args["paths"])
		}
		if len(paths) > 0 {
			item.Count, item.Outcome = len(paths), countOutcome(len(paths), "file", "files")
		}
		if ref := summaryField(summary, "commit"); ref != "" {
			item.Target = safeTarget(ref)
		}
	}
	grouping(&item, base)
	return item
}

func mutationOutcome(summary string) string {
	var counts []string
	for _, part := range strings.Split(summary, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "+") || strings.HasPrefix(part, "-") {
			counts = append(counts, part)
		}
	}
	return strings.Join(counts, " ")
}

func mutationTarget(args map[string]any, summary, tool string) string {
	if tool == toolMoveFile {
		source := argument(args, summary, "sourcePath", "source")
		destination := argument(args, summary, "destinationPath", "destination")
		switch {
		case source == "":
			return destination
		case destination == "":
			return source
		}
		return source + " -> " + destination
	}
	return argument(args, summary, "path", "path")
}

// PublicID is the action id of a call: stable, and not the call id itself.
func PublicID(id string) string {
	if strings.TrimSpace(id) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return "feed-" + hex.EncodeToString(sum[:12])
}

func browserLifecycleTitle(status string, p browserPresentation) string {
	switch status {
	case StatusRetrying:
		return "Retrying preview action"
	case StatusRecovered:
		return "Recovered preview action"
	case StatusSkipped:
		return "Skipped preview action"
	case StatusCanceled:
		return "Canceled preview action"
	}
	return lifecycleTitle(status, p.active, p.succeeded, p.failed)
}

func itemKind(name string) string {
	if p, ok := browserTool(name); ok {
		return p.kind
	}
	if kind, _, ok := authenticationPresentation(name, StatusRunning); ok {
		return kind
	}
	switch baseName(name) {
	case toolAskFollowUp:
		return KindClarify
	case toolPlanProjectChanges:
		return KindPlan
	case toolCheckProjectReadiness, toolPrepareProjectDeployment, toolVerifyRuntime, toolGetRuntimeStatus,
		toolGetPreviewURL, toolInspectPreview, toolInteractPreview, toolGetRuntimeLogs,
		toolRestartRuntime, toolSetRuntimeEnv, toolExecCommand:
		return KindRun
	case toolCommitProjectFiles, toolCommitFiles:
		return KindCommit
	case toolCreateFile, toolReplaceFile, toolEditFile, toolDeleteFile, toolMoveFile, toolImportAttachment, toolDownloadFile:
		return KindEdit
	case toolLS, toolReadFile, toolGlob, toolGrep, toolLoadSkill, toolReadSkillResource:
		return KindInspect
	}
	return KindOther
}

func authenticationTool(name string) bool {
	_, _, ok := authenticationPresentation(name, StatusRunning)
	return ok
}

func authenticationPresentation(name, status string) (kind, title string, ok bool) {
	switch baseName(name) {
	case toolGetAuthentication:
		return KindInspect, lifecycleTitle(status, "Checking authentication", "Checked authentication", "Authentication check failed"), true
	case toolConfigureAuthentication:
		return KindRun, lifecycleTitle(status, "Configuring authentication", "Authentication configured", "Authentication configuration failed"), true
	}
	return "", "", false
}

// ItemStatus maps a call's lifecycle onto the feed's statuses.
func ItemStatus(status string) string {
	switch status {
	case "", "requested", "running":
		return StatusRunning
	case "permission_required", "input_required":
		return StatusWaiting
	case "failed", "error", "timed_out", "stale", "outcome_unknown", "unverifiable", "blocked", "not_executed":
		return StatusFailed
	case "canceled", "cancelled":
		// A truthful terminal outcome, but not a failed action.
		return StatusCanceled
	case "rejected":
		return StatusRejected
	case "skipped":
		return StatusSkipped
	case StatusRetrying:
		return StatusRetrying
	case StatusRecovered:
		return StatusRecovered
	}
	return StatusSucceeded
}

func itemSeverity(status string) string {
	switch status {
	case StatusWaiting, StatusRetrying:
		return SeverityAttention
	case StatusFailed, StatusRejected:
		return SeverityError
	}
	return SeverityNormal
}

func itemTitle(kind, status string) string {
	switch kind {
	case KindInspect:
		return lifecycleTitle(status, "Inspecting project", "Inspected project", "Inspection failed")
	case KindEdit:
		return lifecycleTitle(status, "Editing files", "Edited files", "Edit failed")
	case KindRun:
		return lifecycleTitle(status, "Running checks", "Ran checks", "Run failed")
	case KindCommit:
		return lifecycleTitle(status, "Preparing commit", "Committed changes", "Commit failed")
	case KindPlan:
		return lifecycleTitle(status, "Reviewing plan", "Reviewed plan", "Plan rejected")
	case KindClarify:
		return lifecycleTitle(status, "Clarifying requirements", "Clarified requirements", "Clarification failed")
	}
	return lifecycleTitle(status, "Working", "Completed action", "Action failed")
}

func lifecycleTitle(status, active, succeeded, failed string) string {
	switch status {
	case StatusRetrying:
		return "Retrying file update"
	case StatusRecovered:
		return "Recovered file update"
	case StatusRunning, StatusWaiting:
		return active
	case StatusFailed, StatusRejected:
		return failed
	case StatusSkipped:
		return "Skipped duplicate read"
	case StatusCanceled:
		return "Canceled"
	}
	return succeeded
}

func grouping(item *Item, base string) {
	if item.Status != StatusSucceeded {
		return
	}
	switch base {
	case toolReadFile, toolLS, toolGlob:
		item.GroupKey, item.GroupTitle = "inspect:files", "Read project files"
	case toolGrep:
		item.GroupKey, item.GroupTitle = "inspect:search", "Searched project"
	case toolCreateFile, toolReplaceFile, toolEditFile, toolDeleteFile, toolMoveFile, toolImportAttachment, toolDownloadFile:
		item.GroupKey, item.GroupTitle = "edit:files", "Updated files"
	case toolCheckProjectReadiness, toolPrepareProjectDeployment, toolVerifyRuntime, toolGetRuntimeStatus,
		toolGetPreviewURL, toolInspectPreview, toolInteractPreview, toolGetRuntimeLogs, toolRestartRuntime, toolExecCommand:
		item.GroupKey, item.GroupTitle = "run:checks", "Ran checks"
	}
}

func arguments(raw string) map[string]any {
	var args map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &args) != nil {
		return nil
	}
	return args
}

func argument(args map[string]any, summary, rawKey, summaryKey string) string {
	if value := stringArg(args[rawKey]); value != "" {
		return value
	}
	return summaryField(summary, summaryKey)
}

func stringArg(value any) string {
	s, _ := value.(string)
	return strings.TrimSpace(s)
}

func stringList(value any) []string {
	items, _ := value.([]any)
	var out []string
	for _, item := range items {
		if s := stringArg(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func filePaths(value any) []string {
	items, _ := value.([]any)
	var out []string
	for _, item := range items {
		if obj, ok := item.(map[string]any); ok {
			if path := stringArg(obj["path"]); path != "" {
				out = append(out, path)
			}
		}
	}
	return out
}

// skillTarget is a qualified skill id (source:name), or nothing.
func skillTarget(args map[string]any) string {
	id := stringArg(args["id"])
	colon := strings.IndexByte(id, ':')
	if colon <= 0 || colon == len(id)-1 {
		return ""
	}
	return safeTarget(id)
}

func summaryField(summary, field string) string {
	prefix := field + " "
	for _, part := range strings.Split(summary, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(part, prefix))
		}
	}
	return ""
}

func summaryCount(summary, marker string) (int, bool) {
	index := strings.Index(summary, marker)
	if index < 0 {
		return 0, false
	}
	fields := strings.Fields(strings.TrimSpace(summary[:index]))
	if len(fields) == 0 {
		return 0, false
	}
	count, err := strconv.Atoi(strings.Trim(fields[len(fields)-1], ";"))
	return count, err == nil && count >= 0
}

func countOutcome(count int, singular, plural string) string {
	if count == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", count, plural)
}

// safeTarget is value if it is printable, cut to 240 runes; else nothing.
func safeTarget(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !utf8.ValidString(value) {
		return ""
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return ""
		}
	}
	const maxRunes = 240
	if runes := []rune(value); len(runes) > maxRunes {
		value = string(runes[:maxRunes-3]) + "..."
	}
	return value
}

// boundedField is value cut to maxBytes on a rune boundary.
func boundedField(value string, maxBytes int) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) <= maxBytes {
		return value
	}
	raw := []byte(value)[:maxBytes]
	for len(raw) > 0 && !utf8.Valid(raw) {
		raw = raw[:len(raw)-1]
	}
	return strings.TrimSpace(string(raw))
}
