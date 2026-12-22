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

// Package cli is the edges add-on's part of the railgrid command line: the
// "edges" and "ssh" commands, and the Kubernetes edges "railgrid use" can
// point kubectl into.
//
// Like the add-on's pages in the console, it has no API of its own to call:
// it reads the workspace's KubernetesCluster, LinuxServer, MacOSServer and
// WindowsServer objects in kcp,
// and reaches an edge through the verbs on them, as the signed-in user.
package cli

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
	railgridcli "github.com/railgrid/railgrid/pkg/cli"
)

// Commands are the commands the edges add-on adds to railgrid.
var Commands = []func(*railgridcli.Session) *cobra.Command{newEdgesCommand, newSSHCommand}

const (
	group   = "edges.railgrid.ai"
	version = "v1alpha1"
)

// kind is one kind of edge, as the commands name and reach it.
type kind struct {
	resource string
	// label is what a listing calls it.
	label string
	// qualifiers are what "<qualifier>/<name>" may name an edge of it by,
	// where a name alone is not enough.
	qualifiers []string
}

var (
	kubernetes = kind{resource: agentapi.ResourceKubernetesClusters, label: "Kubernetes", qualifiers: []string{"kubernetes"}}
	server     = kind{resource: agentapi.ResourceLinuxServers, label: "Linux", qualifiers: []string{"linux", "server"}}
	mac        = kind{resource: agentapi.ResourceMacOSServers, label: "macOS", qualifiers: []string{"mac", "macos"}}
	win        = kind{resource: agentapi.ResourceWindowsServers, label: "Windows", qualifiers: []string{"win", "windows"}}
	kinds      = []kind{kubernetes, server, mac, win}
	// servers are the kinds a shell can be opened on.
	servers = []kind{server, mac, win}
)

// serverNamed is the server ref names: "<name>", or "<qualifier>/<name>"
// (linux/build-1, mac/mini, win/build-win). A name alone is the one server of
// that name; multiple server kinds of one name need the qualifier.
func serverNamed(ctx context.Context, ws *railgridcli.Workspace, ref string) (kind, string, error) {
	if qualifier, name, ok := strings.Cut(ref, "/"); ok {
		for _, k := range servers {
			if slices.Contains(k.qualifiers, qualifier) {
				return k, name, nil
			}
		}
		return kind{}, "", fmt.Errorf("%q: say linux/<name>, mac/<name>, or win/<name>", ref)
	}
	config, err := ws.Config()
	if err != nil {
		return kind{}, "", err
	}
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return kind{}, "", err
	}
	var found []kind
	for _, k := range servers {
		_, err := client.Resource(schema.GroupVersionResource{Group: group, Version: version, Resource: k.resource}).Get(ctx, ref, metav1.GetOptions{})
		switch {
		case err == nil:
			found = append(found, k)
		case apierrors.IsNotFound(err) || apierrors.IsForbidden(err) || meta.IsNoMatchError(err):
		default:
			return kind{}, "", fmt.Errorf("reading edge %q: %w", ref, err)
		}
	}
	switch len(found) {
	case 0:
		// The session says why: no such edge, or none this caller may reach.
		return server, ref, nil
	case 1:
		return found[0], ref, nil
	}
	qualified := make([]string, 0, len(found))
	for _, k := range found {
		qualified = append(qualified, k.qualifiers[0]+"/"+ref)
	}
	return kind{}, "", fmt.Errorf("multiple server edges are called %q: say %s", ref, strings.Join(qualified, " or "))
}

// edge is an edge of the workspace, as the commands show it.
type edge struct {
	kind      kind
	name      string
	connected bool
	status    string
	hostname  string
	agent     string
	created   metav1.Time
}

// verbPath is a verb of an edge, below the workspace's cluster.
func verbPath(k kind, name, verb string) string {
	return fmt.Sprintf("apis/%s/%s/%s/%s/%s", group, version, k.resource, name, verb)
}

// errNotBound says the workspace does not have the edges add-on.
var errNotBound = fmt.Errorf("this workspace does not have the Edges add-on: bind it in the console, on the workspace's page")

// list reads the workspace's edges of the given kinds.
func list(ctx context.Context, ws *railgridcli.Workspace, of ...kind) ([]edge, error) {
	config, err := ws.Config()
	if err != nil {
		return nil, err
	}
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	var edges []edge
	for _, k := range of {
		objects, err := client.Resource(schema.GroupVersionResource{Group: group, Version: version, Resource: k.resource}).List(ctx, metav1.ListOptions{})
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil, errNotBound
		}
		if err != nil {
			return nil, fmt.Errorf("listing %s edges: %w", k.label, err)
		}
		for i := range objects.Items {
			edges = append(edges, edgeFrom(k, &objects.Items[i]))
		}
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].name < edges[j].name })
	return edges, nil
}

func edgeFrom(k kind, object *unstructured.Unstructured) edge {
	e := edge{kind: k, name: object.GetName(), created: object.GetCreationTimestamp()}
	e.connected, _, _ = unstructured.NestedBool(object.Object, "status", "connected")
	e.hostname, _, _ = unstructured.NestedString(object.Object, "status", "hostname")
	e.agent, _, _ = unstructured.NestedString(object.Object, "status", "agentVersion")
	phase, _, _ := unstructured.NestedString(object.Object, "status", "phase")
	switch {
	case object.GetDeletionTimestamp() != nil:
		e.status, e.connected = "Deleting", false
	case e.connected:
		e.status = "Connected"
	case phase == "" || phase == "Disconnected":
		e.status = "Disconnected"
	default:
		// A phase a disconnected edge reports says why: Scheduling is an
		// edge still waiting for its agent.
		e.status = phase
	}
	return e
}

// KubeTargets is what "railgrid use" can point kubectl into in a workspace:
// its Kubernetes edges, each at the verb that serves its cluster's API. A
// workspace without the add-on has none.
func KubeTargets(ctx context.Context, ws *railgridcli.Workspace) ([]railgridcli.KubeTarget, error) {
	edges, err := list(ctx, ws, kubernetes)
	if err == errNotBound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	targets := make([]railgridcli.KubeTarget, 0, len(edges))
	for _, e := range edges {
		targets = append(targets, railgridcli.KubeTarget{Name: e.name, Kind: "Kubernetes edge", Status: e.status, Path: verbPath(e.kind, e.name, "k8s")})
	}
	return targets, nil
}
