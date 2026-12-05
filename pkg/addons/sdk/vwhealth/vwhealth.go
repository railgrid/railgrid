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

// Package vwhealth is an add-on's readiness: whether it is actually watching
// the workspaces that bound its APIExport, through the export's virtual
// workspace.
//
// Readiness is assembled from Checkers attached to it, each reporting from
// its own state rather than on a clock: the workspaces manager every replica
// runs (sdk/workspaces), and, while a replica leads, the controllers'
// manager. A replica whose watches failed is alive and not ready; one that
// leads and watches nothing is exactly the silent state readiness exists to
// expose.
package vwhealth

import (
	"fmt"
	"sort"
	"sync"
)

// Checker reports why something is not ready, or nil:
// apiexportprovider.Provider is one.
type Checker interface {
	Check() error
}

// Readiness is the add-on's readiness, from the Checkers attached to it. The
// zero value is ready and has nothing attached.
type Readiness struct {
	mu       sync.RWMutex
	attached map[string]attachment
	// nextID tells one attachment under a name from a later one, so the
	// earlier one's detach does not remove its replacement.
	nextID uint64
}

type attachment struct {
	id      uint64
	checker Checker
}

// Attach makes r also report c's result, prefixed with name, until the
// returned detach function is called. Attaching under a name already in use
// replaces the earlier Checker.
//
// One attachment per controller term is the intended shape for the leader's
// manager: attached when the term starts, detached when it ends. A nil c is a
// no-op that returns a no-op detach.
func (r *Readiness) Attach(name string, c Checker) (detach func()) {
	if c == nil {
		return func() {}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attached == nil {
		r.attached = map[string]attachment{}
	}
	r.nextID++
	id := r.nextID
	r.attached[name] = attachment{id: id, checker: c}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.attached[name].id == id {
			delete(r.attached, name)
		}
	}
}

// Check reports why the add-on is not ready, or nil: the first attached
// Checker that fails, in name order.
func (r *Readiness) Check() error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.attached))
	for name := range r.attached {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := r.attached[name].checker.Check(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
