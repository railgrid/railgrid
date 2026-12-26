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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	settingsFile = "settings.json"
	lockFile     = "lock"
	logFile      = "up.log"
)

func writeSettings(state string, s settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(state, settingsFile), data, 0o600)
}

func readSettings(state string) (settings, error) {
	var s settings
	data, err := os.ReadFile(filepath.Join(state, settingsFile))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

// loadSettings reads what local up was last run with: status, stop and
// start act on that.
func (e *environment) loadSettings() error {
	s, err := readSettings(e.state)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("there is no local railgrid called %s: run `railgrid local up` to make one", e.cluster)
	} else if err != nil {
		return err
	}
	e.settings = s
	return nil
}

// lock keeps two railgrid local commands from changing the same local
// railgrid at once. It is a file holding the process id; one whose process
// is gone (a run that was killed) is taken over.
func (e *environment) lock() (unlock func(), err error) {
	if err := os.MkdirAll(e.state, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(e.state, lockFile)
	for range 2 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprint(f, os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		data, _ := os.ReadFile(path)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid != os.Getpid() && processAlive(pid) {
			return nil, fmt.Errorf("another railgrid local command is working on %s (process %d): wait for it to finish", e.cluster, pid)
		}
		_ = os.Remove(path)
	}
	return nil, fmt.Errorf("could not take %s", path)
}

// writeFileAtomic writes data to path through a file next to it, renamed
// over it: a run that is stopped halfway leaves the old file or the new one,
// never a part of either.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
