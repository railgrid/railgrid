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
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// fakeInspectingClaude is a Claude Code ACP adapter script that logs requests,
// reads every file referenced by `AppendInputFiles` from disk, checks PNG magic
// bytes for .png files, and returns the exact paths and contents in its answer.
const fakeInspectingClaude = `#!/bin/sh
if [ "$1" = "--version" ]; then echo "9.9.9"; exit 0; fi
exec python3 -u -c '
import json, os, re, sys

log_path = os.environ.get("FAKE_CLAUDE_LOG", "")
session_id = "11111111-2222-3333-4444-777777777777"

def emit(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    if log_path:
        with open(log_path, "a") as f:
            f.write(raw + "\n")
    mid = msg.get("id")
    method = msg.get("method")
    if method == "initialize":
        emit({"jsonrpc": "2.0", "id": mid, "result": {
            "protocolVersion": 1,
            "agentCapabilities": {"loadSession": True, "sessionCapabilities": {"resume": {}, "options": {}}}
        }})
    elif method in ("session/new", "session/resume", "session/load"):
        emit({"jsonrpc": "2.0", "id": mid, "result": {
            "sessionId": session_id,
            "configOptions": [{"id": "mode", "category": "mode", "currentValue": "bypassPermissions",
                               "options": [{"value": "acceptEdits", "name": "Accept Edits"}, {"value": "bypassPermissions", "name": "Bypass"}]}]
        }})
    elif method == "session/set_config_option":
        emit({"jsonrpc": "2.0", "id": mid, "result": {"configOptions": []}})
    elif method == "session/prompt":
        prompt_parts = msg.get("params", {}).get("prompt", [])
        text = "\n".join(p.get("text", "") for p in prompt_parts if p.get("type") == "text")
        lines = []
        for name, path in re.findall(r"-\s+\"([^\"]+)\"\s+at\s+\"([^\"]+)\"", text):
            try:
                with open(path, "rb") as f:
                    data = f.read()
                if name.endswith(".png"):
                    status = "PNG_OK" if data.startswith(b"\x89PNG\r\n\x1a\n") else "PNG_BAD"
                    lines.append(f"FILE name={name} path={path} status={status} size={len(data)}")
                else:
                    decoded = data.decode("utf-8", "replace")
                    lines.append(f"FILE name={name} path={path} content={decoded}")
            except Exception as e:
                lines.append(f"FILE name={name} path={path} error={e}")
        reply = "\n".join(lines) if lines else "NO_FILES_FOUND"
        emit({"jsonrpc": "2.0", "method": "session/update", "params": {
            "sessionId": session_id,
            "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": reply}}
        }})
        emit({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn"}})
    elif mid is not None:
        emit({"jsonrpc": "2.0", "id": mid, "result": {}})
'
`

func TestHarnessAgentAttachments(t *testing.T) {
	alice := as(t, "e2e-alice")
	ctx := t.Context()

	org := createOrganization(t, alice, "HarnessAtt")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team

	ai := coreAddonInstall(t, aiAddon, aiBinaryEnv, defaultAIBinary)
	edges := coreAddonInstall(t, edgesAddon, edgesBinaryEnv, defaultEdgesBinary)
	agents := coreAddonInstall(t, agentsAddon, agentsBinaryEnv, defaultAgentsBinary)

	coreAddonBind(t, alice, scope, teamCluster, aiAddon, "ai.providers.railgrid.ai")
	coreAddonBind(t, alice, scope, teamCluster, edgesAddon, edgesExport)
	coreAddonBind(t, alice, scope, teamCluster, agentsAddon, agentsExport)
	entry(t, alice, agentsWorkspace, false)

	ports, err := freePorts(1)
	if err != nil {
		t.Fatal(err)
	}
	public := fmt.Sprintf("http://127.0.0.1:%d", ports[0])
	ai.serve(t, aiAddon, "RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS=true")
	edges.serve(t, edgesAddon, "RAILGRID_HUB_EXTERNAL_URL="+hub.url)
	agents.serve(t, agentsAddon,
		"AGENTS_BLOB_DIR="+t.TempDir(),
		fmt.Sprintf("AGENTS_PUBLIC_ADDR=127.0.0.1:%d", ports[0]),
		"AGENTS_PUBLIC_URL="+public,
		"AGENTS_INBOUND_KEY=e2e-att",
	)

	ws := alice.cluster(t, teamCluster)
	kube := alice.kube(t, teamCluster)
	httpClient := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec // self-signed e2e hub cert
	}

	verb := func(t *testing.T, method, path string, body any) (int, []byte) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rd = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, method, hub.url+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+alice.token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}

	chat := func(t *testing.T, agentName, name string, input any, out any) {
		t.Helper()
		code, raw := verb(t, http.MethodPost, "/clusters/"+teamCluster+agentsAPI+"/agents/"+agentName+"/"+name, map[string]any{"input": input})
		var env struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || code != http.StatusOK {
			t.Fatalf("the %s verb on %s: %d %s", name, agentName, code, raw)
		}
		if out != nil {
			if err := json.Unmarshal(env.Result, out); err != nil {
				t.Fatalf("decoding %s result %s: %v", name, env.Result, err)
			}
		}
	}

	uploadAttachment := func(t *testing.T, agentName, sessionID, clientID, filename, contentType string, data []byte) string {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("sessionID", sessionID)
		if clientID != "" {
			_ = mw.WriteField("clientAttachmentID", clientID)
		}
		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		url := hub.url + "/clusters/" + teamCluster + agentsAPI + "/agents/" + agentName + "/attachments"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &buf)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+alice.token)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() //nolint:errcheck
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
			t.Fatalf("upload %s to %s: %d %s", filename, agentName, resp.StatusCode, raw)
		}
		var receipt struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &receipt); err != nil || receipt.ID == "" {
			t.Fatalf("invalid upload receipt: %s (%v)", raw, err)
		}
		return receipt.ID
	}

	waitTurnFinal := func(t *testing.T, agentName, sessionID, turnID string) string {
		t.Helper()
		var final string
		wait(t, fmt.Sprintf("turn %s on %s to complete", turnID, agentName), func(context.Context) (bool, error) {
			var status struct {
				Turn struct {
					Status string          `json:"status"`
					Error  json.RawMessage `json:"error"`
				} `json:"turn"`
			}
			chat(t, agentName, "turn-status", map[string]any{"sessionID": sessionID, "turnID": turnID}, &status)
			if status.Turn.Status == "failed" || status.Turn.Status == "canceled" {
				t.Fatalf("turn %s ended %s: %s", turnID, status.Turn.Status, status.Turn.Error)
			}
			if status.Turn.Status != "completed" {
				return false, fmt.Errorf("status=%s", status.Turn.Status)
			}
			var items struct {
				Items []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"items"`
			}
			chat(t, agentName, "items", map[string]any{"sessionID": sessionID, "limit": 50}, &items)
			for i := len(items.Items) - 1; i >= 0; i-- {
				if items.Items[i].Role == "assistant" && strings.TrimSpace(items.Items[i].Content) != "" {
					final = items.Items[i].Content
					return true, nil
				}
			}
			return false, fmt.Errorf("completed but no assistant message yet")
		})
		return final
	}

	initRepo := func(t *testing.T, dir string) {
		t.Helper()
		gitRun := func(args ...string) {
			cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com", "GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		gitRun("init", "-q", "-b", "main")
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# smoke repo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun("add", "README.md")
		gitRun("commit", "-q", "-m", "initial")
	}

	assertRepoClean := func(t *testing.T, dir string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(dir, ".railgrid")); !os.IsNotExist(err) {
			t.Fatalf("repo %s unexpectedly contains .railgrid: %v", dir, err)
		}
		out, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "" {
			t.Fatalf("repo %s git status not clean: out=%q err=%v", dir, out, err)
		}
	}

	// Wait until RBAC lets alice create LinuxServer, ModelProvider, and Agent.
	waitForEdgeReady := func(t *testing.T, edgeName, harnessName string) {
		t.Helper()
		wait(t, fmt.Sprintf("edge %s harness %s ready", edgeName, harnessName), func(ctx context.Context) (bool, error) {
			edge, err := ws.Resource(linuxServersGVR).Get(ctx, edgeName, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			harnesses, _, _ := unstructured.NestedSlice(edge.Object, "status", "harnesses")
			for _, h := range harnesses {
				st, _ := h.(map[string]any)
				if st["name"] == harnessName && st["ready"] == true {
					return true, nil
				}
			}
			return false, fmt.Errorf("status=%v", edge.Object["status"])
		})
	}

	waitForAgentReady := func(t *testing.T, name string) {
		t.Helper()
		wait(t, "agent "+name+" Ready", func(ctx context.Context) (bool, error) {
			ag, err := ws.Resource(agentsGVR).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			return conditionTrue(ag, "Ready"), fmt.Errorf("%v", conditions(ag))
		})
	}

	t.Run("DeterministicClaudeACP", func(t *testing.T) {
		repoDir := t.TempDir()
		initRepo(t, repoDir)
		fakeBin := t.TempDir()
		logPath := filepath.Join(t.TempDir(), "claude-acp.jsonl")
		if err := os.WriteFile(filepath.Join(fakeBin, "claude-agent-acp"), []byte(fakeInspectingClaude), 0o755); err != nil {
			t.Fatal(err)
		}

		servers := ws.Resource(linuxServersGVR)
		wait(t, "create LinuxServer/coder", func(ctx context.Context) (bool, error) {
			_, err := servers.Create(ctx, object("edges.railgrid.ai/v1alpha1", "LinuxServer", "coder", map[string]any{
				"harness": map[string]any{"mode": "explicit", "enabled": []any{"claude"}, "permissionMode": "bypassPermissions"},
				"folders": []any{map[string]any{"id": "smoke-repo", "path": repoDir, "allowDirect": true, "defaultMode": "worktree"}},
			}), metav1.CreateOptions{})
			return err == nil, err
		})
		cred := agentCredential(t, alice, teamCluster, "linuxservers", "coder")
		stateDir := t.TempDir()
		startAgentEnv(t, "coder", []string{
			"PATH=" + fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
			"RAILGRID_ACP_INSTALL_OFFLINE=1",
			"FAKE_CLAUDE_LOG=" + logPath,
		}, "--credential", cred.encoded, "--state-dir", stateDir, "--ssh-port", "22", "--ssh-user", "tester", "--ssh-password", "secret", "--insecure-skip-tls-verify")
		waitForEdgeReady(t, "coder", "claude")

		if _, err := kube.CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "claude-key", Labels: map[string]string{"railgrid.ai/owner": "ai"}},
			StringData: map[string]string{"apiKey": "not-a-real-key"},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Resource(modelProvidersGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "ModelProvider", "claude-prov", map[string]any{
			"type": "claude-code", "secretRef": map[string]any{"name": "claude-key", "key": "apiKey"},
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		wait(t, "create Agent/coder", func(ctx context.Context) (bool, error) {
			_, err := ws.Resource(agentsGVR).Create(ctx, object("agents.ai.railgrid.ai/v1alpha1", "Agent", "coder", map[string]any{
				"displayName":          "Coder",
				"autonomy":             "auto",
				"workspacePermissions": "None",
				"runtime": map[string]any{
					"type": "Harness",
					"harness": map[string]any{
						"edgeRef":     map[string]any{"kind": "LinuxServer", "name": "coder"},
						"harness":     "claude",
						"providerRef": map[string]any{"name": "claude-prov"},
						"workspace":   "persistent",
					},
				},
			}), metav1.CreateOptions{})
			return err == nil, err
		})
		waitForAgentReady(t, "coder")

		// Check inputCapabilities.
		var sessA struct {
			ID string `json:"id"`
		}
		chat(t, "coder", "create-session", map[string]any{"title": "managed-att"}, &sessA)
		code, raw := verb(t, http.MethodGet, "/clusters/"+teamCluster+agentsAPI+"/agents/coder/attachments?sessionID="+sessA.ID, nil)
		if code != http.StatusOK {
			t.Fatalf("GET attachments: %d %s", code, raw)
		}
		var listResp struct {
			InputCapabilities struct {
				Attachments bool   `json:"attachments"`
				Steer       bool   `json:"steer"`
				Reason      string `json:"reason"`
			} `json:"inputCapabilities"`
		}
		if err := json.Unmarshal(raw, &listResp); err != nil {
			t.Fatal(err)
		}
		if !listResp.InputCapabilities.Attachments || !listResp.InputCapabilities.Steer || listResp.InputCapabilities.Reason != "" {
			t.Fatalf("unexpected inputCapabilities: %+v", listResp.InputCapabilities)
		}

		// Case A: Managed persistent workspace with colon ID, colon filename, and PNG.
		png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R'}
		att1 := uploadAttachment(t, "coder", sessA.ID, "attachment:smoke:1", "smoke:secret.txt", "text/plain", []byte("E2E_MANAGED_TOKEN_7391"))
		att2 := uploadAttachment(t, "coder", sessA.ID, "attachment:smoke:2", "pixel.png", "image/png", png)
		var turnA struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		chat(t, "coder", "turn", map[string]any{"sessionID": sessA.ID, "content": "read attachments", "attachments": []string{att1, att2}}, &turnA)
		ansA := waitTurnFinal(t, "coder", sessA.ID, turnA.Turn.ID)
		for _, want := range []string{"E2E_MANAGED_TOKEN_7391", "smoke_secret.txt", "PNG_OK"} {
			if !strings.Contains(ansA, want) {
				t.Fatalf("Case A answer missing %q:\n%s", want, ansA)
			}
		}

		// Case B: FolderWorkspace (worktree).
		var sessB struct {
			ID string `json:"id"`
		}
		chat(t, "coder", "create-session", map[string]any{
			"title":    "folder-worktree",
			"settings": map[string]any{"edgeWorkspace": map[string]any{"primaryFolderId": "smoke-repo", "mode": "worktree"}},
		}, &sessB)
		attWT := uploadAttachment(t, "coder", sessB.ID, "attachment:wt:1", "wt_secret.txt", "text/plain", []byte("E2E_WORKTREE_TOKEN_4829"))
		var turnB struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		chat(t, "coder", "turn", map[string]any{"sessionID": sessB.ID, "content": "read wt attachment", "attachments": []string{attWT}}, &turnB)
		ansB := waitTurnFinal(t, "coder", sessB.ID, turnB.Turn.ID)
		for _, want := range []string{"E2E_WORKTREE_TOKEN_4829", "/worktrees/.inputs/"} {
			if !strings.Contains(ansB, want) {
				t.Fatalf("Case B answer missing %q:\n%s", want, ansB)
			}
		}
		assertRepoClean(t, repoDir)

		// Case C: FolderWorkspace (direct).
		var sessC struct {
			ID string `json:"id"`
		}
		chat(t, "coder", "create-session", map[string]any{
			"title":    "folder-direct",
			"settings": map[string]any{"edgeWorkspace": map[string]any{"primaryFolderId": "smoke-repo", "mode": "direct"}},
		}, &sessC)
		attDirect := uploadAttachment(t, "coder", sessC.ID, "attachment:direct:1", "direct_secret.txt", "text/plain", []byte("E2E_DIRECT_TOKEN_9153"))
		var turnC struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		chat(t, "coder", "turn", map[string]any{"sessionID": sessC.ID, "content": "read direct attachment", "attachments": []string{attDirect}}, &turnC)
		ansC := waitTurnFinal(t, "coder", sessC.ID, turnC.Turn.ID)
		for _, want := range []string{"E2E_DIRECT_TOKEN_9153", "/worktrees/.inputs/"} {
			if !strings.Contains(ansC, want) {
				t.Fatalf("Case C answer missing %q:\n%s", want, ansC)
			}
		}
		assertRepoClean(t, repoDir)

		// Verify Claude session/new received .inputs/<attemptID> in additionalDirectories.
		logRaw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(logRaw), "additionalDirectories") || !strings.Contains(string(logRaw), "/worktrees/.inputs/") {
			t.Fatalf("Claude ACP log did not contain .inputs in additionalDirectories:\n%s", logRaw)
		}
	})

	t.Run("LiveAntigravityACP", func(t *testing.T) {
		liveKey := strings.TrimSpace(os.Getenv("RAILGRID_E2E_LIVE_AGY_KEY"))
		if liveKey == "" {
			t.Skip("RAILGRID_E2E_LIVE_AGY_KEY not set")
		}
		repoDir := t.TempDir()
		initRepo(t, repoDir)
		servers := ws.Resource(linuxServersGVR)
		if _, err := servers.Create(ctx, object("edges.railgrid.ai/v1alpha1", "LinuxServer", "live-agy", map[string]any{
			"harness": map[string]any{"mode": "explicit", "enabled": []any{"antigravity"}, "permissionMode": "bypassPermissions"},
			"folders": []any{map[string]any{"id": "smoke-repo", "path": repoDir, "allowDirect": true, "defaultMode": "worktree"}},
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		cred := agentCredential(t, alice, teamCluster, "linuxservers", "live-agy")
		startAgentEnv(t, "live-agy", nil, "--credential", cred.encoded, "--state-dir", t.TempDir(), "--ssh-port", "22", "--ssh-user", "tester", "--ssh-password", "secret", "--insecure-skip-tls-verify")
		waitForEdgeReady(t, "live-agy", "antigravity")

		if _, err := kube.CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "live-agy-key", Labels: map[string]string{"railgrid.ai/owner": "ai"}},
			StringData: map[string]string{"apiKey": liveKey},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Resource(modelProvidersGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "ModelProvider", "live-agy-prov", map[string]any{
			"type": "antigravity", "secretRef": map[string]any{"name": "live-agy-key", "key": "apiKey"},
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Resource(agentsGVR).Create(ctx, object("agents.ai.railgrid.ai/v1alpha1", "Agent", "live-agy", map[string]any{
			"displayName":          "Live AGY",
			"autonomy":             "auto",
			"workspacePermissions": "None",
			"runtime": map[string]any{
				"type": "Harness",
				"harness": map[string]any{
					"edgeRef":     map[string]any{"kind": "LinuxServer", "name": "live-agy"},
					"harness":     "antigravity",
					"providerRef": map[string]any{"name": "live-agy-prov"},
					"workspace":   "persistent",
				},
			},
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitForAgentReady(t, "live-agy")

		// Managed workspace live turn.
		var sessM struct {
			ID string `json:"id"`
		}
		chat(t, "live-agy", "create-session", map[string]any{"title": "live-managed"}, &sessM)
		attM := uploadAttachment(t, "live-agy", sessM.ID, "attachment:live:1", "live:note.txt", "text/plain", []byte("The secret verification token is LIVE_AGY_MANAGED_5512.\n"))
		var turnM struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		chat(t, "live-agy", "turn", map[string]any{
			"sessionID":   sessM.ID,
			"content":     "Read the attached text file from disk and reply with the exact verification token inside it.",
			"attachments": []string{attM},
		}, &turnM)
		ansM := waitTurnFinal(t, "live-agy", sessM.ID, turnM.Turn.ID)
		if !strings.Contains(ansM, "LIVE_AGY_MANAGED_5512") {
			t.Fatalf("Live managed answer missing token:\n%s", ansM)
		}

		// FolderWorkspace (worktree) live turn.
		var sessF struct {
			ID string `json:"id"`
		}
		chat(t, "live-agy", "create-session", map[string]any{
			"title":    "live-folder-worktree",
			"settings": map[string]any{"edgeWorkspace": map[string]any{"primaryFolderId": "smoke-repo", "mode": "worktree"}},
		}, &sessF)
		attF := uploadAttachment(t, "live-agy", sessF.ID, "attachment:live:2", "folder_live.txt", "text/plain", []byte("The secret verification token is LIVE_AGY_FOLDER_8841.\n"))
		var turnF struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		chat(t, "live-agy", "turn", map[string]any{
			"sessionID":   sessF.ID,
			"content":     "Read the attached text file from disk and reply with the exact verification token inside it.",
			"attachments": []string{attF},
		}, &turnF)
		ansF := waitTurnFinal(t, "live-agy", sessF.ID, turnF.Turn.ID)
		if !strings.Contains(ansF, "LIVE_AGY_FOLDER_8841") {
			t.Fatalf("Live folder answer missing token:\n%s", ansF)
		}
		assertRepoClean(t, repoDir)
	})
}
