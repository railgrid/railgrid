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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type testCallers struct {
	baseURL string
	mu      sync.Mutex
	callers []string
}

func (c *testCallers) Config(cluster string, caller user.Info) (*rest.Config, error) {
	c.mu.Lock()
	if caller != nil {
		c.callers = append(c.callers, caller.GetName())
	}
	c.mu.Unlock()
	bearer := "anon-token"
	if caller != nil && caller.GetName() != "" {
		bearer = "token-for-" + caller.GetName()
	}
	return &rest.Config{
		Host:        c.baseURL + "/clusters/" + cluster,
		BearerToken: bearer,
	}, nil
}

func connectTestMCP(t *testing.T, handler http.Handler, cluster, callerName string) (*mcp.ClientSession, context.Context) {
	t.Helper()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: cluster})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: callerName})
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
	srv := httptest.NewServer(wrapped)
	t.Cleanup(srv.Close)

	ctx := t.Context()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL}, nil)
	if err != nil {
		t.Fatalf("connect MCP client: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, ctx
}

func TestAppsMCPToolsAndWorkflow(t *testing.T) {
	var (
		mu           sync.Mutex
		studioExists bool
		files        = map[string]struct{ content, version string }{
			"package.json": {content: `{"name":"todo-app","version":"0.0.1"}`, version: "v1"},
		}
		lastAuthHeader      string
		lastCreateBody      map[string]any
		lastSetTemplateBody map[string]any
		deletedPath         string
	)

	kcpStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastAuthHeader = r.Header.Get("Authorization")
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/clusters/c1")
		switch {
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio":
			mu.Lock()
			ok := studioExists
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404, "message": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps.ai.railgrid.ai/v1alpha1", "kind": "Studio", "metadata": map[string]any{"name": "studio"}})
		case r.Method == http.MethodPost && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios":
			mu.Lock()
			studioExists = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps.ai.railgrid.ai/v1alpha1", "kind": "Studio", "metadata": map[string]any{"name": "studio"}})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio/development-template-list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"templates": []map[string]any{
						{"name": "nodejs-starter", "displayName": "Node.js Web App", "browserPreview": true, "hasScaffold": true},
					},
				},
			})
		case r.Method == http.MethodPost && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio/create-project":
			raw, _ := io.ReadAll(r.Body)
			var env struct {
				Input map[string]any `json:"input"`
			}
			_ = json.Unmarshal(raw, &env)
			mu.Lock()
			lastCreateBody = env.Input
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"name":        env.Input["name"],
					"displayName": env.Input["displayName"],
					"template":    env.Input["templateName"],
					"phase":       "Ready",
				},
			})
		case r.Method == http.MethodPost && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/todo-app/set-template":
			raw, _ := io.ReadAll(r.Body)
			var env struct {
				Input map[string]any `json:"input"`
			}
			_ = json.Unmarshal(raw, &env)
			mu.Lock()
			lastSetTemplateBody = env.Input
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"template":   env.Input["template"],
					"components": map[string]string{"app": "."},
				},
			})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/todo-app/file-list":
			mu.Lock()
			list := make([]map[string]any, 0, len(files))
			for path, f := range files {
				list = append(list, map[string]any{"path": path, "size": len(f.content)})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"files": list}})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/todo-app/files-content":
			filePath := r.URL.Query().Get("path")
			mu.Lock()
			f, ok := files[filePath]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "NotFound", "message": "not found"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"path":    filePath,
					"content": f.content,
					"version": f.version,
					"size":    len(f.content),
				},
			})
		case r.Method == http.MethodPut && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/todo-app/files-content":
			filePath := r.URL.Query().Get("path")
			raw, _ := io.ReadAll(r.Body)
			var env struct {
				Input struct {
					Content string `json:"content"`
				} `json:"input"`
			}
			_ = json.Unmarshal(raw, &env)
			mu.Lock()
			_, existed := files[filePath]
			if !existed && r.Header.Get("If-None-Match") != "*" {
				mu.Unlock()
				w.WriteHeader(http.StatusPreconditionRequired)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "PreconditionRequired", "message": "missing If-None-Match"}})
				return
			}
			if existed && r.Header.Get("If-Match") != `"`+files[filePath].version+`"` {
				mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "Conflict", "message": "version mismatch"}})
				return
			}
			nextVer := "v2"
			files[filePath] = struct{ content, version string }{content: env.Input.Content, version: nextVer}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"path":    filePath,
					"content": env.Input.Content,
					"version": nextVer,
					"size":    len(env.Input.Content),
					"created": !existed,
				},
			})
		case r.Method == http.MethodDelete && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/todo-app/files-content":
			filePath := r.URL.Query().Get("path")
			mu.Lock()
			deletedPath = filePath
			delete(files, filePath)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"path": filePath, "deleted": true}})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/todo-app":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "apps.ai.railgrid.ai/v1alpha1",
				"kind":       "Project",
				"metadata":   map[string]any{"name": "todo-app", "uid": "11111111-2222-3333-4444-555555556666"},
			})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/todo-app/view":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"name":        "todo-app",
					"displayName": "Todo App",
					"phase":       "Ready",
				},
			})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/forbidden-proj/view":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "status": "Failure", "reason": "Forbidden", "code": 403, "message": "projects.apps.ai.railgrid.ai \"forbidden-proj\" is forbidden"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "NotFound", "message": "unhandled " + r.Method + " " + p}})
		}
	}))
	defer kcpStub.Close()

	callers := &testCallers{baseURL: kcpStub.URL}
	session, ctx := connectTestMCP(t, NewHandler(callers), "c1", "system:serviceaccount:default:agent-ws")

	toolsRes, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	readOnly := map[string]bool{}
	for _, tool := range toolsRes.Tools {
		readOnly[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	}
	for _, wantRead := range []string{"list_projects", "get_project", "list_templates", "list_files", "read_file", "development_status", "development_logs", "list_checkpoints", "list_guides", "read_guide"} {
		if !readOnly[wantRead] {
			t.Errorf("expected read-only tool %s to set ReadOnlyHint=true", wantRead)
		}
	}
	for _, wantWrite := range []string{"create_project", "select_project_template", "write_file", "edit_file", "delete_file", "sync_development", "restart_development", "promote_project"} {
		ro, ok := readOnly[wantWrite]
		if !ok {
			t.Fatalf("missing write tool %s", wantWrite)
		}
		if ro {
			t.Errorf("expected write tool %s to set ReadOnlyHint=false", wantWrite)
		}
	}

	// Guides work directly off embedded FS.
	guidesRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_guides", Arguments: map[string]any{}})
	if err != nil || guidesRes.IsError {
		t.Fatalf("list_guides failed: err=%v res=%+v", err, guidesRes)
	}
	guidesJSON, _ := json.Marshal(guidesRes)
	if !strings.Contains(string(guidesJSON), "build-app/SKILL.md") || !strings.Contains(string(guidesJSON), "build-app/templates.md") {
		t.Errorf("expected list_guides to include build-app docs, got %s", guidesJSON)
	}
	readGuideRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "read_guide", Arguments: map[string]any{"path": "railgrid-auth/SKILL.md"}})
	if err != nil || readGuideRes.IsError {
		t.Fatalf("read_guide failed: err=%v res=%+v", err, readGuideRes)
	}
	readBuildAppRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "read_guide", Arguments: map[string]any{"path": "build-app/SKILL.md"}})
	if err != nil || readBuildAppRes.IsError {
		t.Fatalf("read_guide(build-app/SKILL.md) failed: err=%v res=%+v", err, readBuildAppRes)
	}
	readTemplatesRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "read_guide", Arguments: map[string]any{"path": "build-app/templates.md"}})
	if err != nil || readTemplatesRes.IsError {
		t.Fatalf("read_guide(build-app/templates.md) failed: err=%v res=%+v", err, readTemplatesRes)
	}

	// create_project ensures Studio, picks preview template, carries caller bearer.
	createRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "create_project",
		Arguments: map[string]any{
			"name":        "todo-app",
			"displayName": "Todo App",
			"prompt":      "Make a simple todo app",
		},
	})
	if err != nil || createRes.IsError {
		t.Fatalf("create_project failed: err=%v res=%+v", err, createRes)
	}
	mu.Lock()
	if !studioExists {
		t.Errorf("expected Studio/studio to be created automatically")
	}
	if lastCreateBody["templateName"] != "nodejs-starter" {
		t.Errorf("expected default preview template nodejs-starter, got %v", lastCreateBody["templateName"])
	}
	if lastAuthHeader != "Bearer token-for-system:serviceaccount:default:agent-ws" {
		t.Errorf("expected caller bearer forwarded, got %q", lastAuthHeader)
	}
	mu.Unlock()
	createSrcs, err := mcpsources.FromMeta(createRes.Meta)
	if err != nil || len(createSrcs) != 1 || createSrcs[0].Object.Group != "apps.ai.railgrid.ai" || createSrcs[0].Object.Resource != "projects" || createSrcs[0].Object.UID != "11111111-2222-3333-4444-555555556666" {
		t.Fatalf("create_project sources = %+v, err=%v", createSrcs, err)
	}

	// select_project_template forwards template and attaches project source.
	selectRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "select_project_template",
		Arguments: map[string]any{
			"project":  "todo-app",
			"template": "simple-webapp",
		},
	})
	if err != nil || selectRes.IsError {
		t.Fatalf("select_project_template failed: err=%v res=%+v", err, selectRes)
	}
	mu.Lock()
	gotTemplateBody := lastSetTemplateBody
	mu.Unlock()
	if gotTemplateBody["template"] != "simple-webapp" {
		t.Fatalf("expected set-template body template=simple-webapp, got %+v", gotTemplateBody)
	}
	selectJSON, _ := json.Marshal(selectRes)
	if !strings.Contains(string(selectJSON), `"project":"todo-app"`) || !strings.Contains(string(selectJSON), `"template":"simple-webapp"`) || !strings.Contains(string(selectJSON), `"components":{"app":"."}`) {
		t.Fatalf("unexpected select_project_template result: %s", selectJSON)
	}
	selectSrcs, err := mcpsources.FromMeta(selectRes.Meta)
	if err != nil || len(selectSrcs) != 1 || selectSrcs[0].Object.UID != "11111111-2222-3333-4444-555555556666" {
		t.Fatalf("select_project_template sources = %+v, err=%v", selectSrcs, err)
	}

	getRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_project",
		Arguments: map[string]any{"project": "todo-app"},
	})
	if err != nil || getRes.IsError {
		t.Fatalf("get_project failed: err=%v res=%+v", err, getRes)
	}
	getSrcs, err := mcpsources.FromMeta(getRes.Meta)
	if err != nil || len(getSrcs) != 1 || getSrcs[0].Object.UID != "11111111-2222-3333-4444-555555556666" {
		t.Fatalf("get_project sources = %+v, err=%v", getSrcs, err)
	}

	// write_file (create) -> edit_file (update existing) -> delete_file
	writeRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "write_file",
		Arguments: map[string]any{
			"project": "todo-app",
			"path":    "src/index.html",
			"content": "<h1>Hello</h1>",
		},
	})
	if err != nil || writeRes.IsError {
		t.Fatalf("write_file failed: err=%v res=%+v", err, writeRes)
	}
	editRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "edit_file",
		Arguments: map[string]any{
			"project":   "todo-app",
			"path":      "src/index.html",
			"oldString": "Hello",
			"newString": "Todo List",
		},
	})
	if err != nil || editRes.IsError {
		t.Fatalf("edit_file failed: err=%v res=%+v", err, editRes)
	}
	mu.Lock()
	gotHTML := files["src/index.html"].content
	mu.Unlock()
	if gotHTML != "<h1>Todo List</h1>" {
		t.Fatalf("expected updated content, got %q", gotHTML)
	}
	delRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "delete_file",
		Arguments: map[string]any{
			"project": "todo-app",
			"path":    "src/index.html",
		},
	})
	if err != nil || delRes.IsError || deletedPath != "src/index.html" {
		t.Fatalf("delete_file failed: err=%v res=%+v deleted=%q", err, delRes, deletedPath)
	}

	// Caller RBAC 403 propagates clearly.
	forbRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_project",
		Arguments: map[string]any{"project": "forbidden-proj"},
	})
	if err == nil && (forbRes == nil || !forbRes.IsError) {
		t.Fatalf("expected forbidden-proj error, got err=%v res=%+v", err, forbRes)
	}
}

func TestPickDefaultTemplatePrefersWebAppOverAddon(t *testing.T) {
	kcpStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/clusters/c1")
		switch {
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio":
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps.ai.railgrid.ai/v1alpha1", "kind": "Studio", "metadata": map[string]any{"name": "studio"}})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio/development-template-list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"templates": []map[string]any{
						{"name": "addon", "displayName": "Add-on", "browserPreview": true, "hasScaffold": true},
						{"name": "application", "displayName": "Application", "browserPreview": true, "hasScaffold": true},
						{"name": "simple-webapp", "displayName": "Simple Webapp", "browserPreview": true, "hasScaffold": true},
					},
				},
			})
		case r.Method == http.MethodPost && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio/create-project":
			raw, _ := io.ReadAll(r.Body)
			var env struct {
				Input map[string]any `json:"input"`
			}
			_ = json.Unmarshal(raw, &env)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"name":     env.Input["name"],
					"template": env.Input["templateName"],
					"phase":    "Ready",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer kcpStub.Close()

	session, ctx := connectTestMCP(t, NewHandler(&testCallers{baseURL: kcpStub.URL}), "c1", "alice")
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "create_project",
		Arguments: map[string]any{
			"name":        "meow-mail",
			"displayName": "Meow Mail",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("create_project failed: err=%v res=%+v", err, res)
	}
	resJSON, _ := json.Marshal(res)
	if !strings.Contains(string(resJSON), `"template":"simple-webapp"`) {
		t.Fatalf("expected simple-webapp over addon, got %s", resJSON)
	}
}

func TestExecDevelopmentTool(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotIdem   string
		gotInput  map[string]any
	)
	kcpStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = strings.TrimPrefix(r.URL.Path, "/clusters/c1")
		gotIdem = r.Header.Get("Idempotency-Key")
		raw, _ := io.ReadAll(r.Body)
		var env struct {
			Input map[string]any `json:"input"`
		}
		_ = json.Unmarshal(raw, &env)
		gotInput = env.Input
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": map[string]any{
				"component": "app",
				"state":     "succeeded",
				"exitCode":  0,
				"stdout":    "ok",
			},
		})
	}))
	defer kcpStub.Close()

	session, ctx := connectTestMCP(t, NewHandler(&testCallers{baseURL: kcpStub.URL}), "c1", "alice")
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "exec_development",
		Arguments: map[string]any{
			"project":        "ops-copilot",
			"component":      "app",
			"argv":           []string{"make", "generated"},
			"workdir":        ".",
			"timeoutSeconds": 120,
			"idempotencyKey": "req-42",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("exec_development failed: err=%v res=%+v", err, res)
	}
	if gotMethod != http.MethodPost || gotPath != "/apis/apps.ai.railgrid.ai/v1alpha1/projects/ops-copilot/development-exec" {
		t.Fatalf("unexpected verb request: %s %s", gotMethod, gotPath)
	}
	if gotIdem != "req-42" || gotInput["workdir"] != "." || gotInput["idempotencyKey"] != "req-42" || gotInput["timeoutSeconds"] != float64(120) {
		t.Fatalf("unexpected forwarded header/input: idem=%q input=%+v", gotIdem, gotInput)
	}
	resJSON, _ := json.Marshal(res)
	if !strings.Contains(string(resJSON), `"project":"ops-copilot"`) || !strings.Contains(string(resJSON), `"state":"succeeded"`) {
		t.Fatalf("unexpected tool output: %s", resJSON)
	}
}

// kcp answers a verb it cannot deliver with a bare 502; a tool must say more
// than the number, and leave an error that has a message alone.
func TestVerbHTTPErrorExplainsABareGatewayError(t *testing.T) {
	if got := (&verbHTTPError{status: http.StatusBadGateway}).Error(); !strings.Contains(got, "HTTP 502") || !strings.Contains(got, "could not reach") {
		t.Errorf("bare 502 = %q", got)
	}
	if got := (&verbHTTPError{status: http.StatusBadGateway, message: "sandbox is down"}).Error(); got != "HTTP 502: sandbox is down" {
		t.Errorf("502 with a message = %q", got)
	}
	if got := (&verbHTTPError{status: http.StatusTeapot}).Error(); got != "HTTP 418" {
		t.Errorf("bare 418 = %q", got)
	}
}

func TestMonorepoCreateProjectAndListFilesScope(t *testing.T) {
	var (
		gotCreate map[string]any
		gotScope  string
	)
	kcpStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/clusters/c1")
		switch {
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio":
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps.ai.railgrid.ai/v1alpha1", "kind": "Studio", "metadata": map[string]any{"name": "studio"}})
		case r.Method == http.MethodPost && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio/create-project":
			raw, _ := io.ReadAll(r.Body)
			var env struct {
				Input map[string]any `json:"input"`
			}
			_ = json.Unmarshal(raw, &env)
			gotCreate = env.Input
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"name": "web", "phase": "Ready"}})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/web":
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps.ai.railgrid.ai/v1alpha1", "kind": "Project", "metadata": map[string]any{"name": "web", "uid": "u1"}})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/web/file-list":
			gotScope = r.URL.Query().Get("scope")
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{
				"files": []map[string]any{
					{"path": "apps/web/src/App.tsx", "size": 10, "ownership": "owned"},
					{"path": "apps/api/main.go", "size": 20, "ownership": "sibling", "ownerProject": "api"},
				},
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer kcpStub.Close()

	session, ctx := connectTestMCP(t, NewHandler(&testCallers{baseURL: kcpStub.URL}), "c1", "alice")
	createRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "create_project",
		Arguments: map[string]any{
			"name":                  "web",
			"displayName":           "Web",
			"templateName":          "simple-webapp",
			"existingRepositoryRef": "acme-mono",
			"branch":                "main",
			"path":                  "apps/web",
			"includePaths":          []string{"pnpm-lock.yaml", "packages/ui/**"},
		},
	})
	if err != nil || createRes.IsError {
		t.Fatalf("create_project failed: err=%v res=%+v", err, createRes)
	}
	if gotCreate["existingRepositoryRef"] != "acme-mono" || gotCreate["branch"] != "main" || gotCreate["path"] != "apps/web" {
		t.Fatalf("unexpected monorepo create payload: %+v", gotCreate)
	}
	listRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "list_files",
		Arguments: map[string]any{
			"project": "web",
			"scope":   "workspace",
		},
	})
	if err != nil || listRes.IsError {
		t.Fatalf("list_files failed: err=%v res=%+v", err, listRes)
	}
	if gotScope != "workspace" {
		t.Fatalf("expected scope=workspace query, got %q", gotScope)
	}
	raw, _ := json.Marshal(listRes)
	if !strings.Contains(string(raw), `"ownerProject":"api"`) {
		t.Fatalf("expected ownerProject preserved in list_files result: %s", raw)
	}
}

func TestConflictDetailsEnvelopeFromVerbsWriteErrorAndListProjectsFields(t *testing.T) {
	var lastCreateBody map[string]any
	kcpStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/clusters/c1")
		switch {
		case r.Method == http.MethodPut && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/web/files-content":
			call := verbs.Call{Request: virtualworkspace.Request{Resource: verbs.ProjectsResource, Name: "web", Verb: "files-content"}}
			err := verbs.Errorf(http.StatusConflict, "OwnedBySiblingProject", "path belongs to sibling").
				WithConflict(&verbs.Conflict{
					Code:         "OwnedBySiblingProject",
					Path:         "apps/api/main.go",
					OwnerProject: "api",
				})
			verbs.WriteError(w, r, call, err)
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps.ai.railgrid.ai/v1alpha1", "kind": "Studio", "metadata": map[string]any{"name": "studio"}})
		case r.Method == http.MethodPost && p == "/apis/apps.ai.railgrid.ai/v1alpha1/studios/studio/create-project":
			raw, _ := io.ReadAll(r.Body)
			var env struct {
				Input map[string]any `json:"input"`
			}
			_ = json.Unmarshal(raw, &env)
			lastCreateBody = env.Input
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"name": "imported", "phase": "Ready"}})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "apps.ai.railgrid.ai/v1alpha1",
				"kind":       "ProjectList",
				"items": []map[string]any{{
					"apiVersion": "apps.ai.railgrid.ai/v1alpha1",
					"kind":       "Project",
					"metadata":   map[string]any{"name": "web", "uid": "u1"},
					"spec": map[string]any{
						"displayName":        "Web",
						"sourceWorkspaceRef": "sws-mono-main",
						"repository": map[string]any{
							"repositoryRef": "mono",
							"path":          "apps/web",
						},
					},
				}},
			})
		case r.Method == http.MethodGet && p == "/apis/apps.ai.railgrid.ai/v1alpha1/projects/imported":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps.ai.railgrid.ai/v1alpha1", "kind": "Project", "metadata": map[string]any{"name": "imported", "uid": "u2"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer kcpStub.Close()

	// Verify real verbs.WriteError envelope (error.details.conflict) is parsed into ownerProject=...
	cfg := &rest.Config{Host: kcpStub.URL + "/clusters/c1"}
	err := callVerbJSON(t.Context(), cfg, kcpStub.Client(), http.MethodPut, "projects", "web", "files-content", nil, nil, map[string]any{"content": "x"}, nil)
	if err == nil || !strings.Contains(err.Error(), "ownerProject=api") {
		t.Fatalf("expected ownerProject=api from real verbs.WriteError envelope, got: %v", err)
	}

	// Verify create_project with existingRepositoryRef does NOT force pickDefaultTemplate, and list_projects includes repo/path/sws fields.
	session, ctx := connectTestMCP(t, NewHandler(&testCallers{baseURL: kcpStub.URL}), "c1", "alice")
	createRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "create_project",
		Arguments: map[string]any{
			"name":                  "imported",
			"displayName":           "Imported",
			"existingRepositoryRef": "mono",
			"path":                  "apps/imported",
		},
	})
	if err != nil || createRes.IsError {
		t.Fatalf("create_project import failed: err=%v res=%+v", err, createRes)
	}
	if _, forced := lastCreateBody["templateName"]; forced {
		t.Fatalf("expected no forced templateName when importing, got payload: %+v", lastCreateBody)
	}

	listRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_projects"})
	if err != nil || listRes.IsError {
		t.Fatalf("list_projects failed: err=%v res=%+v", err, listRes)
	}
	raw, _ := json.Marshal(listRes)
	for _, want := range []string{`"repositoryRef":"mono"`, `"path":"apps/web"`, `"sourceWorkspaceRef":"sws-mono-main"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("list_projects output missing %s: %s", want, raw)
		}
	}
}
