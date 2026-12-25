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

package antigravity

import (
	"errors"
	"fmt"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

type preparedLaunch struct {
	home    string
	env     []string
	secrets []string
}

// prepareLaunchCredential isolates the launch environment and validates the
// host-managed Antigravity identity. Returns a non-empty blocker for
// user-facing credential refusals without starting a child process.
func (a *Adapter) prepareLaunchCredential(launch harness.Launch) (*preparedLaunch, string, error) {
	prep := &preparedLaunch{}
	for _, variable := range launch.Credential.Environment {
		switch variable.Name {
		case "GH_TOKEN", "GITHUB_TOKEN":
			prep.env = append(prep.env, variable.Name+"="+variable.Value)
			prep.secrets = append(prep.secrets, variable.Value)
		default:
			return nil, "", errors.New("unsupported Antigravity credential environment variable")
		}
	}
	prep.secrets = append(prep.secrets, acp.MCPSecrets(launch.Credential.MCPServers)...)

	cred := launch.Credential
	switch cred.Kind {
	case harness.CredentialAntigravityHost:
		if !a.cfg.AllowHostAuth {
			return nil, "host-authenticated Antigravity is not enabled on this edge", nil
		}
		if strings.TrimSpace(cred.Value) != "" {
			return nil, "", errors.New("antigravity-host credential must not carry a secret value")
		}
		prep.home = a.cfg.Home
		// Never overwrite the host user's ~/.gemini/antigravity-cli/settings.json.
		return prep, "", nil

	default:
		return nil, fmt.Sprintf("Antigravity authentication does not support credential kind %q", cred.Kind), nil
	}
}

func firstNonEmpty(values ...string) string {
	return acp.FirstNonEmpty(values...)
}
