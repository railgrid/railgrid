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

package release

// The promotion of a project of an add-on Template (templateinfo.Info.Addon).
//
// It is the promotion of any project, with the production add-on beside it.
// Its Instance runs the add-on's server, which a production add-on Template
// refuses to run without the server's kubeconfig, and that kubeconfig is
// what the hub writes for an AddonRequest. So a promotion also asks for the
// add-on, once, as the person who promotes: kcp lets only a workspace admin
// create an AddonRequest, and pins its author to whoever kcp authenticated.
// The person is checked before anything is written, so a promotion they may
// not make leaves nothing half done. The request is recorded in the
// Project's status and reused by every later promotion; the Project
// reconciler follows it, through a watch, and gives the production Instance
// the kubeconfig once the hub has written it (controllers/project).
//
// The production add-on is not the project's: deleting the project leaves
// it, because other workspaces may have bound it. Nor is it bound in the
// project's workspace: that workspace binds the development add-on, which
// serves the same API group, and a workspace binds one of them.

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// The messages the release flow says of an add-on project, for the person
// and for the assistant.
const (
	addonBindingNote = "This project's workspace keeps its development add-on bound, and it serves the same API group as the production add-on, " +
		"so a workspace binds one of them. The production add-on is offered to every workspace of the organization and bound from there. " +
		"To use it here instead, unbind the development add-on and bind the production one (the assistant's bind_addon)."
	addonPagesNote = "A rollout whose pages changed is a new build of them. You, its author, see the new pages at once. " +
		"Members of a workspace that binds the add-on see them again only once an admin of that workspace has approved the new build, " +
		"on the add-on's page in that workspace (Add-ons). Nobody approves for another workspace."
	addonRollbackNote = "This release is older than the one in production. The add-on's server installs its API and applies its migrations " +
		"when it starts, and an older one cannot undo what a newer one did: it re-installs its older API, so fields only the newer API has " +
		"are no longer served, and a database that has migrations the older binary does not know is logged and served on as it is. " +
		"There is no down-migration: promote it only if that older code works against the newer data."
)

// AddonPromotion is the production add-on of an add-on project, in the
// promotion view.
type AddonPromotion struct {
	// Request is the AddonRequest; empty before the first promotion.
	Request          string `json:"request,omitempty"`
	DisplayName      string `json:"displayName"`
	Author           string `json:"author,omitempty"`
	Addon            string `json:"addon,omitempty"`
	Phase            string `json:"phase,omitempty"`
	Message          string `json:"message,omitempty"`
	KubeconfigSecret string `json:"kubeconfigSecret,omitempty"`
	// Steps are where a promotion is, in order.
	Steps []PromotionStep `json:"steps"`
	// MayPromote says whether the caller may promote it; Refusal says why
	// not.
	MayPromote bool   `json:"mayPromote"`
	Refusal    string `json:"refusal,omitempty"`
	// DatabaseSizes are the sizes a database flavour's production database
	// may be made with, fixed at the first promotion; empty without one.
	DatabaseSizes []string `json:"databaseSizes,omitempty"`
	// BindingNote, PagesNote and RollbackNote are what the person is told of
	// binding the add-on, of its pages after a rollout, and of promoting an
	// older release.
	BindingNote  string `json:"bindingNote"`
	PagesNote    string `json:"pagesNote"`
	RollbackNote string `json:"rollbackNote"`
}

// PromotionStep is one step of a production add-on's promotion.
type PromotionStep struct {
	Name string `json:"name"`
	// State is done, waiting, failed or pending (not reached).
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// addonPromotionSteps are the conditions of a production add-on, in order,
// and what each step is called.
var addonPromotionSteps = []struct{ condition, name, pending string }{
	{appsv1alpha1.ProductionAddonRequested, "Production add-on requested", "Promoting asks the hub for the production add-on, as you."},
	{appsv1alpha1.ProductionAddonKubeconfigReady, "Server kubeconfig written", "The hub writes the add-on server's kubeconfig into this workspace."},
	{appsv1alpha1.ProductionAddonInstanceConfigured, "Production Instance configured", "The production Instance runs the built image with that kubeconfig."},
}

// addonPromotionView is the production add-on as status records it.
func addonPromotionView(p *appsv1alpha1.Project, info templateinfo.Info) *AddonPromotion {
	view := &AddonPromotion{
		DisplayName:   addonrequests.ProductionDisplayName(p),
		BindingNote:   addonBindingNote,
		RollbackNote:  addonRollbackNote,
		PagesNote:     addonPagesNote,
		DatabaseSizes: info.DatabaseSizes,
	}
	status := p.Status.ProductionAddon
	if status != nil {
		view.Request, view.Author, view.Addon = status.Request, status.Author, status.Addon
		view.Phase, view.Message, view.KubeconfigSecret = status.Phase, status.Message, status.KubeconfigSecret
		if status.DisplayName != "" {
			view.DisplayName = status.DisplayName
		}
	}
	reached := true
	for _, step := range addonPromotionSteps {
		row := PromotionStep{Name: step.name, State: "pending", Message: step.pending}
		var condition *metav1.Condition
		if status != nil {
			condition = apimeta.FindStatusCondition(status.Conditions, step.condition)
		}
		switch {
		case !reached || condition == nil:
		case condition.Status == metav1.ConditionTrue:
			row.State, row.Message = "done", condition.Message
		case condition.Reason == "Failed":
			row.State, row.Message = "failed", condition.Message
			reached = false
		default:
			row.State, row.Message = "waiting", condition.Message
			reached = false
		}
		if condition == nil {
			reached = false
		}
		view.Steps = append(view.Steps, row)
	}
	return view
}

// mayPromoteAddon asks kcp, as the caller, whether they may promote an add-on
// project: whether they may ask for an add-on here. The client it answers
// with acts as them.
func (s *server) mayPromoteAddon(ctx context.Context, call verbs.Call) (dynamic.Interface, error) {
	if s.opts.Callers == nil {
		return nil, fmt.Errorf("this server cannot act for the person who promotes, so it cannot promote an add-on project")
	}
	c, err := s.opts.Callers(call.Cluster, call.Caller)
	if err != nil {
		return nil, fmt.Errorf("acting for %s: %w", call.Caller.GetName(), err)
	}
	allowed, err := addonrequests.MayRequest(ctx, c)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, verbs.Errorf(http.StatusForbidden, "Forbidden", "%s", addonrequests.ErrNotAdmin.Error())
	}
	return c, nil
}

// ensureProductionAddon finds or asks for the project's production add-on,
// as the caller, and records it in the Project's status. A request the hub
// refused stops the promotion: its message says why, and it is never tried
// again.
func ensureProductionAddon(ctx context.Context, call verbs.Call, callers dynamic.Interface, p *appsv1alpha1.Project, images map[string]string) error {
	recorded := ""
	if p.Status.ProductionAddon != nil {
		recorded = strings.TrimSpace(p.Status.ProductionAddon.Request)
	}
	if p.Spec.Published != nil {
		if requested := strings.TrimSpace(p.Spec.Published.AddonRequest); requested != "" {
			recorded = requested
		}
	}
	ar, err := addonrequests.EnsureProduction(ctx, callers, call.Caller.GetName(), p, recorded)
	if err != nil {
		return err
	}
	if ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed {
		return &validationError{fmt.Sprintf("the hub refused the production add-on %s: %s Delete the AddonRequest %s and promote again.", ar.Name, ar.Status.Message, ar.Name)}
	}
	var approvedImages map[string]string
	if bindings.IsPublished(p) {
		approvedImages = maps.Clone(images)
	}
	if p.Status.ProductionAddon != nil && p.Status.ProductionAddon.Request == ar.Name && p.Status.ProductionAddon.RequestUID == string(ar.UID) {
		if !bindings.IsPublished(p) || maps.Equal(p.Status.ProductionAddon.PromotedImages, approvedImages) {
			return nil
		}
		record := *p.Status.ProductionAddon.DeepCopy()
		record.PromotedImages = approvedImages
		return recordProductionAddon(ctx, call.Workspace.Client, p, record)
	}
	author := ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation]
	return recordProductionAddon(ctx, call.Workspace.Client, p, appsv1alpha1.ProjectProductionAddonStatus{
		Request: ar.Name, RequestUID: string(ar.UID), DisplayName: ar.Spec.DisplayName, Author: author,
		PromotedImages: approvedImages,
	})
}

// recordProductionAddon writes the request into the Project's status,
// starting its conditions over: the reconciler fills them from the request.
func recordProductionAddon(ctx context.Context, c client.Client, p *appsv1alpha1.Project, record appsv1alpha1.ProjectProductionAddonStatus) error {
	for attempt := 0; ; attempt++ {
		next := p.DeepCopy()
		next.Status.ProductionAddon = &record
		err := c.Status().Update(ctx, next)
		if err == nil {
			*p = *next
			return nil
		}
		if attempt >= 3 || !apierrors.IsConflict(err) {
			return fmt.Errorf("recording the production add-on on the project: %w", err)
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
			return err
		}
	}
}

// dropAddonKubeconfig removes the server-kubeconfig slot from a production
// binding's values: it is the reconciler's to set, from the AddonRequest, and
// no caller's.
func dropAddonKubeconfig(values map[string]any) {
	files, _ := values[bindings.SecretFilesField].(map[string]any)
	if files == nil {
		return
	}
	delete(files, addonrequests.KubeconfigSlot)
	if len(files) == 0 {
		delete(values, bindings.SecretFilesField)
	}
}

// isRollback reports whether the release of commit is older than the one in
// production, by the order releases lists them in.
func isRollback(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project, commit string) (bool, error) {
	if productionBinding(p) == nil || strings.TrimSpace(commit) == "" {
		return false, nil
	}
	releases, err := projectReleases(ctx, reader, p)
	if err != nil {
		return false, err
	}
	live, selected := -1, -1
	for i, release := range releases.Items {
		if release.Live && live < 0 {
			live = i
		}
		if release.CommitSHA == commit && selected < 0 {
			selected = i
		}
	}
	return live >= 0 && selected > live, nil
}
