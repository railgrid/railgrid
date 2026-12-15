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
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
)

// Reasons of a RequirementsReady condition that is not True.
const (
	// ReasonUnknownAddon: the catalog has no add-on of this name and
	// spec.custom is not set.
	ReasonUnknownAddon = "UnknownAddon"
	// ReasonPlatformNotFound: spec.platformRef names no Platform.
	ReasonPlatformNotFound = "PlatformNotFound"
	// ReasonPlatformNotReady: the Platform is not Ready, so kcp may not be
	// running.
	ReasonPlatformNotReady = "PlatformNotReady"
	// ReasonRequiredAddonsNotAvailable: an add-on this one requires (or an
	// installed optional add-on waited on before initial init) is not
	// installed for the Platform, or not Available yet.
	ReasonRequiredAddonsNotAvailable = "RequiredAddonsNotAvailable"
	// ReasonRuntimeClusterNotFound and ReasonRuntimeClusterNotReady: the
	// RuntimeCluster the add-on deploys to.
	ReasonRuntimeClusterNotFound = "RuntimeClusterNotFound"
	ReasonRuntimeClusterNotReady = "RuntimeClusterNotReady"
	// ReasonWorkspaceNotReady: kcp does not have the add-on's workspace
	// yet. The hub creates it.
	ReasonWorkspaceNotReady = "WorkspaceNotReady"
)

// kcp is not watched from the hosting cluster: it is polled, the
// controller's one poll. workspacePoll is how often kcp is asked for a
// workspace that is not there yet, workspaceRecheck how often it is asked
// again for one that is.
const (
	workspacePoll    = 10 * time.Second
	workspaceRecheck = 5 * time.Minute
)

// reconcileRequirements resolves what the add-on is installed into and sets
// RequirementsReady: the catalog's entry, the Platform (Ready), the add-ons
// this one requires (Available), its RuntimeCluster (Ready) and its kcp
// workspace. workspacePending says the workspace is the only thing missing.
func (r *Reconciler) reconcileRequirements(ctx context.Context, p *pass) (s step, workspacePending bool, err error) {
	const condition = operatorv1alpha1.PlatformAddonConditionRequirementsReady
	addon := p.addon

	entry, known := entryFor(addon)
	if !known {
		return p.unsatisfied(condition, ReasonUnknownAddon, fmt.Sprintf(
			"The operator knows no add-on %q: its catalog has %s. An add-on of your own needs spec.custom and spec.image",
			addon.Name, strings.Join(catalog.Names(), ", "))), false, nil
	}
	p.entry = entry

	platform := &operatorv1alpha1.Platform{}
	err = r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: addon.Spec.PlatformRef.Name}, platform)
	if apierrors.IsNotFound(err) {
		return p.unsatisfied(condition, ReasonPlatformNotFound, fmt.Sprintf(
			"Platform %s does not exist in namespace %s", addon.Spec.PlatformRef.Name, addon.Namespace)), false, nil
	}
	if err != nil {
		return step{}, false, err
	}
	p.platform = platform
	// kcp is only guaranteed to run once the whole Platform is Ready: with
	// embedded kcp its admin kubeconfig exists before the hub that is kcp.
	if message, ready := readyAtGeneration(platform.Status.Conditions, platform.Generation); !ready {
		return p.unsatisfied(condition, ReasonPlatformNotReady, fmt.Sprintf("Platform %s is not Ready: %s", platform.Name, message)), false, nil
	}
	if platform.Status.KCP == nil || platform.Status.KCP.AdminKubeconfigSecretRef == nil {
		return p.unsatisfied(condition, ReasonPlatformNotReady, fmt.Sprintf("Platform %s reports no admin kubeconfig for kcp", platform.Name)), false, nil
	}

	if missingRequired, waitingOptional, err := r.missingRequirements(ctx, p); err != nil {
		return step{}, false, err
	} else if len(missingRequired) > 0 {
		allMissing := make([]string, 0, len(missingRequired)+len(waitingOptional))
		allMissing = append(allMissing, missingRequired...)
		allMissing = append(allMissing, waitingOptional...)
		return p.unsatisfied(condition, ReasonRequiredAddonsNotAvailable, fmt.Sprintf(
			"The %s add-on requires %s: %s", addon.Name, strings.Join(entry.Requires, ", "), strings.Join(allMissing, "; "))), false, nil
	} else if len(waitingOptional) > 0 {
		return p.unsatisfied(condition, ReasonRequiredAddonsNotAvailable, fmt.Sprintf(
			"The %s add-on is waiting for optional add-ons: %s", addon.Name, strings.Join(waitingOptional, "; "))), false, nil
	}

	if blocked, err := r.resolveRuntimeCluster(ctx, p); err != nil || blocked != nil {
		return ptrStep(blocked), false, err
	}

	ref := platform.Status.KCP.AdminKubeconfigSecretRef
	secret := &corev1.Secret{}
	err = r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: ref.Name}, secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return step{}, false, err
	}
	p.adminKubeconfig = secret.Data[ref.Key]
	if len(p.adminKubeconfig) == 0 {
		return p.unsatisfied(condition, ReasonPlatformNotReady, fmt.Sprintf(
			"Secret %s has no kcp admin kubeconfig under %q yet", ref.Name, ref.Key)), false, nil
	}

	// Until init has run, kcp is asked on every pass. After that it is asked
	// once every workspaceRecheck, and a pass is made at least that often: a
	// workspace that is lost after init is noticed then. The passes in
	// between (every Secret of the namespace changing makes one) take the
	// last answer, so that they cost kcp nothing and a kcp that does not
	// answer holds no worker for them.
	initialized := addon.Status.InitHash != ""
	key := client.ObjectKeyFromObject(addon)
	if !initialized {
		r.workspaceAsked.Delete(key)
	} else if asked, ok := r.workspaceAsked.Load(key); ok {
		if since := r.now().Sub(asked.(time.Time)); since >= 0 && since < workspaceRecheck {
			s = p.satisfied(condition, "", "")
			s.after = workspaceRecheck - since
			return s, false, nil
		}
	}
	state, message, err := r.kcp.Workspace(ctx, p.adminKubeconfig, entry.Workspace())
	if initialized {
		r.workspaceAsked.Store(key, r.now())
	}
	switch {
	case initialized && state == WorkspaceGone && err == nil:
		// kcp says the workspace is not there: what init wrote into it
		// went with it. When the hub makes it again, init runs again: its
		// record and its Job go. Nothing less certain than this NotFound
		// does that.
		if err := r.jobs().DeleteSuperseded(ctx, addon, jobLabels(addon, componentInit), ""); err != nil {
			return step{}, false, err
		}
		addon.Status.InitHash = ""
		r.workspaceAsked.Delete(key)
		message += ". The add-on was initialized into a workspace that is no longer there; init runs again once it is"
	case initialized && (err != nil || state != WorkspaceReady):
		// kcp not answering, or answering what does not say the workspace
		// is gone (a Forbidden, a phase, an Addon not served for a moment),
		// takes nothing from a server that runs: it is asked again later.
		if err != nil {
			message = err.Error()
		}
		ctrl.LoggerFrom(ctx).V(2).Info("kcp did not confirm the workspace of an initialized add-on; asking again later", "workspace", entry.Workspace(), "answer", message)
		s = p.satisfied(condition, "", "")
		s.after = workspaceRecheck
		return s, false, nil
	case err != nil:
		// Not an error of this cluster's API: it is asked again, at the
		// poll's pace.
		message = fmt.Sprintf("kcp did not answer for workspace %s: %v", entry.Workspace(), err)
	}
	if state != WorkspaceReady || err != nil {
		s = p.unsatisfied(condition, ReasonWorkspaceNotReady, message)
		s.after = workspacePoll
		return s, true, nil
	}
	s = p.satisfied(condition, "", "")
	s.after = workspaceRecheck
	return s, false, nil
}

func ptrStep(s *step) step {
	if s == nil {
		return step{}
	}
	return *s
}

// readyAtGeneration reports whether conditions hold a Ready condition that
// is True for generation, and what it says when not.
func readyAtGeneration(conditions []metav1.Condition, generation int64) (message string, ready bool) {
	condition := meta.FindStatusCondition(conditions, operatorv1alpha1.ConditionReady)
	switch {
	case condition == nil:
		return "it has not been reconciled yet", false
	case condition.ObservedGeneration != generation:
		return "its current spec has not been reconciled yet", false
	case condition.Status != metav1.ConditionTrue:
		return fmt.Sprintf("%s: %s", condition.Reason, condition.Message), false
	}
	return "", true
}

// missingRequirements says, for each required add-on (and each installed
// optional add-on before initial init), what keeps it from being counted on,
// and records published optional add-ons on the same Platform in p.optionalAvailable.
func (r *Reconciler) missingRequirements(ctx context.Context, p *pass) (missingRequired, waitingOptional []string, err error) {
	if len(p.entry.Requires) == 0 && len(p.entry.OptionalRequires) == 0 {
		return nil, nil, nil
	}
	var addons operatorv1alpha1.PlatformAddonList
	if err := r.client.List(ctx, &addons, client.InNamespace(p.addon.Namespace)); err != nil {
		return nil, nil, err
	}
	findAddon := func(name string) *operatorv1alpha1.PlatformAddon {
		for i := range addons.Items {
			if addons.Items[i].Name == name && addons.Items[i].Spec.PlatformRef.Name == p.addon.Spec.PlatformRef.Name {
				return &addons.Items[i]
			}
		}
		return nil
	}
	for _, name := range p.entry.Requires {
		found := findAddon(name)
		switch {
		case found == nil:
			missingRequired = append(missingRequired, fmt.Sprintf("there is no PlatformAddon %s for Platform %s", name, p.addon.Spec.PlatformRef.Name))
		case !found.DeletionTimestamp.IsZero():
			missingRequired = append(missingRequired, fmt.Sprintf("PlatformAddon %s is being deleted", name))
		case !meta.IsStatusConditionTrue(found.Status.Conditions, operatorv1alpha1.PlatformAddonConditionAvailable):
			missingRequired = append(missingRequired, fmt.Sprintf("PlatformAddon %s is not Available yet", name))
		}
	}
	alreadyInitialized := p.addon.Status.InitHash != ""
	for _, name := range p.entry.OptionalRequires {
		found := findAddon(name)
		if found == nil {
			continue
		}
		if !alreadyInitialized {
			if !found.DeletionTimestamp.IsZero() {
				continue
			}
			if !meta.IsStatusConditionTrue(found.Status.Conditions, operatorv1alpha1.PlatformAddonConditionAvailable) {
				waitingOptional = append(waitingOptional, fmt.Sprintf("PlatformAddon %s is not Available yet", name))
				continue
			}
			p.optionalAvailable = append(p.optionalAvailable, name)
			continue
		}
		// Keep an already-initialized add-on unblocked while an optional
		// dependency installs or restarts, and track published exports so
		// init reruns once a new optional export is ready or a deleted one goes away.
		if meta.IsStatusConditionTrue(found.Status.Conditions, operatorv1alpha1.PlatformAddonConditionAvailable) ||
			meta.IsStatusConditionTrue(found.Status.Conditions, operatorv1alpha1.PlatformAddonConditionInitialized) ||
			found.Status.InitHash != "" {
			p.optionalAvailable = append(p.optionalAvailable, name)
		}
	}
	slices.Sort(p.optionalAvailable)
	return missingRequired, waitingOptional, nil
}

// resolveRuntimeCluster finds the RuntimeCluster of an add-on that runs on
// one. It returns a step when the pass stops here.
func (r *Reconciler) resolveRuntimeCluster(ctx context.Context, p *pass) (*step, error) {
	const condition = operatorv1alpha1.PlatformAddonConditionRequirementsReady
	ref := p.addon.Spec.RuntimeClusterRef
	if !p.entry.RuntimeCluster {
		if ref != nil {
			s := p.unsatisfied(condition, ReasonInvalidSpec, fmt.Sprintf(
				"The %s add-on runs on no runtime cluster: remove spec.runtimeClusterRef", p.addon.Name))
			return &s, nil
		}
		return nil, nil
	}
	if ref == nil {
		s := p.unsatisfied(condition, ReasonRuntimeClusterNotFound, fmt.Sprintf(
			"The %s add-on runs its workloads on a RuntimeCluster: set spec.runtimeClusterRef", p.addon.Name))
		return &s, nil
	}
	cluster := &operatorv1alpha1.RuntimeCluster{}
	err := r.client.Get(ctx, client.ObjectKey{Namespace: p.addon.Namespace, Name: ref.Name}, cluster)
	if apierrors.IsNotFound(err) {
		s := p.unsatisfied(condition, ReasonRuntimeClusterNotFound, fmt.Sprintf(
			"RuntimeCluster %s does not exist in namespace %s", ref.Name, p.addon.Namespace))
		return &s, nil
	}
	if err != nil {
		return nil, err
	}
	if message, ready := readyAtGeneration(cluster.Status.Conditions, cluster.Generation); !ready {
		s := p.unsatisfied(condition, ReasonRuntimeClusterNotReady, fmt.Sprintf("RuntimeCluster %s is not Ready: %s", cluster.Name, message))
		return &s, nil
	}
	// The add-on mounts the kubeconfig the RuntimeCluster reports, which
	// is the operator's own for a local cluster.
	if cluster.Status.KubeconfigSecretRef == nil {
		s := p.unsatisfied(condition, ReasonRuntimeClusterNotReady, fmt.Sprintf("RuntimeCluster %s reports no kubeconfig in status.kubeconfigSecretRef yet", cluster.Name))
		return &s, nil
	}
	p.runtime = cluster
	return nil, nil
}
