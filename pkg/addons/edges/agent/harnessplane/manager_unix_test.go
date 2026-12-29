//go:build unix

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

package harnessplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

// stubExecutable writes a script that stands in for `railgrid-agent runner`: it
// accepts any arguments and stays up, so the supervisor has something real to
// manage without the tests depending on a harness or a listening runner.
func stubExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stub-agent")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 300\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

// stubHarness makes name look installed under home, which is what mode auto
// keys on.
func stubHarness(t *testing.T, home, name string) string {
	t.Helper()
	dir := filepath.Join(home, "bin")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

// testManager builds a manager whose detection and free-port check are under the
// test's control, so the result does not depend on what is installed on the
// machine running the tests or on which ports it happens to have free.
func testManager(t *testing.T, home string, detect func() Detection) *Manager {
	return testManagerBlocked(t, home, func() (Detection, Blocked) { return detect(), nil })
}

// testManagerBlocked is testManager for a detection that also reports installs
// the runner account cannot execute.
func testManagerBlocked(t *testing.T, home string, detect func() (Detection, Blocked)) *Manager {
	t.Helper()
	if os.Geteuid() == 0 {
		// The supervisor refuses to launch a child as the agent's own account
		// when that account is root, which is exactly the property under test
		// elsewhere. These cases need a non-root test process.
		t.Skip("this case runs a supervised child as the test's own account")
	}
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect:     detect,
		// Every port is free: the stub child never listens, so binding is not
		// what these cases are about. Stub HTTPClient too so tests never hit
		// a real railgrid-agent listening on 127.0.0.1:8787+ on this host.
		PortFree:       func(int) bool { return true },
		HTTPClient:     refusedHTTPClient(),
		ProbeDeadline:  20 * time.Millisecond,
		ProbeTimeout:   20 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.StopAll)
	return m
}

// running is what the tunnel can forward to: each harness with a running
// runner, and its port.
func running(m *Manager) map[string]int {
	out := map[string]int{}
	for _, name := range Names {
		if port, _, ok := m.Runner(name); ok {
			out[name] = port
		}
	}
	return out
}

// TestAutoPicksUpANewlyInstalledHarness: detection re-runs on every reconcile
// precisely so a machine that gains Claude Code after it was onboarded starts
// offering it without anybody touching the edge.
func TestAutoPicksUpANewlyInstalledHarness(t *testing.T) {
	home := tempHome(t)
	installed := Detection{}
	m := testManager(t, home, func() Detection { return installed })
	ctx := context.Background()

	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile with nothing installed: %v", err)
	}
	if runners := running(m); len(runners) != 0 {
		t.Fatalf("serving %v with no harness installed", runners)
	}
	for _, status := range m.Statuses() {
		if status.Detected || status.Enabled {
			t.Errorf("%s reported detected=%v enabled=%v with nothing installed", status.Name, status.Detected, status.Enabled)
		}
	}

	installed = Detection{HarnessClaude: stubHarness(t, home, HarnessClaude)}
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile after the install: %v", err)
	}
	runners := running(m)
	if len(runners) != 1 || runners[HarnessClaude] != DefaultBasePort {
		t.Fatalf("runners after the install = %v, want claude on %d", runners, DefaultBasePort)
	}
	if _, token, _ := m.Runner(HarnessClaude); token == "" {
		t.Error("no bearer for the claude runner; the tunnel would have nothing to inject")
	}
}

// TestPortAllocationIsDeterministicForTwoHarnesses: two harnesses on one machine
// must not collide, and nobody should have to assign ports by hand.
func TestPortAllocationIsDeterministicForTwoHarnesses(t *testing.T) {
	home := tempHome(t)
	detection := Detection{
		HarnessCodex:  stubHarness(t, home, HarnessCodex),
		HarnessClaude: stubHarness(t, home, HarnessClaude),
	}
	m := testManager(t, home, func() Detection { return detection })
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	ports := running(m)
	if ports[HarnessClaude] != DefaultBasePort || ports[HarnessCodex] != DefaultBasePort+1 {
		t.Fatalf("ports = %v, want claude on %d and codex on %d (canonical order)", ports, DefaultBasePort, DefaultBasePort+1)
	}
	// Each runner has its own bearer, so the tunnel can never hand one
	// harness's token to another.
	_, claudeToken, ok := m.Runner(HarnessClaude)
	if !ok {
		t.Fatal("no bearer for the claude runner")
	}
	_, codexToken, ok := m.Runner(HarnessCodex)
	if !ok {
		t.Fatal("no bearer for the codex runner")
	}
	if claudeToken == codexToken {
		t.Error("the two runners share a bearer token")
	}
	if _, _, ok := m.Runner("aider"); ok {
		t.Error("a harness this agent supervises nothing for was handed a runner token")
	}
}

// TestModeNoneStopsTheChildrenAndKeepsState: the opt-out has to be safe to use
// on a running machine. It stops the processes and leaves every durable file
// alone, so switching back resumes the same sessions instead of losing work.
func TestModeNoneStopsTheChildrenAndKeepsState(t *testing.T) {
	home := tempHome(t)
	detection := Detection{HarnessClaude: stubHarness(t, home, HarnessClaude)}
	m := testManager(t, home, func() Detection { return detection })
	ctx := context.Background()

	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	stateDir := filepath.Join(home, ".railgrid", "runner", HarnessClaude)
	for _, path := range []string{
		filepath.Join(stateDir, "token"),
		filepath.Join(stateDir, "runner.json"),
		filepath.Join(stateDir, "state"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected %s after a reconcile: %v", path, err)
		}
	}
	tokenBefore, err := os.ReadFile(filepath.Join(stateDir, "token"))
	if err != nil {
		t.Fatal(err)
	}

	m.Observe(ctx, Setting{Mode: ModeNone})

	if runners := running(m); len(runners) != 0 {
		t.Errorf("still serving %v after mode none", runners)
	}
	for _, status := range m.Statuses() {
		if status.Enabled || status.Ready {
			t.Errorf("%s reported enabled=%v ready=%v under mode none", status.Name, status.Enabled, status.Ready)
		}
		if status.Name == HarnessClaude && !status.Detected {
			t.Error("claude should still be reported as detected: it is installed, just switched off")
		}
	}
	tokenAfter, err := os.ReadFile(filepath.Join(stateDir, "token"))
	if err != nil {
		t.Fatalf("the runner token was destroyed by a stop: %v", err)
	}
	if string(tokenAfter) != string(tokenBefore) {
		t.Error("the runner token was rotated by a stop; an in-flight attempt would have been orphaned")
	}

	// Switching back reuses the same identity and port.
	m.Observe(ctx, Setting{Mode: ModeAuto})
	if runners := running(m); len(runners) != 1 || runners[HarnessClaude] != DefaultBasePort {
		t.Fatalf("runners after switching back = %v, want claude on %d again", runners, DefaultBasePort)
	}
	_, token, _ := m.Runner(HarnessClaude)
	if token+"\n" != string(tokenBefore) {
		t.Error("the bearer changed across an off/on cycle")
	}
}

// TestTheFirstObservedSpecOverwritesASeededCache is the precedence rule: an
// install flag may seed the cache, and the edge's first word replaces it for good.
func TestTheFirstObservedSpecOverwritesASeededCache(t *testing.T) {
	home := tempHome(t)
	detection := Detection{HarnessClaude: stubHarness(t, home, HarnessClaude)}
	m := testManager(t, home, func() Detection { return detection })
	ctx := context.Background()

	// --harness=none seeds the cache, and the plane runs that while kcp is
	// out of reach.
	seeded, err := SeedCache(m.opts.CachePath, Setting{Mode: ModeNone})
	if err != nil || !seeded {
		t.Fatalf("SeedCache = %v, %v", seeded, err)
	}
	cached, _, err := LoadCache(m.opts.CachePath)
	if err != nil {
		t.Fatal(err)
	}
	m.Observe(ctx, cached) // stands in for the cached apply Run does at startup
	if len(running(m)) != 0 {
		t.Fatal("the seeded 'none' was not applied")
	}

	// The edge then says auto. It wins, and it wins on disk too.
	m.Observe(ctx, Setting{Mode: ModeAuto})
	if runners := running(m); len(runners) != 1 {
		t.Fatalf("runners after the observed spec = %v, want one", runners)
	}
	got, found, err := LoadCache(m.opts.CachePath)
	if err != nil || !found {
		t.Fatalf("LoadCache = %v, %v", found, err)
	}
	if got.Mode != ModeAuto {
		t.Fatalf("cached mode = %q, want the observed %q to have replaced the seed", got.Mode, ModeAuto)
	}

	// And a later flag cannot take it back: seeding is a no-op once the file
	// exists, which is the only mechanism a flag has.
	seeded, err = SeedCache(m.opts.CachePath, Setting{Mode: ModeNone})
	if err != nil {
		t.Fatal(err)
	}
	if seeded {
		t.Fatal("a flag overwrote the setting the agent had observed on its edge")
	}
}

// TestObserveRejectsAnUnusableSpecAndKeepsRunning: a spec this build cannot act
// on is not a reason to tear down working harnesses.
func TestObserveRejectsAnUnusableSpecAndKeepsRunning(t *testing.T) {
	home := tempHome(t)
	detection := Detection{HarnessClaude: stubHarness(t, home, HarnessClaude)}
	m := testManager(t, home, func() Detection { return detection })
	ctx := context.Background()
	if err := m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}

	m.Observe(ctx, Setting{Mode: Mode("whatever-comes-next")})
	if runners := running(m); len(runners) != 1 {
		t.Fatalf("runners = %v, want the running runner to have survived an unusable spec", runners)
	}
}

// TestAnExplicitHarnessThatIsNotInstalledIsReported: dropping it silently would
// leave "I enabled claude and nothing happened" with nowhere to look.
func TestAnExplicitHarnessThatIsNotInstalledIsReported(t *testing.T) {
	home := tempHome(t)
	m := testManager(t, home, func() Detection { return Detection{} })
	m.Observe(context.Background(), Setting{Mode: ModeExplicit, Enabled: []string{HarnessClaude}})

	var claude HarnessStatus
	for _, status := range m.Statuses() {
		if status.Name == HarnessClaude {
			claude = status
		}
	}
	if !claude.Enabled || claude.Detected || claude.Ready {
		t.Fatalf("claude = %+v, want enabled with detected=false and ready=false", claude)
	}
	if len(claude.Reasons) == 0 {
		t.Fatal("no reason given for an enabled harness that is not installed")
	}
	if len(running(m)) != 0 {
		t.Error("a harness that is not installed is being served")
	}
}

// TestStatusesReportsEveryKnownHarness keeps the reported shape stable: the
// field is the answer to "which of my edges can run Claude Code", so a harness
// that is absent has to appear as absent rather than not appear.
func TestStatusesReportsEveryKnownHarness(t *testing.T) {
	home := tempHome(t)
	m := testManager(t, home, func() Detection { return Detection{} })
	var names []string
	for _, status := range m.Statuses() {
		names = append(names, status.Name)
	}
	if !slices.Equal(names, Names) {
		t.Fatalf("statuses = %v, want one entry per known harness %v", names, Names)
	}
}

// TestABlockedInstallIsReportedEvenUnderModeAuto: Claude Code installed as root
// lives under /root, which the runner account cannot enter. Detection skips it,
// so under mode auto nothing is wanted and nothing would be said — leaving an
// operator looking at "detected: false" on a machine that plainly has it. The
// status must carry the reason, and name the path and the account.
func TestABlockedInstallIsReportedEvenUnderModeAuto(t *testing.T) {
	home := tempHome(t)
	m := testManagerBlocked(t, home, func() (Detection, Blocked) {
		return Detection{}, Blocked{HarnessClaude: "/root/.local/bin/claude"}
	})
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	var claude HarnessStatus
	for _, status := range m.Statuses() {
		if status.Name == HarnessClaude {
			claude = status
		}
	}
	if claude.Detected || claude.Enabled || claude.Ready {
		t.Errorf("a blocked install reported detected=%v enabled=%v ready=%v; want none", claude.Detected, claude.Enabled, claude.Ready)
	}
	if len(claude.Reasons) != 1 || !strings.Contains(claude.Reasons[0], "/root/.local/bin/claude") || !strings.Contains(claude.Reasons[0], "cannot execute") {
		t.Errorf("reasons = %q; want the blocked path and why", claude.Reasons)
	}
}

// TestAnExplicitHarnessThatIsBlockedSaysSoInsteadOfNotInstalled: "not installed"
// would send the operator to install what is already there.
func TestAnExplicitHarnessThatIsBlockedSaysSoInsteadOfNotInstalled(t *testing.T) {
	home := tempHome(t)
	m := testManagerBlocked(t, home, func() (Detection, Blocked) {
		return Detection{}, Blocked{HarnessClaude: "/root/.local/bin/claude"}
	})
	m.Observe(context.Background(), Setting{Mode: ModeExplicit, Enabled: []string{HarnessClaude}})
	for _, status := range m.Statuses() {
		if status.Name != HarnessClaude {
			continue
		}
		if len(status.Reasons) != 1 || strings.Contains(status.Reasons[0], "not installed") || !strings.Contains(status.Reasons[0], "cannot execute") {
			t.Errorf("reasons = %q; want the blocked explanation, not \"not installed\"", status.Reasons)
		}
	}
}

func TestManagerEnsureACPForClaudeAndCodex(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	var called []string
	failCodex := true
	claudeACP := stubHarness(t, home, "claude-agent-acp")
	codexACP := stubHarness(t, home, "codex-acp")
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect: func() (Detection, Blocked) {
			return Detection{
				HarnessClaude: stubHarness(t, home, HarnessClaude),
				HarnessCodex:  stubHarness(t, home, HarnessCodex),
			}, nil
		},
		EnsureACP: func(_ context.Context, name string) (string, error) {
			called = append(called, name)
			if name == HarnessCodex && failCodex {
				return "", errors.New("offline install failed")
			}
			if name == HarnessClaude {
				return claudeACP, nil
			}
			return codexACP, nil
		},
		PortFree:       func(int) bool { return true },
		HTTPClient:     refusedHTTPClient(),
		ProbeDeadline:  20 * time.Millisecond,
		ProbeTimeout:   20 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.StopAll)

	if err := m.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "offline install failed") {
		t.Fatalf("expected codex EnsureACP error, got %v", err)
	}
	if !slices.Equal(called, []string{HarnessClaude, HarnessCodex}) {
		t.Fatalf("EnsureACP calls = %v, want [claude codex]", called)
	}
	if _, _, ok := m.Runner(HarnessClaude); !ok {
		t.Fatal("expected claude runner to start when EnsureACP succeeded")
	}
	if _, _, ok := m.Runner(HarnessCodex); ok {
		t.Fatal("codex runner must not start when EnsureACP failed")
	}
	for _, st := range m.Statuses() {
		if st.Name == HarnessCodex {
			if len(st.Reasons) != 1 || !strings.Contains(st.Reasons[0], "offline install failed") {
				t.Fatalf("codex reasons = %v, want install error", st.Reasons)
			}
		}
	}
	failCodex = false
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("second reconcile failed: %v", err)
	}
	if _, _, ok := m.Runner(HarnessCodex); !ok {
		t.Fatal("expected codex runner to start after EnsureACP succeeded")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func refusedHTTPClient() *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		}),
	}
}

func capabilitiesHTTPResponse(req *http.Request, harnessName string) *http.Response {
	body := fmt.Sprintf(`{"protocolVersion":"runner/v1","version":"test","runnerID":"build-01-%s","harnesses":[{"name":"%s","version":"1.0","ready":true}]}`, harnessName, harnessName)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

// TestReallocatesPortWhenAnotherRunnerAnswersUnauthorized: if another agent's
// runner won the loopback port between PortFree and bind, probing returns HTTP
// 401 and this manager moves its runner to the next free port in the same pass.
func TestReallocatesPortWhenAnotherRunnerAnswersUnauthorized(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	claudeBin := stubHarness(t, home, HarnessClaude)
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect:     func() (Detection, Blocked) { return Detection{HarnessClaude: claudeBin}, nil },
		EnsureACP:  func(context.Context, string) (string, error) { return claudeBin, nil },
		PortFree:   func(int) bool { return true },
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "127.0.0.1:8787" || req.URL.Host == "127.0.0.1:8788" {
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(`{"code":"unauthorized"}`)),
						Request:    req,
					}, nil
				}
				if req.URL.Host == "127.0.0.1:8789" {
					return capabilitiesHTTPResponse(req, "claude-code"), nil
				}
				return nil, fmt.Errorf("unexpected probe host %s", req.URL.Host)
			}),
		},
		ProbeDeadline:  200 * time.Millisecond,
		ProbeTimeout:   50 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.StopAll)

	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	port, _, ok := m.Runner(HarnessClaude)
	if !ok || port != DefaultBasePort+2 {
		t.Fatalf("Runner(claude) = (port=%d, ok=%v), want (%d, true)", port, ok, DefaultBasePort+2)
	}
	cfgBytes, err := os.ReadFile(filepath.Join(home, ".railgrid", "runner", HarnessClaude, "runner.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgBytes), `"listen": "127.0.0.1:8789"`) {
		t.Fatalf("runner.json did not update listen port:\n%s", cfgBytes)
	}
	var found bool
	for _, st := range m.Statuses() {
		if st.Name == HarnessClaude {
			found = true
			if !st.Ready {
				t.Fatalf("claude status = %+v, want Ready=true", st)
			}
		}
	}
	if !found {
		t.Fatal("claude missing from Statuses()")
	}
}

// TestReallocatesPortWhenChildExitsAndPortIsHeldByNonRunner: if a non-runner
// process steals the loopback port after PortFree succeeded, the child exits
// while PortFree now reports the port busy; the manager moves to the next free
// port in the same pass.
func TestReallocatesPortWhenChildExitsAndPortIsHeldByNonRunner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	claudeBin := stubHarness(t, home, HarnessClaude)
	stub := filepath.Join(t.TempDir(), "port-check-agent")
	script := "#!/bin/sh\nif grep -q '127.0.0.1:8787' \"$3\" 2>/dev/null; then exit 1; fi\nexec sleep 300\n"
	if err := os.WriteFile(stub, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	calls8787 := 0
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stub,
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect:     func() (Detection, Blocked) { return Detection{HarnessClaude: claudeBin}, nil },
		EnsureACP:  func(context.Context, string) (string, error) { return claudeBin, nil },
		PortFree: func(port int) bool {
			if port == DefaultBasePort {
				mu.Lock()
				calls8787++
				first := calls8787 == 1
				mu.Unlock()
				return first
			}
			return true
		},
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "127.0.0.1:8788" {
					return capabilitiesHTTPResponse(req, "claude-code"), nil
				}
				return nil, errors.New("connection refused")
			}),
		},
		ProbeDeadline:  1 * time.Second,
		ProbeTimeout:   50 * time.Millisecond,
		InitialBackoff: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.StopAll)

	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	port, _, ok := m.Runner(HarnessClaude)
	if !ok || port != DefaultBasePort+1 {
		t.Fatalf("Runner(claude) = (port=%d, ok=%v), want (%d, true)", port, ok, DefaultBasePort+1)
	}
	cfgBytes, err := os.ReadFile(filepath.Join(home, ".railgrid", "runner", HarnessClaude, "runner.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgBytes), `"listen": "127.0.0.1:8788"`) {
		t.Fatalf("runner.json did not update listen port:\n%s", cfgBytes)
	}
}

// TestReallocatesStickyPortIfOccupiedWhileStopped: when a harness is stopped
// and another process takes its sticky port before it is re-enabled, it moves
// to a free port while preserving its bearer token.
func TestReallocatesStickyPortIfOccupiedWhileStopped(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	claudeBin := stubHarness(t, home, HarnessClaude)
	var mu sync.Mutex
	port8787Free := true
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect:     func() (Detection, Blocked) { return Detection{HarnessClaude: claudeBin}, nil },
		EnsureACP:  func(context.Context, string) (string, error) { return claudeBin, nil },
		PortFree: func(port int) bool {
			if port == DefaultBasePort {
				mu.Lock()
				defer mu.Unlock()
				return port8787Free
			}
			return true
		},
		HTTPClient:     refusedHTTPClient(),
		ProbeDeadline:  20 * time.Millisecond,
		ProbeTimeout:   20 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.StopAll)

	ctx := context.Background()
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("initial reconcile: %v", err)
	}
	portBefore, tokenBefore, ok := m.Runner(HarnessClaude)
	if !ok || portBefore != DefaultBasePort || tokenBefore == "" {
		t.Fatalf("initial Runner(claude) = (port=%d, hasToken=%v, ok=%v)", portBefore, tokenBefore != "", ok)
	}

	m.Observe(ctx, Setting{Mode: ModeNone})
	mu.Lock()
	port8787Free = false
	mu.Unlock()
	m.Observe(ctx, Setting{Mode: ModeAuto})

	portAfter, tokenAfter, ok := m.Runner(HarnessClaude)
	if !ok || portAfter != DefaultBasePort+1 {
		t.Fatalf("Runner(claude) after port taken = (port=%d, ok=%v), want (%d, true)", portAfter, ok, DefaultBasePort+1)
	}
	if tokenAfter != tokenBefore {
		t.Error("bearer token changed when reallocating sticky port")
	}
}

// TestDoesNotReallocatePortWhenChildFailsButPortIsFree: unrelated runner crash
// loops must keep their assigned port rather than churning through ports.
func TestDoesNotReallocatePortWhenChildFailsButPortIsFree(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	claudeBin := stubHarness(t, home, HarnessClaude)
	stub := filepath.Join(t.TempDir(), "failing-agent")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stub,
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect:     func() (Detection, Blocked) { return Detection{HarnessClaude: claudeBin}, nil },
		EnsureACP:  func(context.Context, string) (string, error) { return claudeBin, nil },
		PortFree:   func(int) bool { return true },
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			}),
		},
		ProbeDeadline:  60 * time.Millisecond,
		ProbeTimeout:   20 * time.Millisecond,
		InitialBackoff: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.StopAll)

	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	m.mu.Lock()
	assigned := m.ports[HarnessClaude]
	m.mu.Unlock()
	if assigned != DefaultBasePort {
		t.Fatalf("assigned port = %d, want %d (must not churn when port is free)", assigned, DefaultBasePort)
	}
}

// TestReallocatePortDropsChildWhenExhaustedAndRecovers: if every fallback port
// in BasePort..BasePort+63 is occupied during reallocation, the manager drops
// both the child and its port entry so a later reconcile can recover cleanly
// once a port becomes free.
func TestReallocatePortDropsChildWhenExhaustedAndRecovers(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	claudeBin := stubHarness(t, home, HarnessClaude)
	var mu sync.Mutex
	freePort := DefaultBasePort
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect:     func() (Detection, Blocked) { return Detection{HarnessClaude: claudeBin}, nil },
		EnsureACP:  func(context.Context, string) (string, error) { return claudeBin, nil },
		PortFree: func(port int) bool {
			mu.Lock()
			defer mu.Unlock()
			return port == freePort
		},
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "127.0.0.1:8787" {
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(`{"code":"unauthorized"}`)),
						Request:    req,
					}, nil
				}
				if req.URL.Host == "127.0.0.1:8788" {
					return capabilitiesHTTPResponse(req, "claude-code"), nil
				}
				return nil, fmt.Errorf("unexpected probe host %s", req.URL.Host)
			}),
		},
		ProbeDeadline:  200 * time.Millisecond,
		ProbeTimeout:   50 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.StopAll)

	ctx := context.Background()
	err = m.Reconcile(ctx)
	if err == nil || !strings.Contains(err.Error(), "no free loopback port") {
		t.Fatalf("expected port exhaustion error, got %v", err)
	}
	if _, _, ok := m.Runner(HarnessClaude); ok {
		t.Fatal("Runner(claude) reported ok=true after port exhaustion")
	}
	m.mu.Lock()
	_, hasPort := m.ports[HarnessClaude]
	_, hasChild := m.children[HarnessClaude]
	m.mu.Unlock()
	if hasPort || hasChild {
		t.Fatalf("expected port and child dropped after exhaustion, got hasPort=%v hasChild=%v", hasPort, hasChild)
	}
	var found bool
	for _, st := range m.Statuses() {
		if st.Name == HarnessClaude {
			found = true
			if st.Ready {
				t.Fatalf("claude status = %+v, want Ready=false", st)
			}
			if len(st.Reasons) == 0 || !strings.Contains(st.Reasons[0], "no free loopback port") {
				t.Fatalf("claude reasons = %v, want port exhaustion message", st.Reasons)
			}
		}
	}
	if !found {
		t.Fatal("claude missing from Statuses()")
	}

	mu.Lock()
	freePort = DefaultBasePort + 1
	mu.Unlock()

	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("recovery reconcile: %v", err)
	}
	port, _, ok := m.Runner(HarnessClaude)
	if !ok || port != DefaultBasePort+1 {
		t.Fatalf("Runner(claude) after recovery = (port=%d, ok=%v), want (%d, true)", port, ok, DefaultBasePort+1)
	}
	found = false
	for _, st := range m.Statuses() {
		if st.Name == HarnessClaude {
			found = true
			if !st.Ready {
				t.Fatalf("claude status after recovery = %+v, want Ready=true", st)
			}
		}
	}
	if !found {
		t.Fatal("claude missing from Statuses() after recovery")
	}
}

// TestManagerRetriesWarmingChildAfterPendingRetry: when a supervised runner
// takes longer than ProbeDeadline to answer /runner/v1/capabilities, Run must
// re-probe after PendingRetry instead of waiting for the full Resync interval.
func TestManagerRetriesWarmingChildAfterPendingRetry(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	agyBin := stubHarness(t, home, HarnessAntigravity)
	var mu sync.Mutex
	ready := false
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect:     func() (Detection, Blocked) { return Detection{HarnessAntigravity: agyBin}, nil },
		PortFree:   func(int) bool { return true },
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				isReady := ready
				mu.Unlock()
				if !isReady {
					return nil, errors.New("connection refused")
				}
				return capabilitiesHTTPResponse(req, "antigravity"), nil
			}),
		},
		Resync:         10 * time.Second,
		PendingRetry:   50 * time.Millisecond,
		ProbeDeadline:  40 * time.Millisecond,
		ProbeTimeout:   20 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = m.Run(ctx)
	}()

	time.AfterFunc(80*time.Millisecond, func() {
		mu.Lock()
		ready = true
		mu.Unlock()
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range m.Statuses() {
			if st.Name == HarnessAntigravity && st.Ready {
				cancel()
				<-done
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	t.Fatalf("antigravity did not become ready via PendingRetry; statuses = %+v", m.Statuses())
}

// TestManagerWakeShortensResyncWhenObserveStartsWarmingChild: when Run is
// already sleeping for Resync with no pending children and Observe spawns a
// warming runner, the wake signal must shorten the sleep to PendingRetry.
func TestManagerWakeShortensResyncWhenObserveStartsWarmingChild(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	agyBin := stubHarness(t, home, HarnessAntigravity)
	var mu sync.Mutex
	ready := false
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Seed:       Setting{Mode: ModeNone},
		Detect:     func() (Detection, Blocked) { return Detection{HarnessAntigravity: agyBin}, nil },
		PortFree:   func(int) bool { return true },
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				isReady := ready
				mu.Unlock()
				if !isReady {
					return nil, errors.New("connection refused")
				}
				return capabilitiesHTTPResponse(req, "antigravity"), nil
			}),
		},
		Resync:         10 * time.Second,
		PendingRetry:   50 * time.Millisecond,
		ProbeDeadline:  40 * time.Millisecond,
		ProbeTimeout:   20 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = m.Run(ctx)
	}()

	time.Sleep(40 * time.Millisecond)
	m.Observe(ctx, Setting{Mode: ModeAuto})

	time.AfterFunc(80*time.Millisecond, func() {
		mu.Lock()
		ready = true
		mu.Unlock()
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range m.Statuses() {
			if st.Name == HarnessAntigravity && st.Ready {
				cancel()
				<-done
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	t.Fatalf("antigravity did not become ready via wake signal; statuses = %+v", m.Statuses())
}

func TestNewManagerClampsDefaultPendingRetryToResync(t *testing.T) {
	home := tempHome(t)
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect:     func() (Detection, Blocked) { return nil, nil },
		Resync:     500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.opts.PendingRetry != 500*time.Millisecond {
		t.Fatalf("PendingRetry = %v, want clamped 500ms", m.opts.PendingRetry)
	}
}

func TestManagerFallsBackToResyncWhenRunnerAnswersNotReady(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	agyBin := stubHarness(t, home, HarnessAntigravity)
	var mu sync.Mutex
	detectCalls := 0
	const persistentReason = "expected Antigravity 2.0.0, found 1.0.0"
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect: func() (Detection, Blocked) {
			mu.Lock()
			detectCalls++
			mu.Unlock()
			return Detection{HarnessAntigravity: agyBin}, nil
		},
		PortFree: func(int) bool { return true },
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				body := fmt.Sprintf(`{"protocolVersion":%q,"runnerID":"build-01-antigravity","version":"1.0.0","harnesses":[{"name":"antigravity","version":"1.0.0","ready":false,"reasons":[%q]}]}`,
					runner.ProtocolVersion, persistentReason)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			}),
		},
		Resync:         10 * time.Second,
		PendingRetry:   30 * time.Millisecond,
		ProbeDeadline:  40 * time.Millisecond,
		ProbeTimeout:   20 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = m.Run(ctx)
	}()

	time.Sleep(200 * time.Millisecond)

	if m.hasPendingChildren() {
		cancel()
		<-done
		t.Fatal("hasPendingChildren() = true after runner answered ready=false, want false")
	}
	if got := m.nextReconcileDelay(); got != 10*time.Second {
		cancel()
		<-done
		t.Fatalf("nextReconcileDelay() = %v, want 10s", got)
	}
	mu.Lock()
	calls := detectCalls
	mu.Unlock()
	if calls != 1 {
		cancel()
		<-done
		t.Fatalf("detectCalls = %d, want 1 (should not fast-retry probed not-ready runner)", calls)
	}
	var found bool
	for _, st := range m.Statuses() {
		if st.Name == HarnessAntigravity {
			found = true
			if st.Ready {
				cancel()
				<-done
				t.Fatalf("antigravity Ready = true, want false")
			}
			if len(st.Reasons) == 0 || st.Reasons[0] != persistentReason {
				cancel()
				<-done
				t.Fatalf("antigravity Reasons = %v, want [%q]", st.Reasons, persistentReason)
			}
		}
	}
	cancel()
	<-done
	if !found {
		t.Fatal("antigravity missing from Statuses()")
	}
}

func TestManagerCapsFastRetriesForUnresponsiveRunner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	agyBin := stubHarness(t, home, HarnessAntigravity)
	var mu sync.Mutex
	detectCalls := 0
	m, err := NewManager(nil, Options{
		EdgeName:   "build-01",
		Executable: stubExecutable(t),
		Account:    RunAsAccount{Home: home, UID: InheritUID, GID: InheritUID},
		CachePath:  filepath.Join(home, "agent-build-01.harness.json"),
		Detect: func() (Detection, Blocked) {
			mu.Lock()
			detectCalls++
			mu.Unlock()
			return Detection{HarnessAntigravity: agyBin}, nil
		},
		PortFree: func(int) bool { return true },
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			}),
		},
		Resync:         10 * time.Second,
		PendingRetry:   20 * time.Millisecond,
		ProbeDeadline:  15 * time.Millisecond,
		ProbeTimeout:   10 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = m.Run(ctx)
	}()

	const wantCalls = 1 + maxPendingFastRetries
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		calls := detectCalls
		mu.Unlock()
		if calls >= wantCalls && !m.hasPendingChildren() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	time.Sleep(150 * time.Millisecond)

	mu.Lock()
	calls := detectCalls
	mu.Unlock()
	if calls != wantCalls {
		cancel()
		<-done
		t.Fatalf("detectCalls = %d, want %d (must cap fast retries)", calls, wantCalls)
	}
	if m.hasPendingChildren() {
		cancel()
		<-done
		t.Fatal("hasPendingChildren() = true after exhausting fast retries, want false")
	}
	if got := m.nextReconcileDelay(); got != 10*time.Second {
		cancel()
		<-done
		t.Fatalf("nextReconcileDelay() = %v, want 10s", got)
	}
	cancel()
	<-done
}

// TestObserveFoldersUpdatesRunnerConfigWithoutRestart verifies that adding,
// changing, or removing spec.folders updates runner.json on disk without
// restarting the supervised runner child, while non-folder changes (such as
// permissionMode) still trigger a restart.
func TestObserveFoldersUpdatesRunnerConfigWithoutRestart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs a supervised child as the test's own account")
	}
	home := tempHome(t)
	agyBin := stubHarness(t, home, HarnessAntigravity)
	folderA := t.TempDir()
	folderB := t.TempDir()
	if realA, err := filepath.EvalSymlinks(folderA); err == nil {
		folderA = realA
	}
	if realB, err := filepath.EvalSymlinks(folderB); err == nil {
		folderB = realB
	}
	m := testManagerBlocked(t, home, func() (Detection, Blocked) {
		return Detection{HarnessAntigravity: agyBin}, nil
	})
	defer m.StopAll()

	if err := m.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial := running(m)
	if initial[HarnessAntigravity] == 0 {
		t.Fatalf("expected running antigravity child, got %+v", initial)
	}
	c := m.children[HarnessAntigravity]
	oldSup := c.sup
	pid := oldSup.Snapshot().Starts
	if pid != 1 {
		t.Fatalf("initial starts = %d, want 1", pid)
	}

	readFolders := func() []struct {
		ID string `json:"id"`
	} {
		t.Helper()
		raw, err := os.ReadFile(c.configPath())
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			EnrolledFolders []struct {
				ID string `json:"id"`
			} `json:"enrolledFolders"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg.EnrolledFolders
	}

	// Add folderA.
	m.ObserveFolders(t.Context(), []FolderSpec{{ID: "alpha", Path: folderA, DefaultMode: FolderModeDirect, AllowDirect: true}})
	if got := readFolders(); len(got) != 1 || got[0].ID != "alpha" {
		t.Fatalf("runner.json enrolledFolders after add = %+v, want [alpha]", got)
	}
	if c.sup != oldSup {
		t.Fatal("runner supervisor replaced on folder add")
	}
	if starts := c.sup.Snapshot().Starts; starts != 1 {
		t.Fatalf("starts after folder add = %d, want 1", starts)
	}

	// Replace folderA with folderB.
	m.ObserveFolders(t.Context(), []FolderSpec{{ID: "beta", Path: folderB, DefaultMode: FolderModeDirect, AllowDirect: true}})
	if got := readFolders(); len(got) != 1 || got[0].ID != "beta" {
		t.Fatalf("runner.json enrolledFolders after replace = %+v, want [beta]", got)
	}
	if c.sup != oldSup {
		t.Fatal("runner supervisor replaced on folder replace")
	}
	if starts := c.sup.Snapshot().Starts; starts != 1 {
		t.Fatalf("starts after folder replace = %d, want 1", starts)
	}

	// Remove all folders.
	m.ObserveFolders(t.Context(), nil)
	if got := readFolders(); len(got) != 0 {
		t.Fatalf("runner.json enrolledFolders after clear = %+v, want empty", got)
	}
	if c.sup != oldSup {
		t.Fatal("runner supervisor replaced on folder clear")
	}
	if starts := c.sup.Snapshot().Starts; starts != 1 {
		t.Fatalf("starts after folder clear = %d, want 1", starts)
	}

	// Verify non-folder change (permissionMode) still restarts the runner.
	m.Observe(t.Context(), Setting{Mode: ModeAuto, PermissionMode: PermissionBypass})
	if c.sup == nil || c.sup == oldSup {
		t.Fatal("expected new runner supervisor after permissionMode change")
	}
	if oldSup.Snapshot().Alive {
		t.Fatal("expected previous runner supervisor to be stopped after permissionMode change")
	}
}
