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
	"crypto/x509"
	"encoding/pem"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/addon"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/platform/database"
	"github.com/railgrid/railgrid/pkg/operator/platform/hub"
	"github.com/railgrid/railgrid/pkg/operator/platform/identity"
	"github.com/railgrid/railgrid/pkg/operator/platform/kcp"
	"github.com/railgrid/railgrid/pkg/operator/platform/metering"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	testNamespace = "railgrid-system"
	testPlatform  = "railgrid"
	testExternal  = "https://console.example.com"
	testAPI       = "https://api.example.com"
)

// cluster is a fake hosting cluster with the operator's real reconcilers on
// it and nothing else: no kubelet, no workload controllers, no hub and no
// kcp. The test plays those parts by hand, one step at a time, with what the
// reconcilers left in the cluster as its only input. Whatever it needs to
// know (which Secret the hub writes, which server the kubeconfig names) it
// reads from the pod specs, as the real processes read their flags.
type cluster struct {
	t        *testing.T
	client   client.Client
	platform *platform.Reconciler
	addon    *addon.Reconciler
	kcp      *fakeWorkspaces
}

// fakeWorkspaces stands in for kcp: the PlatformAddon controller asks it for
// an add-on's workspace, which only a running hub would create.
type fakeWorkspaces struct {
	ready           bool
	workspace       string
	adminKubeconfig []byte
}

func (f *fakeWorkspaces) Unpublish(context.Context, []byte, string) error { return nil }

func (f *fakeWorkspaces) Workspace(_ context.Context, adminKubeconfig []byte, workspace string) (addon.WorkspaceState, string, error) {
	f.workspace, f.adminKubeconfig = workspace, adminKubeconfig
	if !f.ready {
		return addon.WorkspaceNotReady, "kcp has no workspace " + workspace + " yet", nil
	}
	return addon.WorkspaceReady, "", nil
}

func newCluster(t *testing.T, objs ...client.Object) *cluster {
	t.Helper()
	scheme := NewScheme()
	// The cluster serves the scheme's kinds, Gateway API, which the
	// administrator installed, and Dex's storage kinds. It has no
	// kcp-operator and no cert-manager: embedded kcp needs neither.
	mapper := meta.NewDefaultRESTMapper(nil)
	for gvk := range scheme.AllKnownTypes() {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	mapper.Add(resources.HTTPRouteGVK, meta.RESTScopeNamespace)
	mapper.Add(resources.BackendTLSPolicyGVK, meta.RESTScopeNamespace)
	// The kinds Dex keeps its state in come with the operator's chart.
	mapper.Add(schema.GroupVersionKind{Group: identity.DexStorageGroup, Version: "v1", Kind: "SigningKey"}, meta.RESTScopeNamespace)

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithRESTMapper(mapper).
		WithObjects(objs...).
		WithStatusSubresource(
			&operatorv1alpha1.Platform{}, &operatorv1alpha1.PlatformAddon{},
			&appsv1.Deployment{}, &appsv1.StatefulSet{}, &batchv1.Job{},
		).
		Build()

	// Exactly what SetupControllers builds, without a manager: the fake
	// client is both the cache and the API server.
	deps := platform.Dependencies{Client: c, APIReader: c, Scheme: scheme}
	workspaces := &fakeWorkspaces{}
	return &cluster{
		t:      t,
		client: c,
		platform: platform.NewReconciler(c, platform.SubReconcilers{
			Identity: identity.New(deps),
			KCP:      kcp.New(deps),
			Database: database.New(deps),
			Hub:      hub.New(deps),
			Metering: metering.New(deps),
		}),
		addon: addon.NewReconciler(c, c, scheme).WithWorkspaces(workspaces),
		kcp:   workspaces,
	}
}

// defaultedPlatform is a Platform as the API server stores it: the manifest
// with the defaults of the generated CRD applied. The reconcilers are run on
// what an administrator's minimal manifest becomes, not on a struct a test
// filled in.
func defaultedPlatform(t *testing.T, manifest string) *operatorv1alpha1.Platform {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "operator", "crds", "operator.railgrid.ai_platforms.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	var internal apiextensions.JSONSchemaProps
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(crd.Spec.Versions[0].Schema.OpenAPIV3Schema, &internal, nil); err != nil {
		t.Fatal(err)
	}
	structural, err := structuralschema.NewStructural(&internal)
	if err != nil {
		t.Fatal(err)
	}
	obj := map[string]any{}
	if err := yaml.Unmarshal([]byte(manifest), &obj); err != nil {
		t.Fatal(err)
	}
	structuraldefaulting.Default(obj, structural)
	p := &operatorv1alpha1.Platform{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (c *cluster) get(name string, obj client.Object) {
	c.t.Helper()
	if err := c.client.Get(c.t.Context(), types.NamespacedName{Namespace: testNamespace, Name: name}, obj); err != nil {
		c.t.Fatalf("getting %T %s: %v", obj, name, err)
	}
}

func (c *cluster) getUnstructured(gvk schema.GroupVersionKind, name string) *unstructured.Unstructured {
	c.t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	c.get(name, obj)
	return obj
}

func (c *cluster) list(gvk schema.GroupVersionKind) []unstructured.Unstructured {
	c.t.Helper()
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
	if err := c.client.List(c.t.Context(), list, client.InNamespace(testNamespace)); err != nil {
		c.t.Fatal(err)
	}
	return list.Items
}

// reconcilePlatform runs one pass of the Platform controller and returns the
// Platform as the cluster then has it.
func (c *cluster) reconcilePlatform() *operatorv1alpha1.Platform {
	c.t.Helper()
	if _, err := c.platform.Reconcile(c.t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNamespace, Name: testPlatform}}); err != nil {
		c.t.Fatalf("reconciling the Platform: %v", err)
	}
	p := &operatorv1alpha1.Platform{}
	c.get(testPlatform, p)
	return p
}

func (c *cluster) reconcileAddon(name string) *operatorv1alpha1.PlatformAddon {
	c.t.Helper()
	if _, err := c.addon.Reconcile(c.t.Context(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: testNamespace, Name: name}}); err != nil {
		c.t.Fatalf("reconciling PlatformAddon %s: %v", name, err)
	}
	a := &operatorv1alpha1.PlatformAddon{}
	c.get(name, a)
	return a
}

// wantCondition checks one condition's status and reason.
func wantCondition(t *testing.T, conditions []metav1.Condition, conditionType string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	condition := meta.FindStatusCondition(conditions, conditionType)
	if condition == nil {
		t.Fatalf("no %s condition; have %+v", conditionType, conditions)
	}
	if condition.Status != status || (reason != "" && condition.Reason != reason) {
		t.Fatalf("%s is %s (%s): %s; want %s (%s)", conditionType, condition.Status, condition.Reason, condition.Message, status, reason)
	}
}

// rollOutDeployment plays the Deployment controller and the kubelet: every
// replica runs the current template and is available.
func (c *cluster) rollOutDeployment(name string) *appsv1.Deployment {
	c.t.Helper()
	d := &appsv1.Deployment{}
	c.get(name, d)
	replicas := int32(1)
	if d.Spec.Replicas != nil {
		replicas = *d.Spec.Replicas
	}
	d.Status = appsv1.DeploymentStatus{
		ObservedGeneration: d.Generation,
		Replicas:           replicas, UpdatedReplicas: replicas, ReadyReplicas: replicas, AvailableReplicas: replicas,
		Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue}},
	}
	if err := c.client.Status().Update(c.t.Context(), d); err != nil {
		c.t.Fatal(err)
	}
	return d
}

// rollOutStatefulSet plays the StatefulSet controller and the kubelet.
func (c *cluster) rollOutStatefulSet(name string) *appsv1.StatefulSet {
	c.t.Helper()
	sts := &appsv1.StatefulSet{}
	c.get(name, sts)
	sts.Status = appsv1.StatefulSetStatus{ObservedGeneration: sts.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
	if err := c.client.Status().Update(c.t.Context(), sts); err != nil {
		c.t.Fatal(err)
	}
	return sts
}

// flag is the value of --name=value among a container's args.
func flag(t *testing.T, args []string, name string) string {
	t.Helper()
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, "--"+name+"="); ok {
			return value
		}
	}
	t.Fatalf("no --%s among %v", name, args)
	return ""
}

// secretOfVolume is the Secret a pod mounts at path.
func secretOfVolume(t *testing.T, pod corev1.PodSpec, path string) string {
	t.Helper()
	for _, mount := range pod.Containers[0].VolumeMounts {
		if mount.MountPath != path {
			continue
		}
		for _, volume := range pod.Volumes {
			if volume.Name == mount.Name && volume.Secret != nil {
				return volume.Secret.SecretName
			}
		}
	}
	t.Fatalf("nothing of a Secret is mounted at %s: %+v", path, pod.Volumes)
	return ""
}

// startHub plays the hub's start with embedded kcp, as far as the hosting
// cluster sees it: the hub writes kcp's admin kubeconfig into the Secret its
// flags name, with the server and the CA its flags name, as its pod's
// ServiceAccount, which must be allowed to. It changes the one key and
// nothing else (pkg/hub/adminkubeconfig.go).
func (c *cluster) startHub(sts *appsv1.StatefulSet) {
	c.t.Helper()
	pod := sts.Spec.Template.Spec
	args := pod.Containers[0].Args
	if !slices.Contains(args, "--embedded-kcp") {
		c.t.Fatalf("the hub is not started with embedded kcp: %v", args)
	}
	namespace, name, ok := strings.Cut(flag(c.t, args, "kcp-admin-kubeconfig-secret"), "/")
	if !ok || namespace != testNamespace {
		c.t.Fatalf("--kcp-admin-kubeconfig-secret does not name a Secret of the Platform's namespace: %v", args)
	}
	server := flag(c.t, args, "kcp-admin-kubeconfig-server")

	// The CA is a file of a Secret the pod mounts.
	caFile := flag(c.t, args, "kcp-admin-kubeconfig-ca-file")
	tls := &corev1.Secret{}
	c.get(secretOfVolume(c.t, pod, filepath.Dir(caFile)), tls)
	ca := tls.Data[filepath.Base(caFile)]
	if len(ca) == 0 {
		c.t.Fatalf("the hub's --kcp-admin-kubeconfig-ca-file %s is not a key of the Secret mounted there", caFile)
	}

	// The pod's ServiceAccount may get and update that Secret.
	if pod.ServiceAccountName == "" || pod.AutomountServiceAccountToken == nil || !*pod.AutomountServiceAccountToken {
		c.t.Fatal("the hub's pod has no ServiceAccount token to write the Secret with")
	}
	c.get(pod.ServiceAccountName, &corev1.ServiceAccount{})
	allowed := false
	var bindings rbacv1.RoleBindingList
	if err := c.client.List(c.t.Context(), &bindings, client.InNamespace(testNamespace)); err != nil {
		c.t.Fatal(err)
	}
	for _, binding := range bindings.Items {
		if !slices.ContainsFunc(binding.Subjects, func(s rbacv1.Subject) bool {
			return s.Kind == rbacv1.ServiceAccountKind && s.Name == pod.ServiceAccountName && s.Namespace == testNamespace
		}) {
			continue
		}
		role := &rbacv1.Role{}
		c.get(binding.RoleRef.Name, role)
		for _, rule := range role.Rules {
			if slices.Contains(rule.Resources, "secrets") && slices.Contains(rule.ResourceNames, name) &&
				slices.Contains(rule.Verbs, "get") && slices.Contains(rule.Verbs, "update") {
				allowed = true
			}
		}
	}
	if !allowed {
		c.t.Fatalf("ServiceAccount %s may not get and update Secret %s", pod.ServiceAccountName, name)
	}

	config := clientcmdapi.NewConfig()
	config.Clusters["kcp"] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: ca}
	config.AuthInfos["kcp"] = &clientcmdapi.AuthInfo{Token: "kcp-admin-token"}
	config.Contexts["kcp"] = &clientcmdapi.Context{Cluster: "kcp", AuthInfo: "kcp"}
	config.CurrentContext = "kcp"
	kubeconfig, err := clientcmd.Write(*config)
	if err != nil {
		c.t.Fatal(err)
	}
	// The Secret has to exist: the hub does not create it.
	secret := &corev1.Secret{}
	c.get(name, secret)
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	secret.Data["kubeconfig"] = kubeconfig
	if err := c.client.Update(c.t.Context(), secret); err != nil {
		c.t.Fatal(err)
	}
}

// parseCertificate is the first certificate of a PEM bundle.
func parseCertificate(t *testing.T, data []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatal("no PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// TestEmbeddedPlatformWithAnAddon installs a Platform with embedded kcp from
// the smallest manifest an administrator can write, and the edges add-on on
// it, with the operator's real reconcilers. Each of the four Platform
// sub-reconcilers was written against the others' documentation; this runs
// them against each other.
func TestEmbeddedPlatformWithAnAddon(t *testing.T) {
	p := defaultedPlatform(t, `
apiVersion: operator.railgrid.ai/v1alpha1
kind: Platform
metadata: {name: railgrid, namespace: railgrid-system}
spec:
  version: v2.0.0
  externalURL: https://console.example.com
  apiURL: https://api.example.com
  kcp: {embedded: {}}
  gateway: {parentRef: {name: public, namespace: gateways}}
`)
	p.Generation, p.UID = 1, "platform-uid"
	c := newCluster(t, p)

	const (
		identityReady = operatorv1alpha1.PlatformConditionIdentityReady
		kcpReady      = operatorv1alpha1.PlatformConditionKCPReady
		databaseReady = operatorv1alpha1.PlatformConditionDatabaseReady
		hubReady      = operatorv1alpha1.PlatformConditionHubReady
		ready         = operatorv1alpha1.ConditionReady

		dexName      = "railgrid-dex"
		postgresName = "railgrid-postgres"
		hubName      = "railgrid-hub"
		adminSecret  = "railgrid-kcp-admin-kubeconfig"
		hubHost      = "railgrid-hub.railgrid-system.svc"
		internalURL  = "https://" + hubHost + ":6443"
	)
	exists := func(name string, obj client.Object) bool {
		err := c.client.Get(t.Context(), types.NamespacedName{Namespace: testNamespace, Name: name}, obj)
		return err == nil
	}

	// Pass 1: Dex is created and nothing after it runs.
	p = c.reconcilePlatform()
	wantCondition(t, p.Status.Conditions, identityReady, metav1.ConditionFalse, identity.ReasonDexNotAvailable)
	wantCondition(t, p.Status.Conditions, kcpReady, metav1.ConditionUnknown, platform.ReasonBlocked)
	wantCondition(t, p.Status.Conditions, ready, metav1.ConditionFalse, "")
	if exists(hubName, &appsv1.StatefulSet{}) || exists(postgresName, &appsv1.StatefulSet{}) || exists(adminSecret, &corev1.Secret{}) {
		t.Fatal("something was created past a sub-reconciler that is not ready")
	}

	// Pass 2: with Dex up, kcp resolves its names (it is the hub, which does
	// not run yet) and Postgres is created.
	c.rollOutDeployment(dexName)
	p = c.reconcilePlatform()
	wantCondition(t, p.Status.Conditions, identityReady, metav1.ConditionTrue, "")
	wantCondition(t, p.Status.Conditions, kcpReady, metav1.ConditionTrue, "")
	wantCondition(t, p.Status.Conditions, databaseReady, metav1.ConditionFalse, database.ReasonPostgresNotReady)
	wantCondition(t, p.Status.Conditions, hubReady, metav1.ConditionUnknown, platform.ReasonBlocked)
	if exists(hubName, &appsv1.StatefulSet{}) {
		t.Fatal("the hub was created before the database was ready")
	}
	empty := &corev1.Secret{}
	c.get(adminSecret, empty)
	if len(empty.Data) != 0 || empty.Annotations[kcp.ModeAnnotation] != "embedded" {
		t.Fatalf("the admin kubeconfig Secret before the hub runs: annotations %v, %d keys", empty.Annotations, len(empty.Data))
	}

	// Pass 3: with Postgres up, the hub is created.
	c.rollOutStatefulSet(postgresName)
	p = c.reconcilePlatform()
	wantCondition(t, p.Status.Conditions, databaseReady, metav1.ConditionTrue, "")
	wantCondition(t, p.Status.Conditions, hubReady, metav1.ConditionFalse, hub.ReasonHubNotAvailable)

	// Pass 4: the hub's pod is ready, and has not published kcp's admin
	// kubeconfig yet.
	hubSts := c.rollOutStatefulSet(hubName)
	p = c.reconcilePlatform()
	wantCondition(t, p.Status.Conditions, hubReady, metav1.ConditionFalse, hub.ReasonAdminKubeconfigNotPublished)
	wantCondition(t, p.Status.Conditions, ready, metav1.ConditionFalse, "")

	// Pass 5: the hub publishes it, and the Platform is Ready.
	c.startHub(hubSts)
	p = c.reconcilePlatform()
	for _, conditionType := range []string{identityReady, kcpReady, databaseReady, hubReady, ready} {
		wantCondition(t, p.Status.Conditions, conditionType, metav1.ConditionTrue, "")
	}
	if p.Status.Version != "v2.0.0" || p.Status.ObservedGeneration != p.Generation {
		t.Errorf("status.version %q, observedGeneration %d", p.Status.Version, p.Status.ObservedGeneration)
	}

	// A pass over a cluster that is as it should be changes nothing.
	before := p.DeepCopy()
	p = c.reconcilePlatform()
	if p.ResourceVersion != before.ResourceVersion {
		t.Errorf("a pass over a Ready Platform wrote its status again")
	}

	hubPod := hubSts.Spec.Template.Spec
	hubArgs := hubPod.Containers[0].Args

	t.Run("kcp's address is one address", func(t *testing.T) {
		// What status says, what the hub serves kcp at, what it tells
		// kcp to advertise to the add-ons, and what the published
		// kubeconfig names.
		if p.Status.KCP.InternalURL != internalURL || p.Status.KCP.ExternalURL != testAPI {
			t.Errorf("status.kcp = %+v", p.Status.KCP)
		}
		if got := flag(t, hubArgs, "kcp-admin-kubeconfig-server"); got != internalURL {
			t.Errorf("--kcp-admin-kubeconfig-server=%s", got)
		}
		if got := flag(t, hubArgs, "kcp-shard-virtual-workspace-url"); got != internalURL {
			t.Errorf("--kcp-shard-virtual-workspace-url=%s", got)
		}
		if got := flag(t, hubArgs, "kcp-shard-external-url"); got != testAPI {
			t.Errorf("--kcp-shard-external-url=%s", got)
		}
		if got := flag(t, hubArgs, "kcp-secure-port"); got != "6443" {
			t.Errorf("--kcp-secure-port=%s", got)
		}
		if ref := p.Status.KCP.AdminKubeconfigSecretRef; ref == nil || ref.Name != adminSecret || ref.Key != "kubeconfig" ||
			flag(t, hubArgs, "kcp-admin-kubeconfig-secret") != testNamespace+"/"+ref.Name {
			t.Errorf("status.kcp.adminKubeconfigSecretRef = %+v, the hub writes %s", ref, flag(t, hubArgs, "kcp-admin-kubeconfig-secret"))
		}
		published := &corev1.Secret{}
		c.get(adminSecret, published)
		config, err := clientcmd.RESTConfigFromKubeConfig(published.Data[p.Status.KCP.AdminKubeconfigSecretRef.Key])
		if err != nil {
			t.Fatal(err)
		}
		if config.Host != p.Status.KCP.InternalURL {
			t.Errorf("the published kubeconfig names %s", config.Host)
		}
		// The kcp sub-reconciler's record of the mode survived the hub's
		// write and its own later passes.
		if published.Annotations[kcp.ModeAnnotation] != "embedded" || !metav1.IsControlledBy(published, p) {
			t.Errorf("the admin Secret lost its annotation or its owner: %+v", published.ObjectMeta)
		}
		// The hub's Service carries kcp's port, which is what
		// status.services.frontProxy names.
		service := &corev1.Service{}
		c.get(hubName, service)
		ports := map[int32]string{}
		for _, port := range service.Spec.Ports {
			ports[port.Port] = port.TargetPort.String()
		}
		if ports[6443] == "" || ports[9443] == "" {
			t.Errorf("the hub's Service has ports %v", ports)
		}
		if fp := p.Status.Services.FrontProxy; fp == nil || fp.Name != hubName || fp.Port != 6443 {
			t.Errorf("status.services.frontProxy = %+v", fp)
		}
		if h := p.Status.Services.Hub; h == nil || h.Name != hubName || h.Port != 9443 {
			t.Errorf("status.services.hub = %+v", h)
		}
	})

	t.Run("the Gateway reaches kcp by a name of its certificate", func(t *testing.T) {
		// Two BackendTLSPolicies target the hub's Service, one port each:
		// the kcp sub-reconciler's for kcp's port, the hub sub-reconciler's
		// for the console's. Neither may claim the whole Service.
		policies := map[string]*unstructured.Unstructured{}
		for _, item := range c.list(resources.BackendTLSPolicyGVK) {
			targets, _, _ := unstructured.NestedSlice(item.Object, "spec", "targetRefs")
			for _, target := range targets {
				ref := target.(map[string]any)
				if ref["name"] != hubName {
					continue
				}
				section, _ := ref["sectionName"].(string)
				if section == "" || policies[section] != nil {
					t.Fatalf("BackendTLSPolicy %s targets Service %s port %q, which %v already covers", item.GetName(), hubName, section, policies)
				}
				policies[section] = item.DeepCopy()
			}
		}
		policy := policies[resources.EmbeddedKCPPortName]
		if policy == nil || policies[resources.HubWebPortName] == nil || len(policies) != 2 {
			t.Fatalf("BackendTLSPolicies on Service %s by port: %v, want kcp's and the console's", hubName, policies)
		}
		if got, _, _ := unstructured.NestedString(policies[resources.HubWebPortName].Object, "spec", "validation", "hostname"); got != "console.example.com" {
			t.Errorf("the console's policy verifies the hub by %q, want the console's host", got)
		}
		hostname, _, _ := unstructured.NestedString(policy.Object, "spec", "validation", "hostname")
		caRefs, _, _ := unstructured.NestedSlice(policy.Object, "spec", "validation", "caCertificateRefs")
		if len(caRefs) != 1 {
			t.Fatalf("policy CA refs: %v", caRefs)
		}
		bundle := &corev1.ConfigMap{}
		c.get(caRefs[0].(map[string]any)["name"].(string), bundle)
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(bundle.Data[resources.CACertKey])) {
			t.Fatal("the policy's ConfigMap holds no CA")
		}

		// The certificate kcp serves: the Secret behind --kcp-tls-cert-file.
		certFile := flag(t, hubArgs, "kcp-tls-cert-file")
		tls := &corev1.Secret{}
		c.get(secretOfVolume(t, hubPod, filepath.Dir(certFile)), tls)
		cert := parseCertificate(t, tls.Data[filepath.Base(certFile)])
		internal, _ := url.Parse(p.Status.KCP.InternalURL)
		for _, name := range []string{hostname, internal.Hostname(), "api.example.com"} {
			if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: name}); err != nil {
				t.Errorf("kcp's certificate does not verify for %q against the policy's CA: %v", name, err)
			}
		}

		// The API's host goes to kcp's port of that Service, the console's
		// host to the hub's web port.
		route := c.getUnstructured(resources.HTTPRouteGVK, resources.RouteName(p, resources.ComponentKCP))
		hostnames, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
		rules, _, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
		backends, _, _ := unstructured.NestedSlice(rules[0].(map[string]any), "backendRefs")
		backend := backends[0].(map[string]any)
		if !slices.Equal(hostnames, []string{"api.example.com"}) || backend["name"] != p.Status.Services.FrontProxy.Name || backend["port"] != int64(p.Status.Services.FrontProxy.Port) {
			t.Errorf("kcp's route: hostnames %v, backend %v", hostnames, backend)
		}
		console := c.getUnstructured(resources.HTTPRouteGVK, resources.RouteName(p, resources.ComponentHub))
		hostnames, _, _ = unstructured.NestedStringSlice(console.Object, "spec", "hostnames")
		rules, _, _ = unstructured.NestedSlice(console.Object, "spec", "rules")
		backends, _, _ = unstructured.NestedSlice(rules[0].(map[string]any), "backendRefs")
		backend = backends[0].(map[string]any)
		if !slices.Equal(hostnames, []string{"console.example.com"}) || backend["name"] != p.Status.Services.Console.Name || backend["port"] != int64(p.Status.Services.Console.Port) {
			t.Errorf("the console's route: hostnames %v, backend %v", hostnames, backend)
		}
		parents, _, _ := unstructured.NestedSlice(route.Object, "spec", "parentRefs")
		if parent := parents[0].(map[string]any); parent["name"] != "public" || parent["namespace"] != "gateways" {
			t.Errorf("kcp's route attaches to %v", parent)
		}
	})

	t.Run("the hub signs users in at the Dex the operator runs", func(t *testing.T) {
		config := &corev1.Secret{}
		c.get(resources.DexConfigSecretName(p), config)
		var dex struct {
			Issuer        string `json:"issuer"`
			StaticClients []struct {
				ID           string   `json:"id"`
				Public       bool     `json:"public"`
				RedirectURIs []string `json:"redirectURIs"`
			} `json:"staticClients"`
			StaticPasswords []struct {
				Email string `json:"email"`
			} `json:"staticPasswords"`
		}
		if err := yaml.Unmarshal(config.Data[resources.DexConfigKey], &dex); err != nil {
			t.Fatal(err)
		}
		if got := flag(t, hubArgs, "idp-issuer-url"); got != dex.Issuer || got != p.Status.Identity.IssuerURL || got != testExternal+"/dex" {
			t.Errorf("--idp-issuer-url=%s, Dex's issuer %s, status %s", got, dex.Issuer, p.Status.Identity.IssuerURL)
		}
		if len(dex.StaticClients) != 1 || flag(t, hubArgs, "idp-client-id") != dex.StaticClients[0].ID || !dex.StaticClients[0].Public {
			t.Errorf("--idp-client-id=%s, Dex's clients %+v", flag(t, hubArgs, "idp-client-id"), dex.StaticClients)
		}
		// The hub's callback, below the address it is told is public.
		if want := flag(t, hubArgs, "api-url") + "/services/authentication/oidc/callback"; !slices.Contains(dex.StaticClients[0].RedirectURIs, want) {
			t.Errorf("Dex's redirect URIs %v do not have the hub's callback %s", dex.StaticClients[0].RedirectURIs, want)
		}
		// No CA: a default install trusts the Gateway's public certificate.
		if slices.ContainsFunc(hubArgs, func(arg string) bool { return strings.HasPrefix(arg, "--idp-ca-file") }) {
			t.Errorf("the hub is given an issuer CA nobody configured: %v", hubArgs)
		}
		// A default install has one manager: the user Dex has.
		if len(dex.StaticPasswords) != 1 || p.Status.Identity.LocalUserEmail != dex.StaticPasswords[0].Email ||
			flag(t, hubArgs, "management-users") != dex.StaticPasswords[0].Email {
			t.Errorf("Dex's user %+v, status %q, --management-users=%s", dex.StaticPasswords, p.Status.Identity.LocalUserEmail, flag(t, hubArgs, "management-users"))
		}
		// Dex's route is the more specific one on the same host.
		route := c.getUnstructured(resources.HTTPRouteGVK, resources.RouteName(p, resources.ComponentDex))
		rules, _, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
		backends, _, _ := unstructured.NestedSlice(rules[0].(map[string]any), "backendRefs")
		if backend := backends[0].(map[string]any); backend["name"] != p.Status.Services.Dex.Name || backend["port"] != int64(p.Status.Services.Dex.Port) {
			t.Errorf("Dex's route goes to %v, status.services.dex is %+v", backend, p.Status.Services.Dex)
		}
	})

	t.Run("the database the add-ons get theirs from", func(t *testing.T) {
		ref := p.Status.Database.AdminSecretRef
		admin := &corev1.Secret{}
		c.get(ref.Name, admin)
		u, err := url.Parse(string(admin.Data[ref.Key]))
		if err != nil || u.Scheme != "postgres" || u.Host != "railgrid-postgres.railgrid-system.svc:5432" {
			t.Errorf("the admin URL does not name the managed Postgres' Service (host %q)", u.Host)
		}
		sts := &appsv1.StatefulSet{}
		c.get(postgresName, sts)
		if image := sts.Spec.Template.Spec.Containers[0].Image; image != "postgres:17" || image != resources.PostgresImage(p) {
			t.Errorf("Postgres runs %s", image)
		}
	})

	// The edges add-on. The hub has not been told about it, so kcp has no
	// workspace for it.
	edges := &operatorv1alpha1.PlatformAddon{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "edges", Generation: 1, UID: "edges-uid"},
		Spec:       operatorv1alpha1.PlatformAddonSpec{PlatformRef: operatorv1alpha1.LocalObjectReference{Name: testPlatform}},
	}
	if err := c.client.Create(t.Context(), edges); err != nil {
		t.Fatal(err)
	}
	const (
		requirementsReady = operatorv1alpha1.PlatformAddonConditionRequirementsReady
		initialized       = operatorv1alpha1.PlatformAddonConditionInitialized
		available         = operatorv1alpha1.PlatformAddonConditionAvailable
	)
	a := c.reconcileAddon("edges")
	wantCondition(t, a.Status.Conditions, requirementsReady, metav1.ConditionFalse, addon.ReasonWorkspaceNotReady)
	if c.kcp.workspace != "root:railgrid:system:addons:edges" {
		t.Errorf("kcp was asked for workspace %q", c.kcp.workspace)
	}
	published := &corev1.Secret{}
	c.get(adminSecret, published)
	if string(c.kcp.adminKubeconfig) != string(published.Data["kubeconfig"]) {
		t.Error("kcp was not asked with the admin kubeconfig the hub published")
	}

	// The PlatformAddon reconciles its Platform, and the hub is restarted
	// with the add-on among its core add-ons: that is what creates the
	// workspace.
	p = c.reconcilePlatform()
	c.get(hubName, hubSts)
	if got := flag(t, hubSts.Spec.Template.Spec.Containers[0].Args, "core-addons"); got != "edges" {
		t.Fatalf("--core-addons=%s", got)
	}
	c.rollOutStatefulSet(hubName)
	c.startHub(hubSts)
	p = c.reconcilePlatform()
	wantCondition(t, p.Status.Conditions, ready, metav1.ConditionTrue, "")
	c.kcp.ready = true

	// init runs as a Job.
	a = c.reconcileAddon("edges")
	wantCondition(t, a.Status.Conditions, requirementsReady, metav1.ConditionTrue, "")
	wantCondition(t, a.Status.Conditions, operatorv1alpha1.PlatformAddonConditionDatabaseReady, metav1.ConditionTrue, addon.ReasonNoDatabase)
	wantCondition(t, a.Status.Conditions, initialized, metav1.ConditionFalse, addon.ReasonInitRunning)
	var jobs batchv1.JobList
	if err := c.client.List(t.Context(), &jobs, client.InNamespace(testNamespace)); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 1 || !metav1.IsControlledBy(&jobs.Items[0], a) {
		t.Fatalf("want the add-on's one init Job, got %d", len(jobs.Items))
	}
	job := &jobs.Items[0]
	initPod := job.Spec.Template.Spec
	initContainer := initPod.Containers[0]
	if initContainer.Image != "ghcr.io/railgrid/railgrid-edges:v2.0.0" || initContainer.Args[0] != "init" {
		t.Errorf("init runs %s %v", initContainer.Image, initContainer.Args)
	}
	if got := flag(t, initContainer.Args, "url"); got != "https://railgrid-addon-edges.railgrid-system.svc:8088" {
		t.Errorf("init registers --url=%s", got)
	}

	// init installs the add-on with kcp's admin kubeconfig, addressed at
	// the add-on's workspace at the address the hub published.
	var kubeconfigPath string
	for _, variable := range initContainer.Env {
		if variable.Name == "KUBECONFIG" {
			kubeconfigPath = variable.Value
		}
	}
	initAdmin := &corev1.Secret{}
	c.get(secretOfVolume(t, initPod, filepath.Dir(kubeconfigPath)), initAdmin)
	initConfig, err := clientcmd.RESTConfigFromKubeConfig(initAdmin.Data[resources.KubeconfigKey])
	if err != nil {
		t.Fatal(err)
	}
	if want := p.Status.KCP.InternalURL + "/clusters/root:railgrid:system:addons:edges"; initConfig.Host != want || initConfig.BearerToken != "kcp-admin-token" {
		t.Errorf("init's kubeconfig names %s, want %s with kcp's admin token", initConfig.Host, want)
	}
	// Its CA is the internal authority, which signed the certificate kcp
	// serves at that address.
	initRoots := x509.NewCertPool()
	if !initRoots.AppendCertsFromPEM(initConfig.CAData) {
		t.Fatal("init's kubeconfig has no CA")
	}
	kcpTLS := &corev1.Secret{}
	c.get(resources.KCPServingCertSecretName(p), kcpTLS)
	if _, err := parseCertificate(t, kcpTLS.Data[resources.TLSCertKey]).Verify(x509.VerifyOptions{Roots: initRoots, DNSName: hubHost}); err != nil {
		t.Errorf("init cannot verify kcp at %s with its kubeconfig's CA: %v", hubHost, err)
	}

	// init leaves the server's kubeconfig in the Secret its flag names,
	// which exists and which its ServiceAccount may write.
	secretNamespace, secretName, _ := strings.Cut(flag(t, initContainer.Args, "write-kubeconfig-secret"), "/")
	if secretNamespace != testNamespace {
		t.Fatalf("--write-kubeconfig-secret names namespace %q", secretNamespace)
	}
	role := &rbacv1.Role{}
	c.get(resources.AddonInitRoleName(a), role)
	if initPod.ServiceAccountName != resources.AddonInitServiceAccountName(a) || len(role.Rules) != 1 || !slices.Contains(role.Rules[0].ResourceNames, secretName) {
		t.Errorf("init runs as %s with rules %+v, and writes Secret %s", initPod.ServiceAccountName, role.Rules, secretName)
	}
	serverKubeconfig := &corev1.Secret{}
	c.get(secretName, serverKubeconfig)
	serverKubeconfig.Data = map[string][]byte{"kubeconfig": []byte("the server's kubeconfig")}
	if err := c.client.Update(t.Context(), serverKubeconfig); err != nil {
		t.Fatal(err)
	}
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	if err := c.client.Status().Update(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	// The server is deployed with what init wrote.
	a = c.reconcileAddon("edges")
	wantCondition(t, a.Status.Conditions, initialized, metav1.ConditionTrue, addon.ReasonInitialized)
	wantCondition(t, a.Status.Conditions, available, metav1.ConditionFalse, addon.ReasonRollingOut)
	server := c.rollOutDeployment(resources.AddonDeploymentName(a))
	a = c.reconcileAddon("edges")
	wantCondition(t, a.Status.Conditions, available, metav1.ConditionTrue, addon.ReasonAvailable)
	wantCondition(t, a.Status.Conditions, ready, metav1.ConditionTrue, "")
	if a.Status.URL != "https://railgrid-addon-edges.railgrid-system.svc:8088" || a.Status.KubeconfigSecretRef == nil || a.Status.KubeconfigSecretRef.Name != secretName {
		t.Errorf("the add-on's status: url %q, kubeconfig %+v", a.Status.URL, a.Status.KubeconfigSecretRef)
	}

	serverPod := server.Spec.Template.Spec
	env := map[string]string{}
	for _, variable := range serverPod.Containers[0].Env {
		env[variable.Name] = variable.Value
	}
	if env["RAILGRID_HUB_EXTERNAL_URL"] != testAPI || env["PORT"] != "8088" {
		t.Errorf("the server's environment: %v", env)
	}
	if got := secretOfVolume(t, serverPod, filepath.Dir(env["RAILGRID_PROVIDER_KUBECONFIG"])); got != secretName {
		t.Errorf("the server mounts its kubeconfig from Secret %s, init wrote %s", got, secretName)
	}
	if serverPod.AutomountServiceAccountToken == nil || *serverPod.AutomountServiceAccountToken {
		t.Error("the add-on's server has a token for the hosting cluster")
	}
	// kcp reaches the server at the URL init registered: the Service has
	// that port and selects the server's pods.
	service := &corev1.Service{}
	c.get(resources.AddonServiceName(a), service)
	if service.Spec.Ports[0].Port != 8088 {
		t.Errorf("the add-on's Service: %+v", service.Spec.Ports)
	}
	for key, value := range service.Spec.Selector {
		if server.Spec.Template.Labels[key] != value {
			t.Errorf("the add-on's Service selects %s=%s, which its pods do not carry", key, value)
		}
	}

	// And the Platform is still Ready, with nothing left to do.
	p = c.reconcilePlatform()
	wantCondition(t, p.Status.Conditions, ready, metav1.ConditionTrue, "")
}

// TestAdminKubeconfigKeyIsTheHubs pins the one name the hub and the operator
// agree on without sharing code: the key of the Secret the hub writes
// embedded kcp's admin kubeconfig under (pkg/hub cannot be imported here, it
// links kcp).
func TestAdminKubeconfigKeyIsTheHubs(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "hub", "adminkubeconfig.go"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `const AdminKubeconfigSecretKey = "` + resources.KubeconfigKey + `"`; !strings.Contains(string(data), want) {
		t.Errorf("pkg/hub/adminkubeconfig.go has no %s: the hub writes the admin kubeconfig under another key than the operator reads", want)
	}
}

// TestSchemeHasWhatTheControllersWrite checks that NewScheme is enough: no
// controller registers a group of its own any more.
func TestSchemeHasWhatTheControllersWrite(t *testing.T) {
	scheme := NewScheme()
	for _, obj := range append(UncachedKinds(),
		&appsv1.Deployment{}, &appsv1.StatefulSet{}, &batchv1.Job{}, &corev1.Secret{}, &corev1.Service{}, &corev1.ConfigMap{},
		&operatorv1alpha1.Platform{}, &operatorv1alpha1.PlatformAddon{}, &operatorv1alpha1.RuntimeCluster{},
	) {
		if kinds, _, err := scheme.ObjectKinds(obj); err != nil || len(kinds) == 0 {
			t.Errorf("%T is not in the operator's scheme: %v", obj, err)
		}
	}
}
