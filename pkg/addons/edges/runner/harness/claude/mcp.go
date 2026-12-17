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

package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// droppedMCPServerName is a name Claude Code (2.1.348) keeps for itself: it
// leaves such an --mcp-config entry out with a warning only its debug log
// shows. An agents add-on older than the rename to "platform" still sends a
// server under it.
const droppedMCPServerName = "workspace"

// attachable is the remote servers Claude Code will load. One under the name
// it keeps for itself is left out here, where the runner's log says so, and
// the launch runs without it as it would have anyway: the add-on and the
// runner are upgraded apart, so refusing the launch would fail every turn of
// an older add-on.
func attachable(servers []harness.MCPServer) []harness.MCPServer {
	out := make([]harness.MCPServer, 0, len(servers))
	for _, server := range servers {
		if server.Name == droppedMCPServerName {
			log.Printf("claude: remote MCP server %q is left out of the launch: Claude Code reserves the name and would not load it", server.Name)
			continue
		}
		out = append(out, server)
	}
	return out
}

// writeMCPConfig writes the ONE --mcp-config document a launch is given: the
// permission prompt server when there is one, and every remote server the
// identity brought. It returns "" when there is neither, which is the case
// that keeps --safe-mode.
//
// One document rather than one per server because --strict-mcp-config makes
// that document the complete list of what the child may reach, and a single
// file is what lets a test, or a reviewer, see the whole list at once. It is a
// 0600 file in the runner-owned home and never argv, because both the
// permission secret and every remote bearer are in it. The caller removes it
// when the launch ends.
func writeMCPConfig(home string, permissions *permissionServer, remote []harness.MCPServer) (string, error) {
	if permissions == nil && len(remote) == 0 {
		return "", nil
	}
	servers := make(map[string]any, len(remote)+1)
	if permissions != nil {
		servers[permissionServerName] = permissions.mcpServerEntry()
	}
	for _, server := range remote {
		// The runner has validated these already. The two checks repeated here
		// are the ones whose failure would be silent: a duplicate or reserved
		// key would quietly replace another entry in the map, and replacing the
		// permission server's entry would hand its tool to somebody else.
		if server.Name == "" || server.Name == permissionServerName {
			return "", fmt.Errorf("remote MCP server name %q is reserved", server.Name)
		}
		if _, dup := servers[server.Name]; dup {
			return "", fmt.Errorf("remote MCP server %q is named twice", server.Name)
		}
		if server.URL == "" || server.Token == "" {
			return "", fmt.Errorf("remote MCP server %q has no url or token", server.Name)
		}
		servers[server.Name] = map[string]any{
			"type":    "http",
			"url":     server.URL,
			"headers": map[string]string{"Authorization": "Bearer " + server.Token},
		}
	}
	encoded, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return "", fmt.Errorf("encoding the MCP configuration: %w", err)
	}
	// The name pattern is outside unsafeHomeEntries on purpose: a file the
	// adapter leaves behind after a crash must not make the home refuse every
	// later launch.
	file, err := os.CreateTemp(home, "launch-mcp-*.json")
	if err != nil {
		return "", fmt.Errorf("creating the MCP configuration: %w", err)
	}
	path := file.Name()
	fail := func(step string, err error) (string, error) {
		_ = file.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("%s the MCP configuration: %w", step, err)
	}
	if err := file.Chmod(0o600); err != nil {
		return fail("protecting", err)
	}
	if _, err := file.Write(encoded); err != nil {
		return fail("writing", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", errors.Join(errors.New("closing the MCP configuration"), err)
	}
	return path, nil
}

// remoteToolPatterns is the --allowedTools entries for one remote server.
//
// A server that names no tools gates its own calls (the agent's own config
// endpoint enforces its approval gate server-side), so every tool of it is
// pre-approved: Claude Code reads a bare mcp__<server> as "any tool on that
// server", and a host prompt for each call would ask twice, or with nobody
// to ask (--permission-prompts none) deny every call.
//
// A server that names tools pre-approves exactly those. Every other tool of
// it is asked for like any tool the child was not allowed: through the
// permission server when there is somebody to ask, denied when there is not.
func remoteToolPatterns(server harness.MCPServer) []string {
	if len(server.AllowedTools) == 0 {
		return []string{"mcp__" + server.Name}
	}
	out := make([]string, 0, len(server.AllowedTools))
	for _, tool := range server.AllowedTools {
		out = append(out, "mcp__"+server.Name+"__"+tool)
	}
	return out
}
