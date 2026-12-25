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

package acp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/proc"
)

const (
	defaultStopGrace   = 750 * time.Millisecond
	defaultStopTimeout = 2 * time.Second
	stderrLimit        = 32 << 10
)

// ProcessSpec configures how an ACP stdio child process is spawned and stopped.
type ProcessSpec struct {
	// Label identifies the harness in error messages (e.g. "antigravity ACP").
	Label string
	// Binary is the executable to launch.
	Binary string
	// Args are argv passed to Binary.
	Args []string
	// Env is the full child environment.
	Env []string
	// Workdir is the working directory when non-empty.
	Workdir string
	// StopGrace is how long Stop waits after closing stdin before killing.
	StopGrace time.Duration
	// StopTimeout is how long Stop waits after signalling kill before failing.
	StopTimeout time.Duration
	// BuildCommand optionally constructs the exec.Cmd (used by Codex for
	// Linux systemd-user scope wrapping). When nil, exec.Command(Binary, Args...)
	// is used.
	BuildCommand func() (*exec.Cmd, error)
	// OnStarted runs immediately after cmd.Start succeeds (e.g. marking a scope started).
	OnStarted func()
	// StopScope optionally stops an external process scope before falling back
	// to local process-group killing.
	StopScope func() error
	// KillGroup optionally overrides proc.KillGroup.
	KillGroup func(*exec.Cmd) error
	// OnStop runs once after the child process has stopped (e.g. removing
	// per-process scratch/log directories owned by the process lifetime).
	OnStop func()
}

// Process owns one running ACP child process and its stdio JSON-RPC connection.
type Process struct {
	Label       string
	Cmd         *exec.Cmd
	Stdin       io.WriteCloser
	Stderr      *LimitedBuffer
	Conn        *Conn
	done        chan error
	stopGrace   time.Duration
	stopTimeout time.Duration
	stopScope   func() error
	killGroup   func(*exec.Cmd) error
	onStop      func()
	cleanup     func()
	stopMu      sync.Mutex
	stopped     bool
}

// StartProcess launches an ACP server process with isolated process-group
// lifecycle management and attaches a Conn to its stdin/stdout.
func StartProcess(ctx context.Context, spec ProcessSpec) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	label := spec.Label
	if label == "" {
		label = "ACP"
	}
	grace := spec.StopGrace
	if grace <= 0 {
		grace = defaultStopGrace
	}
	timeout := spec.StopTimeout
	if timeout <= 0 {
		timeout = defaultStopTimeout
	}
	killGroup := spec.KillGroup
	if killGroup == nil {
		killGroup = proc.KillGroup
	}

	var cmd *exec.Cmd
	if spec.BuildCommand != nil {
		var err error
		cmd, err = spec.BuildCommand()
		if err != nil {
			return nil, err
		}
	} else {
		cmd = exec.Command(spec.Binary, spec.Args...) //nolint:gosec // operator-configured binary
		cmd.Env = spec.Env
	}
	if spec.Workdir != "" {
		cmd.Dir = spec.Workdir
	}
	proc.Configure(cmd)

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("opening %s stdout: %w", label, err)
	}
	stderrBuf := NewLimitedBuffer(stderrLimit)
	cmd.Stderr = stderrBuf
	cmd.Stdout = stdoutW
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("opening %s stdin: %w", label, err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("starting %s: %w", label, err)
	}
	_ = stdoutW.Close()
	if spec.OnStarted != nil {
		spec.OnStarted()
	}

	p := &Process{
		Label:       label,
		Cmd:         cmd,
		Stdin:       stdin,
		Stderr:      stderrBuf,
		done:        make(chan error, 1),
		stopGrace:   grace,
		stopTimeout: timeout,
		stopScope:   spec.StopScope,
		killGroup:   killGroup,
		onStop:      spec.OnStop,
		cleanup:     proc.Track(cmd),
	}
	p.Conn = NewConn(label, stdin, stdoutR)
	go func() { p.done <- cmd.Wait() }()
	if ctx.Err() != nil {
		if stopErr := p.Stop(); stopErr != nil {
			return nil, errors.Join(ctx.Err(), stopErr)
		}
		return nil, ctx.Err()
	}
	return p, nil
}

// Stop closes stdin, drains stdout, waits briefly, then escalates to scope stop
// / process-group kill to ensure no child or descendant outlives the turn.
func (p *Process) Stop() error {
	p.stopMu.Lock()
	defer p.stopMu.Unlock()
	if p.stopped {
		return nil
	}
	p.stopped = true
	defer func() {
		if p.cleanup != nil {
			p.cleanup()
			p.cleanup = nil
		}
		if p.onStop != nil {
			onStop := p.onStop
			p.onStop = nil
			onStop()
		}
	}()
	closeErr := p.Stdin.Close()
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	if p.Conn != nil {
		p.Conn.Drain()
		defer p.Conn.Close()
	}
	select {
	case waitErr := <-p.done:
		if p.stopScope != nil {
			scopeErr := p.stopScope()
			if scopeErr != nil {
				return errors.Join(closeErr, waitErr, scopeErr, p.killLocalGroup())
			}
			return errors.Join(closeErr, waitErr)
		}
		return errors.Join(closeErr, waitErr, p.killLocalGroup())
	case <-time.After(p.stopGrace):
	}
	var killErr, scopeErr error
	if p.stopScope != nil {
		scopeErr = p.stopScope()
		if scopeErr != nil {
			killErr = p.killLocalGroup()
		}
	} else {
		killErr = p.killLocalGroup()
	}
	select {
	case waitErr := <-p.done:
		if killErr == nil && scopeErr == nil {
			return closeErr
		}
		return errors.Join(closeErr, scopeErr, killErr, waitErr)
	case <-time.After(p.stopTimeout):
		if p.stopScope != nil && killErr == nil {
			killErr = p.killLocalGroup()
		}
		return errors.Join(closeErr, scopeErr, killErr, fmt.Errorf("timed out stopping %s process", p.Label))
	}
}

func (p *Process) killLocalGroup() error {
	if p.Cmd == nil || p.Cmd.Process == nil {
		return nil
	}
	return p.killGroup(p.Cmd)
}
