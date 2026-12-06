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

package integrations

// Automatic integrations: the objects of the workspace a project could
// integrate with, offered with the actions the caller could approve on
// each, App Studio's available integrations. An object is offered when the
// catalog lists actions on its resource, the add-on's export reaches its
// kind (it lists them as the add-on), and kcp lets the caller read it; an
// action, when kcp lets the caller call it on that object. Nothing is
// attached or approved here: an offer is attached by a person, with the
// actions they review (Attach).

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// The bounds of one discovery: objects offered per resource, and access
// reviews asked of kcp in all. What a bound leaves out is an issue, so the
// list says it is partial.
const (
	maxObjectsPerResource = 25
	maxReviews            = 300
)

var aliasPartRE = regexp.MustCompile(`[^a-z0-9_-]+`)

// candidates are the objects the project could integrate with, the
// resources ("<group>/<resource>") whose objects were listed, and the issues
// that made the list partial.
func (s *Server) candidates(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, catalog []integrations.Entry) ([]integrations.Candidate, []string, []integrations.DiscoveryIssue) {
	out := []integrations.Candidate{}
	listed := []string{}
	var issues []integrations.DiscoveryIssue
	if s.opts.Reviewer == nil || call.Workspace.Client == nil {
		return out, listed, nil
	}
	used := map[string]bool{}
	for _, env := range p.Spec.Environments {
		for _, b := range env.Bindings {
			used[strings.ToLower(strings.TrimSpace(b.Name))] = true
		}
	}
	reviews := 0
	review := func(ref *appsv1alpha1.ProjectProviderResourceReference, verb, subresource string) (bool, error) {
		reviews++
		return s.allowed(ctx, call.Cluster, call.Caller, ref, verb, subresource)
	}
	for _, entry := range catalog {
		if !entry.Ready {
			continue
		}
		for _, resource := range entry.Export.Resources {
			if len(resource.Actions) == 0 {
				continue
			}
			gv, err := schema.ParseGroupVersion(resource.APIVersion)
			if err != nil {
				continue
			}
			list := &unstructured.UnstructuredList{}
			list.SetGroupVersionKind(gv.WithKind(resource.Kind + "List"))
			if err := call.Workspace.Client.List(ctx, list); err != nil {
				if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
					// Not a kind the add-on's export reaches: the catalog
					// still offers its actions, on an object named by hand.
					continue
				}
				issues = append(issues, integrations.DiscoveryIssue{Code: "list_failed", Message: err.Error(), Provider: entry.Name, Resource: resource.Name})
				continue
			}
			listed = append(listed, gv.Group+"/"+resource.Name)
			objects := list.Items
			sort.Slice(objects, func(i, j int) bool { return objects[i].GetName() < objects[j].GetName() })
			offered := 0
			for i := range objects {
				obj := &objects[i]
				if obj.GetDeletionTimestamp() != nil || obj.GetLabels()[bindings.ProjectLabel] == p.Name {
					continue
				}
				if offered >= maxObjectsPerResource || reviews >= maxReviews {
					issues = append(issues, integrations.DiscoveryIssue{
						Code: "limited", Message: fmt.Sprintf("Only the first %d %s were checked.", offered, resource.Name),
						Provider: entry.Name, Resource: resource.Name,
					})
					break
				}
				ref := &appsv1alpha1.ProjectProviderResourceReference{Name: obj.GetName(), APIVersion: resource.APIVersion, Kind: resource.Kind, Resource: resource.Name}
				ok, err := review(ref, "get", "")
				if err != nil {
					issues = append(issues, integrations.DiscoveryIssue{Code: "authorization_unavailable", Message: err.Error(), Provider: entry.Name, Resource: resource.Name})
					break
				}
				if !ok {
					continue
				}
				var actions []integrations.Action
				for _, action := range resource.Actions {
					if reviews >= maxReviews {
						break
					}
					ok, err := review(ref, "create", action.Name)
					if err == nil && ok {
						actions = append(actions, action)
					}
				}
				if len(actions) == 0 {
					continue
				}
				offered++
				out = append(out, s.candidate(p, entry.Name, ref, actions, used))
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		if a.ResourceRef.Kind != b.ResourceRef.Kind {
			return a.ResourceRef.Kind < b.ResourceRef.Kind
		}
		return a.ResourceRef.Name < b.ResourceRef.Name
	})
	return out, listed, issues
}

// candidate is one offer: under the alias of the integration that already
// binds the object, or a new alias.
func (s *Server) candidate(p *appsv1alpha1.Project, provider string, ref *appsv1alpha1.ProjectProviderResourceReference, actions []integrations.Action, used map[string]bool) integrations.Candidate {
	for _, l := range integrations.All(p) {
		if l.Binding.Provider == provider && integrations.SameObject(l.Binding.ResourceRef, ref) {
			return integrations.Candidate{
				Environment: l.Environment, Alias: l.Binding.Name, Provider: provider, Kind: l.Binding.Kind,
				ResourceRef: ref, Actions: actions, Phase: "Available",
			}
		}
	}
	alias := Alias(provider, ref.Name, used)
	used[strings.ToLower(alias)] = true
	return integrations.Candidate{
		Environment: integrations.DefaultEnvironment, Alias: alias, Provider: provider,
		Kind: appsv1alpha1.ProjectBindingKindProviderReference, ResourceRef: ref, Actions: actions, Phase: "Available",
	}
}

// Alias is a free alias for an object of provider named name: the name made
// an identifier, else prefixed with the add-on, else numbered.
func Alias(provider, name string, used map[string]bool) string {
	clean := func(s string) string {
		s = strings.Trim(aliasPartRE.ReplaceAllString(strings.ToLower(s), "-"), "-_")
		if s == "" || s[0] < 'a' || s[0] > 'z' {
			s = "x-" + s
		}
		return strings.TrimRight(s, "-_")
	}
	fits := func(s string) string {
		if len(s) > 63 {
			s = strings.TrimRight(s[:63], "-_")
		}
		return s
	}
	base := fits(clean(name))
	if !used[base] && integrations.ValidateAlias(base) == nil {
		return base
	}
	base = fits(clean(provider + "-" + name))
	if !used[base] && integrations.ValidateAlias(base) == nil {
		return base
	}
	for n := 2; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		candidate := fits(base[:min(len(base), 63-len(suffix))] + suffix)
		if !used[candidate] {
			return candidate
		}
	}
}
