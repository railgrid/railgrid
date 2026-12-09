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
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"k8s.io/client-go/rest"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// The tools of the other add-ons bound in an Agent's workspace.
//
// An add-on with tools exports a resource named mcp: its MCP endpoint in a
// workspace, at /clusters/<cluster>/apis/<group>/<version>/mcp, which kcp
// authorizes like any resource and forwards to the add-on. A turn finds them
// the way the hub's MCP endpoint does (pkg/virtual-workspaces/mcp): the
// workspace's add-on bindings (APIBindings labelled extensions.railgrid.ai/
// addon) name the groups in which each binds an mcp resource, and API
// discovery the version. All of it is asked as the Agent, with a token of its
// ServiceAccount, and every tool call goes with that token too: kcp decides
// each one, so an agent reaches what the workspace's people granted its
// ServiceAccount and nothing else. Its tools are named <add-on>__<tool>.
//
// The agents add-on's own agents.ai.railgrid.ai mcp resource is left out:
// run_agent from inside a turn would be delegation, which agents do not do.
// Its folded apps.ai.railgrid.ai mcp resource IS included with prefix "apps"
// so agents can create and build App Studio projects.

// mcpResource is the name of an add-on's MCP endpoint resource.
const mcpResource = "mcp"

// addonEndpoints reaches kcp anonymously, trusting it as the add-on does;
// every request carries the Agent's bearer.
type addonEndpoints struct {
	base   *url.URL
	client *http.Client
	// anonymous is the add-on's kcp config without its credential.
	anonymous *rest.Config
}

func newAddonEndpoints(config *rest.Config) (*addonEndpoints, error) {
	anonymous := rest.AnonymousClientConfig(config)
	transport, err := rest.TransportFor(anonymous)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(anonymous.Host)
	if err != nil {
		return nil, err
	}
	// The add-on's kubeconfig addresses its own workspace; a turn addresses
	// the Agent's.
	if i := strings.Index(base.Path, "/clusters/"); i >= 0 {
		base.Path = base.Path[:i]
	}
	base.Path = strings.TrimSuffix(base.Path, "/")
	return &addonEndpoints{base: base, client: &http.Client{Transport: transport, Timeout: 60 * time.Second}, anonymous: anonymous}, nil
}

// workspace is a config for the cluster, as whoever bearer is.
func (d *addonEndpoints) workspace(cluster, bearer string) *rest.Config {
	cfg := rest.CopyConfig(d.anonymous)
	u := *d.base
	u.Path = d.base.Path + "/clusters/" + cluster
	cfg.Host, cfg.APIPath, cfg.BearerToken = u.String(), "", bearer
	return cfg
}

// sources is one Source per bound add-on endpoint of the cluster, found as
// the Agent. What cannot be found is a Source that says why, so the turn runs
// on without those tools and the transcript tells.
func (d *addonEndpoints) sources(ctx context.Context, cluster string, token func(context.Context) (string, error)) []tools.Source {
	bearer, err := token(ctx)
	if err != nil {
		return []tools.Source{failing(fmt.Errorf("the add-ons' tools: minting the agent's token: %w", err))}
	}
	bindings, err := d.bindings(ctx, cluster, bearer)
	if err != nil {
		return []tools.Source{failing(fmt.Errorf("the add-ons' tools: listing the workspace's add-ons as the agent: %w; its ServiceAccount needs list on apis.kcp.io apibindings (workloadidentity.FindAddons)", err))}
	}
	var out []tools.Source
	for _, b := range bindings {
		version, err := d.version(ctx, cluster, b.group, bearer)
		if err != nil {
			out = append(out, failing(fmt.Errorf("the %s add-on's tools: %w", b.prefix, err)))
			continue
		}
		out = append(out, tools.MCP{
			Prefix:     b.prefix,
			Endpoint:   tools.WorkspaceMCPEndpoint(d.base.String(), cluster, b.group, version),
			Token:      func(context.Context) (string, error) { return bearer, nil },
			HTTPClient: d.client,
			// An add-on the agent may not use is not offered, and that is
			// no failure: its mcp is a person's grant.
			ForbiddenIsNone: true,
		})
	}
	return out
}

// boundAddon is one MCP endpoint of a bound add-on in the workspace.
type boundAddon struct {
	prefix string
	group  string
}

// bindings lists the workspace's bound add-ons that serve an mcp resource,
// leaving out agents.ai.railgrid.ai's own delegation endpoint while keeping
// the folded apps.ai.railgrid.ai project endpoint under prefix "apps".
func (d *addonEndpoints) bindings(ctx context.Context, cluster, bearer string) ([]boundAddon, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Reference struct {
					Export struct {
						Name string `json:"name"`
					} `json:"export"`
				} `json:"reference"`
			} `json:"spec"`
			Status struct {
				Phase          string `json:"phase"`
				BoundResources []struct {
					Group    string `json:"group"`
					Resource string `json:"resource"`
				} `json:"boundResources"`
			} `json:"status"`
		} `json:"items"`
	}
	query := url.Values{"labelSelector": {extensionsv1alpha1.AddonLabel}}
	if err := d.get(ctx, cluster, "apis/apis.kcp.io/v1alpha2/apibindings", query, bearer, &list); err != nil {
		return nil, err
	}
	var out []boundAddon
	for _, item := range list.Items {
		if item.Status.Phase != "Bound" {
			continue
		}
		isSelf := item.Spec.Reference.Export.Name == agentsv1alpha1.APIExportName
		for _, r := range item.Status.BoundResources {
			if r.Resource != mcpResource {
				continue
			}
			if isSelf && r.Group == agentsv1alpha1.GroupName {
				continue
			}
			prefix := item.Metadata.Name
			if isSelf && r.Group == appsv1alpha1.GroupName {
				prefix = appsv1alpha1.Owner
			}
			out = append(out, boundAddon{prefix: prefix, group: r.Group})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].prefix != out[j].prefix {
			return out[i].prefix < out[j].prefix
		}
		return out[i].group < out[j].group
	})
	return out, nil
}

// version is the version kcp serves group at in the cluster.
func (d *addonEndpoints) version(ctx context.Context, cluster, group, bearer string) (string, error) {
	var apiGroup struct {
		PreferredVersion struct {
			Version string `json:"version"`
		} `json:"preferredVersion"`
	}
	if err := d.get(ctx, cluster, "apis/"+group, nil, bearer, &apiGroup); err != nil {
		return "", err
	}
	if apiGroup.PreferredVersion.Version == "" {
		return "", fmt.Errorf("kcp names no version of %s", group)
	}
	return apiGroup.PreferredVersion.Version, nil
}

func (d *addonEndpoints) get(ctx context.Context, cluster, path string, query url.Values, bearer string, v any) error {
	u := *d.base
	u.Path = d.base.Path + "/clusters/" + cluster + "/" + path
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return fmt.Errorf("GET %s: kcp answered %s", path, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v)
}
