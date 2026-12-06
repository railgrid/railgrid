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

package mcpsources

import (
	"encoding/json"
	"errors"
	"fmt"
)

// FromMeta reads the sources a tool result's `_meta` carries: the consumer's
// half of Attach. A result without sources has none. A list longer than
// MaxSources or larger than MaxBytes is refused whole, as is one that is not
// a list of references; an incomplete reference (no UID, no name) is dropped,
// because an object without identity cannot be cited.
func FromMeta(meta map[string]any) ([]Reference, error) {
	ns, ok := meta[metaNamespace].(map[string]any)
	if !ok {
		return nil, nil
	}
	raw, ok := ns[metaField]
	if !ok || raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("sources: %w", err)
	}
	if len(encoded) > MaxBytes {
		return nil, fmt.Errorf("sources: %d bytes, more than %d", len(encoded), MaxBytes)
	}
	var refs []Reference
	if err := json.Unmarshal(encoded, &refs); err != nil {
		return nil, errors.New("sources: not a list of references")
	}
	if len(refs) > MaxSources {
		return nil, fmt.Errorf("sources: %d, more than %d", len(refs), MaxSources)
	}
	out := refs[:0]
	seen := map[string]bool{}
	for _, ref := range refs {
		if !ref.complete() || seen[ref.Object.UID] {
			continue
		}
		seen[ref.Object.UID] = true
		out = append(out, ref)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
