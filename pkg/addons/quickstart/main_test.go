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

package main

import (
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

// The add-on installs: what `run` generates from it before it serves is
// generated here, so a mismatch that only the running add-on would report
// fails `go test` instead. The API group in groupversion_info.go must be the
// one of the CRDs in crds/ (doc.go's +groupName), and every verb must be on a
// cluster-scoped kind of that group, by the plural the CRD declares.
func TestTheAddonInstalls(t *testing.T) {
	a := definition()
	exportName := a.ExportName
	if exportName == "" {
		exportName = a.Group
	}
	var verbs []install.Verb
	for _, verb := range a.Verbs {
		verbs = append(verbs, install.Verb{Resource: verb.Resource, Name: verb.Name})
	}
	if _, err := install.Generate(install.GenerateOptions{
		ExportName: exportName, Group: a.Group, Version: a.Version,
		CRDs: a.CRDs, Verbs: verbs, MCP: len(a.Tools) > 0, Endpoint: a.Name, Claims: a.Claims,
	}); err != nil {
		t.Fatalf("the add-on would not install: %v", err)
	}
}
