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

package assistant

// The development runtime's tools, ported from v1 (assistant_exec_command.go,
// assistant_runtime_tools.go): a command in a development component, the
// components' recent logs, and a restart. They reach the sandbox through
// the infrastructure add-on's verbs on the project's development Instance,
// as the add-on (development.Server).
//
// A command is a write: the ledger runs it at most once. Its run is keyed
// by the turn and the call (Idempotency-Key), so the sandbox answers a
// repeated request with the same run; that is how a command whose turn died
// before it settled is reconciled (execReconcile): instead of telling the
// model it may have run, its outcome is asked for again, under the same key,
// and the sandbox answers with the run it has, never a second one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/assistant/actionfeed"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// The runtime tools' names, v1's.
const (
	toolExecCommand = "exec_command"
	toolRuntimeLogs = "get_runtime_logs"
	toolRestart     = "restart_runtime"
)

const (
	// execMaxTimeoutSeconds is the infrastructure add-on's ceiling: a cold
	// build of a compiled toolchain's dependencies takes minutes. A
	// Template's own exec limit, which may be lower, still applies.
	execMaxTimeoutSeconds = 600
	// execWait bounds how long one call keeps asking for a run that is
	// still going: longer than the longest run.
	execWait = execMaxTimeoutSeconds*time.Second + time.Minute
	// execPoll is how long it waits between asks.
	execPoll = time.Second
	// execMaxOutput bounds the run's answer read.
	execMaxOutput = 256 << 10

	logsDefaultTail = 200
	logsMaxTail     = 500
	logsMaxBytes    = 1 << 20
)

// runtimeTools are one turn's runtime tools.
type runtimeTools struct {
	sandbox Sandbox
	call    verbs.Call
	project func(ctx context.Context) (*appsv1alpha1.Project, error)
	turnID  string
	// poll is execPoll, shorter in tests.
	poll time.Duration
}

// tools are get_runtime_logs and, unless readOnly, exec_command and
// restart_runtime.
func (rt *runtimeTools) tools(readOnly bool) []tools.Tool {
	out := []tools.Tool{rt.logs()}
	if readOnly {
		return out
	}
	return append(out, rt.exec(), rt.restart())
}

// execRequest is the infrastructure exec verb's body.
type execRequest struct {
	Action         string   `json:"action"`
	Argv           []string `json:"argv"`
	Workdir        string   `json:"workdir,omitempty"`
	TimeoutSeconds int32    `json:"timeoutSeconds,omitempty"`
}

// execResult is a run as the model reads it.
type execResult struct {
	Component      string `json:"component"`
	RequestID      string `json:"requestID,omitempty"`
	State          string `json:"state"`
	ExitCode       *int32 `json:"exitCode,omitempty"`
	Stdout         string `json:"stdout,omitempty"`
	Stderr         string `json:"stderr,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
	SourceRevision uint64 `json:"sourceRevision,omitempty"`
}

func execDone(state string) bool {
	switch state {
	case "succeeded", "failed", "canceled", "timed_out":
		return true
	}
	return false
}

type execArgs struct {
	Argv           []string `json:"argv"`
	Component      string   `json:"component,omitempty"`
	Workdir        string   `json:"workdir,omitempty"`
	TimeoutSeconds int32    `json:"timeoutSeconds,omitempty"`
}

func (rt *runtimeTools) exec() tools.Tool {
	return tools.Tool{
		Name: toolExecCommand,
		Description: "Run one command in a development component of the project's shared runtime, and wait for it: for builds, tests, linters and inspection. argv is executed directly, with no shell (use [\"sh\",\"-c\",\"...\"] for pipes, redirects, globbing or $VAR). " +
			"It is verification and runtime-local setup only: never let a compiler, formatter, shell or script modify project source files; make source changes with the file tools, and use non-writing check modes (gofmt -d, not gofmt -w). A command's source writes are not synced back to the workspace.",
		Schema:   json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"argv":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":64},"component":{"type":"string","description":"The development component to run in; may be omitted when there is one."},"workdir":{"type":"string","description":"Working directory relative to the component directory."},"timeoutSeconds":{"type":"integer","minimum":1,"maximum":%d}},"required":["argv"],"additionalProperties":false}`, execMaxTimeoutSeconds)),
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalOnRequest,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args execArgs
			if err := decodeArgs(raw, &args); err != nil {
				return "", err
			}
			if len(args.Argv) == 0 || strings.TrimSpace(args.Argv[0]) == "" {
				return "", errors.New(`argv is required: the command and its arguments, e.g. ["npm","test"]`)
			}
			if args.TimeoutSeconds < 0 || args.TimeoutSeconds > execMaxTimeoutSeconds {
				return "", fmt.Errorf("timeoutSeconds must be between 1 and %d", execMaxTimeoutSeconds)
			}
			call, _ := tools.CallFrom(ctx)
			return rt.run(ctx, args, rt.turnID+"/"+call.ID)
		},
	}
}

// run starts the command under key, or finds the run started under it, and
// waits for it to end.
func (rt *runtimeTools) run(ctx context.Context, args execArgs, key string) (string, error) {
	p, err := rt.project(ctx)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(execRequest{Action: "run", Argv: args.Argv, Workdir: strings.TrimSpace(args.Workdir), TimeoutSeconds: args.TimeoutSeconds})
	if err != nil {
		return "", err
	}
	deadline := time.Now().Add(execWait)
	for {
		answer, err := rt.sandbox.Runtime(ctx, rt.call, p, development.RuntimeCall{
			Component: args.Component, Verb: "exec", Method: http.MethodPost, Body: body,
			Header: http.Header{"Idempotency-Key": {key}}, MaxBytes: execMaxOutput,
		})
		if err != nil {
			return "", err
		}
		if answer.Status == http.StatusGatewayTimeout && time.Now().Before(deadline) {
			// The request was cut off on the way (kcp gives a request it
			// does not know is long-running a minute); the run goes on in
			// the sandbox, and the same key asks for it again.
			continue
		}
		if answer.Status < 200 || answer.Status >= 300 {
			return "", fmt.Errorf("exec returned %d: %s", answer.Status, clip(strings.TrimSpace(string(answer.Body)), 2000))
		}
		var result execResult
		if err := json.Unmarshal(answer.Body, &result); err != nil {
			return "", fmt.Errorf("exec answered something other than a run: %w", err)
		}
		result.Component = answer.Component
		if execDone(result.State) || time.Now().After(deadline) {
			return sourceJSON(result)
		}
		timer := time.NewTimer(rt.poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

// execReconcile asks the sandbox again for a command the ledger found begun
// and never settled: under the same key it answers with the run it has.
func (rt *runtimeTools) execReconcile() tools.Middleware {
	return func(tool tools.Tool) tools.Tool {
		if tool.Name != toolExecCommand {
			return tool
		}
		exec := tool.Exec
		tool.Exec = func(ctx context.Context, raw json.RawMessage) (string, error) {
			out, err := exec(ctx, raw)
			if err == nil || err.Error() != tools.ErrUnsettled.Error() {
				return out, err
			}
			var args execArgs
			if decodeArgs(raw, &args) != nil {
				return out, err
			}
			call, _ := tools.CallFrom(ctx)
			return rt.run(ctx, args, rt.turnID+"/"+call.ID)
		}
		return tool
	}
}

type logsResult struct {
	Status  string   `json:"status"`
	Summary string   `json:"summary"`
	Lines   []string `json:"lines,omitempty"`
}

func (rt *runtimeTools) logs() tools.Tool {
	return tools.Tool{
		Name:        toolRuntimeLogs,
		Description: "Return recent development runtime logs from the live sandbox, every component's, so you can diagnose why the app is not building or serving traffic.",
		Schema:      json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"tailLines":{"type":"integer","minimum":1,"maximum":%d,"description":"Maximum number of trailing log lines per component (default %d)."},"component":{"type":"string"}},"additionalProperties":false}`, logsMaxTail, logsDefaultTail)),
		Effect:      assistant.ToolRead,
		Approval:    tools.ApprovalNever,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				TailLines int    `json:"tailLines"`
				Component string `json:"component"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return "", err
			}
			tail := args.TailLines
			if tail <= 0 {
				tail = logsDefaultTail
			}
			tail = min(tail, logsMaxTail)
			p, err := rt.project(ctx)
			if err != nil {
				return "", err
			}
			preview, bound, err := rt.sandbox.PreviewOf(ctx, rt.call, p)
			if !bound {
				return sourceJSON(logsResult{Status: "not_configured", Summary: "The project has no development runtime yet."})
			}
			if err != nil {
				return sourceJSON(logsResult{Status: "unavailable", Summary: "Runtime logs are temporarily unavailable: " + err.Error()})
			}
			components := []string{args.Component}
			if args.Component == "" {
				components = components[:0]
				for name := range preview.Target.Components {
					components = append(components, name)
				}
				slices.Sort(components)
			}
			out := logsResult{Status: "ok"}
			for _, component := range components {
				answer, err := rt.sandbox.Runtime(ctx, rt.call, p, development.RuntimeCall{Component: component, Verb: "log", Method: http.MethodGet, MaxBytes: logsMaxBytes})
				if err != nil {
					return sourceJSON(logsResult{Status: "unavailable", Summary: "Runtime logs are temporarily unavailable: " + err.Error()})
				}
				if answer.Status < 200 || answer.Status >= 300 {
					return sourceJSON(logsResult{Status: "unavailable", Summary: fmt.Sprintf("Runtime logs are unavailable (status %d).", answer.Status)})
				}
				for _, line := range tailLines(string(answer.Body), tail) {
					if len(components) > 1 {
						line = "[" + answer.Component + "] " + line
					}
					out.Lines = append(out.Lines, line)
				}
			}
			out.Summary = fmt.Sprintf("%d log lines from %d component(s).", len(out.Lines), len(components))
			return sourceJSON(out)
		},
	}
}

func (rt *runtimeTools) restart() tools.Tool {
	return tools.Tool{
		Name:        toolRestart,
		Description: "Restart the development runtime's processes, every component's or the one named: after changing a dependency manifest the template does not reload on its own, a start command, or build/runtime configuration.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"component":{"type":"string"}},"additionalProperties":false}`),
		Effect:      assistant.ToolWrite,
		Approval:    tools.ApprovalOnRequest,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Component string `json:"component"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return "", err
			}
			p, err := rt.project(ctx)
			if err != nil {
				return "", err
			}
			results, err := rt.sandbox.Restart(ctx, rt.call, p, args.Component)
			if err != nil {
				return "", err
			}
			return sourceJSON(map[string]any{"status": "restarted", "components": results})
		},
	}
}

// tailLines is the last n lines of text.
func tailLines(text string, n int) []string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// execDisclosure is what the action feed shows of a command: what ran,
// where, and how it ended. Its output stays in the transcript.
func execDisclosure(call actionfeed.Call) json.RawMessage {
	var args execArgs
	if json.Unmarshal([]byte(call.Arguments), &args) != nil {
		return nil
	}
	disclosure := map[string]any{"argv": args.Argv}
	if args.Workdir != "" {
		disclosure["workdir"] = args.Workdir
	}
	var result execResult
	if call.Result != "" && json.Unmarshal([]byte(call.Result), &result) == nil {
		disclosure["component"], disclosure["state"] = result.Component, result.State
		if result.ExitCode != nil {
			disclosure["exitCode"] = *result.ExitCode
		}
	} else if args.Component != "" {
		disclosure["component"] = args.Component
	}
	if call.Status == "permission_required" {
		// A command waiting for its person: the approval's row says so.
		disclosure["status"] = call.Status
	}
	raw, _ := json.Marshal(disclosure)
	return raw
}

// feed is the action feed's projection of the transcript and the journal
// the Session verbs serve.
var feed = actionfeed.Renderer{Exec: execDisclosure}
