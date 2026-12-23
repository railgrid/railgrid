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
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsbackend "github.com/railgrid/railgrid/pkg/addons/apps/backend"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

// The workspace's shared web search and browser, every agent's.
//
// The Studio (apps.ai.railgrid.ai) runs one SearXNG and one Playwright MCP
// browser per workspace as infrastructure Instances. A turn reaches them as
// the add-on, through the hub's instances/proxy subresource the add-on's
// export claims, the way the Studio's own thumbnails do (apps/preview): they
// are the platform's tools, so the Agent is granted nothing and lists no
// ToolConnection for them. A service that is off or not Ready yet is not
// offered. Either may instead be one the operator provides (apps/backend),
// reached at its own address and never with the add-on's credential.

const (
	// studioBrowserPrefix names the browser's tools web__<tool>.
	studioBrowserPrefix = "web"
	studioSearchTimeout = 30 * time.Second
	// handoffReuseTTL stays safely below the access gate's 15-minute sessionTTL.
	handoffReuseTTL = 10 * time.Minute
	accessVerb      = "access"
)

var (
	instancesGVR = schema.GroupVersionResource{
		Group:    "infrastructure.railgrid.ai",
		Version:  "v1alpha1",
		Resource: "instances",
	}
	instanceListGVK = schema.GroupVersionKind{
		Group:   "infrastructure.railgrid.ai",
		Version: "v1alpha1",
		Kind:    "InstanceList",
	}
	authURLPattern = regexp.MustCompile(`(?i)(https?://[^/\s"'<>]+)?(/services/authentication/apps/gate/authorize|/services/authentication/apps/handoff|/__railgrid/auth/callback|/auth/apps/preview-handoff)(\?[^\s"'<>]*)?`)
)

type studioBrowserOptions struct {
	// AgentConfig returns a kcp workspace *rest.Config authenticated as the
	// Agent's ServiceAccount (never the add-on's), used to call
	// infrastructure's instances/access verb for private previews/apps.
	AgentConfig  func(ctx context.Context) (*rest.Config, error)
	PersistImage func(ctx context.Context, turn tools.TurnInfo, filename, mediaType string, data []byte) (*tools.ImageReceipt, error)
	Now          func() time.Time
}

type studioBrowser struct {
	mcp         tools.MCP
	reader      client.Reader
	agentConfig func(ctx context.Context) (*rest.Config, error)
	now         func() time.Time
}

func (b studioBrowser) Open(ctx context.Context, turn tools.TurnInfo) (tools.Set, error) {
	set, err := b.mcp.Open(ctx, turn)
	if err != nil {
		return tools.Set{}, err
	}
	set.Instructions = append(set.Instructions,
		"The web__* tools control a headless, per-turn isolated browser inside the workspace; the user cannot open or sign in to it.",
		"Private workspace app and project previews authenticate automatically when you call web__browser_navigate (provided this agent has workspace access) — never ask the user to sign in to the browser or make a private preview public just to view or screenshot it.",
		"Screenshots returned by web__browser_take_screenshot are shown directly to you and (when attachment storage is enabled) attached inline in chat for the user to see.",
	)
	now := b.now
	if now == nil {
		now = time.Now
	}
	var mu sync.Mutex
	authedOrigins := map[string]time.Time{}
	navToolName := studioBrowserPrefix + "__browser_navigate"
	for i := range set.Tools {
		if set.Tools[i].Name != navToolName {
			continue
		}
		origExec := set.Tools[i].Exec
		set.Tools[i].Exec = func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := b.ensurePrivatePreviewAuth(ctx, origExec, args, &mu, authedOrigins, now); err != nil {
				return "", err
			}
			text, err := origExec(ctx, args)
			if err != nil {
				return "", errors.New(redactAuthURLs(err.Error()))
			}
			return redactAuthURLs(text), nil
		}
		break
	}
	return set, nil
}

func (b studioBrowser) ensurePrivatePreviewAuth(
	ctx context.Context,
	navigate func(context.Context, json.RawMessage) (string, error),
	args json.RawMessage,
	mu *sync.Mutex,
	authedOrigins map[string]time.Time,
	now func() time.Time,
) error {
	if b.reader == nil || b.agentConfig == nil {
		return nil
	}
	var navArgs struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(args, &navArgs); err != nil {
		return nil
	}
	origin := originOf(navArgs.URL)
	if origin == "" {
		return nil
	}
	mu.Lock()
	if last, ok := authedOrigins[origin]; ok && now().Sub(last) < handoffReuseTTL {
		mu.Unlock()
		return nil
	}
	mu.Unlock()

	instName, found, err := findPrivateInstanceByOrigin(ctx, b.reader, origin)
	if err != nil || !found {
		return err
	}
	agentCfg, err := b.agentConfig(ctx)
	if err != nil {
		return fmt.Errorf("authenticating browser to private app %q: %s", instName, redactAuthURLs(err.Error()))
	}
	var accessRes struct {
		URL     string `json:"url"`
		Private bool   `json:"private"`
	}
	if err := verbcall.Call(ctx, agentCfg, instancesGVR, instName, accessVerb, struct{}{}, &accessRes); err != nil {
		var ve *verbcall.Error
		if errors.As(err, &ve) && ve.Status == http.StatusForbidden {
			return fmt.Errorf("this agent does not have permission to open private app %q (%s); grant workspace read/write access or instances/access permission instead of making the preview public", instName, origin)
		}
		return fmt.Errorf("authenticating browser to private app %q: %s", instName, redactAuthURLs(err.Error()))
	}
	if !accessRes.Private || strings.TrimSpace(accessRes.URL) == "" {
		return nil
	}
	if !strings.HasPrefix(accessRes.URL, "https://") {
		return errors.New("the sign-in URL infrastructure answered is not https")
	}
	handoffArgs, err := json.Marshal(map[string]string{"url": accessRes.URL})
	if err != nil {
		return err
	}
	if _, err := navigate(ctx, handoffArgs); err != nil {
		return fmt.Errorf("signing browser into private app %q: %s", instName, redactAuthURLs(err.Error()))
	}
	mu.Lock()
	authedOrigins[origin] = now()
	mu.Unlock()
	return nil
}

func findPrivateInstanceByOrigin(ctx context.Context, reader client.Reader, origin string) (string, bool, error) {
	var list unstructured.UnstructuredList
	list.SetGroupVersionKind(instanceListGVK)
	if err := reader.List(ctx, &list); err != nil {
		if apierrors.IsNotFound(err) || apimeta.IsNoMatchError(err) {
			return "", false, nil
		}
		klog.FromContext(ctx).V(2).Info("could not list workspace instances for private preview auth", "origin", origin, "err", err)
		return "", false, nil
	}
	for i := range list.Items {
		item := &list.Items[i]
		if item.GetDeletionTimestamp() != nil {
			continue
		}
		access, _, _ := unstructured.NestedString(item.Object, "spec", "values", "access")
		if access != "private" {
			continue
		}
		appURL, _, _ := unstructured.NestedString(item.Object, "status", "url")
		if originOf(appURL) == origin {
			return item.GetName(), true, nil
		}
	}
	return "", false, nil
}

func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return scheme + "://[" + host + "]"
	}
	return scheme + "://" + host
}

func redactAuthURLs(text string) string {
	return authURLPattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := authURLPattern.FindStringSubmatch(match)
		if len(parts) != 4 || parts[3] == "" {
			return match
		}
		return parts[1] + parts[2] + "?[redacted]"
	})
}

// studioTools is the shared search, nil when the turn has none, and the
// shared browser's Source, nil likewise.
func studioTools(ctx context.Context, reader client.Reader, config *rest.Config, backends appsbackend.Backends, opts studioBrowserOptions) (*tools.SharedSearch, tools.Source) {
	if reader == nil || config == nil {
		return nil, nil
	}
	var studio appsv1alpha1.Studio
	if err := reader.Get(ctx, types.NamespacedName{Name: appsv1alpha1.StudioName}, &studio); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, failing(err)
		}
		return nil, nil
	}
	ready := func(s *appsv1alpha1.StudioServiceStatus) bool {
		return s != nil && s.Phase == appsv1alpha1.StudioServiceReady
	}
	searchReady, browserReady := ready(studio.Status.Search), ready(studio.Status.Browser)
	if !searchReady && !browserReady {
		return nil, nil
	}
	var search *tools.SharedSearch
	if searchReady {
		httpClient, err := backends.Search.HTTPClient(config)
		if err != nil {
			return nil, failing(err)
		}
		c := *httpClient
		c.Timeout = studioSearchTimeout
		search = &tools.SharedSearch{Endpoint: backends.Search.Endpoint(config, appsv1alpha1.SearchInstanceName), Client: &c}
	}
	var browser tools.Source
	if browserReady {
		httpClient, err := backends.Browser.HTTPClient(config)
		if err != nil {
			return search, failing(err)
		}
		browser = studioBrowser{
			mcp: tools.MCP{
				Prefix:       studioBrowserPrefix,
				Endpoint:     backends.Browser.Endpoint(config, appsv1alpha1.BrowserInstanceName),
				HTTPClient:   httpClient,
				NoRoots:      true,
				ShowImages:   true,
				PersistImage: opts.PersistImage,
			},
			reader:      reader,
			agentConfig: opts.AgentConfig,
			now:         opts.Now,
		}
	}
	return search, browser
}
