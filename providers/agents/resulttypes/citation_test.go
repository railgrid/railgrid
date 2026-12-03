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

package resulttypes

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestObjectCitationRef checks the vectors the portal's objectCitationRef
// is tested against too, so the two derivations cannot drift apart.
func TestObjectCitationRef(t *testing.T) {
	data, err := os.ReadFile("../../../test/fixtures/resource-citation-refs.json")
	if err != nil {
		t.Fatalf("reading shared citation vectors: %v", err)
	}
	var fixture struct {
		Cases []struct {
			UID string `json:"uid"`
			Ref string `json:"ref"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decoding shared citation vectors: %v", err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("shared citation vectors are empty")
	}
	for _, c := range fixture.Cases {
		if got := ObjectCitationRef(c.UID); got != c.Ref {
			t.Errorf("ObjectCitationRef(%q) = %q, want %q", c.UID, got, c.Ref)
		}
	}
}

func TestCitationGuidance(t *testing.T) {
	if got := CitationGuidance("h", []SourceObject{{Name: "x", UID: "short"}}); got != "" {
		t.Fatalf("no usable reference must produce no guidance, got %q", got)
	}
	got := CitationGuidance("Objects read by this call.", []SourceObject{
		{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances", Name: "checkout", UID: "1a2b3c4d-5e6f-0000-0000-000000000000"},
		{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances", Name: "checkout", UID: "1a2b3c4d-5e6f-0000-0000-000000000000"},
		{Version: "v1", Resource: "configmaps", Namespace: "default", Name: "cfg", UID: "abcdefabcdef-1"},
	})
	for _, want := range []string{
		"Objects read by this call.",
		"- instances.infrastructure.railgrid.ai checkout: #resource=o_1a2b3c4d5e6f",
		"- configmaps default/cfg: #resource=o_abcdefabcdef",
		// A model asked to "take me to" an object must link it, not claim it navigated.
		"never say you opened it",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("guidance missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "checkout: #resource=") != 1 {
		t.Errorf("duplicate object listed twice:\n%s", got)
	}
}
