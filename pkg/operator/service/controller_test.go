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

package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	testNamespace = "railgrid-system"
	testPlatform  = "railgrid"
	adminToken    = "admin-token"
)

// fakeKCP is the hub the controller asks for a service's workspace.
type fakeKCP struct {
	token   string
	message string
	err     error
	asked   []string

	// deleted are the SystemWorkspaces DeleteWorkspace was called for, and
	// deleteDone and deleteErr what it answers.
	deleted    []string
	deleteDone bool
	deleteErr  error
	// deleteLeft is what it says of a SystemWorkspace it left.
	deleteLeft string
}

func (f *fakeKCP) EnsureWorkspace(_ context.Context, _ []byte, name, displayName, owner string) (string, bool, string, error) {
	f.asked = append(f.asked, name+"/"+displayName)
	return f.token, f.token != "" && f.err == nil, f.message, f.err
}

func (f *fakeKCP) DeleteWorkspace(_ context.Context, _ []byte, name, owner string) (bool, string, error) {
	f.deleted = append(f.deleted, name+" for "+owner)
	if f.deleteDone {
		return true, f.deleteLeft, f.deleteErr
	}
	return false, "the hub is removing it", f.deleteErr
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return scheme
}

func platform(ready metav1.ConditionStatus) *operatorv1alpha1.Platform {
	return &operatorv1alpha1.Platform{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: testPlatform, Generation: 2, UID: "platform-uid"},
		// No Gateway: publishing a port is whoever runs the cluster's.
		Spec: operatorv1alpha1.PlatformSpec{Version: "v2.0.0", ExternalURL: "https://console.example.com"},
		Status: operatorv1alpha1.PlatformStatus{
			Conditions: []metav1.Condition{{
				Type: operatorv1alpha1.ConditionReady, Status: ready, Reason: "Test", ObservedGeneration: 2, LastTransitionTime: metav1.Now(),
			}},
			KCP: &operatorv1alpha1.PlatformKCPStatus{
				AdminKubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "railgrid-kcp-admin-kubeconfig", Key: resources.KubeconfigKey},
			},
		},
	}
}

func adminKubeconfigSecret(t *testing.T) *corev1.Secret {
	t.Helper()
	config := clientcmdapi.NewConfig()
	config.Clusters["root"] = &clientcmdapi.Cluster{Server: "https://railgrid-hub.railgrid-system.svc:6443/clusters/root", CertificateAuthorityData: []byte("the-ca")}
	config.AuthInfos["admin"] = &clientcmdapi.AuthInfo{Token: adminToken}
	config.Contexts["root"] = &clientcmdapi.Context{Cluster: "root", AuthInfo: "admin"}
	config.CurrentContext = "root"
	data, err := clientcmd.Write(*config)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "railgrid-kcp-admin-kubeconfig"},
		Data:       map[string][]byte{resources.KubeconfigKey: data},
	}
}

func switchboard() *operatorv1alpha1.PlatformService {
	return &operatorv1alpha1.PlatformService{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "switchboard", Generation: 1, UID: "service-uid"},
		Spec: operatorv1alpha1.PlatformServiceSpec{
			PlatformRef:      operatorv1alpha1.LocalObjectReference{Name: testPlatform},
			DisplayName:      "Switchboard",
			Image:            "ghcr.io/railgrid/switchboard:v0.1.0",
			ImagePullSecrets: []operatorv1alpha1.LocalObjectReference{{Name: "ghcr"}},
			Init:             &operatorv1alpha1.ServiceInit{Args: []string{"kcp-init", "--admin-kubeconfig=$(KUBECONFIG)", "--kcp-system-workspace=$(RAILGRID_SERVICE_WORKSPACE)"}},
			Args:             []string{"--mode=kcp", "--public-url=$(RAILGRID_SERVICE_PUBLIC_URL)"},
			Env:              []corev1.EnvVar{{Name: "LOG_LEVEL", Value: "debug"}},
			Ports: []operatorv1alpha1.ServicePort{
				{Name: "proxy", Port: 8080, Hostname: "models.example.com"},
				{Name: "health", Port: 8081},
			},
			Probe: &operatorv1alpha1.ServiceProbe{Port: "health", Path: "/readyz"},
		},
	}
}

type harness struct {
	t          *testing.T
	client     client.Client
	reconciler *Reconciler
	kcp        *fakeKCP
}

func newHarness(t *testing.T, objects ...client.Object) *harness {
	t.Helper()
	scheme := testScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&operatorv1alpha1.PlatformService{}, &operatorv1alpha1.Platform{}).Build()
	kcp := &fakeKCP{token: "service-token"}
	return &harness{t: t, client: c, kcp: kcp, reconciler: NewReconciler(c, scheme).WithWorkspaces(kcp)}
}

func (h *harness) reconcile(name string) (ctrl.Result, *operatorv1alpha1.PlatformService) {
	h.t.Helper()
	key := client.ObjectKey{Namespace: testNamespace, Name: name}
	result, err := h.reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
	if err != nil {
		h.t.Fatalf("reconcile: %v", err)
	}
	service := &operatorv1alpha1.PlatformService{}
	if err := h.client.Get(context.Background(), key, service); err != nil {
		h.t.Fatal(err)
	}
	return result, service
}

func condition(t *testing.T, service *operatorv1alpha1.PlatformService, conditionType string) *metav1.Condition {
	t.Helper()
	c := meta.FindStatusCondition(service.Status.Conditions, conditionType)
	if c == nil {
		t.Fatalf("no %s condition in %+v", conditionType, service.Status.Conditions)
	}
	return c
}

func TestServiceWaitsForItsPlatform(t *testing.T) {
	h := newHarness(t, switchboard())
	_, service := h.reconcile("switchboard")
	if c := condition(t, service, operatorv1alpha1.PlatformServiceConditionRequirementsReady); c.Status != metav1.ConditionFalse || c.Reason != ReasonPlatformNotFound {
		t.Fatalf("without a Platform: %+v", c)
	}

	h = newHarness(t, switchboard(), platform(metav1.ConditionFalse), adminKubeconfigSecret(t))
	_, service = h.reconcile("switchboard")
	if c := condition(t, service, operatorv1alpha1.PlatformServiceConditionRequirementsReady); c.Reason != ReasonPlatformNotReady {
		t.Fatalf("with a Platform that is not Ready: %+v", c)
	}
	if len(h.kcp.asked) != 0 {
		t.Fatalf("kcp was asked before the Platform was Ready: %v", h.kcp.asked)
	}
	if c := condition(t, service, operatorv1alpha1.ConditionReady); c.Status == metav1.ConditionTrue {
		t.Fatalf("Ready without a Platform: %+v", c)
	}
}

func TestServicePollsUntilTheHubProvisionedTheWorkspace(t *testing.T) {
	h := newHarness(t, switchboard(), platform(metav1.ConditionTrue), adminKubeconfigSecret(t))
	h.kcp.token, h.kcp.message = "", "SystemWorkspace switchboard was just created"
	result, service := h.reconcile("switchboard")
	if result.RequeueAfter != workspacePoll {
		t.Fatalf("result = %+v, want another pass after %s", result, workspacePoll)
	}
	if c := condition(t, service, operatorv1alpha1.PlatformServiceConditionWorkspaceReady); c.Status != metav1.ConditionFalse || c.Reason != ReasonWorkspaceNotReady || !strings.Contains(c.Message, "just created") {
		t.Fatalf("WorkspaceReady = %+v", c)
	}
	if got := h.kcp.asked; len(got) != 1 || got[0] != "switchboard/Switchboard" {
		t.Fatalf("the hub was asked for %v, want the service's name and display name", got)
	}
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: "service-switchboard"}, &appsv1.Deployment{}); err == nil {
		t.Fatal("the service runs before it has a workspace")
	}

	// kcp not answering is waited out the same way, not an error of the pass.
	h.kcp.err = errors.New("connection refused")
	result, service = h.reconcile("switchboard")
	if c := condition(t, service, operatorv1alpha1.PlatformServiceConditionWorkspaceReady); result.RequeueAfter != workspacePoll || !strings.Contains(c.Message, "connection refused") {
		t.Fatalf("with kcp down: %+v, %+v", result, c)
	}
}

func TestServiceRunsWithItsWorkspaceKubeconfig(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, switchboard(), platform(metav1.ConditionTrue), adminKubeconfigSecret(t))
	_, service := h.reconcile("switchboard")

	if service.Status.WorkspacePath != "root:railgrid:system:services:switchboard" || service.Status.URL != "https://models.example.com" {
		t.Fatalf("status = %+v", service.Status)
	}
	if ref := service.Status.KubeconfigSecretRef; ref == nil || ref.Name != "service-switchboard-kubeconfig" {
		t.Fatalf("kubeconfig ref = %+v", service.Status.KubeconfigSecretRef)
	}

	// The kubeconfig: kcp as the Platform's pods reach it, the service's
	// workspace, the service's token, and nothing of the administrator's.
	secret := &corev1.Secret{}
	if err := h.client.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: "service-switchboard-kubeconfig"}, secret); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(secret.Data[resources.KubeconfigKey]), adminToken) {
		t.Fatal("the service's kubeconfig carries the administrator's token")
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(secret.Data[resources.KubeconfigKey])
	if err != nil {
		t.Fatal(err)
	}
	if config.Host != "https://railgrid-hub.railgrid-system.svc:6443/clusters/root:railgrid:system:services:switchboard" || config.BearerToken != "service-token" || string(config.CAData) != "the-ca" {
		t.Fatalf("kubeconfig = %s %s %s", config.Host, config.BearerToken, config.CAData)
	}
	if !metav1.IsControlledBy(secret, service) {
		t.Fatal("the kubeconfig Secret is not the PlatformService's")
	}

	deployment := &appsv1.Deployment{}
	if err := h.client.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: "service-switchboard"}, deployment); err != nil {
		t.Fatal(err)
	}
	pod := deployment.Spec.Template.Spec
	if len(pod.InitContainers) != 1 || len(pod.Containers) != 1 {
		t.Fatalf("containers = %+v", pod)
	}
	init, server := pod.InitContainers[0], pod.Containers[0]
	if init.Image != "ghcr.io/railgrid/switchboard:v0.1.0" || init.Args[0] != "kcp-init" || server.Args[0] != "--mode=kcp" {
		t.Fatalf("init %v %v, server %v", init.Image, init.Args, server.Args)
	}
	env := map[string]string{}
	for _, e := range server.Env {
		env[e.Name] = e.Value
	}
	if env[KubeconfigEnv] != "/etc/railgrid/kubeconfig/kubeconfig" || env[WorkspaceEnv] != "root:railgrid:system:services:switchboard" ||
		env[PublicURLEnv] != "https://models.example.com" || env["LOG_LEVEL"] != "debug" {
		t.Fatalf("env = %v", env)
	}
	if len(init.Env) != len(server.Env) || len(init.VolumeMounts) != 2 || len(server.VolumeMounts) != 2 {
		t.Fatalf("init and server do not share the environment and the volumes: %+v / %+v", init, server)
	}
	if server.ReadinessProbe == nil || server.ReadinessProbe.HTTPGet.Path != "/readyz" || server.ReadinessProbe.HTTPGet.Port.StrVal != "health" || init.ReadinessProbe != nil {
		t.Fatalf("probe = %+v", server.ReadinessProbe)
	}
	if len(pod.ImagePullSecrets) != 1 || pod.ImagePullSecrets[0].Name != "ghcr" || ptr.Deref(pod.AutomountServiceAccountToken, true) {
		t.Fatalf("pull secrets %v, automount %v", pod.ImagePullSecrets, pod.AutomountServiceAccountToken)
	}
	var scratch *corev1.Volume
	for i := range pod.Volumes {
		if pod.Volumes[i].EmptyDir != nil {
			scratch = &pod.Volumes[i]
		}
	}
	if scratch == nil || scratch.EmptyDir.Medium != corev1.StorageMediumMemory {
		t.Fatalf("what init writes for the server is not kept in memory: %+v", pod.Volumes)
	}

	svc := &corev1.Service{}
	if err := h.client.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: "service-switchboard"}, svc); err != nil {
		t.Fatal(err)
	}
	if len(svc.Spec.Ports) != 2 || svc.Spec.Ports[0].Port != 8080 || svc.Spec.Selector["app.kubernetes.io/name"] != "railgrid-service-switchboard" {
		t.Fatalf("Service = %+v", svc.Spec)
	}

	// Rolled out only when the Deployment says so.
	if c := condition(t, service, operatorv1alpha1.PlatformServiceConditionAvailable); c.Status != metav1.ConditionFalse || c.Reason != ReasonRollingOut {
		t.Fatalf("Available before the rollout = %+v", c)
	}
	deployment.Status = appsv1.DeploymentStatus{ObservedGeneration: deployment.Generation, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
	if err := h.client.Status().Update(ctx, deployment); err != nil {
		t.Fatal(err)
	}
	_, service = h.reconcile("switchboard")
	if c := condition(t, service, operatorv1alpha1.ConditionReady); c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready after the rollout = %+v, conditions %+v", c, service.Status.Conditions)
	}

	// A new token replaces the pods.
	before := deployment.Spec.Template.Annotations[kubeconfigHashAnnotation]
	h.kcp.token = "rotated-token"
	h.reconcile("switchboard")
	if err := h.client.Get(ctx, client.ObjectKeyFromObject(deployment), deployment); err != nil {
		t.Fatal(err)
	}
	if after := deployment.Spec.Template.Annotations[kubeconfigHashAnnotation]; after == "" || after == before {
		t.Fatalf("the pod template did not change with the kubeconfig: %q -> %q", before, after)
	}
}

func TestServiceRefusesAProbeOnNoPort(t *testing.T) {
	service := switchboard()
	service.Spec.Probe.Port = "metrics"
	h := newHarness(t, service, platform(metav1.ConditionTrue), adminKubeconfigSecret(t))
	_, got := h.reconcile("switchboard")
	if c := condition(t, got, operatorv1alpha1.PlatformServiceConditionRequirementsReady); c.Reason != ReasonInvalidSpec || !strings.Contains(c.Message, `"metrics"`) {
		t.Fatalf("RequirementsReady = %+v", c)
	}
}

func TestServiceKubeconfigNeedsAnInlineCA(t *testing.T) {
	config := clientcmdapi.NewConfig()
	config.Clusters["root"] = &clientcmdapi.Cluster{Server: "https://kcp:6443", CertificateAuthority: "/etc/kcp/ca.crt"}
	config.AuthInfos["admin"] = &clientcmdapi.AuthInfo{Token: adminToken}
	config.Contexts["root"] = &clientcmdapi.Context{Cluster: "root", AuthInfo: "admin"}
	config.CurrentContext = "root"
	admin, err := clientcmd.Write(*config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := serviceKubeconfig(admin, "switchboard", "t"); err == nil || !strings.Contains(err.Error(), "inline") {
		t.Fatalf("err = %v, want one asking for an inline CA", err)
	}
}
