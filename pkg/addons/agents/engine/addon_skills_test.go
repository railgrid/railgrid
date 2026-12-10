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

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func TestAgentSkillsSourceLoadsBundledAndWorkspaceSkills(t *testing.T) {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "worksuite", Version: "v1"}, nil)
	srv.AddResource(&mcpsdk.Resource{
		URI:      "railgrid+skill://worksuite/worksuite-slides/SKILL.md",
		Name:     "worksuite-slides/SKILL.md",
		MIMEType: "text/markdown",
	}, func(_ context.Context, req *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
		return &mcpsdk.ReadResourceResult{Contents: []*mcpsdk.ResourceContents{{
			URI:  req.Params.URI,
			Text: "---\nname: worksuite-slides\ndescription: Build Worksuite slide decks.\n---\nOutline first, then build.\n",
		}}}, nil
	})
	srv.AddResource(&mcpsdk.Resource{
		URI:      "railgrid+skill://worksuite/worksuite-slides/reference/craft.md",
		Name:     "worksuite-slides/reference/craft.md",
		MIMEType: "text/markdown",
	}, func(_ context.Context, req *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
		return &mcpsdk.ReadResourceResult{Contents: []*mcpsdk.ResourceContents{{
			URI:  req.Params.URI,
			Text: "# Slide Craft\nOne idea per slide.\n",
		}}}, nil
	})
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{
		Stateless: true, DisableLocalhostProtection: true,
	})

	const cluster = "ws1"
	const agentToken = "sa-tok"
	mux := http.NewServeMux()
	base := "/clusters/" + cluster
	mux.HandleFunc(base+"/apis/apis.kcp.io/v1alpha2/apibindings", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+agentToken {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"worksuite"},"spec":{"reference":{"export":{"name":"worksuite.providers.railgrid.ai"}}},"status":{"phase":"Bound","boundResources":[{"group":"worksuite.railgrid.ai","resource":"mcp"}]}}]}`))
	})
	mux.HandleFunc(base+"/apis/worksuite.railgrid.ai", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1alpha1"}}`))
	})
	mux.HandleFunc(base+"/apis/worksuite.railgrid.ai/v1alpha1/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+agentToken {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
	kcpSrv := httptest.NewServer(mux)
	defer kcpSrv.Close()

	endpoints, err := newAddonEndpoints(&rest.Config{Host: kcpSrv.URL + "/clusters/root"})
	if err != nil {
		t.Fatal(err)
	}

	wsSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "custom-ws"},
		Spec: aiv1alpha1.SkillSpec{
			Document:  "---\nname: custom-ws\ndescription: Custom workspace skill.\n---\nUse custom rules.\n",
			Resources: []aiv1alpha1.SkillResource{{Name: "ref.md", Content: "Workspace ref."}},
		},
	}
	c := fakes.Client(wsSkill)

	src := agentSkillsSource{
		reader:         c,
		workspaceNames: []string{"custom-ws"},
		addons:         endpoints,
		cluster:        cluster,
		token:          func(context.Context) (string, error) { return agentToken, nil },
	}
	set, err := src.Open(t.Context(), tools.TurnInfo{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	joined := strings.Join(set.Instructions, "\n")
	if !strings.Contains(joined, "Use custom rules.") || !strings.Contains(joined, "worksuite-slides") {
		t.Fatalf("unexpected instructions: %s", joined)
	}

	var loadTool, readTool *tools.Tool
	for i := range set.Tools {
		switch set.Tools[i].Name {
		case loadSkillToolName:
			loadTool = &set.Tools[i]
		case readSkillResourceName:
			readTool = &set.Tools[i]
		}
	}
	if loadTool == nil || readTool == nil {
		t.Fatalf("expected load_skill and read_skill_resource, got %d tools", len(set.Tools))
	}
	if !exempt[loadSkillToolName] || !exempt[readSkillResourceName] {
		t.Fatal("skill tools must be exempt from approval prompts")
	}

	loadedOut, err := loadTool.Exec(t.Context(), json.RawMessage(`{"id":"worksuite-slides"}`))
	if err != nil || !strings.Contains(loadedOut, "Outline first, then build.") {
		t.Fatalf("load_skill = %q, err=%v", loadedOut, err)
	}
	resOut, err := readTool.Exec(t.Context(), json.RawMessage(`{"skill":"worksuite-slides","path":"reference/craft.md"}`))
	if err != nil || !strings.Contains(resOut, "One idea per slide.") {
		t.Fatalf("read_skill_resource (bundled) = %q, err=%v", resOut, err)
	}
	wsResOut, err := readTool.Exec(t.Context(), json.RawMessage(`{"skill":"custom-ws","path":"ref.md"}`))
	if err != nil || wsResOut != "Workspace ref." {
		t.Fatalf("read_skill_resource (workspace) = %q, err=%v", wsResOut, err)
	}
	// Forbidden agent token returns no bundled skills and never fails the turn.
	deniedSrc := agentSkillsSource{
		reader:  c,
		addons:  endpoints,
		cluster: cluster,
		token:   func(context.Context) (string, error) { return "wrong-token", nil },
	}
	deniedSet, err := deniedSrc.Open(t.Context(), tools.TurnInfo{})
	if err != nil || len(deniedSet.Tools) != 0 {
		t.Fatalf("expected empty set for forbidden agent, got tools=%d err=%v", len(deniedSet.Tools), err)
	}
	_ = agentsv1alpha1.Agent{}
}
