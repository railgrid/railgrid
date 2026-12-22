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

package harness

import (
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
)

// A turn's state records the runner it ran on, and a session continues only
// on the same one. A Linux server's address is what it always was; a Mac of
// the same name is another runner.
func TestAddressNamesAMacsKind(t *testing.T) {
	linux := client.EdgeRef{Cluster: "c1", Edge: "box", Harness: "claude"}
	if got := address(linux); got != "c1/box/claude" {
		t.Fatalf("a Linux server's address = %q", got)
	}
	linux.Kind = client.KindLinuxServer
	if got := address(linux); got != "c1/box/claude" {
		t.Fatalf("a Linux server named by its kind has address %q", got)
	}
	mac := client.EdgeRef{Cluster: "c1", Kind: client.KindMacOSServer, Edge: "box", Harness: "claude", RunnerID: "r1"}
	if got := address(mac); got != "c1/MacOSServer/box/claude/r1" {
		t.Fatalf("a Mac's address = %q", got)
	}
	win := client.EdgeRef{Cluster: "c1", Kind: client.KindWindowsServer, Edge: "box", Harness: "claude", RunnerID: "r1"}
	if got := address(win); got != "c1/WindowsServer/box/claude/r1" {
		t.Fatalf("a Windows host's address = %q", got)
	}
}
