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

package github

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/sdk/code"
	"github.com/railgrid/railgrid/pkg/addons/sdk/infrastructure"
	"github.com/railgrid/railgrid/pkg/addons/sdk/sandbox"
)

func TestSandboxExportBundlePassesGitHubSnapshotVerify(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}

	root := t.TempDir()
	baseDir := filepath.Join(root, "base")
	seedDir := filepath.Join(root, "seed")
	remoteRoot := filepath.Join(root, "remotes")
	bareRemote := filepath.Join(remoteRoot, "widget.git")
	poisonHome := filepath.Join(root, "poison-home")
	sentinel := filepath.Join(root, "poison-executed")
	hooksDir := filepath.Join(poisonHome, "hooks")
	for _, d := range []string{baseDir, seedDir, bareRemote, hooksDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Poison HOME/.gitconfig so any unisolated git call triggers the sentinel
	// or writes non-canonical commit metadata/signatures.
	poisonCfg := "[core]\n\thooksPath = " + hooksDir + "\n" +
		"[commit]\n\tgpgsign = true\n" +
		"[i18n]\n\tcommitEncoding = latin1\n" +
		"[init]\n\ttemplateDir = " + filepath.Join(poisonHome, "tmpl") + "\n" +
		"[user]\n\tname = Poisoned\n\temail = poisoned@evil.example\n"
	if err := os.WriteFile(filepath.Join(poisonHome, ".gitconfig"), []byte(poisonCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{"pre-commit", "commit-msg", "post-commit", "post-checkout"} {
		body := "#!/bin/sh\ntouch " + sentinel + "\nexit 1\n"
		if err := os.WriteFile(filepath.Join(hooksDir, hook), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + root,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=Dev Author",
			"GIT_AUTHOR_EMAIL=dev@example.com",
			"GIT_COMMITTER_NAME=Dev Author",
			"GIT_COMMITTER_EMAIL=dev@example.com",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// Seed a bare remote served over local git http-backend.
	runGit(bareRemote, "init", "--bare", "-q")
	runGit(seedDir, "init", "-q")
	if err := os.WriteFile(filepath.Join(seedDir, "hello.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(seedDir, "add", "hello.txt")
	runGit(seedDir, "commit", "-q", "-m", "initial commit")
	baseSHA := runGit(seedDir, "rev-parse", "HEAD")
	runGit(seedDir, "remote", "add", "origin", bareRemote)
	runGit(seedDir, "push", "-q", "origin", baseSHA+":refs/heads/main")

	gitSrv := httptest.NewServer(&cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + remoteRoot, "GIT_HTTP_EXPORT_ALL=1"},
	})
	t.Cleanup(gitSrv.Close)

	// Serve fake code mint-clone-token and real sh-executing infrastructure /exec.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/code.railgrid.ai/v1alpha1/repositories/widget/mint-clone-token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": code.CloneToken{
					RemoteURL: gitSrv.URL + "/widget.git",
				},
			})
		case "/apis/infrastructure.railgrid.ai/v1alpha1/instances/sbx-contract/exec":
			var req infrastructure.ExecRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode exec request: %v", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			cmd := exec.CommandContext(r.Context(), req.Argv[0], req.Argv[1:]...)
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + poisonHome,
				"LANG=C",
			}
			cmd.Stdin = strings.NewReader(req.Stdin)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			runErr := cmd.Run()
			exit := int32(0)
			state := infrastructure.ExecStateSucceeded
			if runErr != nil {
				state = infrastructure.ExecStateFailed
				if ee, ok := runErr.(*exec.ExitError); ok {
					exit = int32(ee.ExitCode())
				} else {
					exit = 1
				}
			}
			_ = json.NewEncoder(w).Encode(infrastructure.ExecResult{
				State:    state,
				ExitCode: &exit,
				Stdout:   stdout.String(),
				Stderr:   stderr.String(),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	repo := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": code.Group + "/" + code.Version,
			"kind":       "Repository",
			"metadata":   map[string]any{"name": "widget", "uid": "repo-uid-1"},
			"spec": map[string]any{
				"connectionRef": "github-conn",
				"owner":         "acme",
				"name":          "widget",
				"defaultBranch": "main",
			},
			"status": map[string]any{"repoID": "42"},
		},
	}
	conn := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": code.Group + "/" + code.Version,
			"kind":       "Connection",
			"metadata":   map[string]any{"name": "github-conn", "uid": "conn-uid-1"},
			"spec":       map[string]any{"provider": "github", "owner": "acme"},
		},
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		infrastructure.Instances: "InstanceList",
		code.Repositories:        "RepositoryList",
		code.Connections:         "ConnectionList",
	}, repo, conn)
	cfg := &rest.Config{Host: srv.URL}
	infra, err := infrastructure.NewWithDynamic(cfg, dyn)
	if err != nil {
		t.Fatal(err)
	}
	codeClient, err := code.NewWithDynamic(cfg, dyn)
	if err != nil {
		t.Fatal(err)
	}
	sbxClient := sandbox.NewWithClients(infra, codeClient)
	sbx := &sandbox.Sandbox{Name: "sbx-contract", Component: infrastructure.ComponentWorkspace, Ready: true}

	// Real CheckoutRef via checkoutScript against local git http-backend.
	co, err := sbxClient.CheckoutRef(context.Background(), sbx, "widget", "main", sandbox.CheckoutOptions{
		BaseDir: baseDir,
		RunID:   "contract-1",
	})
	if err != nil {
		t.Fatalf("CheckoutRef failed: %v", err)
	}

	// Make a messy developer commit and tamper with local .git/config.
	if err := os.WriteFile(filepath.Join(co.Dir, "hello.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(co.Dir, "add", "hello.txt")
	runGit(co.Dir, "commit", "-q", "-m", "wip: non-canonical commit message")
	wantTree := runGit(co.Dir, "rev-parse", "HEAD^{tree}")

	runGit(co.Dir, "config", "core.hooksPath", hooksDir)
	runGit(co.Dir, "config", "commit.gpgsign", "true")
	runGit(co.Dir, "config", "i18n.commitEncoding", "latin1")
	runGit(co.Dir, "config", "user.name", "Attacker")
	runGit(co.Dir, "config", "user.email", "attacker@evil.example")

	// Prepare verifier bare repo containing baseSHA.
	verifyDir := filepath.Join(root, "verify.git")
	if err := os.MkdirAll(verifyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(verifyDir, "init", "--bare", "-q")
	runGit(verifyDir, "fetch", "-q", bareRemote, baseSHA)

	for _, tc := range []struct {
		name    string
		message string
	}{
		{name: "canonical default message", message: ""},
		{name: "custom coordinator subject", message: "ENG-42: apply patch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				exported *sandbox.BundleExport
				err      error
			)
			if tc.message == "" {
				exported, err = sbxClient.ExportBundle(context.Background(), sbx, co, baseSHA)
			} else {
				exported, err = sbxClient.ExportBundleWithOptions(context.Background(), sbx, co, baseSHA, sandbox.ExportBundleOptions{
					Message: tc.message,
				})
			}
			if err != nil {
				t.Fatalf("ExportBundle failed: %v", err)
			}
			if exported.BaseCommit != baseSHA {
				t.Fatalf("BaseCommit = %q, want %q", exported.BaseCommit, baseSHA)
			}
			if exported.Tree != wantTree {
				t.Fatalf("Tree = %q, want %q", exported.Tree, wantTree)
			}
			if exported.Commit == baseSHA {
				t.Fatalf("Commit must differ from BaseCommit %q", baseSHA)
			}

			snap := backend.Snapshot{
				BaseCommit: exported.BaseCommit,
				Commit:     exported.Commit,
				Tree:       exported.Tree,
				Bundle:     exported.Bundle,
				Message:    tc.message,
			}
			if err := (&snapshotGit{dir: verifyDir}).verify(context.Background(), snap); err != nil {
				t.Fatalf("github snapshot verify rejected ExportBundle output: %v", err)
			}

			// Mismatched subject must still be rejected by github verifier.
			badSnap := snap
			badSnap.Message = "ENG-999: wrong subject"
			if err := (&snapshotGit{dir: verifyDir}).verify(context.Background(), badSnap); err == nil {
				t.Fatal("github snapshot verify accepted mismatched subject")
			}

			// Temporary refs/heads/runner-result must not linger in checkoutDir.
			checkRef := exec.Command("git", "-C", co.Dir, "show-ref", "--verify", "--quiet", "refs/heads/runner-result")
			if err := checkRef.Run(); err == nil {
				t.Fatal("temporary refs/heads/runner-result leaked in checkout repo")
			}
		})
	}

	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("poisoned .gitconfig or local hook executed")
	}
}
