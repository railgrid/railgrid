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

// Package structured holds a run's answer to a JSON Schema: the `run` verb's
// resultSchema. The schema is checked when the run is asked for, the agent
// is told it in its task, and the answer is judged when the turn completes.
package structured

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	// MaxSchemaBytes bounds a resultSchema.
	MaxSchemaBytes = 16 << 10
	// MaxResultBytes bounds an answer judged against one.
	MaxResultBytes = 64 << 10
)

// The states of a verdict.
const (
	Valid   = "valid"
	Missing = "missing"
	Invalid = "invalid"
)

var errMissing = errors.New("structured result missing")

// ValidateSchema reports a schema a run may not be asked to meet: too large,
// too deep, remote or recursive references, or not a JSON Schema at all.
func ValidateSchema(raw json.RawMessage) error {
	if len(raw) > MaxSchemaBytes {
		return fmt.Errorf("exceeds %d bytes", MaxSchemaBytes)
	}
	var shape any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&shape); err != nil {
		return fmt.Errorf("is invalid JSON: %w", err)
	}
	if err := checkBounds(shape, 0); err != nil {
		return err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return fmt.Errorf("is not a supported JSON Schema: %w", err)
	}
	if _, err := schema.Resolve(&jsonschema.ResolveOptions{}); err != nil {
		return fmt.Errorf("is not a supported JSON Schema: %w", err)
	}
	return nil
}

// checkBounds refuses references and caps the schema's size before the
// resolver or the validator see what a caller wrote.
func checkBounds(v any, depth int) error {
	if depth > 16 {
		return errors.New("nesting exceeds 16 levels")
	}
	switch x := v.(type) {
	case map[string]any:
		if len(x) > 256 {
			return errors.New("schema object exceeds 256 fields")
		}
		if _, ok := x["$ref"]; ok {
			return errors.New("$ref is unsupported")
		}
		if _, ok := x["$dynamicRef"]; ok {
			return errors.New("$dynamicRef is unsupported")
		}
		for key, child := range x {
			if len(key) > 128 {
				return errors.New("schema keyword exceeds 128 bytes")
			}
			if err := checkBounds(child, depth+1); err != nil {
				return err
			}
		}
	case []any:
		if len(x) > 256 {
			return errors.New("schema array exceeds 256 entries")
		}
		for _, child := range x {
			if err := checkBounds(child, depth+1); err != nil {
				return err
			}
		}
	case string:
		if len(x) > 4096 {
			return errors.New("schema string exceeds 4096 bytes")
		}
	}
	return nil
}

// Canonical is the schema re-encoded once, without the caller's whitespace.
func Canonical(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var value any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&value) != nil {
		return raw
	}
	out, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	return out
}

// Task is task with the answer's contract appended. It is part of the task
// on purpose: whoever reads the transcript sees what the agent was asked to
// return.
func Task(task string, schema json.RawMessage) string {
	if len(schema) == 0 {
		return task
	}
	return task + "\n\n---\nYour final answer must be exactly one JSON document, with no other text, that validates against this JSON Schema:\n\n" + string(Canonical(schema))
}

// Verdict is what came of an answer: State, and for a valid one the digest
// and size of the JSON document.
type Verdict struct {
	State  string
	Digest string
	Size   int
}

// Judge holds the answer of a completed turn to schema. err says why a
// verdict is not Valid; its text never quotes the answer.
func Judge(schema json.RawMessage, answer string) (Verdict, error) {
	data, err := document(unfence(answer))
	if err == nil {
		err = validate(schema, data)
	}
	if err != nil {
		state := Invalid
		if errors.Is(err, errMissing) {
			state = Missing
		}
		return Verdict{State: state}, err
	}
	sum := sha256.Sum256(data)
	return Verdict{State: Valid, Digest: hex.EncodeToString(sum[:]), Size: len(data)}, nil
}

func document(text string) ([]byte, error) {
	raw := []byte(strings.TrimSpace(text))
	if len(raw) == 0 {
		return nil, errMissing
	}
	if !json.Valid(raw) {
		return nil, errors.New("structured result is not valid JSON")
	}
	return raw, nil
}

func validate(schemaRaw, resultRaw []byte) error {
	if len(resultRaw) > MaxResultBytes {
		return fmt.Errorf("structured result exceeds %d bytes", MaxResultBytes)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(schemaRaw, &schema); err != nil {
		return errors.New("the run's result schema is invalid")
	}
	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{})
	if err != nil {
		return fmt.Errorf("the run's result schema is invalid: %w", err)
	}
	var result any
	if err := json.Unmarshal(resultRaw, &result); err != nil {
		return fmt.Errorf("structured result is invalid JSON: %w", err)
	}
	if err := resolved.Validate(result); err != nil {
		// The validator may quote the answer; the Run says only that it failed.
		return errors.New("structured result does not match schema")
	}
	return nil
}

// unfence takes off one Markdown code fence around the whole answer: models
// fence JSON even when told not to, and a fence is presentation.
func unfence(text string) string {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "```") || !strings.HasSuffix(t, "```") || len(t) < 6 {
		return text
	}
	body := strings.TrimSuffix(strings.TrimPrefix(t, "```"), "```")
	newline := strings.IndexByte(body, '\n')
	if newline < 0 {
		return text
	}
	if info := strings.TrimSpace(body[:newline]); info != "" && !strings.EqualFold(info, "json") {
		return text
	}
	return body[newline+1:]
}
