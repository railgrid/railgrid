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

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// state is the file an agent keeps what it was handed at enrolment in: the
// token of its edge's identity. It is a secret, readable by its owner only.
type state struct {
	path string
}

// stateFile is the state of one edge's agent. The file is named after the
// whole of what the edge is, so the agents of two edges of one name (in two
// workspaces, or of two kinds) never read each other's.
func stateFile(dir, cluster, resource, name string) state {
	return state{path: filepath.Join(dir, "agents", fmt.Sprintf("%s.%s.%s.json", cluster, resource, name))}
}

// load reads the saved credential. There being none is not an error.
func (s state) load() (*agentapi.Credential, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the agent's credential: %w", err)
	}
	credential := &agentapi.Credential{}
	if err := json.Unmarshal(raw, credential); err != nil || credential.Token == "" {
		return nil, fmt.Errorf("the agent's credential at %s is unreadable; delete it and enrol again with --token (%v)", s.path, err)
	}
	return credential, nil
}

// save writes the credential, replacing the file in one step so a crash
// leaves the old one or the new one, never half of either.
func (s state) save(credential agentapi.Credential) error {
	raw, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".credential-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// forget removes the saved credential.
func (s state) forget() error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
