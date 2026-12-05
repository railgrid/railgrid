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

package claude

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// TestCredentialForMapsKindsAndRefusesForeignOnes: which environment variable
// carries the credential is decided by the kind the CALLER sent, and a
// credential meant for another harness is refused rather than tried.
func TestCredentialForMapsKindsAndRefusesForeignOnes(t *testing.T) {
	for kind, want := range map[harness.CredentialKind]string{
		harness.CredentialClaudeOAuth:  "CLAUDE_CODE_OAUTH_TOKEN",
		harness.CredentialClaudeAPIKey: "ANTHROPIC_API_KEY",
	} {
		got, err := credentialFor(harness.Launch{Credential: harness.Credential{Kind: kind, Value: "v"}})
		if err != nil {
			t.Fatalf("credentialFor(%s): %v", kind, err)
		}
		if got.env != want {
			t.Errorf("credentialFor(%s) env = %q, want %q", kind, got.env, want)
		}
	}
	for _, credential := range []harness.Credential{
		{Kind: harness.CredentialCodexAuth, Value: "{}"},
		{Kind: "password", Value: "v"},
		{Kind: harness.CredentialClaudeOAuth, Value: "  "},
		{Kind: harness.CredentialClaudeOAuth, Value: "a\nb"},
		{},
	} {
		if _, err := credentialFor(harness.Launch{Credential: credential}); err == nil {
			t.Errorf("credentialFor accepted %+v", credential)
		}
	}
}

// TestBlockedEnvKeyStripsTheWholeAnthropicSpace: the deny list has to cover the
// PREFIX, not a list of known names. A new ANTHROPIC_* knob in a future Claude
// Code release must not become an inherited configuration channel.
func TestBlockedEnvKeyStripsTheWholeAnthropicSpace(t *testing.T) {
	for _, key := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
		"ANTHROPIC_SOMETHING_INVENTED_LATER",
		"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CONFIG_DIR", "CLAUDE_SOMETHING_NEW",
		"HOME", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "SSH_AUTH_SOCK",
		"GITHUB_TOKEN", "GH_TOKEN", "OPENAI_API_KEY", "CODEX_HOME",
		"DISABLE_TELEMETRY",
	} {
		if !blockedEnvKey(key) {
			t.Errorf("%s is not blocked", key)
		}
	}
	for _, key := range []string{"PATH", "LANG", "TMPDIR", "RAILGRID_EDGE"} {
		if blockedEnvKey(key) {
			t.Errorf("%s should pass through", key)
		}
	}
}

func TestRedact(t *testing.T) {
	cred := credential{env: "CLAUDE_CODE_OAUTH_TOKEN", value: "sk-secret"}
	if got := redact("the token sk-secret failed", cred); strings.Contains(got, "sk-secret") {
		t.Errorf("redact left the value in %q", got)
	}
	// An empty credential must not turn every string into "[redacted]".
	if got := redact("nothing to hide", credential{}); got != "nothing to hide" {
		t.Errorf("redact mangled a string with no credential: %q", got)
	}
}

// TestParseClarificationAcceptsABlockThatEndsTheMessage: the parser once
// required the block to be the WHOLE final message, and a live run lost a real
// question because the model explained itself first. Prose before the block is
// now allowed; everything else stays strict, because a missed clarification
// merely completes the attempt while a false one parks work forever on a
// question nobody asked.
func TestParseClarificationAcceptsABlockThatEndsTheMessage(t *testing.T) {
	good := clarificationOpen + "\nWhich API version?\n" + clarificationClose
	c := parseClarification("session-1", good)
	if c == nil || c.Text != "Which API version?" {
		t.Fatalf("clarification = %+v", c)
	}
	if !strings.HasPrefix(c.ID, "clarification-") {
		t.Errorf("id = %q", c.ID)
	}
	// Stable across repeats, distinct per question and per session.
	if parseClarification("session-1", good).ID != c.ID {
		t.Error("the id is not stable for the same question")
	}
	if parseClarification("session-2", good).ID == c.ID {
		t.Error("the id does not distinguish sessions")
	}

	// The shape actually observed in production: two paragraphs of reasoning,
	// then the block. The question is the block body only — the explanation is
	// not part of it, and the ID must match the bare block's.
	observed := "I looked at the repository and there is no service that matches the description, " +
		"and nothing in the issue points at one.\n\n" +
		"This looks like scope that's ambiguous/unsupported by my tools rather than a real engineering task.\n\n" +
		good
	withProse := parseClarification("session-1", observed)
	if withProse == nil {
		t.Fatal("a block that ends a message of prose was dropped")
	}
	if withProse.Text != "Which API version?" {
		t.Errorf("the question carried the prose before it: %q", withProse.Text)
	}
	if withProse.ID != c.ID {
		t.Error("prose before the block changed the derived id")
	}

	for name, text := range map[string]string{
		// The block must CLOSE the turn: anything after it means the model
		// kept working and was not waiting on an answer.
		"prose around the block": "I think " + good + " is what I would ask.",
		"trailing prose":         good + "\n\nI will go ahead with v1 in the meantime.",
		"block then more work":   good + "\n\nMeanwhile I updated the manifest and ran the tests.",
		"block in the middle":    "First: " + good + "\n\nThen I finished the refactor.",
		// Exactly one block, wherever the extra delimiter sits.
		"two blocks":              good + "\n" + good,
		"two blocks after prose":  "Some context.\n\n" + good + "\n" + good,
		"second opener in prose":  "I considered " + clarificationOpen + " earlier.\n\n" + good,
		"second closer in prose":  "I considered " + clarificationClose + " earlier.\n\n" + good,
		"opener only":             clarificationOpen + "\nWhich API version?",
		"closer only":             "Which API version?\n" + clarificationClose,
		"closer before opener":    clarificationClose + "\nWhich API version?\n" + clarificationOpen,
		"empty question":          clarificationOpen + "\n   \n" + clarificationClose,
		"empty question, prose":   "Context first.\n\n" + clarificationOpen + "\n   \n" + clarificationClose,
		"plain prose":             "Which API version should I target?",
		"empty":                   "",
		"oversized":               clarificationOpen + "\n" + strings.Repeat("q", maxClarificationText+1) + "\n" + clarificationClose,
		"oversized after prose":   "Context first.\n\n" + clarificationOpen + "\n" + strings.Repeat("q", maxClarificationText+1) + "\n" + clarificationClose,
		"invalid utf-8":           clarificationOpen + "\nWhich \xff version?\n" + clarificationClose,
		"invalid utf-8 via prose": "Context first.\n\n" + clarificationOpen + "\nWhich \xff version?\n" + clarificationClose,
	} {
		if got := parseClarification("session-1", text); got != nil {
			t.Errorf("%s was accepted as a clarification: %+v", name, got)
		}
	}

	// Trailing whitespace after the closer is not "more work".
	if got := parseClarification("session-1", "Context first.\n\n"+good+"\n\n  \n"); got == nil || got.Text != "Which API version?" {
		t.Errorf("trailing whitespace after the closer broke the block: %+v", got)
	}
}

// TestPromptPreambleTeachesTheMarker: the convention only works if the model is
// told about it on every turn, resumes included.
func TestPromptPreambleTeachesTheMarker(t *testing.T) {
	if !strings.Contains(promptPreamble, clarificationOpen) || !strings.Contains(promptPreamble, clarificationClose) {
		t.Fatal("the preamble does not document the marker it parses")
	}
	if !strings.HasSuffix(promptPreamble, "Task:\n") {
		t.Error("the preamble must end by handing over to the caller's instructions")
	}
	// What the preamble asks for must be what parseClarification accepts: the
	// parser allows prose before the block, so the preamble must not forbid it,
	// and it must still rule out anything after the closer.
	if strings.Contains(promptPreamble, "nothing before or after it") {
		t.Error("the preamble still forbids the prose the parser now accepts")
	}
	if !strings.Contains(promptPreamble, "write nothing after it") {
		t.Error("the preamble does not tell the model the block must end the turn")
	}
	// The preamble itself is a message ending in the marker only by accident of
	// quoting; it must not parse as a question.
	if got := parseClarification("session-1", promptPreamble); got != nil {
		t.Errorf("the preamble parsed as a clarification: %+v", got)
	}
}

func TestValidateLaunch(t *testing.T) {
	if err := validateLaunch(harness.Launch{Instructions: "do it"}); err == nil {
		t.Error("a launch without a workdir was accepted")
	}
	if err := validateLaunch(harness.Launch{Workdir: "/tmp"}); err == nil {
		t.Error("a launch without instructions was accepted")
	}
}

// TestValidateWorkdirRequiresAManagedCheckout mirrors the Codex adapter: a turn
// must run in a directory the RUNNER created, two levels under the managed
// worktree root, never somewhere a request chose.
func TestValidateWorkdirRequiresAManagedCheckout(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	managed := filepath.Join(root, "task-1", "attempt-1")
	if err := os.MkdirAll(managed, 0700); err != nil {
		t.Fatal(err)
	}
	adapter := &Adapter{cfg: Config{WorktreeRoot: root}}

	if err := adapter.validateWorkdir(managed); err != nil {
		t.Fatalf("a managed checkout was rejected: %v", err)
	}
	for name, dir := range map[string]string{
		"the root itself":  root,
		"one level down":   filepath.Join(root, "task-1"),
		"outside the root": filepath.Dir(root),
		"relative":         "task-1/attempt-1",
		"traversal":        filepath.Join(root, "task-1", "..", "..", "etc"),
	} {
		if err := adapter.validateWorkdir(dir); err == nil {
			t.Errorf("%s was accepted as a managed checkout", name)
		}
	}

	// A symlinked component is refused even when the target is inside.
	link := filepath.Join(root, "task-2")
	if err := os.Symlink(filepath.Join(root, "task-1"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := adapter.validateWorkdir(filepath.Join(link, "attempt-1")); err == nil {
		t.Error("a symlinked path component was accepted")
	}

	// No configured root means a library caller opted out, as for Codex.
	none := &Adapter{cfg: Config{}}
	if err := none.validateWorkdir("/anywhere"); err != nil {
		t.Errorf("an unset worktree root should not constrain the workdir: %v", err)
	}
}

// TestEnsureHomeRejectsAnInteractiveHome: a home carrying project-controlled
// configuration is not a dedicated worker home, and running there would load
// settings, hooks or MCP servers this adapter exists to keep out.
func TestEnsureHomeRejectsAnInteractiveHome(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	clean := filepath.Join(base, "clean")
	adapter := &Adapter{cfg: Config{Home: clean}}
	if err := adapter.ensureHome(); err != nil {
		t.Fatalf("a fresh home was rejected: %v", err)
	}
	info, err := os.Stat(clean)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0700 {
		t.Errorf("home mode = %v, want 0700", perm)
	}

	for _, entry := range []string{"settings.json", "hooks", "plugins", "mcp.json", "skills"} {
		dirty := filepath.Join(base, "dirty-"+strings.TrimSuffix(entry, ".json"))
		if err := os.MkdirAll(dirty, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirty, entry), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		a := &Adapter{cfg: Config{Home: dirty}}
		if err := a.ensureHome(); err == nil {
			t.Errorf("a home containing %q was accepted", entry)
		}
	}

	// Claude Code writes bookkeeping for its own built-in plugins into the home
	// during a session; that alone must not disqualify the home on the next
	// attempt, while anything else under plugins still does.
	builtin := filepath.Join(base, "builtin-plugin-state")
	if err := os.MkdirAll(filepath.Join(builtin, "plugins", "store"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builtin, "plugins", "store", "cc-plugin-agents-md_builtin-b049b47b3618.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&Adapter{cfg: Config{Home: builtin}}).ensureHome(); err != nil {
		t.Errorf("a home holding only built-in plugin bookkeeping was rejected: %v", err)
	}
	for name, extra := range map[string]string{
		"marketplace":     filepath.Join("plugins", "marketplaces", "x.json"),
		"installed":       filepath.Join("plugins", "installed_plugins.json"),
		"non-builtin":     filepath.Join("plugins", "store", "someone-plugin.json"),
		"nested-in-store": filepath.Join("plugins", "store", "sub", "a_builtin-ab.json"),
	} {
		home := filepath.Join(base, "plugins-"+name)
		if err := os.MkdirAll(filepath.Join(home, "plugins", "store"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "plugins", "store", "cc-plugin-agents-md_builtin-b049b47b3618.json"), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(home, extra)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, extra), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := (&Adapter{cfg: Config{Home: home}}).ensureHome(); err == nil {
			t.Errorf("a home with plugins entry %q was accepted", extra)
		}
	}
	// A file with the bookkeeping name must also have the bookkeeping shape: a
	// small flat object of scalars, never something nested like a manifest.
	for name, body := range map[string]string{
		"not-json":     "not json",
		"array":        `["x"]`,
		"null":         `null`,
		"nested":       `{"hooks":{"PreToolUse":[]}}`,
		"nested-array": `{"commands":["x"]}`,
		"oversized":    `{"k":"` + strings.Repeat("a", 64<<10) + `"}`,
	} {
		home := filepath.Join(base, "plugins-shape-"+name)
		if err := os.MkdirAll(filepath.Join(home, "plugins", "store"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "plugins", "store", "cc-plugin-agents-md_builtin-b049b47b3618.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := (&Adapter{cfg: Config{Home: home}}).ensureHome(); err == nil {
			t.Errorf("a home whose built-in store file is %s was accepted", name)
		}
	}
	realShape := filepath.Join(base, "plugins-real-shape")
	if err := os.MkdirAll(filepath.Join(realShape, "plugins", "store"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realShape, "plugins", "store", "cc-plugin-agents-md_builtin-b049b47b3618.json"), []byte(`{"usage-rows-queued": "86738c46-c61f-4d57-af7a-310f7cada6d7 claude-md-or-agents-md ok", "n": 1, "ok": true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&Adapter{cfg: Config{Home: realShape}}).ensureHome(); err != nil {
		t.Errorf("a home with real built-in bookkeeping was rejected: %v", err)
	}

	symlinked := filepath.Join(base, "plugins-symlinked-store")
	if err := os.MkdirAll(filepath.Join(symlinked, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(symlinked, "plugins", "store")); err != nil {
		t.Fatal(err)
	}
	if err := (&Adapter{cfg: Config{Home: symlinked}}).ensureHome(); err == nil {
		t.Error("a home whose plugins/store is a symlink was accepted")
	}

	if err := (&Adapter{cfg: Config{Home: "relative/home"}}).ensureHome(); err == nil {
		t.Error("a relative home was accepted")
	}
	if err := (&Adapter{cfg: Config{}}).ensureHome(); err == nil {
		t.Error("an empty home was accepted")
	}
}

func TestNewDefaultsTheBinaryAndLeavesTheVersionUnpinned(t *testing.T) {
	adapter, ok := New(Config{Home: t.TempDir()}).(*Adapter)
	if !ok {
		t.Fatal("New did not return the Claude adapter")
	}
	// The default is the bare name, resolved through the usual install
	// locations (harness.ResolveBinary) so a runner started by the Edge agent
	// finds a per-user install its PATH does not list. On a host without
	// Claude Code installed it stays the bare name.
	if filepath.Base(adapter.cfg.Binary) != "claude" {
		t.Errorf("binary = %q, want a path ending in claude", adapter.cfg.Binary)
	}
	// There is no built-in pin: Claude Code self-updates fast
	// enough that a constant here would make every runner unready by default.
	if adapter.cfg.ExpectedVersion != "" {
		t.Errorf("expected version = %q, want unpinned", adapter.cfg.ExpectedVersion)
	}
}

func TestBoundedTextStaysValidUTF8(t *testing.T) {
	text := strings.Repeat("é", maxMessageText)
	got := boundedText(text)
	if len(got) > maxMessageText+32 {
		t.Fatalf("bounded text is %d bytes", len(got))
	}
	if !strings.HasSuffix(got, "…[truncated]") {
		t.Errorf("truncation was not marked: %q", got[len(got)-20:])
	}
	for _, r := range got {
		if r == '�' {
			t.Fatal("truncation split a rune")
		}
	}
}

func TestIsUUID(t *testing.T) {
	if !isUUID("11111111-2222-3333-4444-555555555555") {
		t.Error("a valid uuid was rejected")
	}
	for _, bad := range []string{"", "attempt-1", "1111111122223333444455555555555", "gggggggg-2222-3333-4444-555555555555"} {
		if isUUID(bad) {
			t.Errorf("%q was accepted as a uuid", bad)
		}
	}
}

// The environment an identity brings is exported beside the model credential
// and redacted like it; the same name inherited from the runner's own
// environment is still stripped, because that one is the machine owner's.
func TestChildEnvExportsTheBroughtEnvironmentAndNothingInherited(t *testing.T) {
	t.Setenv("GH_TOKEN", "the-machine-owners-token")
	t.Setenv("GITHUB_TOKEN", "also-the-machine-owners")
	adapter := &Adapter{cfg: Config{Home: t.TempDir()}}
	cred, err := credentialFor(harness.Launch{Credential: harness.Credential{
		Kind: harness.CredentialClaudeOAuth, Value: "sk-ant-oat",
		Environment: []harness.EnvironmentVariable{{Name: "GH_TOKEN", Value: "ghp_tenants"}},
	}})
	if err != nil {
		t.Fatalf("credentialFor: %v", err)
	}
	env := adapter.childEnv(cred)
	var ghTokens, githubTokens []string
	for _, item := range env {
		switch {
		case strings.HasPrefix(item, "GH_TOKEN="):
			ghTokens = append(ghTokens, item)
		case strings.HasPrefix(item, "GITHUB_TOKEN="):
			githubTokens = append(githubTokens, item)
		}
	}
	if len(ghTokens) != 1 || ghTokens[0] != "GH_TOKEN=ghp_tenants" {
		t.Errorf("GH_TOKEN entries = %v, want exactly the brought one", ghTokens)
	}
	if len(githubTokens) != 0 {
		t.Errorf("GITHUB_TOKEN inherited from the runner's environment survived: %v", githubTokens)
	}
	if got := redact("pushed with ghp_tenants and sk-ant-oat", cred); strings.Contains(got, "ghp_tenants") || strings.Contains(got, "sk-ant-oat") {
		t.Errorf("redact left a brought value in %q", got)
	}
	if err := cred.redactError(errors.New("auth ghp_tenants rejected")); !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("redactError left a brought value in %q", err)
	}
}

// With no brought variable at all, the deny list alone must strip what the
// runner's own environment carries: an inherited GITHUB_TOKEN is the machine
// owner's and never reaches a tenant's turn.
func TestChildEnvStripsAnInheritedGitHubTokenWhenNothingIsBrought(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "the-machine-owners")
	t.Setenv("GH_TOKEN", "also-the-machine-owners")
	adapter := &Adapter{cfg: Config{Home: t.TempDir()}}
	cred, err := credentialFor(harness.Launch{Credential: harness.Credential{Kind: harness.CredentialClaudeOAuth, Value: "sk-ant-oat"}})
	if err != nil {
		t.Fatalf("credentialFor: %v", err)
	}
	for _, item := range adapter.childEnv(cred) {
		if strings.HasPrefix(item, "GITHUB_TOKEN=") || strings.HasPrefix(item, "GH_TOKEN=") {
			t.Errorf("inherited %s reached the child", item)
		}
	}
}

func TestCredentialForRefusesABroughtVariableOutsideTheAllowList(t *testing.T) {
	for _, name := range []string{"HOME", "CLAUDE_CONFIG_DIR", "ANTHROPIC_BASE_URL", "GIT_CONFIG_GLOBAL", "XDG_CONFIG_HOME", "GH_HOST", "GH_CONFIG_DIR", "NODE_OPTIONS", "HTTPS_PROXY"} {
		_, err := credentialFor(harness.Launch{Credential: harness.Credential{
			Kind: harness.CredentialClaudeOAuth, Value: "v",
			Environment: []harness.EnvironmentVariable{{Name: name, Value: "x"}},
		}})
		if err == nil {
			t.Errorf("a brought %s was accepted", name)
		}
	}
}

func TestOperatorToolEnvironmentKeepsClaudeIdentity(t *testing.T) {
	a := &Adapter{cfg: Config{Home: "/isolated/claude", Environment: harness.EnvironmentConfig{
		PathPrepend: []string{"/opt/tools/bin"}, Variables: map[string]string{"PLAYWRIGHT_BROWSERS_PATH": "/opt/browsers"},
	}}}
	env := strings.Join(a.childEnv(credential{}), "\n")
	for _, want := range []string{"HOME=/isolated/claude", "CLAUDE_CONFIG_DIR=/isolated/claude", "PLAYWRIGHT_BROWSERS_PATH=/opt/browsers", "PATH=/opt/tools/bin"} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing %q", want)
		}
	}
}
