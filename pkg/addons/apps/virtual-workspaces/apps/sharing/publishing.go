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

package sharing

// Publishing: who may open the production app. The policy is the Project's
// spec.sharing.publishing.mode; the reconciler lays it onto the production
// Instance's access input. "public" is
// anyone with the link, "restricted" the workspace's members and the people
// it was shared with (policy shared), and unpublished the members alone
// (policy private). Both of the last two are private access at the gate;
// what tells them apart is the policy, and the grants.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// PublishingRequest is a POST of publishing: the mode, "public" or
// "restricted" (also "members", "shared", "private"); empty keeps the
// current one, and a project that never chose is restricted.
type PublishingRequest struct {
	Mode string `json:"mode,omitempty"`
}

// PublicationView is the production app as published.
type PublicationView struct {
	Name string `json:"name"`
	UID  string `json:"uid"`
	// Mode is "public" or "restricted".
	Mode  string `json:"mode"`
	Host  string `json:"host,omitempty"`
	URL   string `json:"url,omitempty"`
	Ready bool   `json:"ready"`
	// Phase is Ready or Pending.
	Phase string `json:"phase,omitempty"`
	// Error is why the app cannot be served as asked: the gate's
	// AccessReady=False.
	Error  string     `json:"error,omitempty"`
	Target TargetView `json:"target"`
}

// PublishingResponse is what publishing answers.
type PublishingResponse struct {
	Published   bool             `json:"published"`
	Publication *PublicationView `json:"publication,omitempty"`
	// Grants are the people production is shared with. After a DELETE they
	// are still there: the console offers to remove them.
	Grants []GrantView `json:"grants,omitempty"`
	// Policy is spec.sharing.publishing.mode: private, shared, public, or
	// empty when the project never chose.
	Policy string `json:"policy,omitempty"`
}

func getPublishing(ownerLabelValue string) verbs.Handler {
	return func(w http.ResponseWriter, r *http.Request, call verbs.Call) {
		p, err := call.Project(r.Context())
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		writePublishing(w, r, call, p, ownerLabelValue)
	}
}

// setPublishing is POST publishing {mode}: the policy, which the reconciler
// lays onto the production Instance.
func setPublishing(ownerLabelValue string) verbs.Handler {
	return func(w http.ResponseWriter, r *http.Request, call verbs.Call) {
		var req PublishingRequest
		if verr := verbs.DecodeInput(w, r, 0, &req); verr != nil {
			verbs.WriteError(w, r, call, verr)
			return
		}
		p, err := call.Project(r.Context())
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		if production.find(p) == nil {
			verbs.WriteError(w, r, call, verbs.BadRequest("publishing requires a promoted production instance"))
			return
		}
		mode, err := requestedPublishingMode(req.Mode, p)
		if err != nil {
			verbs.WriteError(w, r, call, verbs.BadRequest("%s", err.Error()))
			return
		}
		updated, err := setPublishingMode(r.Context(), call.Workspace.Client, p, mode)
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		writePublishing(w, r, call, updated, ownerLabelValue)
	}
}

// unpublish is DELETE publishing: the members alone. Production stays
// served on its URL; the people it was shared with keep their grants until
// the console removes them, which it offers to.
func unpublish(ownerLabelValue string) verbs.Handler {
	return func(w http.ResponseWriter, r *http.Request, call verbs.Call) {
		p, err := call.Project(r.Context())
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		updated, err := setPublishingMode(r.Context(), call.Workspace.Client, p, appsv1alpha1.ProjectSharingModePrivate)
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		writePublishing(w, r, call, updated, ownerLabelValue)
	}
}

func writePublishing(w http.ResponseWriter, r *http.Request, call verbs.Call, p *appsv1alpha1.Project, ownerLabelValue string) {
	response, err := publishingResponse(r.Context(), call.Workspace.Client, p, ownerLabelValue)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, response)
}

func publishingResponse(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project, ownerLabelValue string) (PublishingResponse, error) {
	policy := string(p.Spec.Sharing.Publishing.Mode)
	rt, err := production.runtime(ctx, reader, p)
	if errors.Is(err, errNoRuntime) {
		return PublishingResponse{Policy: policy}, nil
	}
	if err != nil {
		return PublishingResponse{}, err
	}
	items, err := grants(ctx, reader, rt, ownerLabelValue)
	if err != nil {
		return PublishingResponse{}, err
	}
	published, mode := publishingState(p, rt, items)
	view := publicationView(rt)
	view.Mode = mode
	return PublishingResponse{Published: published, Publication: &view, Grants: items, Policy: policy}, nil
}

// publishingState is whether the app is published, and how. Public access
// is public whatever the policy says. Otherwise it is restricted when the
// project asked for that or someone holds a grant, and unpublished (open to
// the members alone) when neither.
func publishingState(p *appsv1alpha1.Project, rt runtime, items []GrantView) (bool, string) {
	if rt.desiredAccess == bindings.AccessPublic {
		return true, "public"
	}
	switch p.Spec.Sharing.Publishing.Mode {
	case appsv1alpha1.ProjectSharingModeShared, appsv1alpha1.ProjectSharingModePublic:
		return true, "restricted"
	}
	if len(items) > 0 {
		return true, "restricted"
	}
	return false, "private"
}

// publicationView is the production Instance as served: ready once it
// serves the access asked for on a URL.
func publicationView(rt runtime) PublicationView {
	observed, found, _ := unstructured.NestedString(rt.instance.Object, "spec", "values", bindings.AccessField)
	if !found || observed == "" {
		observed = bindings.AccessPublic
	}
	host, _, _ := unstructured.NestedString(rt.instance.Object, "spec", "values", "expose", "fqdn")
	url, _, _ := unstructured.NestedString(rt.instance.Object, "status", "url")
	view := PublicationView{
		Name: rt.target.Name, UID: rt.target.UID, Mode: "restricted", Host: host, URL: strings.TrimSpace(url), Target: rt.target,
	}
	if rt.desiredAccess == bindings.AccessPublic {
		view.Mode = "public"
	}
	if message, unavailable := accessUnavailable(rt.instance); unavailable {
		view.Error = message
	}
	view.Ready = observed == rt.desiredAccess && view.URL != "" && view.Error == ""
	view.Phase = "Pending"
	if view.Ready {
		view.Phase = "Ready"
	}
	return view
}

// requestedPublishingMode maps the publishing vocabulary onto the policy.
// Unpublishing (private) is DELETE's alone.
func requestedPublishingMode(requested string, p *appsv1alpha1.Project) (appsv1alpha1.ProjectSharingMode, error) {
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "public":
		return appsv1alpha1.ProjectSharingModePublic, nil
	case "restricted", "members", "shared", "private":
		return appsv1alpha1.ProjectSharingModeShared, nil
	case "":
		if p.Spec.Sharing.Publishing.Mode == appsv1alpha1.ProjectSharingModePublic {
			return appsv1alpha1.ProjectSharingModePublic, nil
		}
		if access, ok := bindings.PublishingAccess(p); !ok && production.find(p) != nil {
			// A project that never chose keeps what production serves.
			if production.desiredAccess(p, production.find(p)) == bindings.AccessPublic {
				return appsv1alpha1.ProjectSharingModePublic, nil
			}
		} else if access == bindings.AccessPublic {
			return appsv1alpha1.ProjectSharingModePublic, nil
		}
		return appsv1alpha1.ProjectSharingModeShared, nil
	default:
		return "", errors.New("unknown publishing mode " + requested + ": want public or restricted")
	}
}

func setPublishingMode(ctx context.Context, c client.Client, p *appsv1alpha1.Project, mode appsv1alpha1.ProjectSharingMode) (*appsv1alpha1.Project, error) {
	if p.Spec.Sharing.Publishing.Mode == mode {
		return p, nil
	}
	next := p.DeepCopy()
	next.Spec.Sharing.Publishing.Mode = mode
	if err := c.Update(ctx, next); err != nil {
		return nil, err
	}
	return next, nil
}
