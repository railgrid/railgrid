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

package project

// The project's actions token, in its running application.
//
// While the project has an approved action in force (utils/integrations),
// every development Instance the actions overlay is laid on is handed a
// short-lived token of the Project's ServiceAccount, through
// infrastructure's actions-credential verb, as a production Instance is
// handed its pull credential (pullcredential.go). infrastructure keeps it
// beside the workload, where the application reads it at
// RAILGRID_ACTIONS_TOKEN_FILE. The add-on keeps no copy: it mints a new one
// when the one handed over is half spent.
//
// The token's expiry is the one clock, and it is recorded on the Instance
// (integrations.DeliveredAnnotation): the reconciler asks to be woken when
// half of the token's life is left (integrations.TokenRefreshBefore), a
// system outside kcp's pace. With no action in force, an Instance that was
// handed a token is cleared, and the record goes with it.

import (
	"context"
	"errors"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// Minter hands out a token of a Project's ServiceAccount
// (workloadidentity.Identities).
type Minter interface {
	Mint(ctx context.Context, cluster string, owner client.Object) (string, time.Time, error)
}

// actionsTokenResult is what one hand-over pass decided.
type actionsTokenResult struct {
	// problem says what is wrong, for the log; empty when all is well.
	problem string
	// retry asks for the controller's backoff.
	retry bool
	// refreshIn is when the token is to be handed over again; zero when
	// there is none to keep.
	refreshIn time.Duration
}

// projectToken mints the project's token at most once a pass: the
// project's Instances that need one in the same pass share it.
type projectToken struct {
	minter  Minter
	cluster string
	project *appsv1alpha1.Project

	minted  bool
	token   string
	expires time.Time
	err     error
}

func (t *projectToken) get(ctx context.Context) (string, time.Time, error) {
	if !t.minted {
		t.token, t.expires, t.err = t.minter.Mint(ctx, t.cluster, t.project)
		t.minted = true
	}
	return t.token, t.expires, t.err
}

// ensureActionsToken keeps one Instance's token: handed over again when half
// its life is gone, cleared when the overlay is off it. overlaid says the
// actions overlay is laid on the Instance: the project has an action in
// force and the Instance is its development sandbox.
func (r *Reconciler) ensureActionsToken(ctx context.Context, ws Workspace, token *projectToken, overlaid bool, inst *unstructured.Unstructured) actionsTokenResult {
	if inst == nil {
		return actionsTokenResult{}
	}
	until, delivered := integrations.DeliveredUntil(inst)
	if !overlaid {
		if !delivered {
			return actionsTokenResult{}
		}
		if err := integrations.Clear(ctx, ws.GetConfig(), inst.GetName()); err != nil {
			return actionsTokenResult{problem: "clearing the actions token: " + err.Error(), retry: true}
		}
		if err := recordDelivered(ctx, ws.GetClient(), inst, ""); err != nil {
			return actionsTokenResult{problem: "recording the actions token cleared: " + err.Error(), retry: true}
		}
		return actionsTokenResult{}
	}
	if r.Tokens == nil {
		return actionsTokenResult{}
	}

	now := r.now()
	if delivered {
		if due, in := integrations.TokenDue(until, now); !due {
			return actionsTokenResult{refreshIn: in}
		}
	}
	value, expires, err := token.get(ctx)
	if err != nil {
		// A ServiceAccount not created yet is no failure: its creation is
		// recorded on the Project's status, which wakes this project.
		return actionsTokenResult{problem: "minting the actions token: " + err.Error(), retry: !errors.Is(err, workloadidentity.ErrNotReady)}
	}
	if err := integrations.HandOver(ctx, ws.GetConfig(), inst.GetName(), value, expires); err != nil {
		return actionsTokenResult{problem: "handing the actions token to infrastructure: " + err.Error(), retry: true}
	}
	if err := recordDelivered(ctx, ws.GetClient(), inst, expires.UTC().Format(time.RFC3339)); err != nil {
		return actionsTokenResult{problem: "recording the actions token handed over: " + err.Error(), retry: true}
	}
	_, in := integrations.TokenDue(expires, now)
	return actionsTokenResult{refreshIn: max(in, time.Second)}
}

// recordDelivered sets the Instance's record of the token handed over to
// expires, or removes it when expires is empty.
func recordDelivered(ctx context.Context, c client.Client, inst *unstructured.Unstructured, expires string) error {
	for attempt := 1; ; attempt++ {
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(inst.GroupVersionKind())
		if err := c.Get(ctx, types.NamespacedName{Name: inst.GetName()}, current); err != nil {
			return err
		}
		annotations := current.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		if expires == "" {
			delete(annotations, integrations.DeliveredAnnotation)
		} else {
			annotations[integrations.DeliveredAnnotation] = expires
		}
		current.SetAnnotations(annotations)
		err := c.Update(ctx, current)
		if err == nil {
			inst.Object = current.Object
			return nil
		}
		if !apierrors.IsConflict(err) || attempt >= convergeAttempts {
			return err
		}
	}
}

// actionsOverlay is what the development sandbox is told about the
// project's actions: nil while none is in force.
func (r *Reconciler) actionsOverlay(cluster string, p *appsv1alpha1.Project) *bindings.Actions {
	if !integrations.HasActiveAction(p) {
		return nil
	}
	return &bindings.Actions{BaseURL: integrations.BaseURL(r.ActionsExternalURL, cluster, p), CABundle: r.ActionsCABundle}
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
