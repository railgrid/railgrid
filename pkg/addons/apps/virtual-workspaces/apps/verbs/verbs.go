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

// Package verbs is what every verb of the apps add-on is served through: the
// table of verbs by resource and HTTP method, the workspace a verb acts in as
// the add-on, and the wire.
//
// The wire is App Studio's, carried over: a verb answers the HTTP methods it
// answered there (a verb that reads and writes one thing keeps one verb, and
// one grant, with a handler per method), the parameters it took from the
// query string stay there, and a body is {"input": <the request it took>}. It
// answers with an envelope carrying exactly one of result (what it answered)
// or error, with the status it answered. A stream (logs) is answered as the
// stream.
package verbs

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// The resources verbs are on.
const (
	ProjectsResource = "projects"
	SessionsResource = "sessions"
	StudiosResource  = "studios"
)

// kinds names the kind of each resource, for the envelope.
var kinds = map[string]string{ProjectsResource: "Project", SessionsResource: "Session", StudiosResource: "Studio"}

// Workspace is what a verb acts through in one workspace, as the add-on.
type Workspace struct {
	// Client reads and writes the workspace's objects, uncached: a verb acts
	// on what is there now.
	Client client.Client
	// Config addresses the workspace through the export's virtual
	// workspace: another add-on's verb is called on it (sdk/verbcall).
	Config *rest.Config
}

// Workspaces hands out a Workspace by logical cluster.
type Workspaces interface {
	For(ctx context.Context, cluster string) (Workspace, error)
}

// FromClusters builds Workspaces out of the add-on's multicluster manager.
func FromClusters(clusters workspaces.Clusters, scheme *runtime.Scheme) Workspaces {
	return &clustersWorkspaces{clusters: clusters, scheme: scheme, clients: map[string]Workspace{}}
}

type clustersWorkspaces struct {
	clusters workspaces.Clusters
	scheme   *runtime.Scheme
	mu       sync.Mutex
	clients  map[string]Workspace
}

func (c *clustersWorkspaces) For(ctx context.Context, cluster string) (Workspace, error) {
	ws, err := c.clusters.GetCluster(ctx, multicluster.ClusterName(cluster))
	if err != nil {
		return Workspace{}, fmt.Errorf("workspace %s: %w", cluster, err)
	}
	config := ws.GetConfig()
	c.mu.Lock()
	defer c.mu.Unlock()
	// A workspace engaged again comes with a new config; its client is
	// rebuilt with it.
	if cached, ok := c.clients[cluster]; ok && cached.Config == config {
		return cached, nil
	}
	// A client that also watches: a verb that waits on a reconciler waits
	// on its object's events (Await).
	cl, err := client.NewWithWatch(config, client.Options{Scheme: c.scheme})
	if err != nil {
		return Workspace{}, err
	}
	c.clients[cluster] = Workspace{Client: cl, Config: config}
	return c.clients[cluster], nil
}

// Call is one verb, as its handler sees it: what was addressed, by whom, and
// the workspace it acts in.
type Call struct {
	virtualworkspace.Request
	// Caller is who asked. It labels, never authorizes: the add-on's server
	// authorized the verb and get on the object before the handler ran.
	Caller    user.Info
	Workspace Workspace
}

// Project reads the Project the verb is on.
func (c Call) Project(ctx context.Context) (*appsv1alpha1.Project, error) {
	project := &appsv1alpha1.Project{}
	if err := c.Workspace.Client.Get(ctx, client.ObjectKey{Name: c.Name}, project); err != nil {
		return nil, err
	}
	return project, nil
}

// Handler answers one verb on one method.
type Handler func(w http.ResponseWriter, r *http.Request, call Call)

// Route is one verb: its handler for each method it answers.
type Route map[string]Handler

// allowed is the route's methods in a stable order, for the Allow header.
func (r Route) allowed() string {
	var out []string
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if _, ok := r[method]; ok {
			out = append(out, method)
		}
	}
	return strings.Join(out, ", ")
}

// Get is a route that answers GET.
func Get(h Handler) Route { return Route{http.MethodGet: h} }

// Post is a route that answers POST.
func Post(h Handler) Route { return Route{http.MethodPost: h} }

// Table is verbs by resource and name.
type Table map[string]map[string]Route

// Verbs is the table's verbs by resource, sorted.
func (t Table) Verbs() map[string][]string {
	out := make(map[string][]string, len(t))
	for resource, routes := range t {
		for verb := range routes {
			out[resource] = append(out[resource], verb)
		}
		sort.Strings(out[resource])
	}
	return out
}

// Serves reports whether the table answers verb on resource.
func (t Table) Serves(resource, verb string) bool {
	_, ok := t[resource][verb]
	return ok
}

// Merge is the union of tables. A verb in two of them is a programming
// mistake, and panics.
func Merge(tables ...Table) Table {
	out := Table{}
	for _, table := range tables {
		for resource, routes := range table {
			if out[resource] == nil {
				out[resource] = map[string]Route{}
			}
			for verb, route := range routes {
				if _, ok := out[resource][verb]; ok {
					panic(fmt.Sprintf("verb %s/%s is served twice", resource, verb))
				}
				out[resource][verb] = route
			}
		}
	}
	return out
}

// Serve answers the verb the request addresses from the table, acting in its
// workspace through workspaces.
func (t Table) Serve(w http.ResponseWriter, r *http.Request, ws Workspaces) {
	req, ok := virtualworkspace.RequestFrom(r.Context())
	route, served := t[req.Resource][req.Verb]
	if !ok || !served {
		http.NotFound(w, r)
		return
	}
	caller, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	call := Call{Request: req, Caller: caller}
	handler, ok := route[r.Method]
	if !ok {
		w.Header().Set("Allow", route.allowed())
		WriteError(w, r, call, Errorf(http.StatusMethodNotAllowed, "MethodNotAllowed", "%s does not answer %s", req.Verb, r.Method))
		return
	}
	if ws == nil {
		WriteError(w, r, call, Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "the add-on cannot reach workspaces"))
		return
	}
	workspace, err := ws.For(r.Context(), req.Cluster)
	if err != nil {
		// A workspace the add-on does not serve is not one to tell apart
		// from an object that is not there.
		WriteError(w, r, call, Errorf(http.StatusNotFound, "NotFound", "%s %q not found", req.Resource, req.Name))
		return
	}
	call.Workspace = workspace
	handler(w, r, call)
}
