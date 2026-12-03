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

// Package mcpsources lets a provider MCP tool say which exact tenant objects
// its result was read from.
//
// The sources ride in the tool result's `_meta.railgrid.sources`. The hub MCP
// aggregate forwards them unchanged, and the Agents provider records them on
// the tool receipt. They are provenance, never authority: every consumer
// rechecks the current caller's access to the object (and its UID) before it
// shows anything derived from the result. Agents uses them to
//
//   - gate re-reading a saved capture of the result, and
//   - let the assistant cite an object it actually read, so the portal can
//     link that exact object instead of guessing from names in prose.
//
// A provider attaches sources only for objects it read on the caller's behalf
// in this call. Never attach an object the caller was not shown.
//
// The package has no MCP SDK dependency: Attach returns the `_meta` map, which
// a go-sdk handler assigns as `&mcp.CallToolResult{Meta: mcpsources.Attach(nil,
// refs...)}` (leaving Content nil keeps the SDK's normal rendering of the
// typed output).
package mcpsources

import (
	"encoding/json"
	"strings"
)

const (
	// MaxSources is the most sources one result may carry. A consumer
	// rejects a result that carries more, so Attach stops here.
	MaxSources = 32
	// MaxBytes bounds the encoded sources list, matching the consumer.
	MaxBytes = 32 * 1024

	metaNamespace = "railgrid"
	metaField     = "sources"
)

// Object is the exact tenant object a tool read. UID makes a delete and
// recreate under the same name a different object.
type Object struct {
	Group     string `json:"group,omitempty"`
	Version   string `json:"version"`
	Resource  string `json:"resource"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
}

// Access is one API action needed to use the source.
type Access struct {
	Group       string `json:"group,omitempty"`
	Version     string `json:"version"`
	Resource    string `json:"resource"`
	Subresource string `json:"subresource,omitempty"`
	Namespace   string `json:"namespace,omitempty"`
	Name        string `json:"name,omitempty"`
	Verb        string `json:"verb"`
}

// Reference is one source on a tool result.
type Reference struct {
	Label  string   `json:"label,omitempty"`
	Object Object   `json:"object"`
	Access []Access `json:"access"`
}

// Get is the common case: the result was read with `get` on the object
// itself, so using the source later needs exactly that permission.
func Get(obj Object) Reference {
	return Reference{
		Object: obj,
		Access: []Access{{
			Group: obj.Group, Version: obj.Version, Resource: obj.Resource,
			Namespace: obj.Namespace, Name: obj.Name, Verb: "get",
		}},
	}
}

func (r Reference) complete() bool {
	o := r.Object
	return strings.TrimSpace(o.Version) != "" && strings.TrimSpace(o.Resource) != "" &&
		strings.TrimSpace(o.Name) != "" && strings.TrimSpace(o.UID) != "" && len(r.Access) > 0
}

// Attach returns meta with `railgrid.sources` set to refs, keeping any other
// `_meta` and `_meta.railgrid` fields. References without a UID are dropped
// (an object without identity cannot be cited), duplicates collapse, and the
// list stops at MaxSources entries or MaxBytes encoded, whichever comes first,
// so a large listing degrades to fewer citable objects rather than a result
// the consumer rejects. With nothing to attach, meta is returned unchanged.
func Attach(meta map[string]any, refs ...Reference) map[string]any {
	kept := make([]Reference, 0, min(len(refs), MaxSources))
	seen := map[string]bool{}
	size := 2 // the enclosing brackets
	for _, ref := range refs {
		if len(kept) == MaxSources {
			break
		}
		if !ref.complete() || seen[ref.Object.UID] {
			continue
		}
		encoded, err := json.Marshal(ref)
		if err != nil {
			continue
		}
		if size+len(encoded)+1 > MaxBytes {
			break
		}
		size += len(encoded) + 1
		seen[ref.Object.UID] = true
		kept = append(kept, ref)
	}
	if len(kept) == 0 {
		return meta
	}
	out := make(map[string]any, len(meta)+1)
	for k, v := range meta {
		out[k] = v
	}
	ns := map[string]any{}
	if existing, ok := out[metaNamespace].(map[string]any); ok {
		for k, v := range existing {
			ns[k] = v
		}
	}
	ns[metaField] = kept
	out[metaNamespace] = ns
	return out
}
