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
	"strings"
	"testing"
)

func instance(name, uid string) Reference {
	return Get(Object{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances", Name: name, UID: uid})
}

func TestAttachWireShape(t *testing.T) {
	meta := Attach(map[string]any{"other": 1, "railgrid": map[string]any{"presentation": "kept"}}, instance("checkout", "u-1"))
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"other":1,"railgrid":{"presentation":"kept","sources":[{"object":{"group":"infrastructure.railgrid.ai","version":"v1alpha1","resource":"instances","name":"checkout","uid":"u-1"},"access":[{"group":"infrastructure.railgrid.ai","version":"v1alpha1","resource":"instances","name":"checkout","verb":"get"}]}]}}`
	if string(raw) != want {
		t.Fatalf("meta =\n%s\nwant\n%s", raw, want)
	}
}

func TestAttachDropsIncompleteAndDuplicates(t *testing.T) {
	meta := Attach(nil, instance("no-uid", ""), instance("a", "u-1"), instance("a-again", "u-1"))
	refs := meta["railgrid"].(map[string]any)["sources"].([]Reference)
	if len(refs) != 1 || refs[0].Object.Name != "a" {
		t.Fatalf("refs = %+v", refs)
	}
	if got := Attach(nil, instance("no-uid", "")); got != nil {
		t.Fatalf("nothing citable must leave meta nil, got %v", got)
	}
}

func TestAttachBoundsCountAndBytes(t *testing.T) {
	var many []Reference
	for i := range 50 {
		many = append(many, instance(fmt.Sprintf("i-%d", i), fmt.Sprintf("u-%d", i)))
	}
	refs := Attach(nil, many...)["railgrid"].(map[string]any)["sources"].([]Reference)
	if len(refs) != MaxSources {
		t.Fatalf("len = %d, want %d", len(refs), MaxSources)
	}

	long := strings.Repeat("n", 250)
	var big []Reference
	for i := range MaxSources {
		ref := instance(long, fmt.Sprintf("u-%d", i))
		ref.Label = strings.Repeat("l", 500)
		big = append(big, ref)
	}
	encoded, _ := json.Marshal(Attach(nil, big...)["railgrid"].(map[string]any)["sources"])
	if len(encoded) > MaxBytes {
		t.Fatalf("encoded %d bytes, limit %d", len(encoded), MaxBytes)
	}
}
