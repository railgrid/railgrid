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

package addon

import (
	"context"
	"fmt"
	"net/http"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
)

// Endpoint is a backend endpoint of the add-on: the workspace resource Name
// of its API in every workspace that binds it, for what belongs to the
// workspace rather than to one object (a search, a report, an aggregate over
// the add-on's database). kcp forwards these to the add-on:
//
//	GET    /clusters/<workspace>/apis/<group>/<version>/<name>[?query]   list
//	GET    /clusters/<workspace>/apis/<group>/<version>/<name>/<id>      get
//	POST   /clusters/<workspace>/apis/<group>/<version>/<name>           create
//	PUT    /clusters/<workspace>/apis/<group>/<version>/<name>/<id>      update
//	PATCH  /clusters/<workspace>/apis/<group>/<version>/<name>/<id>      patch
//	DELETE /clusters/<workspace>/apis/<group>/<version>/<name>/<id>      delete
//	DELETE /clusters/<workspace>/apis/<group>/<version>/<name>           deletecollection
//
// The right column is the Kubernetes verb kcp authorized the caller for, on
// the resource Name (by <id> when there is one): Call.KubeVerb. A member of a
// workspace that bound the add-on holds all of them. Declared Verbs may also
// target an endpoint (<name>/<id>/<verb>[/<tail>]); undeclared subresources
// below <id> and watches do not reach the add-on.
//
// An endpoint is served like a verb: the body is {"input": ...} (Input), the
// answer {"result": ...} (Result) or {"error": ...} (Fail), and a GET's input
// is its query string. Call.Name is <id>, empty on the collection.
//
// Like a tool, an endpoint acts as the add-on: kcp let the caller use the
// endpoint, and nothing more. What it reads or writes beyond the add-on's own
// rows of the caller's workspace, it asks about first (Call.Allowed).
type Endpoint struct {
	// Name is the endpoint's resource: a DNS label, the name of no kind of
	// the add-on, and neither "mcp" nor "ui".
	Name string
	// Handle answers one request.
	Handle func(w http.ResponseWriter, r *http.Request, call Call)
}

func (e Endpoint) validate() error {
	if problems := validation.IsDNS1123Label(e.Name); len(problems) > 0 {
		return fmt.Errorf("endpoint %q: %v", e.Name, problems)
	}
	if e.Handle == nil {
		return fmt.Errorf("endpoint %s has no handler", e.Name)
	}
	return nil
}

// Dependency is something the add-on's server needs besides kcp, such as its
// database (sdk/database): started when the add-on serves, and part of its
// readiness, which fails with the dependency's reason until it is ready.
type Dependency interface {
	// Name names it in the add-on's readiness and logs.
	Name() string
	// Start makes it ready in the background: it returns at once, keeps
	// trying until ctx ends, and reports through Check.
	Start(ctx context.Context)
	vwhealth.Checker
}
