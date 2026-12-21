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
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

func TestGeneratedKeyAcceptsPreAuthorizedKeyOnPermissionError(t *testing.T) {
	t.Parallel()

	var probedUser string
	var probedPort int
	var probeCalled bool

	a := &agent{
		opts:            Options{StateDir: t.TempDir(), SSHPort: 2222},
		credential:      agentapi.Credential{ClusterID: "c1", Resource: agentapi.ResourceWindowsServers, Name: "win"},
		log:             klog.Background(),
		authorizeSSHKey: func(string) error { return os.ErrPermission },
		probeLocalSSHKeyLogin: func(ctx context.Context, port int, username string, signer ssh.Signer) error {
			probeCalled = true
			if ctx == nil {
				return errors.New("nil context")
			}
			probedPort = port
			probedUser = username
			if signer == nil {
				return errors.New("nil signer")
			}
			return nil
		},
	}

	got, err := a.generatedKey(t.Context(), "alice")
	if err != nil {
		t.Fatalf("generatedKey returned error when pre-authorized probe succeeded: %v", err)
	}
	if got == "" {
		t.Fatal("generatedKey returned empty path")
	}
	if !probeCalled || probedPort != 2222 || probedUser != "alice" {
		t.Fatalf("probe called=%v port=%d user=%q, want true 2222 alice", probeCalled, probedPort, probedUser)
	}

	a.probeLocalSSHKeyLogin = func(context.Context, int, string, ssh.Signer) error {
		return errors.New("permission denied (publickey)")
	}
	_, err = a.generatedKey(t.Context(), "alice")
	if err == nil || !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "authorizing the agent's SSH key") {
		t.Fatalf("generatedKey error = %v, want wrapped os.ErrPermission", err)
	}
}
