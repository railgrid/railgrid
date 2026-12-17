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

package agent

import (
	"reflect"
	"testing"
)

func TestParseLabels(t *testing.T) {
	got, err := ParseLabels([]string{"team=infra", "zone=home, rack=r1", "team=edge"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"team": "edge", "zone": "home", "rack": "r1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got, err := ParseLabels(nil); got != nil || err != nil {
		t.Errorf("no labels: %v, %v", got, err)
	}
	for _, bad := range []string{"novalue", "bad key=x", "k=bad value", "kubernetes.io/os=linux", "node.kubernetes.io/x=y"} {
		if _, err := ParseLabels([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if _, err := ParseLabels([]string{"example.com/team=a"}); err != nil {
		t.Errorf("a prefixed key was refused: %v", err)
	}
}

// The agent owns status.labels: a label it reported before and no longer
// has is removed by name, and the machine's facts win over the operator's.
func TestStatusLabels(t *testing.T) {
	got := statusLabels(
		map[string]any{"old": "x", "team": "a"},
		map[string]string{"team": "b"},
		map[string]string{"kubernetes.io/os": "darwin"},
	)
	want := map[string]any{"old": nil, "team": "b", "kubernetes.io/os": "darwin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := statusLabels(nil, nil, nil); got != nil {
		t.Errorf("nothing to say: %v", got)
	}
}
