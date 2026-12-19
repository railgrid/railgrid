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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
)

// fullRunner is a fakeRunner with the rest of the client: capabilities
// and input staging.
type fullRunner struct {
	*fakeRunner
	caps   runner.Capabilities
	staged map[string][]client.InputUpload
}

func (f *fullRunner) Capabilities(context.Context) (runner.Capabilities, error) { return f.caps, nil }

func (f *fullRunner) StageInputs(_ context.Context, attemptID string, uploads []client.InputUpload) error {
	f.staged[attemptID] = append(f.staged[attemptID], uploads...)
	return nil
}

func fullRuntime(f *fullRunner) *Runtime {
	return New(Options{NewRunner: func(Config) (dispatch.Runner, error) { return f, nil }, CancelTimeout: 5 * time.Second})
}

func repositoryConfig() Config {
	cfg := config()
	cfg.Repository = &Repository{
		RepositoryID: "repo-1", BaseCommit: strings.Repeat("a", 40),
		Source:    &runner.RepositorySource{RemoteURL: "https://example.com/r.git", Token: "clone-token"},
		Artifacts: []runner.ArtifactSpec{{Name: "report", Path: "artifacts/report.md", CollectOnCompletion: true}},
	}
	return cfg
}

func TestRepositoryArtifactsNeedARunnerThatCollectsThem(t *testing.T) {
	unknown := &runner.Error{Code: runner.ErrorUnavailable, Message: "attempt not found"}
	f := &fullRunner{fakeRunner: &fakeRunner{inspectErr: unknown, receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted},
		events: []runner.Event{event(1, runner.EventCompleted, "", "")}}, staged: map[string][]client.InputUpload{}}
	in := input("fix it", nil)
	in.Config = repositoryConfig()
	if _, err := fullRuntime(f).Start(context.Background(), turnOf("t1"), in, &sink{}); err == nil || !strings.Contains(err.Error(), CompletionArtifactsCapability) {
		t.Fatalf("an old runner took a repository attempt with artifacts: %v", err)
	}
	if len(f.starts) != 0 {
		t.Fatal("dispatched to a runner that cannot collect the artifacts")
	}
	// A runner without the capability check at all is refused too.
	plain := &fakeRunner{inspectErr: unknown, receipt: f.receipt}
	if _, err := newRuntime(plain).Start(context.Background(), turnOf("t1"), in, &sink{}); err == nil || len(plain.starts) != 0 {
		t.Fatalf("dispatched without asking: %v", err)
	}

	f.caps.Verification = []string{CompletionArtifactsCapability}
	f.inspectErr = unknown
	out, err := fullRuntime(f).Start(context.Background(), turnOf("t1"), in, &sink{})
	if err != nil || out.Status != runtime.StatusCompleted || len(f.starts) != 1 || len(f.starts[0].Artifacts) != 1 {
		t.Fatalf("start: %v %s, starts %+v", err, out.Status, f.starts)
	}
	var result Result
	if err := json.Unmarshal(out.Result, &result); err != nil || result.Edge != "build-1" || result.Harness != "claude" {
		t.Fatalf("the result does not name its runner: %s", out.Result)
	}
}

func TestInputFilesAreStagedBeforeTheStart(t *testing.T) {
	f := &fullRunner{fakeRunner: &fakeRunner{receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted}}, staged: map[string][]client.InputUpload{}}
	data := []byte("# notes\n")
	sum := sha256.Sum256(data)
	file := InputFile{Reference: runner.InputFile{ID: "input-1", Name: "notes.md", MediaType: "text/markdown", Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: int64(len(data))}, Data: data}
	cfg := config()
	cfg.InputFiles = []InputFile{file}
	in := input("read the notes", nil)
	in.Config = cfg
	if _, err := fullRuntime(f).Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil {
		t.Fatal(err)
	}
	if len(f.starts) != 1 || len(f.starts[0].InputFiles) != 1 || f.starts[0].InputFiles[0].ID != "input-1" {
		t.Fatalf("start %+v", f.starts)
	}
	if got := f.staged["t1"]; len(got) != 1 || string(got[0].Data) != string(data) {
		t.Fatalf("staged %+v", got)
	}
	raw, _ := json.Marshal(f.starts[0])
	if strings.Contains(string(raw), "# notes") {
		t.Fatal("a file's bytes went into the start")
	}

	// Bytes that are not the manifest's are not staged.
	f2 := &fullRunner{fakeRunner: &fakeRunner{receipt: f.receipt}, staged: map[string][]client.InputUpload{}}
	bad := file
	bad.Data = []byte("# other\n")
	cfg.InputFiles = []InputFile{bad}
	in.Config = cfg
	if _, err := fullRuntime(f2).Start(context.Background(), turnOf("t1"), in, &sink{}); err == nil || len(f2.starts) != 0 || len(f2.staged) != 0 {
		t.Fatalf("staged bytes that are not the manifest's: %v", err)
	}

	// Lazy LoadInputFiles runs on Start (preflight) and not on Resume.
	var loaded int
	f3 := &fullRunner{fakeRunner: &fakeRunner{receipt: runner.Receipt{AttemptID: "t2", AttemptEpoch: 1, Phase: runner.PhaseCompleted}}, staged: map[string][]client.InputUpload{}}
	cfgLazy := config()
	cfgLazy.LoadInputFiles = func(context.Context) ([]InputFile, error) {
		loaded++
		return []InputFile{file}, nil
	}
	inLazy := input("read lazy", nil)
	inLazy.Config = cfgLazy
	startSink := &sink{}
	if _, err := fullRuntime(f3).Start(context.Background(), turnOf("t2"), inLazy, startSink); err != nil {
		t.Fatal(err)
	}
	if loaded != 1 || len(f3.staged["t2"]) != 1 {
		t.Fatalf("lazy LoadInputFiles Start: loaded=%d staged=%d", loaded, len(f3.staged["t2"]))
	}
	f4 := &fullRunner{fakeRunner: &fakeRunner{receipt: runner.Receipt{AttemptID: "t2", AttemptEpoch: 1, Phase: runner.PhaseCompleted}, events: []runner.Event{event(1, runner.EventCompleted, "", "")}}, staged: map[string][]client.InputUpload{}}
	rawState, _ := json.Marshal(state{Address: "c1/build-1/claude", Snapshot: dispatch.Snapshot{Position: dispatch.Position{AttemptID: "t2", Epoch: 1, Cursor: 0}, State: json.RawMessage(`{"version":1}`)}})
	resum := resumption(rawState, nil, startSink.lastSession())
	resum.Input.Config = cfgLazy
	if _, err := fullRuntime(f4).Resume(context.Background(), turnOf("t2"), resum, &sink{}); err != nil {
		t.Fatal(err)
	}
	if loaded != 1 {
		t.Fatalf("lazy LoadInputFiles should not run on Resume: loaded=%d", loaded)
	}
}

// A server that pre-approves only some of its tools goes to a runner that
// says it honours that, and to no other: a runner from before the field
// would refuse the request, or pre-approve every tool of the server.
func TestToolScopedMCPServersNeedARunnerThatScopesThem(t *testing.T) {
	servers := []runner.MCPServer{
		{Name: "agent", URL: "https://hub.example/agent", Token: "tok"},
		{Name: "workspace", URL: "https://hub.example/workspace", Token: "tok", AllowedTools: []string{"skills_search", "skills_read"}},
	}
	names := func(req runner.StartRequest) string {
		var out []string
		for _, server := range req.HarnessCredential.MCPServers {
			out = append(out, server.Name)
		}
		return strings.Join(out, ",")
	}
	completed := func() *fakeRunner {
		return &fakeRunner{receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
			events: []runner.Event{event(1, runner.EventCompleted, "", "")}}
	}
	in := input("fix it", nil)
	cfg := config()
	cfg.MCPServers = servers
	in.Config = cfg

	// A runner that does not say: the self-gating server alone.
	old := &fullRunner{fakeRunner: completed(), staged: map[string][]client.InputUpload{}}
	if _, err := fullRuntime(old).Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil || len(old.starts) != 1 || names(old.starts[0]) != "agent" {
		t.Fatalf("an old runner: %v, servers %+v", err, old.starts)
	}
	// A connection that cannot ask is treated the same.
	plain := completed()
	if _, err := newRuntime(plain).Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil || len(plain.starts) != 1 || names(plain.starts[0]) != "agent" {
		t.Fatalf("a runner that cannot be asked: %v, servers %+v", err, plain.starts)
	}
	// A runner that honours it: both, with the tools named.
	current := &fullRunner{fakeRunner: completed(), staged: map[string][]client.InputUpload{}, caps: runner.Capabilities{Verification: []string{RemoteMCPToolsCapability}}}
	if _, err := fullRuntime(current).Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil || len(current.starts) != 1 || names(current.starts[0]) != "agent,workspace" {
		t.Fatalf("a current runner: %v, servers %+v", err, current.starts)
	}
	if tools := current.starts[0].HarnessCredential.MCPServers[1].AllowedTools; strings.Join(tools, ",") != "skills_search,skills_read" {
		t.Fatalf("the workspace server's pre-approved tools = %v", tools)
	}
}

func TestPermissionModeSentForConversationalTurnsOnly(t *testing.T) {
	completed := func() *fakeRunner {
		return &fakeRunner{receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
			events: []runner.Event{event(1, runner.EventCompleted, "", "")}}
	}

	// Sent unconditionally on conversational turns (with Capabilities interface).
	withCaps := &fullRunner{fakeRunner: completed(), staged: map[string][]client.InputUpload{}}
	in := input("fix it", nil)
	cfg := config()
	cfg.PermissionMode = runner.PermissionModeDefault
	in.Config = cfg
	if _, err := fullRuntime(withCaps).Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil {
		t.Fatalf("runner with capabilities failed: %v", err)
	}
	if len(withCaps.starts) != 1 || withCaps.starts[0].PermissionMode != runner.PermissionModeDefault || !withCaps.starts[0].AskPermission {
		t.Fatalf("runner start = %+v, want PermissionMode=%q and AskPermission=true", withCaps.starts, runner.PermissionModeDefault)
	}

	// Sent unconditionally even when the runner connection does not implement Capabilities.
	plain := completed()
	if _, err := newRuntime(plain).Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil {
		t.Fatalf("plain runner failed: %v", err)
	}
	if len(plain.starts) != 1 || plain.starts[0].PermissionMode != runner.PermissionModeDefault || !plain.starts[0].AskPermission {
		t.Fatalf("plain runner start = %+v, want PermissionMode=%q and AskPermission=true", plain.starts, runner.PermissionModeDefault)
	}

	// Repository run: always leaves PermissionMode empty even when configured.
	repoRunner := &fullRunner{fakeRunner: &fakeRunner{
		inspectErr: &runner.Error{Code: runner.ErrorUnavailable, Message: "attempt not found"},
		receipt:    runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted},
		events:     []runner.Event{event(1, runner.EventCompleted, "", "")},
	}, staged: map[string][]client.InputUpload{}, caps: runner.Capabilities{Verification: []string{CompletionArtifactsCapability}}}
	repoCfg := repositoryConfig()
	repoCfg.PermissionMode = runner.PermissionModeDefault
	repoIn := input("fix it", nil)
	repoIn.Config = repoCfg
	if _, err := fullRuntime(repoRunner).Start(context.Background(), turnOf("t1"), repoIn, &sink{}); err != nil {
		t.Fatalf("repo runner failed: %v", err)
	}
	if len(repoRunner.starts) != 1 || repoRunner.starts[0].PermissionMode != "" || repoRunner.starts[0].AskPermission {
		t.Fatalf("repo runner start = %+v, want empty PermissionMode and AskPermission=false", repoRunner.starts)
	}

	// Invalid PermissionMode fails before dispatch.
	badCfg := config()
	badCfg.PermissionMode = "yolo"
	badIn := input("fix it", nil)
	badIn.Config = badCfg
	badRunner := &fullRunner{fakeRunner: completed(), staged: map[string][]client.InputUpload{}}
	if _, err := fullRuntime(badRunner).Start(context.Background(), turnOf("t1"), badIn, &sink{}); err == nil || len(badRunner.starts) != 0 {
		t.Fatalf("invalid permissionMode = %v, starts = %d", err, len(badRunner.starts))
	}
}

func TestSystemPromptCapabilityGated(t *testing.T) {
	completed := func() *fakeRunner {
		return &fakeRunner{receipt: runner.Receipt{AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1"},
			events: []runner.Event{event(1, runner.EventCompleted, "", "")}}
	}
	in := input("fix it", nil)
	in.System = []string{"  Rule one.  ", "", "Rule two."}

	// Old runner without system-prompt-v1 keeps system text inside Instructions.
	old := &fullRunner{fakeRunner: completed(), staged: map[string][]client.InputUpload{}}
	if _, err := fullRuntime(old).Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil {
		t.Fatal(err)
	}
	if old.starts[0].SystemPrompt != "" || !strings.Contains(old.starts[0].Instructions, "[standing instructions]\nRule one.") {
		t.Fatalf("old runner start = %+v, want system inlined into Instructions", old.starts[0])
	}

	// Capable runner receives SystemPrompt separately without duplicating it in Instructions.
	current := &fullRunner{fakeRunner: completed(), staged: map[string][]client.InputUpload{}, caps: runner.Capabilities{Verification: []string{runner.SystemPromptCapability}}}
	if _, err := fullRuntime(current).Start(context.Background(), turnOf("t1"), in, &sink{}); err != nil {
		t.Fatal(err)
	}
	if current.starts[0].SystemPrompt != "Rule one.\n\nRule two." {
		t.Fatalf("SystemPrompt = %q, want %q", current.starts[0].SystemPrompt, "Rule one.\n\nRule two.")
	}
	if strings.Contains(current.starts[0].Instructions, "[standing instructions]") {
		t.Fatalf("Instructions duplicated standing instructions: %q", current.starts[0].Instructions)
	}
}
