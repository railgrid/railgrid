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
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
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

func TestInstanceSourceAttachAndFromMeta(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": instancesGVR.GroupVersion().String(),
		"kind":       "Instance",
		"metadata":   map[string]any{"name": "checkout", "uid": "c72e4c92-07da-4161-99e3-6ef92e954889"},
		"spec":       map[string]any{"template": "application"},
	}}
	inst := instanceFromUnstructured(u)
	if inst.UID != "c72e4c92-07da-4161-99e3-6ef92e954889" {
		t.Fatalf("UID = %q, want object UID", inst.UID)
	}
	meta := mcpsources.Attach(nil, instanceSource(*inst))
	srcs, err := mcpsources.FromMeta(meta)
	if err != nil || len(srcs) != 1 {
		t.Fatalf("FromMeta = %+v, err=%v", srcs, err)
	}
	if srcs[0].Object.Group != instancesGVR.Group || srcs[0].Object.Resource != instancesGVR.Resource ||
		srcs[0].Object.Name != "checkout" || srcs[0].Object.UID != inst.UID {
		t.Fatalf("source object = %+v", srcs[0].Object)
	}
}

// get_instance must hand out what the template reports, the app's URL above
// all: its host alone lacks the port.
func TestInstanceCarriesReportedStatus(t *testing.T) {
	inst := instanceFromUnstructured(&unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "shop"},
		"spec":     map[string]any{"template": "simple-webapp"},
		"status": map[string]any{
			"phase": "Ready", "message": "ok",
			"url":        "https://shop.example.com:10443",
			"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
		},
	}})
	if inst.Status["url"] != "https://shop.example.com:10443" {
		t.Fatalf("status = %+v, want the url", inst.Status)
	}
	if len(inst.Status) != 1 || inst.Phase != "Ready" || inst.Message != "ok" || len(inst.Conditions) != 1 {
		t.Fatalf("promoted fields repeated or lost: %+v", inst)
	}
}

// The railgridMode shown is the one an Instance is validated against:
// development only for a template that has it.
func TestTemplateInputsNameRailgridMode(t *testing.T) {
	template := func(development bool) *unstructured.Unstructured {
		spec := map[string]any{"schema": map[string]any{
			"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}},
		}}
		if development {
			spec["development"] = map[string]any{"components": map[string]any{"app": map[string]any{"workspacePath": "."}}}
		}
		return &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "t"}, "spec": spec}}
	}
	for _, development := range []bool{true, false} {
		u := template(development)
		properties := templateFromUnstructured(u).InputsSchema["properties"].(map[string]any)
		mode, _ := properties["railgridMode"].(map[string]any)
		modes, _ := mode["enum"].([]any)
		if slices.Contains(modes, any("development")) != development || !slices.Contains(modes, any("production")) || mode["default"] != "production" {
			t.Errorf("development=%v: railgridMode = %+v", development, mode)
		}
		if _, ok := properties["name"]; !ok {
			t.Errorf("development=%v: the template's own inputs are gone", development)
		}
		if _, leaked, _ := unstructured.NestedMap(u.Object, "spec", "schema", "properties", "railgridMode"); leaked {
			t.Error("the Template read from kcp was modified")
		}
	}
}
