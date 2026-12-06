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
}
