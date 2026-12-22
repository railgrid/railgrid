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

package edges

import (
	"sort"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// The three routes the add-on serves:
//
//	a verb         /clusters/{id}/apis/edges.railgrid.ai/v1alpha1/{resource}/{name}/{verb}[/{tail}]
//	a resource     /clusters/{id}/apis/edges.railgrid.ai/v1alpha1/{resource}
//	agent tunnel   /agent/clusters/{id}/{resource}/{name}/proxy
//
// A verb is a custom subresource of the add-on's APIExport: the caller
// addresses it in kcp like any other kube path, kcp authenticates them,
// authorizes the request on {resource}/{verb}, and forwards it to the add-on's
// server, which asks kcp again before anything here runs.
//
// A resource is the same thing for the workspace as a whole: an entry of the
// APIExport with virtual storage, which kcp authorizes like any resource and
// forwards here. The one there is, mcp, is the workspace's MCP endpoint.
//
// The agent tunnel is the one route that carries a bearer, because an agent's
// connection does not pass through kcp: it is terminated here, and the add-on
// has kcp review the credential.

// The resources of the connectable kinds, as they appear in a path.
const (
	kubernetesClusterResource = "kubernetesclusters"
	linuxServerResource       = "linuxservers"
	macOSServerResource       = "macosservers"
	windowsServerResource     = "windowsservers"
)

// The verbs the add-on serves. Each is also a "<resource>/<verb>" entry of the
// APIExport (assets/kcp/apiexport.yaml), which is what makes kcp forward it.
const (
	// VerbK8s proxies the edge's Kubernetes API through its tunnel.
	VerbK8s = "k8s"
	// VerbSSH opens an SSH session to the edge through its tunnel.
	VerbSSH = "ssh"
	// VerbProxy is the agent's own verb: holding the tunnel open, and the
	// connections it opens back when it is dialled (agentapi).
	VerbProxy = "proxy"
	// VerbAgentCredential hands out what an edge's agent runs with, to the
	// person connecting the edge.
	VerbAgentCredential = "agent-credential"
	// VerbSSHCredentials hands a host agent's SSH credentials to the add-on,
	// which writes them into the workspace on the agent's behalf: an agent's
	// own identity has no access to Secrets.
	VerbSSHCredentials = "ssh-credentials"
	// VerbHarness reaches the runner of one coding harness on a server
	// through its tunnel: .../harness/{harness}/{the runner's path}.
	VerbHarness = "harness"
)

// ResourceMCP is the workspace's MCP endpoint: the tools of every edge in the
// workspace, for the caller. It is a resource of the workspace, not a verb on
// one edge, so an MCP client has one address per workspace. kcp authorizes a
// POST to it as create on mcp.
const ResourceMCP = "mcp"

// served is the closed {resource} x {verb} table of what kcp forwards
// here. A pair that is not in it is a 404 before any gate runs, so a verb
// nobody serves cannot be used to probe whether an object exists.
//
// ssh and ssh-credentials are on the servers alone, linuxservers,
// macosservers and windowsservers: everything that says how to reach a
// machine over SSH is part of a server. So is harness: a coding harness runs
// on a machine. A Mac or Windows host has no k8s.
//
// There is no "ticket" verb. A browser cannot set Authorization on a WebSocket
// upgrade, so it presents the bearer as the Kubernetes subprotocol
// (base64url.bearer.authorization.k8s.io.<token>) and kcp authenticates the
// upgrade like any other request.
var served = map[string]map[string]bool{
	kubernetesClusterResource: {VerbK8s: true, VerbProxy: true, VerbAgentCredential: true},
	linuxServerResource:       {VerbK8s: true, VerbSSH: true, VerbSSHCredentials: true, VerbProxy: true, VerbAgentCredential: true, VerbHarness: true},
	macOSServerResource:       {VerbSSH: true, VerbSSHCredentials: true, VerbProxy: true, VerbAgentCredential: true, VerbHarness: true},
	windowsServerResource:     {VerbSSH: true, VerbSSHCredentials: true, VerbProxy: true, VerbAgentCredential: true, VerbHarness: true},
}

// servedResources is the closed table of the workspace resources kcp forwards
// here, with the same rule: anything else is a 404 before any gate runs.
var servedResources = map[string]bool{ResourceMCP: true}

// Serves reports whether the add-on serves {resource}/{verb}.
func Serves(resource, verb string) bool {
	return served[resource][verb]
}

// ServesResource reports whether the add-on serves resource as a resource of
// the workspace.
func ServesResource(resource string) bool {
	return servedResources[resource]
}

// Verbs returns the served verbs by resource. A test compares it with the
// APIExport the add-on ships.
func Verbs() map[string][]string {
	out := make(map[string][]string, len(served))
	for resource, verbs := range served {
		for verb := range verbs {
			out[resource] = append(out[resource], verb)
		}
	}
	return out
}

// Resources returns the served workspace resources, sorted. A test compares it
// with the APIExport the add-on ships.
func Resources() []string {
	out := make([]string, 0, len(servedResources))
	for resource := range servedResources {
		out = append(out, resource)
	}
	sort.Strings(out)
	return out
}

// VerbPath is the path of one verb relative to kcp, or "" for one that cannot
// be rendered. It is what goes into an edge's status.URL and what an agent is
// told to call.
func VerbPath(cluster, resource, name, verb string) string {
	path, err := virtualworkspace.Path(Request{
		Cluster: cluster, Group: edgesv1alpha1.GroupName, Version: edgesv1alpha1.Version, Resource: resource, Name: name, Verb: verb,
	})
	if err != nil {
		return ""
	}
	return path
}

// StatusPath is the path an edge is reached at, relative to kcp: a
// KubernetesCluster over "k8s", a server over "ssh".
func StatusPath(resource, cluster, name string) string {
	verb := VerbK8s
	if resource == linuxServerResource || resource == macOSServerResource || resource == windowsServerResource {
		verb = VerbSSH
	}
	return VerbPath(cluster, resource, name, verb)
}
