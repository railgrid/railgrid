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

package client

import (
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// HarnessVerb is the edges verb a runner is reached through: a custom
// subresource of a server, a LinuxServer or a MacOSServer, which the add-on
// forwards through the edge's tunnel to the runner of one harness. Everything
// after it is the runner's own path:
//
//	/clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/{linuxservers|macosservers}/{edge}/harness/{harness}/runner/v1/...
//
// kcp authorizes it on {resource}/harness (a GET as get, a POST as create, a
// PUT as update); the add-on then checks the caller may get the edge.
const HarnessVerb = "harness"

// The kinds of edge a harness runs on.
const (
	KindLinuxServer   = "LinuxServer"
	KindMacOSServer   = "MacOSServer"
	KindWindowsServer = "WindowsServer"
)

// resourceOf is the resource of the server kind, LinuxServer when kind is
// empty, or false for a kind that runs no harness.
func resourceOf(kind string) (string, bool) {
	switch kind {
	case "", KindLinuxServer:
		return agentapi.ResourceLinuxServers, true
	case KindMacOSServer:
		return agentapi.ResourceMacOSServers, true
	case KindWindowsServer:
		return agentapi.ResourceWindowsServers, true
	}
	return "", false
}

// objectPath is the ordinary kube read path of the edge itself.
func objectPath(ref EdgeRef) string {
	resource, _ := resourceOf(ref.Kind)
	return strings.Join([]string{"", "clusters", ref.Cluster, "apis", agentapi.Group, agentapi.Version, resource, ref.Edge}, "/")
}

// harnessPath is the coordinate of one harness's runner on the edge.
func harnessPath(ref EdgeRef) string {
	return objectPath(ref) + "/" + HarnessVerb + "/" + ref.Harness
}

// offeredHarness returns the harness path after checking that the edge, as an
// ordinary read returned it, is the enrolled one and offers the harness.
//
// status.harnesses is the edge agent's own report of what the machine offers.
// A harness the edge does not list as enabled is not one a dispatch should
// reach, which is the difference between "the runner is down" and "the machine
// was switched to another harness, or to none".
func offeredHarness(ref EdgeRef, edge *unstructured.Unstructured) (string, error) {
	if edge == nil {
		return "", errors.New("runner client: no edge")
	}
	if edge.GetName() != ref.Edge {
		return "", errors.New("runner client: the edge read does not match the enrolled edge")
	}
	if edge.GetDeletionTimestamp() != nil {
		return "", errors.New("runner client: the edge is being deleted")
	}
	harnesses, _, _ := unstructured.NestedSlice(edge.Object, "status", "harnesses")
	for _, entry := range harnesses {
		harness, ok := entry.(map[string]any)
		if !ok || harness["name"] != ref.Harness {
			continue
		}
		if enabled, _ := harness["enabled"].(bool); !enabled {
			break
		}
		return harnessPath(ref), nil
	}
	return "", fmt.Errorf("runner client: edge %q does not offer harness %q (status.harnesses)", ref.Edge, ref.Harness)
}
