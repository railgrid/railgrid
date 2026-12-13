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

// Package preview captures project card thumbnails from a project's running
// development preview through the workspace's shared Playwright MCP browser
// Instance (apps-browser).
package preview

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

const (
	toolNavigate   = "browser_navigate"
	toolScreenshot = "browser_take_screenshot"
)

var errBrowserUnavailable = errors.New("no shared browser is ready in this workspace")

func endpoint(config *rest.Config) string {
	return strings.TrimSuffix(config.Host, "/") + "/apis/infrastructure.railgrid.ai/v1alpha1/instances/" +
		url.PathEscape(appsv1alpha1.BrowserInstanceName) + "/proxy"
}

type session struct {
	mcp *mcp.ClientSession
}

func connect(ctx context.Context, config *rest.Config) (*session, error) {
	if config == nil {
		return nil, errors.New("preview browser: no client config")
	}
	httpClient, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, fmt.Errorf("preview browser: %w", err)
	}
	// Disable the SDK's default "roots" capability: when roots is advertised,
	// Playwright MCP attempts a roots/list server->client call on the first tool
	// invocation, which stalls indefinitely when DisableStandaloneSSE is set.
	client := mcp.NewClient(&mcp.Implementation{Name: "railgrid-agents", Version: "v1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
	})
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint(config), HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errBrowserUnavailable, err)
	}
	return &session{mcp: cs}, nil
}

func (s *session) close() {
	if s != nil && s.mcp != nil {
		_ = s.mcp.Close()
	}
}

type content struct {
	text    string
	image   []byte
	isError bool
}

func (s *session) call(ctx context.Context, name string, args map[string]any) (content, error) {
	if args == nil {
		args = map[string]any{}
	}
	result, err := s.mcp.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return content{}, err
	}
	out := content{isError: result.IsError}
	var texts []string
	for _, block := range result.Content {
		switch b := block.(type) {
		case *mcp.TextContent:
			texts = append(texts, b.Text)
		case *mcp.ImageContent:
			if out.image == nil {
				out.image = b.Data
			}
		}
	}
	out.text = strings.Join(texts, "\n")
	return out, nil
}

// locks serializes thumbnail captures on one workspace's browser so its single
// Chromium is not asked for two navigations at once.
var locks sync.Map // endpoint -> chan struct{}

func lock(ctx context.Context, config *rest.Config) (func(), error) {
	if config == nil {
		return nil, errors.New("preview browser: no client config")
	}
	actual, _ := locks.LoadOrStore(endpoint(config), make(chan struct{}, 1))
	gate := actual.(chan struct{})
	select {
	case gate <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-gate }) }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}
