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

package mcp

// IsEndpoint reports whether path is a workspace's MCP endpoint,
// /services/mcp/clusters/<cluster>/mcp. A request to one is long-running:
// a tool call is answered with server-sent events for as long as the add-on
// that serves it takes, and a client may hold a GET open for the server's
// notifications. The root API server's request timeout would cut both off.
func IsEndpoint(path string) bool {
	_, ok := parse(path)
	return ok
}
