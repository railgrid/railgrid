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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
