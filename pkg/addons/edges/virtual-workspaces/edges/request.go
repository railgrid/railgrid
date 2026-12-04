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
	"errors"
	"net/http"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Request is one verb on one object, or, with no Name and Verb, a resource of
// the workspace: what the add-on's server parsed out of the path kcp
// forwarded.
type Request = virtualworkspace.Request

// IsClusterID reports whether s can be a kcp logical cluster name. A
// workspace path (root:org:team) is not one.
func IsClusterID(s string) bool { return virtualworkspace.IsClusterID(s) }

// ErrDenied is a caller who may not see the object the verb is on, or an
// object that is not there or is going. It is answered as not found.
var ErrDenied = errors.New("denied")

// WriteError answers a request the handler refused.
func WriteError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, ErrDenied) {
		status = http.StatusNotFound
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, http.StatusText(status), status)
}
