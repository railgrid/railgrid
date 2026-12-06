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

package mcpapps

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
)

const (
	// MaxInputBytes bounds the recorded arguments a view hands an app; a
	// call with more hands it none.
	MaxInputBytes = 16 * 1024
	// MaxResultBytes bounds the result a view hands an app: an MCP result
	// the model may be given is no larger.
	MaxResultBytes = 64 << 10

	maxInputDepth   = 12
	maxInputEntries = 256
	maxInputString  = 16 * 1024
)

// credentialKey is a key whose value is never handed to an app, at any
// depth. It is a limited key-name filter: a credential under another name,
// or inside a string, is not found by it, which is why an app, its
// arguments and its results must hold no secret in the first place.
var credentialKey = regexp.MustCompile(`(?i)authorization|bearer|token|secret|password|credential|api[-_]?key`)

var prototypeKeys = []string{"__proto__", "constructor", "prototype"}

// ViewInput is the recorded arguments of a call as an app may see them:
// one JSON object, bounded, without credential-like keys. "" is none: the
// arguments are larger than MaxInputBytes, or are not one JSON object.
func ViewInput(arguments string) string {
	if arguments == "" || len(arguments) > MaxInputBytes {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(arguments)))
	decoder.UseNumber()
	var parsed map[string]any
	if err := decoder.Decode(&parsed); err != nil || parsed == nil {
		return ""
	}
	if !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return ""
	}
	value, _ := clean(parsed, 0)
	cleaned, _ := value.(map[string]any)
	if cleaned == nil {
		return ""
	}
	out, err := json.Marshal(cleaned)
	if err != nil || len(out) > MaxInputBytes {
		return ""
	}
	return string(out)
}

// clean is value without credential-like keys, bounded; false leaves it
// out.
func clean(value any, depth int) (any, bool) {
	if depth > maxInputDepth {
		return nil, false
	}
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		kept := 0
		for _, key := range sortedKeys(v) {
			if kept == maxInputEntries {
				break
			}
			kept++
			if slices.Contains(prototypeKeys, key) || credentialKey.MatchString(key) {
				continue
			}
			if child, ok := clean(v[key], depth+1); ok {
				out[key] = child
			}
		}
		return out, true
	case []any:
		out := []any{}
		for _, item := range v[:min(len(v), maxInputEntries)] {
			if child, ok := clean(item, depth+1); ok {
				out = append(out, child)
			}
		}
		return out, true
	case string:
		if len(v) > maxInputString {
			return v[:maxInputString], true
		}
		return v, true
	case json.Number, bool, nil:
		return v, true
	default:
		return nil, false
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
