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

// Package webtools is the App Studio assistant's reach beyond the project:
// web search through the Studio's own search Instance, placing a binary file
// the person attached or the web has into the working copy, and the research
// delegation capability that points the model at the workspace's agents.
//
// web_fetch is the shared tools.Web's, opened with no Search: this package
// does not fork it. What web_search is here is the Studio's: the SearXNG
// Instance apps-search, reached through the infrastructure add-on's proxy
// verb as the add-on, with no URL and no credential of its own.
//
// # Sources and what they need injected
//
//   - Search(config): web_search (read). config is the add-on's client
//     config for the turn's workspace, the one its multicluster manager
//     hands out (its export's virtual workspace, addressed at the
//     workspace), which sdk/verbcall calls the proxy verb on.
//   - Binary(BinaryOptions): import_attachment and download_file (writes,
//     on_request). Put writes the working copy in the turn's scope, marking
//     the path for commit and sync the way every file tool does;
//     ConfirmRead is the read-before-write check an overwrite needs, and
//     answers the version it observed; Attachment reads an attachment's
//     receipt and bytes, bounded by the attachment store.
//   - Research(ResearchOptions): no tools, an instruction when the latest
//     user message asks for research and the workspace has active agents.
//     LatestUserMessage reads the turn's message (steering included);
//     ListAgents is the agents add-on's list_agents result, an error when
//     its run tools are not available to this turn.
//
// # Provenance
//
// Ported from providers/app-studio/api: assistant_web_tools.go (web_search;
// its web_fetch is tools.Web's), assistant_binary_tools.go and
// assistant_research_capability.go. Changed: the search backend is the
// Studio's named Instance rather than one looked up per call; the binary
// tools no longer refuse while a per-run coding sandbox is active, since v2
// has none; the research activation reads the turn through injected
// functions instead of the run request, and MCPCallTimeout is exported for
// whoever carries the agents tools' calls. Not ported: the web_fetch copy
// and its stricter dial guard (carrier-grade NAT, benchmarking and NAT64
// ranges, which tools.Web does not refuse).
package webtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

const (
	// ToolWebSearch is the search tool's name.
	ToolWebSearch = "web_search"
	// searchResults bounds what reaches the model: it follows up with
	// web_fetch on what looks relevant, so a long list only burns context.
	searchResults = 5
	searchTimeout = 20 * time.Second
	// searchMaxBody bounds the search answer read.
	searchMaxBody = 200 * 1024
)

// instancesGVR is the infrastructure Instances the Studio's services are.
var instancesGVR = schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"}

// Search is a Source of web_search over the Studio's search Instance.
func Search(config func(ctx context.Context) (*rest.Config, error)) tools.Source {
	return tools.SourceFunc(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		if config == nil {
			return tools.Set{}, errors.New("web search needs the workspace's client config")
		}
		return tools.Set{Tools: []tools.Tool{{
			Name:        ToolWebSearch,
			Description: "Search the web and return the top results (title, URL, snippet). Follow up with web_fetch to read one in full. Backed by the workspace's shared private search instance.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","minLength":1,"description":"Search query."}},"required":["query"],"additionalProperties":false}`),
			Effect:      assistant.ToolRead,
			Approval:    tools.ApprovalNever,
			Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct {
					Query string `json:"query"`
				}
				if err := json.Unmarshal(raw, &args); err != nil {
					return "", fmt.Errorf("arguments: %w", err)
				}
				cfg, err := config(ctx)
				if err != nil {
					return "", err
				}
				return search(ctx, cfg, args.Query)
			},
		}}}, nil
	})
}

// search asks the Studio's SearXNG Instance through the proxy verb.
func search(ctx context.Context, config *rest.Config, query string) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", errors.New("query is required")
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	resp, err := verbcall.Do(ctx, config, instancesGVR, appsv1alpha1.SearchInstanceName, "proxy/search",
		verbcall.Request{Query: url.Values{"q": {query}, "format": {"json"}}})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, searchMaxBody))
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict {
		return "", fmt.Errorf("the search backend is not ready yet (HTTP %d); it is provisioned with the workspace's Studio, so retry shortly", resp.StatusCode)
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("search backend HTTP %d: %s", resp.StatusCode, clip(string(body), 300))
	}
	var parsed struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("search backend returned unreadable JSON: %w", err)
	}
	if len(parsed.Results) == 0 {
		return "no results", nil
	}
	var b strings.Builder
	for i, r := range parsed.Results[:min(len(parsed.Results), searchResults)] {
		fmt.Fprintf(&b, "%d. %s\n   %s\n   %s\n", i+1, r.Title, r.URL, clip(htmlText(r.Content), 300))
	}
	return b.String(), nil
}

var (
	scripts = regexp.MustCompile(`(?is)<(script|style|noscript)[^>]*>.*?</(script|style|noscript)>`)
	tags    = regexp.MustCompile(`(?s)<[^>]*>`)
	blanks  = regexp.MustCompile(`\n{3,}`)
)

// htmlText is a crude readability pass over a snippet.
func htmlText(s string) string {
	s = scripts.ReplaceAllString(s, " ")
	s = tags.ReplaceAllString(s, "\n")
	s = strings.NewReplacer("&nbsp;", " ", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'").Replace(s)
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return blanks.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n… (truncated)"
}
