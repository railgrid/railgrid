/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A template read by an MCP tool must be citable: the source names the exact
// Template object (group, resource, name, UID) with the `get` it was read by,
// while the UID stays out of the tool's own JSON output.
func TestTemplateSourceNamesTheTemplateRead(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": templatesGVR.GroupVersion().String(),
		"kind":       "Template",
		"metadata":   map[string]any{"name": "application", "uid": "b4facd47-351a-4736-ae36-d19ed124540c"},
		"spec":       map[string]any{"displayName": "Application"},
	}}
	tmpl := templateFromUnstructured(u)
	if tmpl.UID != "b4facd47-351a-4736-ae36-d19ed124540c" {
		t.Fatalf("UID = %q, want the object's UID", tmpl.UID)
	}

	src := templateSource(tmpl)
	if src.Object.Group != templatesGVR.Group || src.Object.Resource != "templates" ||
		src.Object.Name != "application" || src.Object.UID != tmpl.UID {
		t.Fatalf("source object = %+v", src.Object)
	}
	if len(src.Access) != 1 || src.Access[0].Verb != "get" || src.Access[0].Name != "application" ||
		src.Access[0].Resource != "templates" {
		t.Fatalf("source access = %+v", src.Access)
	}

	wire, err := json.Marshal(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), tmpl.UID) {
		t.Fatalf("UID leaked into tool output: %s", wire)
	}
}
