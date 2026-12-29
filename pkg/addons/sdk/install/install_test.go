/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// writeKCPDir lays out a KCPDir the way the chart's files/ directory is laid
// out: schemas in a schemas/ subdirectory, the generated export beside it.
func writeKCPDir(t *testing.T, export string, schemas map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if export != "" {
		if err := os.WriteFile(filepath.Join(dir, APIExportFileName), []byte(export), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(schemas) == 0 {
		return dir
	}
	if err := os.MkdirAll(filepath.Join(dir, "schemas"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range schemas {
		if err := os.WriteFile(filepath.Join(dir, "schemas", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func schemaYAML(name string) string {
	return "apiVersion: apis.kcp.io/v1alpha1\nkind: APIResourceSchema\nmetadata:\n  name: " + name + "\n"
}

const testExportYAML = `apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: code.providers.railgrid.ai
spec:
  permissionClaims:
  - resource: secrets
    verbs:
    - get
  resources:
  - group: code.railgrid.ai
    name: connections
    schema: v1.connections.code.railgrid.ai
    storage:
      crd: {}
`

// A KCPDir holds the schemas AND the generated export. The export is not a
// schema, whichever of the two directory layouts it arrives in.
func TestSchemaFilesSkipTheGeneratedExport(t *testing.T) {
	dir := writeKCPDir(t, testExportYAML, map[string]string{
		"connections.code.railgrid.ai.yaml": schemaYAML("v1.connections.code.railgrid.ai"),
	})
	// config/kcp's layout: schemas flat, beside an apiexport-<name>.yaml.
	flat := t.TempDir()
	for name, body := range map[string]string{
		"apiresourceschema-connections.code.railgrid.ai.yaml": schemaYAML("v1.connections.code.railgrid.ai"),
		"apiexport-code.providers.railgrid.ai.yaml":           testExportYAML,
	} {
		if err := os.WriteFile(filepath.Join(flat, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{dir, flat} {
		files, err := schemaFiles(os.DirFS(d))
		if err != nil {
			t.Fatalf("schemaFiles(%s): %v", d, err)
		}
		if len(files) != 1 {
			t.Fatalf("schemaFiles(%s) = %v, want exactly the one schema", d, files)
		}
		if strings.Contains(filepath.Base(files[0]), "apiexport") {
			t.Errorf("the APIExport was read as a schema: %s", files[0])
		}
	}
}

func TestLoadAPIExportRejectsTheWrongObject(t *testing.T) {
	dir := writeKCPDir(t, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: nope\n", nil)
	if _, err := LoadAPIExport(os.DirFS(dir)); err == nil || !strings.Contains(err.Error(), "expected APIExport") {
		t.Fatalf("err = %v, want a kind error", err)
	}
	if _, err := LoadAPIExport(os.DirFS(t.TempDir())); err == nil {
		t.Fatal("a missing file must be an error, not an empty export")
	}
}

// The export is applied exactly as generated — name, claims and resources —
// and the schemas it references have to be in the workspace first.
func TestApplyAPIExportAppliesTheFileVerbatim(t *testing.T) {
	ctx := context.Background()
	cl := exportClient(t, seedSchema("v1.connections.code.railgrid.ai"))

	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
	if err != nil {
		t.Fatalf("LoadAPIExport: %v", err)
	}
	if err := ApplyAPIExport(ctx, cl, export, nil); err != nil {
		t.Fatalf("ApplyAPIExport: %v", err)
	}
	got, err := cl.Resource(apiExportGVR).Get(ctx, "code.providers.railgrid.ai", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get export: %v", err)
	}
	claims, _, _ := unstructured.NestedSlice(got.Object, "spec", "permissionClaims")
	if len(claims) != 1 || claims[0].(map[string]any)["resource"] != "secrets" {
		t.Errorf("claims = %v", claims)
	}
	resources, _, _ := unstructured.NestedSlice(got.Object, "spec", "resources")
	if len(resources) != 1 || resources[0].(map[string]any)["name"] != "connections" {
		t.Errorf("resources = %v", resources)
	}
}

func TestApplyAPIExportRefusesAnUnappliedSchema(t *testing.T) {
	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
	if err != nil {
		t.Fatalf("LoadAPIExport: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = ApplyAPIExport(ctx, exportClient(t), export, nil)
	if err == nil || !strings.Contains(err.Error(), "v1.connections.code.railgrid.ai") {
		t.Fatalf("err = %v, want a missing-schema error", err)
	}
}

func TestApplyAPIExportReconcilesReadOnlyVerbsAnnotationOnlyChanges(t *testing.T) {
	ctx := context.Background()
	cl := exportClient(t, seedSchema("v1.connections.code.railgrid.ai"))
	base, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
	if err != nil {
		t.Fatalf("LoadAPIExport: %v", err)
	}
	// Seed existing export with unrelated annotation and no read-only-verbs annotation.
	seeded := base.DeepCopy()
	seeded.SetAnnotations(map[string]string{"example.com/keep": "true"})
	if _, err := cl.Resource(apiExportGVR).Create(ctx, seeded, metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed export: %v", err)
	}

	// 1. Adding ReadOnlyVerbsAnnotation without changing spec must update while keeping unrelated annotations.
	withAdd := base.DeepCopy()
	withAdd.SetAnnotations(map[string]string{ReadOnlyVerbsAnnotation: "connections/query"})
	if err := ApplyAPIExport(ctx, cl, withAdd, nil); err != nil {
		t.Fatalf("ApplyAPIExport add annotation: %v", err)
	}
	got, err := cl.Resource(apiExportGVR).Get(ctx, "code.providers.railgrid.ai", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get export: %v", err)
	}
	if got.GetAnnotations()[ReadOnlyVerbsAnnotation] != "connections/query" || got.GetAnnotations()["example.com/keep"] != "true" {
		t.Fatalf("unexpected annotations after add: %v", got.GetAnnotations())
	}

	// 2. Updating ReadOnlyVerbsAnnotation without changing spec must update.
	withUpdate := base.DeepCopy()
	withUpdate.SetAnnotations(map[string]string{ReadOnlyVerbsAnnotation: "connections/query,connections/describe"})
	if err := ApplyAPIExport(ctx, cl, withUpdate, nil); err != nil {
		t.Fatalf("ApplyAPIExport update annotation: %v", err)
	}
	got, _ = cl.Resource(apiExportGVR).Get(ctx, "code.providers.railgrid.ai", metav1.GetOptions{})
	if got.GetAnnotations()[ReadOnlyVerbsAnnotation] != "connections/query,connections/describe" {
		t.Fatalf("unexpected annotations after update: %v", got.GetAnnotations())
	}

	// 3. Revoking ReadOnlyVerbsAnnotation without changing spec must delete it while preserving unrelated annotations.
	withRemove := base.DeepCopy()
	withRemove.SetAnnotations(nil)
	if err := ApplyAPIExport(ctx, cl, withRemove, nil); err != nil {
		t.Fatalf("ApplyAPIExport remove annotation: %v", err)
	}
	got, _ = cl.Resource(apiExportGVR).Get(ctx, "code.providers.railgrid.ai", metav1.GetOptions{})
	if _, exists := got.GetAnnotations()[ReadOnlyVerbsAnnotation]; exists || got.GetAnnotations()["example.com/keep"] != "true" {
		t.Fatalf("unexpected annotations after remove: %v", got.GetAnnotations())
	}
}

func seedSchema(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha1",
		"kind":       "APIResourceSchema",
		"metadata":   map[string]any{"name": name},
	}}
}

func exportClient(t *testing.T, seed ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	objs := make([]runtime.Object, 0, len(seed))
	for _, o := range seed {
		objs = append(objs, o)
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			apiExportGVR:         "APIExportList",
			apiResourceSchemaGVR: "APIResourceSchemaList",
			apiBindingGVR:        "APIBindingList",
		}, objs...)
}

// The add-on's workspace binds its own export, with the claims accepted the
// way a workspace that binds the add-on accepts them, and follows the export
// when its claims change.
func TestEnsureSelfBinding(t *testing.T) {
	ctx := context.Background()
	cl := exportClient(t)
	export := func(claims string) *unstructured.Unstructured {
		t.Helper()
		e, err := LoadAPIExport(os.DirFS(writeKCPDir(t, strings.Replace(testExportYAML, "  permissionClaims:\n  - resource: secrets\n    verbs:\n    - get\n", claims, 1), nil)))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	labelled := "  permissionClaims:\n  - resource: secrets\n    verbs:\n    - get\n    defaultSelector:\n      matchLabels:\n        railgrid.ai/owner: code\n"
	if err := EnsureSelfBinding(ctx, cl, export(labelled), nil); err != nil {
		t.Fatal(err)
	}
	binding, err := cl.Resource(apiBindingGVR).Get(ctx, "code.providers.railgrid.ai", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if name, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name"); name != "code.providers.railgrid.ai" {
		t.Errorf("the binding is of export %q", name)
	}
	if path, found, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "path"); found {
		t.Errorf("the binding names a path %q; it is of its own workspace", path)
	}
	claims, _, _ := unstructured.NestedSlice(binding.Object, "spec", "permissionClaims")
	if len(claims) != 1 {
		t.Fatalf("claims = %v", claims)
	}
	claim := claims[0].(map[string]any)
	label, _, _ := unstructured.NestedString(claim, "selector", "matchLabels", "railgrid.ai/owner")
	if claim["resource"] != "secrets" || claim["state"] != "Accepted" || label != "code" {
		t.Errorf("claim = %v, want secrets accepted within the export's selector", claim)
	}

	widened := labelled + "  - group: authentication.k8s.io\n    resource: tokenreviews\n    verbs:\n    - create\n"
	if err := EnsureSelfBinding(ctx, cl, export(widened), nil); err != nil {
		t.Fatal(err)
	}
	binding, _ = cl.Resource(apiBindingGVR).Get(ctx, "code.providers.railgrid.ai", metav1.GetOptions{})
	claims, _, _ = unstructured.NestedSlice(binding.Object, "spec", "permissionClaims")
	if len(claims) != 2 || claims[1].(map[string]any)["resource"] != "tokenreviews" {
		t.Fatalf("after the export grew a claim the binding has %v", claims)
	}
	if all, _, _ := unstructured.NestedBool(claims[1].(map[string]any), "selector", "matchAll"); !all {
		t.Errorf("a claim with no default selector is accepted as %v, want matchAll", claims[1])
	}
}

func TestMergeAPIExportResources(t *testing.T) {
	res := func(group, name string) map[string]any {
		return map[string]any{"group": group, "name": name}
	}
	existing := []any{
		res("code.railgrid.ai", "connections"),         // owned → replaced
		res("code.railgrid.ai", "coderepos"),           // stale in owned group → pruned
		res("infrastructure.railgrid.ai", "templates"), // foreign → preserved
		"unparseable", // kept verbatim
	}
	owned := []any{
		res("code.railgrid.ai", "connections"),
		res("code.railgrid.ai", "repositories"),
	}
	out := mergeAPIExportResources(existing, owned)

	// owned entries come first, in order
	if len(out) != 4 {
		t.Fatalf("expected 4 entries, got %d: %v", len(out), out)
	}
	if m, ok := out[0].(map[string]any); !ok || m["name"] != "connections" {
		t.Errorf("out[0] = %v, want owned connections first", out[0])
	}
	if m, ok := out[1].(map[string]any); !ok || m["name"] != "repositories" {
		t.Errorf("out[1] = %v, want owned repositories second", out[1])
	}
	// foreign templates preserved (not dropped by the connections overlap);
	// stale coderepos in the owned group pruned
	foundTemplates, foundUnparseable, foundStale := false, false, false
	for _, r := range out {
		if m, ok := r.(map[string]any); ok {
			switch m["name"] {
			case "templates":
				foundTemplates = true
			case "coderepos":
				foundStale = true
			}
		}
		if s, ok := r.(string); ok && s == "unparseable" {
			foundUnparseable = true
		}
	}
	if !foundTemplates {
		t.Error("foreign 'templates' resource was dropped")
	}
	if !foundUnparseable {
		t.Error("unparseable entry was dropped")
	}
	if foundStale {
		t.Error("stale 'coderepos' entry in an owned group was not pruned")
	}
}

// TestValidateClaimScopes covers the one thing an unscoped core-group Secrets
// claim does NOT do: fail. kcp accepts it and grants the provider every Secret
// in every workspace that binds the export, so init is the last place that can
// refuse it (docs/cross-provider-simplification.md X-4).
func TestValidateClaimScopes(t *testing.T) {
	export := func(claims ...any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apis.kcp.io/v1alpha2",
			"kind":       "APIExport",
			"metadata":   map[string]any{"name": "x.providers.railgrid.ai"},
			"spec":       map[string]any{"permissionClaims": claims},
		}}
	}
	scoped := map[string]any{
		"resource": "secrets",
		"verbs":    []any{"get"},
		"defaultSelector": map[string]any{
			"matchLabels": map[string]any{"railgrid.ai/owner": "x"},
		},
	}

	if err := ValidateClaimScopes(export(scoped)); err != nil {
		t.Errorf("a scoped secrets claim was refused: %v", err)
	}

	err := ValidateClaimScopes(export(map[string]any{"resource": "secrets", "verbs": []any{"get"}}))
	if err == nil || !strings.Contains(err.Error(), "secrets") {
		t.Errorf("err = %v, want a refusal naming the resource", err)
	}

	// An empty selector is not a selector: it would be written into kcp as a
	// label selector matching nothing, which is a different bug, not a scope.
	if err := ValidateClaimScopes(export(map[string]any{
		"resource":        "secrets",
		"verbs":           []any{"get"},
		"defaultSelector": map[string]any{"matchLabels": map[string]any{}},
	})); err == nil {
		t.Error("an empty matchLabels was accepted as a scope")
	}

	// A label in a list of owners narrows it; any other expression does not.
	expressions := func(exprs ...any) map[string]any {
		return map[string]any{"resource": "secrets", "verbs": []any{"get"}, "defaultSelector": map[string]any{"matchExpressions": exprs}}
	}
	if err := ValidateClaimScopes(export(expressions(map[string]any{"key": "railgrid.ai/owner", "operator": "In", "values": []any{"apps", "ai"}}))); err != nil {
		t.Errorf("a secrets claim In a list of owners was refused: %v", err)
	}
	for _, expr := range []any{
		map[string]any{"key": "railgrid.ai/owner", "operator": "NotIn", "values": []any{"apps"}},
		map[string]any{"key": "railgrid.ai/owner", "operator": "Exists"},
		map[string]any{"key": "railgrid.ai/owner", "operator": "In", "values": []any{}},
	} {
		if err := ValidateClaimScopes(export(expressions(expr))); err == nil {
			t.Errorf("the expression %v was accepted as a scope", expr)
		}
	}
	if err := ValidateClaimScopes(export(expressions(
		map[string]any{"key": "railgrid.ai/owner", "operator": "In", "values": []any{"apps"}},
		map[string]any{"key": "railgrid.ai/owner", "operator": "Exists"},
	))); err == nil {
		t.Error("an Exists beside an In was accepted as a scope")
	}

	// Only the core group's credential-bearing resources are covered: a
	// first-party claim is already pinned by identityHash to one export's
	// types, and configmaps are not in the list.
	for _, claim := range []any{
		map[string]any{"group": "edges.railgrid.ai", "resource": "kubernetesclusters", "verbs": []any{"get"}},
		map[string]any{"resource": "namespaces", "verbs": []any{"get"}},
		map[string]any{"resource": "configmaps", "verbs": []any{"get"}},
	} {
		if err := ValidateClaimScopes(export(claim)); err != nil {
			t.Errorf("claim %+v was refused: %v", claim, err)
		}
	}

	// A claimless export (quickstart) is fine.
	if err := ValidateClaimScopes(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2", "kind": "APIExport",
		"metadata": map[string]any{"name": "bare"}, "spec": map[string]any{},
	}}); err != nil {
		t.Errorf("ValidateClaimScopes on a claimless export: %v", err)
	}
}

// A claim on the API of a required add-on gets the identity of its export,
// read off the hub's binding of that export in the add-on's own workspace,
// and the Addon says what it requires, which is what has the hub bind it.
// Claims on any other group are left as written.
func TestBindRequirementsWritesTheIdentity(t *testing.T) {
	ctx := context.Background()
	bound := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIBinding",
		"metadata":   map[string]any{"name": "edges", "labels": map[string]any{extensionsv1alpha1.RequiredAddonLabel: "edges"}},
		"status": map[string]any{"boundResources": []any{
			map[string]any{"group": "edges.railgrid.ai", "resource": "linuxservers", "schema": map[string]any{"identityHash": "abc"}},
		}},
	}}
	cl := workspaceClient(t, bound, object(addonGVR, "Addon", "code"))
	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, strings.Replace(testExportYAML,
		"  permissionClaims:\n",
		"  permissionClaims:\n  - group: edges.railgrid.ai\n    resource: linuxservers\n    verbs: [get]\n  - group: edges.railgrid.ai\n    resource: linuxservers/proxy\n    verbs: [create]\n", 1), nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := BindRequirements(ctx, cl, export, []extensionsv1alpha1.AddonRequirement{{Name: "edges"}}); err != nil {
		t.Fatal(err)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	want := []string{"abc", "abc", ""}
	if len(claims) != len(want) {
		t.Fatalf("claims = %v", claims)
	}
	for i, claim := range claims {
		if got, _ := claim.(map[string]any)["identityHash"].(string); got != want[i] {
			t.Errorf("claim %v has identity %q, want %q", claim, got, want[i])
		}
	}
	requires, _, _ := unstructured.NestedSlice(get(t, cl, addonGVR, "code").Object, "spec", "requires")
	if len(requires) != 1 || requires[0].(map[string]any)["name"] != "edges" {
		t.Fatalf("the Addon requires %v, want edges", requires)
	}
}

// A required add-on is bound by the hub: init waits for the binding, never
// makes one, and does not take an APIBinding of the name the hub did not
// make for the requirement.
func TestBindRequirementsWaitsForTheHub(t *testing.T) {
	ctx := context.Background()
	timeout := RequirementTimeout
	RequirementTimeout = time.Second
	t.Cleanup(func() { RequirementTimeout = timeout })
	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	requires := []extensionsv1alpha1.AddonRequirement{{Name: "edges"}}

	cl := workspaceClient(t, object(addonGVR, "Addon", "code"))
	err = BindRequirements(ctx, cl, export, requires)
	if err == nil || !strings.Contains(err.Error(), "the hub has not bound it here yet") {
		t.Fatalf("with no binding: got %v, want the wait for the hub to end", err)
	}
	if list, _ := cl.Resource(apiBindingGVR).List(ctx, metav1.ListOptions{}); len(list.Items) != 0 {
		t.Fatalf("init made bindings: %v", list.Items)
	}

	cl = workspaceClient(t, object(addonGVR, "Addon", "code"), object(apiBindingGVR, "APIBinding", "edges"))
	if err := BindRequirements(ctx, cl, export, requires); err == nil || !strings.Contains(err.Error(), "not the binding of a required add-on") {
		t.Fatalf("with an APIBinding of the name the hub did not make: got %v", err)
	}

	// Without an Addon there is nothing the hub would bind for.
	if err := BindRequirements(ctx, workspaceClient(t), export, requires); err == nil || !strings.Contains(err.Error(), "has no Addon") {
		t.Fatalf("with no Addon: got %v", err)
	}
}

// A claim on a group that neither a required add-on nor the hub serves is
// refused with what to add.
func TestBindRequirementsRefusesAClaimNobodyServes(t *testing.T) {
	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, strings.Replace(testExportYAML,
		"  permissionClaims:\n",
		"  permissionClaims:\n  - group: edges.railgrid.ai\n    resource: kubernetesclusters\n    verbs: [get]\n", 1), nil)))
	if err != nil {
		t.Fatal(err)
	}
	err = BindRequirements(context.Background(), exportClient(t), export, nil)
	if err == nil || !strings.Contains(err.Error(), "which no add-on it requires serves: require the add-on that serves edges.railgrid.ai") {
		t.Fatalf("got %v, want a refusal naming what to require", err)
	}
}

// A claim on a kind of the hub's own exports gets the identity of the
// binding the add-on's WorkspaceType made of that export in its workspace,
// with no required add-on at all; a binding of anything else is not read.
func TestBindRequirementsWritesTheHubsIdentity(t *testing.T) {
	ctx := context.Background()
	binding := func(name, path, group, resource, identity string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apis.kcp.io/v1alpha2",
			"kind":       "APIBinding",
			"metadata":   map[string]any{"name": name},
			"spec":       map[string]any{"reference": map[string]any{"export": map[string]any{"name": name, "path": path}}},
			"status": map[string]any{"boundResources": []any{
				map[string]any{"group": group, "resource": resource, "schema": map[string]any{"identityHash": identity}},
			}},
		}}
	}
	cl := exportClient(t,
		binding("hub.railgrid.ai", hubExportsPath, "extensions.railgrid.ai", "addonrequests", "hub-id"),
		binding("elsewhere", "root:somewhere", "other.railgrid.ai", "things", "other-id"),
	)
	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, strings.Replace(testExportYAML,
		"  permissionClaims:\n",
		"  permissionClaims:\n  - group: extensions.railgrid.ai\n    resource: addonrequests\n    verbs: [get]\n  - group: other.railgrid.ai\n    resource: things\n    verbs: [get]\n    identityHash: written\n", 1), nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := BindRequirements(ctx, cl, export, nil); err != nil {
		t.Fatal(err)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	got := map[string]string{}
	for _, raw := range claims {
		claim := raw.(map[string]any)
		identity, _ := claim["identityHash"].(string)
		group, _ := claim["group"].(string)
		resource, _ := claim["resource"].(string)
		got[group+"/"+resource] = identity
	}
	if got["extensions.railgrid.ai/addonrequests"] != "hub-id" || got["other.railgrid.ai/things"] != "written" {
		t.Errorf("identities %v, want the hub's on addonrequests and the written one on things", got)
	}
}

func TestBindRequirementsOptional(t *testing.T) {
	ctx := context.Background()
	origOptional := OptionalRequirementTimeout
	OptionalRequirementTimeout = 150 * time.Millisecond
	t.Cleanup(func() { OptionalRequirementTimeout = origOptional })
	origReq := RequirementTimeout
	RequirementTimeout = 2 * time.Second
	t.Cleanup(func() { RequirementTimeout = origReq })

	boundEdges := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIBinding",
		"metadata":   map[string]any{"name": "edges", "labels": map[string]any{extensionsv1alpha1.RequiredAddonLabel: "edges"}},
		"status": map[string]any{"boundResources": []any{
			map[string]any{"group": "edges.railgrid.ai", "resource": "linuxservers", "schema": map[string]any{"identityHash": "edges-hash"}},
		}},
	}}
	// Optional requirement "code" is absent: init resolves "edges" and drops unresolved claims for absent "code".
	cl := workspaceClient(t, boundEdges, object(addonGVR, "Addon", "code"))
	exportYAML := strings.Replace(testExportYAML,
		"  permissionClaims:\n",
		"  permissionClaims:\n  - group: edges.railgrid.ai\n    resource: linuxservers\n    verbs: [get]\n  - group: code.railgrid.ai\n    resource: repositories\n    verbs: [get]\n", 1)
	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	reqs := []extensionsv1alpha1.AddonRequirement{
		{Name: "edges"},
		{Name: "code", Optional: true},
	}
	if err := BindRequirements(ctx, cl, export, reqs); err != nil {
		t.Fatalf("BindRequirements with absent optional requirement: %v", err)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if len(claims) != 2 {
		t.Fatalf("expected 2 claims (edges + secrets), got %v", claims)
	}
	if claims[0].(map[string]any)["identityHash"] != "edges-hash" {
		t.Fatalf("edges claim missing identityHash: %v", claims[0])
	}

	// An absent optional requirement must not suppress errors for unrelated unresolved claims.
	unrelatedYAML := strings.Replace(exportYAML,
		"  permissionClaims:\n",
		"  permissionClaims:\n  - group: infrastructure.railgrid.ai\n    resource: templates\n    verbs: [get]\n", 1)
	exportUnrelated, err := LoadAPIExport(os.DirFS(writeKCPDir(t, unrelatedYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := BindRequirements(ctx, cl, exportUnrelated, reqs); err == nil || !strings.Contains(err.Error(), "infrastructure.railgrid.ai") {
		t.Fatalf("expected error naming unrelated group infrastructure.railgrid.ai, got %v", err)
	}

	// A non-hub APIBinding in place of an optional requirement must fail instead of being treated as absent.
	clForeign := workspaceClient(t, boundEdges, object(apiBindingGVR, "APIBinding", "code"), object(addonGVR, "Addon", "code"))
	exportForeign, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := BindRequirements(ctx, clForeign, exportForeign, reqs); err == nil || !strings.Contains(err.Error(), "not the binding of a required add-on") {
		t.Fatalf("expected non-hub binding error for optional requirement, got %v", err)
	}

	// When the hub has already created an optional binding (initially unbound),
	// init keeps waiting up to RequirementTimeout past OptionalRequirementTimeout.
	unboundCode := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIBinding",
		"metadata":   map[string]any{"name": "code", "labels": map[string]any{extensionsv1alpha1.RequiredAddonLabel: "code"}},
	}}
	boundCode := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIBinding",
		"metadata":   map[string]any{"name": "code", "labels": map[string]any{extensionsv1alpha1.RequiredAddonLabel: "code"}},
		"status": map[string]any{"boundResources": []any{
			map[string]any{"group": "code.railgrid.ai", "resource": "repositories", "schema": map[string]any{"identityHash": "code-hash"}},
		}},
	}}
	clDelayed := workspaceClient(t, boundEdges, unboundCode, object(addonGVR, "Addon", "code"))
	codeGets := 0
	clDelayed.PrependReactor("get", "apibindings", func(action k8stesting.Action) (bool, runtime.Object, error) {
		getAction, ok := action.(k8stesting.GetAction)
		if !ok || getAction.GetName() != "code" {
			return false, nil, nil
		}
		codeGets++
		if codeGets == 1 {
			return true, unboundCode.DeepCopy(), nil
		}
		return true, boundCode.DeepCopy(), nil
	})
	exportDelayed, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := BindRequirements(ctx, clDelayed, exportDelayed, reqs); err != nil {
		t.Fatalf("BindRequirements with slow optional binding: %v", err)
	}
	claimsDelayed, _, _ := unstructured.NestedSlice(exportDelayed.Object, "spec", "permissionClaims")
	if len(claimsDelayed) != 3 || claimsDelayed[1].(map[string]any)["identityHash"] != "code-hash" {
		t.Fatalf("expected delayed code claim to resolve and stay, got %v", claimsDelayed)
	}

	// When optional "code" IS bound from the start, its claim keeps identityHash and stays.
	clWithCode := workspaceClient(t, boundEdges, boundCode, object(addonGVR, "Addon", "code"))
	export2, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := BindRequirements(ctx, clWithCode, export2, reqs); err != nil {
		t.Fatalf("BindRequirements with present optional requirement: %v", err)
	}
	claims2, _, _ := unstructured.NestedSlice(export2.Object, "spec", "permissionClaims")
	if len(claims2) != 3 {
		t.Fatalf("expected 3 claims (edges + code + secrets), got %v", claims2)
	}
	if claims2[1].(map[string]any)["identityHash"] != "code-hash" {
		t.Fatalf("code claim missing identityHash: %v", claims2[1])
	}
}

func TestBindRequirementsWaitsForClaimedResources(t *testing.T) {
	ctx := context.Background()
	origReq := RequirementTimeout
	RequirementTimeout = 5 * time.Second
	t.Cleanup(func() { RequirementTimeout = origReq })
	origClaim := ClaimBindTimeout
	ClaimBindTimeout = 100 * time.Millisecond
	t.Cleanup(func() { ClaimBindTimeout = origClaim })

	exportYAML := strings.Replace(testExportYAML,
		"  permissionClaims:\n",
		"  permissionClaims:\n  - group: ai.railgrid.ai\n    resource: models\n    verbs: [get]\n  - group: ai.railgrid.ai\n    resource: sharedskills\n    verbs: [get]\n", 1)
	aiBinding := func(phase string, conditions []any, resources []any) *unstructured.Unstructured {
		status := map[string]any{"boundResources": resources}
		if phase != "" {
			status["phase"] = phase
		}
		if conditions != nil {
			status["conditions"] = conditions
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apis.kcp.io/v1alpha2",
			"kind":       "APIBinding",
			"metadata":   map[string]any{"name": "ai", "labels": map[string]any{extensionsv1alpha1.RequiredAddonLabel: "ai"}},
			"status":     status,
		}}
	}
	modelsOnly := []any{
		map[string]any{"group": "ai.railgrid.ai", "resource": "models", "schema": map[string]any{"identityHash": "ai-hash"}},
	}
	modelsAndShared := []any{
		map[string]any{"group": "ai.railgrid.ai", "resource": "models", "schema": map[string]any{"identityHash": "ai-hash"}},
		map[string]any{"group": "ai.railgrid.ai", "resource": "sharedskills", "schema": map[string]any{"identityHash": "shared-hash"}},
	}
	reqs := []extensionsv1alpha1.AddonRequirement{{Name: "ai"}}

	t.Run("waits for delayed claimed resource", func(t *testing.T) {
		cl := workspaceClient(t, aiBinding("Bound", nil, modelsOnly), object(addonGVR, "Addon", "code"))
		gets := 0
		cl.PrependReactor("get", "apibindings", func(action k8stesting.Action) (bool, runtime.Object, error) {
			getAction, ok := action.(k8stesting.GetAction)
			if !ok || getAction.GetName() != "ai" {
				return false, nil, nil
			}
			gets++
			if gets == 1 {
				return true, aiBinding("Bound", nil, modelsOnly), nil
			}
			return true, aiBinding("Bound", nil, modelsAndShared), nil
		})
		export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if err := BindRequirements(ctx, cl, export, reqs); err != nil {
			t.Fatalf("BindRequirements: %v", err)
		}
		if gets < 2 {
			t.Fatalf("expected polling for delayed claimed resource, got %d get(s)", gets)
		}
		claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
		if len(claims) != 3 ||
			claims[0].(map[string]any)["identityHash"] != "ai-hash" ||
			claims[1].(map[string]any)["identityHash"] != "shared-hash" {
			t.Fatalf("unexpected resolved claims: %v", claims)
		}
	})

	t.Run("waits while binding is still settling", func(t *testing.T) {
		unsettled := aiBinding("Binding", []any{
			map[string]any{"type": "BindingUpToDate", "status": "False"},
		}, modelsOnly)
		settled := aiBinding("Bound", []any{
			map[string]any{"type": "InitialBindingCompleted", "status": "True"},
			map[string]any{"type": "BindingUpToDate", "status": "True"},
		}, modelsAndShared)
		cl := workspaceClient(t, unsettled, object(addonGVR, "Addon", "code"))
		gets := 0
		cl.PrependReactor("get", "apibindings", func(action k8stesting.Action) (bool, runtime.Object, error) {
			getAction, ok := action.(k8stesting.GetAction)
			if !ok || getAction.GetName() != "ai" {
				return false, nil, nil
			}
			gets++
			if gets == 1 {
				return true, unsettled.DeepCopy(), nil
			}
			return true, settled.DeepCopy(), nil
		})
		export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if err := BindRequirements(ctx, cl, export, reqs); err != nil {
			t.Fatalf("BindRequirements: %v", err)
		}
		if gets < 2 {
			t.Fatalf("expected polling until binding settled, got %d get(s)", gets)
		}
	})

	t.Run("does not block on permanent NamingConflicts once Bound", func(t *testing.T) {
		conflicted := aiBinding("Bound", []any{
			map[string]any{"type": "InitialBindingCompleted", "status": "True"},
			map[string]any{"type": "BindingUpToDate", "status": "False", "reason": "NamingConflicts", "message": "conflict on an unrelated resource"},
		}, modelsAndShared)
		cl := workspaceClient(t, conflicted, object(addonGVR, "Addon", "code"))
		gets := 0
		cl.PrependReactor("get", "apibindings", func(action k8stesting.Action) (bool, runtime.Object, error) {
			getAction, ok := action.(k8stesting.GetAction)
			if !ok || getAction.GetName() != "ai" {
				return false, nil, nil
			}
			gets++
			return true, conflicted.DeepCopy(), nil
		})
		export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if err := BindRequirements(ctx, cl, export, reqs); err != nil {
			t.Fatalf("BindRequirements: %v", err)
		}
		if gets != 1 {
			t.Fatalf("expected immediate success on first poll, got %d get(s)", gets)
		}
	})

	t.Run("preserves context cancellation during partial binding wait", func(t *testing.T) {
		origClaim := ClaimBindTimeout
		ClaimBindTimeout = 2 * time.Second
		t.Cleanup(func() { ClaimBindTimeout = origClaim })

		cancelCtx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		cl := workspaceClient(t, aiBinding("Bound", nil, modelsOnly), object(addonGVR, "Addon", "code"))
		gets := 0
		cl.PrependReactor("get", "apibindings", func(action k8stesting.Action) (bool, runtime.Object, error) {
			getAction, ok := action.(k8stesting.GetAction)
			if !ok || getAction.GetName() != "ai" {
				return false, nil, nil
			}
			gets++
			if gets == 1 {
				cancel()
			}
			return true, aiBinding("Bound", nil, modelsOnly), nil
		})
		export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
		if err != nil {
			t.Fatal(err)
		}
		err = BindRequirements(cancelCtx, cl, export, reqs)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want error wrapping context.Canceled", err)
		}
		if strings.Contains(err.Error(), "does not serve") {
			t.Fatalf("expected context cancellation error, not misleading unserved claim error: %v", err)
		}
	})

	t.Run("reports unserved claimed resource after ClaimBindTimeout", func(t *testing.T) {
		missingYAML := strings.Replace(testExportYAML,
			"  permissionClaims:\n",
			"  permissionClaims:\n  - group: ai.railgrid.ai\n    resource: nonexistent\n    verbs: [get]\n", 1)
		cl := workspaceClient(t, aiBinding("Bound", nil, modelsOnly), object(addonGVR, "Addon", "code"))
		export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, missingYAML, nil)))
		if err != nil {
			t.Fatal(err)
		}
		err = BindRequirements(ctx, cl, export, reqs)
		want := "claims nonexistent of ai.railgrid.ai, which the required add-on ai does not serve"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want error containing %q", err, want)
		}
	})
}

func TestBindRequirementsResolvesOptionalInParallel(t *testing.T) {
	ctx := context.Background()
	origOptional := OptionalRequirementTimeout
	OptionalRequirementTimeout = 300 * time.Millisecond
	t.Cleanup(func() { OptionalRequirementTimeout = origOptional })
	origReq := RequirementTimeout
	RequirementTimeout = 5 * time.Second
	t.Cleanup(func() { RequirementTimeout = origReq })

	boundEdges := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIBinding",
		"metadata":   map[string]any{"name": "edges", "labels": map[string]any{extensionsv1alpha1.RequiredAddonLabel: "edges"}},
		"status": map[string]any{"boundResources": []any{
			map[string]any{"group": "edges.railgrid.ai", "resource": "linuxservers", "schema": map[string]any{"identityHash": "edges-hash"}},
		}},
	}}
	cl := workspaceClient(t, boundEdges, object(addonGVR, "Addon", "code"))

	var mu sync.Mutex
	firstSeen := map[string]time.Time{}
	cl.PrependReactor("get", "apibindings", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if getAction, ok := action.(k8stesting.GetAction); ok {
			mu.Lock()
			if _, exists := firstSeen[getAction.GetName()]; !exists {
				firstSeen[getAction.GetName()] = time.Now()
			}
			mu.Unlock()
		}
		return false, nil, nil
	})

	exportYAML := strings.Replace(testExportYAML,
		"  permissionClaims:\n",
		"  permissionClaims:\n"+
			"  - group: edges.railgrid.ai\n    resource: linuxservers\n    verbs: [get]\n"+
			"  - group: worksuite.railgrid.ai\n    resource: documentlibraries\n    verbs: [get]\n"+
			"  - group: factory.railgrid.ai\n    resource: workitems\n    verbs: [get]\n"+
			"  - group: kuery.railgrid.ai\n    resource: queries\n    verbs: [get]\n", 1)
	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, exportYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	reqs := []extensionsv1alpha1.AddonRequirement{
		{Name: "worksuite", Optional: true},
		{Name: "edges", Optional: false},
		{Name: "factory", Optional: true},
		{Name: "kuery", Optional: true},
	}

	start := time.Now()
	if err := BindRequirements(ctx, cl, export, reqs); err != nil {
		t.Fatalf("BindRequirements: %v", err)
	}
	elapsed := time.Since(start)

	// 3 absent optional requirements must overlap and finish in ~1x OptionalRequirementTimeout (well under 2x).
	if elapsed < OptionalRequirementTimeout {
		t.Fatalf("elapsed = %v, expected at least OptionalRequirementTimeout (%v)", elapsed, OptionalRequirementTimeout)
	}
	if maxElapsed := 2 * OptionalRequirementTimeout; elapsed >= maxElapsed {
		t.Fatalf("elapsed = %v, want < %v (3 absent optional requirements appear to have resolved sequentially)", elapsed, maxElapsed)
	}

	mu.Lock()
	for _, name := range []string{"worksuite", "edges", "factory", "kuery"} {
		seenAt, ok := firstSeen[name]
		if !ok {
			t.Errorf("requirement %q was never polled", name)
			continue
		}
		if seenAt.Sub(start) >= OptionalRequirementTimeout {
			t.Errorf("requirement %q started polling after %v (>= OptionalRequirementTimeout %v), indicating non-parallel start", name, seenAt.Sub(start), OptionalRequirementTimeout)
		}
	}
	mu.Unlock()

	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if len(claims) != 2 {
		t.Fatalf("expected 2 claims (edges + secrets), got %v", claims)
	}
	if claims[0].(map[string]any)["group"] != "edges.railgrid.ai" || claims[0].(map[string]any)["identityHash"] != "edges-hash" {
		t.Fatalf("unexpected resolved claim[0]: %v", claims[0])
	}
	if claims[1].(map[string]any)["resource"] != "secrets" {
		t.Fatalf("unexpected resolved claim[1]: %v", claims[1])
	}
}

type getHookClient struct {
	dynamic.Interface
	onGet func(gvr schema.GroupVersionResource, name string)
}

func (c getHookClient) Resource(resource schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return getHookResource{
		NamespaceableResourceInterface: c.Interface.Resource(resource),
		gvr:                            resource,
		onGet:                          c.onGet,
	}
}

type getHookResource struct {
	dynamic.NamespaceableResourceInterface
	gvr   schema.GroupVersionResource
	onGet func(gvr schema.GroupVersionResource, name string)
}

func (r getHookResource) Get(ctx context.Context, name string, opts metav1.GetOptions, subresources ...string) (*unstructured.Unstructured, error) {
	if r.onGet != nil {
		r.onGet(r.gvr, name)
	}
	return r.NamespaceableResourceInterface.Get(ctx, name, opts, subresources...)
}

func TestBindRequirementsParallelDeterminismAndFastFail(t *testing.T) {
	t.Run("duplicate group conflict follows requires slice order regardless of completion order", func(t *testing.T) {
		ctx := context.Background()
		alpha := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apis.kcp.io/v1alpha2",
			"kind":       "APIBinding",
			"metadata":   map[string]any{"name": "alpha", "labels": map[string]any{extensionsv1alpha1.RequiredAddonLabel: "alpha"}},
			"status": map[string]any{"boundResources": []any{
				map[string]any{"group": "shared.railgrid.ai", "resource": "items", "schema": map[string]any{"identityHash": "hash-a"}},
			}},
		}}
		beta := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apis.kcp.io/v1alpha2",
			"kind":       "APIBinding",
			"metadata":   map[string]any{"name": "beta", "labels": map[string]any{extensionsv1alpha1.RequiredAddonLabel: "beta"}},
			"status": map[string]any{"boundResources": []any{
				map[string]any{"group": "shared.railgrid.ai", "resource": "items", "schema": map[string]any{"identityHash": "hash-b"}},
			}},
		}}
		base := workspaceClient(t, alpha, beta, object(addonGVR, "Addon", "code"))
		// Delay alpha outside FakeDynamicClient's lock so beta finishes first;
		// merge must still report "alpha and beta".
		cl := getHookClient{
			Interface: base,
			onGet: func(gvr schema.GroupVersionResource, name string) {
				if gvr == apiBindingGVR && name == "alpha" {
					time.Sleep(50 * time.Millisecond)
				}
			},
		}
		export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
		if err != nil {
			t.Fatal(err)
		}
		err = BindRequirements(ctx, cl, export, []extensionsv1alpha1.AddonRequirement{{Name: "alpha"}, {Name: "beta"}})
		want := "required add-ons alpha and beta both serve shared.railgrid.ai"
		if err == nil || err.Error() != want {
			t.Fatalf("got %v, want %q", err, want)
		}
	})

	t.Run("fatal error cancels slow optional sibling and reports real cause", func(t *testing.T) {
		ctx := context.Background()
		origOptional := OptionalRequirementTimeout
		OptionalRequirementTimeout = 2 * time.Second
		t.Cleanup(func() { OptionalRequirementTimeout = origOptional })
		origReq := RequirementTimeout
		RequirementTimeout = 5 * time.Second
		t.Cleanup(func() { RequirementTimeout = origReq })

		// slow-optional is absent (would otherwise wait 2s); bad-addon has a non-hub APIBinding and fails immediately.
		cl := workspaceClient(t, object(apiBindingGVR, "APIBinding", "bad-addon"), object(addonGVR, "Addon", "code"))
		export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
		if err != nil {
			t.Fatal(err)
		}
		reqs := []extensionsv1alpha1.AddonRequirement{
			{Name: "slow-optional", Optional: true},
			{Name: "bad-addon", Optional: false},
		}
		start := time.Now()
		err = BindRequirements(ctx, cl, export, reqs)
		elapsed := time.Since(start)
		if err == nil || !strings.Contains(err.Error(), "required add-on bad-addon") || !strings.Contains(err.Error(), "not the binding of a required add-on") {
			t.Fatalf("got %v, want fatal error for bad-addon (not sibling cancellation)", err)
		}
		if elapsed >= time.Second {
			t.Fatalf("elapsed = %v, expected fast cancellation well below OptionalRequirementTimeout (%v)", elapsed, OptionalRequirementTimeout)
		}
	})

	t.Run("concurrent fatal errors deterministically report first requirement in slice order", func(t *testing.T) {
		ctx := context.Background()
		base := workspaceClient(t,
			object(apiBindingGVR, "APIBinding", "first-bad"),
			object(apiBindingGVR, "APIBinding", "second-bad"),
			object(addonGVR, "Addon", "code"),
		)
		// Synchronize both gets outside FakeDynamicClient's lock so both hit
		// their foreign APIBinding error concurrently, with second-bad finishing first.
		var wg sync.WaitGroup
		wg.Add(2)
		var firstOnce, secondOnce sync.Once
		cl := getHookClient{
			Interface: base,
			onGet: func(gvr schema.GroupVersionResource, name string) {
				if gvr != apiBindingGVR {
					return
				}
				switch name {
				case "first-bad":
					firstOnce.Do(wg.Done)
					wg.Wait()
					time.Sleep(25 * time.Millisecond)
				case "second-bad":
					secondOnce.Do(wg.Done)
					wg.Wait()
				}
			},
		}
		export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
		if err != nil {
			t.Fatal(err)
		}
		reqs := []extensionsv1alpha1.AddonRequirement{{Name: "first-bad"}, {Name: "second-bad"}}
		err = BindRequirements(ctx, cl, export, reqs)
		if err == nil || !strings.Contains(err.Error(), "required add-on first-bad:") {
			t.Fatalf("got %v, want deterministic error for first-bad", err)
		}
	})
}
