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
	"fmt"
	"os"
	"strings"
	"testing"
)

// The console derives the same reference; both read this fixture.
func TestCitationRefFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/resource-citation-refs.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct{ UID, Ref string }
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range fixture.Cases {
		if got := CitationRef(c.UID); got != c.Ref {
			t.Errorf("CitationRef(%q) = %q, want %q", c.UID, got, c.Ref)
		}
	}
}

func TestCitationGuidance(t *testing.T) {
	if got := CitationGuidance("x", []Reference{instance("a", "short")}); got != "" {
		t.Fatalf("an uncitable uid must give no guidance, got %q", got)
	}
	got := CitationGuidance("Workspace objects this call read:", []Reference{
		instance("checkout", "b4facd47-351a-4736-ae36-d19ed124540c"),
		instance("checkout-again", "b4facd47-351a-4736-ae36-d19ed124540c"),
	})
	if !strings.HasPrefix(got, "Workspace objects this call read:") ||
		!strings.Contains(got, "- instances.infrastructure.railgrid.ai checkout: #resource=o_b4facd47351a") ||
		strings.Contains(got, "checkout-again") {
		t.Fatalf("guidance =\n%s", got)
	}

	labelled := instance("doc-c94eb33085aade68", "28044d62-43c4-4000-8000-000000000001")
	labelled.Label = "Q4\nEngineering   Spec"
	gotLabelled := CitationGuidance("Workspace objects this call read:", []Reference{labelled})
	if !strings.Contains(gotLabelled, "- instances.infrastructure.railgrid.ai Q4 Engineering Spec (doc-c94eb33085aade68): #resource=o_28044d6243c4") {
		t.Fatalf("labelled guidance =\n%s", gotLabelled)
	}
}

func TestFromMeta(t *testing.T) {
	meta := Attach(map[string]any{"other": 1}, instance("a", "u-1"))
	// What arrives over the wire is decoded JSON, not the typed slice.
	raw, _ := json.Marshal(meta)
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	refs, err := FromMeta(wire)
	if err != nil || len(refs) != 1 || refs[0].Object.Name != "a" || refs[0].Object.UID != "u-1" {
		t.Fatalf("refs = %+v, err = %v", refs, err)
	}

	if refs, err := FromMeta(nil); refs != nil || err != nil {
		t.Fatalf("no meta: %v %v", refs, err)
	}
	if refs, err := FromMeta(map[string]any{"railgrid": map[string]any{"sources": "x"}}); refs != nil || err == nil {
		t.Fatalf("not a list must be refused: %v %v", refs, err)
	}
	incomplete := map[string]any{"railgrid": map[string]any{"sources": []any{map[string]any{"object": map[string]any{"name": "a", "version": "v1", "resource": "r"}}}}}
	if refs, err := FromMeta(incomplete); refs != nil || err != nil {
		t.Fatalf("an incomplete reference must be dropped: %v %v", refs, err)
	}

	var many []any
	for i := range MaxSources + 1 {
		ref := instance(fmt.Sprintf("i%d", i), fmt.Sprintf("u-%d", i))
		var v any
		b, _ := json.Marshal(ref)
		_ = json.Unmarshal(b, &v)
		many = append(many, v)
	}
	if refs, err := FromMeta(map[string]any{"railgrid": map[string]any{"sources": many}}); refs != nil || err == nil {
		t.Fatalf("more than MaxSources must be refused: %d %v", len(refs), err)
	}
	big := []any{map[string]any{"label": strings.Repeat("x", MaxBytes)}}
	if refs, err := FromMeta(map[string]any{"railgrid": map[string]any{"sources": big}}); refs != nil || err == nil {
		t.Fatalf("more than MaxBytes must be refused: %v", err)
	}
}
