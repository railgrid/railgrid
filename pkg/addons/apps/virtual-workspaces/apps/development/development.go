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

// Package development serves a Project's development sandbox and preview:
// the verbs that restart it, stream its logs, report its status, sync the
// working copy into it, and say whether, where and to whom its preview is
// served.
//
// The sandbox is an infrastructure Instance of the project's Template, named
// by the project's development binding. Everything that reaches the runtime
// goes through the infrastructure add-on's verbs on that Instance, called as
// this add-on (runtime.go); the add-on holds no runtime credential.
package development

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/types"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// syncBinaryTTL is how long an agent's answer about base64 is remembered: a
// replaced sandbox may run another agent.
const syncBinaryTTL = 10 * time.Minute

// Options configures the development verbs.
type Options struct {
	// SourceTree is the projects' working copy, which sync-development
	// reads.
	SourceTree SourceTree
	// PreviewInsecureSkipTLSVerify lets the preview probe accept a local
	// gateway's self-signed certificate. Never set in production.
	PreviewInsecureSkipTLSVerify bool
	// PreviewProbe replaces the preview probe, for tests.
	PreviewProbe func(ctx context.Context, url string) error
}

// server is the development verbs' state: process memory only, each replica
// its own.
type server struct {
	opts       Options
	operations *operations
	edge       *edgeProbe
	syncBinary *utilcache.LRUExpireCache
	// syncWait bounds how long a preview check waits for a sync.
	syncWait time.Duration

	mu            sync.Mutex
	binaryNotices map[string]bool
}

func newSyncBinaryCache() *utilcache.LRUExpireCache { return utilcache.NewLRUExpireCache(4096) }

func (s *server) table() verbs.Table {
	routes := map[string]verbs.Route{
		"restart-development":           verbs.Post(s.restart),
		"development-exec":              verbs.Post(s.exec),
		"development-logs":              verbs.Get(s.logs),
		"development-status":            verbs.Get(s.status),
		"authorize-development-preview": verbs.Post(s.authorizePreview),
		"preview": {
			http.MethodGet:    s.getPreview,
			http.MethodPost:   s.setPreview,
			http.MethodDelete: s.resetPreview,
		},
		"sync-development": verbs.Post(s.syncDevelopment),
	}
	return verbs.Table{verbs.ProjectsResource: routes}
}

func (s *server) syncDevelopment(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	target, err := resolveTarget(r.Context(), call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	// The sync is the development reconciler's, which serializes it with
	// every other operation on the sandbox and records what it did: the
	// request is a token on the Project, answered in its status.
	token := strings.ReplaceAll(uuid.NewString(), "-", "")
	patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{appsv1alpha1.ProjectSyncRequestAnnotation: token}}})
	if err := call.Workspace.Client.Patch(r.Context(), p, client.RawPatch(types.MergePatchType, patch)); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), syncTimeout)
	defer cancel()
	answered := func() bool { return p.Status.Development != nil && p.Status.Development.ObservedSyncRequest == token }
	if err := verbs.Await(ctx, call.Workspace, p, answered); err != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusGatewayTimeout, "Timeout", "the development sync was asked for and has not finished; check development-status"))
		return
	}
	if dev := p.Status.Development; dev.LastSyncError != "" {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "%s", dev.LastSyncError))
		return
	}
	verbs.WriteResult(w, r, call, SyncResponse{Target: target, Development: p.Status.Development})
}

// restart restarts every development component, or the one ?component=
// names, and answers with each one's answer.
func (s *server) restart(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	release, err := s.operations.acquire(ctx, scopeOf(call.Cluster, p))
	if err != nil {
		verbs.WriteError(w, r, call, runtimeTargetError(err))
		return
	}
	defer release()
	if p, err = refreshProject(ctx, call.Workspace.Client, p); err != nil {
		verbs.WriteError(w, r, call, runtimeTargetError(err))
		return
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if err := validateInstance(ctx, call.Workspace.Client, target); err != nil {
		verbs.WriteError(w, r, call, runtimeTargetError(err))
		return
	}
	components := target.sortedComponents()
	if requested := strings.TrimSpace(r.URL.Query().Get("component")); requested != "" {
		if _, ok := target.Components[requested]; !ok {
			verbs.WriteError(w, r, call, verbs.BadRequest("unknown development component %s", requested))
			return
		}
		components = []string{requested}
	}
	rt := sandbox{config: call.Workspace.Config}
	results := map[string]json.RawMessage{}
	for _, component := range components {
		body, status, err := rt.post(ctx, ref{Name: target.ResourceName, Component: component}, verbRestart, []byte(`{}`), 0)
		if err != nil {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "component %s: %v", component, err))
			return
		}
		if status < 200 || status >= 300 {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "component %s restart returned %d: %s", component, status, strings.TrimSpace(string(body))))
			return
		}
		results[component] = json.RawMessage(body)
	}
	verbs.WriteResult(w, r, call, results)
}

// ExecInput is the request payload for POST projects/{project}/development-exec.
type ExecInput struct {
	Component      string   `json:"component,omitempty"`
	Argv           []string `json:"argv"`
	Workdir        string   `json:"workdir,omitempty"`
	TimeoutSeconds int32    `json:"timeoutSeconds,omitempty"`
	IdempotencyKey string   `json:"idempotencyKey,omitempty"`
}

// exec runs one command inside a development component's executor container by
// calling infrastructure's instances/exec verb on the project's dev Instance.
func (s *server) exec(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var in ExecInput
	if verr := verbs.DecodeInput(w, r, 1<<20, &in); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	if len(in.Argv) == 0 || strings.TrimSpace(in.Argv[0]) == "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("argv is required"))
		return
	}
	if in.TimeoutSeconds < 0 {
		verbs.WriteError(w, r, call, verbs.BadRequest("timeoutSeconds must not be negative"))
		return
	}
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if err := validateInstance(ctx, call.Workspace.Client, target); err != nil {
		verbs.WriteError(w, r, call, runtimeTargetError(err))
		return
	}
	names := target.sortedComponents()
	component := strings.TrimSpace(in.Component)
	if component == "" {
		component = strings.TrimSpace(r.URL.Query().Get("component"))
	}
	switch {
	case component == "" && len(names) == 1:
		component = names[0]
	case component == "":
		verbs.WriteError(w, r, call, verbs.BadRequest("name a development component: %s", strings.Join(names, ", ")))
		return
	default:
		if _, ok := target.Components[component]; !ok {
			verbs.WriteError(w, r, call, verbs.BadRequest("unknown development component %s; the components are %s", component, strings.Join(names, ", ")))
			return
		}
	}
	workdir := strings.TrimSpace(in.Workdir)
	if workdir == "" {
		if appDir := projectEffectiveAppDir(p, target.Components[component]); appDir != "." {
			workdir = appDir
		}
	}
	payload, err := json.Marshal(struct {
		Action         string   `json:"action"`
		Argv           []string `json:"argv"`
		Workdir        string   `json:"workdir,omitempty"`
		TimeoutSeconds int32    `json:"timeoutSeconds,omitempty"`
	}{
		Action:         "run",
		Argv:           in.Argv,
		Workdir:        workdir,
		TimeoutSeconds: in.TimeoutSeconds,
	})
	if err != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusInternalServerError, "InternalError", "encode exec request: %v", err))
		return
	}
	var headers http.Header
	key := strings.TrimSpace(in.IdempotencyKey)
	if key == "" {
		key = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	if key != "" {
		headers = http.Header{"Idempotency-Key": []string{key}}
	}
	rt := sandbox{config: call.Workspace.Config}
	body, status, err := rt.postWithHeaders(ctx, ref{Name: target.ResourceName, Component: component}, verbExec, payload, headers, execCallTimeout)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "component %s: %v", component, err))
		return
	}
	if status < 200 || status >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 512 {
			msg = msg[:512] + "..."
		}
		switch status {
		case http.StatusBadRequest,
			http.StatusNotFound,
			http.StatusConflict,
			http.StatusRequestEntityTooLarge,
			http.StatusUnprocessableEntity,
			http.StatusTooManyRequests:
			code := strings.ReplaceAll(http.StatusText(status), " ", "")
			verbs.WriteError(w, r, call, verbs.Errorf(status, code, "component %s exec: %s", component, msg))
			return
		default:
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "component %s exec returned %d: %s", component, status, msg))
			return
		}
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "component %s exec returned invalid JSON: %v", component, err))
		return
	}
	if out == nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "component %s exec returned empty JSON object", component))
		return
	}
	out["component"] = component
	if state, _ := out["state"].(string); state != "" {
		switch state {
		case "succeeded", "failed", "canceled", "timed_out":
		default:
			reqID, _ := out["requestID"].(string)
			out["hint"] = fmt.Sprintf("the command is still %s; call exec_development again with the same argv, workdir, timeoutSeconds and idempotencyKey %q to keep waiting for this run", state, reqID)
		}
	}
	verbs.WriteResult(w, r, call, out)
}

// logs streams one component's logs, the one ?component= names or the first.
// It is the stream, not an envelope.
func (s *server) logs(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if err := validateInstance(ctx, call.Workspace.Client, target); err != nil {
		verbs.WriteError(w, r, call, runtimeTargetError(err))
		return
	}
	component := strings.TrimSpace(r.URL.Query().Get("component"))
	if component == "" {
		component = target.sortedComponents()[0]
	} else if _, ok := target.Components[component]; !ok {
		verbs.WriteError(w, r, call, verbs.BadRequest("unknown development component %s", component))
		return
	}
	rt := sandbox{config: call.Workspace.Config}
	if err := rt.stream(ctx, ref{Name: target.ResourceName, Component: component}, verbLog, w); err != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "%s", err.Error()))
	}
}

// status is the development Instance's status, and the names of the
// development components (developmentComponents) the logs and restart verbs
// take, which the Template binds and the status may not list.
func (s *server) status(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	instance, err := readInstance(ctx, call.Workspace.Client, target)
	if err != nil {
		verbs.WriteError(w, r, call, runtimeTargetError(err))
		return
	}
	status, _ := instance.Object["status"].(map[string]any)
	out := make(map[string]any, len(status)+2)
	for key, value := range status {
		out[key] = value
	}
	components := target.sortedComponents()
	out[developmentComponentsKey] = components
	rt := sandbox{config: call.Workspace.Config}
	processes := make(map[string]componentProcess, len(components))
	for _, component := range components {
		processes[component] = readComponentProcess(ctx, rt, ref{Name: target.ResourceName, Component: component})
	}
	out[developmentProcessesKey] = processes
	verbs.WriteResult(w, r, call, out)
}

const (
	// developmentComponentsKey is the member of development-status that
	// names the development components.
	developmentComponentsKey = "developmentComponents"
	// developmentProcessesKey is the member of development-status that says,
	// per component, whether its process runs and what it last logged: an
	// Instance can be Ready while the code in it does not start.
	developmentProcessesKey = "developmentProcesses"
	// processLogTailLines bounds the log lines development-status carries.
	processLogTailLines = 20
)

// componentProcess is one component's process as the sandbox reports it.
// Error is set, and the rest unknown, when the sandbox could not be asked.
type componentProcess struct {
	Configured    bool   `json:"configured"`
	Running       bool   `json:"running"`
	PortReachable bool   `json:"portReachable"`
	Attempt       uint64 `json:"attempt,omitempty"`
	LogTail       string `json:"logTail,omitempty"`
	Error         string `json:"error,omitempty"`
}

// readComponentProcess asks the sandbox for one component's process status
// and its last log lines. It never fails the caller: a sandbox that is still
// starting is reported as such.
func readComponentProcess(ctx context.Context, rt sandbox, target ref) componentProcess {
	var out componentProcess
	body, code, err := rt.get(ctx, target, verbProcess, 64<<10)
	switch {
	case err != nil:
		out.Error = "the sandbox is not reachable yet"
		return out
	case code < 200 || code >= 300:
		out.Error = fmt.Sprintf("the sandbox answered HTTP %d", code)
		return out
	}
	var process struct {
		AttemptID     uint64 `json:"attemptID"`
		Configured    bool   `json:"configured"`
		Running       bool   `json:"running"`
		PortReachable bool   `json:"portReachable"`
	}
	if json.Unmarshal(body, &process) != nil {
		out.Error = "the sandbox's process status is unreadable"
		return out
	}
	out.Configured, out.Running, out.PortReachable, out.Attempt = process.Configured, process.Running, process.PortReachable, process.AttemptID
	if logs, code, err := rt.get(ctx, target, verbLog, 256<<10); err == nil && code >= 200 && code < 300 {
		out.LogTail = lastLines(string(logs), processLogTailLines)
	}
	return out
}

// lastLines is the last n lines of s, trailing newlines dropped.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (s *server) authorizePreview(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	target, err := resolveTarget(ctx, call.Workspace.Client, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	preview, err := s.developmentPreview(ctx, call.Workspace.Client, target)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusBadGateway, "BadGateway", "%s", err.Error()))
		return
	}
	verbs.WriteResult(w, r, call, authorizeState(p, target, preview))
}

func (s *server) getPreview(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, previewAccess(r.Context(), call.Workspace.Client, p))
}

// setPreview records the policy; the reconciler converges the Instance.
func (s *server) setPreview(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	var req PreviewAccessRequest
	if verr := verbs.DecodeInput(w, r, 0, &req); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	mode, err := requestedPreviewMode(req.Mode, p)
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
		return
	}
	updated, err := setPreviewMode(r.Context(), call.Workspace.Client, p, mode)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, previewAccess(r.Context(), call.Workspace.Client, updated))
}

// resetPreview makes the preview private again.
func (s *server) resetPreview(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	updated, err := setPreviewMode(r.Context(), call.Workspace.Client, p, appsv1alpha1.ProjectSharingModePrivate)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, previewAccess(r.Context(), call.Workspace.Client, updated))
}

// componentKey is one component of one Instance in one workspace: what the
// caches of an agent's answers are keyed by.
func componentKey(cluster string, target ref) string {
	return strings.Join([]string{cluster, target.Name, target.Component}, "/")
}

// revisions maps the working copy's source revision onto the one each
// component's agent expects, by component: the offsets a sync starts from
// (status.development) and raises. An offset only grows, so the mapping
// stays monotonic.
type revisions map[string]uint64

func (v revisions) mapped(component string, workspaceRevision uint64) uint64 {
	if workspaceRevision == 0 {
		return 0
	}
	return workspaceRevision + v[component]
}

// adopt records that workspaceRevision maps to agentRevision, raising the
// offset and never lowering it.
func (v revisions) adopt(component string, workspaceRevision, agentRevision uint64) {
	if agentRevision <= workspaceRevision {
		return
	}
	if offset := agentRevision - workspaceRevision; offset > v[component] {
		v[component] = offset
	}
}
