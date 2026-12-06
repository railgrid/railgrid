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

// Package mcpapps is the agents add-on's policy for attended MCP App result
// views: which app HTML an operator reviewed, by the exact SHA-256 of its
// bytes, and what of a recorded call may be handed to such an app.
//
// The reviewed digests are the add-on's own configuration
// (AGENTS_MCP_APP_APPROVED_DIGESTS), set by whoever runs the add-on. They are
// never read from an object a tenant can write: a reviewer a tenant could
// edit reviews nothing. The default, an empty list, shows no app.
package mcpapps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// EnvApprovedDigests is the add-on's setting of reviewed app digests: a JSON
// object from ToolConnection name to the lowercase SHA-256 of each reviewed
// app HTML it may serve, e.g. {"reports":["9f86d0..."]}.
const EnvApprovedDigests = "AGENTS_MCP_APP_APPROVED_DIGESTS"

const (
	approvedDigestsConfigMaxBytes = 32 * 1024
	approvedConnectionMaxCount    = 64
	approvedDigestMaxCount        = 256
	approvedDigestsPerConnection  = 64
)

// Approved is the operator's reviewed app digests, by ToolConnection name.
// The zero value approves nothing.
type Approved map[string][]string

// ParseApproved parses the operator's explicit pin list. An empty value is
// an empty list, which shows no app.
func ParseApproved(raw string) (Approved, error) {
	if strings.TrimSpace(raw) == "" {
		return Approved{}, nil
	}
	if len(raw) > approvedDigestsConfigMaxBytes {
		return nil, fmt.Errorf("MCP App approved-digest configuration exceeds %d bytes", approvedDigestsConfigMaxBytes)
	}
	input, err := decodeApproved(raw)
	if err != nil {
		return nil, fmt.Errorf("MCP App approved-digest configuration must be a JSON object mapping ToolConnection names to SHA-256 arrays")
	}
	if err := validateApproved(input); err != nil {
		return nil, err
	}
	out := make(Approved, len(input))
	for connection, digests := range input {
		out[connection] = slices.Clone(digests)
	}
	return out, nil
}

func decodeApproved(raw string) (map[string][]string, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("expected JSON object")
	}
	input := map[string][]string{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		connection, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("connection key is not a string")
		}
		if _, duplicate := input[connection]; duplicate {
			return nil, fmt.Errorf("connection %q is repeated", connection)
		}
		var digests []string
		if err := decoder.Decode(&digests); err != nil {
			return nil, err
		}
		input[connection] = digests
	}
	closing, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if closing != json.Delim('}') {
		return nil, fmt.Errorf("expected closing object delimiter")
	}
	var trailing any
	if !errors.Is(decoder.Decode(&trailing), io.EOF) {
		return nil, fmt.Errorf("configuration has trailing data")
	}
	return input, nil
}

func validateApproved(input map[string][]string) error {
	if len(input) > approvedConnectionMaxCount {
		return fmt.Errorf("MCP App approved-digest configuration has more than %d connections", approvedConnectionMaxCount)
	}
	total := 0
	for connection, digests := range input {
		if len(validation.IsDNS1123Label(connection)) != 0 || strings.TrimSpace(connection) != connection {
			return fmt.Errorf("MCP App approved-digest connection %q must be a DNS label", connection)
		}
		if len(digests) == 0 || len(digests) > approvedDigestsPerConnection {
			return fmt.Errorf("MCP App approved-digest connection %q must have between 1 and %d pins", connection, approvedDigestsPerConnection)
		}
		seen := make(map[string]bool, len(digests))
		for _, digest := range digests {
			if !ValidDigest(digest) {
				return fmt.Errorf("MCP App approved-digest connection %q has a non-canonical SHA-256 pin", connection)
			}
			if seen[digest] {
				return fmt.Errorf("MCP App approved-digest connection %q repeats a SHA-256 pin", connection)
			}
			seen[digest] = true
			total++
			if total > approvedDigestMaxCount {
				return fmt.Errorf("MCP App approved-digest configuration has more than %d pins", approvedDigestMaxCount)
			}
		}
	}
	return nil
}

// ValidDigest is a lowercase hexadecimal SHA-256.
func ValidDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// Reviewed reports whether connection has any reviewed app: a view of a
// connection with none is refused before the server is asked anything.
func (a Approved) Reviewed(connection string) bool { return len(a[connection]) > 0 }

// Approves reports whether digest is a reviewed app of connection: exactly
// that connection and that lowercase digest.
func (a Approved) Approves(connection, digest string) bool {
	return ValidDigest(digest) && slices.Contains(a[connection], digest)
}
