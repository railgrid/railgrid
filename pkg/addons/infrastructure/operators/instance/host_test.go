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

package instance

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// An add-on kcp is served is hosted below the add-on domain, where kcp
// reaches it through the add-on Gateway; an app stays below the apps
// domain. Without an add-on domain both are below the apps domain.
func TestInstanceHostDomains(t *testing.T) {
	inst := &unstructured.Unstructured{Object: map[string]any{}}
	inst.SetName("tracker")

	for _, tc := range []struct {
		name        string
		cfg         Config
		addon       bool
		wantSuffix  string
		wantFailure bool
	}{
		{name: "app", cfg: Config{BaseDomain: "dev.example.app", AddonBaseDomain: "addons.dev.example.app"}, wantSuffix: ".dev.example.app"},
		{name: "add-on", cfg: Config{BaseDomain: "dev.example.app", AddonBaseDomain: "addons.dev.example.app"}, addon: true, wantSuffix: ".addons.dev.example.app"},
		{name: "add-on without its own domain", cfg: Config{BaseDomain: "dev.example.app"}, addon: true, wantSuffix: ".dev.example.app"},
		{name: "app with only an add-on domain", cfg: Config{AddonBaseDomain: "addons.dev.example.app"}, wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, err := (&Controller{cfg: tc.cfg}).instanceHost("1abc2def3", inst, tc.addon)
			if tc.wantFailure {
				if err == nil {
					t.Fatalf("host %q, want an error", host)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(host, "tracker-") || !strings.HasSuffix(host, tc.wantSuffix) ||
				strings.Count(host, ".") != strings.Count(tc.wantSuffix, ".") {
				t.Errorf("host %q, want tracker-<tenant>%s", host, tc.wantSuffix)
			}
		})
	}
}
