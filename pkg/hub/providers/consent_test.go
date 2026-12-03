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

package providers

import (
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"

	providersv1alpha1 "github.com/railgrid/railgrid/apis/providers/v1alpha1"
)

func loadFirstPartyProviders(t *testing.T) map[string]Provider {
	t.Helper()
	names := []string{"agents", "app-studio", "code", "edges", "infrastructure", "kuery", "quickstart"}
	out := make(map[string]Provider, len(names))
	for _, name := range names {
		path := filepath.Join("..", "..", "..", "providers", name, "manifest.yaml")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var entry providersv1alpha1.CatalogEntry
		if err := yaml.Unmarshal(raw, &entry); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}
		var hubAccess []providersv1alpha1.ProviderHubAccess
		if entry.Spec.Hub != nil {
			hubAccess = entry.Spec.Hub.Access
		}
		out[entry.Name] = Provider{
			Name:        entry.Name,
			DisplayName: entry.Spec.DisplayName,
			Requires:    entry.Spec.Requires,
			Export:      entry.Spec.Export,
			HubAccess:   hubAccess,
		}
	}
	return out
}

func TestGenerateConsent_FirstPartyCompletenessAndShape(t *testing.T) {
	catalog := loadFirstPartyProviders(t)
	resolve := func(name string) (Provider, bool) {
		p, ok := catalog[name]
		return p, ok
	}

	for name, p := range catalog {
		consent := GenerateConsent(p, resolve)
		expectedCount := len(p.HubAccess)
		for _, r := range p.Requires {
			expectedCount += len(r.Resources)
		}
		if expectedCount == 0 {
			if consent != nil {
				t.Fatalf("%s: expected nil consent for empty requirements, got %+v", name, consent)
			}
			continue
		}
		if consent == nil {
			t.Fatalf("%s: expected non-nil consent", name)
		}
		if consent.TechnicalCount != expectedCount {
			t.Fatalf("%s: TechnicalCount=%d, want %d", name, consent.TechnicalCount, expectedCount)
		}

		seen := map[string]int{}
		for _, g := range consent.Groups {
			for _, it := range g.Items {
				if it.Text == "" {
					t.Fatalf("%s: empty item text in group %q", name, g.Where)
				}
				for _, s := range it.Sources {
					key := s.Group + "|" + s.Resource
					if s.Group == "hub.railgrid.ai" && len(s.Verbs) > 0 {
						key += "|" + s.Verbs[0]
					}
					seen[key]++
				}
			}
		}
		for _, s := range consent.FootnoteSources {
			seen[s.Group+"|"+s.Resource]++
		}

		for _, r := range p.Requires {
			for _, res := range r.Resources {
				key := r.Group + "|" + res.Name
				if seen[key] != 1 {
					t.Fatalf("%s: source %s seen %d times, want 1", name, key, seen[key])
				}
			}
		}
		for _, h := range p.HubAccess {
			key := "hub.railgrid.ai|" + string(h.Capability) + "|" + string(h.Scope)
			if seen[key] != 1 {
				t.Fatalf("%s: hub source %s seen %d times, want 1", name, key, seen[key])
			}
		}
	}

	// Verify App Studio groups and sensitive items.
	appConsent := GenerateConsent(catalog["app-studio"], resolve)
	if len(appConsent.Groups) != 4 {
		t.Fatalf("app-studio groups=%d, want 4", len(appConsent.Groups))
	}
	if appConsent.Groups[0].Where != "Infrastructure" ||
		appConsent.Groups[1].Where != "Code" ||
		appConsent.Groups[2].Where != "this workspace" ||
		appConsent.Groups[3].Where != "Railgrid" {
		t.Fatalf("app-studio group order=%v", []string{
			appConsent.Groups[0].Where,
			appConsent.Groups[1].Where,
			appConsent.Groups[2].Where,
			appConsent.Groups[3].Where,
		})
	}
	if appConsent.Footnote == "" {
		t.Fatal("app-studio should have subjectaccessreviews footnote")
	}

	// Verify Kuery (Fleet search) produces two items in Edges (1 non-sensitive, 1 sensitive).
	kueryConsent := GenerateConsent(catalog["kuery"], resolve)
	if len(kueryConsent.Groups) != 1 || kueryConsent.Groups[0].Where != "Edges" {
		t.Fatalf("kuery groups=%+v", kueryConsent.Groups)
	}
	if len(kueryConsent.Groups[0].Items) != 2 {
		t.Fatalf("kuery Edges items=%d, want 2: %+v", len(kueryConsent.Groups[0].Items), kueryConsent.Groups[0].Items)
	}
	if kueryConsent.Groups[0].Items[0].Sensitive || !kueryConsent.Groups[0].Items[1].Sensitive {
		t.Fatalf("kuery sensitivity order wrong: %+v", kueryConsent.Groups[0].Items)
	}
}

func TestGenerateConsent_FloorFallbackAndTables(t *testing.T) {
	serving := Provider{
		Name:        "infra",
		DisplayName: "Infrastructure",
		Export: &providersv1alpha1.ProviderExport{
			Resources: []providersv1alpha1.ProviderExportResource{
				{
					Name: "instances",
					Kind: "Instance",
					Verbs: []providersv1alpha1.ProviderVerb{
						{
							Name: "exec",
							Consent: &providersv1alpha1.ProviderVerbConsent{
								Summary:   "Open a terminal inside instances",
								Label:     "terminal",
								Sensitive: false, // Provider tries to mark exec non-sensitive; floor must win.
							},
						},
						{
							Name: "stage-bundle",
							// Missing Consent -> raw sensitive fallback.
						},
					},
				},
			},
		},
	}

	consumer := Provider{
		Name:        "consumer",
		DisplayName: "Consumer",
		Requires: []providersv1alpha1.ProviderRequirement{
			{
				Provider: "infra",
				Group:    "infrastructure.railgrid.ai",
				Resources: []providersv1alpha1.ProviderRequiredResource{
					{Name: "instances/exec"},
					{Name: "instances/stage-bundle"},
				},
			},
			{
				Group: "authentication.k8s.io",
				Resources: []providersv1alpha1.ProviderRequiredResource{
					{Name: "tokenreviews", Verbs: []providersv1alpha1.ProviderRequiredVerb{"create"}},
				},
			},
			{
				Group: "",
				Resources: []providersv1alpha1.ProviderRequiredResource{
					{Name: "namespaces", Verbs: []providersv1alpha1.ProviderRequiredVerb{"get", "list", "create"}},
					{Name: "secrets", Verbs: []providersv1alpha1.ProviderRequiredVerb{"get", "create"}, Selector: &providersv1alpha1.ProviderLabelSelector{MatchLabels: map[string]string{"app": "other"}}},
				},
			},
		},
		HubAccess: []providersv1alpha1.ProviderHubAccess{
			{Capability: providersv1alpha1.HubCapabilityMembershipsInvite, Scope: providersv1alpha1.HubAccessScopeOrg, AllowInvite: true, Reason: "Invite team"},
		},
	}

	consent := GenerateConsent(consumer, func(name string) (Provider, bool) {
		if name == "infra" {
			return serving, true
		}
		return Provider{}, false
	})

	if consent.TechnicalCount != 6 {
		t.Fatalf("TechnicalCount=%d, want 6", consent.TechnicalCount)
	}

	infraItems := consent.Groups[0].Items
	if len(infraItems) != 2 || !infraItems[0].Sensitive || !infraItems[1].Sensitive {
		t.Fatalf("expected both exec (floor) and missing-consent stage-bundle to be sensitive: %+v", infraItems)
	}
	if infraItems[1].Text != "infrastructure.railgrid.ai/instances/stage-bundle (the call itself)" {
		t.Fatalf("unexpected fallback text: %q", infraItems[1].Text)
	}

	wsItems := consent.Groups[1].Items
	if len(wsItems) != 3 {
		t.Fatalf("workspace items=%d, want 3: %+v", len(wsItems), wsItems)
	}
	if wsItems[0].Text != "Verify credentials presented to it" || wsItems[0].Sensitive {
		t.Fatalf("unexpected tokenreviews item: %+v", wsItems[0])
	}
	if wsItems[1].Text != "Create namespaces in this workspace" || wsItems[1].Sensitive {
		t.Fatalf("unexpected namespaces item: %+v", wsItems[1])
	}
	if wsItems[2].Text != "Read and write secrets labelled app=other" || !wsItems[2].Sensitive {
		t.Fatalf("unexpected foreign secret item: %+v", wsItems[2])
	}

	railgridItems := consent.Groups[2].Items
	if len(railgridItems) != 1 || !railgridItems[0].Sensitive || railgridItems[0].Note != "Invite team" {
		t.Fatalf("unexpected railgrid invite item: %+v", railgridItems)
	}
	if railgridItems[0].Text != "Invite people to this organization as members, including people without an account yet" {
		t.Fatalf("unexpected invite text: %q", railgridItems[0].Text)
	}
}
