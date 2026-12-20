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
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The checks local up makes before it changes anything. A failed check is an
// error that says what to do; a check that only predicts trouble (too little
// memory) is a warning, and up goes on.

// lookPath finds a command on PATH.
var lookPath = exec.LookPath

// useRuntime picks the container runtime the commands use.
func (e *environment) useRuntime() (containerRuntime, error) {
	rt, err := detectRuntime(lookPath)
	if err != nil {
		return rt, err
	}
	e.rt, e.env = rt.name, rt.env
	return rt, nil
}

// containerRuntime is the command kind runs its node with: docker, or podman.
type containerRuntime struct {
	name string
	// env tells kind to use it.
	env []string
}

// detectRuntime picks docker when it is installed, podman otherwise.
func detectRuntime(lookPath func(string) (string, error)) (containerRuntime, error) {
	if _, err := lookPath("docker"); err == nil {
		return containerRuntime{name: "docker"}, nil
	}
	if _, err := lookPath("podman"); err == nil {
		return containerRuntime{name: "podman", env: []string{"KIND_EXPERIMENTAL_PROVIDER=podman"}}, nil
	}
	return containerRuntime{}, fmt.Errorf("this computer has no Docker: %s", installHint("docker", runtime.GOOS))
}

// checkTools says which of tools are not installed, and how to install each.
func checkTools(lookPath func(string) (string, error), goos string, tools ...string) error {
	var missing []string
	for _, tool := range tools {
		if _, err := lookPath(tool); err != nil {
			missing = append(missing, fmt.Sprintf("  %-8s %s", tool, installHint(tool, goos)))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("railgrid local needs these commands, which are not installed:\n\n%s\n\nInstall them and run this again", strings.Join(missing, "\n"))
}

// installHint says how to install tool on goos.
func installHint(tool, goos string) string {
	hints := map[string]map[string]string{
		"docker": {
			"darwin":  "install Docker Desktop (https://docs.docker.com/desktop/setup/install/mac-install/) or OrbStack (brew install orbstack), and start it",
			"windows": "install Docker Desktop (https://docs.docker.com/desktop/setup/install/windows-install/) and start it",
			"":        "install Docker (https://docs.docker.com/engine/install/) or Podman, and start it",
		},
		"kind": {
			"darwin":  "brew install kind",
			"windows": "winget install Kubernetes.kind",
			"":        "see https://kind.sigs.k8s.io/docs/user/quick-start/#installation",
		},
		"kubectl": {
			"darwin":  "brew install kubectl",
			"windows": "winget install Kubernetes.kubectl",
			"":        "see https://kubernetes.io/docs/tasks/tools/",
		},
		"helm": {
			"darwin":  "brew install helm",
			"windows": "winget install Helm.Helm",
			"":        "see https://helm.sh/docs/intro/install/",
		},
	}
	byOS, ok := hints[tool]
	if !ok {
		return "install it and make sure it is on PATH"
	}
	if hint, ok := byOS[goos]; ok {
		return hint
	}
	return byOS[""]
}

// Minimum versions of the tools: kind's node images of older releases lack
// what the operator's charts use, and helm pulls charts from OCI registries
// since 3.8.
var minimumVersions = map[string][2]int{
	"kind": {0, 27},
	"helm": {3, 8},
}

var versionPattern = regexp.MustCompile(`v?(\d+)\.(\d+)`)

// checkVersion says whether the version a tool printed is at least the
// minimum for it.
func checkVersion(tool, printed string) error {
	minimum, ok := minimumVersions[tool]
	if !ok {
		return nil
	}
	m := versionPattern.FindStringSubmatch(printed)
	if m == nil {
		return nil // an unusual build: let it try
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major > minimum[0] || (major == minimum[0] && minor >= minimum[1]) {
		return nil
	}
	return fmt.Errorf("%s %d.%d is too old: railgrid local needs %d.%d or newer (%s)",
		tool, major, minor, minimum[0], minimum[1], installHint(tool, runtime.GOOS))
}

// runtimeInfo is what the container runtime says of the machine it runs
// containers on: on macOS and Windows a virtual machine, whose size is
// set in the runtime's settings.
type runtimeInfo struct {
	CPUs     int
	Memory   int64
	Product  string
	RootDir  string
	Platform string
}

// parseRuntimeInfo reads `docker info --format json` or `podman info
// --format json`.
func parseRuntimeInfo(name string, data []byte) (runtimeInfo, error) {
	if name == "podman" {
		var info struct {
			Host struct {
				CPUs     int    `json:"cpus"`
				MemTotal int64  `json:"memTotal"`
				OS       string `json:"os"`
			} `json:"host"`
			Store struct {
				GraphRoot string `json:"graphRoot"`
			} `json:"store"`
		}
		if err := json.Unmarshal(data, &info); err != nil {
			return runtimeInfo{}, err
		}
		return runtimeInfo{CPUs: info.Host.CPUs, Memory: info.Host.MemTotal, Product: "Podman", RootDir: info.Store.GraphRoot}, nil
	}
	var info struct {
		NCPU            int    `json:"NCPU"`
		MemTotal        int64  `json:"MemTotal"`
		OperatingSystem string `json:"OperatingSystem"`
		DockerRootDir   string `json:"DockerRootDir"`
		ServerErrors    []string
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return runtimeInfo{}, err
	}
	if len(info.ServerErrors) > 0 {
		return runtimeInfo{}, fmt.Errorf("%s", strings.Join(info.ServerErrors, "; "))
	}
	return runtimeInfo{CPUs: info.NCPU, Memory: info.MemTotal, Product: info.OperatingSystem, RootDir: info.DockerRootDir}, nil
}

// What railgrid local wants of the machine its containers run on. Below it,
// it may still start, slowly, or the operator waits for pods that do not fit.
const (
	wantCPUs   = 4
	wantMemory = 8 << 30
	// wantDisk is room for the images and the volumes.
	wantDisk = 20 << 30
)

// resourceWarnings say what of info is below what railgrid local wants, and
// where to change it.
func resourceWarnings(info runtimeInfo, freeDisk int64) []string {
	var out []string
	if info.CPUs > 0 && info.CPUs < wantCPUs || info.Memory > 0 && info.Memory < wantMemory {
		out = append(out, fmt.Sprintf("%s has %d CPUs and %s of memory; Railgrid wants %d CPUs and %s. It may start slowly or not at all. %s",
			runtimeLabel(info), info.CPUs, gib(info.Memory), wantCPUs, gib(wantMemory), resizeHint(info.Product)))
	}
	if freeDisk > 0 && freeDisk < wantDisk {
		out = append(out, fmt.Sprintf("%s has %s of free disk space; Railgrid wants %s.", info.RootDir, gib(freeDisk), gib(wantDisk)))
	}
	return out
}

func runtimeLabel(info runtimeInfo) string {
	if info.Product == "" {
		return "The container runtime"
	}
	return info.Product
}

// resizeHint says where the runtime's virtual machine is made bigger.
func resizeHint(product string) string {
	p := strings.ToLower(product)
	switch {
	case strings.Contains(p, "docker desktop"):
		return "Raise it in Docker Desktop: Settings, Resources."
	case strings.Contains(p, "orbstack"):
		return "OrbStack gives containers what they need; close other apps to free memory."
	case strings.Contains(p, "colima"):
		return "Restart Colima bigger: colima stop && colima start --cpu 4 --memory 8."
	case strings.Contains(p, "rancher"):
		return "Raise it in Rancher Desktop: Preferences, Virtual Machine."
	case strings.Contains(p, "podman"):
		return "Raise it: podman machine stop && podman machine set --cpus 4 --memory 8192 && podman machine start."
	}
	return ""
}

func gib(bytes int64) string {
	return fmt.Sprintf("%.1f GB", float64(bytes)/(1<<30))
}

// inotifyWarnings are what Linux's inotify limits lack: kcp, the hub and
// Envoy in one node run out of the defaults (kind's known issue).
func inotifyWarnings(read func(string) ([]byte, error)) []string {
	limits := []struct {
		name string
		want int
	}{
		{"max_user_instances", 512},
		{"max_user_watches", 524288},
	}
	var low []string
	for _, l := range limits {
		data, err := read("/proc/sys/fs/inotify/" + l.name)
		if err != nil {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err == nil && n < l.want {
			low = append(low, fmt.Sprintf("fs.inotify.%s=%d", l.name, l.want))
		}
	}
	if len(low) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("This computer's file watch limits are low, which makes Railgrid fail with \"too many open files\". Raise them:\n  sudo sysctl %s",
		strings.Join(low, " "))}
}

// dnsWarning says when this computer cannot resolve the console's name. The
// names are public (sslip.io answers the address in them); offline, or behind
// a resolver that drops answers of 127.0.0.1, the browser cannot open the
// console.
func dnsWarning(ctx context.Context, lookup func(context.Context, string) ([]string, error), goos string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := lookup(ctx, consoleHost)
	if err == nil && slices.Contains(addrs, "127.0.0.1") {
		return ""
	}
	hosts := "/etc/hosts"
	if goos == "windows" {
		hosts = `C:\Windows\System32\drivers\etc\hosts`
	}
	return fmt.Sprintf("This computer cannot look up %s, the address Railgrid is opened at. "+
		"It is a public name (sslip.io) that points back at this computer; you may be offline, or your network blocks it. "+
		"Railgrid will start, but the browser cannot open it until the name resolves. To work offline, add this line to %s:\n  127.0.0.1 %s %s",
		consoleHost, hosts, consoleHost, apiHost)
}

// preflight checks this computer for up: the tools, the runtime running, its
// size, the limits and the names. Warnings are returned; what makes up
// impossible is an error.
func (e *environment) preflight(ctx context.Context, tools ...string) (warnings []string, err error) {
	rt, err := e.useRuntime()
	if err != nil {
		return nil, err
	}
	if err := checkTools(lookPath, runtime.GOOS, tools...); err != nil {
		return nil, err
	}
	info, err := e.runtimeInfo(ctx, rt)
	if err != nil {
		return nil, err
	}
	for _, tool := range tools {
		args := map[string][]string{"kind": {"version"}, "helm": {"version", "--short"}}[tool]
		if args == nil {
			continue
		}
		if out, err := e.run(ctx, nil, tool, args...); err == nil {
			if err := checkVersion(tool, string(out)); err != nil {
				return nil, err
			}
		}
	}
	warnings = resourceWarnings(info, freeDiskSpace(info.RootDir))
	if runtime.GOOS == "linux" {
		warnings = append(warnings, inotifyWarnings(os.ReadFile)...)
	}
	if w := dnsWarning(ctx, net.DefaultResolver.LookupHost, runtime.GOOS); w != "" {
		warnings = append(warnings, w)
	}
	return warnings, nil
}

// runtimeInfo asks the container runtime about itself, which fails when it
// is installed but not running.
func (e *environment) runtimeInfo(ctx context.Context, rt containerRuntime) (runtimeInfo, error) {
	format := "{{json .}}"
	if rt.name == "podman" {
		format = "json"
	}
	out, err := e.run(ctx, nil, rt.name, "info", "--format", format)
	if err != nil {
		if ctx.Err() != nil {
			return runtimeInfo{}, ctx.Err()
		}
		return runtimeInfo{}, notRunning(rt.name, runtime.GOOS)
	}
	info, err := parseRuntimeInfo(rt.name, out)
	if err != nil {
		return runtimeInfo{}, notRunning(rt.name, runtime.GOOS)
	}
	return info, nil
}

func notRunning(name, goos string) error {
	if name == "podman" {
		return fmt.Errorf("podman is installed but not running. Start it (podman machine start) and run this again")
	}
	if goos == "linux" {
		return fmt.Errorf("docker is installed but not running, or this user may not use it. Start it (sudo systemctl start docker) " +
			"and make sure `docker info` works without sudo, then run this again")
	}
	return fmt.Errorf("docker is installed but not running. Start Docker Desktop (or OrbStack, Colima, Rancher Desktop), wait until it is ready, and run this again")
}
