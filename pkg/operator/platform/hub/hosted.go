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

package hub

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/jobrunner"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// initSettle is how long an init Job that succeeded counts as in flight
// while its add-on has not recorded it in status.initHash. The add-on
// controller records it in the pass that writes the add-on's HostedAddon, so
// the wait normally ends with that pass; initSettle ends it for an add-on
// whose pass does not get there (its requirements went away meanwhile).
const initSettle = time.Minute

// initsInFlight are the add-ons of the Platform whose init is in flight,
// sorted: its Job runs, or it succeeded and the add-on controller has not
// recorded it yet, which is when a hosted add-on's HostedAddon is still to
// come. A Job that failed is not in flight, so an add-on whose init keeps
// failing holds nothing up, and a Job ends within the deadline the add-on
// controller gives it. recheck, when set, is when initSettle ends the wait
// for a Job that nothing else will.
func (r *reconciler) initsInFlight(ctx context.Context, p *operatorv1alpha1.Platform) (names []string, recheck time.Duration, err error) {
	var jobs batchv1.JobList
	if err := r.deps.Client.List(ctx, &jobs, client.InNamespace(p.Namespace), client.MatchingLabels{
		resources.LabelPlatform:  p.Name,
		resources.LabelComponent: resources.ComponentAddonInit,
	}); err != nil {
		return nil, 0, fmt.Errorf("listing the init Jobs of Platform %s/%s's add-ons: %w", p.Namespace, p.Name, err)
	}
	for i := range jobs.Items {
		job := &jobs.Items[i]
		name := job.Labels[resources.LabelAddon]
		if !job.DeletionTimestamp.IsZero() || slices.Contains(names, name) {
			continue
		}
		finished := jobrunner.Finished(job)
		switch {
		case finished == nil:
			names = append(names, name)
		case finished.Type == batchv1.JobComplete:
			left := initSettle - r.now().Sub(finished.LastTransitionTime.Time)
			if left <= 0 {
				continue
			}
			addon := &operatorv1alpha1.PlatformAddon{}
			if err := r.deps.Client.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: name}, addon); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				return nil, 0, fmt.Errorf("getting PlatformAddon %s/%s: %w", p.Namespace, name, err)
			}
			if !addon.DeletionTimestamp.IsZero() || !metav1.IsControlledBy(job, addon) {
				continue
			}
			if addon.Status.InitHash != "" && resources.AddonInitJobName(addon, addon.Status.InitHash) == job.Name {
				continue
			}
			names = append(names, name)
			if recheck == 0 || left < recheck {
				recheck = left
			}
		}
	}
	sort.Strings(names)
	return names, recheck, nil
}

// hostedNow are the add-ons the hub's workload hosts as the cluster has it,
// with their hashes; none when there is no workload yet.
func (r *reconciler) hostedNow(ctx context.Context, p *operatorv1alpha1.Platform) (map[string]string, error) {
	key := client.ObjectKey{Namespace: p.Namespace, Name: resources.HubWorkloadName(p)}
	var (
		template *corev1.PodTemplateSpec
		err      error
	)
	if p.Spec.KCP.Embedded != nil {
		sts := &appsv1.StatefulSet{}
		err, template = r.deps.Client.Get(ctx, key, sts), &sts.Spec.Template
	} else {
		deployment := &appsv1.Deployment{}
		err, template = r.deps.Client.Get(ctx, key, deployment), &deployment.Spec.Template
	}
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the hub's workload %s: %w", key, err)
	}
	return resources.ParseHostedAddons(template.Annotations[resources.AnnotationHostedAddons]), nil
}

// holdNew takes out of requested the add-ons the hub does not host yet
// (hostedNow) while an add-on's init is in flight, and says so. Taking one
// in rolls the hub, and with embedded kcp that takes kcp from under the init
// that runs; and the add-ons that initialize together are then rolled out
// together, once, instead of one rollout each. An add-on the hub hosts
// already stays as its HostedAddon has it.
func holdNew(requested []resources.HostedAddon, hostedNow map[string]string, inFlight []string) ([]resources.HostedAddon, string) {
	if len(inFlight) == 0 {
		return requested, ""
	}
	var (
		kept []resources.HostedAddon
		held []string
	)
	for _, h := range requested {
		if _, hosts := hostedNow[h.Name]; !hosts {
			held = append(held, h.Name)
			continue
		}
		kept = append(kept, h)
	}
	if len(held) == 0 {
		return kept, ""
	}
	return kept, fmt.Sprintf("the hub takes in the add-on(s) %s once the init of %s has ended: it is rolled out once for the add-ons that initialize together, and not under an init that runs",
		strings.Join(held, ", "), strings.Join(inFlight, ", "))
}

// initJobs selects the init Jobs of add-ons.
var initJobs = predicate.NewPredicateFuncs(func(obj client.Object) bool {
	return obj.GetLabels()[resources.LabelComponent] == resources.ComponentAddonInit
})

// platformOfInitJob maps an add-on's init Job to the Platform the add-on
// runs for.
func platformOfInitJob(_ context.Context, obj client.Object) []reconcile.Request {
	name := obj.GetLabels()[resources.LabelPlatform]
	if name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}}}
}

// initRecorded passes the update in which an add-on's status.initHash
// changes: the add-on controller recorded an init.
var initRecorded = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		before, ok := e.ObjectOld.(*operatorv1alpha1.PlatformAddon)
		after, ok2 := e.ObjectNew.(*operatorv1alpha1.PlatformAddon)
		return ok && ok2 && before.Status.InitHash != after.Status.InitHash
	},
}

// hostedAddons are the add-ons the Platform's add-on controller asked the
// hub to host (their HostedAddon ConfigMaps), sorted by name. A ConfigMap
// that does not decode is left out and said why.
func (r *reconciler) hostedAddons(ctx context.Context, p *operatorv1alpha1.Platform) ([]resources.HostedAddon, []string, error) {
	var maps corev1.ConfigMapList
	if err := r.deps.Client.List(ctx, &maps, client.InNamespace(p.Namespace), client.MatchingLabels{resources.LabelHostedIn: p.Name}); err != nil {
		return nil, nil, fmt.Errorf("listing the hosted add-ons of Platform %s/%s: %w", p.Namespace, p.Name, err)
	}
	var (
		hosted []resources.HostedAddon
		notes  []string
	)
	for i := range maps.Items {
		h, err := resources.DecodeHostedAddon(&maps.Items[i])
		if err != nil {
			notes = append(notes, err.Error())
			continue
		}
		hosted = append(hosted, h)
	}
	sort.Slice(hosted, func(i, j int) bool { return hosted[i].Name < hosted[j].Name })
	return hosted, notes, nil
}

// acceptHosted is which of the hosted add-ons fit into the hub's container
// as it is without them (base, with the pod's volumes): an add-on whose
// variable, volume or mount path the hub or an add-on before it has, set
// otherwise, is left out and said why. The same one twice is one: the
// shared files and the variables every add-on of a Platform is given alike.
func acceptHosted(base corev1.Container, volumes []corev1.Volume, hosted []resources.HostedAddon) ([]resources.HostedAddon, []string) {
	env, mounts := slices.Clone(base.Env), slices.Clone(base.VolumeMounts)
	volumes = slices.Clone(volumes)
	var (
		accepted []resources.HostedAddon
		notes    []string
	)
	for _, h := range hosted {
		if conflict := hostedConflict(env, volumes, mounts, h); conflict != "" {
			notes = append(notes, fmt.Sprintf("the hub does not host the %s add-on: %s", h.Name, conflict))
			continue
		}
		env, volumes, mounts = mergeHosted(env, volumes, mounts, h)
		accepted = append(accepted, h)
	}
	return accepted, notes
}

func hostedConflict(env []corev1.EnvVar, volumes []corev1.Volume, mounts []corev1.VolumeMount, h resources.HostedAddon) string {
	for _, v := range h.Env {
		if i := slices.IndexFunc(env, func(have corev1.EnvVar) bool { return have.Name == v.Name }); i >= 0 && !equality.Semantic.DeepEqual(env[i], v) {
			return fmt.Sprintf("its variable %s is set otherwise in the hub's container", v.Name)
		}
	}
	for _, v := range h.Volumes {
		if i := slices.IndexFunc(volumes, func(have corev1.Volume) bool { return have.Name == v.Name }); i >= 0 && !equality.Semantic.DeepEqual(volumes[i], v) {
			return fmt.Sprintf("its volume %s is another one in the hub's pod", v.Name)
		}
	}
	for _, m := range h.VolumeMounts {
		if i := slices.IndexFunc(mounts, func(have corev1.VolumeMount) bool { return have.MountPath == m.MountPath }); i >= 0 && !equality.Semantic.DeepEqual(mounts[i], m) {
			return fmt.Sprintf("its mount path %s is taken in the hub's container", m.MountPath)
		}
	}
	return ""
}

// mergeHosted adds a hosted add-on's variables, volumes and mounts that are
// not there already.
func mergeHosted(env []corev1.EnvVar, volumes []corev1.Volume, mounts []corev1.VolumeMount, h resources.HostedAddon) ([]corev1.EnvVar, []corev1.Volume, []corev1.VolumeMount) {
	for _, v := range h.Env {
		if !slices.ContainsFunc(env, func(have corev1.EnvVar) bool { return have.Name == v.Name }) {
			env = append(env, v)
		}
	}
	for _, v := range h.Volumes {
		if !slices.ContainsFunc(volumes, func(have corev1.Volume) bool { return have.Name == v.Name }) {
			volumes = append(volumes, v)
		}
	}
	for _, m := range h.VolumeMounts {
		if !slices.ContainsFunc(mounts, func(have corev1.VolumeMount) bool { return have.MountPath == m.MountPath }) {
			mounts = append(mounts, m)
		}
	}
	return env, volumes, mounts
}

// hostedArgs are the hub's flags for the add-ons it hosts: which, the
// kubeconfig each runs with, and the CA kcp's client certificate is
// verified by when it forwards to them.
func hostedArgs(hosted []resources.HostedAddon) []string {
	if len(hosted) == 0 {
		return nil
	}
	names := make([]string, 0, len(hosted))
	kubeconfigs := make([]string, 0, len(hosted))
	for _, h := range hosted {
		names = append(names, h.Name)
		kubeconfigs = append(kubeconfigs, h.Name+"="+h.KubeconfigPath)
	}
	return []string{
		"--hosted-addons=" + strings.Join(names, ","),
		"--hosted-addon-kubeconfig=" + strings.Join(kubeconfigs, ","),
		"--addon-kcp-client-ca-file=" + hubTLSMount + "/" + resources.CACertKey,
	}
}

// hostedHashes is AnnotationHostedAddons's value for the hosted add-ons.
func hostedHashes(hosted []resources.HostedAddon) string {
	hashes := make(map[string]string, len(hosted))
	for _, h := range hosted {
		hashes[h.Name] = h.Hash
	}
	return resources.FormatHostedAddons(hashes)
}

// platformOfHostedAddon maps a HostedAddon ConfigMap to the Platform whose
// hub hosts it.
func platformOfHostedAddon(_ context.Context, obj client.Object) []reconcile.Request {
	name := obj.GetLabels()[resources.LabelHostedIn]
	if name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}}}
}
