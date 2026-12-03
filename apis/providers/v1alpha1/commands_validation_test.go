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

package v1alpha1

import (
	"strings"
	"testing"
)

func TestValidateProviderUICommands(t *testing.T) {
	export := &ProviderExport{
		Name: "agents.providers.railgrid.ai",
		Resources: []ProviderExportResource{
			{Name: "agents", APIVersion: "agents.railgrid.ai/v1alpha1", Kind: "Agent"},
		},
	}

	valid := &ProviderUI{
		URL: "http://provider-agents:8080",
		Commands: []ProviderCommand{
			{
				Name:        "new-agent",
				Title:       "New agent",
				Description: "Create an AI agent",
				Keywords:    []string{"create", "assistant"},
				Hash:        "/create/agent",
			},
			{
				Name:    "chat-with-agent",
				Title:   "Chat with {name}",
				Hash:    "/agents/{name}/chat",
				ForEach: "agents",
			},
		},
	}
	if err := ValidateProviderUICommands(valid, export); err != nil {
		t.Fatalf("expected valid commands to pass, got %v", err)
	}
	if err := ValidateProviderUICommands(nil, export); err != nil {
		t.Fatalf("expected nil ui to pass, got %v", err)
	}

	cases := []struct {
		name string
		ui   *ProviderUI
		want string
	}{
		{
			name: "duplicate name",
			ui: &ProviderUI{Commands: []ProviderCommand{
				{Name: "new-agent", Title: "A", Hash: "/a"},
				{Name: "new-agent", Title: "B", Hash: "/b"},
			}},
			want: "declared twice",
		},
		{
			name: "non-kebab name",
			ui:   &ProviderUI{Commands: []ProviderCommand{{Name: "NewAgent", Title: "A"}}},
			want: "kebab-case",
		},
		{
			name: "placeholder without forEach",
			ui:   &ProviderUI{Commands: []ProviderCommand{{Name: "chat", Title: "Chat {name}", Hash: "/agents/{name}/chat"}}},
			want: "without forEach",
		},
		{
			name: "forEach missing resource",
			ui:   &ProviderUI{Commands: []ProviderCommand{{Name: "chat", Title: "Chat {name}", ForEach: "unknown"}}},
			want: "spec.export.resources",
		},
		{
			name: "hash missing leading slash",
			ui:   &ProviderUI{Commands: []ProviderCommand{{Name: "new-agent", Title: "New agent", Hash: "create/agent"}}},
			want: "must start with '/'",
		},
		{
			name: "hash with query string",
			ui:   &ProviderUI{Commands: []ProviderCommand{{Name: "new-agent", Title: "New agent", Hash: "/create/agent?x=1"}}},
			want: "omit query",
		},
		{
			name: "too many commands",
			ui: &ProviderUI{Commands: []ProviderCommand{
				{Name: "c1", Title: "C1"}, {Name: "c2", Title: "C2"}, {Name: "c3", Title: "C3"},
				{Name: "c4", Title: "C4"}, {Name: "c5", Title: "C5"}, {Name: "c6", Title: "C6"},
				{Name: "c7", Title: "C7"}, {Name: "c8", Title: "C8"}, {Name: "c9", Title: "C9"},
			}},
			want: "max 8",
		},
	}
	for _, tc := range cases {
		err := ValidateProviderUICommands(tc.ui, export)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected error containing %q, got %v", tc.name, tc.want, err)
		}
	}
}
