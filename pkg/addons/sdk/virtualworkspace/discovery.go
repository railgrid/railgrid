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

package virtualworkspace

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
)

// kcp asks an add-on what it serves before it answers a client's own
// discovery of the add-on's group:
//
//	GET /clusters/*/apis/<group>/<version>
//
// It asks as itself, for no workspace and no caller. Without an answer it
// leaves the add-on's workspace resources out of discovery and warns each
// client that they are "temporarily unavailable". The answer is the same for
// everyone and names only what the add-on's APIExport already does, so it is
// given to anyone who asks. No other request for all workspaces is served.

// allClusters is the cluster segment of a request for all workspaces.
const allClusters = "*"

// The verbs discovery names. list, watch, delete and deletecollection are
// left out on purpose, though RBAC may grant them and an endpoint is reached
// by some: kcp's controllers read discovery to find what holds objects (the
// deletion of a workspace lists and deletes every resource that advertises
// delete), and nothing here is a collection of Kubernetes objects.
var (
	resourceDiscoveryVerbs = metav1.Verbs{"create", "get"}
	endpointDiscoveryVerbs = metav1.Verbs{"create", "get", "patch", "update"}
	uiDiscoveryVerbs       = metav1.Verbs{"get"}
)

// discoveryKey holds the version a discovery request asks about.
type discoveryKey struct{}

func discoveryVersion(ctx context.Context) (string, bool) {
	version, ok := ctx.Value(discoveryKey{}).(string)
	return version, ok
}

// resolveDiscovery accepts tail, the path below /clusters/*/, when it is
// exactly apis/<group>/<version> of the add-on's group.
func (w *workspaces) resolveDiscovery(ctx context.Context, tail string) (bool, string, context.Context) {
	version, ok := strings.CutPrefix(tail, "apis/"+w.group+"/")
	if !ok || w.group == "" || !validSegment(version) {
		return false, "", ctx
	}
	ctx = genericapirequest.WithCluster(ctx, genericapirequest.Cluster{Wildcard: true})
	ctx = context.WithValue(ctx, reviewerKey{}, w.reviewer)
	ctx = context.WithValue(ctx, discoveryKey{}, version)
	return true, w.prefix + "/clusters/" + allClusters, ctx
}

// serveDiscovery answers with the add-on's workspace resources, endpoints
// and micro-frontend.
func (w *workspaces) serveDiscovery(rw http.ResponseWriter, version string) {
	list := metav1.APIResourceList{
		TypeMeta:     metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"},
		GroupVersion: w.group + "/" + version,
		APIResources: []metav1.APIResource{},
	}
	// kcp takes only the verbs from this; a client gets the kind and the
	// singular from the schema the export names.
	add := func(name string, verbs metav1.Verbs) {
		list.APIResources = append(list.APIResources, metav1.APIResource{Name: name, Verbs: verbs})
	}
	for name := range w.resources {
		add(name, resourceDiscoveryVerbs)
	}
	for name := range w.endpoints {
		add(name, endpointDiscoveryVerbs)
	}
	if w.servesUI() {
		add(UIResource, uiDiscoveryVerbs)
	}
	slices.SortFunc(list.APIResources, func(a, b metav1.APIResource) int { return strings.Compare(a.Name, b.Name) })
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(list)
}
