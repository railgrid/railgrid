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

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type fakeCallers struct {
	dyn dynamic.Interface
	err error
}

func (f fakeCallers) For(string, user.Info) (dynamic.Interface, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.dyn, nil
}

func newTestClient(t *testing.T, dyn dynamic.Interface, callerErr error) (*mcp.ClientSession, func()) {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "test-ai", Version: "0.0.1"}, nil)
	callers := fakeCallers{dyn: dyn, err: callerErr}
	req, err := http.NewRequest(http.MethodPost, "http://localhost/mcp", nil)
	if err != nil {
		t.Fatalf("http.NewRequest: %v", err)
	}
	ctx := virtualworkspace.WithRequest(req.Context(), virtualworkspace.Request{Cluster: "ws-test"})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
	register(srv, callers, req.WithContext(ctx))
	st, ct := mcp.NewInMemoryTransports()
	runCtx, cancel := context.WithCancel(context.Background())
	srvSession, err := srv.Connect(runCtx, st, nil)
	if err != nil {
		cancel()
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	clientSession, err := client.Connect(runCtx, ct, nil)
	if err != nil {
		_ = srvSession.Close()
		cancel()
		t.Fatalf("client connect: %v", err)
	}
	return clientSession, func() {
		_ = clientSession.Close()
		_ = srvSession.Close()
		cancel()
	}
}

func callToolJSON[T any](t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) (*mcp.CallToolResult, T) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", tool, err)
	}
	var out T
	if res.IsError {
		return res, out
	}
	if len(res.Content) == 0 {
		t.Fatalf("CallTool(%s): empty content", tool)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("CallTool(%s): expected TextContent, got %T", tool, res.Content[0])
	}
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("CallTool(%s): decode %q: %v", tool, tc.Text, err)
	}
	return res, out
}

func errorText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, " ")
}

func newFakeDyn(t *testing.T, objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := aiv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	return dynamicfake.NewSimpleDynamicClient(scheme, objs...)
}

const sampleDoc = `---
name: deploy-check
description: Verify canary health before promoting a release. Use when promoting or reviewing rollouts.
tags: [code, planning]
---

# Deploy check

1. Check canary metrics.
2. Confirm error rate is below threshold.
`

func TestValidateSkill(t *testing.T) {
	dyn := newFakeDyn(t)
	session, closeFn := newTestClient(t, dyn, nil)
	defer closeFn()

	t.Run("valid draft with tags and resources", func(t *testing.T) {
		res, out := callToolJSON[validateSkillOutput](t, session, "validate_skill", map[string]any{
			"name":     "deploy-check",
			"document": sampleDoc,
			"resources": []map[string]any{
				{"name": "references/checklist.md", "content": "# Checklist"},
			},
		})
		if res.IsError {
			t.Fatalf("unexpected error: %s", errorText(res))
		}
		if !out.Valid || out.ID != "workspace:deploy-check" || out.ParsedName != "deploy-check" {
			t.Fatalf("unexpected output: %+v", out)
		}
		if len(out.Tags) != 2 || len(out.ResourcePaths) != 1 || out.ResourcePaths[0] != "references/checklist.md" {
			t.Fatalf("unexpected tags/resources: %+v", out)
		}
		if len(out.Errors) != 0 || len(out.Warnings) != 0 {
			t.Fatalf("expected no errors/warnings: %+v", out)
		}
	})

	t.Run("accepts workspace prefix and rejects read-only prefixes", func(t *testing.T) {
		res, out := callToolJSON[validateSkillOutput](t, session, "validate_skill", map[string]any{
			"name":     "workspace:deploy-check",
			"document": sampleDoc,
		})
		if res.IsError || !out.Valid || out.Name != "deploy-check" || out.ID != "workspace:deploy-check" {
			t.Fatalf("expected workspace prefix accepted, isErr=%v out=%+v", res.IsError, out)
		}
		for _, ro := range []string{"system:build-skill", "addon:code/pr-review"} {
			_, roOut := callToolJSON[validateSkillOutput](t, session, "validate_skill", map[string]any{
				"name":     ro,
				"document": sampleDoc,
			})
			if roOut.Valid || !strings.Contains(strings.Join(roOut.Errors, " "), "read-only") {
				t.Fatalf("expected read-only rejection for %s, got %+v", ro, roOut)
			}
		}
	})

	t.Run("invalid name and authority-bearing frontmatter", func(t *testing.T) {
		res, out := callToolJSON[validateSkillOutput](t, session, "validate_skill", map[string]any{
			"name": "UPPER:bad",
			"document": `---
name: bad
description: tries to escalate
model: gpt-5
---
body`,
		})
		if res.IsError || out.Valid {
			t.Fatalf("expected non-error invalid result, isErr=%v out=%+v", res.IsError, out)
		}
		if len(out.Errors) < 2 {
			t.Fatalf("expected name and frontmatter errors, got %+v", out.Errors)
		}
	})

	t.Run("invalid resource paths whitespace duplicates and sizes", func(t *testing.T) {
		tooMany := make([]map[string]any, 65)
		for i := range tooMany {
			tooMany[i] = map[string]any{"name": fmt.Sprintf("references/f%02d.md", i), "content": "x"}
		}
		_, out := callToolJSON[validateSkillOutput](t, session, "validate_skill", map[string]any{
			"name":     "bad-res",
			"document": sampleDoc,
			"resources": []map[string]any{
				{"name": "../secret", "content": "x"},
				{"name": "SKILL.md", "content": "x"},
				{"name": "references/SKILL.md", "content": "x"},
				{"name": " references/padded.md ", "content": "x"},
				{"name": "references/a.md", "content": "x"},
				{"name": "references/a.md", "content": "y"},
				{"name": "references/big.md", "content": strings.Repeat("a", maxSkillResourceBytes+1)},
			},
		})
		if out.Valid {
			t.Fatalf("expected invalid result: %+v", out)
		}
		joined := strings.Join(out.Errors, " | ")
		for _, want := range []string{"../secret", `"SKILL.md" cannot be SKILL.md`, `"references/SKILL.md" cannot be SKILL.md`, "whitespace", "duplicate", "exceeds"} {
			if !strings.Contains(joined, want) {
				t.Errorf("expected error containing %q, got %s", want, joined)
			}
		}

		_, over := callToolJSON[validateSkillOutput](t, session, "validate_skill", map[string]any{
			"name":      "too-many",
			"document":  sampleDoc,
			"resources": tooMany,
		})
		if over.Valid || !strings.Contains(strings.Join(over.Errors, " "), "maximum 64") {
			t.Fatalf("expected max resource error, got %+v", over)
		}

		// Exceeds 1 MiB aggregate budget even though each individual file is <= 64 KiB.
		oversizedTotal := make([]map[string]any, 20)
		chunk := strings.Repeat("z", 60*1024)
		for i := range oversizedTotal {
			oversizedTotal[i] = map[string]any{"name": fmt.Sprintf("references/part-%02d.md", i), "content": chunk}
		}
		_, agg := callToolJSON[validateSkillOutput](t, session, "validate_skill", map[string]any{
			"name":      "too-big-total",
			"document":  sampleDoc,
			"resources": oversizedTotal,
		})
		if agg.Valid || !strings.Contains(strings.Join(agg.Errors, " "), "total size exceeds") {
			t.Fatalf("expected aggregate size error, got %+v", agg)
		}
	})

	t.Run("warnings for dropped tags mismatched name and large body", func(t *testing.T) {
		bigBody := strings.Repeat("step\n", 2000)
		doc := "---\nname: other-name\ndescription: A valid single line.\ntags: [valid, \"BAD TAG!\"]\n---\n" + bigBody
		_, out := callToolJSON[validateSkillOutput](t, session, "validate_skill", map[string]any{
			"name":     "obj-name",
			"document": doc,
		})
		if !out.Valid {
			t.Fatalf("expected valid result with warnings, got %+v", out)
		}
		joined := strings.Join(out.Warnings, " | ")
		for _, want := range []string{"ignored", "differs", "resources"} {
			if !strings.Contains(joined, want) {
				t.Errorf("expected warning containing %q, got %s", want, joined)
			}
		}
	})
}

func TestGetSkillReturnsWorkspaceResourceVersion(t *testing.T) {
	wsSkill := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": aiv1alpha1.SchemeGroupVersion.String(),
			"kind":       "Skill",
			"metadata": map[string]any{
				"name":            "deploy-check",
				"uid":             "11111111-2222-3333-4444-555555555555",
				"resourceVersion": "42",
			},
			"spec": map[string]any{
				"document": sampleDoc,
			},
		},
	}
	shared := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": aiv1alpha1.SchemeGroupVersion.String(),
			"kind":       "SharedSkill",
			"metadata": map[string]any{
				"name":            "grill-me",
				"resourceVersion": "9",
			},
			"spec": map[string]any{
				"default":  "Enabled",
				"document": "---\nname: grill-me\ndescription: Ask questions.\n---\nAsk away.",
			},
		},
	}
	dyn := newFakeDyn(t, wsSkill, shared)
	session, closeFn := newTestClient(t, dyn, nil)
	defer closeFn()

	res, wsOut := callToolJSON[getSkillOutput](t, session, "get_skill", map[string]any{"name": "workspace:deploy-check"})
	if res.IsError {
		t.Fatalf("get_skill workspace failed: %s", errorText(res))
	}
	if wsOut.ResourceVersion != "42" {
		t.Fatalf("expected resourceVersion 42, got %q", wsOut.ResourceVersion)
	}

	res2, sysOut := callToolJSON[getSkillOutput](t, session, "get_skill", map[string]any{"name": "system:grill-me"})
	if res2.IsError {
		t.Fatalf("get_skill system failed: %s", errorText(res2))
	}
	if sysOut.ResourceVersion != "" {
		t.Fatalf("expected empty resourceVersion for read-only platform skill, got %q", sysOut.ResourceVersion)
	}
}

func TestCreateSkill(t *testing.T) {
	dyn := newFakeDyn(t)
	dyn.PrependReactor("create", "skills", func(action k8stesting.Action) (bool, runtime.Object, error) {
		obj := action.(k8stesting.CreateAction).GetObject().(*unstructured.Unstructured).DeepCopy()
		if obj.GetUID() == "" {
			obj.SetUID("12345678-1234-1234-1234-1234567890ab")
		}
		if err := dyn.Tracker().Create(skillsGVR, obj, ""); err != nil {
			return true, nil, err
		}
		return true, obj, nil
	})
	session, closeFn := newTestClient(t, dyn, nil)
	defer closeFn()

	// Invalid draft rejected before create.
	badRes, _ := callToolJSON[writeSkillOutput](t, session, "create_skill", map[string]any{
		"name":     "bad-doc",
		"document": "no frontmatter",
	})
	if !badRes.IsError || !strings.Contains(errorText(badRes), "invalid skill draft") {
		t.Fatalf("expected invalid draft error, got isErr=%v msg=%q", badRes.IsError, errorText(badRes))
	}

	// SKILL.md as a supporting resource rejected before create.
	badResFile, _ := callToolJSON[writeSkillOutput](t, session, "create_skill", map[string]any{
		"name":     "bad-res-skillmd",
		"document": sampleDoc,
		"resources": []map[string]any{
			{"name": "SKILL.md", "content": "shadow"},
		},
	})
	if !badResFile.IsError || !strings.Contains(errorText(badResFile), "SKILL.md") {
		t.Fatalf("expected SKILL.md resource error, got isErr=%v msg=%q", badResFile.IsError, errorText(badResFile))
	}

	res, out := callToolJSON[writeSkillOutput](t, session, "create_skill", map[string]any{
		"name":     "deploy-check",
		"document": sampleDoc,
		"resources": []map[string]any{
			{"name": "references/runbook.md", "content": "Runbook text"},
		},
	})
	if res.IsError {
		t.Fatalf("create_skill failed: %s", errorText(res))
	}
	if out.ID != "workspace:deploy-check" || out.Name != "deploy-check" || len(out.ResourcePaths) != 1 {
		t.Fatalf("unexpected create output: %+v", out)
	}
	if res.Meta == nil || res.Meta["railgrid"] == nil {
		t.Fatalf("expected _meta.railgrid.sources receipt, got %+v", res.Meta)
	}

	got, err := dyn.Resource(skillsGVR).Get(context.Background(), "deploy-check", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get created skill: %v", err)
	}
	if got.GetName() != "deploy-check" {
		t.Fatalf("unexpected name: %s", got.GetName())
	}

	// Duplicate returns AlreadyExists guidance.
	dupRes, _ := callToolJSON[writeSkillOutput](t, session, "create_skill", map[string]any{
		"name":     "deploy-check",
		"document": sampleDoc,
	})
	if !dupRes.IsError || !strings.Contains(errorText(dupRes), "update_skill") {
		t.Fatalf("expected AlreadyExists error mentioning update_skill, got isErr=%v msg=%q", dupRes.IsError, errorText(dupRes))
	}

	// Read-only scope prefix rejected.
	sysRes, _ := callToolJSON[writeSkillOutput](t, session, "create_skill", map[string]any{
		"name":     "system:build-skill",
		"document": sampleDoc,
	})
	if !sysRes.IsError || !strings.Contains(errorText(sysRes), "read-only") {
		t.Fatalf("expected read-only rejection, got isErr=%v msg=%q", sysRes.IsError, errorText(sysRes))
	}

	// RBAC forbidden error propagated cleanly.
	forbDyn := newFakeDyn(t)
	forbDyn.PrependReactor("create", "skills", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: aiv1alpha1.GroupName, Resource: "skills"}, "no-perm", errors.New("not allowed"))
	})
	forbSession, closeForb := newTestClient(t, forbDyn, nil)
	defer closeForb()
	forbRes, _ := callToolJSON[writeSkillOutput](t, forbSession, "create_skill", map[string]any{
		"name":     "no-perm",
		"document": sampleDoc,
	})
	if !forbRes.IsError || !strings.Contains(strings.ToLower(errorText(forbRes)), "forbidden") {
		t.Fatalf("expected forbidden error, got isErr=%v msg=%q", forbRes.IsError, errorText(forbRes))
	}
}

func TestUpdateSkillPartialMerge(t *testing.T) {
	initial := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": aiv1alpha1.SchemeGroupVersion.String(),
			"kind":       "Skill",
			"metadata": map[string]any{
				"name":            "deploy-check",
				"uid":             "abcdef12-3456-7890-abcd-ef1234567890",
				"resourceVersion": "10",
				"labels":          map[string]any{"team": "platform"},
				"annotations":     map[string]any{"owner": "alice"},
			},
			"spec": map[string]any{
				"document": sampleDoc,
				"resources": []any{
					map[string]any{"name": "references/keep.md", "content": "keep me"},
					map[string]any{"name": "references/old.md", "content": "old text"},
					map[string]any{"name": "references/drop.md", "content": "delete me"},
				},
			},
		},
	}
	dyn := newFakeDyn(t, initial)
	session, closeFn := newTestClient(t, dyn, nil)
	defer closeFn()

	// Empty update rejected.
	emptyRes, _ := callToolJSON[writeSkillOutput](t, session, "update_skill", map[string]any{
		"name": "deploy-check",
	})
	if !emptyRes.IsError || !strings.Contains(errorText(emptyRes), "nothing to update") {
		t.Fatalf("expected empty update error, got %s", errorText(emptyRes))
	}

	// Read-only scopes rejected with fork hint.
	for _, ro := range []string{"system:grill-me", "addon:code/pr-review"} {
		roRes, _ := callToolJSON[writeSkillOutput](t, session, "update_skill", map[string]any{
			"name":     ro,
			"document": sampleDoc,
		})
		if !roRes.IsError || !strings.Contains(errorText(roRes), "create_skill") {
			t.Fatalf("expected fork hint for %s, got %s", ro, errorText(roRes))
		}
	}

	// Optimistic concurrency mismatch reports both expected and current resourceVersion.
	rvRes, _ := callToolJSON[writeSkillOutput](t, session, "update_skill", map[string]any{
		"name":            "deploy-check",
		"resourceVersion": "999",
		"document":        sampleDoc,
	})
	if !rvRes.IsError || !strings.Contains(errorText(rvRes), `current is "10"`) || !strings.Contains(errorText(rvRes), "get_skill") {
		t.Fatalf("expected resourceVersion mismatch error with current version, got %s", errorText(rvRes))
	}

	// Conflicting upsertResources + removeResources rejected.
	conflictRes, _ := callToolJSON[writeSkillOutput](t, session, "update_skill", map[string]any{
		"name":            "deploy-check",
		"upsertResources": []map[string]any{{"name": "references/keep.md", "content": "new"}},
		"removeResources": []string{"references/keep.md"},
	})
	if !conflictRes.IsError || !strings.Contains(errorText(conflictRes), "both upsertResources and removeResources") {
		t.Fatalf("expected conflict error, got %s", errorText(conflictRes))
	}

	// Duplicate path in upsertResources rejected.
	dupUpsertRes, _ := callToolJSON[writeSkillOutput](t, session, "update_skill", map[string]any{
		"name": "deploy-check",
		"upsertResources": []map[string]any{
			{"name": "references/new.md", "content": "a"},
			{"name": "references/new.md", "content": "b"},
		},
	})
	if !dupUpsertRes.IsError || !strings.Contains(errorText(dupUpsertRes), "duplicate path") {
		t.Fatalf("expected duplicate upsert error, got %s", errorText(dupUpsertRes))
	}

	// removeResources with only missing/typo path errors cleanly.
	typoRes, _ := callToolJSON[writeSkillOutput](t, session, "update_skill", map[string]any{
		"name":            "deploy-check",
		"removeResources": []string{"references/typo.md"},
	})
	if !typoRes.IsError || !strings.Contains(errorText(typoRes), "none of the paths in removeResources matched") {
		t.Fatalf("expected missing removal error, got %s", errorText(typoRes))
	}

	// Partial resource update preserves document and untouched files, and warns on missing removal.
	res, out := callToolJSON[writeSkillOutput](t, session, "update_skill", map[string]any{
		"name":            "workspace:deploy-check",
		"resourceVersion": "10",
		"upsertResources": []map[string]any{
			{"name": "references/old.md", "content": "updated text"},
			{"name": "examples/sample.md", "content": "new file"},
		},
		"removeResources": []string{"references/drop.md", "references/absent.md"},
	})
	if res.IsError {
		t.Fatalf("partial update failed: %s", errorText(res))
	}
	if out.ID != "workspace:deploy-check" {
		t.Fatalf("unexpected ID: %+v", out)
	}
	if !strings.Contains(strings.Join(out.Warnings, " "), "references/absent.md") {
		t.Fatalf("expected warning for absent removal path, got %+v", out.Warnings)
	}
	if res.Meta == nil || res.Meta["railgrid"] == nil {
		t.Fatalf("expected _meta.railgrid.sources receipt, got %+v", res.Meta)
	}
	savedObj, err := dyn.Resource(skillsGVR).Get(context.Background(), "deploy-check", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get updated skill: %v", err)
	}
	if savedObj.GetLabels()["team"] != "platform" || savedObj.GetAnnotations()["owner"] != "alice" {
		t.Fatalf("metadata not preserved: labels=%v annotations=%v", savedObj.GetLabels(), savedObj.GetAnnotations())
	}
	var saved aiv1alpha1.Skill
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(savedObj.Object, &saved); err != nil {
		t.Fatalf("decode updated skill: %v", err)
	}
	if saved.Spec.Document != sampleDoc {
		t.Fatalf("document was modified unexpectedly")
	}
	got := map[string]string{}
	for _, r := range saved.Spec.Resources {
		got[r.Name] = r.Content
	}
	if len(got) != 3 || got["references/keep.md"] != "keep me" || got["references/old.md"] != "updated text" || got["examples/sample.md"] != "new file" {
		t.Fatalf("unexpected merged resources: %+v", got)
	}

	// Removing all remaining resources omits spec.resources.
	clearRes, _ := callToolJSON[writeSkillOutput](t, session, "update_skill", map[string]any{
		"name":            "deploy-check",
		"removeResources": []string{"references/keep.md", "references/old.md", "examples/sample.md"},
	})
	if clearRes.IsError {
		t.Fatalf("clearing resources failed: %s", errorText(clearRes))
	}
	clearedObj, err := dyn.Resource(skillsGVR).Get(context.Background(), "deploy-check", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get cleared skill: %v", err)
	}
	spec, _ := clearedObj.Object["spec"].(map[string]any)
	if _, has := spec["resources"]; has {
		t.Fatalf("expected spec.resources omitted when all removed, got %+v", spec["resources"])
	}
}
