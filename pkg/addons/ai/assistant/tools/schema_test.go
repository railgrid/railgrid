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

package tools

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestPrepareSchema_ValidUnchanged(t *testing.T) {
	raw := json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
	got, err := PrepareSchema(raw)
	if err != nil {
		t.Fatalf("PrepareSchema: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("expected valid schema unchanged, got %s", got)
	}
}

func TestPrepareSchema_EmptyNormalized(t *testing.T) {
	got, err := PrepareSchema(nil)
	if err != nil {
		t.Fatalf("PrepareSchema(nil): %v", err)
	}
	if string(got) != `{"type":"object","properties":{}}` {
		t.Fatalf("got %s", got)
	}
}

func TestPrepareSchema_RejectsInvalidInputs(t *testing.T) {
	cases := map[string]string{
		"invalid json":         `{not json`,
		"null":                 `null`,
		"array":                `[]`,
		"non-object root type": `{"type":"string"}`,
		"external ref":         `{"type":"object","properties":{"x":{"$ref":"https://example.com/s.json"}}}`,
		"dangling ref":         `{"type":"object","properties":{"x":{"$ref":"#/$defs/missing"}}}`,
		"unbreakable cycle":    `{"type":"object","properties":{"x":{"$ref":"#/$defs/a"}},"$defs":{"a":{"$ref":"#/$defs/a"}}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := PrepareSchema(json.RawMessage(raw)); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
	rootOneOf := json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"oneOf":[{"required":["a"]},{"required":["b"]}]}`)
	got, err := PrepareSchema(rootOneOf)
	if err != nil {
		t.Fatalf("expected root oneOf preserved for non-Gemini providers, got %v", err)
	}
	if !bytes.Equal(got, rootOneOf) {
		t.Fatalf("expected root oneOf unchanged, got %s", got)
	}
}

func TestPrepareSchema_SafeRecursiveCycleUnchanged(t *testing.T) {
	raw := json.RawMessage(`{
		"type":"object",
		"properties":{
			"where":{"$ref":"#/$defs/predicate"}
		},
		"$defs":{
			"predicate":{
				"type":"object",
				"properties":{
					"field":{"type":"string"},
					"all":{"type":"array","items":{"$ref":"#/$defs/predicate"}},
					"not":{"$ref":"#/$defs/predicate"}
				}
			}
		}
	}`)
	got, err := PrepareSchema(raw)
	if err != nil {
		t.Fatalf("PrepareSchema: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("expected safe recursive schema unchanged, got %s", got)
	}
}

func TestPrepareSchema_RepairsMandatoryPredicateCycles(t *testing.T) {
	broken := json.RawMessage(`{
		"type":"object",
		"properties":{
			"model":{"type":"string"},
			"where":{"$ref":"#/$defs/predicate"}
		},
		"required":["model"],
		"$defs":{
			"predicate":{
				"oneOf":[
					{
						"type":"object",
						"properties":{"field":{"type":"string"},"op":{"type":"string"}},
						"required":["field","op"]
					},
					{
						"type":"object",
						"properties":{
							"all":{"type":"array","minItems":1,"maxItems":64,"items":{"$ref":"#/$defs/predicate"}}
						},
						"required":["all"]
					},
					{
						"type":"object",
						"properties":{
							"any":{"type":"array","minItems":1,"maxItems":64,"items":{"$ref":"#/$defs/predicate"}}
						},
						"required":["any"]
					},
					{
						"type":"object",
						"properties":{
							"not":{"$ref":"#/$defs/predicate"}
						},
						"required":["not"]
					}
				]
			}
		}
	}`)
	got, err := PrepareSchema(broken)
	if err != nil {
		t.Fatalf("PrepareSchema: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("unmarshal repaired: %v", err)
	}
	defs := doc["$defs"].(map[string]any)
	pred := defs["predicate"].(map[string]any)
	branches := pred["oneOf"].([]any)

	// Leaf branch keeps its required fields.
	leaf := branches[0].(map[string]any)
	if req := leaf["required"].([]any); len(req) != 2 {
		t.Fatalf("leaf required fields altered: %v", req)
	}
	// all branch has minItems removed.
	allProps := branches[1].(map[string]any)["properties"].(map[string]any)["all"].(map[string]any)
	if _, hasMin := allProps["minItems"]; hasMin {
		t.Fatalf("expected all.minItems removed, got %v", allProps)
	}
	// any branch has minItems removed.
	anyProps := branches[2].(map[string]any)["properties"].(map[string]any)["any"].(map[string]any)
	if _, hasMin := anyProps["minItems"]; hasMin {
		t.Fatalf("expected any.minItems removed, got %v", anyProps)
	}
	// not branch has required removed because "not" has no array wrapper.
	notBranch := branches[3].(map[string]any)
	if _, hasReq := notBranch["required"]; hasReq {
		t.Fatalf("expected not.required removed, got %v", notBranch["required"])
	}
}

func TestMatchSchemaRejection(t *testing.T) {
	predicateSchema := json.RawMessage(`{"type":"object","properties":{"where":{"$ref":"#/$defs/predicate"}},"$defs":{"predicate":{"type":"object"}}}`)
	simpleSchema := json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)
	specs := []SchemaRef{
		{Name: "read_file", Schema: simpleSchema},
		{Name: "semantic_ai__generate_sql", Schema: predicateSchema},
		{Name: "semantic_ai__validate_query", Schema: predicateSchema},
		{Name: "dropbox_mcp__search", Schema: simpleSchema},
	}

	t.Run("gemini predicate ref loop matches only predicate tools", func(t *testing.T) {
		msg := `[{"error":{"code":400,"message":"ref loops are only supported if they include optional or nullable property values, or a potentially-zero-length array items, but a ref loop of required fields was found at $defs.predicate.oneOf.1.properties.all.items","status":"INVALID_ARGUMENT"}}]`
		ok, indices := MatchSchemaRejection(400, msg, specs)
		if !ok || !slices.Equal(indices, []int{1, 2}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[1 2]", ok, indices)
		}
	})

	t.Run("openai function name rejection", func(t *testing.T) {
		msg := "Invalid schema for function 'dropbox_mcp__search': In context=(), 'type' is required."
		ok, indices := MatchSchemaRejection(400, msg, specs)
		if !ok || !slices.Equal(indices, []int{3}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[3]", ok, indices)
		}
	})

	t.Run("openai tools[2].function.parameters", func(t *testing.T) {
		msg := "Invalid 'tools[2].function.parameters': schema must be of type 'object'."
		ok, indices := MatchSchemaRejection(400, msg, specs)
		if !ok || !slices.Equal(indices, []int{2}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[2]", ok, indices)
		}
	})

	t.Run("anthropic tools.1.custom.input_schema", func(t *testing.T) {
		msg := "tools.1.custom.input_schema: JSON schema is invalid"
		ok, indices := MatchSchemaRejection(400, msg, specs)
		if !ok || !slices.Equal(indices, []int{1}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[1]", ok, indices)
		}
	})

	t.Run("gemini tools[0].function_declarations[3].parameters", func(t *testing.T) {
		msg := "Unable to submit request because `tools[0].function_declarations[3].parameters`: invalid schema"
		ok, indices := MatchSchemaRejection(400, msg, specs)
		if !ok || !slices.Equal(indices, []int{3}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[3]", ok, indices)
		}
	})

	t.Run("non-schema errors ignored", func(t *testing.T) {
		for _, tc := range []struct {
			status int
			msg    string
		}{
			{400, "Function call is missing a thought_signature in functionCall parts"},
			{400, "context_length_exceeded: too many tokens"},
			{401, "Invalid schema for function 'dropbox_mcp__search'"},
			{500, "tools[0].function.parameters failed"},
		} {
			ok, indices := MatchSchemaRejection(tc.status, tc.msg, specs)
			if ok || len(indices) != 0 {
				t.Fatalf("status=%d msg=%q got ok=%v indices=%v, want false nil", tc.status, tc.msg, ok, indices)
			}
		}
	})

	t.Run("fallback drop drops external prefixed tools first", func(t *testing.T) {
		drop := SelectFallbackDrop(specs)
		if !slices.Equal(drop, []int{1, 2, 3}) {
			t.Fatalf("got %v, want [1 2 3]", drop)
		}
		dropRemaining := SelectFallbackDrop(specs[:1])
		if !slices.Equal(dropRemaining, []int{0}) {
			t.Fatalf("got %v, want [0]", dropRemaining)
		}
	})

	t.Run("notice formatting", func(t *testing.T) {
		n := FormatDisabledToolsNotice([]string{"a", "b", "c", "d", "e", "f"}, "bad   schema\nfor tools")
		if !strings.Contains(n, "a, b, c, d, e, and 1 more") || !strings.Contains(n, "bad schema for tools") {
			t.Fatalf("unexpected notice: %q", n)
		}
	})

	t.Run("common english tool names not falsely matched in error prose", func(t *testing.T) {
		proseSpecs := []SchemaRef{
			{Name: "items", Schema: simpleSchema},
			{Name: "required", Schema: simpleSchema},
			{Name: "status", Schema: simpleSchema},
			{Name: "semantic_ai__generate_sql", Schema: predicateSchema},
		}
		msg := `[{"error":{"code":400,"message":"ref loops are only supported if they include optional or nullable property values, or a potentially-zero-length array items, but a ref loop of required fields was found at $defs.predicate.oneOf.1.properties.all.items","status":"INVALID_ARGUMENT"}}]`
		ok, indices := MatchSchemaRejection(400, msg, proseSpecs)
		if !ok || !slices.Equal(indices, []int{3}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[3]", ok, indices)
		}
		openAIMsg := "Invalid 'tools[3].function.parameters': 'required' must be an array of strings for items"
		ok, indices = MatchSchemaRejection(400, openAIMsg, proseSpecs)
		if !ok || !slices.Equal(indices, []int{3}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[3]", ok, indices)
		}
	})

	t.Run("notice redacts secrets in reason", func(t *testing.T) {
		n := FormatDisabledToolsNotice([]string{"ext__tool"}, "Bearer secret-tok-123 sk-abc123456 api_key=mysecretkey99")
		if strings.Contains(n, "secret-tok-123") || strings.Contains(n, "sk-abc123456") || strings.Contains(n, "mysecretkey99") {
			t.Fatalf("expected secrets redacted, got %q", n)
		}
		if !strings.Contains(n, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] marker, got %q", n)
		}
	})

	t.Run("explicit index prevents innocent $defs sibling from matching", func(t *testing.T) {
		msg := "tools[0].function_declarations[2].parameters: ref loop at $defs.predicate.oneOf.1.properties.all.items"
		ok, indices := MatchSchemaRejection(400, msg, specs)
		if !ok || !slices.Equal(indices, []int{2}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[2]", ok, indices)
		}
	})

	t.Run("case-insensitive quoted Function or Tool name matches", func(t *testing.T) {
		msg := "Invalid schema for Function 'dropbox_mcp__search': missing type"
		ok, indices := MatchSchemaRejection(400, msg, specs)
		if !ok || !slices.Equal(indices, []int{3}) {
			t.Fatalf("got ok=%v indices=%v, want ok=true indices=[3]", ok, indices)
		}
	})

	t.Run("FormatSkippedToolsNotice redacts credentials and bounds length", func(t *testing.T) {
		longURL := "https://user:supersecret@example.com/" + strings.Repeat("a", 300)
		got := FormatSkippedToolsNotice([]string{"ext__tool (external $ref \"" + longURL + "\" is unsupported)"})
		if strings.Contains(got, "supersecret") {
			t.Fatalf("expected credential redacted, got %q", got)
		}
		if !strings.Contains(got, "[REDACTED]") || len(got) > 260 {
			t.Fatalf("expected bounded redacted notice, got %q (len=%d)", got, len(got))
		}
	})

	t.Run("tightened heuristic ignores unrelated 400s", func(t *testing.T) {
		for _, msg := range []string{
			"tools[0].type is not supported",
			"response_schema: invalid $defs.answer",
			"ref loop in response_format at $defs.unknown",
		} {
			ok, indices := MatchSchemaRejection(400, msg, specs)
			if ok || len(indices) != 0 {
				t.Fatalf("msg=%q got ok=%v indices=%v, want false nil", msg, ok, indices)
			}
		}
	})
}

func TestPrepareSchema_SharedDefsDAGAndNullQuirks(t *testing.T) {
	t.Run("15-level shared DAG avoids exponential visit blowup", func(t *testing.T) {
		defs := map[string]any{
			"L0": map[string]any{"type": "object", "properties": map[string]any{"v": map[string]any{"type": "string"}}},
		}
		for i := 1; i <= 15; i++ {
			prev := "#/$defs/L" + string(rune('0'+i-1))
			if i-1 >= 10 {
				prev = "#/$defs/L1" + string(rune('0'+(i-1-10)))
			}
			key := "L" + string(rune('0'+i))
			if i >= 10 {
				key = "L1" + string(rune('0'+(i-10)))
			}
			defs[key] = map[string]any{
				"type": "object",
				"properties": map[string]any{
					"left":  map[string]any{"$ref": prev},
					"right": map[string]any{"$ref": prev},
				},
			}
		}
		raw, err := json.Marshal(map[string]any{
			"type": "object",
			"properties": map[string]any{
				"top": map[string]any{"$ref": "#/$defs/L15"},
			},
			"$defs": defs,
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := PrepareSchema(raw)
		if err != nil {
			t.Fatalf("PrepareSchema on 15-level DAG: %v", err)
		}
		if !bytes.Equal(got, raw) {
			t.Fatalf("expected DAG schema unchanged")
		}
	})

	t.Run("mutual recursion mandatory cycle caught even when A->B was also reached optionally", func(t *testing.T) {
		raw := json.RawMessage(`{
			"type":"object",
			"properties":{"a":{"$ref":"#/$defs/A"}},
			"$defs":{
				"A":{
					"type":"object",
					"properties":{
						"optB":{"$ref":"#/$defs/B"},
						"reqB":{"$ref":"#/$defs/B"}
					},
					"required":["reqB"]
				},
				"B":{
					"type":"object",
					"properties":{
						"reqA":{"$ref":"#/$defs/A"}
					},
					"required":["reqA"]
				}
			}
		}`)
		got, err := PrepareSchema(raw)
		if err != nil {
			t.Fatalf("PrepareSchema: %v", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(got, &doc); err != nil {
			t.Fatal(err)
		}
		b := doc["$defs"].(map[string]any)["B"].(map[string]any)
		if _, hasReq := b["required"]; hasReq {
			t.Fatalf("expected B.required removed to break mandatory mutual cycle, got %v", b["required"])
		}
	})

	t.Run("normalizes null quirks and missing array items, rejects non-object properties", func(t *testing.T) {
		quirky := json.RawMessage(`{
			"type":"object",
			"properties":null,
			"$defs":{
				"arr":{"type":"array","items":null},
				"obj":{"type":"object","properties":null,"required":null}
			},
			"definitions":null
		}`)
		got, err := PrepareSchema(quirky)
		if err != nil {
			t.Fatalf("PrepareSchema(quirky): %v", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(got, &doc); err != nil {
			t.Fatal(err)
		}
		if _, ok := doc["properties"].(map[string]any); !ok {
			t.Fatalf("expected root properties object, got %T", doc["properties"])
		}
		if _, has := doc["definitions"]; has {
			t.Fatalf("expected nil definitions deleted")
		}
		defs := doc["$defs"].(map[string]any)
		arr := defs["arr"].(map[string]any)
		if _, ok := arr["items"].(map[string]any); !ok {
			t.Fatalf("expected array items object, got %T", arr["items"])
		}
		obj := defs["obj"].(map[string]any)
		if _, has := obj["properties"]; has {
			t.Fatalf("expected nil nested properties deleted")
		}
		if _, has := obj["required"]; has {
			t.Fatalf("expected nil required deleted")
		}
		if _, err := PrepareSchema(json.RawMessage(`{"type":"object","properties":123}`)); err == nil {
			t.Fatalf("expected error for non-object properties")
		}
		nullableArr, err := PrepareSchema(json.RawMessage(`{"type":"object","properties":{"xs":{"type":["array","null"]}}}`))
		if err != nil {
			t.Fatalf("PrepareSchema(nullable array): %v", err)
		}
		var arrDoc map[string]any
		if err := json.Unmarshal(nullableArr, &arrDoc); err != nil {
			t.Fatal(err)
		}
		xs := arrDoc["properties"].(map[string]any)["xs"].(map[string]any)
		if _, ok := xs["items"].(map[string]any); !ok {
			t.Fatalf("expected nullable array items object, got %T", xs["items"])
		}
	})

	t.Run("map-value cycles break when minProperties absent and relax minProperties >= 1", func(t *testing.T) {
		safeMap := json.RawMessage(`{
			"type":"object",
			"properties":{"node":{"$ref":"#/$defs/node"}},
			"$defs":{
				"node":{
					"type":"object",
					"additionalProperties":{"$ref":"#/$defs/node"}
				}
			}
		}`)
		got, err := PrepareSchema(safeMap)
		if err != nil {
			t.Fatalf("PrepareSchema(safeMap): %v", err)
		}
		if !bytes.Equal(got, safeMap) {
			t.Fatalf("expected safe map cycle unchanged, got %s", got)
		}

		reqMap := json.RawMessage(`{
			"type":"object",
			"properties":{"node":{"$ref":"#/$defs/node"}},
			"$defs":{
				"node":{
					"type":"object",
					"minProperties":1,
					"patternProperties":{"^a":{"$ref":"#/$defs/node"}}
				}
			}
		}`)
		repaired, err := PrepareSchema(reqMap)
		if err != nil {
			t.Fatalf("PrepareSchema(reqMap): %v", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(repaired, &doc); err != nil {
			t.Fatal(err)
		}
		node := doc["$defs"].(map[string]any)["node"].(map[string]any)
		if _, hasMin := node["minProperties"]; hasMin {
			t.Fatalf("expected minProperties removed, got %v", node["minProperties"])
		}
	})
}
