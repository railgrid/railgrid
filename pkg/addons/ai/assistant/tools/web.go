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

package tools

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

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/netguard"
)

const (
	fetchMaxBody = 1 << 20
	// fetchDefaultChars answers a question from a page without the page
	// taking over the context; fetchMaxChars is what a call may raise it to.
	fetchDefaultChars = 12000
	fetchMaxChars     = 64 << 10
	braveSearchURL    = "https://api.search.brave.com/res/v1/web/search"
	searchResults     = 5
)

// Web is a Source of web_fetch and, when Search names a ToolConnection of
// type websearch, web_search.
//
// The two reach different destinations at different trust. web_fetch goes
// where the model says, so it reaches public addresses only: a prompt
// injection must not make the add-on probe its own network. web_search goes
// where the connection's owner configured, a self-hosted search included, so
// it may reach private addresses. Link-local, where cloud metadata lives, is
// refused to both.
type Web struct {
	// Workspace checks and reads the search connection.
	Workspace Workspace
	// Search is the websearch ToolConnection, "" for fetch only. One with a
	// URL is a SearXNG instance; one without is the Brave API with the key
	// in its Secret.
	Search string
	// FetchClient and SearchClient replace the guarded clients, for tests.
	FetchClient, SearchClient *http.Client
	// Shared is the workspace's own SearXNG, searched when Search names no
	// connection: the platform's search, which every turn has without a
	// grant. nil is none.
	Shared *SharedSearch
}

// SharedSearch is a SearXNG endpoint and the client that reaches it, with
// its own credential: the platform's, not a connection's.
type SharedSearch struct {
	Endpoint string
	Client   *http.Client
}

func (w Web) Open(ctx context.Context, _ TurnInfo) (Set, error) {
	fetchClient := w.FetchClient
	if fetchClient == nil {
		fetchClient = guardedClient(false)
	}
	set := Set{Tools: []Tool{{
		Name:        "web_fetch",
		Description: "Fetch a public web page over HTTP(S) and return its readable text, cut to maxChars. Private and internal addresses are refused.",
		Schema: json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{`+
			`"url":{"type":"string","description":"absolute http(s) URL"},`+
			`"maxChars":{"type":"integer","description":"how much text to return, default %d, at most %d"}},"required":["url"]}`,
			fetchDefaultChars, fetchMaxChars)),
		Effect:   assistant.ToolRead,
		Approval: ApprovalNever,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				URL      string `json:"url"`
				MaxChars int    `json:"maxChars"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
			return fetch(ctx, fetchClient, args.URL, args.MaxChars)
		},
	}}}
	if w.Search == "" {
		if w.Shared != nil && w.Shared.Client != nil && w.Shared.Endpoint != "" {
			set.Tools = append(set.Tools, searchTool(w.Shared.Client, w.Shared.Endpoint, ""))
		}
		return set, nil
	}
	resolved, err := w.Workspace.ResolveConnection(ctx, w.Search, aiv1alpha1.ToolConnectionWebSearch, "")
	if err != nil {
		return Set{}, err
	}
	conn, credential := resolved.Conn, resolved.Token
	searchClient := w.SearchClient
	if searchClient == nil {
		searchClient = guardedClient(true)
	}
	endpoint := strings.TrimSpace(conn.Spec.URL)
	if endpoint == "" && credential == "" {
		return Set{}, fmt.Errorf("websearch connection %q has neither a URL nor a key", w.Search)
	}
	set.Tools = append(set.Tools, searchTool(searchClient, endpoint, credential))
	return set, nil
}

// searchTool is web_search against endpoint (SearXNG) or, without one, the
// Brave API with credential.
func searchTool(searchClient *http.Client, endpoint, credential string) Tool {
	return Tool{
		Name:        "web_search",
		Description: "Search the web and return the top results: title, URL and snippet. Read a result in full with web_fetch.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"search query"}},"required":["query"]}`),
		Effect:      assistant.ToolRead,
		Approval:    ApprovalNever,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
			return search(ctx, searchClient, endpoint, credential, args.Query)
		},
	}
}

// guardedClient dials public addresses only, or private ones too; never
// link-local or cloud metadata. The resolved address is checked, which is what
// defeats DNS rebinding.
func guardedClient(allowPrivate bool) *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			DialContext: netguard.Dialer(10*time.Second, allowPrivate).DialContext,
		},
	}
}

// guardedStreamClient is like guardedClient without an overall request Timeout,
// safe for long-lived streaming MCP connections while still blocking metadata/SSRF.
func guardedStreamClient(allowPrivate bool) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext:       netguard.Dialer(10*time.Second, allowPrivate).DialContext,
			IdleConnTimeout:   30 * time.Second,
			MaxIdleConns:      32,
			ForceAttemptHTTP2: true,
		},
	}
}

func fetch(ctx context.Context, client *http.Client, raw string, maxChars int) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("url must be an absolute http(s) URL")
	}
	switch {
	case maxChars <= 0:
		maxChars = fetchDefaultChars
	case maxChars > fetchMaxChars:
		maxChars = fetchMaxChars
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "railgrid-assistant/1 (+https://github.com/railgrid/railgrid)")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	final := u.String()
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, fetchMaxBody))
	if err != nil {
		return "", err
	}
	text := string(body)
	if strings.Contains(resp.Header.Get("Content-Type"), "html") {
		text = htmlText(text)
	}
	return fmt.Sprintf("HTTP %d %s\n\n%s", resp.StatusCode, final, clip(text, maxChars)), nil
}

var (
	scripts = regexp.MustCompile(`(?is)<(script|style|noscript)[^>]*>.*?</(script|style|noscript)>`)
	tags    = regexp.MustCompile(`(?s)<[^>]*>`)
	blanks  = regexp.MustCompile(`\n{3,}`)
)

// htmlText is a crude readability pass: enough for a model to read an
// article.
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

type searchHit struct{ title, url, snippet string }

// search asks SearXNG at endpoint, or Brave when there is none.
func search(ctx context.Context, client *http.Client, endpoint, credential, query string) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", errors.New("query is required")
	}
	var req *http.Request
	var err error
	if endpoint != "" {
		endpoint = strings.TrimRight(endpoint, "/")
		if !strings.HasSuffix(endpoint, "/search") {
			endpoint += "/search"
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?format=json&q="+url.QueryEscape(query), nil)
		if err == nil && credential != "" {
			req.Header.Set("Authorization", "Bearer "+credential)
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, braveSearchURL+"?count=5&q="+url.QueryEscape(query), nil)
		if err == nil {
			req.Header.Set("X-Subscription-Token", credential)
		}
	}
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("search HTTP %d: %s", resp.StatusCode, clip(string(raw), 300))
	}
	var parsed struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("decoding search results: %w", err)
	}
	var hits []searchHit
	for _, r := range parsed.Results {
		hits = append(hits, searchHit{r.Title, r.URL, r.Content})
	}
	for _, r := range parsed.Web.Results {
		hits = append(hits, searchHit{r.Title, r.URL, r.Description})
	}
	if len(hits) == 0 {
		return "no results", nil
	}
	var b strings.Builder
	for i, h := range hits[:min(len(hits), searchResults)] {
		fmt.Fprintf(&b, "%d. %s\n   %s\n   %s\n", i+1, h.title, h.url, clip(htmlText(h.snippet), 300))
	}
	return b.String(), nil
}
