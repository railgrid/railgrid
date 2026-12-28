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
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeExec records the commands it is given instead of running them, and
// answers each with the output of the longest prefix it was told.
type fakeExec struct {
	mu      sync.Mutex
	calls   []string
	answers map[string]string
	fails   map[string]error
}

func (f *fakeExec) exec(_ context.Context, c command) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := c.String()
	f.calls = append(f.calls, line)
	best := ""
	for prefix := range f.fails {
		if strings.HasPrefix(line, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	if best != "" {
		return nil, f.fails[best]
	}
	for prefix := range f.answers {
		if strings.HasPrefix(line, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	return []byte(f.answers[best]), nil
}

func (f *fakeExec) called(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// testEnvironment is a local railgrid of a temporary home, whose commands
// fake answers.
func testEnvironment(t *testing.T, f *fakeExec) (*environment, *bytes.Buffer) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	var out bytes.Buffer
	e, err := newEnvironment(&out, defaultCluster)
	if err != nil {
		t.Fatal(err)
	}
	e.exec = f.exec
	e.rt = "docker"
	e.ui.in, e.ui.interactive = strings.NewReader(""), false
	return e, &out
}

// --name names a directory local down deletes: only a plain name is taken.
func TestValidateName(t *testing.T) {
	for _, name := range []string{"railgrid-local", "second", "a", "x1-2"} {
		if err := validateName(name); err != nil {
			t.Errorf("validateName(%q) = %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", "../..", "a/b", "ca", "UPPER", "-x", "x-", "a b", strings.Repeat("a", 51)} {
		if err := validateName(name); err == nil {
			t.Errorf("validateName(%q) accepted it", name)
		}
	}
}

// down deletes the cluster without touching ~/.kube/config, then the state;
// the CA stays.
func TestDown(t *testing.T) {
	f := &fakeExec{answers: map[string]string{"kind get clusters": "railgrid-local\nother\n"}}
	e, out := testEnvironment(t, f)
	t.Cleanup(func() { lookPath = defaultLookPath })
	lookPath = func(string) (string, error) { return "/bin/true", nil }
	if err := os.MkdirAll(e.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureCA(e.caDir); err != nil {
		t.Fatal(err)
	}
	unlock, err := e.lock()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.down(context.Background(), unlock, false); err != nil {
		t.Fatal(err)
	}
	want := "kind delete cluster --name railgrid-local --kubeconfig " + e.kubeconfig
	if !f.called(want) {
		t.Errorf("down ran %v, want %q", f.calls, want)
	}
	if _, err := os.Stat(e.state); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state directory is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.caDir, caCertFile)); err != nil {
		t.Errorf("the CA was deleted without --purge: %v", err)
	}
	if !strings.Contains(out.String(), "--purge deletes it") {
		t.Errorf("down said:\n%s", out.String())
	}
}

var defaultLookPath = lookPath

// The operator chart of a registry is pulled by its version, without the "v";
// a chart of a checkout has none.
func TestOperatorArgs(t *testing.T) {
	e := &environment{settings: settings{Version: "v0.4.15"}, upOptions: upOptions{chart: defaultChart}}
	args := strings.Join(e.operatorArgs(), " ")
	for _, want := range []string{"upgrade --install railgrid-operator " + defaultChart, "--set image.tag=v0.4.15", "--version 0.4.15", "--wait --timeout 5m0s"} {
		if !strings.Contains(args, want) {
			t.Errorf("operator args %q lack %q", args, want)
		}
	}
	e.chart, e.Version = "deploy/charts/railgrid-operator", "local"
	if args := strings.Join(e.operatorArgs(), " "); strings.Contains(args, "--version") {
		t.Errorf("a chart of a checkout is given a version: %s", args)
	}
}

func TestGatewayPort(t *testing.T) {
	port, err := gatewayPort([]byte(`{"6443/tcp":[{"HostIp":"127.0.0.1","HostPort":"52011"}],"30443/tcp":[{"HostIp":"127.0.0.1","HostPort":"30443"}]}`))
	if err != nil || port != 30443 {
		t.Errorf("gatewayPort = %d, %v", port, err)
	}
	if _, err := gatewayPort([]byte(`{"6443/tcp":[{"HostIp":"127.0.0.1","HostPort":"52011"}]}`)); err == nil {
		t.Error("a node without the Gateway's port gave one")
	}
}

// A cluster that is there keeps the port it was made with, whatever --port
// says now and whatever settings.json says.
func TestChoosePortKeepsTheCluster(t *testing.T) {
	f := &fakeExec{answers: map[string]string{
		"kind get clusters": "railgrid-local\n",
		"docker inspect --format {{json .HostConfig.PortBindings}}": `{"31000/tcp":[{"HostIp":"127.0.0.1","HostPort":"31000"}]}`,
	}}
	e, out := testEnvironment(t, f)
	e.Port, e.portSet = 30443, true
	if err := e.choosePort(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.Port != 31000 {
		t.Errorf("port = %d, want the cluster's 31000", e.Port)
	}
	if !strings.Contains(out.String(), "keeping port 31000") {
		t.Errorf("the change was not said:\n%s", out.String())
	}
}

// Without --port, a port in use is replaced by the next free one; with it,
// it is an error.
func TestChoosePortInUse(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	busy := l.Addr().(*net.TCPAddr).Port
	if busy < nodePortMin || busy >= nodePortMax {
		t.Skipf("the free port the system gave, %d, is outside the NodePort range", busy)
	}
	f := &fakeExec{answers: map[string]string{"kind get clusters": ""}}
	e, _ := testEnvironment(t, f)
	e.Port = busy
	if err := e.choosePort(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.Port == busy {
		t.Errorf("kept port %d, which is in use", busy)
	}
	e.Port, e.portSet = busy, true
	if err := e.choosePort(context.Background()); err == nil {
		t.Error("--port of a port in use was taken")
	}
}

// An add-on left out of --addons on a later run is deleted, and with it what
// only it needed.
func TestPruneAddons(t *testing.T) {
	f := &fakeExec{answers: map[string]string{"kubectl --kubeconfig": ""}}
	e, _ := testEnvironment(t, f)
	f.answers["kubectl --kubeconfig "+e.kubeconfig+" -n railgrid get platformaddons"] = "edges agents infrastructure"
	e.Addons = []string{"edges"}
	if err := e.pruneAddons(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"delete platformaddon.operator.railgrid.ai agents",
		"delete platformaddon.operator.railgrid.ai infrastructure",
		"delete runtimecluster.operator.railgrid.ai local",
		"delete namespace " + studioNamespace,
	} {
		if !slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, want) }) {
			t.Errorf("prune did not %s: %v", want, f.calls)
		}
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "platformaddon.operator.railgrid.ai edges") }) {
		t.Error("prune deleted an add-on that is wanted")
	}
}

// A second run on a cluster with this Envoy Gateway skips its downloads.
func TestEnvoyGatewayInstalled(t *testing.T) {
	f := &fakeExec{answers: map[string]string{}}
	e, _ := testEnvironment(t, f)
	list := "helm --kubeconfig " + e.kubeconfig + " list"
	f.answers[list] = `[{"name":"envoy-gateway","app_version":"` + envoyGatewayVersion + `","status":"deployed"}]`
	if !e.envoyGatewayInstalled(context.Background()) {
		t.Error("the installed release does not count")
	}
	f.answers[list] = `[{"name":"envoy-gateway","app_version":"v1.0.0","status":"deployed"}]`
	if e.envoyGatewayInstalled(context.Background()) {
		t.Error("another version counts as installed")
	}
	f.answers[list] = `[]`
	if e.envoyGatewayInstalled(context.Background()) {
		t.Error("no release counts as installed")
	}
}

// hack/dev/operator-e2e.sh sets up the same cluster; it has to install the
// same versions.
func TestVersionsMatchTheE2EScript(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "hack", "dev", "operator-e2e.sh"))
	if err != nil {
		t.Skipf("no e2e script: %v", err)
	}
	for variable, want := range map[string]string{"GATEWAY_API_VERSION": gatewayAPIVersion, "ENVOY_GATEWAY_VERSION": envoyGatewayVersion} {
		m := regexp.MustCompile(`\$\{` + variable + `:-([^}]+)\}`).FindSubmatch(script)
		if m == nil {
			t.Errorf("operator-e2e.sh does not set %s", variable)
			continue
		}
		if string(m[1]) != want {
			t.Errorf("operator-e2e.sh installs %s %s, railgrid local %s", variable, m[1], want)
		}
	}
}

func TestCheckTools(t *testing.T) {
	missing := func(tool string) (string, error) {
		if tool == "kind" || tool == "helm" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + tool, nil
	}
	err := checkTools(missing, "darwin", "kind", "kubectl", "helm")
	if err == nil {
		t.Fatal("missing tools were not reported")
	}
	for _, want := range []string{"  kind     brew install kind", "  helm     brew install helm"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "kubectl") {
		t.Errorf("an installed tool is reported:\n%v", err)
	}
	if got := installHint("kind", "windows"); !strings.Contains(got, "winget") {
		t.Errorf("Windows' hint for kind = %q", got)
	}
}

func TestDetectRuntime(t *testing.T) {
	only := func(names ...string) func(string) (string, error) {
		return func(name string) (string, error) {
			if slices.Contains(names, name) {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}
	if rt, err := detectRuntime(only("docker", "podman")); err != nil || rt.name != "docker" || rt.env != nil {
		t.Errorf("with both: %+v, %v", rt, err)
	}
	if rt, err := detectRuntime(only("podman")); err != nil || rt.name != "podman" || !slices.Contains(rt.env, "KIND_EXPERIMENTAL_PROVIDER=podman") {
		t.Errorf("with podman: %+v, %v", rt, err)
	}
	if _, err := detectRuntime(only()); err == nil || !strings.Contains(err.Error(), "has no Docker") {
		t.Errorf("with neither: %v", err)
	}
}

func TestCheckVersion(t *testing.T) {
	for _, tc := range []struct {
		tool, printed string
		ok            bool
	}{
		{"kind", "kind v0.33.0 go1.27.1 darwin/arm64", true},
		{"kind", "kind v0.20.0 go1.20 linux/amd64", false},
		{"helm", "v3.19.0+g3d8990f", true},
		{"helm", "v4.0.1+gabc", true},
		{"helm", "v3.7.2+g663a896", false},
		{"kind", "something else", true},
		{"kubectl", "v1.0.0", true},
	} {
		if err := checkVersion(tc.tool, tc.printed); (err == nil) != tc.ok {
			t.Errorf("checkVersion(%s, %q) = %v", tc.tool, tc.printed, err)
		}
	}
}

func TestParseRuntimeInfo(t *testing.T) {
	docker, err := parseRuntimeInfo("docker", []byte(`{"NCPU":2,"MemTotal":4294967296,"OperatingSystem":"Docker Desktop","DockerRootDir":"/var/lib/docker"}`))
	if err != nil || docker.CPUs != 2 || docker.Memory != 4<<30 || docker.Product != "Docker Desktop" {
		t.Errorf("docker = %+v, %v", docker, err)
	}
	warnings := resourceWarnings(docker, 0)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "Docker Desktop has 2 CPUs and 4.0 GB") || !strings.Contains(warnings[0], "Settings, Resources") {
		t.Errorf("warnings = %q", warnings)
	}
	if _, err := parseRuntimeInfo("docker", []byte(`{"ServerErrors":["Cannot connect to the Docker daemon"]}`)); err == nil {
		t.Error("a daemon that does not answer parses")
	}
	podman, err := parseRuntimeInfo("podman", []byte(`{"host":{"cpus":8,"memTotal":17179869184},"store":{"graphRoot":"/var/lib/containers"}}`))
	if err != nil || podman.CPUs != 8 || podman.Memory != 16<<30 {
		t.Errorf("podman = %+v, %v", podman, err)
	}
	if w := resourceWarnings(podman, 100<<30); len(w) != 0 {
		t.Errorf("a big enough machine is warned about: %q", w)
	}
	if w := resourceWarnings(podman, 5<<30); len(w) != 1 || !strings.Contains(w[0], "free disk space") {
		t.Errorf("a full disk is not warned about: %q", w)
	}
}

func TestInotifyWarnings(t *testing.T) {
	low := func(path string) ([]byte, error) {
		if strings.HasSuffix(path, "max_user_instances") {
			return []byte("128\n"), nil
		}
		return []byte("1048576\n"), nil
	}
	w := inotifyWarnings(low)
	if len(w) != 1 || !strings.Contains(w[0], "sudo sysctl fs.inotify.max_user_instances=512") || strings.Contains(w[0], "max_user_watches") {
		t.Errorf("warnings = %q", w)
	}
	if w := inotifyWarnings(func(string) ([]byte, error) { return nil, os.ErrNotExist }); w != nil {
		t.Errorf("no /proc gave %q", w)
	}
}

func TestDNSWarning(t *testing.T) {
	ok := func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	if w := dnsWarning(context.Background(), ok, "linux"); w != "" {
		t.Errorf("a name that resolves is warned about: %s", w)
	}
	blocked := func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") }
	w := dnsWarning(context.Background(), blocked, "windows")
	if !strings.Contains(w, `C:\Windows\System32\drivers\etc\hosts`) || !strings.Contains(w, "127.0.0.1 "+consoleHost+" "+apiHost) {
		t.Errorf("warning = %s", w)
	}
}

// Trusting is the system's own commands, and undoing it removes what was
// added.
func TestPlanTrust(t *testing.T) {
	ca := caIdentity{file: "/home/me/.railgrid/local/ca/ca.crt", sha1: "ABCD", serial: "1f"}
	none := func(string) (string, error) { return "", errors.New("not found") }
	has := func(tools ...string) func(string) (string, error) {
		return func(name string) (string, error) {
			if slices.Contains(tools, name) {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}
	exists := func(paths ...string) func(string) bool {
		return func(p string) bool { return slices.Contains(paths, p) }
	}
	noGlob := func(string) ([]string, error) { return nil, nil }
	lines := func(p trustPlan) string {
		var out []string
		for _, c := range p.commands {
			out = append(out, c.String())
		}
		return strings.Join(out, "\n")
	}

	for _, tc := range []struct {
		name string
		env  trustEnv
		add  bool
		want string
	}{
		{"macOS", trustEnv{goos: "darwin", home: "/Users/me", lookPath: none, exists: exists(), glob: noGlob}, true,
			"security add-trusted-cert -r trustRoot -k /Users/me/Library/Keychains/login.keychain-db " + ca.file},
		{"macOS undo", trustEnv{goos: "darwin", home: "/Users/me", lookPath: none, exists: exists(), glob: noGlob}, false,
			"security remove-trusted-cert " + ca.file + "\nsecurity delete-certificate -Z ABCD /Users/me/Library/Keychains/login.keychain-db"},
		{"Windows", trustEnv{goos: "windows", lookPath: none, exists: exists(), glob: noGlob}, true,
			"certutil -user -addstore Root " + ca.file},
		{"Windows undo", trustEnv{goos: "windows", lookPath: none, exists: exists(), glob: noGlob}, false,
			"certutil -user -delstore Root 1f"},
		{"Debian", trustEnv{goos: "linux", home: "/home/me", lookPath: has("update-ca-certificates"),
			exists: exists("/usr/local/share/ca-certificates"), glob: noGlob}, true,
			"sudo cp " + ca.file + " /usr/local/share/ca-certificates/railgrid-local.crt\nsudo update-ca-certificates"},
		{"Fedora as root", trustEnv{goos: "linux", home: "/root", root: true, lookPath: has("update-ca-trust"),
			exists: exists("/etc/pki/ca-trust/source/anchors"), glob: noGlob}, true,
			"cp " + ca.file + " /etc/pki/ca-trust/source/anchors/railgrid-local.pem\nupdate-ca-trust extract"},
		{"Arch undo", trustEnv{goos: "linux", home: "/home/me", lookPath: has("trust"), exists: exists(), glob: noGlob}, false,
			"sudo trust anchor --remove " + ca.file},
		{"Debian with Chrome and Firefox", trustEnv{goos: "linux", home: "/home/me", lookPath: has("update-ca-certificates", "certutil"),
			exists: exists("/usr/local/share/ca-certificates", "/home/me/.pki/nssdb/cert9.db"),
			glob: func(pattern string) ([]string, error) {
				if strings.HasPrefix(pattern, "/home/me/.mozilla") {
					return []string{"/home/me/.mozilla/firefox/x.default/cert9.db"}, nil
				}
				return nil, nil
			}}, true,
			"sudo cp " + ca.file + " /usr/local/share/ca-certificates/railgrid-local.crt\nsudo update-ca-certificates\n" +
				"certutil -A -d sql:/home/me/.pki/nssdb -t C,, -n railgrid local CA -i " + ca.file + "\n" +
				"certutil -A -d sql:/home/me/.mozilla/firefox/x.default -t C,, -n railgrid local CA -i " + ca.file},
		{"WSL", trustEnv{goos: "linux", wsl: true, home: "/home/me", winCA: `\\wsl$\Ubuntu\ca.crt`, lookPath: has("update-ca-certificates"),
			exists: exists("/usr/local/share/ca-certificates"), glob: noGlob}, true,
			"sudo cp " + ca.file + " /usr/local/share/ca-certificates/railgrid-local.crt\nsudo update-ca-certificates\n" +
				`certutil.exe -user -addstore Root \\wsl$\Ubuntu\ca.crt`},
	} {
		if got := lines(planTrust(tc.env, ca, tc.add)); got != tc.want {
			t.Errorf("%s: got\n%s\nwant\n%s", tc.name, got, tc.want)
		}
	}

	// Firefox without certutil: a note, not a command.
	p := planTrust(trustEnv{goos: "linux", home: "/home/me", lookPath: none, exists: exists("/home/me/.pki/nssdb/cert9.db"), glob: noGlob}, ca, true)
	if len(p.commands) != 0 || len(p.notes) != 2 || !strings.Contains(p.notes[1], "libnss3-tools") {
		t.Errorf("without tools: %v, notes %q", p.commands, p.notes)
	}
}

func TestIdentify(t *testing.T) {
	dir := t.TempDir()
	if _, err := ensureCA(dir); err != nil {
		t.Fatal(err)
	}
	ca, err := identify(filepath.Join(dir, caCertFile))
	if err != nil || len(ca.sha1) != 40 || ca.serial == "" {
		t.Errorf("identify = %+v, %v", ca, err)
	}
	if _, err := identify(filepath.Join(t.TempDir(), caCertFile)); err == nil {
		t.Error("a CA that is not there is identified")
	}
}

// A CA whose key is not its own (a run stopped between writing the two) is
// made again.
func TestCAWithAnotherKey(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	for _, d := range []string{dir, other} {
		if _, err := ensureCA(d); err != nil {
			t.Fatal(err)
		}
	}
	key, err := os.ReadFile(filepath.Join(other, caKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, caKeyFile), key, 0o600); err != nil {
		t.Fatal(err)
	}
	if ca, _, err := loadCA(dir); err != nil || ca != nil {
		t.Errorf("loadCA of a mismatched pair = %v, %v", ca, err)
	}
	made, err := ensureCA(dir)
	if err != nil || !made {
		t.Errorf("ensureCA did not replace it: %v, %v", made, err)
	}
}

// A second command waits for the first. A lock file left by a command that
// is gone (its process id still in it) is no lock: the operating system
// released it with the process.
func TestLock(t *testing.T) {
	e, _ := testEnvironment(t, &fakeExec{})
	if err := os.MkdirAll(e.state, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.state, lockFileName)
	if err := os.WriteFile(path, []byte("2147483646"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, err := e.lock()
	if err != nil {
		t.Fatalf("a lock file nobody holds was not taken: %v", err)
	}
	// The lock is the file's, not the process's: a second open of it,
	// as another command would make, is refused, and says who holds it.
	_, err = e.lock()
	if err == nil || !strings.Contains(err.Error(), "another railgrid local command") ||
		!strings.Contains(err.Error(), fmt.Sprintf("process %d", os.Getpid())) {
		t.Errorf("a held lock: %v", err)
	}
	unlock()
	again, err := e.lock()
	if err != nil {
		t.Fatalf("a released lock was not taken: %v", err)
	}
	again()
}

func TestKubeconfigCommand(t *testing.T) {
	for _, tc := range []struct{ goos, path, want string }{
		{"darwin", "/Users/me/.railgrid/local/x/kubeconfig", "export KUBECONFIG=/Users/me/.railgrid/local/x/kubeconfig"},
		{"linux", "/home/a b/kubeconfig", "export KUBECONFIG='/home/a b/kubeconfig'"},
		{"windows", `C:\Users\me\.railgrid\local\x\kubeconfig`, `$env:KUBECONFIG = "C:\Users\me\.railgrid\local\x\kubeconfig"`},
	} {
		if got := kubeconfigCommand(tc.goos, tc.path); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.goos, got, tc.want)
		}
	}
}

func TestBrowserCommand(t *testing.T) {
	for _, tc := range []struct {
		goos string
		wsl  bool
		want string
	}{
		{"darwin", false, "open"},
		{"windows", false, "rundll32"},
		{"linux", false, "xdg-open"},
		{"linux", true, "wslview"},
		{"plan9", false, ""},
	} {
		if name, _ := browserCommand(tc.goos, tc.wsl, "https://x"); name != tc.want {
			t.Errorf("%s (wsl %v): %q, want %q", tc.goos, tc.wsl, name, tc.want)
		}
	}
}

func TestLatestRelease(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			http.Error(w, "no agent", http.StatusForbidden)
			return
		}
		_, _ = fmt.Fprint(w, `{"tag_name":"v0.4.15"}`)
	}))
	defer srv.Close()
	if v, err := latestRelease(context.Background(), srv.URL); err != nil || v != "v0.4.15" {
		t.Errorf("latestRelease = %q, %v", v, err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"tag_name":"nightly"}`)
	}))
	defer bad.Close()
	if _, err := latestRelease(context.Background(), bad.URL); err == nil {
		t.Error("a tag that is not a release was taken")
	}
}

// A failure says it is safe to run again and where the log is; a stop says
// nothing is lost.
func TestFailed(t *testing.T) {
	e, _ := testEnvironment(t, &fakeExec{})
	if err := os.MkdirAll(e.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.state, logFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := e.failed(context.Background(), errors.New("installing Envoy Gateway: boom"), "railgrid local up")
	for _, want := range []string{"installing Envoy Gateway: boom", "Running `railgrid local up` again is safe", "railgrid local down", logFile} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure lacks %q:\n%v", want, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.failed(ctx, context.Canceled, "railgrid local up"); !strings.Contains(err.Error(), "Nothing is lost") {
		t.Errorf("a stop says %v", err)
	}
	// Another cluster: starting over names it, not the default one.
	e.cluster = "second"
	if err := e.failed(context.Background(), errors.New("boom"), "railgrid local up --name second"); !strings.Contains(err.Error(), "`railgrid local down --name second`") {
		t.Errorf("the hint for another cluster: %v", err)
	}
	if e.failed(context.Background(), nil, "x") != nil {
		t.Error("no failure is one")
	}
}

// The console's row is ready once the console answers over HTTPS with the
// local CA's certificate, dialled at 127.0.0.1 whatever the name resolves to.
func TestConsoleProbe(t *testing.T) {
	e, _ := testEnvironment(t, &fakeExec{})
	if _, err := gatewayCertificate(e.caDir, e.gatewayCertDir(), []string{e.host}); err != nil {
		t.Fatal(err)
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(e.gatewayCertDir(), tlsCertFile), filepath.Join(e.gatewayCertDir(), tlsKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	var status atomic.Int32
	status.Store(http.StatusServiceUnavailable)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(int(status.Load())) }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	e.Port = srv.Listener.Addr().(*net.TCPAddr).Port

	probe := e.consoleProbe()
	if r := probe(context.Background()); r.state != stateWaiting || !strings.Contains(r.detail, "503") {
		t.Errorf("a console that answers 503: %+v", r)
	}
	status.Store(http.StatusOK)
	if r := probe(context.Background()); r.state != stateReady {
		t.Errorf("a console that answers 200: %+v", r)
	}
	srv.Close()
	if r := probe(context.Background()); r.state != stateWaiting {
		t.Errorf("a console that is gone: %+v", r)
	}
}

// An error names the command short, and the end of what it wrote.
func TestCommandErrors(t *testing.T) {
	c := command{name: "kubectl", args: []string{"--kubeconfig", "/k", "patch", "configmap", strings.Repeat("x", 100)}}
	if got := c.describe(); got != "kubectl --kubeconfig /k patch ..." {
		t.Errorf("describe = %q", got)
	}
	c = command{name: "helm", args: []string{strings.Repeat("y", 60)}}
	if got := c.describe(); len(got) > 50 || !strings.HasSuffix(got, "...") {
		t.Errorf("describe of a long argument = %q", got)
	}
	if got := lastLines("a\n\nb\nc\nd\ne\nf\n", 3); got != "d\ne\nf" {
		t.Errorf("lastLines = %q", got)
	}
}

// runProcess runs a real command: its failure carries stderr's last lines,
// and a cancelled context is the context's error.
func TestRunProcess(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	var log bytes.Buffer
	r := &runner{log: &log}
	_, err := r.run(context.Background(), nil, "/bin/sh", "-c", "echo one >&2; echo two >&2; exit 3")
	if err == nil || !strings.Contains(err.Error(), "one\n    two") {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(log.String(), "$ /bin/sh -c") || !strings.Contains(log.String(), "  | two") {
		t.Errorf("log:\n%s", log.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	// exec: the interrupt is for the tool itself. dash (Debian's sh) forks
	// sleep and acts on SIGINT only once its child exits.
	if _, err := r.run(ctx, nil, "/bin/sh", "-c", "exec sleep 10"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("an interrupted command was not stopped")
	}
	if _, err := r.run(context.Background(), nil, "railgrid-no-such-tool"); err == nil || !strings.Contains(err.Error(), "is not installed") {
		t.Errorf("a missing tool: %v", err)
	}
}

// The local CA signs for the local names only: trusted as a root, its key
// is good for nothing else. A CA made before the constraint is replaced.
func TestCANameConstraint(t *testing.T) {
	dir := t.TempDir()
	if _, err := ensureCA(dir); err != nil {
		t.Fatal(err)
	}
	ca, key, err := loadCA(dir)
	if err != nil || ca == nil {
		t.Fatalf("loadCA = %v, %v", ca, err)
	}
	if !ca.PermittedDNSDomainsCritical || !slices.Equal(ca.PermittedDNSDomains, []string{localDomain}) {
		t.Errorf("the CA's permitted domains = %v (critical %v)", ca.PermittedDNSDomains, ca.PermittedDNSDomainsCritical)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for name, ok := range map[string]bool{consoleHost: true, "x." + appsDomain: true, "bank.example.com": false} {
		leaf := &x509.Certificate{SerialNumber: serial(), DNSNames: []string{name}, NotBefore: time.Now().Add(-time.Hour),
			NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, _ := x509.ParseCertificate(der)
		if _, err := cert.Verify(x509.VerifyOptions{DNSName: name, Roots: roots}); (err == nil) != ok {
			t.Errorf("a certificate for %s verifies: %v, want %v", name, err == nil, ok)
		}
	}

	// A CA without the constraint, as railgrid local made before.
	old := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: caCommonName}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().AddDate(5, 0, 0), KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, old, old, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePEM(filepath.Join(dir, caCertFile), "CERTIFICATE", der, 0o644); err != nil {
		t.Fatal(err)
	}
	if made, err := ensureCA(dir); err != nil || !made {
		t.Errorf("a CA without the constraint was kept: %v, %v", made, err)
	}
}
