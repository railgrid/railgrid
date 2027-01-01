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

// Package harness is the runtime that runs a turn on a coding harness,
// Claude Code or Codex, on a server edge (a LinuxServer, a MacOSServer, or a
// WindowsServer): it dispatches the turn to the
// edge's runner through the edges harness verb and follows it with the
// runner's dispatch package, which holds the protocol's rules.
//
// The harness owns its tools. Input.Tools is ignored: a remote harness calls
// its own Bash and Edit whatever it is handed, and an approval gate around
// tools it never calls would gate nothing. The gates that do work are the
// runner's needs_input: a permission prompt, a verdict on a named call, which
// parks the turn as an approval; and a question the harness asks, which
// parks it as an input request. Either resumes the attempt that is waiting.
//
// The harness owns its context as well. A turn sends one launch prompt
// rendered from the conversation, and only what the harness has not seen
// once it continues a session; nothing is compacted here. The checkpoint is
// a cursor into the attempt, not a transcript: a turn whose worker died is
// rejoined where it stood, never replayed.
//
// A session's coordinates live in the session state: the runner task is the
// session, an attempt is a turn, and each turn takes the next epoch, written
// down before the dispatch. The runner refuses a start whose epoch does not
// advance past the task's highest, so two workers answering one message
// cannot both dispatch. The harness's own session id comes from the receipt,
// which is authoritative because a harness may fork its session on a resume.
//
// Configuration comes with every start and resume as Input.Config, a Config,
// and carries the caller's credential for the edge's workspace and the
// harness's login. Neither is written to the checkpoint or the session state.
package harness

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/rest"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
	runnerharness "github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// Name is the runtime's name, as a session or PrepareTurn names it.
const Name = "harness"

var (
	// ErrOutcomeUnknown marks a failed turn whose attempt may still be
	// running, or may have done its work, on the edge.
	ErrOutcomeUnknown = errors.New("the harness turn's outcome is unknown")
	// ErrSuperseded is a parked or interrupted turn that a later turn of
	// its session has overtaken on the runner.
	ErrSuperseded = errors.New("a later turn of the session has taken the harness")
)

// Workspace is where a conversational turn runs on the edge.
type Workspace string

const (
	// WorkspacePersistent is one directory for the session, kept across its
	// turns. The default.
	WorkspacePersistent Workspace = "persistent"
	// WorkspaceEphemeral is a fresh directory for every turn.
	WorkspaceEphemeral Workspace = "ephemeral"
)

// Config is what one harness turn runs with, handed over as
// engine.Plan.RuntimeConfig (a Config or a *Config). The harness's login is
// the turn's Model, a claude-code or codex credential resolved into
// Input.Models.
type Config struct {
	// REST reaches the edge's workspace as the caller: exactly
	// https://<kcp>/clusters/<cluster>, with a bearer of an identity that
	// may get the edge and get, create and update harness on it
	// (linuxservers/harness, macosservers/harness, windowsservers/harness). See client.New.
	REST *rest.Config
	// Edge is the runner. Harness is "claude" or "codex", and defaults to the
	// one the Model's credential is for.
	Edge client.EdgeRef
	// ReasoningEffort overrides the Model's.
	ReasoningEffort string
	// Workspace is persistent or ephemeral; WorkspaceID, when set, names the
	// directory instead.
	Workspace   Workspace
	WorkspaceID string
	// Environment and MCPServers are what else the identity brings to every
	// dispatch: a GitHub token as GH_TOKEN, an MCP server with its bearer.
	// Dispatch data like the credential.
	Environment []runner.EnvironmentVariable
	MCPServers  []runner.MCPServer
	// RefreshMCPTokens returns updated bearer tokens keyed by MCP server name
	// and when those tokens expire. Optional; when set on a runner advertising
	// runner.MCPTokenRefreshCapability, the runtime pushes refreshed tokens
	// mid-turn and refreshes tokens on Resume.
	RefreshMCPTokens  func(ctx context.Context) (map[string]string, time.Time, error)
	MCPTokenExpiresAt time.Time
	// Provenance is added to the approved input every dispatch carries.
	Provenance map[string]any
	// MaxDurationSeconds bounds the attempt on the runner; zero is the
	// runner's default.
	MaxDurationSeconds int
	// PermissionMode optionally lowers a conversational turn below the edge's
	// configured ceiling (plan, default, acceptEdits, or bypassPermissions).
	// Empty keeps the edge ceiling; ignored on repository attempts.
	PermissionMode string
	// DesiredConfigOptions carries generic ACP config option overrides (such as
	// mode or collaboration_mode) forwarded on StartRequest.
	DesiredConfigOptions map[string]string
	// OnSessionTitle is invoked when the ACP harness reports a session title
	// update via session_info_update.
	OnSessionTitle func(ctx context.Context, title string)
	// Repository makes the turn a repository attempt; nil is a
	// conversational turn in a workspace.
	Repository *Repository
	// FolderWorkspace binds a conversational turn to one or more host-enrolled
	// local folders on the edge (isolated git worktree by default, or direct).
	FolderWorkspace *runner.FolderWorkspaceRequest
	// InputFiles are staged on the runner before a conversational turn
	// starts (inputs.go). Dispatch data, like the credential.
	InputFiles []InputFile
	// StoreOutputImage persists raster images exported from a conversational
	// turn's final reply and returns the attachment ID used in
	// railgrid-attachment://<id> Markdown links. Optional; nil leaves reply
	// image paths unchanged.
	StoreOutputImage func(ctx context.Context, img OutputImage) (string, error)
	// TurnInstructions carries turn-scoped guidance (such as /slash-selected
	// skills, attachment notices, and preview annotations) prepended to
	// StartRequest.Instructions before the user's message so SystemPrompt
	// remains strictly session-invariant across turns.
	TurnInstructions []string
}

// OutputImage is a verified raster image exported by a runner from a
// conversational turn's final reply.
type OutputImage struct {
	Filename  string
	MediaType string
	Digest    string
	Data      []byte
}

// Repository makes a turn a repository attempt: a fresh clone of an
// approved commit, its own runner task, no harness session, and a Git result
// exported on completion. The attempt's receipt comes back as the turn's
// Result; fetching and verifying the artifacts it lists is the caller's.
type Repository struct {
	// RepositoryID names the repository on the runner, and BaseCommit the
	// commit the attempt starts from (40 lower-case hex).
	RepositoryID  string
	BaseCommit    string
	EnvironmentID string
	// CommitMessage is the subject of the exported snapshot commit; empty
	// keeps the runner's.
	CommitMessage string
	// Source is where the runner clones from, token included. Required to
	// start; a turn rejoined after a restart needs none.
	Source               *runner.RepositorySource
	RequiredCapabilities []string
	RequiredToolchains   []string
	RequiredEnvironment  []string
	Verification         runner.VerificationRequirements
	Artifacts            []runner.ArtifactSpec
	// ApprovedInput replaces the provenance envelope: a non-empty JSON object.
	ApprovedInput json.RawMessage
}

// Result is a repository attempt's Outcome.Result.
type Result struct {
	TaskID       string            `json:"taskID"`
	AttemptID    string            `json:"attemptID"`
	Epoch        uint64            `json:"epoch"`
	RepositoryID string            `json:"repositoryID"`
	BaseCommit   string            `json:"baseCommit"`
	Artifacts    []runner.Artifact `json:"artifacts,omitempty"`
	Final        string            `json:"final,omitempty"`
	// EdgeKind, Edge, Harness and RunnerID are the runner that holds the
	// attempt and its artifacts (client.EdgeRef, in the turn's cluster).
	EdgeKind string `json:"edgeKind,omitempty"`
	Edge     string `json:"edge,omitempty"`
	Harness  string `json:"harness,omitempty"`
	RunnerID string `json:"runnerID,omitempty"`
}

// Options tunes the runtime. Zero is the default.
type Options struct {
	// NewRunner reaches a turn's runner; nil is client.New with the Config's
	// REST and Edge.
	NewRunner func(Config) (dispatch.Runner, error)
	// CancelTimeout bounds how long a stopped turn waits to see its attempt
	// cancelled on the edge; default 2m.
	CancelTimeout time.Duration
}

// Runtime runs turns on coding harnesses. It is safe for concurrent turns.
type Runtime struct {
	opts Options

	mu      sync.Mutex
	running map[string]*entry
}

var (
	_ runtime.Runtime        = (*Runtime)(nil)
	_ runtime.RemoteCanceler = (*Runtime)(nil)
	_ runtime.ParkedCanceler = (*Runtime)(nil)
)

// New is a Runtime.
func New(opts Options) *Runtime {
	if opts.NewRunner == nil {
		opts.NewRunner = func(cfg Config) (dispatch.Runner, error) { return NewRemote(cfg) }
	}
	if opts.CancelTimeout <= 0 {
		opts.CancelTimeout = 2 * time.Minute
	}
	return &Runtime{opts: opts, running: map[string]*entry{}}
}

// entry is a turn running here, for Stop.
type entry struct {
	cancel context.CancelFunc
	mu     sync.Mutex
	stop   bool
}

func (e *entry) stopped() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stop
}

// NeedsRemoteCancel reports that harness turns keep an attempt alive on an
// edge machine while parked or after a worker dies, so interrupting an
// unleased turn must still run through the runtime to cancel it on the edge.
func (*Runtime) NeedsRemoteCancel() bool { return true }

// CancelParked synchronously cancels a parked remote attempt before a
// superseding turn claims the session slot.
func (r *Runtime) CancelParked(ctx context.Context, turn runtime.Turn, rawState json.RawMessage, in runtime.Input) error {
	var st state
	if err := json.Unmarshal(rawState, &st); err != nil {
		return fmt.Errorf("harness runtime: reading the turn's state: %w", err)
	}
	if st.Snapshot.Position.AttemptID == "" {
		return nil
	}
	t, runCtx, done, err := r.prepare(ctx, turn, in, nil)
	if err != nil {
		return err
	}
	defer done()
	if st.Address != "" && st.Address != t.address {
		return fmt.Errorf("harness runtime: the turn's attempt runs on %s, and the plan now names %s", st.Address, t.address)
	}
	t.pos = st.Snapshot.Position
	timeout := min(10*time.Second, r.opts.CancelTimeout)
	cancelCtx, cancel := context.WithTimeout(runCtx, timeout)
	defer cancel()
	_, err = dispatch.Cancel(cancelCtx, t.runner, runner.CancelRequest{
		RequestID:    newID(),
		TaskID:       t.pos.TaskID,
		AttemptID:    t.pos.AttemptID,
		AttemptEpoch: t.pos.Epoch,
	})
	if err == nil || dispatch.IsAttemptUnknown(err) {
		return nil
	}
	return dispatch.Describe("cancelling the parked harness attempt", err)
}

// Stop stops a turn running here: the follow ends at once, and the turn,
// before it returns, cancels the attempt on the edge and waits up to
// CancelTimeout to see it cancelled.
func (r *Runtime) Stop(_ context.Context, turn runtime.Turn) error {
	r.mu.Lock()
	e := r.running[turn.TurnID]
	r.mu.Unlock()
	if e == nil {
		return nil
	}
	e.mu.Lock()
	e.stop = true
	e.mu.Unlock()
	e.cancel()
	return nil
}

func (r *Runtime) Start(ctx context.Context, turn runtime.Turn, in runtime.Input, sink runtime.Sink) (runtime.Outcome, error) {
	t, ctx, done, err := r.prepare(ctx, turn, in, sink)
	if err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, err
	}
	defer done()
	return t.start(ctx, in)
}

func (r *Runtime) Resume(ctx context.Context, turn runtime.Turn, res runtime.Resumption, sink runtime.Sink) (runtime.Outcome, error) {
	t, ctx, done, err := r.prepare(ctx, turn, res.Input, sink)
	if err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, err
	}
	defer done()
	return t.resume(ctx, res)
}

// run is one Start or Resume.
type run struct {
	r       *Runtime
	turn    runtime.Turn
	cfg     Config
	model   resolve.Settings
	kind    runnerharness.CredentialKind
	harness string // as the runner advertises it
	address string
	runner  dispatch.Runner
	sink    runtime.Sink
	entry   *entry
	session session
	// others is the rest of the session state, other runtimes' keys.
	others map[string]json.RawMessage
	// pos is the attempt as far as it is known, for a cancel.
	pos dispatch.Position
	// caps caches the runner's advertised capabilities for this run.
	capsMu      sync.Mutex
	caps        *runner.Capabilities
	capsChecked bool
	// mcpTokenMu tracks the latest pushed MCP token expiry for this run.
	mcpTokenMu        sync.Mutex
	mcpTokenExpiresAt time.Time
	// steer is whether the runner advertises runner.SteerCapability, once asked.
	steerMu sync.Mutex
	steer   *bool
	// pendingSteers mirrors undelivered steers for intermediate checkpoints.
	pendingSteersMu sync.Mutex
	pendingSteers   []pendingSteer
	// steerCkptMu serializes DrainSteering+setPendingSteers with snapshotPendingSteers+Checkpoint
	// so SteeredThrough never advances past a steer that has not yet been recorded in PendingSteers.
	steerCkptMu sync.Mutex
}

func (r *Runtime) prepare(ctx context.Context, turn runtime.Turn, in runtime.Input, sink runtime.Sink) (*run, context.Context, func(), error) {
	var cfg Config
	switch c := in.Config.(type) {
	case Config:
		cfg = c
	case *Config:
		if c == nil {
			return nil, nil, nil, errors.New("harness runtime: the plan carries no harness configuration")
		}
		cfg = *c
	default:
		return nil, nil, nil, fmt.Errorf("harness runtime: the plan's runtime configuration is %T, not a harness.Config", in.Config)
	}
	if len(in.Models) == 0 {
		return nil, nil, nil, errors.New("harness runtime: a harness turn needs a Model naming a claude-code, codex, or antigravity credential")
	}
	t := &run{r: r, turn: turn, cfg: cfg, model: in.Models[0], sink: sink}
	var edgeHarness string
	switch t.model.Type {
	case aiv1alpha1.ModelProviderClaudeCode:
		t.harness, edgeHarness = "claude-code", "claude"
		t.kind = runnerharness.CredentialClaudeHost
	case aiv1alpha1.ModelProviderCodex:
		t.harness, edgeHarness = "codex", "codex"
		t.kind = runnerharness.CredentialCodexHost
	case aiv1alpha1.ModelProviderAntigravity:
		t.harness, edgeHarness = "antigravity", "antigravity"
		t.kind = runnerharness.CredentialAntigravityHost
	default:
		return nil, nil, nil, fmt.Errorf("harness runtime: model %q is a %s model, not a coding-harness credential", t.model.Model, t.model.Type)
	}
	if t.model.AuthMode != aiv1alpha1.ModelProviderAuthHost {
		return nil, nil, nil, fmt.Errorf("harness runtime: model %q uses unsupported authMode %q; only host-authenticated harness credentials are supported", t.model.Model, t.model.AuthMode)
	}
	if strings.TrimSpace(t.model.APIKey) != "" {
		return nil, nil, nil, fmt.Errorf("harness runtime: host-authenticated model %q must not carry a credential", t.model.Model)
	}
	switch {
	case t.cfg.Edge.Harness == "":
		t.cfg.Edge.Harness = edgeHarness
	case t.cfg.Edge.Harness != edgeHarness:
		return nil, nil, nil, fmt.Errorf("harness runtime: model %q is a %s credential, and the plan names harness %q", t.model.Model, t.model.Type, t.cfg.Edge.Harness)
	}
	if t.cfg.Edge.Cluster == "" || t.cfg.Edge.Edge == "" {
		return nil, nil, nil, errors.New("harness runtime: the plan names no edge")
	}
	if t.cfg.Workspace != "" && t.cfg.Workspace != WorkspacePersistent && t.cfg.Workspace != WorkspaceEphemeral {
		return nil, nil, nil, fmt.Errorf("harness runtime: unknown workspace %q", t.cfg.Workspace)
	}
	if !runnerharness.ValidPermissionMode(t.cfg.PermissionMode) {
		return nil, nil, nil, fmt.Errorf("harness runtime: unknown permissionMode %q", t.cfg.PermissionMode)
	}
	t.address = address(t.cfg.Edge)
	var err error
	if t.runner, err = r.opts.NewRunner(t.cfg); err != nil {
		return nil, nil, nil, fmt.Errorf("harness runtime: reaching the runner on %s: %w", t.address, err)
	}
	if t.session, t.others, err = readSession(in.SessionState); err != nil {
		return nil, nil, nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	t.entry = &entry{cancel: cancel}
	r.mu.Lock()
	r.running[turn.TurnID] = t.entry
	r.mu.Unlock()
	return t, ctx, func() {
		cancel()
		r.mu.Lock()
		if r.running[turn.TurnID] == t.entry {
			delete(r.running, turn.TurnID)
		}
		r.mu.Unlock()
	}, nil
}

// address is the runner's non-secret coordinate. A Mac's names its kind, so a
// Linux server and a Mac of one name are two runners.
func address(e client.EdgeRef) string {
	edge := e.Edge
	if e.Kind != "" && e.Kind != client.KindLinuxServer {
		edge = e.Kind + "/" + edge
	}
	a := e.Cluster + "/" + edge + "/" + e.Harness
	if e.RunnerID != "" {
		a += "/" + e.RunnerID
	}
	return a
}

func newID() string { return rand.Text() }

// start dispatches a fresh turn. A turn that comes here a second time,
// because its worker died before it checkpointed, looks for the attempt it
// may already have dispatched before it dispatches one.
func (t *run) start(ctx context.Context, in runtime.Input) (runtime.Outcome, error) {
	attemptID := identifier(t.turn.TurnID, "")
	repo := t.cfg.Repository
	dispatched := false
	if repo != nil {
		// Its own task: the coordinates are the turn's alone, so a second
		// start finds the first's attempt by them.
		t.pos = dispatch.Position{TaskID: attemptID, AttemptID: attemptID, Epoch: 1}
		dispatched = true
	} else {
		taskID := taskID(t.turn)
		if t.session.TaskID != taskID {
			t.session = session{TaskID: taskID}
		}
		if t.session.Address != t.address {
			// Another machine's session cannot be continued here.
			t.session.SessionID, t.session.Address = "", t.address
			t.session.HasTurn, t.session.PreOpened = false, false
		}
		if t.session.TurnID == t.turn.TurnID && t.session.AttemptID == attemptID && t.session.Epoch > 0 {
			dispatched = true
			t.pos = dispatch.Position{TaskID: taskID, AttemptID: attemptID, Epoch: t.session.Epoch, SessionID: t.session.SessionID}
		}
	}
	if err := t.sink.Aborted(ctx); err != nil {
		if dispatched {
			return t.abort(ctx, err)
		}
		return runtime.Outcome{Status: t.statusFor(ctx)}, err
	}
	if repo == nil && !dispatched {
		t.session.Epoch++
		t.session.TurnID, t.session.AttemptID = t.turn.TurnID, attemptID
		// Claimed before the dispatch: a second worker reading the same
		// session takes the same epoch, and the runner refuses one of
		// them.
		if err := t.saveSession(ctx); err != nil {
			return runtime.Outcome{Status: runtime.StatusFailed}, fmt.Errorf("claiming the turn's epoch: %w", err)
		}
		t.pos = dispatch.Position{TaskID: t.session.TaskID, AttemptID: attemptID, Epoch: t.session.Epoch, SessionID: t.session.SessionID}
	}

	if dispatched {
		receipt, err := t.runner.Inspect(ctx, attemptID)
		switch {
		case err == nil:
			if receipt.TaskID != "" && receipt.TaskID != t.pos.TaskID {
				return t.failed(ctx, fmt.Errorf("attempt %s on %s belongs to task %s, not %s", attemptID, t.address, receipt.TaskID, t.pos.TaskID))
			}
			return t.follow(ctx, receipt, true)
		case !dispatch.IsAttemptUnknown(err):
			return t.failed(ctx, dispatch.Describe("looking for an earlier dispatch of this turn", err))
		}
	}

	req, err := t.startRequest(ctx, in)
	if err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, err
	}
	if err := t.preflight(ctx, &req); err != nil {
		return runtime.Outcome{Status: t.statusFor(ctx)}, err
	}
	receipt, err := t.runner.Start(ctx, req)
	if err != nil {
		return t.startFailed(ctx, err)
	}
	return t.follow(ctx, receipt, false)
}

// follow checkpoints the attempt's coordinates and follows it from its start.
func (t *run) follow(ctx context.Context, receipt runner.Receipt, rejoined bool) (runtime.Outcome, error) {
	t.pos.Observe(receipt)
	if t.cfg.Repository == nil && t.session.TaskID != "" && t.pos.TaskID == t.session.TaskID && t.pos.SessionID != "" && (t.session.PreOpened || !t.session.HasTurn) {
		t.session.PreOpened = false
		t.session.HasTurn = true
		t.session.SessionID = t.pos.SessionID
		_ = t.saveSession(ctx)
	}
	t.observeFolderWorkspace(ctx, receipt.FolderWorkspace)
	snapshot := dispatch.Snapshot{Position: t.pos}
	obs := t.observer(ctx, !rejoined)
	if err := t.checkpoint(ctx, snapshot, nil); err != nil {
		return runtime.Outcome{Status: t.statusFor(ctx)}, err
	}
	stopSteer := t.startSteering(ctx, t.pos, nil)
	stopMCPRefresh := t.startMCPTokenRefresh(ctx, t.pos)
	out, err := dispatch.FollowSnapshot(ctx, t.runner, receipt, snapshot, obs)
	stopMCPRefresh()
	remaining := stopSteer()
	return t.finish(ctx, out, err, obs, remaining)
}

func (t *run) startRequest(ctx context.Context, in runtime.Input) (runner.StartRequest, error) {
	credential := t.credential(ctx)
	req := runner.StartRequest{
		RequestID:         newID(),
		TaskID:            t.pos.TaskID,
		AttemptID:         t.pos.AttemptID,
		AttemptEpoch:      t.pos.Epoch,
		HarnessCredential: &credential,
		Model:             t.model.ModelID,
		ReasoningEffort:   firstNonEmpty(t.cfg.ReasoningEffort, t.model.ReasoningEffort),
		RequiredHarness:   t.harness,
		// One launch is one turn in this protocol revision.
		Limits: runner.ExecutionLimits{MaxTurns: 1, MaxDurationSeconds: t.cfg.MaxDurationSeconds},
	}
	if repo := t.cfg.Repository; repo != nil {
		switch {
		case repo.Source == nil:
			return req, errors.New("a repository attempt needs its clone source to start")
		case strings.TrimSpace(repo.RepositoryID) == "" || len(repo.BaseCommit) != 40:
			return req, errors.New("a repository attempt needs a repository id and a 40-hex base commit")
		}
		req.RepositoryID, req.EnvironmentID, req.BaseCommit = strings.TrimSpace(repo.RepositoryID), repo.EnvironmentID, repo.BaseCommit
		req.Repository, req.ExportGitResult, req.CommitMessage = repo.Source, true, repo.CommitMessage
		req.Artifacts = append([]runner.ArtifactSpec(nil), repo.Artifacts...)
		req.RequiredCapabilities, req.RequiredToolchains, req.RequiredEnvironment = repo.RequiredCapabilities, repo.RequiredToolchains, repo.RequiredEnvironment
		req.Verification = repo.Verification
		// Unattended work: the harness's own permission mode decides, as no
		// one is there to answer. A question it asks still parks the turn.
	} else if t.cfg.FolderWorkspace != nil {
		fw := *t.cfg.FolderWorkspace
		fw.AdditionalFolderIDs = append([]string(nil), fw.AdditionalFolderIDs...)
		if strings.TrimSpace(fw.WorkspaceKey) == "" {
			fw.WorkspaceKey = t.pos.TaskID
		}
		req.FolderWorkspace = &fw
		req.SessionID = t.session.SessionID
		req.AskPermission = true
		if t.cfg.PermissionMode != "" {
			req.PermissionMode = t.cfg.PermissionMode
		}
		if len(t.cfg.DesiredConfigOptions) > 0 {
			req.DesiredConfigOptions = cloneStringMap(t.cfg.DesiredConfigOptions)
		}
	} else {
		req.WorkspaceID = t.workspaceID()
		req.SessionID = t.session.SessionID
		req.AskPermission = true
		if t.cfg.PermissionMode != "" {
			req.PermissionMode = t.cfg.PermissionMode
		}
		if len(t.cfg.DesiredConfigOptions) > 0 {
			req.DesiredConfigOptions = cloneStringMap(t.cfg.DesiredConfigOptions)
		}
	}
	approved, err := t.approvedInput()
	if err != nil {
		return req, err
	}
	req.ApprovedInput = approved
	req.SystemPrompt = systemPrompt(in.System, in.Messages)
	continuing := req.SessionID != "" && (t.session.hasPromptedTurn() || len(in.Messages) <= 1)
	req.Instructions = instructions(in.Messages, continuing, append(append([]string(nil), in.TurnSystem...), t.cfg.TurnInstructions...)...)
	if strings.TrimSpace(req.Instructions) == "" {
		return req, errors.New("the turn has nothing to ask the harness")
	}
	return req, nil
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (t *run) workspaceID() string {
	switch {
	case t.cfg.WorkspaceID != "":
		return identifier(t.cfg.WorkspaceID, "")
	case t.cfg.Workspace == WorkspaceEphemeral:
		return identifier("t-"+t.pos.AttemptID, "")
	}
	return t.pos.TaskID
}

// startFailed classifies a start that did not come back with a receipt: one
// that never reached the runner failed, and one that may have is unknown.
func (t *run) startFailed(ctx context.Context, err error) (runtime.Outcome, error) {
	var dial *net.OpError
	var request *url.Error
	var preflight *client.PreDispatchError
	var response *client.HTTPError
	isRequest := errors.As(err, &request)
	isGateway := errors.As(err, &response) && (response.StatusCode >= 500 || response.StatusCode == http.StatusRequestTimeout)
	switch {
	case t.entry.stopped() || ctx.Err() != nil:
		return t.finish(ctx, dispatch.Outcome{Position: t.pos}, err, nil, nil)
	case errors.As(err, &dial) && dial.Op == "dial", errors.As(err, &preflight) && (isRequest || isGateway):
		return runtime.Outcome{Status: runtime.StatusFailed}, dispatch.Describe("reaching the runner before dispatch", err)
	case isRequest || isGateway || errors.Is(err, client.ErrMutationReceiptUnavailable):
		return runtime.Outcome{Status: runtime.StatusFailed}, fmt.Errorf("%w: %w", ErrOutcomeUnknown, dispatch.Describe("starting the harness turn", err))
	}
	return runtime.Outcome{Status: runtime.StatusFailed}, dispatch.Describe("starting the harness turn", err)
}

// resume continues a parked turn with a person's decision, or rejoins one
// whose worker died. A decision is applied only to the park it answers: an
// attempt that has since finished, moved on or parked elsewhere is rejoined
// as it stands.
func (t *run) resume(ctx context.Context, res runtime.Resumption) (runtime.Outcome, error) {
	var st state
	if err := json.Unmarshal(res.State, &st); err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, fmt.Errorf("harness runtime: reading the turn's state: %w", err)
	}
	snapshot := st.Snapshot
	t.pos = snapshot.Position
	switch {
	case t.pos.AttemptID == "":
		return runtime.Outcome{Status: runtime.StatusFailed}, errors.New("harness runtime: the turn's state names no attempt")
	case st.Address != t.address:
		return runtime.Outcome{Status: runtime.StatusFailed}, fmt.Errorf("harness runtime: the turn's attempt runs on %s, and the plan now names %s", st.Address, t.address)
	case !st.Repository && t.session.TaskID == t.pos.TaskID && t.session.Epoch > t.pos.Epoch:
		return runtime.Outcome{Status: runtime.StatusFailed}, fmt.Errorf("%w: epoch %d, this turn's %d", ErrSuperseded, t.session.Epoch, t.pos.Epoch)
	}
	if err := t.sink.Aborted(ctx); err != nil {
		return t.abort(ctx, err)
	}
	d := res.Decision
	if d == nil || st.Park == nil || d.CallID != st.Park.CallID {
		obs := t.observer(ctx, false)
		obs.seedSubagents(snapshot.SubagentIDs())
		stopSteer := t.startSteering(ctx, t.pos, st.PendingSteers)
		stopMCPRefresh := t.startMCPTokenRefresh(ctx, t.pos)
		out, err := dispatch.RejoinSnapshot(ctx, t.runner, snapshot, obs)
		stopMCPRefresh()
		remaining := stopSteer()
		return t.finish(ctx, out, err, obs, remaining)
	}
	receipt, err := t.runner.Inspect(ctx, t.pos.AttemptID)
	if err != nil {
		return t.finish(ctx, dispatch.Outcome{Position: t.pos, Snapshot: snapshot}, dispatch.Describe("inspecting the parked attempt", err), t.observer(ctx, false), st.PendingSteers)
	}
	if receipt.Phase != runner.PhaseNeedsInput || !st.Park.answers(receipt) {
		obs := t.observer(ctx, false)
		obs.seedSubagents(snapshot.SubagentIDs())
		stopSteer := t.startSteering(ctx, t.pos, st.PendingSteers)
		stopMCPRefresh := t.startMCPTokenRefresh(ctx, t.pos)
		out, err := dispatch.RejoinSnapshot(ctx, t.runner, snapshot, obs)
		stopMCPRefresh()
		remaining := stopSteer()
		return t.finish(ctx, out, err, obs, remaining)
	}
	answer := dispatch.Answer{Resolution: strings.TrimSpace(d.Answer)}
	if receipt.Permission != nil {
		answer = dispatch.Answer{Allow: d.Approved, OptionID: strings.TrimSpace(d.OptionID), Resolution: strings.TrimSpace(d.Note)}
	}
	credential := t.credential(ctx)
	// The runner holds the approved input it was started with; a resume
	// sends none, which keeps it.
	req := dispatch.ResumeRequest(newID(), receipt, t.pos, answer, nil, &credential)
	obs := t.observer(ctx, true)
	obs.seedSubagents(snapshot.SubagentIDs())
	stopSteer := t.startSteering(ctx, t.pos, st.PendingSteers)
	stopMCPRefresh := t.startMCPTokenRefresh(ctx, t.pos)
	out, err := dispatch.ResumeSnapshot(ctx, t.runner, req, snapshot, obs)
	stopMCPRefresh()
	remaining := stopSteer()
	return t.finish(ctx, out, err, obs, remaining)
}

// finish maps what the follow came to onto an Outcome.
func (t *run) finish(ctx context.Context, out dispatch.Outcome, err error, obs *observer, remainingSteers []pendingSteer) (runtime.Outcome, error) {
	if out.Position.AttemptID != "" {
		t.pos = out.Position
	}
	t.observeSession(ctx, out.Position)
	t.observeFolderWorkspace(ctx, out.Receipt.FolderWorkspace)
	usage := usageOf(out.Snapshot.Usage)
	if err != nil {
		status := t.statusFor(ctx)
		switch out.Receipt.Phase {
		case runner.PhaseCancelled:
			status = runtime.StatusCanceled
		case runner.PhaseFailed:
			status = runtime.StatusFailed
		}
		// A turn stopped, or out of time, ends for good, and so does its
		// attempt.
		stopped := t.entry.stopped() || errors.Is(ctx.Err(), context.DeadlineExceeded)
		if stopped && !out.Terminal() {
			if cerr := t.cancel(); cerr != nil {
				err = fmt.Errorf("%w; stopping it on the edge: %w", err, cerr)
			}
			status = runtime.StatusCanceled
		}
		// A worker that is shutting down or lost its lease leaves the
		// attempt as it is, for whoever takes the turn next.
		if obs != nil && (stopped || status == runtime.StatusFailed || out.Terminal()) {
			unfinished := obs.finishOpenTools()
			if status == runtime.StatusFailed && t.pos.AttemptID != "" && (!out.Terminal() || unfinished) {
				err = fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
			}
		}
		return runtime.Outcome{Status: status, Usage: usage}, err
	}
	if obs != nil && obs.err != nil {
		return runtime.Outcome{Status: t.statusFor(ctx), Usage: usage}, obs.err
	}

	if parked := out.Parked; parked != nil {
		if err := obs.flush(); err != nil {
			return runtime.Outcome{Status: t.statusFor(ctx), Usage: usage}, err
		}
		p := &runtime.Parked{}
		pk := &park{}
		if q := parked.Permission; q != nil {
			pk.Kind, pk.ID, pk.CallID = assistant.RequestApproval, q.ID, q.ID
			p.Prompt = fmt.Sprintf("The harness asks to use %s.", q.Tool)
			payload := map[string]any{"tool": q.Tool, "input": q.Input}
			if len(q.Options) > 0 {
				payload["options"] = q.Options
			}
			p.Payload, _ = json.Marshal(payload)
		} else {
			q := parked.Question
			pk.Kind, pk.ID, pk.CallID = assistant.RequestInput, q.ID, q.ID
			if pk.CallID == "" {
				// The engine files the request under the call id; a question
				// without one is named by where it was asked.
				pk.CallID = fmt.Sprintf("question-%d", out.Snapshot.Position.Cursor)
			}
			p.Prompt = q.Text
			p.Payload, _ = json.Marshal(map[string]any{"question": q.Text, "questions": q.Questions})
		}
		p.Kind, p.CallID = pk.Kind, pk.CallID
		raw, err := t.stateWithSteers(out.Snapshot, pk, remainingSteers)
		if err != nil {
			return runtime.Outcome{Status: runtime.StatusFailed, Usage: usage}, fmt.Errorf("recording the turn's resume state: %w", err)
		}
		p.State = raw
		return runtime.Outcome{Status: runtime.StatusParked, Usage: usage, Parked: p}, nil
	}

	final := out.Summary.Final
	if t.cfg.Repository == nil && t.cfg.StoreOutputImage != nil && len(out.Receipt.Artifacts) > 0 {
		final = t.importReplyMedia(ctx, out.Position.AttemptID, out.Receipt.Artifacts, final)
	}
	var duration time.Duration
	if obs != nil {
		duration = obs.duration
	}
	if err := t.sink.AssistantMessage(ctx, runtime.AssistantMessage{
		Content: final, Phase: assistant.PhaseFinal, Model: t.model.Model, Duration: duration,
	}); err != nil {
		return runtime.Outcome{Status: t.statusFor(ctx), Usage: usage}, err
	}
	completed := runtime.Outcome{Status: runtime.StatusCompleted, Final: final, Usage: usage}
	if repo := t.cfg.Repository; repo != nil {
		completed.Result, err = json.Marshal(Result{
			TaskID: out.Position.TaskID, AttemptID: out.Position.AttemptID, Epoch: out.Position.Epoch,
			RepositoryID: repo.RepositoryID, BaseCommit: repo.BaseCommit,
			Artifacts: out.Receipt.Artifacts, Final: final,
			EdgeKind: t.cfg.Edge.Kind, Edge: t.cfg.Edge.Edge, Harness: t.cfg.Edge.Harness, RunnerID: t.cfg.Edge.RunnerID,
		})
		if err != nil {
			return runtime.Outcome{Status: runtime.StatusFailed, Usage: usage}, err
		}
	}
	return completed, nil
}

// abort ends a turn before following it. When the turn was stopped (by a
// person or its deadline) and an attempt is known, it cancels that attempt on
// the edge; a worker shutting down or losing its lease (or a transient sink
// error on an unstopped turn) leaves the attempt running for its next owner.
func (t *run) abort(ctx context.Context, err error) (runtime.Outcome, error) {
	stopped := t.entry.stopped() || errors.Is(ctx.Err(), context.DeadlineExceeded)
	if stopped && t.pos.AttemptID != "" {
		if cerr := t.cancel(); cerr != nil {
			return runtime.Outcome{Status: runtime.StatusCanceled}, fmt.Errorf("%w; stopping it on the edge: %w", err, cerr)
		}
		return runtime.Outcome{Status: runtime.StatusCanceled}, err
	}
	return runtime.Outcome{Status: t.statusFor(ctx)}, err
}

// cancel stops the attempt on the edge and waits to see it stopped.
func (t *run) cancel() error {
	if t.pos.AttemptID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), t.r.opts.CancelTimeout)
	defer cancel()
	_, err := dispatch.Cancel(ctx, t.runner, runner.CancelRequest{
		RequestID: newID(), TaskID: t.pos.TaskID, AttemptID: t.pos.AttemptID, AttemptEpoch: t.pos.Epoch,
	})
	return err
}

// statusFor is how a turn that could not go on ended: stopped, when its
// context says so, else failed.
func (t *run) statusFor(ctx context.Context) runtime.Status {
	if ctx.Err() != nil || t.entry.stopped() {
		return runtime.StatusCanceled
	}
	return runtime.StatusFailed
}

// failed ends a turn that could not reach its attempt.
func (t *run) failed(ctx context.Context, err error) (runtime.Outcome, error) {
	return runtime.Outcome{Status: t.statusFor(ctx)}, err
}

// credential is the harness login and what it brings, built per dispatch and
// never kept.
func (t *run) credential(ctx context.Context) runner.HarnessCredential {
	return runner.HarnessCredential{
		Kind: string(t.kind), Value: t.model.APIKey,
		Environment: append([]runner.EnvironmentVariable(nil), t.cfg.Environment...),
		MCPServers:  t.mcpServers(ctx),
	}
}

// RemoteMCPToolsCapability is what a runner that pre-approves only the
// tools an MCP server names (MCPServer.AllowedTools) advertises among its
// verification capabilities.
const RemoteMCPToolsCapability = "remote-mcp-tools-v1"

// capabilities returns the runner's advertised capabilities, caching only a
// successful response for this run so transient lookup errors are never cached.
func (t *run) capabilities(ctx context.Context) (runner.Capabilities, bool, error) {
	t.capsMu.Lock()
	if t.capsChecked {
		got := *t.caps
		t.capsMu.Unlock()
		return got, true, nil
	}
	t.capsMu.Unlock()
	caps, ok := t.runner.(Capabilities)
	if !ok {
		return runner.Capabilities{}, false, nil
	}
	got, err := caps.Capabilities(ctx)
	if err != nil {
		return runner.Capabilities{}, true, err
	}
	t.capsMu.Lock()
	t.caps = &got
	t.capsChecked = true
	t.capsMu.Unlock()
	return got, true, nil
}

// mcpServers is the MCP servers a dispatch carries. A server that
// pre-approves only some of its tools goes to a runner that says it honours
// that, and to no other: an older runner refuses the field, and would
// pre-approve every tool of the server if it did not. The turn runs without
// the server rather than fail.
func (t *run) mcpServers(ctx context.Context) []runner.MCPServer {
	servers := append([]runner.MCPServer(nil), t.cfg.MCPServers...)
	if len(servers) > 0 && t.cfg.RefreshMCPTokens != nil {
		if refreshed, expiresAt, err := t.cfg.RefreshMCPTokens(ctx); err == nil && len(refreshed) > 0 {
			for i := range servers {
				if tok := strings.TrimSpace(refreshed[servers[i].Name]); tok != "" {
					servers[i].Token = tok
				}
			}
			t.setMCPTokenExpiresAt(expiresAt)
		}
	}
	scoped := false
	for _, server := range servers {
		scoped = scoped || len(server.AllowedTools) > 0
	}
	if !scoped {
		return servers
	}
	got, ok, err := t.capabilities(ctx)
	honoured := ok && err == nil && slices.Contains(got.Verification, RemoteMCPToolsCapability)
	out := make([]runner.MCPServer, 0, len(servers))
	for _, server := range servers {
		if len(server.AllowedTools) > 0 && !honoured {
			continue
		}
		out = append(out, server)
	}
	return out
}

func (t *run) setPendingSteers(pending []pendingSteer) {
	t.pendingSteersMu.Lock()
	t.pendingSteers = append([]pendingSteer(nil), pending...)
	t.pendingSteersMu.Unlock()
}

func (t *run) snapshotPendingSteers() []pendingSteer {
	t.pendingSteersMu.Lock()
	defer t.pendingSteersMu.Unlock()
	if len(t.pendingSteers) == 0 {
		return nil
	}
	return append([]pendingSteer(nil), t.pendingSteers...)
}

// supportsSteer reports whether the runner advertises runner.SteerCapability.
// Errors are not cached so a transient disconnect does not permanently disable steering.
func (t *run) supportsSteer(ctx context.Context) (bool, error) {
	t.steerMu.Lock()
	if t.steer != nil {
		v := *t.steer
		t.steerMu.Unlock()
		return v, nil
	}
	t.steerMu.Unlock()

	caps, ok := t.runner.(Capabilities)
	if !ok {
		supported := false
		t.steerMu.Lock()
		t.steer = &supported
		t.steerMu.Unlock()
		return false, nil
	}
	got, err := caps.Capabilities(ctx)
	if err != nil {
		return false, err
	}
	supported := slices.Contains(got.Verification, runner.SteerCapability)
	t.steerMu.Lock()
	t.steer = &supported
	t.steerMu.Unlock()
	return supported, nil
}

// approvedInput is the envelope the runner requires on every start: the
// repository's own, or provenance naming the turn.
func (t *run) approvedInput() (json.RawMessage, error) {
	if repo := t.cfg.Repository; repo != nil && len(repo.ApprovedInput) > 0 {
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(repo.ApprovedInput, &envelope); err != nil || len(envelope) == 0 {
			return nil, errors.New("a repository attempt's approved input must be a non-empty JSON object")
		}
		return repo.ApprovedInput, nil
	}
	provenance := map[string]any{}
	for k, v := range t.cfg.Provenance {
		provenance[k] = v
	}
	scope := t.turn.Scope
	provenance["cluster"], provenance["ownerKind"], provenance["owner"], provenance["ownerUID"] = scope.Cluster, scope.OwnerKind, scope.Owner, scope.OwnerUID
	provenance["sessionID"], provenance["turnID"], provenance["dispatcher"] = t.turn.SessionID, t.turn.TurnID, "assistant"
	if t.turn.Actor != "" {
		provenance["actor"] = t.turn.Actor
	}
	return json.Marshal(map[string]any{"provenance": provenance})
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
