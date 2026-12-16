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

package tools

import "testing"

// Only an MCP source that asks for it names the turn, and it keeps the
// endpoint's own query.
func TestMCPEndpointNamesTheTurnWhenAsked(t *testing.T) {
	turn := TurnInfo{TurnID: "t 1"}
	plain := MCP{Endpoint: "https://kcp/clusters/c/apis/apps.ai.railgrid.ai/v1alpha1/mcp?x=1"}
	if got := plain.endpointFor(turn); got != plain.Endpoint {
		t.Errorf("unasked: %s", got)
	}
	named := plain
	named.NameTurn = true
	if got := named.endpointFor(turn); got != "https://kcp/clusters/c/apis/apps.ai.railgrid.ai/v1alpha1/mcp?turn=t+1&x=1" {
		t.Errorf("asked: %s", got)
	}
	if got := named.endpointFor(TurnInfo{}); got != plain.Endpoint {
		t.Errorf("no turn: %s", got)
	}
}
