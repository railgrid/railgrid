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

// The production add-on of a project of an add-on Template.
//
// A promotion of such a project asks, as the person promoting, for the
// production add-on (an AddonRequest) and records it in the Project's status
// before it writes the production binding (virtual-workspaces/apps/release).
// From there it is the reconciler's: it reads the request through the
// export's claim on AddonRequests, mirrors it into status.productionAddon,
// and gives the production Instance the Secret the hub writes the add-on
// server's kubeconfig to. Until the hub has written it, the production
// Instance is left as it is (or not made): an add-on Template refuses
// production without the kubeconfig. The request changing wakes the
// project, so nothing waits on a clock.
//
// The reconciler never writes the request: only the person may, and it has
// no person. It never deletes it either: the production add-on outlives the
// project.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
)

// addonRequestGVK is the hub's AddonRequest, which the export claims to read.
var addonRequestGVK = extensionsv1alpha1.SchemeGroupVersion.WithKind("AddonRequest")

// productionAddon is what a pass learned of the project's production add-on.
type productionAddon struct {
	// status is status.productionAddon as it is now; nil for a project that
	// has none.
	status *appsv1alpha1.ProjectProductionAddonStatus
	// kubeconfig is the Secret the production Instance mounts the server's
	// kubeconfig from; empty while the hub has not written it.
	kubeconfig string
}

// observeProductionAddon reads the project's production AddonRequest and
// says what it is: the hub's progress, and whether the production Instance
// can be given its kubeconfig.
//
// Only status.productionAddon (written by projects/promote after passing the
// workspace-admin MayRequest gate) authorizes binding an AddonRequest. When a
// published-image Project declares spec.published.addonRequest without a
// matching admin-approved status.productionAddon.request, this fails closed
// with Reason=ApprovalRequired and returns an empty kubeconfig so no
// production Instance is created or given server credentials without admin
// promotion.
func observeProductionAddon(ctx context.Context, c client.Client, p *appsv1alpha1.Project) productionAddon {
	if p.Spec.Published != nil {
		if req := strings.TrimSpace(p.Spec.Published.AddonRequest); req != "" {
			if p.Status.ProductionAddon == nil || strings.TrimSpace(p.Status.ProductionAddon.Request) != req {
				status := &appsv1alpha1.ProjectProductionAddonStatus{}
				if p.Status.ProductionAddon != nil {
					status = p.Status.ProductionAddon.DeepCopy()
				}
				status.KubeconfigSecret = ""
				setCondition(status, metav1.Condition{
					Type:    appsv1alpha1.ProductionAddonRequested,
					Status:  metav1.ConditionFalse,
					Reason:  "ApprovalRequired",
					Message: fmt.Sprintf("Binding AddonRequest %s requires workspace-admin promotion (projects/promote) to authorize the production add-on.", req),
				})
				setCondition(status, metav1.Condition{
					Type:    appsv1alpha1.ProductionAddonKubeconfigReady,
					Status:  metav1.ConditionFalse,
					Reason:  "WaitingForRequest",
					Message: "The kubeconfig is written once a workspace admin promotes this project.",
				})
				return productionAddon{status: status}
			}
		}
	}
	if p.Status.ProductionAddon == nil || strings.TrimSpace(p.Status.ProductionAddon.Request) == "" {
		return productionAddon{}
	}
	status := p.Status.ProductionAddon.DeepCopy()
	requested := metav1.Condition{Type: appsv1alpha1.ProductionAddonRequested, Status: metav1.ConditionFalse}
	kubeconfig := metav1.Condition{Type: appsv1alpha1.ProductionAddonKubeconfigReady, Status: metav1.ConditionFalse}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(addonRequestGVK)
	err := c.Get(ctx, types.NamespacedName{Name: status.Request}, obj)
	var ar extensionsv1alpha1.AddonRequest
	if err == nil {
		err = runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &ar)
	}
	switch {
	case apierrors.IsNotFound(err):
		requested.Reason = "Deleted"
		requested.Message = fmt.Sprintf("The AddonRequest %s is gone, and with it the production add-on. Promote again to ask for a new one.", status.Request)
	case err != nil:
		requested.Reason = "Unreadable"
		requested.Message = fmt.Sprintf("The AddonRequest %s cannot be read: %v", status.Request, err)
	case !addonrequests.IsProductionOf(&ar, p.Name):
		requested.Reason = "Failed"
		requested.Message = fmt.Sprintf("The AddonRequest %s is not this project's production add-on.", status.Request)
	case ar.DeletionTimestamp != nil:
		requested.Reason = "Deleting"
		requested.Message = fmt.Sprintf("The AddonRequest %s is being deleted; it waits while another workspace binds the add-on.", status.Request)
	default:
		status.RequestUID = string(ar.UID)
		status.Addon, status.Phase, status.Message = ar.Status.Addon, ar.Status.Phase, ar.Status.Message
		status.KubeconfigSecret = ar.Status.KubeconfigSecret
		if ar.Spec.DisplayName != "" {
			status.DisplayName = ar.Spec.DisplayName
		}
		if author := ar.Annotations[extensionsv1alpha1.AddonRequestAuthorAnnotation]; author != "" {
			status.Author = author
		}
		switch {
		case ar.Status.Phase == extensionsv1alpha1.AddonRequestPhaseFailed:
			requested.Reason = "Failed"
			requested.Message = fmt.Sprintf("The hub refused the production add-on: %s Delete the AddonRequest %s and promote again.", ar.Status.Message, ar.Name)
		case ar.Status.Addon == "":
			requested.Reason = "WaitingForHub"
			requested.Message = fmt.Sprintf("The hub has not taken up the AddonRequest %s yet.", ar.Name)
		default:
			requested.Status, requested.Reason = metav1.ConditionTrue, "Requested"
			requested.Message = fmt.Sprintf("The hub is making the add-on %s, asked for by %s.", ar.Status.Addon, status.Author)
		}
	}
	if requested.Status == metav1.ConditionTrue {
		if status.KubeconfigSecret != "" {
			kubeconfig.Status, kubeconfig.Reason = metav1.ConditionTrue, "Written"
			kubeconfig.Message = fmt.Sprintf("The add-on server's kubeconfig is in the Secret %s.", status.KubeconfigSecret)
		} else {
			kubeconfig.Reason = "WaitingForHub"
			kubeconfig.Message = "The hub is writing the add-on server's kubeconfig into this workspace: " + strings.TrimSpace(status.Message)
		}
	} else {
		status.KubeconfigSecret = ""
		kubeconfig.Reason, kubeconfig.Message = "WaitingForRequest", "The kubeconfig is written once the hub has taken up the request."
	}
	setCondition(status, requested)
	setCondition(status, kubeconfig)
	return productionAddon{status: status, kubeconfig: status.KubeconfigSecret}
}

// setCondition sets c on status, keeping its transition time while its
// status does not change.
func setCondition(status *appsv1alpha1.ProjectProductionAddonStatus, c metav1.Condition) {
	apimeta.SetStatusCondition(&status.Conditions, c)
}

// configured records whether the production Instance was given the
// kubeconfig: instance is its name, ok whether it now carries it.
func (a productionAddon) configured(instance string, ok bool) {
	if a.status == nil {
		return
	}
	c := metav1.Condition{Type: appsv1alpha1.ProductionAddonInstanceConfigured, Status: metav1.ConditionFalse, Reason: "WaitingForKubeconfig",
		Message: fmt.Sprintf("The production Instance %s is made, or rolled, once the add-on server's kubeconfig is written.", instance)}
	if !ok {
		if req := apimeta.FindStatusCondition(a.status.Conditions, appsv1alpha1.ProductionAddonRequested); req != nil && req.Reason == "ApprovalRequired" {
			c.Reason = "ApprovalRequired"
			c.Message = fmt.Sprintf("The production Instance %s is not created or updated until a workspace admin promotes this project.", instance)
		}
	}
	if ok {
		c.Status, c.Reason = metav1.ConditionTrue, "Configured"
		c.Message = fmt.Sprintf("The production Instance %s runs the promoted image with the kubeconfig in %s; its server installs and publishes the add-on when it starts.", instance, a.kubeconfig)
	}
	setCondition(a.status, c)
}

// configuredProblem records why the production Instance was not configured.
func (a productionAddon) configuredProblem(reason, message string) {
	if a.status == nil {
		return
	}
	setCondition(a.status, metav1.Condition{
		Type:    appsv1alpha1.ProductionAddonInstanceConfigured,
		Status:  metav1.ConditionFalse,
		Reason:  reason,
		Message: message,
	})
}

// withKubeconfig is the production binding with the add-on server's
// kubeconfig in its secret-file slot.
func withKubeconfig(binding appsv1alpha1.ProjectProviderBindingSpec, secret string) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	values, err := bindings.Values(binding)
	if err != nil {
		return binding, err
	}
	files, _ := values[bindings.SecretFilesField].(map[string]any)
	if files == nil {
		files = map[string]any{}
	}
	files[addonrequests.KubeconfigSlot] = secret
	values[bindings.SecretFilesField] = files
	raw, err := json.Marshal(values)
	if err != nil {
		return binding, fmt.Errorf("binding %q values: %w", binding.Name, err)
	}
	binding.Values.Raw = raw
	return binding, nil
}
