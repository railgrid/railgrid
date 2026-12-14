//go:build e2e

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

package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform/identity"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	edgesAddon  = "edges"
	agentsAddon = "agents"
	// edgesPage is a page of the edges add-on, served by its server and
	// reached through kcp from a workspace that bound the add-on.
	edgesPage = "/apis/edges.railgrid.ai/v1alpha1/ui/main.js"
	// initComponent is the label the operator puts on an add-on's init Jobs.
	initComponent = "addon-init"
)

// shared is what the steps of TestOperator hand each other.
var shared struct {
	admin                   user
	org, workspace, cluster string
	initHash                string
}

// TestOperator takes a Platform from creation to deletion: the Platform, an
// add-on, its move into the hub and back, an add-on that waits for another, a restart of the operator, and
// the deletion of both. The steps build on each other and run in order; a
// failed one ends the test.
func TestOperator(t *testing.T) {
	steps := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"Platform", testPlatform},
		{"Addon", testAddon},
		{"Placement", testPlacement},
		{"Requirements", testRequirements},
		{"OperatorRestart", testOperatorRestart},
		{"Deletion", testDeletion},
	}
	for _, step := range steps {
		if !t.Run(step.name, step.run) {
			t.Fatalf("stopping after %s: the steps after it build on it", step.name)
		}
	}
}

// A Platform with embedded kcp, the managed Dex and the managed Postgres,
// published through the Gateway: it becomes Ready, its status names what it
// runs, the public URL answers, and the local user can sign in.
func testPlatform(t *testing.T) {
	ctx := t.Context()

	// The namespace and the Gateway's CA are the administrator's to make.
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: env.namespace}}); err != nil {
		t.Fatal(err)
	}
	ca := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: env.namespace, Name: gatewayCASecret},
		Data:       map[string][]byte{caKey: env.caPEM},
	}
	if err := c.Create(ctx, ca); err != nil {
		t.Fatal(err)
	}

	platform := platformRef()
	platform.Spec = operatorv1alpha1.PlatformSpec{
		Version:     env.version,
		ExternalURL: env.url,
		APIURL:      env.apiURL,
		KCP:         operatorv1alpha1.PlatformKCP{Embedded: &operatorv1alpha1.EmbeddedKCP{Storage: resource.MustParse("2Gi")}},
		Identity:    operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{}},
		Database:    operatorv1alpha1.PlatformDatabase{Managed: &operatorv1alpha1.ManagedDatabase{Storage: resource.MustParse("1Gi")}},
		Gateway: operatorv1alpha1.PlatformGateway{
			ParentRef:   &operatorv1alpha1.GatewayParentReference{Name: env.gateway.Name, Namespace: env.gateway.Namespace},
			CASecretRef: &operatorv1alpha1.SecretKeyReference{Name: gatewayCASecret, Key: caKey},
		},
	}
	if err := c.Create(ctx, platform); err != nil {
		t.Fatal(err)
	}
	t.Logf("Platform %s/%s created for %s; waiting up to %s for it to be Ready", env.namespace, platformName, env.url, platformTimeout)
	wait(t, "Platform "+platformName+" becoming Ready", platformTimeout, func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(platform), platform); err != nil {
			return false, err
		}
		return ready(platform.Generation, platform.Status.ObservedGeneration, platform.Status.Conditions), nil
	})
	for _, typ := range []string{
		operatorv1alpha1.PlatformConditionIdentityReady, operatorv1alpha1.PlatformConditionKCPReady,
		operatorv1alpha1.PlatformConditionDatabaseReady, operatorv1alpha1.PlatformConditionHubReady,
	} {
		mustBeTrue(t, "Platform "+platformName, platform.Status.Conditions, typ)
	}

	// The status is what the administrator is told about the installation.
	status := platform.Status
	if status.Version != env.version {
		t.Fatalf("status.version = %q, want %q", status.Version, env.version)
	}
	issuer := env.url + "/dex"
	if status.Identity == nil || status.Identity.IssuerURL != issuer || status.Identity.LocalUserEmail == "" {
		t.Fatalf("status.identity = %+v, want issuer %s and a local user", status.Identity, issuer)
	}
	if status.KCP == nil || status.KCP.AdminKubeconfigSecretRef == nil {
		t.Fatalf("status.kcp = %+v, want the admin kubeconfig Secret", status.KCP)
	}
	secretHasKey(t, *status.KCP.AdminKubeconfigSecretRef)
	if status.Database == nil || status.Database.AdminSecretRef == nil {
		t.Fatalf("status.database = %+v, want the admin Secret", status.Database)
	}
	secretHasKey(t, *status.Database.AdminSecretRef)
	if status.Services == nil || status.Services.Hub == nil || status.Services.Dex == nil || status.Services.FrontProxy == nil {
		t.Fatalf("status.services = %+v, want the hub, Dex and the front proxy", status.Services)
	}
	for _, ref := range []*operatorv1alpha1.ServiceReference{status.Services.Hub, status.Services.Dex, status.Services.FrontProxy} {
		if _, err := kube.CoreV1().Services(env.namespace).Get(ctx, ref.Name, metav1.GetOptions{}); err != nil {
			t.Fatalf("Service %s of status.services: %v", ref.Name, err)
		}
	}

	// The workloads, under the names the operator documents.
	statefulSetReady(t, resources.HubWorkloadName(platform))
	statefulSetReady(t, resources.PostgresStatefulSetName(platform))
	deploymentReady(t, resources.DexDeploymentName(platform))

	// The routes on the Gateway: /dex of the console's host to Dex, the rest
	// of it to the hub, and the API's host to kcp.
	for _, component := range []string{resources.ComponentDex, resources.ComponentHub, resources.ComponentKCP} {
		name := resources.RouteName(platform, component)
		route, err := dyn.Resource(httpRoutesGVR).Namespace(env.namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("HTTPRoute %s: %v", name, err)
		}
		parents, _, _ := unstructured.NestedSlice(route.Object, "spec", "parentRefs")
		attached := false
		for _, parent := range parents {
			ref, _ := parent.(map[string]any)
			attached = attached || ref["name"] == env.gateway.Name
		}
		if !attached {
			t.Fatalf("HTTPRoute %s is attached to %v, want Gateway %s", name, parents, env.gateway.Name)
		}
	}

	// The public URLs: the console at the root of its own, kcp refusing an
	// anonymous caller on the API's, and the issuer the tokens will name.
	code, _, err := get(ctx, env.url+"/", "")
	if err != nil || code != 200 {
		t.Fatalf("GET %s/: %d, %v; want 200", env.url, code, err)
	}
	code, _, err = get(ctx, env.apiURL+"/", "")
	if err != nil || code != 401 {
		t.Fatalf("GET %s/: %d, %v; want 401", env.apiURL, code, err)
	}
	code, body, err := get(ctx, issuer+"/.well-known/openid-configuration", "")
	if err != nil || code != 200 {
		t.Fatalf("GET %s/.well-known/openid-configuration: %d, %v; want 200", issuer, code, err)
	}
	var discovery struct {
		Issuer string `json:"issuer"`
	}
	if err := json.Unmarshal(body, &discovery); err != nil || discovery.Issuer != issuer {
		t.Fatalf("the issuer at %s calls itself %q (%v), want %q", issuer, discovery.Issuer, err, issuer)
	}

	// Sign in as the local user, with the password the operator generated.
	var dexAdmin corev1.Secret
	if err := c.Get(ctx, key(resources.DexLocalUserSecretName(platform)), &dexAdmin); err != nil {
		t.Fatalf("the local user's Secret: %v", err)
	}
	password := string(dexAdmin.Data[identity.StaticUserPasswordKey])
	if password == "" {
		t.Fatalf("Secret %s has no %s", dexAdmin.Name, identity.StaticUserPasswordKey)
	}
	email := status.Identity.LocalUserEmail
	var token string
	wait(t, "signing in as "+email+" through "+env.apiURL, eventually, func(ctx context.Context) (bool, error) {
		var err error
		token, err = signIn(ctx, email, password)
		return err == nil, err
	})
	shared.admin = user{token: token}
	shared.org, shared.workspace, shared.cluster = teamWorkspace(t, shared.admin)
	t.Logf("signed in as %s: organization %s, workspace %s (cluster %s)", email, shared.org, shared.workspace, shared.cluster)
}

// The edges add-on: a database, init against kcp, a server, and a hub that
// is restarted to keep a workspace for it. Then a tenant binds it and kcp
// serves its pages from the add-on's server.
func testAddon(t *testing.T) {
	ctx := t.Context()

	addon := addonRef(edgesAddon)
	if err := c.Create(ctx, addon); err != nil {
		t.Fatal(err)
	}
	t.Logf("PlatformAddon %s created; waiting up to %s for it to be Ready", edgesAddon, addonTimeout)
	wait(t, "PlatformAddon "+edgesAddon+" becoming Ready", addonTimeout, func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(addon), addon); err != nil {
			return false, err
		}
		return ready(addon.Generation, addon.Status.ObservedGeneration, addon.Status.Conditions), nil
	})
	for _, typ := range []string{
		operatorv1alpha1.PlatformAddonConditionRequirementsReady, operatorv1alpha1.PlatformAddonConditionDatabaseReady,
		operatorv1alpha1.PlatformAddonConditionInitialized, operatorv1alpha1.PlatformAddonConditionAvailable,
	} {
		mustBeTrue(t, "PlatformAddon "+edgesAddon, addon.Status.Conditions, typ)
	}
	if addon.Status.InitHash == "" {
		t.Fatal("status.initHash is empty after init")
	}
	if addon.Status.KubeconfigSecretRef == nil {
		t.Fatal("status.kubeconfigSecretRef is empty: the server has no credential")
	}
	secretHasKey(t, *addon.Status.KubeconfigSecretRef)

	// init ran as one Job, named after the hash, and succeeded.
	jobs := initJobs(t, edgesAddon)
	if want := resources.AddonInitJobName(addon, addon.Status.InitHash); len(jobs) != 1 || jobs[0].Name != want || jobs[0].Status.Succeeded == 0 {
		t.Fatalf("init Jobs = %s, want one succeeded Job %s", jobNames(jobs), want)
	}
	shared.initHash = addon.Status.InitHash

	// The server.
	deploymentReady(t, resources.AddonDeploymentName(addon))
	if _, err := kube.CoreV1().Services(env.namespace).Get(ctx, resources.AddonServiceName(addon), metav1.GetOptions{}); err != nil {
		t.Fatalf("the add-on's Service: %v", err)
	}

	// The hub was restarted with the add-on among its core add-ons.
	waitReady(t, platformRef(), eventually)

	// A tenant: the catalog offers the add-on, a workspace binds it, and kcp
	// serves its pages from the server.
	scope := shared.org + ":" + shared.workspace
	catalog, bindings := shared.admin.extensions(t, scope)
	wait(t, "the catalog of "+scope+" offering Edges", eventually, func(ctx context.Context) (bool, error) {
		list, err := catalog.Addons().List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		for i := range list.Items {
			if list.Items[i].Spec.DisplayName == "Edges" {
				return true, nil
			}
		}
		return false, fmt.Errorf("the catalog has %d add-ons, none of them Edges", len(list.Items))
	})
	binding := object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", edgesAddon)
	if _, err := bindings.Create(ctx, binding, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("binding the edges add-on in %s: %v", scope, err)
	}
	wait(t, "the binding in "+scope+" becoming Bound", eventually, func(ctx context.Context) (bool, error) {
		got, err := bindings.Get(ctx, edgesAddon, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		phase, _, _ := unstructured.NestedString(got.Object, "status", "phase")
		return phase == extensionsv1alpha1.AddonBindingPhaseBound, fmt.Errorf("phase %q", phase)
	})
	page := env.apiURL + "/clusters/" + shared.cluster + edgesPage
	wait(t, "kcp serving the edges add-on's pages from workspace "+shared.workspace, eventually, func(ctx context.Context) (bool, error) {
		code, _, err := get(ctx, page, shared.admin.token)
		if err != nil {
			return false, err
		}
		return code == 200, fmt.Errorf("GET %s: %d", page, code)
	})
	t.Logf("kcp serves %s from the edges add-on's server", page)
}

// An add-on that requires one not there waits, deploys nothing, and can be
// deleted without having been initialized.
func testRequirements(t *testing.T) {
	ctx := t.Context()

	// agents requires ai and edges; ai is not there.
	agents := addonRef(agentsAddon)
	if err := c.Create(ctx, agents); err != nil {
		t.Fatal(err)
	}
	// Creating it restarts the hub (the add-on is among its core add-ons
	// now), so the first thing the add-on waits for is the Platform; the
	// missing add-on is reported once the Platform is back.
	var requirements *metav1.Condition
	wait(t, "the agents add-on reporting the add-on it requires", eventually, func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(agents), agents); err != nil {
			return false, err
		}
		requirements = meta.FindStatusCondition(agents.Status.Conditions, operatorv1alpha1.PlatformAddonConditionRequirementsReady)
		if requirements == nil {
			return false, fmt.Errorf("no RequirementsReady condition yet")
		}
		return requirements.Status == metav1.ConditionFalse && requirements.ObservedGeneration == agents.Generation &&
			requirements.Reason == "RequiredAddonsNotAvailable", fmt.Errorf("RequirementsReady=%s %s: %s", requirements.Status, requirements.Reason, requirements.Message)
	})
	if !strings.Contains(requirements.Message, "ai") {
		t.Fatalf("RequirementsReady says %q; want it to name ai", requirements.Message)
	}
	if ready(agents.Generation, agents.Status.ObservedGeneration, agents.Status.Conditions) {
		t.Fatalf("the agents add-on is Ready without ai:\n%s", conditions(agents.Status.Conditions))
	}
	// Nothing was run for it.
	if _, err := kube.AppsV1().Deployments(env.namespace).Get(ctx, resources.AddonDeploymentName(agents), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Deployment %s of an add-on whose requirements are not met: %v, want NotFound", resources.AddonDeploymentName(agents), err)
	}
	if jobs := initJobs(t, agentsAddon); len(jobs) != 0 {
		t.Fatalf("init Jobs of an add-on whose requirements are not met: %s, want none", jobNames(jobs))
	}

	// Deleting it needs nothing of kcp it never got.
	if err := c.Delete(ctx, agents); err != nil {
		t.Fatal(err)
	}
	waitGone(t, "the agents add-on", agents)

	// The hub was told about the add-on both ways and is back; so is edges.
	waitReady(t, platformRef(), eventually)
	waitReady(t, addonRef(edgesAddon), eventually)
}

// A restart of the operator changes nothing: init does not run again, and
// the hub is not restarted.
func testOperatorRestart(t *testing.T) {
	ctx := t.Context()

	var hub appsv1.StatefulSet
	if err := c.Get(ctx, key(resources.HubWorkloadName(platformRef())), &hub); err != nil {
		t.Fatal(err)
	}
	hubGeneration := hub.Generation

	var operator appsv1.Deployment
	if err := c.Get(ctx, client.ObjectKey(env.operator), &operator); err != nil {
		t.Fatal(err)
	}
	restart := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":%q}}}}}`, time.Now().Format(time.RFC3339))
	if err := c.Patch(ctx, &operator, client.RawPatch(types.StrategicMergePatchType, []byte(restart))); err != nil {
		t.Fatalf("restarting the operator: %v", err)
	}
	wait(t, "the operator rolling out again", eventually, func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKey(env.operator), &operator); err != nil {
			return false, err
		}
		return rolledOut(&operator) && operator.Status.ObservedGeneration >= operator.Generation, nil
	})
	// On start the operator reconciles everything it owns. Give it a minute.
	t.Log("the operator is rolled out; giving it a minute to reconcile everything again")
	time.Sleep(time.Minute)

	addon := addonRef(edgesAddon)
	if err := c.Get(ctx, client.ObjectKeyFromObject(addon), addon); err != nil {
		t.Fatal(err)
	}
	if addon.Status.InitHash != shared.initHash {
		t.Fatalf("status.initHash changed from %s to %s across the restart", shared.initHash, addon.Status.InitHash)
	}
	if jobs := initJobs(t, edgesAddon); len(jobs) != 1 {
		t.Fatalf("init Jobs after the restart: %s, want the one from before", jobNames(jobs))
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(&hub), &hub); err != nil {
		t.Fatal(err)
	}
	if hub.Generation != hubGeneration {
		t.Fatalf("the hub's StatefulSet went from generation %d to %d: the restarted operator changed it", hubGeneration, hub.Generation)
	}
	waitReady(t, platformRef(), eventually)
	waitReady(t, addon, eventually)
}

// Deleting the add-on unpublishes it in kcp and removes what ran for it;
// deleting the Platform removes its workloads and keeps its volumes.
func testDeletion(t *testing.T) {
	ctx := t.Context()

	addon := addonRef(edgesAddon)
	if err := c.Delete(ctx, addon); err != nil {
		t.Fatal(err)
	}
	waitGone(t, "the edges add-on", addon)

	// It unpublished itself in kcp first, and said what it kept. The
	// recorder writes the Event after the add-on is released, so it may
	// land a moment after the add-on went.
	var unpublished corev1.Event
	wait(t, "the Unpublished Event of the deleted add-on", eventually, func(ctx context.Context) (bool, error) {
		events, err := kube.CoreV1().Events(env.namespace).List(ctx, metav1.ListOptions{
			FieldSelector: "reason=Unpublished,involvedObject.kind=PlatformAddon,involvedObject.name=" + edgesAddon,
		})
		if err != nil || len(events.Items) == 0 {
			return false, err
		}
		unpublished = events.Items[0]
		return true, nil
	})
	if message := unpublished.Message; !strings.Contains(message, "APIExport") || !strings.Contains(message, "Retained") {
		t.Fatalf("the Unpublished Event says %q; want the APIExport unpublished and what is retained", message)
	}
	t.Logf("deleting the edges add-on: %s", unpublished.Message)

	// What ran for it goes with it.
	wait(t, "the edges server going", eventually, func(ctx context.Context) (bool, error) {
		var deployment appsv1.Deployment
		if err := c.Get(ctx, key(resources.AddonDeploymentName(addon)), &deployment); !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("Deployment %s: %v", resources.AddonDeploymentName(addon), err)
		}
		var service corev1.Service
		if err := c.Get(ctx, key(resources.AddonServiceName(addon)), &service); !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("Service %s: %v", resources.AddonServiceName(addon), err)
		}
		var kubeconfig corev1.Secret
		if err := c.Get(ctx, key(resources.AddonKubeconfigSecretName(addon)), &kubeconfig); !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("Secret %s: %v", resources.AddonKubeconfigSecretName(addon), err)
		}
		return true, nil
	})

	// The Platform, with nothing depending on it any more.
	platform := platformRef()
	if err := c.Delete(ctx, platform); err != nil {
		t.Fatal(err)
	}
	waitGone(t, "the Platform", platform)
	wait(t, "the Platform's workloads going", eventually, func(ctx context.Context) (bool, error) {
		for _, name := range []string{resources.HubWorkloadName(platform), resources.PostgresStatefulSetName(platform)} {
			var sts appsv1.StatefulSet
			if err := c.Get(ctx, key(name), &sts); !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("StatefulSet %s: %v", name, err)
			}
		}
		var dex appsv1.Deployment
		if err := c.Get(ctx, key(resources.DexDeploymentName(platform)), &dex); !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("Deployment %s: %v", resources.DexDeploymentName(platform), err)
		}
		for _, component := range []string{resources.ComponentDex, resources.ComponentKCP} {
			name := resources.RouteName(platform, component)
			if _, err := dyn.Resource(httpRoutesGVR).Namespace(env.namespace).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("HTTPRoute %s: %v", name, err)
			}
		}
		return true, nil
	})

	// The volumes stay, for a Platform created again under the same name.
	for _, claim := range []string{"data-" + resources.HubWorkloadName(platform) + "-0", "data-" + resources.PostgresStatefulSetName(platform) + "-0"} {
		if _, err := kube.CoreV1().PersistentVolumeClaims(env.namespace).Get(ctx, claim, metav1.GetOptions{}); err != nil {
			t.Fatalf("PersistentVolumeClaim %s after deleting the Platform: %v; want it kept", claim, err)
		}
	}
}

// --- helpers ---------------------------------------------------------------

// platformRef is the suite's Platform, by name.
func platformRef() *operatorv1alpha1.Platform {
	return &operatorv1alpha1.Platform{ObjectMeta: metav1.ObjectMeta{Namespace: env.namespace, Name: platformName}}
}

// addonRef is a PlatformAddon of the suite's Platform, by name.
func addonRef(name string) *operatorv1alpha1.PlatformAddon {
	return &operatorv1alpha1.PlatformAddon{
		ObjectMeta: metav1.ObjectMeta{Namespace: env.namespace, Name: name},
		Spec:       operatorv1alpha1.PlatformAddonSpec{PlatformRef: operatorv1alpha1.LocalObjectReference{Name: platformName}},
	}
}

func key(name string) client.ObjectKey {
	return client.ObjectKey{Namespace: env.namespace, Name: name}
}

// waitReady waits for a Platform or PlatformAddon to be Ready for its
// current spec.
func waitReady(t *testing.T, obj client.Object, timeout time.Duration) {
	t.Helper()
	wait(t, fmt.Sprintf("%T %s becoming Ready", obj, obj.GetName()), timeout, func(ctx context.Context) (bool, error) {
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			return false, err
		}
		switch o := obj.(type) {
		case *operatorv1alpha1.Platform:
			return ready(o.Generation, o.Status.ObservedGeneration, o.Status.Conditions), nil
		case *operatorv1alpha1.PlatformAddon:
			return ready(o.Generation, o.Status.ObservedGeneration, o.Status.Conditions), nil
		}
		return false, fmt.Errorf("%T has no conditions", obj)
	})
}

// waitGone waits for a deleted object to be released by its finalizer.
func waitGone(t *testing.T, what string, obj client.Object) {
	t.Helper()
	wait(t, what+" going", eventually, func(ctx context.Context) (bool, error) {
		err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		return apierrors.IsNotFound(err), nil
	})
}

func mustBeTrue(t *testing.T, what string, conds []metav1.Condition, conditionType string) {
	t.Helper()
	cond := meta.FindStatusCondition(conds, conditionType)
	if cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("%s: %s is not True:\n%s", what, conditionType, conditions(conds))
	}
}

func secretHasKey(t *testing.T, ref operatorv1alpha1.SecretKeyReference) {
	t.Helper()
	var secret corev1.Secret
	if err := c.Get(t.Context(), key(ref.Name), &secret); err != nil {
		t.Fatalf("Secret %s: %v", ref.Name, err)
	}
	if len(secret.Data[ref.Key]) == 0 {
		t.Fatalf("Secret %s has nothing under %q", ref.Name, ref.Key)
	}
}

func statefulSetReady(t *testing.T, name string) {
	t.Helper()
	var sts appsv1.StatefulSet
	if err := c.Get(t.Context(), key(name), &sts); err != nil {
		t.Fatalf("StatefulSet %s: %v", name, err)
	}
	if sts.Spec.Replicas == nil || sts.Status.ReadyReplicas != *sts.Spec.Replicas {
		t.Fatalf("StatefulSet %s: %d ready replicas, want %v", name, sts.Status.ReadyReplicas, sts.Spec.Replicas)
	}
}

func deploymentReady(t *testing.T, name string) {
	t.Helper()
	var deployment appsv1.Deployment
	if err := c.Get(t.Context(), key(name), &deployment); err != nil {
		t.Fatalf("Deployment %s: %v", name, err)
	}
	if !rolledOut(&deployment) {
		t.Fatalf("Deployment %s is not rolled out: %+v", name, deployment.Status)
	}
}

// initJobs is the init Jobs the operator ran for an add-on.
func initJobs(t *testing.T, addon string) []batchv1.Job {
	t.Helper()
	var jobs batchv1.JobList
	if err := c.List(t.Context(), &jobs, client.InNamespace(env.namespace), client.MatchingLabels{
		resources.LabelComponent: initComponent,
		resources.LabelAddon:     addon,
	}); err != nil {
		t.Fatalf("listing the init Jobs of %s: %v", addon, err)
	}
	return jobs.Items
}

func jobNames(jobs []batchv1.Job) string {
	names := make([]string, 0, len(jobs))
	for i := range jobs {
		names = append(names, jobs[i].Name)
	}
	return "[" + strings.Join(names, ", ") + "]"
}
