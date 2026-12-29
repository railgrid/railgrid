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

package addon

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

// Use is what an add-on uses of another add-on, in the workspaces that bind
// both: kinds it reads or writes and verbs it calls, as itself.
//
// It says two things that go together: the other add-on is listed in the
// Addon's spec.requires (required by default, or optional when Optional is
// true: a workspace binds this add-on only next to required ones, and the hub
// binds each present export in this add-on's workspace, which is where init
// learns its identity), and what is used of it is claimed (the APIExport's
// permission claims, on its group). Binding this add-on in a workspace accepts
// the claims for bound add-ons; from then on the add-on reads those kinds
// through its own export's virtual workspace (Call.Workspace, or the cluster
// client of a reconciler), and calls those verbs with verbcall, and the other
// add-on's server lets it because the hub grants its server, in that workspace,
// exactly what it claimed.
type Use struct {
	// Addon is the other add-on's name: a core add-on's ("edges"), or the
	// workspace name of another add-on of the organization ("addon-…").
	Addon string
	// Group is the API group its kinds and verbs are in.
	Group string
	// Optional marks the used add-on as an optional capability: init emits
	// AddonRequirement{Name: Addon, Optional: true} in spec.requires without
	// duplicating the entry in Spec.Requires. Workspaces may bind and unbind
	// this add-on independently of it, and init prunes its unresolved claims
	// when the used add-on is absent on the platform.
	//
	// For backwards compatibility, leaving Use.Optional false while
	// Spec.Requires explicitly sets Optional: true for the same add-on keeps
	// the requirement optional. Setting Use.Optional true while Spec.Requires
	// explicitly marks the same add-on non-optional is rejected by validation.
	Optional bool
	// Resources is what is used of it.
	Resources []UsedResource
}

// UsedResource is one kind, or one verb, of another add-on, and the
// Kubernetes verbs it is used with.
type UsedResource struct {
	// Resource is the plural of a kind ("kubernetesclusters"), or a verb on
	// one as "<plural>/<verb>" ("kubernetesclusters/k8s").
	Resource string
	// Verbs are the Kubernetes verbs: get, list and watch to read a kind;
	// for a verb the one kcp names its HTTP method with: get for a GET,
	// create for a POST, update, patch, delete.
	Verbs []string
}

// requires is spec.requires: the Spec's and every Use's add-on, once each.
func (a Addon) requires() []extensionsv1alpha1.AddonRequirement {
	out := slices.Clone(a.Spec.Requires)
	for _, use := range a.Uses {
		if !slices.ContainsFunc(out, func(r extensionsv1alpha1.AddonRequirement) bool { return r.Name == use.Addon }) {
			out = append(out, extensionsv1alpha1.AddonRequirement{Name: use.Addon, Optional: use.Optional})
		}
	}
	return out
}

// claims is Claims and what Uses claims.
func (a Addon) claims() []install.Claim {
	out := slices.Clone(a.Claims)
	for _, use := range a.Uses {
		for _, resource := range use.Resources {
			out = append(out, install.Claim{Group: use.Group, Resource: resource.Resource, Verbs: slices.Clone(resource.Verbs)})
		}
	}
	return out
}

// validateUses refuses a Use that cannot work: one with no add-on or group,
// contradictory optionality with Spec.Requires or another Use of the same
// add-on, a verb used on a kind that is not read (the add-on serving the verb
// asks whether its caller may get the object), and a group claimed twice, in
// Uses or in Claims.
func (a Addon) validateUses() error {
	groups := map[string]string{}
	addonOptional := map[string]bool{}
	for _, use := range a.Uses {
		if problems := validation.IsDNS1123Label(use.Addon); len(problems) > 0 {
			return fmt.Errorf("use of add-on %q: %s", use.Addon, strings.Join(problems, "; "))
		}
		if use.Group == "" || use.Group == a.Group || !strings.Contains(use.Group, ".") || strings.HasSuffix(use.Group, ".k8s.io") {
			return fmt.Errorf("use of add-on %s: Group %q is not another add-on's API group", use.Addon, use.Group)
		}
		if other, ok := groups[use.Group]; ok {
			return fmt.Errorf("uses of add-ons %s and %s are both of %s: one add-on serves a group", other, use.Addon, use.Group)
		}
		groups[use.Group] = use.Addon
		if prev, ok := addonOptional[use.Addon]; ok && prev != use.Optional {
			return fmt.Errorf("uses of add-on %s disagree on Optional: set Optional consistently across every Use of %s", use.Addon, use.Addon)
		}
		addonOptional[use.Addon] = use.Optional
		if use.Optional {
			for _, req := range a.Spec.Requires {
				if req.Name == use.Addon && !req.Optional {
					return fmt.Errorf("use of add-on %s is optional, but spec.requires marks %s as required: set Optional: true in spec.requires or remove the duplicate entry", use.Addon, use.Addon)
				}
			}
		}
		if len(use.Resources) == 0 {
			return fmt.Errorf("use of add-on %s uses none of its resources", use.Addon)
		}
		read := map[string]bool{}
		for _, resource := range use.Resources {
			if resource.Resource == "" || len(resource.Verbs) == 0 {
				return fmt.Errorf("use of add-on %s: every resource needs its plural and its verbs", use.Addon)
			}
			if !strings.Contains(resource.Resource, "/") && slices.Contains(resource.Verbs, "get") {
				read[resource.Resource] = true
			}
		}
		for _, resource := range use.Resources {
			kind, verb, ok := strings.Cut(resource.Resource, "/")
			if ok && !read[kind] {
				return fmt.Errorf("use of add-on %s: the verb %s needs %s with get beside it: %s asks whether its caller may get the object a verb is on", use.Addon, resource.Resource, kind, use.Addon)
			}
			if ok && verb == "" {
				return fmt.Errorf("use of add-on %s: %s names no verb", use.Addon, resource.Resource)
			}
		}
	}
	for _, claim := range a.Claims {
		if addon, ok := groups[claim.Group]; ok {
			return fmt.Errorf("the claim on %s/%s is of %s, which Uses names: put it in the Use of %s", claim.Group, claim.Resource, claim.Group, addon)
		}
	}
	return nil
}
