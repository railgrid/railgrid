//go:build e2e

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

package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
)

// fakeCodingClaude is a Claude Code ACP adapter (`claude-agent-acp`) that
// changes the repository it is run in and leaves a report among its artifacts.
const fakeCodingClaude = `#!/bin/sh
if [ "$1" = "--version" ]; then echo "9.9.9"; exit 0; fi
s=11111111-2222-3333-4444-666666666666
while IFS= read -r line; do
  id=$(printf '%s\n' "$line" | sed -n 's/.*"id"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p')
  [ -n "$id" ] || continue
  case "$line" in
    *'"method":"initialize"'*|*'"method": "initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"resume":{},"options":{}}}}}\n' "$id"
      ;;
    *'"method":"session/new"'*|*'"method": "session/new"'*|*'"method":"session/resume"'*|*'"method": "session/resume"'*|*'"method":"session/load"'*|*'"method": "session/load"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"%s","configOptions":[{"id":"mode","category":"mode","currentValue":"acceptEdits","options":[{"value":"acceptEdits","name":"Accept Edits"},{"value":"bypassPermissions","name":"Bypass"}]}]}}\n' "$id" "$s"
      ;;
    *'"method":"session/set_config_option"'*|*'"method": "session/set_config_option"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"configOptions":[]}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*|*'"method": "session/prompt"'*)
      echo "changed by the fake harness" > CHANGED.md
      mkdir -p artifacts && echo "# what I did" > artifacts/report.md
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"%s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"changed it"}}}}\n' "$s"
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      ;;
    *)
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
  esac
done
`

// repositoryAttempt drives a repository attempt on the edge's runner the
// way a repository run of the agents add-on does: a fresh clone of an
// approved commit, the harness changing it, and the result exported as a
// bundle the add-on fetches through the harness verb and verifies
// (repository.Verify) before it would hand it to the code add-on. The
// publishing leg is the code add-on's snapshot verbs against a forge, which
// the fake GitHub (REST only, no git transport) cannot stand in for.
func repositoryAttempt(t *testing.T, remote *client.Client, bin string) {
	ctx := t.Context()
	if err := os.WriteFile(filepath.Join(bin, "claude-agent-acp"), []byte(fakeCodingClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	// The approved repository: one commit, cloned from a path the runner
	// reaches (the edge agent runs on this machine).
	source := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", source}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com", "GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(source, "README.md"), []byte("# app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "README.md")
	git("commit", "-q", "-m", "initial")
	base := git("rev-parse", "HEAD")

	attempt := "repo-e2e"
	receipt, err := remote.Start(ctx, runner.StartRequest{
		RequestID: "repo-start-1", TaskID: attempt, AttemptID: attempt, AttemptEpoch: 1,
		RepositoryID: "e2e-repo", BaseCommit: base, ExportGitResult: true,
		Repository:        &runner.RepositorySource{RemoteURL: source},
		Artifacts:         []runner.ArtifactSpec{{Name: "report", Path: "artifacts/report.md", CollectOnCompletion: true}},
		Instructions:      "Change the repository.",
		ApprovedInput:     json.RawMessage(`{"provenance":{"source":"e2e","run":"repository"}}`),
		HarnessCredential: &runner.HarnessCredential{Kind: "claude-apikey", Value: "not-a-real-key"},
		Limits:            runner.ExecutionLimits{MaxTurns: 1},
	})
	if err != nil {
		t.Fatalf("starting a repository attempt through the harness verb: %v", err)
	}
	deadline := time.Now().Add(eventually)
	for !receipt.Phase.IsTerminal() && time.Now().Before(deadline) {
		time.Sleep(poll)
		if receipt, err = remote.Inspect(ctx, attempt); err != nil {
			t.Fatalf("inspecting the repository attempt: %v", err)
		}
	}
	if receipt.Phase != runner.PhaseCompleted {
		t.Fatalf("the repository attempt ended %s: %+v", receipt.Phase, receipt)
	}

	// What the add-on does when the turn ends: fetch, held to the receipt,
	// and verify against the attempt and the approved base.
	out := harness.Result{TaskID: attempt, AttemptID: attempt, Epoch: 1, RepositoryID: "e2e-repo", BaseCommit: base, Artifacts: receipt.Artifacts}
	fetch := func(name string) []byte {
		t.Helper()
		for _, a := range receipt.Artifacts {
			if a.Name != name {
				continue
			}
			var buf bytes.Buffer
			if _, err := remote.Artifact(ctx, attempt, a.ID, &buf); err != nil {
				t.Fatalf("fetching %s: %v", name, err)
			}
			return buf.Bytes()
		}
		t.Fatalf("the receipt lists no %s: %+v", name, receipt.Artifacts)
		return nil
	}
	doc, bundle := fetch(agentsv1alpha1.ArtifactGitResult), fetch(agentsv1alpha1.ArtifactGitBundle)
	result, err := repository.Verify(out, base, doc, bundle, true)
	if err != nil {
		t.Fatalf("the runner's result does not verify: %v", err)
	}
	if result.NoChanges || result.Commit == "" || result.Commit == base || result.BundleSize != int64(len(bundle)) {
		t.Fatalf("result %+v", result)
	}
	// A tampered bundle is not this run's.
	if _, err := repository.Verify(out, base, doc, append(bytes.Clone(bundle), 0), true); err == nil {
		t.Fatal("a tampered bundle verified")
	}
	if report := fetch("report"); !strings.Contains(string(report), "what I did") {
		t.Fatalf("the declared artifact = %q", report)
	}

	// The bundle is the commit on top of the base, with the change in it.
	bundlePath := filepath.Join(t.TempDir(), "result.bundle")
	if err := os.WriteFile(bundlePath, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	git("fetch", "-q", bundlePath, "refs/heads/runner-result")
	if parent := git("rev-parse", result.Commit+"^"); parent != base {
		t.Fatalf("the snapshot's parent is %s, not the base %s", parent, base)
	}
	if changed := git("show", result.Commit+":CHANGED.md"); changed != "changed by the fake harness" {
		t.Fatalf("CHANGED.md = %q", changed)
	}
}
