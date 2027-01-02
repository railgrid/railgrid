// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package projects

import (
	"context"
	"reflect"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

func TestServedExcludesSessionsAndAssistant(t *testing.T) {
	served := Served()
	if _, hasSessions := served["sessions"]; hasSessions {
		t.Fatalf("folded projects module must not serve legacy sessions resource: %v", served["sessions"])
	}
	for _, forbidden := range []string{
		"session-list", "create-session", "edit-session", "discard-session",
		"item-list", "events", "turn", "steer", "interrupt", "continue", "respond",
		"turn-status", "annotation-capture", "attachments",
	} {
		if slices.Contains(served["projects"], forbidden) {
			t.Errorf("projects/%s must not be served by folded module; agents owns assistant turns", forbidden)
		}
	}
	for _, required := range []string{"view", "file-list", "files-content", "sync-development", "development-exec", "promote", "publishing"} {
		if !slices.Contains(served["projects"], required) {
			t.Errorf("projects/%s missing from served verbs", required)
		}
	}
	if !slices.Contains(served["studios"], "create-project") {
		t.Errorf("studios/create-project missing from served verbs: %v", served["studios"])
	}
}

func TestCapabilitiesFromClaims(t *testing.T) {
	cases := []struct {
		name      string
		claims    []any
		wantInfra bool
		wantCode  bool
	}{
		{
			name:   "none",
			claims: []any{map[string]any{"group": "ai.railgrid.ai", "resource": "models"}},
		},
		{
			name:      "infra only",
			claims:    []any{map[string]any{"group": "infrastructure.railgrid.ai", "resource": "instances"}},
			wantInfra: true,
		},
		{
			name:     "code only",
			claims:   []any{map[string]any{"group": "code.railgrid.ai", "resource": "repositories"}},
			wantCode: true,
		},
		{
			name: "both",
			claims: []any{
				map[string]any{"group": "infrastructure.railgrid.ai", "resource": "instances"},
				map[string]any{"group": "code.railgrid.ai", "resource": "repositories"},
			},
			wantInfra: true,
			wantCode:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotInfra, gotCode, err := CapabilitiesFromClaims(tc.claims)
			if err != nil {
				t.Fatal(err)
			}
			if gotInfra != tc.wantInfra || gotCode != tc.wantCode {
				t.Fatalf("got (infra=%v, code=%v), want (infra=%v, code=%v)", gotInfra, gotCode, tc.wantInfra, tc.wantCode)
			}
		})
	}
}

func TestProjectUsesOmitsSessions(t *testing.T) {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", UID: "uid-1"},
		Status:     appsv1alpha1.ProjectStatus{Model: "gpt-6-luna"},
	}
	grants, err := ProjectUses(context.Background(), nil, p)
	if err != nil {
		t.Fatal(err)
	}
	foundModel := false
	foundAddons := false
	for _, g := range grants {
		if g.Group == "ai.railgrid.ai" && g.Resource == "models" && slices.Contains(g.Names, "gpt-6-luna") {
			foundModel = true
		}
		if reflect.DeepEqual(g, workloadidentity.FindAddons) {
			foundAddons = true
		}
	}
	if !foundModel || !foundAddons {
		t.Fatalf("unexpected grants: %+v", grants)
	}
}
