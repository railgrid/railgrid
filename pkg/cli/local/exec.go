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
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// command is one run of an external tool.
type command struct {
	name  string
	args  []string
	stdin []byte
	env   []string
}

func (c command) String() string {
	return strings.TrimSpace(c.name + " " + strings.Join(c.args, " "))
}

// describe is the command as an error names it: the tool and its first
// arguments, each cut short. A manifest or a patch passed as an argument would
// otherwise fill the screen.
func (c command) describe() string {
	parts := []string{c.name}
	for i, arg := range c.args {
		if i == 3 {
			parts = append(parts, "...")
			break
		}
		if len(arg) > 40 {
			arg = arg[:37] + "..."
		}
		parts = append(parts, arg)
	}
	return strings.Join(parts, " ")
}

// execFunc runs a command and returns what it wrote to stdout. Tests replace
// it to record the commands instead of running them.
type execFunc func(ctx context.Context, c command) ([]byte, error)

// runner runs the tools against the local cluster's kubeconfig.
type runner struct {
	kubeconfig string
	// env is added to every command's environment: the container runtime
	// kind is to use.
	env []string
	// exec runs a command; nil runs the process (runProcess).
	exec execFunc
	// log, when set, gets every command and everything it wrote: up.log.
	log io.Writer
	// verbose, when set, gets what every command writes to stderr, as it
	// writes it.
	verbose io.Writer
	logMu   sync.Mutex
}

// run runs name with args, stdin as its input, and returns its output.
func (r *runner) run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	c := command{name: name, args: args, stdin: stdin, env: r.env}
	if r.exec != nil {
		return r.exec(ctx, c)
	}
	return r.runProcess(ctx, c)
}

func (r *runner) kubectl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return r.run(ctx, stdin, "kubectl", append([]string{"--kubeconfig", r.kubeconfig}, args...)...)
}

func (r *runner) helm(ctx context.Context, args ...string) ([]byte, error) {
	return r.run(ctx, nil, "helm", append([]string{"--kubeconfig", r.kubeconfig}, args...)...)
}

// apply applies manifests server side, as railgrid local.
func (r *runner) apply(ctx context.Context, manifests []byte) error {
	_, err := r.kubectl(ctx, manifests, "apply", "--server-side", "--force-conflicts", "--field-manager", fieldManager, "-f", "-")
	return err
}

// cancelGrace is how long a command has to stop after it is interrupted
// before it is killed. helm and kind clean up when interrupted; killed, helm
// leaves a release that the next run refuses to touch, and kind half a
// cluster.
const cancelGrace = 15 * time.Second

// runProcess runs c. A failure carries the last lines of what the command
// wrote to stderr; up.log has all of it.
func (r *runner) runProcess(ctx context.Context, c command) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.name, c.args...)
	cmd.Env = append(os.Environ(), c.env...)
	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" {
			return cmd.Process.Kill()
		}
		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = cancelGrace
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if r.verbose != nil {
		cmd.Stderr = io.MultiWriter(&stderr, r.verbose)
	}
	start := time.Now()
	err := cmd.Run()
	r.logCommand(c, time.Since(start), stderr.Bytes(), err)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var notFound *exec.Error
		if errors.As(err, &notFound) {
			return nil, fmt.Errorf("%s is not installed: %s", c.name, installHint(c.name, runtime.GOOS))
		}
		msg := lastLines(stderr.String(), 5)
		if msg == "" {
			msg = lastLines(stdout.String(), 5)
		}
		if msg == "" {
			return nil, fmt.Errorf("%s: %w", c.describe(), err)
		}
		return nil, fmt.Errorf("%s: %w:\n%s", c.describe(), err, indent(msg, "    "))
	}
	return stdout.Bytes(), nil
}

// runInteractive runs c on the terminal: sudo and the keychain ask their
// questions there.
func (r *runner) runInteractive(ctx context.Context, c command) error {
	if r.exec != nil {
		_, err := r.exec(ctx, c)
		return err
	}
	cmd := exec.CommandContext(ctx, c.name, c.args...)
	cmd.Env = append(os.Environ(), c.env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	start := time.Now()
	err := cmd.Run()
	r.logCommand(c, time.Since(start), nil, err)
	if err != nil {
		return fmt.Errorf("%s: %w", c.describe(), err)
	}
	return nil
}

func (r *runner) logCommand(c command, took time.Duration, stderr []byte, err error) {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	if r.log == nil {
		return
	}
	result := "ok"
	if err != nil {
		result = err.Error()
	}
	_, _ = fmt.Fprintf(r.log, "%s $ %s\n  (%s, %s)\n", time.Now().Format(time.TimeOnly), c, took.Round(time.Millisecond), result)
	if len(stderr) > 0 {
		_, _ = fmt.Fprintf(r.log, "%s\n", indent(strings.TrimRight(string(stderr), "\n"), "  | "))
	}
}

// setLog sets where commands are logged; nil stops logging. Commands that
// run at the same time (the pre-pulls) log while it is set or cleared.
func (r *runner) setLog(w io.Writer) {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	r.log = w
}

// lastLines are the last n lines of s that are not empty.
func lastLines(s string, n int) string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimRight(line, "\r"))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}
