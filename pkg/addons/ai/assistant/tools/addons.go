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

// The tools of the other add-ons bound in an owner's workspace, lifted from
// the agents add-on (pkg/addons/agents/engine/addons.go) for every add-on
// whose turns use them.
//
// An add-on with tools exports a resource named mcp: its MCP endpoint in a
// workspace, at /clusters/<cluster>/apis/<group>/<version>/mcp, which kcp
// authorizes like any resource and forwards to the add-on. A turn finds them
// the way the hub's MCP endpoint does (pkg/virtual-workspaces/mcp): the
// workspace's add-on bindings (APIBindings labelled extensions.railgrid.ai/
// addon) name the groups in which each binds an mcp resource, and API
// discovery the version. All of it is asked as the owner, with a token of its
// ServiceAccount, and every tool call goes with that token too: kcp decides
// each one, so an owner reaches what the workspace's people granted its
// ServiceAccount and nothing else. Its tools are named <add-on>__<tool>.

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
)

// addonMCPResource is the name of an add-on's MCP endpoint resource.
const addonMCPResource = "mcp"

// AddonEndpoints finds the bound add-ons' mcp endpoints of a workspace. It
// reaches kcp anonymously, trusting it as the add-on does; every request
// carries the owner's bearer.
type AddonEndpoints struct {
	base   *url.URL
	client *http.Client
	// skip is the APIExport whose own endpoint a turn leaves out: the
	// add-on's that runs it.
	skip string
	// TurnAssertion, when non-nil, returns a callback that mints
	// X-Railgrid-Turn-Assertion for outbound MCP calls to group in cluster.
	TurnAssertion func(cluster, group string) func(context.Context) (string, error)
}

// NewAddonEndpoints reaches kcp at config's host, without config's
// credential, leaving out the add-on of the APIExport skip.
func NewAddonEndpoints(config *rest.Config, skip string) (*AddonEndpoints, error) {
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
	// the owner's.
	if i := strings.Index(base.Path, "/clusters/"); i >= 0 {
		base.Path = base.Path[:i]
	}
	base.Path = strings.TrimSuffix(base.Path, "/")
	return &AddonEndpoints{base: base, client: &http.Client{Transport: transport, Timeout: 60 * time.Second}, skip: skip}, nil
}

// Sources is one Source per bound add-on endpoint of the cluster, found as
// the owner. What cannot be found is a Source that says why, so the turn
// runs on without those tools and the transcript tells.
func (d *AddonEndpoints) Sources(ctx context.Context, cluster string, token func(context.Context) (string, error)) []Source {
	bearer, err := token(ctx)
	if err != nil {
		return []Source{failingSource(fmt.Errorf("the add-ons' tools: minting the owner's token: %w", err))}
	}
	bindings, err := d.bindings(ctx, cluster, bearer)
	if err != nil {
		return []Source{failingSource(fmt.Errorf("the add-ons' tools: listing the workspace's add-ons as the owner: %w; its ServiceAccount needs list on apis.kcp.io apibindings (workloadidentity.FindAddons)", err))}
	}
	var out []Source
	for _, b := range bindings {
		for _, group := range b.groups {
			version, err := d.version(ctx, cluster, group, bearer)
			if err != nil {
				out = append(out, failingSource(fmt.Errorf("the %s add-on's tools: %w", b.addon, err)))
				continue
			}
			var turnAssertion func(context.Context) (string, error)
			if d.TurnAssertion != nil {
				turnAssertion = d.TurnAssertion(cluster, group)
			}
			out = append(out, MCP{
				Prefix:     b.addon,
				Endpoint:   WorkspaceMCPEndpoint(d.base.String(), cluster, group, version),
				Token:      token,
				HTTPClient: d.client,
				// An add-on the owner's identity may not use is not offered,
				// and that is no failure: its mcp is a person's grant.
				ForbiddenIsNone:     true,
				AllowedSourceGroups: []string{group},
				TurnAssertion:       turnAssertion,
			})
		}
	}
	return out
}

// failingSource is a Source that does not open: the engine notes why in the
// transcript and runs the turn without it.
func failingSource(err error) Source {
	return SourceFunc(func(context.Context, TurnInfo) (Set, error) { return Set{}, err })
}

// boundAddonEndpoint is one add-on binding of the workspace with an MCP
// endpoint.
type boundAddonEndpoint struct {
	addon  string
	groups []string
}

// bindings lists the workspace's bound add-ons that serve an mcp resource,
// but the skipped one.
func (d *AddonEndpoints) bindings(ctx context.Context, cluster, bearer string) ([]boundAddonEndpoint, error) {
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
	var out []boundAddonEndpoint
	for _, item := range list.Items {
		if item.Status.Phase != "Bound" || (d.skip != "" && item.Spec.Reference.Export.Name == d.skip) {
			continue
		}
		b := boundAddonEndpoint{addon: item.Metadata.Name}
		for _, r := range item.Status.BoundResources {
			if r.Resource == addonMCPResource {
				b.groups = append(b.groups, r.Group)
			}
		}
		if len(b.groups) > 0 {
			sort.Strings(b.groups)
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].addon < out[j].addon })
	return out, nil
}

// version is the version kcp serves group at in the cluster.
func (d *AddonEndpoints) version(ctx context.Context, cluster, group, bearer string) (string, error) {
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

func (d *AddonEndpoints) get(ctx context.Context, cluster, path string, query url.Values, bearer string, v any) error {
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
