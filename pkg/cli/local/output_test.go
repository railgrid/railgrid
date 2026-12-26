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

package local

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cond is one condition as kubectl prints it, at generation 2: the
// generation of every object of objectJSON.
func cond(conditionType, status, reason, message string) string {
	return fmt.Sprintf(`{"type":%q,"status":%q,"reason":%q,"message":%q,"observedGeneration":2}`, conditionType, status, reason, message)
}

func objectJSON(kind, name string, conditions ...string) string {
	return fmt.Sprintf(`{"kind":%q,"metadata":{"name":%q,"generation":2},"status":{"conditions":[%s]}}`, kind, name, strings.Join(conditions, ","))
}

func parse(t *testing.T, items ...string) []object {
	t.Helper()
	objects, err := parseObjects([]byte(`{"kind":"List","items":[` + strings.Join(items, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return objects
}

// startingObjects is a railgrid part of the way up: the hub rolling out, one
// add-on served, one whose init failed, one waiting for another, and one the
// operator has not reported on.
func startingObjects(t *testing.T) []object {
	return parse(t,
		objectJSON("Platform", "railgrid",
			cond("IdentityReady", "True", "Ready", "Signs in with a connector"),
			cond("KCPReady", "True", "Ready", ""),
			cond("DatabaseReady", "True", "Ready", ""),
			cond("HubReady", "False", "RollingOut", "Deployment railgrid-hub has 0 of 1 replica(s) ready"),
			cond("MeteringReady", "Unknown", "Blocked", "Waiting for HubReady"),
			cond("Ready", "False", "NotReady", "HubReady is False (RollingOut): Deployment railgrid-hub has 0 of 1 replica(s) ready")),
		objectJSON("RuntimeCluster", "local",
			cond("Reachable", "True", "Reachable", ""), cond("KroReady", "True", "Available", ""),
			cond("GatewayReady", "True", "Found", ""), cond("Ready", "True", "Ready", "")),
		objectJSON("PlatformAddon", "agents",
			cond("RequirementsReady", "True", "Ready", ""),
			cond("DatabaseReady", "True", "DatabaseProvisioned", ""),
			cond("Initialized", "False", "InitFailed", "Job railgrid-addon-agents-init failed:\n  connection refused.\nIt is run again"),
			cond("Available", "Unknown", "Waiting", "Waiting for Initialized"),
			cond("Ready", "False", "NotReady", "Initialized is False (InitFailed): ...")),
		objectJSON("PlatformAddon", "edges",
			cond("RequirementsReady", "True", "Ready", ""), cond("DatabaseReady", "True", "NoDatabase", ""),
			cond("Initialized", "True", "Initialized", ""), cond("Available", "True", "ServedByHub", ""),
			cond("Ready", "True", "Ready", "")),
		objectJSON("PlatformAddon", "worksuite",
			cond("RequirementsReady", "False", "RequiredAddonsNotAvailable", "The worksuite add-on requires agents: agents is not Available"),
			cond("Ready", "False", "NotReady", "RequirementsReady is False")),
	)
}

func TestRows(t *testing.T) {
	got := rows(startingObjects(t), []string{"edges", "ai", "agents", "worksuite"}, true)
	want := []row{
		{name: "identity", state: stateReady},
		{name: "kcp", state: stateReady},
		{name: "database", state: stateReady},
		{name: "hub", state: stateWaiting, detail: "RollingOut: Deployment railgrid-hub has 0 of 1 replica(s) ready"},
		// A condition without a row of its own shows while it is not True.
		{name: "metering", state: stateWaiting, detail: "Blocked: Waiting for HubReady"},
		{name: "runtime cluster", state: stateReady},
		{name: "edges", state: stateReady},
		// No PlatformAddon read yet.
		{name: "ai", state: statePending},
		// The first condition that is not True, its message on one line.
		{name: "agents", state: stateWaiting, detail: "InitFailed: Job railgrid-addon-agents-init failed: connection refused. It is run again"},
		{name: "worksuite", state: stateWaiting, detail: "RequiredAddonsNotAvailable: The worksuite add-on requires agents: agents is not Available"},
	}
	if len(got) != len(want) {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if allReady(got) {
		t.Error("rows with some waiting count as all ready")
	}
	if names := rowNames(notReady(got)); names != "hub, metering, ai, agents, worksuite" {
		t.Errorf("not ready = %s", names)
	}
}

func TestRowsBeforeAndAfter(t *testing.T) {
	// Nothing read yet: every row there is to wait for, pending, and no
	// runtime cluster when no add-on needs one.
	got := rows(nil, []string{"edges"}, false)
	if names := rowNames(got); names != "identity, kcp, database, hub, edges" {
		t.Errorf("rows of nothing = %s", names)
	}
	for _, r := range got {
		if r.state != statePending {
			t.Errorf("row %s of nothing is %s", r.name, r.state)
		}
	}

	ready := func(kind, name string) string { return objectJSON(kind, name, cond("Ready", "True", "Ready", "")) }
	platform := objectJSON("Platform", "railgrid",
		cond("IdentityReady", "True", "Ready", ""), cond("KCPReady", "True", "Ready", ""),
		cond("DatabaseReady", "True", "Ready", ""), cond("HubReady", "True", "Ready", ""),
		cond("MeteringReady", "True", "NotConfigured", "spec.metering is not set"), cond("Ready", "True", "Ready", ""))
	// All Ready. An add-on the cluster has and settings do not name is
	// shown after those they name.
	got = rows(parse(t, platform, ready("PlatformAddon", "code"), ready("PlatformAddon", "edges")), []string{"edges"}, false)
	if names := rowNames(got); names != "identity, kcp, database, hub, edges, code" || !allReady(got) {
		t.Errorf("rows = %+v", got)
	}

	// Conditions of the generation before what was just applied say
	// nothing of it: a second `local up` waits for the operator again.
	stale := strings.ReplaceAll(platform, `"generation":2`, `"generation":3`)
	got = rows(parse(t, stale, strings.ReplaceAll(ready("PlatformAddon", "edges"), `"generation":2`, `"generation":3`)), []string{"edges"}, false)
	for _, r := range got {
		if r.state != statePending {
			t.Errorf("row %s of an older generation is %s", r.name, r.state)
		}
	}

	// A Platform that is not Ready for a reason none of its parts carries.
	got = rows(parse(t, objectJSON("Platform", "railgrid", cond("Ready", "False", "NoVersion", "spec.version is empty"))), nil, false)
	if last := got[len(got)-1]; last != (row{name: "platform", state: stateWaiting, detail: "NoVersion: spec.version is empty"}) {
		t.Errorf("rows of a Platform without a version = %+v", got)
	}
}

// Off a terminal nothing is redrawn: a row is one line when its state or
// reason changes, and there is no escape sequence.
func TestProgressNotATerminal(t *testing.T) {
	var out bytes.Buffer
	p := newProgress(&out, "  [5/5] Starting Railgrid", 20*time.Minute)
	if p.tty {
		t.Fatal("a buffer counts as a terminal")
	}
	addons := []string{"edges", "ai", "agents", "worksuite"}

	p.show(0, rows(nil, addons, true))
	if got, want := out.String(), "  [5/5] Starting Railgrid, up to 20m\n\n"; got != want {
		t.Fatalf("with nothing reported:\n%q\nwant\n%q", got, want)
	}

	starting := rows(startingObjects(t), addons, true)
	out.Reset()
	p.show(30*time.Second, starting)
	want := `  identity         ready
  kcp              ready
  database         ready
  hub              waiting  RollingOut: Deployment railgrid-hub has 0 of 1 replica(s) ready
  metering         waiting  Blocked: Waiting for HubReady
  runtime cluster  ready
  edges            ready
  agents           waiting  InitFailed: Job railgrid-addon-agents-init failed: connection refused. It is run again
  worksuite        waiting  RequiredAddonsNotAvailable: The worksuite add-on requires agents: agents is not Available
`
	if got := out.String(); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}

	// The same again, and a message that moved under the same reason:
	// nothing new.
	out.Reset()
	p.show(32*time.Second, starting)
	moved := append([]row(nil), starting...)
	moved[3].detail = "RollingOut: Deployment railgrid-hub is rolling out: 1 of 1 replica(s) are updated"
	p.show(34*time.Second, moved)
	if out.Len() != 0 {
		t.Errorf("unchanged rows were written again:\n%s", out.String())
	}

	// The hub becomes ready and the agents' init runs again: those two.
	moved[3] = row{name: "hub", state: stateReady}
	moved[8] = row{name: "agents", state: stateWaiting, detail: "InitRunning: Job railgrid-addon-agents-init is running"}
	p.show(36*time.Second, moved)
	want = `  hub              ready
  agents           waiting  InitRunning: Job railgrid-addon-agents-init is running
`
	if got := out.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Error("an escape sequence off a terminal")
	}
}

// On a terminal the block is redrawn in place: the cursor goes back up over
// what was drawn, and no line is longer than the terminal is wide.
func TestProgressTerminal(t *testing.T) {
	var out bytes.Buffer
	p := &progress{out: &out, header: "  [5/5] Starting Railgrid", wait: 20 * time.Minute, tty: true, width: 60,
		said: map[string]string{}, readyAt: map[string]time.Duration{}}
	rs := rows(startingObjects(t), []string{"edges", "agents"}, false)

	p.show(0, rs)
	first := out.String()
	if !strings.HasPrefix(first, "\r\x1b[2K") {
		t.Errorf("the first block moves the cursor up:\n%q", first)
	}
	if !strings.Contains(first, "  [5/5] Starting Railgrid, up to 20m (0s so far)") {
		t.Errorf("the block lacks its header:\n%q", first)
	}
	lines := strings.Count(first, "\n")
	if want := 2 + len(rs); lines != want {
		t.Errorf("%d lines drawn, want %d", lines, want)
	}
	for _, line := range strings.Split(first, "\n") {
		line = strings.TrimPrefix(line, "\r\x1b[2K")
		if len([]rune(line)) > p.width-1 && !strings.HasPrefix(line, "\x1b") {
			t.Errorf("a line wider than the terminal: %q", line)
		}
	}
	if !strings.Contains(first, "  hub              waiting  RollingOut: Deployment railg...\n") {
		t.Errorf("the long row is not cut to the width:\n%q", first)
	}

	out.Reset()
	p.show(65*time.Second, rs)
	if second := out.String(); !strings.HasPrefix(second, fmt.Sprintf("\x1b[%dA", lines)) || !strings.Contains(second, "(1m5s so far)") {
		t.Errorf("the second block does not redraw the first:\n%q", second)
	}
}

func TestShort(t *testing.T) {
	for d, want := range map[time.Duration]string{
		20 * time.Minute:              "20m",
		90 * time.Second:              "1m30s",
		2 * time.Hour:                 "2h",
		4*time.Second + time.Second/2: "5s",
		0:                             "0s",
	} {
		if got := short(d); got != want {
			t.Errorf("short(%v) = %s, want %s", d, got, want)
		}
	}
}

func TestWriteNotReady(t *testing.T) {
	var out bytes.Buffer
	writeNotReady(&out, 20*time.Minute, rows(startingObjects(t), []string{"edges", "ai", "agents", "worksuite"}, false), "export KUBECONFIG=/state/kubeconfig")
	want := `
Railgrid did not finish starting within 20m. Still starting:

  hub        waiting  RollingOut: Deployment railgrid-hub has 0 of 1 replica(s) ready
  metering   waiting  Blocked: Waiting for HubReady
  ai         pending
  agents     waiting  InitFailed: Job railgrid-addon-agents-init failed: connection refused. It is run again
  worksuite  waiting  RequiredAddonsNotAvailable: The worksuite add-on requires agents: agents is not Available

It may only need more time: it keeps starting, and ` + "`railgrid local status`" + ` shows how far it is.
To look at the cluster with kubectl:

  export KUBECONFIG=/state/kubeconfig

`
	if got := out.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestWriteAccess(t *testing.T) {
	a := access{
		console: "https://railgrid.127.0.0.1.sslip.io:30443/login?switch=1", api: "https://api.127.0.0.1.sslip.io:30443",
		kubeconfig: "export KUBECONFIG=/state/kubeconfig", cluster: defaultCluster, trusted: true, opened: true,
	}
	const want = `  Open      https://railgrid.127.0.0.1.sslip.io:30443/login?switch=1   (opened in your browser)
  Sign in   automatic, as the local administrator: there is no password

  Status    railgrid local status
  Stop      railgrid local stop   (frees memory, keeps everything)
  Delete    railgrid local down

For developers:
  CLI       railgrid login --server https://api.127.0.0.1.sslip.io:30443
  kubectl   export KUBECONFIG=/state/kubeconfig
`
	var out bytes.Buffer
	writeAccess(&out, a)
	if got := out.String(); got != want {
		t.Errorf("trusted: got\n%s\nwant\n%s", got, want)
	}

	// Not trusted, and another cluster: the trust step, and every command
	// names the cluster.
	a.trusted, a.opened, a.cluster = false, false, "second"
	out.Reset()
	writeAccess(&out, a)
	got := out.String()
	for _, line := range []string{
		"  Open      https://railgrid.127.0.0.1.sslip.io:30443/login?switch=1\n",
		"  Status    railgrid local status --name second\n",
		"One more step: this computer does not trust your local Railgrid yet",
		"  railgrid local trust\n",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("untrusted: lacks %q:\n%s", line, got)
		}
	}
}

// A CA made a moment ago is in no trust store, and neither is one that is
// not there: the trust step is shown.
func TestCertificateTrusted(t *testing.T) {
	caDir, dir := t.TempDir(), filepath.Join(t.TempDir(), "gateway")
	if certificateTrusted(caDir, dir, consoleHost) {
		t.Error("a certificate that is not there counts as trusted")
	}
	if _, err := gatewayCertificate(caDir, dir, []string{consoleHost}); err != nil {
		t.Fatal(err)
	}
	if certificateTrusted(caDir, dir, consoleHost) {
		t.Error("the certificate of a new CA counts as trusted")
	}
}

// Off a terminal a step is a line when it starts and one when it is done;
// on one, a spinner line that ends as the step's mark and its time.
func TestUISteps(t *testing.T) {
	var out bytes.Buffer
	u := &ui{out: &out, steps: 2}
	if err := u.step("Checking this computer", func() error {
		u.note("Docker has 8 CPUs")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	failed := u.step("Creating the local cluster", func() error { return fmt.Errorf("no") })
	if failed == nil || failed.Error() != "no" {
		t.Errorf("a failed step returned %v", failed)
	}
	want := `  [1/2] Checking this computer
        Docker has 8 CPUs
  [1/2] done in 0s
  [2/2] Creating the local cluster
`
	if got := out.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if len(u.timings) != 2 || u.timings[0].name != "Checking this computer" {
		t.Errorf("timings = %v", u.timings)
	}

	out.Reset()
	tty := &ui{out: &out, tty: true, steps: 1}
	if err := tty.step("Applying", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasSuffix(got, "\r\x1b[2K  [1/1] "+mark()+" Applying  0s\n") {
		t.Errorf("on a terminal the step ends as\n%q", got)
	}
}

func mark() string {
	_, done, _ := glyphs()
	return done
}

// A row's time is when it was first seen ready.
func TestProgressTimings(t *testing.T) {
	var out bytes.Buffer
	p := newProgress(&out, "  [1/1] Starting", time.Minute)
	p.show(time.Second, []row{{name: "hub", state: stateWaiting}})
	p.show(5*time.Second, []row{{name: "hub", state: stateReady}})
	p.show(9*time.Second, []row{{name: "hub", state: stateReady}})
	if got := p.timings(); len(got) != 1 || got[0].took != 5*time.Second {
		t.Errorf("timings = %v", got)
	}
}
