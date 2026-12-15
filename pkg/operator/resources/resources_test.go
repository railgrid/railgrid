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

package resources

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

func testPlatform() *operatorv1alpha1.Platform {
	return &operatorv1alpha1.Platform{
		ObjectMeta: metav1.ObjectMeta{Namespace: "railgrid-system", Name: "railgrid", UID: types.UID("platform-uid")},
		Spec:       operatorv1alpha1.PlatformSpec{Version: "v2.0.0", ImageRegistry: "ghcr.io/railgrid"},
	}
}

func testAddon(name string) *operatorv1alpha1.PlatformAddon {
	return &operatorv1alpha1.PlatformAddon{
		ObjectMeta: metav1.ObjectMeta{Namespace: "railgrid-system", Name: name},
		Spec:       operatorv1alpha1.PlatformAddonSpec{PlatformRef: operatorv1alpha1.LocalObjectReference{Name: "railgrid"}},
	}
}

func TestImage(t *testing.T) {
	platform := testPlatform()
	platform.Spec.Images = map[string]string{"edges": "localhost:5001/edges:dev"}

	addonWithImage := testAddon("code")
	addonWithImage.Spec.Image = "example.com/code@sha256:abc"

	noRegistry := testPlatform()
	noRegistry.Spec.ImageRegistry = ""

	noVersion := testPlatform()
	noVersion.Spec.Version = ""
	defer func(v string) { DefaultVersion = v }(DefaultVersion)
	DefaultVersion = "v2.1.0"

	for name, tc := range map[string]struct{ got, want string }{
		"hub from the release":             {Image(platform, ComponentHub), "ghcr.io/railgrid/railgrid-hub:v2.0.0"},
		"dex from the release":             {Image(platform, ComponentDex), "ghcr.io/railgrid/railgrid-dex:v2.0.0"},
		"platform override":                {Image(platform, "edges"), "localhost:5001/edges:dev"},
		"registry default":                 {Image(noRegistry, ComponentHub), "ghcr.io/railgrid/railgrid-hub:v2.0.0"},
		"operator's release by default":    {Image(noVersion, ComponentHub), "ghcr.io/railgrid/railgrid-hub:v2.1.0"},
		"add-on follows the default":       {AddonImage(noVersion, testAddon("infrastructure")), "ghcr.io/railgrid/railgrid-infrastructure:v2.1.0"},
		"add-on from the release":          {AddonImage(platform, testAddon("infrastructure")), "ghcr.io/railgrid/railgrid-infrastructure:v2.0.0"},
		"add-on follows platform override": {AddonImage(platform, testAddon("edges")), "localhost:5001/edges:dev"},
		"add-on's own image wins":          {AddonImage(platform, addonWithImage), "example.com/code@sha256:abc"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", name, tc.got, tc.want)
		}
	}
}

func TestNames(t *testing.T) {
	platform, addon := testPlatform(), testAddon("infrastructure")

	names := map[string]string{
		"hub workload":      HubWorkloadName(platform),
		"kcp kubeconfig":    KCPAdminKubeconfigSecretName(platform),
		"dex":               DexDeploymentName(platform),
		"dex config":        DexConfigSecretName(platform),
		"dex client":        DexClientSecretName(platform),
		"postgres":          PostgresStatefulSetName(platform),
		"postgres admin":    PostgresAdminSecretName(platform),
		"add-on":            AddonDeploymentName(addon),
		"add-on kubeconfig": AddonKubeconfigSecretName(addon),
		"add-on database":   AddonDatabaseSecretName(addon),
		"add-on init":       AddonInitJobName(addon, "0123456789abcdef"),
	}
	want := map[string]string{
		"hub workload":      "railgrid-hub",
		"kcp kubeconfig":    "railgrid-kcp-admin-kubeconfig",
		"dex":               "railgrid-dex",
		"dex config":        "railgrid-dex-config",
		"dex client":        "railgrid-dex-client",
		"postgres":          "railgrid-postgres",
		"postgres admin":    "railgrid-postgres-admin",
		"add-on":            "railgrid-addon-infrastructure",
		"add-on kubeconfig": "railgrid-addon-infrastructure-kubeconfig",
		"add-on database":   "railgrid-addon-infrastructure-database",
		"add-on init":       "railgrid-addon-infrastructure-init-0123456789",
	}
	seen := map[string]string{}
	for what, got := range names {
		if got != want[what] {
			t.Errorf("%s: got %q, want %q", what, got, want[what])
		}
		if other, dup := seen[got]; dup {
			t.Errorf("%s and %s share the name %q", what, other, got)
		}
		seen[got] = what
	}

	// A workload and the Service in front of it share a name.
	if HubServiceName(platform) != HubWorkloadName(platform) || DexServiceName(platform) != DexDeploymentName(platform) ||
		PostgresServiceName(platform) != PostgresStatefulSetName(platform) || AddonServiceName(addon) != AddonDeploymentName(addon) {
		t.Error("a Service is not named after its workload")
	}

	// An add-on called like a component of the Platform does not take its names.
	if got := AddonDeploymentName(testAddon("hub")); got == HubWorkloadName(platform) {
		t.Errorf("add-on %q collides with the hub", got)
	}

	// A different hash is a different Job.
	if AddonInitJobName(addon, "aaaa") == AddonInitJobName(addon, "bbbb") {
		t.Error("init Jobs of different hashes share a name")
	}
}

func TestNamesAreBounded(t *testing.T) {
	long := testPlatform()
	long.Name = strings.Repeat("a", 50)
	other := testPlatform()
	other.Name = strings.Repeat("a", 50)

	config, client := DexConfigSecretName(long), DexClientSecretName(long)
	for _, name := range []string{config, client} {
		if len(name) > 63 {
			t.Errorf("%q is %d characters", name, len(name))
		}
	}
	if config == client {
		t.Errorf("two long names were cut to the same %q", config)
	}
	if again := DexConfigSecretName(other); again != config {
		t.Errorf("the name is not stable: %q then %q", config, again)
	}
	if got := bounded(strings.Repeat("a", 54) + "-" + strings.Repeat("b", 20)); strings.Contains(got, "--") {
		t.Errorf("%q has an empty segment", got)
	}
}

func TestLabels(t *testing.T) {
	platform, addon := testPlatform(), testAddon("code")

	selector, labels := SelectorLabels(platform, ComponentHub), Labels(platform, ComponentHub)
	for k, v := range selector {
		if labels[k] != v {
			t.Errorf("Labels lacks the selector label %s=%s", k, v)
		}
	}
	if _, ok := selector[LabelVersion]; ok {
		t.Error("a selector must not carry the version: it is immutable")
	}
	if labels[LabelPlatform] != "railgrid" || labels[LabelManagedBy] != ManagedBy {
		t.Errorf("unexpected labels %v", labels)
	}

	hub, dex := SelectorLabels(platform, ComponentHub), SelectorLabels(platform, ComponentDex)
	if hub[LabelName] == dex[LabelName] {
		t.Error("two components select the same pods")
	}
	if AddonSelectorLabels(testAddon("hub"))[LabelName] == hub[LabelName] {
		t.Error("an add-on called hub selects the hub's pods")
	}
	if got := AddonLabels(addon); got[LabelAddon] != "code" || got[LabelPlatform] != "railgrid" {
		t.Errorf("unexpected add-on labels %v", got)
	}

	merged := MergeLabels(map[string]string{"team": "a", LabelPlatform: "old"}, labels)
	if merged["team"] != "a" || merged[LabelPlatform] != "railgrid" {
		t.Errorf("unexpected merge %v", merged)
	}
}

func TestApply(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	platform := testPlatform()
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).Build()

	apply := func(replicas int32) controllerutil.OperationResult {
		t.Helper()
		deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: platform.Namespace, Name: DexDeploymentName(platform)}}
		result, err := Apply(t.Context(), c, scheme, platform, deployment, func() error {
			deployment.Labels = MergeLabels(deployment.Labels, Labels(platform, ComponentDex))
			deployment.Spec.Replicas = &replicas
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	if got := apply(1); got != controllerutil.OperationResultCreated {
		t.Errorf("first apply: %s", got)
	}
	if got := apply(1); got != controllerutil.OperationResultNone {
		t.Errorf("unchanged apply: %s", got)
	}
	if got := apply(2); got != controllerutil.OperationResultUpdated {
		t.Errorf("changed apply: %s", got)
	}

	var stored appsv1.Deployment
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: platform.Namespace, Name: DexDeploymentName(platform)}, &stored); err != nil {
		t.Fatal(err)
	}
	owner := metav1.GetControllerOf(&stored)
	if owner == nil || owner.Kind != "Platform" || owner.Name != platform.Name || owner.UID != platform.UID {
		t.Errorf("unexpected owner %+v", owner)
	}

	elsewhere := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "other", Name: "x"}}
	if err := SetOwner(platform, elsewhere, scheme); err == nil {
		t.Error("an owner in another namespace was accepted")
	}
}
