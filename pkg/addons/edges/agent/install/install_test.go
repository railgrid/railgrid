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

package install

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

type recorder struct{ commands []string }

func (r *recorder) run(name string, args ...string) error {
	r.commands = append(r.commands, name+" "+strings.Join(args, " "))
	return nil
}

func edge(resource string) agentapi.Credential {
	return agentapi.Credential{Name: "srv-1", Resource: resource, ClusterID: "abc", HubURL: "https://kcp.example", Token: "t"}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// A user's unit runs the agent with the flags it was given and reads the
// credential from a file of the user's alone; the unit never holds it.
func TestInstallSystemdUser(t *testing.T) {
	home := tempHome(t)
	rec := &recorder{}
	var out bytes.Buffer
	err := Install(Options{
		Credential: "c3VwZXItc2VjcmV0", Edge: edge(agentapi.ResourceLinuxServers),
		Binary: "/usr/local/bin/railgrid-agent", Args: []string{"--label=team=a b", "--harness=claude"},
		GOOS: "linux", Home: home, Out: &out, Run: rec.run,
	})
	if err != nil {
		t.Fatal(err)
	}
	unitPath := filepath.Join(home, ".config/systemd/user/railgrid-agent.service")
	unit, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	credentialPath := filepath.Join(home, ".config/railgrid-agent/railgrid-agent.credential")
	for _, want := range []string{
		"ExecStart=/usr/local/bin/railgrid-agent --credential-file " + credentialPath + ` "--label=team=a b" --harness=claude`,
		"WantedBy=default.target",
	} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("the unit lacks %q:\n%s", want, unit)
		}
	}
	if strings.Contains(string(unit), "c3VwZXItc2VjcmV0") || strings.Contains(string(unit), "state-dir") {
		t.Errorf("the unit holds the credential or a root state dir:\n%s", unit)
	}
	if got, _ := os.ReadFile(credentialPath); strings.TrimSpace(string(got)) != "c3VwZXItc2VjcmV0" {
		t.Errorf("credential file = %q", got)
	}
	if m := mode(t, credentialPath); m != 0o600 {
		t.Errorf("credential mode %o, want 600", m)
	}
	if m := mode(t, filepath.Dir(credentialPath)); m != 0o700 {
		t.Errorf("credential directory mode %o, want 700", m)
	}
	want := []string{"systemctl --user daemon-reload", "systemctl --user enable railgrid-agent.service", "systemctl --user restart railgrid-agent.service"}
	if strings.Join(rec.commands, "|") != strings.Join(want, "|") {
		t.Errorf("ran %q, want %q", rec.commands, want)
	}
	if !strings.Contains(out.String(), "enable-linger") {
		t.Errorf("no word about starting at boot:\n%s", out.String())
	}

	rec.commands = nil
	if err := Uninstall(UninstallOptions{GOOS: "linux", Home: home, Out: &out, Run: rec.run}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{unitPath, credentialPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", path, err)
		}
	}
	if err := Uninstall(UninstallOptions{GOOS: "linux", Home: home, Out: &out, Run: rec.run}); err == nil {
		t.Error("uninstalling what is not installed succeeded")
	}
}

// Root's unit is a system unit with the agent's state under /var/lib.
func TestSystemdUnitRoot(t *testing.T) {
	unit := systemdUnit(Options{Edge: edge(agentapi.ResourceLinuxServers), Binary: "/usr/local/bin/railgrid-agent", Root: true}, "/etc/railgrid-agent/railgrid-agent.credential")
	for _, want := range []string{"--state-dir /var/lib/railgrid-agent", "StateDirectory=railgrid-agent", "WantedBy=multi-user.target", "Environment=HOME=/root"} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit lacks %q:\n%s", want, unit)
		}
	}
	unit = systemdUnit(Options{Edge: edge(agentapi.ResourceLinuxServers), Binary: "/b", Root: true, Args: []string{"--state-dir=/srv/agent"}}, "/c")
	if strings.Contains(unit, "/var/lib/railgrid-agent ") {
		t.Errorf("--state-dir was overridden:\n%s", unit)
	}
}

func TestSystemdQuote(t *testing.T) {
	for in, want := range map[string]string{
		"--harness=claude": "--harness=claude",
		"a b":              `"a b"`,
		`say "hi"`:         `"say \"hi\""`,
		"100%":             "100%%",
		"$HOME":            "$$HOME",
		"":                 `""`,
	} {
		if got := systemdQuote(in); got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// A user's LaunchAgent runs as that user, holds no secret, and is found
// again by uninstall without naming the edge.
func TestInstallLaunchdUser(t *testing.T) {
	home := tempHome(t)
	rec := &recorder{}
	var out bytes.Buffer
	err := Install(Options{
		Credential: "c3VwZXItc2VjcmV0", Edge: edge(agentapi.ResourceMacOSServers),
		Binary: "/usr/local/bin/railgrid-agent", Args: []string{"--label=a=<b>"},
		GOOS: "darwin", Home: home, UID: 501, Out: &out, Run: rec.run,
	})
	if err != nil {
		t.Fatal(err)
	}
	plistPath := filepath.Join(home, "Library/LaunchAgents/com.railgrid.agent.srv-1.plist")
	plist, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plist), "c3VwZXItc2VjcmV0") || strings.Contains(string(plist), "UserName") {
		t.Errorf("the job holds the credential or a UserName:\n%s", plist)
	}
	if !strings.Contains(string(plist), "<string>--label=a=&lt;b&gt;</string>") {
		t.Errorf("the job's arguments are not escaped:\n%s", plist)
	}
	credentialPath := filepath.Join(home, ".railgrid/com.railgrid.agent.srv-1.credential")
	if m := mode(t, credentialPath); m != 0o600 {
		t.Errorf("credential mode %o, want 600", m)
	}
	want := []string{"launchctl bootout gui/501/com.railgrid.agent.srv-1", "launchctl bootstrap gui/501 " + plistPath}
	if strings.Join(rec.commands, "|") != strings.Join(want, "|") {
		t.Errorf("ran %q, want %q", rec.commands, want)
	}

	rec.commands = nil
	if err := Uninstall(UninstallOptions{GOOS: "darwin", Home: home, UID: 501, Out: &out, Run: rec.run}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{plistPath, credentialPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", path, err)
		}
	}
	if len(rec.commands) != 1 || rec.commands[0] != "launchctl bootout gui/501/com.railgrid.agent.srv-1" {
		t.Errorf("ran %q", rec.commands)
	}
}

func TestInstallRefuses(t *testing.T) {
	home := tempHome(t)
	base := Options{Credential: "x", Binary: "/usr/local/bin/railgrid-agent", Home: home, Out: &bytes.Buffer{}, Run: (&recorder{}).run}
	for name, o := range map[string]Options{
		"a Kubernetes edge":        with(base, func(o *Options) { o.Edge, o.GOOS = edge(agentapi.ResourceKubernetesClusters), "linux" }),
		"a Mac's edge on Linux":    with(base, func(o *Options) { o.Edge, o.GOOS = edge(agentapi.ResourceMacOSServers), "linux" }),
		"a Linux edge on a Mac":    with(base, func(o *Options) { o.Edge, o.GOOS = edge(agentapi.ResourceLinuxServers), "darwin" }),
		"root on a Mac, no worker": with(base, func(o *Options) { o.Edge, o.GOOS, o.Root = edge(agentapi.ResourceMacOSServers), "darwin", true }),
		"a worker without root": with(base, func(o *Options) {
			o.Edge, o.GOOS, o.WorkerUser = edge(agentapi.ResourceMacOSServers), "darwin", "nobody"
		}),
		"a relative binary": with(base, func(o *Options) {
			o.Edge, o.GOOS, o.Binary = edge(agentapi.ResourceLinuxServers), "linux", "railgrid-agent"
		}),
		"windows":                    with(base, func(o *Options) { o.Edge, o.GOOS = edge(agentapi.ResourceLinuxServers), "windows" }),
		"a unit name that is a path": with(base, func(o *Options) { o.Edge, o.GOOS, o.UnitName = edge(agentapi.ResourceLinuxServers), "linux", "../x" }),
	} {
		if err := Install(o); err == nil {
			t.Errorf("%s: installed", name)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("a refused install wrote %v", entries)
	}
}

func with(o Options, change func(*Options)) Options {
	change(&o)
	return o
}

// tempHome is a temporary home without symlinks in its path (macOS's /var
// is one), which the writes refuse.
func tempHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return home
}
