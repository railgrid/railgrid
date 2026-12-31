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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// GitHubMCPEndpoint is GitHub's hosted MCP server, which a github
// connection without a URL reaches.
const GitHubMCPEndpoint = "https://api.githubcopilot.com/mcp"

// ConnectionGitHub is a Source of the tools of a ToolConnection of type
// github: GitHub's MCP server (spec.url, else GitHubMCPEndpoint), using the
// connection's bearer or OAuth credential and custom headers.
func ConnectionGitHub(w Workspace, connection string, httpClient *http.Client) Source {
	return ConnectionGitHubWithSpill(w, connection, httpClient, nil, false)
}

// ConnectionGitHubWithSpill is ConnectionGitHub with an optional OutputSpiller
// for oversized text results and deferrable tool-loading flag.
func ConnectionGitHubWithSpill(w Workspace, connection string, httpClient *http.Client, spill OutputSpiller, deferrable bool) Source {
	return SourceFunc(func(ctx context.Context, turn TurnInfo) (Set, error) {
		resolved, err := w.ResolveConnection(ctx, connection, aiv1alpha1.ToolConnectionGitHub, turn.Actor)
		if err != nil {
			return Set{}, err
		}
		endpoint := strings.TrimSpace(resolved.Conn.Spec.URL)
		if endpoint == "" {
			endpoint = GitHubMCPEndpoint
		}
		client := httpClient
		if client == nil {
			client = guardedStreamClient(true)
		}
		return MCP{
			Prefix:      connection,
			Endpoint:    endpoint,
			Token:       staticToken(resolved.Token),
			Headers:     resolved.Headers,
			OAuth:       resolved.Conn.Spec.IsOAuth(),
			HTTPClient:  client,
			SpillOutput: spill,
			Deferrable:  deferrable,
		}.Open(ctx, turn)
	})
}

// httpResultMax bounds what an http connection's call hands the model; a
// longer body is cut, and the cut is said.
const httpResultMax = 64 << 10

// ConnectionHTTP is a Source of the tools of a ToolConnection of type http:
// an HTTP API at spec.url, called with the token in its Secret as a bearer.
//
//	<connection>__get      GET a path under the URL: a read
//	<connection>__request  POST, PUT, PATCH or DELETE one: a write, which
//	                       asks for approval under DefaultApprover
//
// The model names a path, never a host: a request that would leave the
// connection's URL is refused. The URL is the connection owner's choice, so
// it may be a private address, as a self-hosted web search may; link-local,
// where cloud metadata lives, is refused. httpClient replaces the guarded
// client, for tests.
func ConnectionHTTP(w Workspace, connection string, httpClient *http.Client) Source {
	return SourceFunc(func(ctx context.Context, turn TurnInfo) (Set, error) {
		resolved, err := w.ResolveConnection(ctx, connection, aiv1alpha1.ToolConnectionHTTP, turn.Actor)
		if err != nil {
			return Set{}, err
		}
		conn := resolved.Conn
		base, err := url.Parse(strings.TrimSpace(conn.Spec.URL))
		if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
			return Set{}, fmt.Errorf("http connection %q has no absolute http(s) URL", connection)
		}
		if httpClient == nil {
			httpClient = guardedClient(true)
		}
		api := httpAPI{base: base, credential: resolved.Token, headers: resolved.Headers, client: httpClient}
		prefix := sanitize(connection)
		about := conn.Spec.DisplayName
		if about == "" {
			about = connection
		}
		return Set{Tools: []Tool{{
			Name:        clipName(prefix + "__get"),
			Description: fmt.Sprintf("GET a path of the %s HTTP API (%s) and return the status and body.", about, base.String()),
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"path":{"type":"string","description":"path under the API's URL, e.g. /items/1"},` +
				`"query":{"type":"object","additionalProperties":{"type":"string"},"description":"query parameters"}},"required":["path"]}`),
			Effect:   assistant.ToolRead,
			Approval: ApprovalOnRequest,
			Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args httpArgs
				if err := json.Unmarshal(raw, &args); err != nil {
					return "", fmt.Errorf("arguments: %w", err)
				}
				args.Method = http.MethodGet
				return api.do(ctx, args)
			},
		}, {
			Name:        clipName(prefix + "__request"),
			Description: fmt.Sprintf("Send a POST, PUT, PATCH or DELETE to a path of the %s HTTP API (%s), with a JSON body, and return the status and body.", about, base.String()),
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"method":{"type":"string","enum":["POST","PUT","PATCH","DELETE"]},` +
				`"path":{"type":"string","description":"path under the API's URL"},` +
				`"query":{"type":"object","additionalProperties":{"type":"string"},"description":"query parameters"},` +
				`"body":{"description":"JSON body"}},"required":["method","path"]}`),
			Effect:   assistant.ToolWrite,
			Approval: ApprovalOnRequest,
			Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args httpArgs
				if err := json.Unmarshal(raw, &args); err != nil {
					return "", fmt.Errorf("arguments: %w", err)
				}
				switch args.Method = strings.ToUpper(strings.TrimSpace(args.Method)); args.Method {
				case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				default:
					return "", errors.New("method is POST, PUT, PATCH or DELETE; read with the get tool")
				}
				return api.do(ctx, args)
			},
		}}}, nil
	})
}

type httpArgs struct {
	Method string            `json:"method"`
	Path   string            `json:"path"`
	Query  map[string]string `json:"query"`
	Body   json.RawMessage   `json:"body"`
}

type httpAPI struct {
	base       *url.URL
	credential string
	headers    http.Header
	client     *http.Client
}

// target is path under the base URL, or an error when it would leave it.
func (a httpAPI) target(path string, query map[string]string) (*url.URL, error) {
	path = strings.TrimSpace(path)
	if path == "" || strings.Contains(path, "://") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "?#") {
		return nil, errors.New("path must be a path under the API's URL, without a host, query or fragment (use query)")
	}
	ref, err := url.Parse(strings.TrimLeft(path, "/"))
	if err != nil {
		return nil, fmt.Errorf("path: %w", err)
	}
	base := *a.base
	if !strings.HasSuffix(base.Path, "/") {
		base.Path += "/"
	}
	u := base.ResolveReference(ref)
	if u.Scheme != base.Scheme || u.Host != base.Host || !strings.HasPrefix(u.Path, base.Path) {
		return nil, errors.New("path leaves the API's URL")
	}
	q := u.Query()
	for k, v := range query {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u, nil
}

func (a httpAPI) do(ctx context.Context, args httpArgs) (string, error) {
	u, err := a.target(args.Path, args.Query)
	if err != nil {
		return "", err
	}
	var body io.Reader
	if len(bytes.TrimSpace(args.Body)) > 0 && args.Method != http.MethodGet {
		if !json.Valid(args.Body) {
			return "", errors.New("body is not JSON")
		}
		body = bytes.NewReader(args.Body)
	}
	req, err := http.NewRequestWithContext(ctx, args.Method, u.String(), body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json, text/*;q=0.9, */*;q=0.1")
	req.Header.Set("User-Agent", "railgrid-assistant/1 (+https://github.com/railgrid/railgrid)")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vals := range a.headers {
		if aiv1alpha1.IsForbiddenHeader(k) {
			continue
		}
		for i, v := range vals {
			if i == 0 {
				req.Header.Set(k, v)
			} else {
				req.Header.Add(k, v)
			}
		}
	}
	if a.credential != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+a.credential)
	}
	// A redirect could take the bearer off the API's host; it is answered,
	// not followed.
	client := *a.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, httpResultMax+1))
	if err != nil {
		return "", err
	}
	text := string(raw)
	if len(raw) > httpResultMax {
		text = string(raw[:httpResultMax]) + fmt.Sprintf("\n[cut: the body is longer than %d bytes]", httpResultMax)
	}
	out := fmt.Sprintf("HTTP %d %s %s", resp.StatusCode, args.Method, u.Path)
	if loc := resp.Header.Get("Location"); loc != "" {
		out += "\nLocation: " + loc
	}
	return out + "\n\n" + text, nil
}
