// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package mcpserver

// Development-loop tools: dev_sync / dev_logs / dev_restart drive the
// template-declared data-plane verbs (sync, log, restart) on a development-mode
// instance, so an MCP agent can edit source locally and hot-reload it in the
// sandbox without building an image; dev_exec runs one command against the
// synced workspace through the typed exec capability. The calls go out to the
// hub front door as kcp custom subresources (deps.Verbs), with the caller's
// own bearer — the one way a verb is reached, so kcp's RBAC, the provider's
// gate, template-contract resolution and runtime proxying are all the real
// thing; these tools only add addressing (cluster ID from the request
// identity, component as ?component=) and workspacePath file routing on top.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
	infravw "github.com/railgrid/railgrid/pkg/addons/infrastructure/virtual-workspaces/infrastructure"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	// devLogDefaultBytes / devLogMaxBytes bound dev_logs responses so a noisy
	// dev server cannot blow the caller's model context.
	devLogDefaultBytes = 64 << 10
	devLogMaxBytes     = 256 << 10

	// devSyncMaxBytes bounds one dev_sync call in DECODED bytes (all files,
	// pre-routing); devSyncMaxFileBytes bounds one base64 file and
	// devSyncMaxFiles the file count. They match the dev agent's /sync limits.
	devSyncMaxBytes     = 48 << 20
	devSyncMaxFileBytes = 25 << 20
	devSyncMaxFiles     = 500

	devSyncEncodingUTF8   = "utf-8"
	devSyncEncodingBase64 = "base64"

	// devVerbResponseMaxBytes bounds what one verb may answer with. A log
	// buffer is the largest (the agent caps it well below this); everything
	// else is a small JSON object.
	devVerbResponseMaxBytes = 16 << 20
)

type devSyncFile struct {
	Path     string `json:"path" jsonschema:"Workspace-relative file path (e.g. web/src/App.jsx)"`
	Content  string `json:"content" jsonschema:"Full file content: UTF-8 text, or standard padded base64 when encoding is base64"`
	Encoding string `json:"encoding,omitempty" jsonschema:"utf-8 (default) for text, or base64 (RFC 4648 standard alphabet with padding) for binary files such as images, fonts, or 3D models"`
}

type devSyncInput struct {
	Instance string        `json:"instance" jsonschema:"KRM Instance metadata.name (for example, my-app-dev), not the preview URL or hostname; must be a development-mode Instance in this workspace"`
	Files    []devSyncFile `json:"files" jsonschema:"Files to sync, paths relative to the workspace root; each is routed to the component whose workspacePath prefixes it"`
	Restart  string        `json:"restart,omitempty" jsonschema:"auto (default) restarts the dev process when needed per the template's reload rules; none only writes files"`
}

// devSyncComponentResult and devRestartOutput carry the dev agent's answer as
// decoded JSON (see devAgentResponse), NOT json.RawMessage: the SDK's schema
// reflector renders a RawMessage ([]byte) as {"type":["null","array"]}, so the
// agent's object answer failed output validation and every successful call
// came back as a tool error.
type devSyncComponentResult struct {
	Files    int `json:"files"`
	Response any `json:"response,omitempty"`
}

type devSyncOutput struct {
	Instance   string                            `json:"instance"`
	Components map[string]devSyncComponentResult `json:"components"`
}

type devLogsInput struct {
	Instance  string `json:"instance" jsonschema:"KRM Instance metadata.name (for example, my-app-dev), not the preview URL or hostname; must be a development-mode Instance in this workspace"`
	Component string `json:"component" jsonschema:"Development component to read logs from (see the template's development.components)"`
	MaxBytes  int    `json:"maxBytes,omitempty" jsonschema:"Response byte cap; default 65536, max 262144"`
}

type devLogsOutput struct {
	Instance  string `json:"instance"`
	Component string `json:"component"`
	Log       string `json:"log"`
	Truncated bool   `json:"truncated"`
}

type devRestartInput struct {
	Instance  string `json:"instance" jsonschema:"KRM Instance metadata.name (for example, my-app-dev), not the preview URL or hostname; must be a development-mode Instance in this workspace"`
	Component string `json:"component" jsonschema:"Development component whose dev process to restart"`
}

type devRestartOutput struct {
	Instance  string `json:"instance"`
	Component string `json:"component"`
	Response  any    `json:"response,omitempty"`
}

type devExecInput struct {
	Instance       string   `json:"instance" jsonschema:"KRM Instance metadata.name (for example, my-app-dev), not the preview URL or hostname; must be a development-mode Instance in this workspace"`
	Component      string   `json:"component,omitempty" jsonschema:"Development component to run in; may be omitted when the template has exactly one"`
	Argv           []string `json:"argv" jsonschema:"Command and arguments, executed directly with no shell (use [\"sh\",\"-c\",\"...\"] for pipes, redirects, globbing, or $VAR expansion)"`
	Workdir        string   `json:"workdir,omitempty" jsonschema:"Working directory relative to the component directory; default is the component root"`
	TimeoutSeconds int32    `json:"timeoutSeconds,omitempty" jsonschema:"Command timeout in seconds; default and maximum are set by the template (at most 120)"`
	IdempotencyKey string   `json:"idempotencyKey,omitempty" jsonschema:"Optional key; repeating a call with the same key and arguments returns (or keeps waiting on) the same run instead of starting a new one"`
}

// devExecOutput mirrors the data-plane exec result for action "run".
type devExecOutput struct {
	Instance       string `json:"instance"`
	Component      string `json:"component"`
	SessionID      string `json:"sessionID,omitempty"`
	RequestID      string `json:"requestID,omitempty"`
	State          string `json:"state"`
	ExitCode       *int32 `json:"exitCode,omitempty"`
	Stdout         string `json:"stdout,omitempty"`
	Stderr         string `json:"stderr,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
	SourceRevision uint64 `json:"sourceRevision,omitempty"`
	SourceDigest   string `json:"sourceDigest,omitempty"`
	Hint           string `json:"hint,omitempty"`
}

// devExecRequest is the data-plane exec body. The source revision is omitted
// so the provider runs against the revision the component has applied.
type devExecRequest struct {
	Action         string   `json:"action"`
	Argv           []string `json:"argv"`
	Workdir        string   `json:"workdir,omitempty"`
	TimeoutSeconds int32    `json:"timeoutSeconds,omitempty"`
}

// devSandboxRequest is the control-plane sync payload the per-component dev
// agent accepts (mirrors app-studio's projectSandboxSyncRequest).
type devSandboxRequest struct {
	Files   []devSyncFile `json:"files"`
	Restart string        `json:"restart,omitempty"`
}

// devTarget is a resolved development instance: the instance CR plus its
// template's plural (data-plane addressing) and development contract.
type devTarget struct {
	resource string
	instance *kro.Instance
	// components is the template's development contract per component name:
	// workspacePath (sync routing) plus toolchain and start command (what the
	// sandbox will actually execute).
	components map[string]kro.TemplateDevelopmentComponent
}

// registerDevTools wires the dev-loop tools. Registered unconditionally so
// they are discoverable; each call fails with a clear reason when the data
// plane is unavailable on this provider (REST-only dev, no runtime cluster).
func registerDevTools(srv *mcp.Server, deps Deps, ident identity) {
	yes := true
	no := false

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "dev_sync",
		Title: "Sync source files into a development instance",
		Description: "Push workspace files into a development-mode instance's sandbox with hot reload — no image build. Files are routed to components by the template's development.components workspacePath prefixes (see describe_template); files outside every component directory are rejected. " +
			"Send text as UTF-8 (the default); send binary files (images, fonts, models) with encoding \"base64\" — they are only sent to components whose dev agent reports base64 support. At most 500 files and 48 MiB (decoded) per call, 25 MiB per binary file. " +
			"Requires an instance provisioned with values.railgridMode=\"development\".",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: &no, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in devSyncInput) (*mcp.CallToolResult, devSyncOutput, error) {
		target, err := resolveDevTarget(ctx, deps, ident, in.Instance)
		if err != nil {
			return nil, devSyncOutput{}, err
		}
		if len(in.Files) == 0 {
			return nil, devSyncOutput{}, fmt.Errorf("no files to sync — pass the changed files with workspace-relative paths")
		}
		files, err := normalizeDevSyncFiles(in.Files)
		if err != nil {
			return nil, devSyncOutput{}, err
		}
		restart := strings.TrimSpace(in.Restart)
		if restart == "" {
			restart = "auto"
		}
		if restart != "auto" && restart != "none" {
			return nil, devSyncOutput{}, fmt.Errorf("restart must be \"auto\" or \"none\", got %q", in.Restart)
		}

		routed := routeDevSyncFiles(files, target.components)
		if countRoutedDevFiles(routed) == 0 {
			return nil, devSyncOutput{}, fmt.Errorf(
				"none of the %d files are under a development component directory (%s); source must live under those directories to reach the sandbox",
				len(in.Files), devComponentSummary(target.components))
		}
		// Files in the right directory but written for the wrong runtime sync
		// "successfully" and then never start: the sandbox image has no
		// toolchain for them. Fail here rather than leaving a dead component.
		// dev_sync is incremental, so a component that already runs applied
		// source keeps its manifest and may receive a partial sync.
		established := func(component string) bool {
			agent, _, ok := readDevAgentStatus(ctx, deps.Verbs, ident, target.resource, in.Instance, component)
			return ok && (agent.SourceRevision > 0 || agent.Running)
		}
		if err := validateDevSyncToolchains(routed, target.components, established); err != nil {
			return nil, devSyncOutput{}, err
		}
		// Checked for every component before any is synced, so an old agent
		// never receives (and never writes) base64 text as file content.
		if err := requireDevSyncEncodings(ctx, deps.Verbs, ident, target, in.Instance, routed); err != nil {
			return nil, devSyncOutput{}, err
		}

		components, err := pushDevSync(ctx, deps.Verbs, ident, target, in.Instance, routed, restart)
		if err != nil {
			return nil, devSyncOutput{}, err
		}
		return nil, devSyncOutput{Instance: in.Instance, Components: components}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "dev_exec",
		Title: "Run a command in a development component's sandbox",
		Description: "Run one command (tests, a build, a migration, a quick check) inside a development-mode instance's sandbox, against the source last applied by dev_sync, and return its state, exit code, stdout and stderr (output is bounded). " +
			"argv is executed directly with NO shell: pass [\"npm\",\"test\"], or [\"sh\",\"-c\",\"...\"] when you need pipes, redirects, globbing or $VAR expansion. " +
			"The command runs in a separate executor container that shares the component's workspace and network: it gets PORT (the dev server's port, so it can reach the running app at localhost:$PORT) and RAILGRID_COMPONENT, but NOT the app's own environment variables or secrets. " +
			"workdir is relative to the component directory. The call waits up to ~90s; if state is still \"running\", call dev_exec again with the same argv and idempotencyKey (the returned requestID) to keep waiting instead of starting a second run. " +
			"If it reports that no source revision is applied, dev_sync the component first.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: false, DestructiveHint: &yes, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in devExecInput) (*mcp.CallToolResult, devExecOutput, error) {
		target, err := resolveDevTarget(ctx, deps, ident, in.Instance)
		if err != nil {
			return nil, devExecOutput{}, err
		}
		component, err := requireDevComponent(target, in.Component)
		if err != nil {
			return nil, devExecOutput{}, err
		}
		out, err := runDevExec(ctx, deps.Verbs, ident, target.resource, in.Instance, component, in)
		if err != nil {
			return nil, devExecOutput{}, err
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "dev_logs",
		Title:       "Read a development component's dev-server logs",
		Description: "Return the dev-server log buffer for one component of a development-mode instance. Use it to diagnose why the sandbox app is failing after a dev_sync.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in devLogsInput) (*mcp.CallToolResult, devLogsOutput, error) {
		target, err := resolveDevTarget(ctx, deps, ident, in.Instance)
		if err != nil {
			return nil, devLogsOutput{}, err
		}
		component, err := requireDevComponent(target, in.Component)
		if err != nil {
			return nil, devLogsOutput{}, err
		}
		maxBytes := in.MaxBytes
		if maxBytes <= 0 {
			maxBytes = devLogDefaultBytes
		}
		if maxBytes > devLogMaxBytes {
			maxBytes = devLogMaxBytes
		}
		body, status, err := callVerb(ctx, deps.Verbs, ident, http.MethodGet, target.resource, in.Instance, component, "log", nil, nil)
		if err != nil {
			return nil, devLogsOutput{}, err
		}
		if status < 200 || status >= 300 {
			return nil, devLogsOutput{}, fmt.Errorf("log returned %d: %s", status, strings.TrimSpace(string(body)))
		}
		out := devLogsOutput{Instance: in.Instance, Component: component}
		// Keep the TAIL when over the cap — the newest lines hold the failure.
		if len(body) > maxBytes {
			out.Log = string(body[len(body)-maxBytes:])
			out.Truncated = true
		} else {
			out.Log = string(body)
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "dev_restart",
		Title:       "Restart a development component's dev process",
		Description: "Restart the dev-server process of one component of a development-mode instance without syncing files. Rarely needed — dev_sync with restart \"auto\" already restarts per the template's reload rules.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: &no, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in devRestartInput) (*mcp.CallToolResult, devRestartOutput, error) {
		target, err := resolveDevTarget(ctx, deps, ident, in.Instance)
		if err != nil {
			return nil, devRestartOutput{}, err
		}
		component, err := requireDevComponent(target, in.Component)
		if err != nil {
			return nil, devRestartOutput{}, err
		}
		body, status, err := callVerb(ctx, deps.Verbs, ident, http.MethodPost, target.resource, in.Instance, component, "restart", []byte(`{}`), nil)
		if err != nil {
			return nil, devRestartOutput{}, err
		}
		if status < 200 || status >= 300 {
			return nil, devRestartOutput{}, fmt.Errorf("restart returned %d: %s", status, strings.TrimSpace(string(body)))
		}
		return nil, devRestartOutput{Instance: in.Instance, Component: component, Response: devAgentResponse(body)}, nil
	})
}

// resolveDevTarget authorizes the caller (tenant client), fetches the
// instance, and returns its template's development contract. Fails with
// actionable messages for every non-dev case: data plane off, no such
// instance, template without a development block, instance not provisioned
// in development mode.
func resolveDevTarget(ctx context.Context, deps Deps, ident identity, instanceName string) (devTarget, error) {
	if deps.Verbs == nil {
		return devTarget{}, fmt.Errorf("the development data plane is not available on this provider deployment")
	}
	if strings.TrimSpace(instanceName) == "" {
		return devTarget{}, fmt.Errorf("instance is required")
	}
	dyn, err := tenantClient(deps, ident)
	if err != nil {
		return devTarget{}, err
	}
	inst, err := getInstance(ctx, dyn, instanceName)
	if err != nil {
		if err == kro.ErrInstanceNotFound {
			return devTarget{}, fmt.Errorf("instance %q not found — provision it first (values.railgridMode=\"development\")", instanceName)
		}
		return devTarget{}, fmt.Errorf("get instance: %w", err)
	}
	// Resolve the one referenced Template by name. A dev-loop identity is
	// scoped to the named instance and may have get permission for that
	// template without the catalog-wide list permission. Listing the whole
	// catalog here needlessly broadens the required capability and makes a
	// restart fail for an otherwise authorized instance.
	if strings.TrimSpace(inst.Template) == "" {
		return devTarget{}, fmt.Errorf("instance %q has no template reference", instanceName)
	}
	tmpl, err := getTemplate(ctx, dyn, inst.Template)
	if err != nil {
		if err == kro.ErrTemplateNotFound {
			return devTarget{}, fmt.Errorf("instance %q references template %q which is no longer in the catalog", instanceName, inst.Template)
		}
		return devTarget{}, fmt.Errorf("get template %q: %w", inst.Template, err)
	}
	if tmpl == nil {
		return devTarget{}, fmt.Errorf("instance %q references template %q which is no longer in the catalog", instanceName, inst.Template)
	}
	if tmpl.Development == nil || len(tmpl.Development.Components) == 0 {
		return devTarget{}, fmt.Errorf("template %q has no development mode — the dev tools only work on development-capable templates (see describe_template)", tmpl.Name)
	}
	if mode, _ := inst.Values["railgridMode"].(string); mode != "development" {
		return devTarget{}, fmt.Errorf("instance %q is not in development mode (railgridMode=%q) — provision a dev instance with values.railgridMode=\"development\"", instanceName, mode)
	}
	components := make(map[string]kro.TemplateDevelopmentComponent, len(tmpl.Development.Components))
	maps.Copy(components, tmpl.Development.Components)
	return devTarget{resource: infrav1alpha1.InstancesResource, instance: inst, components: components}, nil
}

// requireDevComponent validates a caller-supplied component name against the
// template's development contract, listing the valid names on mismatch.
func requireDevComponent(target devTarget, component string) (string, error) {
	component = strings.TrimSpace(component)
	if component == "" {
		names := sortedDevComponents(target.components)
		if len(names) == 1 {
			return names[0], nil
		}
		return "", fmt.Errorf("component is required; this template's development components are: %s", strings.Join(names, ", "))
	}
	if _, ok := target.components[component]; !ok {
		return "", fmt.Errorf("unknown component %q; this template's development components are: %s", component, strings.Join(sortedDevComponents(target.components), ", "))
	}
	return component, nil
}

// pushDevSync sends each component only the files routed to it. Components
// that received no files are not called at all: a file-less sync would still
// run the agent's reload/restart policy and stamp nothing useful.
func pushDevSync(ctx context.Context, verbs VerbCaller, ident identity, target devTarget, instance string, routed map[string][]devSyncFile, restart string) (map[string]devSyncComponentResult, error) {
	out := map[string]devSyncComponentResult{}
	for _, component := range sortedDevComponents(target.components) {
		files := routed[component]
		if len(files) == 0 {
			continue
		}
		payload, err := json.Marshal(devSandboxRequest{Files: files, Restart: restart})
		if err != nil {
			return nil, fmt.Errorf("encode %s sync payload: %w", component, err)
		}
		body, status, err := callSync(ctx, verbs, ident, target.resource, instance, component, payload)
		if err != nil {
			return nil, fmt.Errorf("component %s: %w", component, err)
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("component %s sync returned %d: %s", component, status, strings.TrimSpace(string(body)))
		}
		out[component] = devSyncComponentResult{Files: len(files), Response: devAgentResponse(body)}
	}
	return out, nil
}

// An Instance can be Ready a moment before the app container's supervisor
// listens. The dev agent then refuses a sync with a 503 "runtime status: …"
// and expects the same request again, so dev_sync waits that moment out.
const devSyncAttempts = 6

// devSyncRetryDelay is a variable for the tests.
var devSyncRetryDelay = 2 * time.Second

// callSync sends one component's files, again while its supervisor is still
// starting. Any other answer is the caller's at once.
func callSync(ctx context.Context, verbs VerbCaller, ident identity, resource, instance, component string, payload []byte) ([]byte, int, error) {
	for attempt := 1; ; attempt++ {
		body, status, err := callVerb(ctx, verbs, ident, http.MethodPost, resource, instance, component, "sync", payload, nil)
		starting := err == nil && status == http.StatusServiceUnavailable && strings.HasPrefix(string(body), "runtime status:")
		if !starting || attempt == devSyncAttempts {
			return body, status, err
		}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-time.After(devSyncRetryDelay):
		}
	}
}

// devAgentResponse decodes a dev agent's answer for structured tool output:
// JSON as its value, anything else as trimmed text, an empty body as nil.
func devAgentResponse(body []byte) any {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return trimmed
	}
	return v
}

// normalizeDevSyncFiles validates each file's encoding, strictly decodes
// base64 content to measure it, and enforces the decoded-size and file-count
// limits. Returned files carry the canonical encoding: "" for UTF-8 text (so
// an agent of any age accepts it) and "base64" for binary content.
func normalizeDevSyncFiles(files []devSyncFile) ([]devSyncFile, error) {
	if len(files) > devSyncMaxFiles {
		return nil, fmt.Errorf("%d files is above the %d-file limit — sync fewer files per call", len(files), devSyncMaxFiles)
	}
	out := make([]devSyncFile, 0, len(files))
	total := 0
	for _, f := range files {
		size := len(f.Content)
		switch f.Encoding {
		case "", devSyncEncodingUTF8:
			f.Encoding = ""
		case devSyncEncodingBase64:
			// Wrapped base64 is normalized to one line here so an agent of
			// any age receives canonical content.
			f.Content = strings.Map(func(r rune) rune {
				switch r {
				case '\r', '\n', '\t', ' ':
					return -1
				}
				return r
			}, f.Content)
			decoded, err := base64.StdEncoding.Strict().DecodeString(f.Content)
			if err != nil {
				return nil, fmt.Errorf("file %q: invalid base64 content (want RFC 4648 standard alphabet with padding): %v", f.Path, err)
			}
			if len(decoded) > devSyncMaxFileBytes {
				return nil, fmt.Errorf("file %q is %d bytes, above the %d-byte per-file limit for binary files", f.Path, len(decoded), devSyncMaxFileBytes)
			}
			size = len(decoded)
			f.Encoding = devSyncEncodingBase64
		default:
			return nil, fmt.Errorf("file %q: unsupported encoding %q — use %q for text or %q for binary files", f.Path, f.Encoding, devSyncEncodingUTF8, devSyncEncodingBase64)
		}
		total += size
		if total > devSyncMaxBytes {
			return nil, fmt.Errorf("sync payload exceeds the %d-byte limit (decoded) — sync fewer files per call", devSyncMaxBytes)
		}
		out = append(out, f)
	}
	return out, nil
}

// devAgentStatus is the part of a dev agent's GET /status (the "process"
// data-plane verb) that dev_sync relies on.
type devAgentStatus struct {
	SyncEncodings  []string `json:"syncEncodings"`
	Running        bool     `json:"running"`
	SourceRevision uint64   `json:"sourceRevision"`
}

// requireDevSyncEncodings verifies, before anything is sent, that every
// component receiving base64 files advertises base64 in its dev agent's
// syncEncodings. An agent that predates the encoding field would write the
// base64 text itself as the file content, so a component that does not
// advertise support — or whose status cannot be read — fails the whole call,
// naming the files that cannot be sent.
func requireDevSyncEncodings(ctx context.Context, verbs VerbCaller, ident identity, target devTarget, instance string, routed map[string][]devSyncFile) error {
	var problems []string
	for _, component := range sortedDevComponents(target.components) {
		var binaries []string
		for _, f := range routed[component] {
			if f.Encoding == devSyncEncodingBase64 {
				binaries = append(binaries, devWorkspacePath(target.components[component], f.Path))
			}
		}
		if len(binaries) == 0 {
			continue
		}
		reason, ok := devComponentSupportsBase64(ctx, verbs, ident, target.resource, instance, component)
		if ok {
			continue
		}
		problems = append(problems, fmt.Sprintf("component %q cannot receive binary files (%s): %s", component, reason, strings.Join(binaries, ", ")))
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("nothing was synced — %s. Base64 files are only sent to a development agent that advertises base64 sync support (an older agent would write the base64 text as the file content); recreate the development instance to pick up a current agent, or retry without those files", strings.Join(problems, "; "))
}

// devComponentSupportsBase64 reads the component's dev-agent status and
// reports whether it decodes base64 sync entries; reason explains a false.
func devComponentSupportsBase64(ctx context.Context, verbs VerbCaller, ident identity, resource, instance, component string) (string, bool) {
	agent, reason, ok := readDevAgentStatus(ctx, verbs, ident, resource, instance, component)
	if !ok {
		return reason, false
	}
	if !slices.Contains(agent.SyncEncodings, devSyncEncodingBase64) {
		return "its dev agent does not advertise base64 sync support", false
	}
	return "", true
}

// readDevAgentStatus reads the component's dev-agent status through the
// "process" data-plane verb; reason explains a false.
func readDevAgentStatus(ctx context.Context, verbs VerbCaller, ident identity, resource, instance, component string) (devAgentStatus, string, bool) {
	body, status, err := callVerb(ctx, verbs, ident, http.MethodGet, resource, instance, component, "process", nil, nil)
	if err != nil {
		return devAgentStatus{}, "status unavailable: " + err.Error(), false
	}
	if status < 200 || status >= 300 {
		detail := strings.TrimSpace(string(body))
		if len(detail) > 200 {
			detail = detail[:200] + "..."
		}
		return devAgentStatus{}, fmt.Sprintf("status returned %d: %s", status, detail), false
	}
	var agent devAgentStatus
	if err := json.Unmarshal(body, &agent); err != nil {
		return devAgentStatus{}, "status is not JSON: " + err.Error(), false
	}
	return agent, "", true
}

// devWorkspacePath maps a component-relative path back to the workspace path
// the caller supplied, for error messages.
func devWorkspacePath(component kro.TemplateDevelopmentComponent, rel string) string {
	wp := path.Clean(strings.TrimSpace(component.WorkspacePath))
	if wp == "." {
		return rel
	}
	return wp + "/" + rel
}

// runDevExec drives the component exec capability with action "run" (start
// and wait) and no source revision, so the provider runs against the revision
// the component has applied and reports it back.
func runDevExec(ctx context.Context, verbs VerbCaller, ident identity, resource, instance, component string, in devExecInput) (devExecOutput, error) {
	if len(in.Argv) == 0 || strings.TrimSpace(in.Argv[0]) == "" {
		return devExecOutput{}, fmt.Errorf("argv is required — pass the command and its arguments, e.g. [\"npm\",\"test\"] or [\"sh\",\"-c\",\"npm test | tail -50\"]")
	}
	if in.TimeoutSeconds < 0 {
		return devExecOutput{}, fmt.Errorf("timeoutSeconds must not be negative")
	}
	payload, err := json.Marshal(devExecRequest{Action: "run", Argv: in.Argv, Workdir: strings.TrimSpace(in.Workdir), TimeoutSeconds: in.TimeoutSeconds})
	if err != nil {
		return devExecOutput{}, fmt.Errorf("encode exec request: %w", err)
	}
	var headers http.Header
	if key := strings.TrimSpace(in.IdempotencyKey); key != "" {
		headers = http.Header{"Idempotency-Key": []string{key}}
	}
	body, status, err := callVerb(ctx, verbs, ident, http.MethodPost, resource, instance, component, "exec", payload, headers)
	if err != nil {
		return devExecOutput{}, err
	}
	if status < 200 || status >= 300 {
		return devExecOutput{}, fmt.Errorf("exec returned %d: %s", status, strings.TrimSpace(string(body)))
	}
	out := devExecOutput{}
	if err := json.Unmarshal(body, &out); err != nil {
		return devExecOutput{}, fmt.Errorf("decode exec result: %w", err)
	}
	out.Instance, out.Component = instance, component
	switch out.State {
	case "succeeded", "failed", "canceled", "timed_out":
	default:
		out.Hint = fmt.Sprintf("the command is still %s; call dev_exec again with the same argv, workdir, timeoutSeconds and idempotencyKey %q to keep waiting for this run", out.State, out.RequestID)
	}
	return out, nil
}

// callVerb invokes one data-plane verb on an instance the one way a verb
// is reached: as a kcp custom subresource on the hub front door
// (/clusters/{id}/apis/infrastructure.railgrid.ai/v1alpha1/{resource}/{name}/{verb}?component=…),
// as the caller, with the bearer the hub's MCP aggregate forwarded. kcp
// authorizes it with the caller's RBAC and forwards it to the serving provider
// with the caller stamped, so authorization, contract method allowlisting and
// runtime proxying are the verb's own rather than a replay of them. extra
// carries verb-specific headers (e.g. Idempotency-Key); it can never carry
// the credential, which the verb caller sets from the identity alone.
//
// The response body is read whole and bounded: every dev verb answers with a
// small JSON object or a log buffer the caller trims further.
func callVerb(ctx context.Context, verbs VerbCaller, ident identity, method, resource, name, component, verb string, payload []byte, extra http.Header) ([]byte, int, error) {
	if verbs == nil {
		return nil, 0, fmt.Errorf("the development data plane is not available on this add-on")
	}
	if strings.TrimSpace(ident.clusterID) == "" {
		return nil, 0, fmt.Errorf("no workspace on this request: the MCP endpoint is reached in one")
	}
	if ident.caller == nil {
		return nil, 0, fmt.Errorf("no caller on this request: the MCP endpoint is reached through kcp, which names them")
	}
	// status and scale are kcp's own subresources, never a verb; a component
	// is one path segment, never a path.
	if verb == "status" || verb == "scale" {
		return nil, 0, fmt.Errorf("%q is not a verb of the add-on", verb)
	}
	if component != "" && (component == "." || component == ".." || url.PathEscape(component) != component) {
		return nil, 0, fmt.Errorf("component %q is not a single path segment", component)
	}
	p, err := virtualworkspace.Path(virtualworkspace.Request{
		Cluster:  ident.clusterID,
		Group:    infrav1alpha1.GroupName,
		Version:  infrav1alpha1.Version,
		Resource: resource,
		Name:     name,
		Verb:     verb,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("address %s on %s/%s (component %q): %w", verb, resource, name, component, err)
	}
	if component != "" {
		p += "?" + url.Values{infravw.ComponentQuery: {component}}.Encode()
	}

	headers := make(http.Header, len(extra)+1)
	for key, values := range extra {
		if strings.EqualFold(key, "Authorization") {
			continue
		}
		headers[http.CanonicalHeaderKey(key)] = append([]string(nil), values...)
	}
	var body io.Reader
	if payload != nil {
		body = strings.NewReader(string(payload))
		headers.Set("Content-Type", "application/json")
	}
	resp, err := verbs.DoVerb(ctx, ident.caller, method, p, body, headers)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, devVerbResponseMaxBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("read %s response: %w", verb, err)
	}
	if len(data) > devVerbResponseMaxBytes {
		return nil, 0, fmt.Errorf("%s response exceeds %d bytes", verb, devVerbResponseMaxBytes)
	}
	return data, resp.StatusCode, nil
}

// routeDevSyncFiles groups files by development component: a component whose
// workspacePath is "." receives every file as-is; otherwise files under
// "<workspacePath>/" are routed with the prefix stripped (the sandbox works
// tree is the component directory). Files outside every component route
// nowhere. Mirrors app-studio's routing so both edit paths behave identically.
func routeDevSyncFiles(files []devSyncFile, components map[string]kro.TemplateDevelopmentComponent) map[string][]devSyncFile {
	out := make(map[string][]devSyncFile, len(components))
	for component, comp := range components {
		wp := path.Clean(strings.TrimSpace(comp.WorkspacePath))
		if wp == "." {
			out[component] = files
			continue
		}
		prefix := wp + "/"
		for _, f := range files {
			if rest, ok := strings.CutPrefix(f.Path, prefix); ok {
				out[component] = append(out[component], devSyncFile{Path: rest, Content: f.Content, Encoding: f.Encoding})
			}
		}
	}
	return out
}

// devToolchainManifests names the file each known toolchain needs at a
// component's root before its start command can run. Keyed by the toolchain
// from the template's ${railgrid.devImage.<toolchain>} token. A toolchain absent
// here is never validated: the template, not this server, is the authority on
// what its sandbox can run, so an unknown toolchain must not block a sync.
var devToolchainManifests = map[string]struct {
	Files []string
	Hint  string
}{
	"node":   {Files: []string{"package.json"}, Hint: "add a package.json whose \"dev\" or \"start\" script launches the server on $PORT"},
	"python": {Files: []string{"requirements.txt", "pyproject.toml", "Pipfile", "setup.py"}, Hint: "add a requirements.txt or pyproject.toml"},
	"go":     {Files: []string{"go.mod"}, Hint: "add a go.mod at the component root"},
	"addon":  {Files: []string{"go.mod"}, Hint: "add the add-on's go.mod at the component root (the add-on scaffold has one)"},
	"ruby":   {Files: []string{"Gemfile"}, Hint: "add a Gemfile at the component root"},
}

// validateDevSyncToolchains rejects a sync whose files cannot run in the
// component's sandbox. It fires only when a component received files, its
// toolchain is known, that toolchain's manifest is missing from the
// component root, and the component is not already established (it has
// applied source or a running dev process, per established) — so partial
// syncs into a working sandbox and unknown toolchains pass untouched.
// established is consulted only for components that would otherwise fail.
func validateDevSyncToolchains(routed map[string][]devSyncFile, components map[string]kro.TemplateDevelopmentComponent, established func(component string) bool) error {
	for _, name := range sortedDevComponents(components) {
		files := routed[name]
		if len(files) == 0 {
			continue
		}
		comp := components[name]
		manifest, known := devToolchainManifests[comp.Toolchain]
		if !known || devFilesContainManifest(files, manifest.Files) {
			continue
		}
		if established != nil && established(name) {
			continue
		}
		where := path.Clean(strings.TrimSpace(comp.WorkspacePath))
		if where == "." {
			where = "the workspace root"
		} else {
			where += "/"
		}
		return fmt.Errorf(
			"component %q runs a %s development sandbox but %s has no %s — %s. The sandbox has no other toolchain installed and starts this component with: %s",
			name, comp.Toolchain, where, strings.Join(manifest.Files, " / "), manifest.Hint,
			summarizeDevStartCommand(comp.StartCommand))
	}
	return nil
}

// devFilesContainManifest reports whether an accepted manifest sits at the
// component root. Paths here are component-relative (the router strips the
// workspacePath prefix), so a root manifest contains no separator — a nested
// one does not make the component runnable.
func devFilesContainManifest(files []devSyncFile, accepted []string) bool {
	for _, f := range files {
		p := path.Clean(strings.TrimSpace(f.Path))
		if strings.Contains(p, "/") {
			continue
		}
		if slices.Contains(accepted, p) {
			return true
		}
	}
	return false
}

// devStartCommandSummaryMaxChars bounds a start command in an error message:
// templates may inline a long config shim, and the leading command is the
// part that tells an agent what its source must provide.
const devStartCommandSummaryMaxChars = 160

func summarizeDevStartCommand(cmd string) string {
	cmd = strings.Join(strings.Fields(cmd), " ")
	if cmd == "" {
		return "(the template declares no start command)"
	}
	if len(cmd) > devStartCommandSummaryMaxChars {
		return cmd[:devStartCommandSummaryMaxChars] + "..."
	}
	return cmd
}

func countRoutedDevFiles(routed map[string][]devSyncFile) int {
	total := 0
	for _, files := range routed {
		total += len(files)
	}
	return total
}

func sortedDevComponents(components map[string]kro.TemplateDevelopmentComponent) []string {
	names := make([]string, 0, len(components))
	for name := range components {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// devComponentSummary renders the component → workspacePath map for error
// messages, sorted by component name (e.g. "backend → api/, frontend → web/").
func devComponentSummary(components map[string]kro.TemplateDevelopmentComponent) string {
	parts := make([]string, 0, len(components))
	for _, name := range sortedDevComponents(components) {
		wp := path.Clean(strings.TrimSpace(components[name].WorkspacePath))
		if wp == "." {
			parts = append(parts, name+" → the workspace root")
			continue
		}
		parts = append(parts, name+" → "+wp+"/")
	}
	return strings.Join(parts, ", ")
}
