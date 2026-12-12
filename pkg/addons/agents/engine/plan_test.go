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

package engine

import "testing"

func TestEffectiveMaxToolTurns(t *testing.T) {
	cases := []struct {
		name    string
		tp      *TurnPlan
		trigger string
		want    int
	}{
		{name: "empty trigger interactive defaults to 100", tp: &TurnPlan{}, trigger: "", want: 100},
		{name: "chat trigger interactive defaults to 100", tp: &TurnPlan{}, trigger: "chat", want: 100},
		{name: "background turn falls back to runtime default", tp: &TurnPlan{Background: true}, trigger: "chat", want: 0},
		{name: "schedule trigger falls back to runtime default", tp: &TurnPlan{}, trigger: "schedule", want: 0},
		{name: "webhook trigger falls back to runtime default", tp: &TurnPlan{}, trigger: "webhook", want: 0},
		{name: "explicit interactive max tool turns respected", tp: &TurnPlan{MaxToolTurns: 150}, trigger: "chat", want: 150},
		{name: "explicit background max tool turns respected", tp: &TurnPlan{MaxToolTurns: 15, Background: true}, trigger: "schedule", want: 15},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := effectiveMaxToolTurns(tc.tp, tc.trigger); got != tc.want {
				t.Fatalf("effectiveMaxToolTurns(%+v, %q) = %d, want %d", tc.tp, tc.trigger, got, tc.want)
			}
		})
	}
}
