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

package webtools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func toolsOf(t *testing.T, s tools.Source) map[string]tools.Tool {
	t.Helper()
	set, err := s.Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]tools.Tool{}
	for _, tool := range set.Tools {
		if err := tool.Validate(); err != nil {
			t.Fatal(err)
		}
		if !json.Valid(tool.SchemaOrEmpty()) {
			t.Fatalf("%s schema is not JSON", tool.Name)
		}
		out[tool.Name] = tool
	}
	return out
}

// fakeSearch is the search Instance's proxy verb.
func fakeSearch(t *testing.T, status int, body string, seen *string) *rest.Config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-search/proxy/search" {
			http.NotFound(w, r)
			return
		}
		*seen = r.URL.RawQuery
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &rest.Config{Host: srv.URL}
}

func TestWebSearch(t *testing.T) {
	var query string
	var results []string
	for i := range 7 {
		results = append(results, `{"title":"T`+string(rune('0'+i))+`","url":"https://e.example/`+string(rune('0'+i))+`","content":"<b>snippet</b>"}`)
	}
	config := fakeSearch(t, 200, `{"results":[`+strings.Join(results, ",")+`]}`, &query)
	tool := toolsOf(t, Search(func(context.Context) (*rest.Config, error) { return config, nil }))[ToolWebSearch]
	if tool.Effect != assistant.ToolRead || tool.Approval != tools.ApprovalNever {
		t.Fatalf("effect %s approval %s", tool.Effect, tool.Approval)
	}
	out, err := tool.Exec(context.Background(), json.RawMessage(`{"query":"kcp workspaces"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query, "format=json") || !strings.Contains(query, "q=kcp+workspaces") {
		t.Errorf("query = %q", query)
	}
	if !strings.Contains(out, "1. T0") || strings.Contains(out, "6. ") || strings.Contains(out, "<b>") {
		t.Errorf("results = %q", out)
	}
	if _, err := tool.Exec(context.Background(), json.RawMessage(`{"query":" "}`)); err == nil {
		t.Error("empty query accepted")
	}
}

func TestWebSearchErrors(t *testing.T) {
	var query string
	for status, want := range map[int]string{404: "not ready yet", 502: "HTTP 502"} {
		config := fakeSearch(t, status, "upstream", &query)
		tool := toolsOf(t, Search(func(context.Context) (*rest.Config, error) { return config, nil }))[ToolWebSearch]
		if _, err := tool.Exec(context.Background(), json.RawMessage(`{"query":"x"}`)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d: err = %v", status, err)
		}
	}
	config := fakeSearch(t, 200, `{"results":[]}`, &query)
	tool := toolsOf(t, Search(func(context.Context) (*rest.Config, error) { return config, nil }))[ToolWebSearch]
	if out, err := tool.Exec(context.Background(), json.RawMessage(`{"query":"x"}`)); err != nil || out != "no results" {
		t.Errorf("empty = %q, %v", out, err)
	}
	if _, err := Search(nil).Open(context.Background(), tools.TurnInfo{}); err == nil {
		t.Error("a search without a config opened")
	}
}

// fakeWorkingCopy is a working copy in a temporary directory.
type fakeWorkingCopy struct {
	files *workspace.FileStore
	scope workspace.Scope
	reads map[string]string
}

func newWorkingCopy(t *testing.T) *fakeWorkingCopy {
	files := workspace.NewFileStore(t.TempDir())
	files.SetLedger(workspace.NewMemoryLedger())
	return &fakeWorkingCopy{files: files, scope: workspace.Scope{Cluster: "c", ProjectName: "demo", ProjectUID: "uid"}, reads: map[string]string{}}
}

func (w *fakeWorkingCopy) options(attachments map[string][]byte) BinaryOptions {
	return BinaryOptions{
		Put: func(ctx context.Context, opts workspace.PutOptions) (workspace.MutationResult, error) {
			return w.files.PutFile(ctx, w.scope, opts)
		},
		ConfirmRead: func(_ context.Context, path, expected string) (string, error) {
			if w.reads[path] != expected {
				return "", errors.New("read the complete current file before replacing it")
			}
			return expected, nil
		},
		Attachment: func(_ context.Context, id string) (assistant.Attachment, []byte, error) {
			data, ok := attachments[id]
			if !ok {
				return assistant.Attachment{}, nil, errors.New("not found")
			}
			sum := sha256.Sum256(data)
			return assistant.Attachment{ID: id, MediaType: "model/gltf-binary", Size: int64(len(data)), SHA256: "sha256:" + hex.EncodeToString(sum[:])}, data, nil
		},
	}
}

func TestBinaryToolsAreWrites(t *testing.T) {
	w := newWorkingCopy(t)
	byName := toolsOf(t, Binary(w.options(nil)))
	for _, name := range []string{ToolImportAttachment, ToolDownloadFile} {
		tool := byName[name]
		if tool.Effect != assistant.ToolWrite || tool.Approval != tools.ApprovalOnRequest {
			t.Errorf("%s effect %s approval %s", name, tool.Effect, tool.Approval)
		}
		if !strings.Contains(string(tool.Schema), "expectedVersion") || !strings.Contains(tool.Description, "expectedVersion") {
			t.Errorf("%s does not describe a versioned overwrite", name)
		}
	}
	if _, err := Binary(BinaryOptions{}).Open(context.Background(), tools.TurnInfo{}); err == nil {
		t.Error("binary tools without a working copy opened")
	}
}

func TestImportAttachment(t *testing.T) {
	w := newWorkingCopy(t)
	glb := []byte("glTF\x00\x01\x02binary")
	tool := toolsOf(t, Binary(w.options(map[string][]byte{"att-1": glb})))[ToolImportAttachment]
	out, err := tool.Exec(context.Background(), json.RawMessage(`{"attachmentID":"att-1","path":"public/assets/jeep.glb"}`))
	if err != nil {
		t.Fatal(err)
	}
	var result PlacementResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Operation != ToolImportAttachment || result.Path != "public/assets/jeep.glb" || result.AttachmentID != "att-1" || result.Diff != "" || len(result.SHA256) != 64 {
		t.Fatalf("result = %+v", result)
	}
	// The path exists now: a second import needs a versioned overwrite.
	_, err = tool.Exec(context.Background(), json.RawMessage(`{"attachmentID":"att-1","path":"public/assets/jeep.glb"}`))
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing path err = %v", err)
	}
	if _, err := tool.Exec(context.Background(), json.RawMessage(`{"attachmentID":"att-1","path":"public/assets/jeep.glb","overwrite":true}`)); err == nil {
		t.Fatal("overwrite without expectedVersion accepted")
	}
	if _, err := tool.Exec(context.Background(), json.RawMessage(`{"attachmentID":"att-1","path":"x.glb","expectedVersion":"v"}`)); err == nil {
		t.Fatal("expectedVersion without overwrite accepted")
	}
	if _, err := tool.Exec(context.Background(), json.RawMessage(`{"attachmentID":"att-1","path":"public/assets/jeep.glb","overwrite":true,"expectedVersion":"unread"}`)); err == nil {
		t.Fatal("overwrite of an unread version accepted")
	}
	w.reads["public/assets/jeep.glb"] = result.Version
	if _, err := tool.Exec(context.Background(), json.RawMessage(`{"attachmentID":"att-1","path":"public/assets/jeep.glb","overwrite":true,"expectedVersion":"`+result.Version+`"}`)); err != nil {
		t.Fatalf("read overwrite: %v", err)
	}
	if _, err := tool.Exec(context.Background(), json.RawMessage(`{"attachmentID":"missing","path":"a.bin"}`)); err == nil {
		t.Fatal("a missing attachment was placed")
	}
}

func TestAttachmentBytesMustMatchTheReceipt(t *testing.T) {
	data := []byte("abc")
	sum := sha256.Sum256(data)
	receipt := assistant.Attachment{ID: "a", Size: 3, SHA256: hex.EncodeToString(sum[:])}
	if err := validateAttachment(receipt, data); err != nil {
		t.Fatal(err)
	}
	if err := validateAttachment(receipt, []byte("abd")); err == nil {
		t.Error("changed bytes accepted")
	}
	receipt.Size = 4
	if err := validateAttachment(receipt, data); err == nil {
		t.Error("wrong size accepted")
	}
}

func TestDownloadFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/model.glb":
			w.Header().Set("Content-Type", "model/gltf-binary")
			_, _ = w.Write([]byte("glTF\x00binary"))
		case "/page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html></html>"))
		case "/empty":
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	w := newWorkingCopy(t)
	opts := w.options(nil)
	opts.Client = srv.Client()
	tool := toolsOf(t, Binary(opts))[ToolDownloadFile]
	out, err := tool.Exec(context.Background(), json.RawMessage(`{"url":"`+srv.URL+`/model.glb","path":"public/model.glb"}`))
	if err != nil {
		t.Fatal(err)
	}
	var result PlacementResult
	_ = json.Unmarshal([]byte(out), &result)
	if result.Operation != ToolDownloadFile || result.ContentType != "model/gltf-binary" || result.URL != srv.URL+"/model.glb" || !result.Binary {
		t.Fatalf("result = %+v", result)
	}
	for path, want := range map[string]string{"/page": "web page", "/empty": "empty", "/missing": "HTTP 404"} {
		if _, err := tool.Exec(context.Background(), json.RawMessage(`{"url":"`+srv.URL+path+`","path":"public/x.bin"}`)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", path, err)
		}
	}
	for _, bad := range []string{`ftp://x/y`, `https://user:pw@example.com/x`} {
		if _, err := tool.Exec(context.Background(), json.RawMessage(`{"url":"`+bad+`","path":"a.bin"}`)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestDownloadClientRefusesNonPublicAddresses(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "::1", "fc00::1", "64:ff9b::1"} {
		if !nonPublic(net.ParseIP(ip)) {
			t.Errorf("%s counted public", ip)
		}
	}
	if nonPublic(net.ParseIP("93.184.216.34")) {
		t.Error("a public address refused")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) }))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := fetchFile(ctx, downloadClient(), srv.URL+"/x.bin", "x.bin"); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("loopback err = %v", err)
	}
}

func TestResearchRequested(t *testing.T) {
	for text, want := range map[string]bool{
		"do some research on tinder ux": true, "deep-research this market": true, "RESEARCH: swipe patterns": true,
		"do a deep reseach on docs page again": true, "resarch the competitors": true, "deep researhc please": true,
		"run a few researches on pricing": true, "investgate what competitors charge": true, "open an investigation into onboarding patterns": true,
		"Deep-Dive: kcp vs vcluster": true, "deepdive into oauth device flow": true, "dig deeper on the pricing page": true,
		"competitive landscape scan for MCP gateways": true, "lit review on retrieval eval": true, "find out more about agentgateway": true,
		"fact-check these deck claims": true, "get some background on kcp": true, "gather sources for the pricing slide": true,
		"I was researching this earlier": false, "ask the researcher agent": false, "we researched it last week": false,
		"I am investigating the failing test": false, "look into the login bug": false, "find out why the build fails": false,
		"dive into the code": false, "search the docs": false, "": false,
	} {
		if got := ResearchRequested(text); got != want {
			t.Errorf("ResearchRequested(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestResearchCapability(t *testing.T) {
	agents := `{"agents":[{"name":"researcher","phase":"Ready"},{"name":"paused","phase":"Suspended"},{"name":"flagged","suspendedReason":"budget"},{"name":"fresh"},{"name":" "}]}`
	open := func(message string, list func(context.Context, tools.TurnInfo) (string, error)) tools.Set {
		set, err := Research(ResearchOptions{
			LatestUserMessage: func(context.Context, tools.TurnInfo) (string, error) { return message, nil },
			ListAgents:        list,
		}).Open(context.Background(), tools.TurnInfo{})
		if err != nil {
			t.Fatal(err)
		}
		return set
	}
	set := open("research the best auth libraries", func(context.Context, tools.TurnInfo) (string, error) { return agents, nil })
	if len(set.Tools) != 0 || len(set.Instructions) != 1 || !strings.Contains(set.Instructions[0], "researcher, fresh.") || !strings.Contains(set.Instructions[0], ToolRunAgent) {
		t.Fatalf("set = %+v", set)
	}
	listed := false
	if set := open("fix the login bug", func(context.Context, tools.TurnInfo) (string, error) { listed = true; return agents, nil }); len(set.Instructions) != 0 || listed {
		t.Fatal("a non-research message activated it")
	}
	if set := open("research x", func(context.Context, tools.TurnInfo) (string, error) { return "", errors.New("no agents tools") }); len(set.Instructions) != 0 {
		t.Fatal("unavailable agents activated it")
	}
	if set := open("research x", func(context.Context, tools.TurnInfo) (string, error) { return `{"agents":[]}`, nil }); len(set.Instructions) != 0 {
		t.Fatal("no agents activated it")
	}
}

func TestMCPCallTimeout(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
		want time.Duration
	}{
		{ToolRunAgent, map[string]any{"wait": float64(120)}, 150 * time.Second},
		{ToolGetRun, map[string]any{"wait": float64(300)}, 330 * time.Second},
		{ToolRunAgent, map[string]any{"wait": float64(10)}, 2 * time.Minute},
		{ToolRunAgent, map[string]any{}, 2 * time.Minute},
		{ToolGetRun, map[string]any{"wait": float64(100000)}, 6 * time.Minute},
		{"infrastructure__provision", map[string]any{"wait": float64(300)}, 2 * time.Minute},
		{ToolRunAgent, map[string]any{"wait": "300"}, 2 * time.Minute},
		{ToolRunAgent, map[string]any{"wait": json.Number("200")}, 230 * time.Second},
	} {
		if got := MCPCallTimeout(tc.tool, tc.args); got != tc.want {
			t.Errorf("%s %v: %v, want %v", tc.tool, tc.args, got, tc.want)
		}
	}
}
