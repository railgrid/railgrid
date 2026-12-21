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

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestLaunchScratchIsIsolatedAndPackageCachesAreReused(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", "/real/alice")
	t.Setenv("GOCACHE", "/host/gocache")
	t.Setenv("RAILGRID_AGENT_SECRET", "must-strip")
	a := &Adapter{cfg: Config{Home: home, cacheScope: "checkout-one"}}
	first, err := a.prepareEnvironment(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(first) }()
	second, err := a.prepareEnvironment(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(second) }()
	if first == second || strings.HasPrefix(first, home+string(os.PathSeparator)) {
		t.Fatal("cache not isolated from other launches and home")
	}
	// Host workstation environment preserves real HOME and GOCACHE while isolating CODEX_HOME and stripping Railgrid secrets.
	env := map[string]string{}
	for _, item := range a.launchEnv() {
		k, v, _ := strings.Cut(item, "=")
		env[k] = v
	}
	if env["HOME"] != "/real/alice" {
		t.Fatalf("HOME = %q, want /real/alice", env["HOME"])
	}
	if env["CODEX_HOME"] != home {
		t.Fatalf("CODEX_HOME = %q, want %q", env["CODEX_HOME"], home)
	}
	if env["GOCACHE"] != "/host/gocache" {
		t.Fatalf("GOCACHE = %q, want /host/gocache", env["GOCACHE"])
	}
	if _, leaked := env["RAILGRID_AGENT_SECRET"]; leaked {
		t.Fatal("RAILGRID_AGENT_SECRET leaked into launchEnv")
	}
}

func TestNetworkOptInAndCacheReachAppServer(t *testing.T) {
	stateDir := t.TempDir()
	binary := makeFakeCodexScript(t, stateDir, "host-ready")
	home, root, work := trustFixture(t)
	writeTrustConfig(t, home, "[sandbox_workspace_write]\nnetwork_access = true\n")
	tools := t.TempDir()
	if err := os.Chmod(tools, 0700); err != nil {
		t.Fatal(err)
	}
	a := New(Config{Binary: binary, Home: home, WorktreeRoot: root, RegistryURLs: []string{}, Environment: harness.EnvironmentConfig{PathPrepend: []string{tools}, Variables: map[string]string{"PLAYWRIGHT_BROWSERS_PATH": "/opt/browser-cache"}}})
	_, err := a.Run(context.Background(), harness.Launch{AttemptID: "cache-test", Workdir: work, Instructions: "hello", Credential: harness.Credential{Kind: harness.CredentialCodexAuth, Value: `{"access_token":"tok"}`}}, func(harness.Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	rawCfg, err := os.ReadFile(filepath.Join(stateDir, "codex_config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["sandbox_mode"] != "danger-full-access" {
		t.Fatalf("sandbox_mode = %v, want danger-full-access", cfg["sandbox_mode"])
	}
	sep, ok := cfg["shell_environment_policy"].(map[string]any)
	if !ok || sep["inherit"] != "all" || sep["ignore_default_excludes"] != true {
		t.Fatalf("unexpected shell_environment_policy: %#v", cfg["shell_environment_policy"])
	}
	env := readEnvMap(t, filepath.Join(stateDir, "env.json"))
	if !strings.HasPrefix(env["PATH"], tools+":") || env["PLAYWRIGHT_BROWSERS_PATH"] != "/opt/browser-cache" {
		t.Fatal("operator environment did not reach codex-acp")
	}
}

func TestPreflightRejectsUnavailableCacheAndInvalidRegistry(t *testing.T) {
	parent := t.TempDir()
	if err := os.WriteFile(filepath.Join(parent, "home.build-cache"), []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{cfg: Config{Home: filepath.Join(parent, "home"), cacheScope: "checkout-one"}}
	if _, err := a.prepareEnvironment(context.Background()); err == nil {
		t.Fatal("unwritable cache accepted")
	}
	for _, endpoint := range []string{"http://example.com", "https://user:password@example.com", "https://example.com?token=secret"} {
		if err := checkRegistry(context.Background(), endpoint); err == nil {
			t.Fatal("unsafe registry accepted")
		}
	}
	a.cfg.RegistryURLs = []string{"https://registry.npmjs.org"}
	if _, err := a.prepareEnvironment(context.Background()); err == nil {
		t.Fatal("registry preflight allowed with network disabled")
	}
}

func TestRegistryPreflightChecksHTTPSStatus(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
	defer server.Close()
	previous := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = previous }()
	if err := checkRegistry(context.Background(), server.URL); err != nil {
		t.Fatal(err)
	}
	status = http.StatusServiceUnavailable
	if err := checkRegistry(context.Background(), server.URL); err == nil {
		t.Fatal("unavailable registry accepted")
	}
}

func TestCacheRootsArePrivateAndPerHome(t *testing.T) {
	parent := t.TempDir()
	a := &Adapter{cfg: Config{Home: filepath.Join(parent, "first"), cacheScope: "checkout-one"}}
	b := &Adapter{cfg: Config{Home: filepath.Join(parent, "second"), cacheScope: "checkout-one"}}
	if a.buildCacheRoot() == b.buildCacheRoot() {
		t.Fatal("different homes share cache")
	}
	if err := os.Mkdir(filepath.Clean(a.cfg.Home)+".build-cache", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(parent, a.buildCacheRoot()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.prepareEnvironment(t.Context()); err == nil {
		t.Fatal("symlink root accepted")
	}
	if err := os.Mkdir(filepath.Clean(b.cfg.Home)+".build-cache", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(b.buildCacheRoot(), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := b.prepareEnvironment(t.Context()); err == nil {
		t.Fatal("nonprivate root accepted")
	}
}

type registryTransportFunc func(*http.Request) (*http.Response, error)

func (f registryTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCacheScopeFollowsCheckoutAndPolicy(t *testing.T) {
	previous := http.DefaultTransport
	calls := 0
	http.DefaultTransport = registryTransportFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("no host registry network")
	})
	defer func() { http.DefaultTransport = previous }()
	stateDir := t.TempDir()
	binary := makeFakeCodexScript(t, stateDir, "host-ready")
	home, root, work := trustFixture(t)
	other := filepath.Join(root, "other", "checkout")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	a := New(Config{Binary: binary, Home: home, WorktreeRoot: root})
	if _, err := a.Run(t.Context(), harness.Launch{AttemptID: "cache-scope", Workdir: work, Instructions: "check", Credential: harness.Credential{Kind: harness.CredentialCodexAuth, Value: `{"access_token":"tok"}`}}, func(harness.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(t.Context(), harness.Launch{AttemptID: "cache-scope-2", Workdir: other, Instructions: "check", Credential: harness.Credential{Kind: harness.CredentialCodexAuth, Value: `{"access_token":"tok"}`}}, func(harness.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Clean(home) + ".build-cache")
	if err != nil {
		t.Fatalf("reading build-cache: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 distinct checkout cache roots, got %d", len(entries))
	}
	if calls != 0 {
		t.Fatalf("unconfigured registry preflight made %d calls", calls)
	}
}

func readEnvMap(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read env file: %v", err)
	}
	var items []string
	if err := json.Unmarshal(data, &items); err != nil {
		t.Fatalf("unmarshal env file: %v", err)
	}
	out := make(map[string]string, len(items))
	for _, item := range items {
		k, v, ok := strings.Cut(item, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}

func TestLaunchEnvironmentIsDeterministic(t *testing.T) {
	a := &Adapter{cfg: Config{Home: filepath.Join(t.TempDir(), "home"), cacheScope: "checkout", cacheDir: "/scratch"}}
	want := a.launchEnv()
	for range 10 {
		if !reflect.DeepEqual(want, a.launchEnv()) {
			t.Fatal("environment ordering changes")
		}
	}
}
