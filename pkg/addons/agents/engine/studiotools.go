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
	"net/url"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsbrowser "github.com/railgrid/railgrid/pkg/addons/apps/browser"
)

// The workspace's shared web search and browser, every agent's.
//
// The Studio (apps.ai.railgrid.ai) runs one SearXNG and one Playwright MCP
// browser per workspace as infrastructure Instances. A turn reaches them as
// the add-on, through the hub's instances/proxy subresource the add-on's
// export claims, the way the Studio's own thumbnails do (apps/preview): they
// are the platform's tools, so the Agent is granted nothing and lists no
// ToolConnection for them. A service that is off or not Ready yet is not
// offered. The browser may instead be one the operator provides
// (apps/browser), reached at its own address and never with the add-on's
// credential.

const (
	// studioBrowserPrefix names the browser's tools web__<tool>.
	studioBrowserPrefix = "web"
	studioSearchTimeout = 30 * time.Second
)

// studioTools is the shared search, nil when the turn has none, and the
// shared browser's Source, nil likewise.
func studioTools(ctx context.Context, reader client.Reader, config *rest.Config, backend appsbrowser.Backend) (*tools.SharedSearch, tools.Source) {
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
		httpClient, err := rest.HTTPClientFor(config)
		if err != nil {
			return nil, failing(err)
		}
		c := *httpClient
		c.Timeout = studioSearchTimeout
		search = &tools.SharedSearch{Endpoint: instanceProxy(config, appsv1alpha1.SearchInstanceName), Client: &c}
	}
	var browser tools.Source
	if browserReady {
		httpClient, err := backend.HTTPClient(config)
		if err != nil {
			return search, failing(err)
		}
		browser = tools.MCP{
			Prefix:     studioBrowserPrefix,
			Endpoint:   backend.Endpoint(config),
			HTTPClient: httpClient,
			NoRoots:    true,
		}
	}
	return search, browser
}

// instanceProxy is the proxy of the workspace's infrastructure Instance.
func instanceProxy(config *rest.Config, instance string) string {
	return strings.TrimSuffix(config.Host, "/") + "/apis/infrastructure.railgrid.ai/v1alpha1/instances/" +
		url.PathEscape(instance) + "/proxy"
}
