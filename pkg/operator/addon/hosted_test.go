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
	"path"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	hubURLOfEdges     = "https://railgrid-hub.railgrid-system.svc:9443/services/edges"
	serviceURLOfEdges = "https://railgrid-addon-edges.railgrid-system.svc:8088"
)

// hostedAddon is the HostedAddon the add-on controller wrote.
func (h *harness) hostedAddon(name string) (resources.HostedAddon, bool) {
	h.t.Helper()
	cm := &corev1.ConfigMap{}
	if !h.exists(resources.HostedAddonConfigMapName(testAddon(name)), cm) {
		return resources.HostedAddon{}, false
	}
	if cm.Labels[resources.LabelHostedIn] != testPlatform {
		h.t.Fatalf("ConfigMap %s is hosted in %q", cm.Name, cm.Labels[resources.LabelHostedIn])
	}
	hosted, err := resources.DecodeHostedAddon(cm)
	if err != nil {
		h.t.Fatal(err)
	}
	return hosted, true
}

// hubRuns has the hub's Deployment rolled out with the add-ons at their
// hashes, as the hub sub-reconciler and the cluster would.
func (h *harness) hubRuns(hashes map[string]string) {
	h.t.Helper()
	p := platform()
	hub := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: resources.HubWorkloadName(p)}}
	exists := h.exists(hub.Name, hub)
	hub.Labels = resources.Labels(p, resources.ComponentHub)
	hub.Spec.Replicas = ptr.To[int32](2)
	hub.Spec.Selector = &metav1.LabelSelector{MatchLabels: resources.SelectorLabels(p, resources.ComponentHub)}
	hub.Spec.Template.Labels = resources.SelectorLabels(p, resources.ComponentHub)
	hub.Spec.Template.Annotations = map[string]string{resources.AnnotationHostedAddons: resources.FormatHostedAddons(hashes)}
	hub.Spec.Template.Spec.Containers = []corev1.Container{{Name: "hub", Image: "hub"}}
	var err error
	if exists {
		err = h.client.Update(h.t.Context(), hub)
	} else {
		err = h.client.Create(h.t.Context(), hub)
	}
	if err != nil {
		h.t.Fatal(err)
	}
	hub.Status = appsv1.DeploymentStatus{ObservedGeneration: hub.Generation, Replicas: 2, UpdatedReplicas: 2, ReadyReplicas: 2, AvailableReplicas: 2}
	if err := h.client.Status().Update(h.t.Context(), hub); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) setPlacement(name string, placement operatorv1alpha1.Placement) {
	h.t.Helper()
	addon := h.addon(name)
	addon.Spec.Placement = placement
	if err := h.client.Update(h.t.Context(), addon); err != nil {
		h.t.Fatal(err)
	}
}

// An add-on moves into the hub and back without a moment in which kcp
// forwards to something that does not serve it.
func TestMovingAnAddonIntoTheHubAndOut(t *testing.T) {
	h := newHarness(t, testAddon("edges"))
	h.install("edges")
	if url := h.addon("edges").Status.URL; url != serviceURLOfEdges {
		t.Fatalf("installed at %s", url)
	}

	// Into the hub: the hub is asked to run it, and the add-on's own server
	// keeps serving until the hub does.
	h.setPlacement("edges", operatorv1alpha1.PlacementHub)
	h.reconcile("edges")
	hosted, ok := h.hostedAddon("edges")
	if !ok {
		t.Fatal("no HostedAddon for the hub")
	}
	if hosted.KubeconfigPath != "/etc/railgrid/addons/edges/kubeconfig/kubeconfig" {
		t.Errorf("kubeconfig %s", hosted.KubeconfigPath)
	}
	env := map[string]corev1.EnvVar{}
	for _, v := range hosted.Env {
		env[v.Name] = v
	}
	for _, owned := range []string{catalog.ServeKubeconfigEnv, catalog.PortEnv, "RAILGRID_EDGES_TLS_CERT_FILE"} {
		if _, set := env[owned]; set {
			t.Errorf("the hub is handed %s, which is its own", owned)
		}
	}
	if v := env["RAILGRID_HUB_EXTERNAL_URL"]; v.Value != "https://api.example.com" {
		t.Errorf("RAILGRID_HUB_EXTERNAL_URL = %+v", v)
	}
	if v := env["RAILGRID_EDGES_KCP_CLIENT_CA_FILE"]; v.Value != "/etc/railgrid/hub-tls/ca.crt" {
		t.Errorf("kcp's CA is %+v, want the hub's internal CA", v)
	}
	for _, v := range hosted.Volumes {
		if v.Name == "addon-edges-kubeconfig" && v.Secret != nil && v.Secret.SecretName == "railgrid-addon-edges-kubeconfig" {
			goto mounted
		}
	}
	t.Errorf("the kubeconfig is not among the volumes %+v", hosted.Volumes)
mounted:
	if url := h.addon("edges").Status.URL; url != serviceURLOfEdges {
		t.Fatalf("kcp was pointed at %s before the hub runs the add-on", url)
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionTrue, ReasonMovingToHub)
	if !h.exists("railgrid-addon-edges", &appsv1.Deployment{}) {
		t.Fatal("the add-on's own server went before the hub serves")
	}

	// The hub rolls out with it: init points kcp at the hub.
	h.hubRuns(map[string]string{"edges": hosted.Hash})
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionInitialized, metav1.ConditionFalse, ReasonInitRunning)
	job := h.oneJob(componentInit)
	if args := job.Spec.Template.Spec.Containers[0].Args; !containsArg(args, "--url="+hubURLOfEdges) {
		t.Fatalf("init runs with %v", args)
	}
	if !h.exists("railgrid-addon-edges", &appsv1.Deployment{}) {
		t.Fatal("the add-on's own server went before kcp was pointed at the hub")
	}
	h.finish(job, batchv1.JobComplete)
	h.reconcile("edges")
	if url := h.addon("edges").Status.URL; url != hubURLOfEdges {
		t.Fatalf("registered %s", url)
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionTrue, ReasonServedByHub)
	if h.exists("railgrid-addon-edges", &appsv1.Deployment{}) {
		t.Fatal("the add-on's own server is still there with the hub serving")
	}
	service := &corev1.Service{}
	h.get("railgrid-addon-edges", service)
	if service.Spec.Selector[resources.LabelName] != "railgrid-hub" || service.Spec.Ports[0].TargetPort.IntVal != resources.HubPort {
		t.Fatalf("the Service leads to %v:%v, want the hub", service.Spec.Selector, service.Spec.Ports[0].TargetPort)
	}

	// And out again: the server comes back, kcp is pointed at it once it is
	// available, and only then does the hub let go.
	h.setPlacement("edges", operatorv1alpha1.PlacementDedicated)
	h.reconcile("edges")
	if url := h.addon("edges").Status.URL; url != hubURLOfEdges {
		t.Fatalf("kcp was pointed at %s before the server is available", url)
	}
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionTrue, ReasonMovingOutOfHub)
	if _, ok := h.hostedAddon("edges"); !ok {
		t.Fatal("the hub was let go before the server serves")
	}
	h.rollOut("edges")
	h.reconcile("edges")
	job = h.oneJob(componentInit)
	if args := job.Spec.Template.Spec.Containers[0].Args; !containsArg(args, "--url="+serviceURLOfEdges) {
		t.Fatalf("init runs with %v", args)
	}
	if _, ok := h.hostedAddon("edges"); !ok {
		t.Fatal("the hub was let go before kcp was pointed at the server")
	}
	h.finish(job, batchv1.JobComplete)
	h.reconcile("edges")
	if url := h.addon("edges").Status.URL; url != serviceURLOfEdges {
		t.Fatalf("registered %s", url)
	}
	if _, ok := h.hostedAddon("edges"); ok {
		t.Fatal("the hub still runs an add-on that serves on its own")
	}
	h.wantCondition("edges", operatorv1alpha1.ConditionReady, metav1.ConditionTrue, resources.ReasonReady)
}

// A new add-on placed in the hub registers the hub's URL from the start and
// never gets a server of its own.
func TestAddonInstalledIntoTheHub(t *testing.T) {
	h := newHarness(t, testAddon("edges", func(a *operatorv1alpha1.PlatformAddon) { a.Spec.Placement = operatorv1alpha1.PlacementHub }))
	h.reconcile("edges")
	if args := h.oneJob(componentInit).Spec.Template.Spec.Containers[0].Args; !containsArg(args, "--url="+hubURLOfEdges) {
		t.Fatalf("init runs with %v", args)
	}
	h.completeInit("edges")
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonHubRollingOut)
	hosted, ok := h.hostedAddon("edges")
	if !ok {
		t.Fatal("no HostedAddon")
	}
	h.hubRuns(map[string]string{"edges": hosted.Hash})
	h.reconcile("edges")
	h.wantCondition("edges", operatorv1alpha1.ConditionReady, metav1.ConditionTrue, resources.ReasonReady)
	if h.exists("railgrid-addon-edges", &appsv1.Deployment{}) {
		t.Fatal("a hosted add-on got a Deployment")
	}
}

// The hub runs two replicas here: an add-on that needs more to be set up
// for that is refused, before anything of it is written.
func TestHostedAddonMustRunAtTheHubsReplicas(t *testing.T) {
	h := newHarness(t, testAddon("code", func(a *operatorv1alpha1.PlatformAddon) { a.Spec.Placement = operatorv1alpha1.PlacementHub }))
	h.hubRuns(nil)
	h.reconcile("code")
	h.completeInit("code")
	h.reconcile("code")
	h.wantCondition("code", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonReplicasNotAllowed)
	if _, ok := h.hostedAddon("code"); ok {
		t.Fatal("the hub was asked to run an add-on that does not run at its replica count")
	}
}

// The hub's replicas and its rollouts keep agents' working copies only on a
// volume every hub pod mounts: without one the add-on is refused, a
// ReadWriteOnce one is refused, and a ReadWriteMany one is mounted into the
// hub's pod.
func TestHostedAddonVolume(t *testing.T) {
	agents := func(storage *operatorv1alpha1.AddonStorage) []client.Object {
		addon := testAddon("agents", func(a *operatorv1alpha1.PlatformAddon) {
			a.Spec.Placement = operatorv1alpha1.PlacementHub
			a.Spec.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "agents-db", Key: "url"}
			a.Spec.Config = &runtime.RawExtension{Raw: []byte(`{"blobStore":"s3"}`)}
			a.Spec.Storage = storage
		})
		return []client.Object{addon, availableAddon("edges"), availableAddon("ai"), secret("agents-db", map[string]string{"url": "postgres://x"})}
	}
	run := func(t *testing.T, storage *operatorv1alpha1.AddonStorage) *harness {
		h := newHarness(t, agents(storage)...)
		h.hubRuns(nil)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		return h
	}

	t.Run("no volume", func(t *testing.T) {
		h := run(t, nil)
		condition := h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonReplicasNotAllowed)
		if !strings.Contains(condition.Message, "AGENTS_WORKSPACE_ROOT") {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
		if _, ok := h.hostedAddon("agents"); ok {
			t.Fatal("the hub was asked to host working copies it would lose")
		}
	})

	t.Run("ReadWriteOnce", func(t *testing.T) {
		h := run(t, &operatorv1alpha1.AddonStorage{AccessMode: operatorv1alpha1.StorageReadWriteOnce})
		h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonInvalidSpec)
		if _, ok := h.hostedAddon("agents"); ok {
			t.Fatal("the hub was asked to share one pod's volume")
		}
	})

	t.Run("ReadWriteMany asked, a ReadWriteOnce claim there", func(t *testing.T) {
		// Created by hand before the move, of the wrong mode: every hub
		// pod would mount a volume only one of them can attach.
		objects := agents(&operatorv1alpha1.AddonStorage{AccessMode: operatorv1alpha1.StorageReadWriteMany})
		objects = append(objects, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "railgrid-addon-agents-shared-data"},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")}},
			},
		})
		h := newHarness(t, objects...)
		h.hubRuns(nil)
		h.reconcile("agents")
		h.completeInit("agents")
		h.reconcile("agents")
		condition := h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionFalse, ReasonInvalidSpec)
		if !strings.Contains(condition.Message, "not ReadWriteMany") {
			t.Fatalf("unexpected message: %s", condition.Message)
		}
		if _, ok := h.hostedAddon("agents"); ok {
			t.Fatal("the hub was asked to mount a claim only one pod can attach")
		}
	})

	t.Run("ReadWriteMany", func(t *testing.T) {
		h := run(t, &operatorv1alpha1.AddonStorage{StorageClassName: ptr.To("nfs"), AccessMode: operatorv1alpha1.StorageReadWriteMany})
		claim := &corev1.PersistentVolumeClaim{}
		h.get("railgrid-addon-agents-shared-data", claim)
		if !slices.Equal(claim.Spec.AccessModes, []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}) || ptr.Deref(claim.Spec.StorageClassName, "") != "nfs" {
			t.Fatalf("claim %+v", claim.Spec)
		}
		hosted, ok := h.hostedAddon("agents")
		if !ok {
			t.Fatal("no HostedAddon")
		}
		volume := slices.IndexFunc(hosted.Volumes, func(v corev1.Volume) bool {
			return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim.Name
		})
		if volume < 0 {
			t.Fatalf("the claim is not one of the hub's volumes: %+v", hosted.Volumes)
		}
		dataDir := resources.HostedAddonDataDir("agents")
		if !slices.ContainsFunc(hosted.VolumeMounts, func(m corev1.VolumeMount) bool {
			return m.Name == hosted.Volumes[volume].Name && m.MountPath == dataDir
		}) {
			t.Fatalf("the claim is not mounted at %s: %+v", dataDir, hosted.VolumeMounts)
		}
		env := map[string]string{}
		for _, v := range hosted.Env {
			env[v.Name] = v.Value
		}
		if got := env["AGENTS_WORKSPACE_ROOT"]; got != path.Join(dataDir, "workspaces") {
			t.Fatalf("AGENTS_WORKSPACE_ROOT=%q", got)
		}

		h.hubRuns(map[string]string{"agents": hosted.Hash})
		h.reconcile("agents")
		h.wantCondition("agents", operatorv1alpha1.PlatformAddonConditionAvailable, metav1.ConditionTrue, ReasonServedByHub)
	})
}

func TestEndpoint(t *testing.T) {
	const hub, svc = "hub", "svc"
	for name, tc := range map[string]struct {
		pl         placement
		registered string
		want       string
	}{
		"dedicated":                             {placement{serviceURL: svc}, "", svc},
		"to the hub, before it runs the add-on": {placement{hub: true, hubURL: hub, serviceURL: svc, dedicatedAvailable: true}, svc, svc},
		"to the hub, once it runs the add-on":   {placement{hub: true, hubURL: hub, serviceURL: svc, dedicatedAvailable: true, hubRunsAt: "h"}, svc, hub},
		"in the hub, while it rolls a change":   {placement{hub: true, hubURL: hub, serviceURL: svc}, hub, hub},
		"new in the hub":                        {placement{hub: true, hubURL: hub, serviceURL: svc}, "", hub},
		"out of the hub, before the server":     {placement{hubURL: hub, serviceURL: svc, hubRunsAt: "h"}, hub, hub},
		"out of the hub, once the server runs":  {placement{hubURL: hub, serviceURL: svc, hubRunsAt: "h", dedicatedAvailable: true}, hub, svc},
		"out of a hub that dropped it":          {placement{hubURL: hub, serviceURL: svc}, hub, svc},
	} {
		if got := tc.pl.endpoint(tc.registered); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}
