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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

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
