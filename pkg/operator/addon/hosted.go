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
	"errors"
	"fmt"
	"path"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
	"github.com/railgrid/railgrid/pkg/operator/jobrunner"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the Available condition of an add-on that is moving between
// placements, or that the hub hosts.
const (
	// ReasonServedByHub: the hub's pods run the add-on as it is now, and
	// kcp forwards to the hub.
	ReasonServedByHub = "ServedByHub"
	// ReasonMovingToHub: the add-on's own server still serves while the hub
	// rolls out with it.
	ReasonMovingToHub = "MovingToHub"
	// ReasonMovingOutOfHub: the hub still serves while the add-on's own
	// server rolls out.
	ReasonMovingOutOfHub = "MovingOutOfHub"
	// ReasonHubRollingOut: the hub does not run the add-on as it is now yet,
	// and no server of its own serves in the meantime.
	ReasonHubRollingOut = "HubRollingOut"
)

// placement is where the add-on is served and where it is to be.
//
// An add-on changes placement without a gap: the new one is brought up
// first, then init points kcp at it (endpoint), then the old one is taken
// down. Moving into the hub, the HostedAddon ConfigMap rolls the hub, init
// runs with the hub's URL once a rolled-out hub runs the add-on, and the
// Deployment is deleted once kcp is pointed at the hub. Moving out, the
// Deployment comes up, init runs with the Service's URL once it is
// available, and the ConfigMap is deleted after.
type placement struct {
	// hub says spec.placement is Hub.
	hub bool
	// hubURL and serviceURL are the two addresses init may register.
	hubURL, serviceURL string
	// hubRunsAt is the hash at which a rolled-out hub runs the add-on;
	// empty when it does not, or is rolling out.
	hubRunsAt string
	// hubReplicas is how many pods the hub runs.
	hubReplicas int32
	// hubWaiting says what the hub's workload waits for; empty when every
	// pod of it runs the current template and is ready. The init step
	// starts no Job until then.
	hubWaiting string
	// deployment is the add-on's own server, nil when there is none, and
	// dedicatedAvailable whether it has every replica ready.
	deployment         *appsv1.Deployment
	dedicatedAvailable bool
}

// observePlacement reads where the add-on is served: the hub's workload and
// the add-on's Deployment. The hub's workload is read for an add-on with a
// server of its own as well: its init waits for the hub like any other.
func (r *Reconciler) observePlacement(ctx context.Context, p *pass) error {
	addon, platform := p.addon, p.platform
	p.placement = placement{
		hub:        addon.Spec.Placement == operatorv1alpha1.PlacementHub,
		hubURL:     resources.HostedAddonURL(platform, addon.Name),
		serviceURL: serviceURL(addon, p.entry),
	}

	key := client.ObjectKey{Namespace: addon.Namespace, Name: resources.HubWorkloadName(platform)}
	var template *corev1.PodTemplateSpec
	if platform.Spec.KCP.Embedded != nil {
		sts := &appsv1.StatefulSet{}
		if err := r.client.Get(ctx, key, sts); err != nil {
			if !apierrors.IsNotFound(err) {
				return err
			}
			p.placement.hubWaiting = fmt.Sprintf("StatefulSet %s does not exist yet", key.Name)
		} else {
			want := ptr.Deref(sts.Spec.Replicas, 1)
			template, p.placement.hubReplicas = &sts.Spec.Template, want
			s := sts.Status
			switch {
			case s.ObservedGeneration < sts.Generation:
				p.placement.hubWaiting = fmt.Sprintf("StatefulSet %s has not been observed at its current generation yet", sts.Name)
			case s.UpdatedReplicas != want:
				p.placement.hubWaiting = fmt.Sprintf("StatefulSet %s is rolling out: %d of %d replica(s) are updated", sts.Name, s.UpdatedReplicas, want)
			case s.UpdateRevision != "" && s.CurrentRevision != s.UpdateRevision:
				p.placement.hubWaiting = fmt.Sprintf("StatefulSet %s is rolling out: pods of an earlier revision are still there", sts.Name)
			case s.ReadyReplicas < want:
				p.placement.hubWaiting = fmt.Sprintf("StatefulSet %s has %d of %d replica(s) ready", sts.Name, s.ReadyReplicas, want)
			}
		}
	} else {
		deployment := &appsv1.Deployment{}
		if err := r.client.Get(ctx, key, deployment); err != nil {
			if !apierrors.IsNotFound(err) {
				return err
			}
			p.placement.hubWaiting = fmt.Sprintf("Deployment %s does not exist yet", key.Name)
		} else {
			template, p.placement.hubReplicas = &deployment.Spec.Template, ptr.Deref(deployment.Spec.Replicas, 1)
			_, p.placement.hubWaiting, _ = deploymentAvailable(deployment)
		}
	}
	if p.placement.hubWaiting == "" {
		p.placement.hubRunsAt = resources.ParseHostedAddons(template.Annotations[resources.AnnotationHostedAddons])[addon.Name]
	}

	deployment := &appsv1.Deployment{}
	switch err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: resources.AddonDeploymentName(addon)}, deployment); {
	case apierrors.IsNotFound(err):
	case err != nil:
		return err
	default:
		p.placement.deployment = deployment
		_, _, p.placement.dedicatedAvailable = deploymentAvailable(deployment)
	}
	return nil
}

// endpoint is the URL init registers: the placement asked for once it
// serves, and until then the one that does.
func (pl placement) endpoint(registered string) string {
	if pl.hub {
		switch {
		case registered == pl.hubURL, pl.hubRunsAt != "":
			return pl.hubURL
		case pl.dedicatedAvailable:
			return pl.serviceURL
		}
		return pl.hubURL
	}
	if !pl.dedicatedAvailable && registered == pl.hubURL && pl.hubRunsAt != "" {
		return pl.hubURL
	}
	return pl.serviceURL
}

// reconcileHosted has the hub run the add-on and sets Available: it keeps
// the HostedAddon ConfigMap the hub's pod is built with, and once kcp
// forwards to the hub, deletes the add-on's own server.
func (r *Reconciler) reconcileHosted(ctx context.Context, p *pass) (step, error) {
	const condition = operatorv1alpha1.PlatformAddonConditionAvailable
	addon, entry, pl := p.addon, p.entry, p.placement

	// The hub's replicas, and every hub rollout, share one volume of the
	// add-on's or none: a ReadWriteOnce claim is one pod's.
	shared := addon.Spec.Storage.Shared()
	switch {
	case addon.Spec.Storage != nil && !entry.DurableDataDirs():
		return p.unsatisfied(condition, ReasonInvalidSpec, fmt.Sprintf(
			"The %s add-on keeps no files that need a volume: remove spec.storage", addon.Name)), nil
	case addon.Spec.Storage != nil && !shared:
		return p.unsatisfied(condition, ReasonInvalidSpec, fmt.Sprintf(
			"The hub's replicas cannot share the %s add-on's ReadWriteOnce volume: set spec.storage.accessMode to ReadWriteMany, or spec.placement to Dedicated", addon.Name)), nil
	case !shared:
		if err := checkSharedFiles(entry, "In the hub, the replicas"); err != nil {
			return p.unsatisfied(condition, ReasonReplicasNotAllowed, err.Error()), nil
		}
	}

	files := hostedFiles(addon.Name)
	input, externalCA, blocked, err := r.serveInput(ctx, p, files)
	if err != nil || blocked != nil {
		return ptr.Deref(blocked, step{}), err
	}
	// The hub serves the add-on with its own certificate and believes kcp
	// by the internal CA, which the infrastructure add-on also reads.
	input.KCPClientCAFile = path.Join(resources.HubTLSDir, resources.CACertKey)
	env, err := entry.ServeEnv(input)
	if err != nil {
		return p.unsatisfied(condition, ReasonInvalidSpec, err.Error()), nil
	}
	// The hub has its own kubeconfig, port and metrics listener; the
	// add-on's kubeconfig is a flag of the hub's.
	env = slices.DeleteFunc(env, func(v corev1.EnvVar) bool {
		return v.Name == entry.KubeconfigEnv() || v.Name == catalog.PortEnv || v.Name == catalog.MetricsEnv
	})
	// A hosted add-on runs at the hub's replica count, and its durable
	// files outlive no hub rollout but on its ReadWriteMany volume: an
	// add-on with durable files is held to what more than one replica of it
	// needs (an object store for what one can hold), whatever the hub's
	// count.
	replicas := max(pl.hubReplicas, 1)
	if entry.DurableDataDirs() {
		replicas = max(replicas, 2)
	}
	if err := entry.CheckReplicas(replicas, env); err != nil {
		return p.unsatisfied(condition, ReasonReplicasNotAllowed, "In the hub: "+err.Error()), nil
	}

	volumeNote := ""
	if shared {
		if volumeNote, err = r.ensureDataClaim(ctx, addon); err != nil {
			return dataClaimStep(p, condition, err)
		}
	}
	volumes, mounts := serverVolumes(p, files, func(volume string) string {
		return resources.HostedAddonVolumeName(addon.Name, volume)
	}, len(entry.DataDirs) > 0, shared, externalCA)
	secrets, err := r.secretsHash(ctx, p, externalCA)
	if err != nil {
		return step{}, err
	}
	hosted := resources.HostedAddon{
		Name:           addon.Name,
		KubeconfigPath: path.Join(files.kubeconfig, kubeconfigFile),
		Env:            env,
		Volumes:        volumes,
		VolumeMounts:   mounts,
	}
	hash, err := jobrunner.HashOf(map[string]any{"addon": hosted, "secrets": secrets})
	if err != nil {
		return step{}, err
	}
	hosted.Hash = hash[:16]
	if err := r.applyHostedAddon(ctx, p, hosted); err != nil {
		return step{}, err
	}

	// The Service follows kcp: while kcp forwards to the add-on's own
	// server, so does the Service (its public listener).
	servedByHub := addon.Status.URL == pl.hubURL
	if servedByHub || pl.deployment == nil {
		err = r.applyHostedService(ctx, p)
	} else {
		err = r.applyService(ctx, p)
	}
	if err != nil {
		return step{}, err
	}
	if err := r.reconcilePublicRoute(ctx, p, publicRouteFor(p)); err != nil {
		if errors.Is(err, resources.ErrGatewayKindNotServed) {
			return p.unsatisfied(condition, ReasonPublicRouteNotPublished, fmt.Sprintf(
				"The %s add-on's public listener cannot be published: %v", addon.Name, err)), nil
		}
		return step{}, err
	}

	switch {
	case servedByHub && pl.hubRunsAt == hosted.Hash:
		if pl.deployment != nil {
			if err := r.client.Delete(ctx, pl.deployment); err != nil && !apierrors.IsNotFound(err) {
				return step{}, fmt.Errorf("deleting Deployment %s, which the hub replaces: %w", pl.deployment.Name, err)
			}
		}
		return p.satisfied(condition, ReasonServedByHub, fmt.Sprintf(
			"The hub's %d replica(s) serve the add-on at %s", pl.hubReplicas, pl.hubURL)+volumeNote), nil
	case !servedByHub && pl.dedicatedAvailable:
		return p.satisfied(condition, ReasonMovingToHub, fmt.Sprintf(
			"The add-on's own server serves while the hub rolls out with it (Platform %s): %s", p.platform.Name, hubWaiting(pl))), nil
	default:
		return p.unsatisfied(condition, ReasonHubRollingOut, fmt.Sprintf(
			"Waiting for the hub (Platform %s): %s", p.platform.Name, hubWaiting(pl))), nil
	}
}

// hubWaiting says what moving into the hub waits for.
func hubWaiting(pl placement) string {
	if pl.hubRunsAt == "" {
		return "its pods do not run the add-on yet; if the hub has rolled out, its HubReady condition says why it left the add-on out"
	}
	return "its pods run an earlier configuration of the add-on and are rolling out the current one"
}

// applyHostedAddon keeps the HostedAddon ConfigMap.
func (r *Reconciler) applyHostedAddon(ctx context.Context, p *pass, hosted resources.HostedAddon) error {
	data, err := resources.EncodeHostedAddon(hosted)
	if err != nil {
		return err
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: p.addon.Namespace, Name: resources.HostedAddonConfigMapName(p.addon)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, p.addon, cm, func() error {
		cm.Labels = resources.MergeLabels(cm.Labels, resources.AddonLabels(p.addon))
		cm.Labels[resources.LabelHostedIn] = p.platform.Name
		cm.Data = map[string]string{resources.HostedAddonKey: data}
		return nil
	}); err != nil {
		return fmt.Errorf("applying ConfigMap %s: %w", cm.Name, err)
	}
	return nil
}

// deleteHostedAddon takes the add-on out of the hub: the hub rolls without
// it.
func (r *Reconciler) deleteHostedAddon(ctx context.Context, addon *operatorv1alpha1.PlatformAddon) error {
	cm := &corev1.ConfigMap{}
	switch err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: resources.HostedAddonConfigMapName(addon)}, cm); {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	if err := r.client.Delete(ctx, cm); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting ConfigMap %s: %w", cm.Name, err)
	}
	return nil
}

// applyHostedService keeps the add-on's Service in front of the hub's pods,
// for the add-on's public listener, which the hub opens on the same port.
// The serving port leads to the hub's virtual workspace listener.
func (r *Reconciler) applyHostedService(ctx context.Context, p *pass) error {
	addon := p.addon
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: resources.AddonServiceName(addon)}}
	if _, err := resources.Apply(ctx, r.client, r.scheme, addon, service, func() error {
		service.Labels = resources.MergeLabels(service.Labels, resources.AddonLabels(addon))
		service.Spec.Type = corev1.ServiceTypeClusterIP
		service.Spec.SessionAffinity = corev1.ServiceAffinityNone
		service.Spec.Selector = resources.SelectorLabels(p.platform, resources.ComponentHub)
		ports := p.entry.ServicePorts()
		for i := range ports {
			if ports[i].Name == catalog.ServingPortName {
				ports[i].TargetPort = intstr.FromInt32(resources.HubPort)
				continue
			}
			ports[i].TargetPort = intstr.FromInt32(ports[i].Port)
		}
		service.Spec.Ports = ports
		return nil
	}); err != nil {
		return fmt.Errorf("applying Service %s: %w", service.Name, err)
	}
	return nil
}
