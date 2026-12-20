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
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// hostedAddonMap is the ConfigMap the add-on controller writes for an
// add-on the hub hosts.
func hostedAddonMap(t *testing.T, h resources.HostedAddon) *corev1.ConfigMap {
	t.Helper()
	data, err := resources.EncodeHostedAddon(h)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-addon-" + h.Name + "-hosted", Labels: map[string]string{resources.LabelHostedIn: name}},
		Data:       map[string]string{resources.HostedAddonKey: data},
	}
}

func sharedCA() (corev1.Volume, corev1.VolumeMount) {
	return corev1.Volume{Name: "addons-shared-external-ca", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "gateway-ca"}}},
		corev1.VolumeMount{Name: "addons-shared-external-ca", MountPath: resources.HostedSharedDir + "/external-ca", ReadOnly: true}
}

func kubeconfigOf(addon string) (corev1.Volume, corev1.VolumeMount) {
	volume := "addon-" + addon + "-kubeconfig"
	return corev1.Volume{Name: volume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "railgrid-addon-" + addon + "-kubeconfig"}}},
		corev1.VolumeMount{Name: volume, MountPath: resources.HostedAddonDir(addon) + "/kubeconfig", ReadOnly: true}
}

// The hub runs the add-ons that asked for it, with their files and
// variables, and says on its template at which hash. What two add-ons share
// is on the pod once; an add-on that would change what the hub or another
// add-on has is left out, and the Ready message says so.
func TestHubHostsTheAddonsThatAskForIt(t *testing.T) {
	caVolume, caMount := sharedCA()
	edgesKubeconfig, edgesKubeconfigMount := kubeconfigOf("edges")
	aiKubeconfig, aiKubeconfigMount := kubeconfigOf("ai")
	edges := resources.HostedAddon{
		Name: "edges", KubeconfigPath: resources.HostedAddonDir("edges") + "/kubeconfig/kubeconfig", Hash: "e1",
		Env:          []corev1.EnvVar{{Name: "RAILGRID_HUB_EXTERNAL_URL", Value: "https://api.example.com"}, {Name: "RAILGRID_HUB_CA_FILE", Value: caMount.MountPath + "/ca.crt"}},
		Volumes:      []corev1.Volume{edgesKubeconfig, caVolume},
		VolumeMounts: []corev1.VolumeMount{edgesKubeconfigMount, caMount},
	}
	ai := resources.HostedAddon{
		Name: "ai", KubeconfigPath: resources.HostedAddonDir("ai") + "/kubeconfig/kubeconfig", Hash: "a1",
		Env:          []corev1.EnvVar{{Name: "RAILGRID_HUB_EXTERNAL_URL", Value: "https://api.example.com"}},
		Volumes:      []corev1.Volume{aiKubeconfig, caVolume},
		VolumeMounts: []corev1.VolumeMount{aiKubeconfigMount, caMount},
	}
	// Sets a variable the hub sets otherwise.
	rogue := resources.HostedAddon{
		Name: "rogue", KubeconfigPath: "/etc/railgrid/addons/rogue/kubeconfig/kubeconfig", Hash: "r1",
		Env: []corev1.EnvVar{{Name: "RAILGRID_HUB_EXTERNAL_URL", Value: "https://elsewhere.example.com"}},
	}

	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"), hostedAddonMap(t, edges), hostedAddonMap(t, ai), hostedAddonMap(t, rogue))
	h.reconcile(p)
	h.deploymentAvailable()
	result := h.reconcile(p)
	if !result.Ready {
		t.Fatalf("the hub is not Ready: %+v", result)
	}
	if !strings.Contains(result.Message, "does not host the rogue add-on") {
		t.Errorf("the Ready message does not say the rogue add-on is left out: %q", result.Message)
	}

	template := h.deployment().Spec.Template
	args := hubArgs(t, template)
	assertArgs(t, args,
		"--hosted-addons=ai,edges",
		"--hosted-addon-kubeconfig=ai=/etc/railgrid/addons/ai/kubeconfig/kubeconfig,edges=/etc/railgrid/addons/edges/kubeconfig/kubeconfig",
		"--addon-kcp-client-ca-file=/etc/railgrid/hub-tls/ca.crt")
	if got := template.Annotations[resources.AnnotationHostedAddons]; got != "ai=a1,edges=e1" {
		t.Errorf("the template says it hosts %q", got)
	}

	container := template.Spec.Containers[0]
	count := func(n int, what string, match func() int) {
		if got := match(); got != n {
			t.Errorf("%s is on the pod %d times, want %d", what, got, n)
		}
	}
	count(1, "the shared CA volume", func() int {
		return len(slices.DeleteFunc(slices.Clone(template.Spec.Volumes), func(v corev1.Volume) bool { return v.Name != caVolume.Name }))
	})
	count(1, "the shared CA mount", func() int {
		return len(slices.DeleteFunc(slices.Clone(container.VolumeMounts), func(m corev1.VolumeMount) bool { return m.MountPath != caMount.MountPath }))
	})
	count(1, "RAILGRID_HUB_EXTERNAL_URL", func() int {
		return len(slices.DeleteFunc(slices.Clone(container.Env), func(v corev1.EnvVar) bool { return v.Name != "RAILGRID_HUB_EXTERNAL_URL" }))
	})
	for _, mount := range []string{edgesKubeconfigMount.MountPath, aiKubeconfigMount.MountPath} {
		if !slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool { return m.MountPath == mount }) {
			t.Errorf("%s is not mounted", mount)
		}
	}
	if hubEnv(template, "RAILGRID_HUB_EXTERNAL_URL") != "https://api.example.com" {
		t.Error("the rogue add-on's variable won")
	}

	// An add-on that leaves the hub rolls it without the add-on.
	if err := h.client.Delete(context.Background(), hostedAddonMap(t, ai)); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	template = h.deployment().Spec.Template
	assertArgs(t, hubArgs(t, template), "--hosted-addons=edges")
	if got := template.Annotations[resources.AnnotationHostedAddons]; got != "edges=e1" {
		t.Errorf("the template says it hosts %q", got)
	}
	if slices.ContainsFunc(template.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == aiKubeconfig.Name }) {
		t.Error("the ai add-on's kubeconfig is still mounted")
	}
}

// Without hosted add-ons the hub gets none of their flags.
func TestHubWithoutHostedAddons(t *testing.T) {
	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)
	template := h.deployment().Spec.Template
	assertNoArg(t, hubArgs(t, template), "--hosted-addons", "--hosted-addon-kubeconfig", "--addon-kcp-client-ca-file")
	if _, ok := template.Annotations[resources.AnnotationHostedAddons]; ok {
		t.Error("the template names hosted add-ons")
	}
}

// hostedPlatformAddon is a PlatformAddon placed in the hub. initHash, when
// set, is the init its controller recorded.
func hostedPlatformAddon(addonName, initHash string) *operatorv1alpha1.PlatformAddon {
	a := addon(addonName, name)
	a.UID = types.UID(addonName + "-uid")
	a.Spec.Placement = operatorv1alpha1.PlacementHub
	a.Status.InitHash = initHash
	return a
}

// initJob is the init Job the add-on controller made for the add-on's
// inputs that hash to hash, running.
func initJob(a *operatorv1alpha1.PlatformAddon, hash string) *batchv1.Job {
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Namespace: namespace, Name: resources.AddonInitJobName(a, hash),
		Labels: map[string]string{
			resources.LabelComponent: resources.ComponentAddonInit,
			resources.LabelPlatform:  name,
			resources.LabelAddon:     a.Name,
		},
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: operatorv1alpha1.SchemeGroupVersion.String(), Kind: "PlatformAddon", Name: a.Name, UID: a.UID, Controller: ptr.To(true),
		}},
	}}
}

// ended is the status of a Job that ended at at, as the Job controller
// writes it.
func ended(conditionType batchv1.JobConditionType, at time.Time) batchv1.JobStatus {
	return batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: conditionType, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at)}}}
}

// end ends a Job of the cluster.
func (h *harness) end(job *batchv1.Job, conditionType batchv1.JobConditionType, at time.Time) {
	h.t.Helper()
	h.get(job.Name, job)
	job.Status = ended(conditionType, at)
	if err := h.client.Status().Update(context.Background(), job); err != nil {
		h.t.Fatal(err)
	}
}

// hosts is what the hub's template says it hosts.
func (h *harness) hosts() string {
	h.t.Helper()
	return h.deployment().Spec.Template.Annotations[resources.AnnotationHostedAddons]
}

// The add-ons that initialize together are taken into the hub together: one
// that is initialized waits while the init of another is in flight, which is
// until that one's Job has ended and its controller has recorded it, the
// pass in which its own HostedAddon is written. So the hub rolls once, and
// not under an init that runs.
func TestNewlyHostedAddonsWaitForTheInitsInFlight(t *testing.T) {
	now := time.Date(2026, 12, 20, 17, 14, 0, 0, time.UTC)
	ai := resources.HostedAddon{Name: "ai", KubeconfigPath: resources.HostedAddonDir("ai") + "/kubeconfig/kubeconfig", Hash: "a1"}
	edges := resources.HostedAddon{Name: "edges", KubeconfigPath: resources.HostedAddonDir("edges") + "/kubeconfig/kubeconfig", Hash: "e1"}
	aiAddon, edgesAddon := hostedPlatformAddon("ai", "aaaaaaaaaaaaaaaa"), hostedPlatformAddon("edges", "")
	aiJob, edgesJob := initJob(aiAddon, "aaaaaaaaaaaaaaaa"), initJob(edgesAddon, "eeeeeeeeeeeeeeee")
	aiJob.Status = ended(batchv1.JobComplete, now)

	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"), aiAddon, edgesAddon, aiJob, edgesJob, hostedAddonMap(t, ai))
	h.sub.(*reconciler).now = func() time.Time { return now }

	// ai is initialized and recorded; the init of edges runs.
	h.reconcile(p)
	h.deploymentAvailable()
	result := h.reconcile(p)
	if got := h.hosts(); got != "" {
		t.Fatalf("the hub was rolled out with %q under the init of edges", got)
	}
	if !result.Ready || !strings.Contains(result.Message, "takes in the add-on(s) ai once the init of edges has ended") {
		t.Fatalf("the Ready message does not say what ai waits for: %+v", result)
	}

	// The Job of edges has ended; its controller has not made its pass yet.
	h.end(edgesJob, batchv1.JobComplete, now)
	result = h.reconcile(p)
	if got := h.hosts(); got != "" {
		t.Fatalf("the hub was rolled out with %q before edges wrote its HostedAddon", got)
	}
	if result.RequeueAfter != initSettle {
		t.Fatalf("the wait for the add-on controller ends after %s at the latest, got %s", initSettle, result.RequeueAfter)
	}

	// That pass writes the HostedAddon and records the init.
	if err := h.client.Create(context.Background(), hostedAddonMap(t, edges)); err != nil {
		t.Fatal(err)
	}
	h.get("edges", edgesAddon)
	edgesAddon.Status.InitHash = "eeeeeeeeeeeeeeee"
	if err := h.client.Update(context.Background(), edgesAddon); err != nil {
		t.Fatal(err)
	}
	result = h.reconcile(p)
	if got := h.hosts(); got != "ai=a1,edges=e1" {
		t.Fatalf("the hub hosts %q, want both at once", got)
	}
	if strings.Contains(result.Message, "takes in") {
		t.Fatalf("nothing waits any more: %q", result.Message)
	}
}

func TestInitsInFlight(t *testing.T) {
	now := time.Date(2026, 12, 20, 17, 14, 0, 0, time.UTC)
	ai := resources.HostedAddon{Name: "ai", KubeconfigPath: resources.HostedAddonDir("ai") + "/kubeconfig/kubeconfig", Hash: "a1"}
	for _, tc := range []struct {
		name string
		// job changes the init Job of the edges add-on, nil for a Job that
		// runs.
		job func(*batchv1.Job)
		// recorded is the status.initHash of the edges add-on.
		recorded string
		wantHeld bool
	}{{
		name: "running", wantHeld: true,
	}, {
		name: "failed: an init that keeps failing holds nothing up",
		job:  func(j *batchv1.Job) { j.Status = ended(batchv1.JobFailed, now) },
	}, {
		name: "succeeded, not recorded", wantHeld: true,
		job: func(j *batchv1.Job) { j.Status = ended(batchv1.JobComplete, now.Add(-initSettle/2)) },
	}, {
		name: "succeeded, never recorded: the wait ends",
		job:  func(j *batchv1.Job) { j.Status = ended(batchv1.JobComplete, now.Add(-initSettle)) },
	}, {
		name: "succeeded and recorded", recorded: "eeeeeeeeeeeeeeee",
		job: func(j *batchv1.Job) { j.Status = ended(batchv1.JobComplete, now) },
	}, {
		name: "of another Platform's add-on",
		job:  func(j *batchv1.Job) { j.Labels[resources.LabelPlatform] = "another" },
	}, {
		name: "being deleted to run again",
		job: func(j *batchv1.Job) {
			j.DeletionTimestamp, j.Finalizers = ptr.To(metav1.NewTime(now)), []string{"foregroundDeletion"}
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			edgesAddon := hostedPlatformAddon("edges", tc.recorded)
			job := initJob(edgesAddon, "eeeeeeeeeeeeeeee")
			if tc.job != nil {
				tc.job(job)
			}
			p := newPlatform(operatorKCP())
			h := newHarness(t, adminSecret("a kubeconfig"), hostedPlatformAddon("ai", "aaaaaaaaaaaaaaaa"), edgesAddon, job, hostedAddonMap(t, ai))
			h.sub.(*reconciler).now = func() time.Time { return now }
			h.reconcile(p)
			if held := h.hosts() == ""; held != tc.wantHeld {
				t.Fatalf("the hub hosts %q; held back: want %v", h.hosts(), tc.wantHeld)
			}
		})
	}
}

// What the hub hosts already is not held back by an init: only taking in a
// new add-on is a rollout that can wait.
func TestHostedAddonsStayWhileAnInitIsInFlight(t *testing.T) {
	ai := resources.HostedAddon{Name: "ai", KubeconfigPath: resources.HostedAddonDir("ai") + "/kubeconfig/kubeconfig", Hash: "a1"}
	edges := resources.HostedAddon{Name: "edges", KubeconfigPath: resources.HostedAddonDir("edges") + "/kubeconfig/kubeconfig", Hash: "e1"}
	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"), hostedPlatformAddon("ai", "aaaaaaaaaaaaaaaa"), hostedAddonMap(t, ai))
	h.reconcile(p)
	if got := h.hosts(); got != "ai=a1" {
		t.Fatalf("the hub hosts %q", got)
	}

	// code initializes; ai's HostedAddon changes and edges asks to be hosted.
	codeAddon := addon("code", name)
	codeAddon.UID = "code-uid"
	for _, obj := range []client.Object{codeAddon, initJob(codeAddon, "cccccccccccccccc"), hostedAddonMap(t, edges)} {
		if err := h.client.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
	ai.Hash = "a2"
	changed := hostedAddonMap(t, ai)
	if err := h.client.Update(context.Background(), changed); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	if got := h.hosts(); got != "ai=a2" {
		t.Fatalf("the hub hosts %q, want ai as it is now and edges not yet", got)
	}
}

// With embedded kcp the hub is a StatefulSet, and a rollout of it is kcp
// restarting: the same wait.
func TestEmbeddedHubWaitsForTheInitsInFlight(t *testing.T) {
	ai := resources.HostedAddon{Name: "ai", KubeconfigPath: resources.HostedAddonDir("ai") + "/kubeconfig/kubeconfig", Hash: "a1"}
	edgesAddon := hostedPlatformAddon("edges", "")
	edgesJob := initJob(edgesAddon, "eeeeeeeeeeeeeeee")
	p := newPlatform(embedded())
	h := newHarness(t, adminSecret(""), hostedPlatformAddon("ai", "aaaaaaaaaaaaaaaa"), edgesAddon, edgesJob, hostedAddonMap(t, ai))
	h.reconcile(p)
	if got := h.statefulSet().Spec.Template.Annotations[resources.AnnotationHostedAddons]; got != "" {
		t.Fatalf("embedded kcp was restarted with %q under the init of edges", got)
	}
	h.end(edgesJob, batchv1.JobFailed, time.Now())
	h.reconcile(p)
	if got := h.statefulSet().Spec.Template.Annotations[resources.AnnotationHostedAddons]; got != "ai=a1" {
		t.Fatalf("the hub hosts %q once the init of edges has failed", got)
	}
}

// The Platform is reconciled when an add-on records an init, and by an
// add-on's init Job.
func TestInitWatches(t *testing.T) {
	before, after := hostedPlatformAddon("edges", ""), hostedPlatformAddon("edges", "eeeeeeeeeeeeeeee")
	if !initRecorded.Update(event.UpdateEvent{ObjectOld: before, ObjectNew: after}) {
		t.Error("an add-on that records its init does not reconcile the Platform")
	}
	if initRecorded.Update(event.UpdateEvent{ObjectOld: after, ObjectNew: after}) {
		t.Error("every status write of an add-on reconciles the Platform")
	}
	job := initJob(before, "eeeeeeeeeeeeeeee")
	if !initJobs.Create(event.CreateEvent{Object: job}) {
		t.Error("an init Job is not watched")
	}
	requests := platformOfInitJob(context.Background(), job)
	if len(requests) != 1 || requests[0].NamespacedName != (types.NamespacedName{Namespace: namespace, Name: name}) {
		t.Errorf("an init Job reconciles %v", requests)
	}
	if initJobs.Create(event.CreateEvent{Object: &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{resources.LabelComponent: "addon-database"}}}}) {
		t.Error("a database Job is watched")
	}
}
