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
	"crypto/x509"
	"encoding/pem"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	namespace = "railgrid-system"
	name      = "railgrid"

	hubName         = "railgrid-hub"
	adminSecretName = "railgrid-kcp-admin-kubeconfig"
	hubTLSName      = "railgrid-hub-tls"
	kcpTLSName      = "railgrid-kcp-tls"

	embeddedInternalURL = "https://railgrid-hub.railgrid-system.svc:6443"
	operatorInternalURL = "https://railgrid-kcp-front-proxy.railgrid-system.svc:6443"
)

func embedded() operatorv1alpha1.PlatformKCP {
	return operatorv1alpha1.PlatformKCP{Embedded: &operatorv1alpha1.EmbeddedKCP{}}
}

func operatorKCP() operatorv1alpha1.PlatformKCP {
	return operatorv1alpha1.PlatformKCP{Operator: &operatorv1alpha1.OperatorKCP{
		Shards: 1, Etcd: operatorv1alpha1.KCPEtcd{Endpoints: []string{"https://etcd:2379"}},
	}}
}

func externalKCP() operatorv1alpha1.PlatformKCP {
	return operatorv1alpha1.PlatformKCP{External: &operatorv1alpha1.ExternalKCP{
		KubeconfigSecretRef: operatorv1alpha1.SecretKeyReference{Name: "my-kcp", Key: "admin.kubeconfig"},
	}}
}

// newPlatform is a Platform as the hub sub-reconciler finds it: the three
// before it have run and written their parts of status.
func newPlatform(kcp operatorv1alpha1.PlatformKCP) *operatorv1alpha1.Platform {
	internalURL := operatorInternalURL
	if kcp.Embedded != nil {
		internalURL = embeddedInternalURL
	}
	return &operatorv1alpha1.Platform{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: "platform-uid", Generation: 2},
		Spec: operatorv1alpha1.PlatformSpec{
			Version:     "v2.0.0",
			ExternalURL: "https://console.example.com",
			APIURL:      "https://api.example.com",
			KCP:         kcp,
			Identity:    operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{}},
			// The console's route is TestConsoleRoute's; the harness here
			// serves no Gateway API.
			Gateway: operatorv1alpha1.PlatformGateway{ManageRoutes: ptr.To(false)},
		},
		Status: operatorv1alpha1.PlatformStatus{
			ObservedGeneration: 1,
			Conditions:         []metav1.Condition{{Type: operatorv1alpha1.PlatformConditionKCPReady, Status: metav1.ConditionTrue, Reason: "Ready"}},
			Identity:           &operatorv1alpha1.PlatformIdentityStatus{IssuerURL: "https://console.example.com/dex", ClientID: "railgrid"},
			KCP: &operatorv1alpha1.PlatformKCPStatus{
				InternalURL:              internalURL,
				ExternalURL:              "https://api.example.com",
				AdminKubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: adminSecretName, Key: resources.KubeconfigKey},
			},
			Database: &operatorv1alpha1.PlatformDatabaseStatus{AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "railgrid-postgres-admin", Key: "url"}},
			Services: &operatorv1alpha1.PlatformServicesStatus{
				FrontProxy: &operatorv1alpha1.ServiceReference{Name: "railgrid-kcp-front-proxy", Port: 6443},
				Dex:        &operatorv1alpha1.ServiceReference{Name: "railgrid-dex", Port: 5556},
			},
		},
	}
}

// adminSecret is kcp's admin kubeconfig Secret as the kcp sub-reconciler
// leaves it: empty for embedded kcp, filled otherwise.
func adminSecret(kubeconfig string) *corev1.Secret {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: adminSecretName}}
	if kubeconfig != "" {
		secret.Data = map[string][]byte{resources.KubeconfigKey: []byte(kubeconfig)}
	}
	return secret
}

// kubeconfigFor is a kubeconfig as the hub publishes one.
func kubeconfigFor(t *testing.T, server string) string {
	t.Helper()
	config := clientcmdapi.NewConfig()
	config.Clusters["kcp"] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: []byte("ca")}
	config.AuthInfos["kcp"] = &clientcmdapi.AuthInfo{Token: "token"}
	config.Contexts["kcp"] = &clientcmdapi.Context{Cluster: "kcp", AuthInfo: "kcp"}
	config.CurrentContext = "kcp"
	data, err := clientcmd.Write(*config)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func addon(addonName, platformName string) *operatorv1alpha1.PlatformAddon {
	return &operatorv1alpha1.PlatformAddon{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: addonName},
		Spec:       operatorv1alpha1.PlatformAddonSpec{PlatformRef: operatorv1alpha1.LocalObjectReference{Name: platformName}},
	}
}

// harness is the sub-reconciler over a fake client that serves as both the
// cached client and the API reader.
type harness struct {
	t      *testing.T
	client client.Client
	sub    platform.SubReconciler
}

func newHarness(t *testing.T, objs ...client.Object) *harness {
	t.Helper()
	// The kinds of operator.NewScheme the hub works with.
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, batchv1.AddToScheme, rbacv1.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	sub := New(platform.Dependencies{Scheme: scheme})
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
		WithStatusSubresource(&appsv1.StatefulSet{}, &appsv1.Deployment{}).Build()
	sub.(*reconciler).deps.Client, sub.(*reconciler).deps.APIReader = c, c
	return &harness{t: t, client: c, sub: sub}
}

// reconcile runs one pass and fails the test when the sub-reconciler changed
// anything of the Platform but status.services.hub and .console.
func (h *harness) reconcile(p *operatorv1alpha1.Platform) platform.Result {
	h.t.Helper()
	before := p.DeepCopy()
	result, err := h.sub.Reconcile(context.Background(), p)
	if err != nil {
		h.t.Fatalf("Reconcile: %v", err)
	}
	after := p.DeepCopy()
	for _, status := range []*operatorv1alpha1.PlatformStatus{&before.Status, &after.Status} {
		if status.Services != nil {
			status.Services.Hub, status.Services.Console = nil, nil
			// status.services itself appears with its first entry.
			if *status.Services == (operatorv1alpha1.PlatformServicesStatus{}) {
				status.Services = nil
			}
		}
	}
	if !equality.Semantic.DeepEqual(before, after) {
		h.t.Fatalf("the sub-reconciler changed more than status.services.hub and .console:\nbefore: %+v\nafter:  %+v", before, after)
	}
	return result
}

func (h *harness) get(objName string, obj client.Object) {
	h.t.Helper()
	if err := h.client.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: objName}, obj); err != nil {
		h.t.Fatalf("getting %T %s: %v", obj, objName, err)
	}
}

func (h *harness) exists(objName string, obj client.Object) bool {
	h.t.Helper()
	err := h.client.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: objName}, obj)
	if err != nil && !apierrors.IsNotFound(err) {
		h.t.Fatal(err)
	}
	return err == nil
}

func (h *harness) deployment() *appsv1.Deployment {
	h.t.Helper()
	var d appsv1.Deployment
	h.get(hubName, &d)
	return &d
}

func (h *harness) statefulSet() *appsv1.StatefulSet {
	h.t.Helper()
	var sts appsv1.StatefulSet
	h.get(hubName, &sts)
	return &sts
}

// deploymentAvailable reports every replica updated and available, as the
// Deployment's controller would.
func (h *harness) deploymentAvailable() {
	h.t.Helper()
	d := h.deployment()
	want := ptr.Deref(d.Spec.Replicas, 1)
	d.Status.ObservedGeneration = d.Generation
	d.Status.Replicas, d.Status.UpdatedReplicas, d.Status.ReadyReplicas, d.Status.AvailableReplicas = want, want, want, want
	if err := h.client.Status().Update(context.Background(), d); err != nil {
		h.t.Fatal(err)
	}
}

// statefulSetReady reports the one replica updated and ready.
func (h *harness) statefulSetReady() {
	h.t.Helper()
	sts := h.statefulSet()
	sts.Status.ObservedGeneration = sts.Generation
	sts.Status.Replicas, sts.Status.UpdatedReplicas, sts.Status.ReadyReplicas = 1, 1, 1
	if err := h.client.Status().Update(context.Background(), sts); err != nil {
		h.t.Fatal(err)
	}
}

// publish writes a kubeconfig into the admin Secret, as the hub does when it
// starts.
func (h *harness) publish(kubeconfig string) {
	h.t.Helper()
	var secret corev1.Secret
	h.get(adminSecretName, &secret)
	secret.Data = map[string][]byte{resources.KubeconfigKey: []byte(kubeconfig)}
	if err := h.client.Update(context.Background(), &secret); err != nil {
		h.t.Fatal(err)
	}
}

func assertOwned(t *testing.T, obj client.Object) {
	t.Helper()
	owner := metav1.GetControllerOf(obj)
	if owner == nil || owner.Kind != "Platform" || owner.Name != name || owner.UID != "platform-uid" {
		t.Errorf("%T %s is not controlled by the Platform: %+v", obj, obj.GetName(), obj.GetOwnerReferences())
	}
}

func hubArgs(t *testing.T, template corev1.PodTemplateSpec) []string {
	t.Helper()
	if len(template.Spec.Containers) != 1 {
		t.Fatalf("want one container, got %d", len(template.Spec.Containers))
	}
	return template.Spec.Containers[0].Args
}

func assertArgs(t *testing.T, args []string, want ...string) {
	t.Helper()
	for _, arg := range want {
		if !slices.Contains(args, arg) {
			t.Errorf("args lack %q:\n%s", arg, strings.Join(args, "\n"))
		}
	}
}

func assertNoArg(t *testing.T, args []string, flags ...string) {
	t.Helper()
	for _, flag := range flags {
		for _, arg := range args {
			if arg == flag || strings.HasPrefix(arg, flag+"=") {
				t.Errorf("args have %q, which this mode does not set", arg)
			}
		}
	}
}

// secretMount returns the Secret a container path is mounted from and the
// items of that volume.
func secretMount(t *testing.T, template corev1.PodTemplateSpec, path string) (string, []corev1.KeyToPath) {
	t.Helper()
	for _, mount := range template.Spec.Containers[0].VolumeMounts {
		if mount.MountPath != path {
			continue
		}
		if !mount.ReadOnly {
			t.Errorf("the mount at %s is writable", path)
		}
		for _, volume := range template.Spec.Volumes {
			if volume.Name == mount.Name && volume.Secret != nil {
				return volume.Secret.SecretName, volume.Secret.Items
			}
		}
	}
	t.Fatalf("no Secret is mounted at %s", path)
	return "", nil
}

func assertRestricted(t *testing.T, template corev1.PodTemplateSpec) {
	t.Helper()
	pod, container := template.Spec.SecurityContext, template.Spec.Containers[0].SecurityContext
	switch {
	case pod == nil || container == nil:
		t.Fatal("no security context")
	case !ptr.Deref(pod.RunAsNonRoot, false):
		t.Error("runAsNonRoot is not set")
	case pod.SeccompProfile == nil || pod.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault:
		t.Error("seccompProfile is not RuntimeDefault")
	case ptr.Deref(container.AllowPrivilegeEscalation, true):
		t.Error("allowPrivilegeEscalation is not false")
	case container.Capabilities == nil || !reflect.DeepEqual(container.Capabilities.Drop, []corev1.Capability{"ALL"}):
		t.Error("capabilities are not all dropped")
	}
}

func TestKCPOfItsOwnRunsADeployment(t *testing.T) {
	for mode, kcp := range map[string]operatorv1alpha1.PlatformKCP{"operator": operatorKCP(), "external": externalKCP()} {
		t.Run(mode, func(t *testing.T) {
			p := newPlatform(kcp)
			h := newHarness(t, adminSecret("a kubeconfig"))

			result := h.reconcile(p)
			if result.Ready || result.Reason != ReasonHubNotAvailable {
				t.Fatalf("before the rollout: %+v, want %s", result, ReasonHubNotAvailable)
			}
			if got := p.Status.Services.Hub; got == nil || got.Name != hubName || got.Port != 9443 {
				t.Errorf("status.services.hub = %+v, want %s:9443", got, hubName)
			}
			if got := p.Status.Services.Console; got == nil || got.Name != hubName || got.Port != 8443 {
				t.Errorf("status.services.console = %+v, want %s:8443", got, hubName)
			}

			d := h.deployment()
			assertOwned(t, d)
			if h.exists(hubName, &appsv1.StatefulSet{}) {
				t.Error("a StatefulSet was created for a hub without embedded kcp")
			}
			if h.exists(hubName, &corev1.ServiceAccount{}) {
				t.Error("a ServiceAccount was created for a hub that does not call the hosting cluster")
			}
			if ptr.Deref(d.Spec.Template.Spec.AutomountServiceAccountToken, true) {
				t.Error("the pod gets a service account token it has no use for")
			}
			assertRestricted(t, d.Spec.Template)

			args := hubArgs(t, d.Spec.Template)
			assertArgs(t, args,
				"--external-kcp-kubeconfig=/etc/railgrid/kcp/kubeconfig",
				"--backend-url=https://railgrid-hub.railgrid-system.svc:9443",
				"--listen-addr=:9443",
				"--web-listen-addr=:8443",
				"--metrics-listen-addr=:9090",
				"--external-url=https://console.example.com",
				"--api-url=https://api.example.com",
				"--serving-cert-file=/etc/railgrid/hub-tls/tls.crt",
				"--serving-key-file=/etc/railgrid/hub-tls/tls.key",
			)
			assertNoArg(t, args, "--embedded-kcp", "--kcp-bind-address", "--kcp-admin-kubeconfig-secret", "--core-addons", "--dev-mode", "--static-auth-token")

			secretName, items := secretMount(t, d.Spec.Template, "/etc/railgrid/kcp")
			if secretName != adminSecretName || len(items) != 1 || items[0].Key != resources.KubeconfigKey || items[0].Path != "kubeconfig" {
				t.Errorf("kcp's kubeconfig is mounted from %s %+v", secretName, items)
			}
			if secretName, _ := secretMount(t, d.Spec.Template, "/etc/railgrid/hub-tls"); secretName != hubTLSName {
				t.Errorf("the serving certificate is mounted from %s, want %s", secretName, hubTLSName)
			}

			var service corev1.Service
			h.get(hubName, &service)
			assertOwned(t, &service)
			ports := map[int32]bool{}
			for _, port := range service.Spec.Ports {
				ports[port.Port] = true
			}
			if !reflect.DeepEqual(ports, map[int32]bool{9443: true, 8443: true}) {
				t.Errorf("Service ports = %+v, want the hub's 9443 and 8443", service.Spec.Ports)
			}
			if !reflect.DeepEqual(service.Spec.Selector, d.Spec.Selector.MatchLabels) {
				t.Errorf("the Service selects %v and the pods are %v", service.Spec.Selector, d.Spec.Selector.MatchLabels)
			}

			h.deploymentAvailable()
			if result := h.reconcile(p); !result.Ready {
				t.Fatalf("after the rollout: %+v, want Ready", result)
			}
			if result.RequeueAfter != 0 {
				t.Error("a hub that is waiting asked to be polled")
			}
		})
	}
}

func TestHubServingCertificateIsForTheServiceKCPDials(t *testing.T) {
	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)

	backend, err := url.Parse(resources.HubBackendURL(p))
	if err != nil {
		t.Fatal(err)
	}
	verifyServingCert(t, h, hubTLSName, backend.Hostname())
	// And for the console's public name, which the Gateway verifies it by.
	verifyServingCert(t, h, hubTLSName, "console.example.com")
}

// verifyServingCert checks that the certificate in a Secret is one a client
// that trusts the Secret's CA accepts for host.
func verifyServingCert(t *testing.T, h *harness, secretName, host string) {
	t.Helper()
	var secret corev1.Secret
	h.get(secretName, &secret)
	assertOwned(t, &secret)
	block, _ := pem.Decode(secret.Data[resources.TLSCertKey])
	if block == nil {
		t.Fatalf("Secret %s holds no certificate", secretName)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(secret.Data[resources.CACertKey]) {
		t.Fatalf("Secret %s holds no CA", secretName)
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: host}); err != nil {
		t.Errorf("the certificate in %s does not verify for %s: %v", secretName, host, err)
	}
}

func TestEmbeddedRunsAStatefulSetOfOne(t *testing.T) {
	p := newPlatform(embedded())
	p.Spec.KCP.Embedded.Storage = resource.MustParse("50Gi")
	p.Spec.KCP.Embedded.StorageClassName = ptr.To("fast")
	// The API refuses this; a Platform that got past it still runs one.
	p.Spec.Hub = &operatorv1alpha1.PlatformHub{Replicas: ptr.To[int32](3)}
	h := newHarness(t, adminSecret(""))

	h.reconcile(p)

	sts := h.statefulSet()
	assertOwned(t, sts)
	if h.exists(hubName, &appsv1.Deployment{}) {
		t.Error("a Deployment was created for a hub with embedded kcp")
	}
	if got := ptr.Deref(sts.Spec.Replicas, 0); got != 1 {
		t.Errorf("replicas = %d, want 1 whatever spec.hub.replicas says", got)
	}
	// With OrderedReady a pod that never becomes Ready is never replaced:
	// a hub that crash-loops on a wrong setting would not get the right one.
	if sts.Spec.PodManagementPolicy != appsv1.ParallelPodManagement {
		t.Errorf("podManagementPolicy = %q, want Parallel", sts.Spec.PodManagementPolicy)
	}
	if len(sts.Spec.VolumeClaimTemplates) != 1 {
		t.Fatalf("want one volume claim template, got %d", len(sts.Spec.VolumeClaimTemplates))
	}
	claim := sts.Spec.VolumeClaimTemplates[0]
	if storage := claim.Spec.Resources.Requests[corev1.ResourceStorage]; storage.String() != "50Gi" || ptr.Deref(claim.Spec.StorageClassName, "") != "fast" {
		t.Errorf("volume claim = %s of class %q, want 50Gi of fast", storage.String(), ptr.Deref(claim.Spec.StorageClassName, ""))
	}
	if policy := sts.Spec.PersistentVolumeClaimRetentionPolicy; policy == nil || policy.WhenDeleted != appsv1.RetainPersistentVolumeClaimRetentionPolicyType {
		t.Error("kcp's volume would be deleted with the StatefulSet")
	}
	mounted := false
	for _, mount := range sts.Spec.Template.Spec.Containers[0].VolumeMounts {
		mounted = mounted || (mount.Name == claim.Name && mount.MountPath == "/data" && !mount.ReadOnly)
	}
	if !mounted {
		t.Error("the volume claim is not mounted at the hub's data directory")
	}
	assertRestricted(t, sts.Spec.Template)

	args := hubArgs(t, sts.Spec.Template)
	assertArgs(t, args,
		"--embedded-kcp",
		"--data-dir=/data",
		"--kcp-root-dir=/data/kcp",
		"--kcp-secure-port=6443",
		"--kcp-bind-address=0.0.0.0",
		"--kcp-tls-cert-file=/etc/railgrid/kcp-tls/tls.crt",
		"--kcp-tls-key-file=/etc/railgrid/kcp-tls/tls.key",
		"--kcp-shard-external-url=https://api.example.com",
		"--kcp-shard-virtual-workspace-url="+embeddedInternalURL,
		"--kcp-admin-kubeconfig-secret="+namespace+"/"+adminSecretName,
		"--kcp-admin-kubeconfig-server="+embeddedInternalURL,
		"--kcp-admin-kubeconfig-ca-file=/etc/railgrid/kcp-tls/ca.crt",
		"--kcp-addon-client-cert-file=/etc/railgrid/kcp-addon-client/tls.crt",
		"--kcp-addon-client-key-file=/etc/railgrid/kcp-addon-client/tls.key",
		"--kcp-addon-ca-file=/etc/railgrid/kcp-addon-trust/ca.crt",
		"--backend-url=https://127.0.0.1:9443",
	)
	assertNoArg(t, args, "--external-kcp-kubeconfig")
	if secretName, _ := secretMount(t, sts.Spec.Template, "/etc/railgrid/kcp-tls"); secretName != kcpTLSName {
		t.Errorf("kcp's certificate is mounted from %s, want %s", secretName, kcpTLSName)
	}
	if secretName, _ := secretMount(t, sts.Spec.Template, "/etc/railgrid/kcp-addon-client"); secretName != "railgrid-kcp-addon-client" {
		t.Errorf("kcp's client certificate for the add-ons is mounted from %s, want railgrid-kcp-addon-client", secretName)
	}
	// The bundle kcp verifies the add-ons' servers by, and its hash, which
	// restarts kcp when it changes.
	trustMounted := false
	for _, volume := range sts.Spec.Template.Spec.Volumes {
		if volume.ConfigMap != nil && volume.ConfigMap.Name == "railgrid-kcp-addon-trust" {
			trustMounted = true
		}
	}
	if !trustMounted {
		t.Error("the add-on trust bundle ConfigMap railgrid-kcp-addon-trust is not mounted")
	}
	if sts.Spec.Template.Annotations[resources.AnnotationKCPAddonTrustHash] == "" {
		t.Errorf("the pod template has no %s annotation", resources.AnnotationKCPAddonTrustHash)
	}

	var service corev1.Service
	h.get(hubName, &service)
	ports := map[int32]bool{}
	for _, port := range service.Spec.Ports {
		ports[port.Port] = true
	}
	if !reflect.DeepEqual(ports, map[int32]bool{9443: true, 8443: true, 6443: true}) {
		t.Errorf("Service ports = %+v, want the hub's 9443 and 8443 and kcp's 6443", service.Spec.Ports)
	}
	if sts.Spec.ServiceName != hubName {
		t.Errorf("serviceName = %q, want %q", sts.Spec.ServiceName, hubName)
	}

	// The published kubeconfig and the public route both have to verify
	// against what kcp serves.
	internal, err := url.Parse(embeddedInternalURL)
	if err != nil {
		t.Fatal(err)
	}
	verifyServingCert(t, h, kcpTLSName, internal.Hostname())
	verifyServingCert(t, h, kcpTLSName, "api.example.com")
	verifyServingCert(t, h, hubTLSName, "console.example.com")
}

func TestEmbeddedPodMayWriteTheAdminSecretAndNothingElse(t *testing.T) {
	p := newPlatform(embedded())
	h := newHarness(t, adminSecret(""))
	h.reconcile(p)

	sts := h.statefulSet()
	if !ptr.Deref(sts.Spec.Template.Spec.AutomountServiceAccountToken, false) || sts.Spec.Template.Spec.ServiceAccountName != hubName {
		t.Errorf("the pod runs as %q with automount %v; it needs its own account's token to publish the kubeconfig",
			sts.Spec.Template.Spec.ServiceAccountName, sts.Spec.Template.Spec.AutomountServiceAccountToken)
	}

	var account corev1.ServiceAccount
	h.get(hubName, &account)
	assertOwned(t, &account)

	var role rbacv1.Role
	h.get(hubName, &role)
	assertOwned(t, &role)
	want := []rbacv1.PolicyRule{{
		APIGroups: []string{""}, Resources: []string{"secrets"}, ResourceNames: []string{adminSecretName}, Verbs: []string{"get", "update"},
	}}
	if !reflect.DeepEqual(role.Rules, want) {
		t.Errorf("Role rules = %+v, want %+v", role.Rules, want)
	}

	var binding rbacv1.RoleBinding
	h.get(hubName, &binding)
	assertOwned(t, &binding)
	if binding.RoleRef.Kind != "Role" || binding.RoleRef.Name != hubName ||
		len(binding.Subjects) != 1 || binding.Subjects[0].Kind != "ServiceAccount" || binding.Subjects[0].Name != hubName || binding.Subjects[0].Namespace != namespace {
		t.Errorf("RoleBinding = %+v to %+v", binding.Subjects, binding.RoleRef)
	}
}

func TestEmbeddedIsReadyOnlyOnceTheAdminKubeconfigIsPublished(t *testing.T) {
	p := newPlatform(embedded())
	h := newHarness(t, adminSecret(""))

	if result := h.reconcile(p); result.Ready || result.Reason != ReasonHubNotAvailable {
		t.Fatalf("before the pod is ready: %+v, want %s", result, ReasonHubNotAvailable)
	}

	h.statefulSetReady()
	result := h.reconcile(p)
	if result.Ready || result.Reason != ReasonAdminKubeconfigNotPublished {
		t.Fatalf("pod ready, Secret empty: %+v, want %s", result, ReasonAdminKubeconfigNotPublished)
	}
	if p.Status.Services.Hub == nil {
		t.Error("status.services.hub is not set while the hub is waiting")
	}

	// A kubeconfig for an address nothing else is told about is not it.
	h.publish(kubeconfigFor(t, "https://10.1.2.3:6443"))
	if result := h.reconcile(p); result.Ready || result.Reason != ReasonAdminKubeconfigNotPublished {
		t.Fatalf("kubeconfig for another address: %+v, want %s", result, ReasonAdminKubeconfigNotPublished)
	}

	h.publish(kubeconfigFor(t, embeddedInternalURL))
	if result := h.reconcile(p); !result.Ready {
		t.Fatalf("pod ready, kubeconfig published: %+v, want Ready", result)
	}

	// The hub restarts: the kubeconfig of the last start is still in the
	// Secret, and its token is no longer kcp's.
	sts := h.statefulSet()
	sts.Status.ReadyReplicas = 0
	if err := h.client.Status().Update(context.Background(), sts); err != nil {
		t.Fatal(err)
	}
	if result := h.reconcile(p); result.Ready {
		t.Fatal("Ready with the hub's pod not ready")
	}
}

func TestEmbeddedRefusesAnInternalURLItDoesNotServe(t *testing.T) {
	p := newPlatform(embedded())
	p.Status.KCP.InternalURL = "https://somewhere-else.railgrid-system.svc:6443"
	h := newHarness(t, adminSecret(""))
	if _, err := h.sub.Reconcile(context.Background(), p); err == nil {
		t.Fatal("want an error: the admin kubeconfig would name an address kcp's certificate is not for")
	}
	if h.exists(hubName, &appsv1.StatefulSet{}) {
		t.Error("the hub was started anyway")
	}
}

func TestCoreAddonsAreThePlatformsAddons(t *testing.T) {
	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"),
		addon("infrastructure", name), addon("edges", name), addon("code", "another-platform"))

	h.reconcile(p)
	before := h.deployment()
	assertArgs(t, hubArgs(t, before.Spec.Template), "--core-addons=edges,infrastructure")

	if err := h.client.Create(context.Background(), addon("ai", name)); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	after := h.deployment()
	assertArgs(t, hubArgs(t, after.Spec.Template), "--core-addons=ai,edges,infrastructure")
	if equality.Semantic.DeepEqual(before.Spec.Template, after.Spec.Template) {
		t.Error("a new add-on left the pod template as it was: the hub would not be restarted with it")
	}

	if err := h.client.Delete(context.Background(), addon("edges", name)); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	assertArgs(t, hubArgs(t, h.deployment().Spec.Template), "--core-addons=ai,infrastructure")
}

func TestAnAddonReconcilesItsPlatform(t *testing.T) {
	requests := platformOfAddon(context.Background(), addon("edges", name))
	if len(requests) != 1 || requests[0].Namespace != namespace || requests[0].Name != name {
		t.Errorf("requests = %+v, want the Platform %s/%s", requests, namespace, name)
	}
	if requests := platformOfAddon(context.Background(), &corev1.Secret{}); len(requests) != 0 {
		t.Errorf("another kind mapped to %+v", requests)
	}
}

func TestIdentityFlagsWithManagedDex(t *testing.T) {
	p := newPlatform(operatorKCP())
	// What the identity sub-reconciler resolves for the Dex it runs.
	p.Status.Identity = &operatorv1alpha1.PlatformIdentityStatus{
		IssuerURL:      "https://console.example.com/dex",
		ClientID:       "railgrid",
		CASecretRef:    &operatorv1alpha1.SecretKeyReference{Name: "railgrid-dex-tls", Key: "ca.crt"},
		BrowserAuthURL: "https://console.example.com/dex/auth",
	}
	ca := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-dex-tls"},
		Data:       map[string][]byte{"ca.crt": []byte("one CA")},
	}
	h := newHarness(t, adminSecret("a kubeconfig"), ca)

	h.reconcile(p)
	d := h.deployment()
	args := hubArgs(t, d.Spec.Template)
	assertArgs(t, args,
		"--idp-issuer-url=https://console.example.com/dex",
		"--idp-client-id=railgrid",
		"--idp-ca-file=/etc/railgrid/identity-ca/ca.crt",
		"--idp-browser-auth-url=https://console.example.com/dex/auth",
	)
	assertNoArg(t, args, "--idp-link-verified-email-issuers")
	secretName, items := secretMount(t, d.Spec.Template, "/etc/railgrid/identity-ca")
	if secretName != "railgrid-dex-tls" || len(items) != 1 || items[0].Key != "ca.crt" || items[0].Path != "ca.crt" {
		t.Errorf("the issuer's CA is mounted from %s %+v", secretName, items)
	}
	// The hub's own login verifies the issuer against the process's roots,
	// not against --idp-ca-file: without the bundle among them a hub behind
	// a privately signed Gateway does not start.
	if got := hubEnv(d.Spec.Template, "SSL_CERT_DIR"); got != "/etc/ssl/certs:/etc/railgrid/identity-ca" {
		t.Errorf("SSL_CERT_DIR = %q, want the image's roots and the issuer's CA", got)
	}

	// The hub reads the bundle once: another one restarts it.
	hash := d.Spec.Template.Annotations[annotationIdentityCAHash]
	if hash == "" {
		t.Fatal("no hash of the issuer's CA on the pod template")
	}
	ca.Data["ca.crt"] = []byte("another CA")
	if err := h.client.Update(context.Background(), ca); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	if got := h.deployment().Spec.Template.Annotations[annotationIdentityCAHash]; got == hash {
		t.Error("a changed CA bundle left its hash as it was")
	}
}

func TestIdentityFlagsWithAnExternalIssuer(t *testing.T) {
	p := newPlatform(embedded())
	p.Spec.Identity = operatorv1alpha1.PlatformIdentity{OIDC: &operatorv1alpha1.OIDCIdentity{
		IssuerURL:                "https://login.example.com",
		ClientID:                 "console",
		LinkVerifiedEmailIssuers: []string{"https://login.example.com", "https://old.example.com"},
	}}
	// The hub reads what the identity sub-reconciler checked and handed on,
	// not the spec.
	p.Status.Identity = &operatorv1alpha1.PlatformIdentityStatus{
		IssuerURL: "https://login.example.com", ClientID: "console",
		LinkVerifiedEmailIssuers: []string{"https://login.example.com", "https://old.example.com"},
	}
	h := newHarness(t, adminSecret(""))

	h.reconcile(p)
	sts := h.statefulSet()
	args := hubArgs(t, sts.Spec.Template)
	assertArgs(t, args,
		"--idp-issuer-url=https://login.example.com",
		"--idp-client-id=console",
		"--idp-link-verified-email-issuers=https://login.example.com,https://old.example.com",
	)
	// The system roots verify it.
	assertNoArg(t, args, "--idp-ca-file", "--idp-browser-auth-url")
	if _, ok := sts.Spec.Template.Annotations[annotationIdentityCAHash]; ok {
		t.Error("a hash of a CA bundle that is not there")
	}
	for _, volume := range sts.Spec.Template.Spec.Volumes {
		if volume.Name == identityCAVolume {
			t.Error("a CA bundle is mounted that status.identity does not name")
		}
	}
	if got := hubEnv(sts.Spec.Template, "SSL_CERT_DIR"); got != "" {
		t.Errorf("SSL_CERT_DIR = %q without a CA bundle", got)
	}
}

// hubEnv is the value of an environment variable of the hub's container,
// empty when it is not set.
func hubEnv(template corev1.PodTemplateSpec, name string) string {
	for _, env := range template.Spec.Containers[0].Env {
		if env.Name == name {
			return env.Value
		}
	}
	return ""
}

func TestMissingIdentityCAIsNotReady(t *testing.T) {
	p := newPlatform(operatorKCP())
	p.Status.Identity.CASecretRef = &operatorv1alpha1.SecretKeyReference{Name: "railgrid-dex-tls", Key: "ca.crt"}
	h := newHarness(t, adminSecret("a kubeconfig"))

	if result := h.reconcile(p); result.Ready || result.Reason != ReasonIdentityCANotFound {
		t.Fatalf("result = %+v, want %s", result, ReasonIdentityCANotFound)
	}
	if h.exists(hubName, &appsv1.Deployment{}) {
		t.Error("a hub was started that cannot verify its issuer")
	}
}

func TestMissingKCPKubeconfigIsNotReady(t *testing.T) {
	for what, objs := range map[string][]client.Object{"no Secret": nil, "empty Secret": {adminSecret("")}} {
		t.Run(what, func(t *testing.T) {
			p := newPlatform(operatorKCP())
			h := newHarness(t, objs...)
			if result := h.reconcile(p); result.Ready || result.Reason != ReasonKCPKubeconfigNotFound {
				t.Fatalf("result = %+v, want %s", result, ReasonKCPKubeconfigNotFound)
			}
			if h.exists(hubName, &appsv1.Deployment{}) {
				t.Error("a hub was started without kcp's kubeconfig")
			}
			if p.Status.Services != nil && p.Status.Services.Hub != nil {
				t.Error("status.services.hub names a Service that was not created")
			}
		})
	}
}

func TestWhatThePodReadsOnceRollsIt(t *testing.T) {
	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"))

	h.reconcile(p)
	first := h.deployment()
	certHash, kubeconfigHash := first.Spec.Template.Annotations[annotationHubCertHash], first.Spec.Template.Annotations[annotationKCPKubeconfigHash]
	if certHash == "" || kubeconfigHash == "" {
		t.Fatalf("pod template annotations = %v, want the hashes of the certificate and the kubeconfig", first.Spec.Template.Annotations)
	}

	// Nothing changed: nothing is written.
	h.reconcile(p)
	second := h.deployment()
	if second.ResourceVersion != first.ResourceVersion {
		t.Error("an unchanged Platform rewrote the Deployment")
	}

	// The certificate is issued again, here because its Secret is gone.
	var cert corev1.Secret
	h.get(hubTLSName, &cert)
	if err := h.client.Delete(context.Background(), &cert); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	third := h.deployment()
	if got := third.Spec.Template.Annotations[annotationHubCertHash]; got == certHash {
		t.Error("a certificate issued again left its hash as it was")
	}
	if got := third.Spec.Template.Annotations[annotationKCPKubeconfigHash]; got != kubeconfigHash {
		t.Error("the kubeconfig's hash changed with the certificate")
	}

	h.publish("another kubeconfig")
	h.reconcile(p)
	if got := h.deployment().Spec.Template.Annotations[annotationKCPKubeconfigHash]; got == kubeconfigHash {
		t.Error("a changed kubeconfig left its hash as it was")
	}
}

func TestEmbeddedKCPCertificateRollsThePod(t *testing.T) {
	p := newPlatform(embedded())
	h := newHarness(t, adminSecret(""))

	h.reconcile(p)
	first := h.statefulSet().Spec.Template.Annotations
	if first[annotationKCPCertHash] == "" || first[annotationHubCertHash] == "" {
		t.Fatalf("pod template annotations = %v, want the hashes of both certificates", first)
	}
	// The hub writes the admin kubeconfig itself: a hash of it would
	// restart the hub for what the hub just did.
	if _, ok := first[annotationKCPKubeconfigHash]; ok {
		t.Error("the pod template carries a hash of the Secret the pod writes")
	}
	h.statefulSetReady()
	h.publish(kubeconfigFor(t, embeddedInternalURL))
	h.reconcile(p)
	if got := h.statefulSet().Spec.Template.Annotations; !reflect.DeepEqual(got, first) {
		t.Errorf("publishing the admin kubeconfig changed the pod template: %v, was %v", got, first)
	}

	var cert corev1.Secret
	h.get(kcpTLSName, &cert)
	if err := h.client.Delete(context.Background(), &cert); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	if got := h.statefulSet().Spec.Template.Annotations[annotationKCPCertHash]; got == first[annotationKCPCertHash] {
		t.Error("kcp's certificate issued again left its hash as it was")
	}
}

func TestHubSpecBecomesFlags(t *testing.T) {
	p := newPlatform(operatorKCP())
	p.Spec.Images = map[string]string{"hub": "registry.example.com/hub:test"}
	p.Spec.Hub = &operatorv1alpha1.PlatformHub{
		Replicas:            ptr.To[int32](3),
		Resources:           corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}},
		ExtraArgs:           []string{"--management-users=admin@example.com", "-v=4"},
		DefaultOrgsPerUser:  ptr.To[int32](7),
		FreeOrgsPerUser:     ptr.To[int32](0),
		FreeOrgMembers:      ptr.To[int32](5),
		MeteringDefaultPlan: "starter",
		TrustedProxyCIDRs:   []string{"10.0.0.0/8", "192.168.0.0/16"},
		DisableTokenLogin:   true,
	}
	h := newHarness(t, adminSecret("a kubeconfig"))

	h.reconcile(p)
	d := h.deployment()
	if got := ptr.Deref(d.Spec.Replicas, 0); got != 3 {
		t.Errorf("replicas = %d, want 3", got)
	}
	container := d.Spec.Template.Spec.Containers[0]
	if container.Image != "registry.example.com/hub:test" {
		t.Errorf("image = %q", container.Image)
	}
	if !equality.Semantic.DeepEqual(container.Resources, p.Spec.Hub.Resources) {
		t.Errorf("resources = %+v, want the spec's", container.Resources)
	}
	assertArgs(t, container.Args,
		"--default-orgs-per-user=7",
		"--free-orgs-per-user=0",
		"--free-org-members=5",
		"--metering-default-plan=starter",
		"--trusted-proxy-cidrs=10.0.0.0/8,192.168.0.0/16",
		"--disable-token-login",
	)
	if n := len(container.Args); !reflect.DeepEqual(container.Args[n-2:], p.Spec.Hub.ExtraArgs) {
		t.Errorf("args end in %v, want spec.hub.extraArgs last so that they win", container.Args[n-2:])
	}

	// Three replicas are available when three are.
	d.Status.ObservedGeneration = d.Generation
	d.Status.Replicas, d.Status.UpdatedReplicas, d.Status.AvailableReplicas = 3, 3, 2
	if err := h.client.Status().Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if result := h.reconcile(p); result.Ready {
		t.Error("Ready with two of three replicas available")
	}
	h.deploymentAvailable()
	if result := h.reconcile(p); !result.Ready {
		t.Errorf("three of three available: %+v", result)
	}
}

func TestWithoutHubSpecTheHubsDefaultsApply(t *testing.T) {
	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)

	d := h.deployment()
	if got := ptr.Deref(d.Spec.Replicas, 0); got != 1 {
		t.Errorf("replicas = %d, want 1", got)
	}
	assertNoArg(t, hubArgs(t, d.Spec.Template), "--default-orgs-per-user", "--free-orgs-per-user", "--free-org-members", "--metering-default-plan", "--trusted-proxy-cidrs", "--disable-token-login",
		"--management-users", "--portal-frame-source", "--idp-link-verified-email-issuers")
	if d.Spec.Template.Spec.Containers[0].Image != "ghcr.io/railgrid/railgrid-hub:v2.0.0" {
		t.Errorf("image = %q", d.Spec.Template.Spec.Containers[0].Image)
	}
}

func TestOtherServicesInStatusAreLeftAlone(t *testing.T) {
	p := newPlatform(operatorKCP())
	h := newHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)
	if p.Status.Services.FrontProxy == nil || p.Status.Services.Dex == nil {
		t.Errorf("status.services = %+v: the front proxy's and Dex's entries are not this sub-reconciler's", p.Status.Services)
	}

	// With nothing in status.services yet, only the hub's entry appears.
	p = newPlatform(embedded())
	p.Status.Services = nil
	h = newHarness(t, adminSecret(""))
	h.reconcile(p)
	if p.Status.Services == nil || p.Status.Services.Hub == nil || p.Status.Services.Console == nil || p.Status.Services.FrontProxy != nil || p.Status.Services.Dex != nil {
		t.Errorf("status.services = %+v, want the hub's entries alone", p.Status.Services)
	}
}

func TestEmbeddedVolumeChangeIsReportedNotApplied(t *testing.T) {
	p := newPlatform(embedded())
	h := newHarness(t, adminSecret(kubeconfigFor(t, embeddedInternalURL)))
	h.reconcile(p)
	h.statefulSetReady()

	p.Spec.KCP.Embedded.Storage = resource.MustParse("100Gi")
	result := h.reconcile(p)
	if !result.Ready || !strings.Contains(result.Message, "spec.kcp.embedded.storage") {
		t.Fatalf("result = %+v, want Ready with the volume change in its message", result)
	}
	storage := h.statefulSet().Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
	if storage.String() != "20Gi" {
		t.Errorf("the volume claim template was changed to %s", storage.String())
	}
}

// TestManagersAreTheSpecsOrTheLocalUser checks who the hub is told manages
// the platform: the spec's list, and without one the managed Dex's local
// user while the identity sub-reconciler reports it.
func TestManagersAreTheSpecsOrTheLocalUser(t *testing.T) {
	for name, tc := range map[string]struct {
		spec      []string
		localUser string
		want      string
	}{
		"nobody":                         {},
		"the local user by default":      {localUser: "admin@railgrid.local", want: "--management-users=admin@railgrid.local"},
		"the spec's":                     {spec: []string{"a@example.com", "railgrid:b@example.com"}, want: "--management-users=a@example.com,railgrid:b@example.com"},
		"the spec's, not the local user": {spec: []string{"a@example.com"}, localUser: "admin@railgrid.local", want: "--management-users=a@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(operatorKCP())
			p.Status.Identity.LocalUserEmail = tc.localUser
			if tc.spec != nil {
				p.Spec.Hub = &operatorv1alpha1.PlatformHub{ManagementUsers: tc.spec}
			}
			h := newHarness(t, adminSecret("a kubeconfig"))
			h.reconcile(p)
			args := hubArgs(t, h.deployment().Spec.Template)
			if tc.want == "" {
				assertNoArg(t, args, "--management-users")
				return
			}
			assertArgs(t, args, tc.want)
		})
	}
}

// TestManagedDexLinksIssuersToo checks that the issuers whose users are
// linked reach the hub with the managed Dex as well: they come from
// status.identity, whichever mode filled it.
func TestManagedDexLinksIssuersToo(t *testing.T) {
	p := newPlatform(operatorKCP())
	p.Status.Identity.LinkVerifiedEmailIssuers = []string{"https://old.example.com"}
	h := newHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)
	assertArgs(t, hubArgs(t, h.deployment().Spec.Template), "--idp-link-verified-email-issuers=https://old.example.com")
}

func TestPortalFrameSourcesAreOneFlagEach(t *testing.T) {
	p := newPlatform(operatorKCP())
	p.Spec.Hub = &operatorv1alpha1.PlatformHub{PortalFrameSources: []string{"https://*.preview.example.com", "https://docs.example.com"}}
	h := newHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)
	assertArgs(t, hubArgs(t, h.deployment().Spec.Template),
		"--portal-frame-source=https://*.preview.example.com",
		"--portal-frame-source=https://docs.example.com",
	)
}

func runtimeCluster(clusterName string, gateway *operatorv1alpha1.RuntimeClusterGateway) *operatorv1alpha1.RuntimeCluster {
	return &operatorv1alpha1.RuntimeCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
		Spec:       operatorv1alpha1.RuntimeClusterSpec{Local: &operatorv1alpha1.RuntimeClusterLocal{}, Gateway: gateway},
	}
}

func addonOn(addonName, platformName, clusterName string) *operatorv1alpha1.PlatformAddon {
	a := addon(addonName, platformName)
	a.Spec.RuntimeClusterRef = &operatorv1alpha1.LocalObjectReference{Name: clusterName}
	return a
}

// The console frames the applications an add-on's RuntimeCluster serves (an
// project preview): each Gateway's app domain is a frame source, before
// the administrator's, without anyone listing it.
func TestRuntimeClusterAppDomainsAreFrameSources(t *testing.T) {
	p := newPlatform(operatorKCP())
	p.Spec.Hub = &operatorv1alpha1.PlatformHub{PortalFrameSources: []string{"https://docs.example.com"}}
	h := newHarness(t, adminSecret("a kubeconfig"),
		runtimeCluster("local", &operatorv1alpha1.RuntimeClusterGateway{Name: "gw", Namespace: "gw", AppBaseDomain: "apps.example.com."}),
		runtimeCluster("edge", &operatorv1alpha1.RuntimeClusterGateway{Name: "gw", Namespace: "gw", AppBaseDomain: "edge.example.com", PublicPort: ptr.To[int32](8443)}),
		runtimeCluster("gatewayless", nil),
		runtimeCluster("theirs", &operatorv1alpha1.RuntimeClusterGateway{Name: "gw", Namespace: "gw", AppBaseDomain: "other.example.com"}),
		addonOn("infrastructure", name, "local"),
		addonOn("agents", name, "local"),
		addonOn("edges", name, "edge"),
		addonOn("code", name, "gatewayless"),
		addonOn("ai", name, "missing"),
		addonOn("apps", "another-platform", "theirs"),
	)
	h.reconcile(p)
	got := slices.DeleteFunc(hubArgs(t, h.deployment().Spec.Template), func(arg string) bool {
		return !strings.HasPrefix(arg, "--portal-frame-source=")
	})
	want := []string{
		"--portal-frame-source=https://*.apps.example.com",
		"--portal-frame-source=https://*.edge.example.com:8443",
		"--portal-frame-source=https://docs.example.com",
	}
	if !slices.Equal(got, want) {
		t.Errorf("frame source flags = %q, want %q", got, want)
	}
}

func TestARuntimeClusterReconcilesThePlatformsOnIt(t *testing.T) {
	h := newHarness(t,
		addonOn("infrastructure", name, "local"),
		addonOn("agents", name, "local"),
		addonOn("apps", "another-platform", "local"),
		addonOn("edges", "third-platform", "elsewhere"),
	)
	got := platformsOfRuntimeCluster(h.client)(context.Background(), runtimeCluster("local", nil))
	want := []types.NamespacedName{{Namespace: namespace, Name: name}, {Namespace: namespace, Name: "another-platform"}}
	var names []types.NamespacedName
	for _, request := range got {
		names = append(names, request.NamespacedName)
	}
	slices.SortFunc(names, func(a, b types.NamespacedName) int { return strings.Compare(b.Name, a.Name) })
	if !slices.Equal(names, want) {
		t.Errorf("requests = %v, want %v", names, want)
	}
}

// TestExternalKCPReachesTheHubAtItsOwnAddress checks spec.kcp.external.hubURL:
// the hub is started with it as its backend address, the same one the kcp
// sub-reconciler renders into the mappings, and serves a certificate for it.
func TestExternalKCPReachesTheHubAtItsOwnAddress(t *testing.T) {
	p := newPlatform(operatorv1alpha1.PlatformKCP{External: &operatorv1alpha1.ExternalKCP{
		KubeconfigSecretRef: operatorv1alpha1.SecretKeyReference{Name: "theirs", Key: "kubeconfig"},
		HubURL:              "https://hub.example.com:8443",
	}})
	h := newHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)

	assertArgs(t, hubArgs(t, h.deployment().Spec.Template), "--backend-url=https://hub.example.com:8443")
	if got := resources.HubBackendURL(p); got != "https://hub.example.com:8443" {
		t.Errorf("the mappings' backend is %q", got)
	}

	var secret corev1.Secret
	h.get(hubTLSName, &secret)
	block, _ := pem.Decode(secret.Data[corev1.TLSCertKey])
	if block == nil {
		t.Fatal("no certificate in the hub's serving Secret")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"hub.example.com", "railgrid-hub.railgrid-system.svc"} {
		if err := cert.VerifyHostname(host); err != nil {
			t.Errorf("the hub's certificate is not for %s: %v", host, err)
		}
	}
}

// An external kcp is given the add-on trust bundle by its administrator, so
// the bundle and the add-on endpoint CA in it are kept in that mode too: the
// infrastructure add-on issues from the CA whichever kcp it serves.
func TestExternalKCPKeepsTheAddonEndpointTrust(t *testing.T) {
	p := newPlatform(externalKCP())
	infrastructure := addon("infrastructure", name)
	infrastructure.Spec.RuntimeClusterRef = &operatorv1alpha1.LocalObjectReference{Name: "dev"}
	cluster := &operatorv1alpha1.RuntimeCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "dev"},
		Spec: operatorv1alpha1.RuntimeClusterSpec{
			AddonGateway: &operatorv1alpha1.RuntimeClusterAddonGateway{Name: "addons", Namespace: "envoy", BaseDomain: "addons.example.com"},
		},
	}
	h := newHarness(t, adminSecret("a kubeconfig"), infrastructure, cluster)
	h.reconcile(p)

	var ca corev1.Secret
	h.get(resources.AddonEndpointCASecretName(p), &ca)
	block, _ := pem.Decode(ca.Data[corev1.TLSCertKey])
	if block == nil {
		t.Fatal("no certificate in the add-on endpoint CA Secret")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.PermittedDNSDomains) != 1 || cert.PermittedDNSDomains[0] != "addons.example.com" {
		t.Errorf("the add-on endpoint CA is constrained to %v, want addons.example.com", cert.PermittedDNSDomains)
	}
	var trust corev1.ConfigMap
	h.get(resources.KCPAddonTrustConfigMapName(p), &trust)
	if n := strings.Count(trust.Data[resources.CACertKey], "BEGIN CERTIFICATE"); n != 2 {
		t.Errorf("the trust bundle holds %d certificates, want the internal and the add-on endpoint CA", n)
	}
	// The hub runs no kcp here, so nothing of it restarts with the bundle.
	if _, set := h.deployment().Spec.Template.Annotations[resources.AnnotationKCPAddonTrustHash]; set {
		t.Error("the hub's pods carry the trust hash without embedded kcp")
	}
}

// TestNewLeavesTheSchemeAlone pins that the sub-reconciler registers nothing:
// the kinds it writes are in operator.NewScheme.
func TestNewLeavesTheSchemeAlone(t *testing.T) {
	scheme := runtime.NewScheme()
	New(platform.Dependencies{Scheme: scheme})
	if len(scheme.AllKnownTypes()) != 0 {
		t.Errorf("New registered %d types in the scheme it was given", len(scheme.AllKnownTypes()))
	}
}

// newGatewayHarness is newHarness on a cluster that serves the Gateway API
// kinds the console's route needs.
func newGatewayHarness(t *testing.T, objs ...client.Object) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, batchv1.AddToScheme, rbacv1.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		operatorv1alpha1.SchemeGroupVersion.WithKind("Platform"),
		corev1.SchemeGroupVersion.WithKind("Secret"), corev1.SchemeGroupVersion.WithKind("ConfigMap"), corev1.SchemeGroupVersion.WithKind("Service"),
		corev1.SchemeGroupVersion.WithKind("ServiceAccount"), rbacv1.SchemeGroupVersion.WithKind("Role"), rbacv1.SchemeGroupVersion.WithKind("RoleBinding"),
		appsv1.SchemeGroupVersion.WithKind("Deployment"), appsv1.SchemeGroupVersion.WithKind("StatefulSet"),
		resources.HTTPRouteGVK, resources.BackendTLSPolicyGVK,
	} {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	sub := New(platform.Dependencies{Scheme: scheme})
	c := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(objs...).
		WithStatusSubresource(&appsv1.StatefulSet{}, &appsv1.Deployment{}).Build()
	sub.(*reconciler).deps.Client, sub.(*reconciler).deps.APIReader = c, c
	return &harness{t: t, client: c, sub: sub}
}

// TestConsoleRoute: with managed routes, the host of spec.externalURL is sent
// to the hub's web port, over TLS the Gateway verifies against the internal
// authority by the console's name; turning the routes off takes it away
// again, and without a Gateway to attach to the hub is not Ready.
func TestConsoleRoute(t *testing.T) {
	p := newPlatform(operatorKCP())
	p.Spec.Gateway = operatorv1alpha1.PlatformGateway{ParentRef: &operatorv1alpha1.GatewayParentReference{Name: "public", Namespace: "gateways"}}
	h := newGatewayHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)

	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(resources.HTTPRouteGVK)
	h.get("railgrid-hub", route)
	assertOwned(t, route)
	hostnames, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
	if !reflect.DeepEqual(hostnames, []string{"console.example.com"}) {
		t.Errorf("route hostnames = %v, want the console's host", hostnames)
	}
	rules, _, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
	if len(rules) != 1 {
		t.Fatalf("route rules = %v, want one", rules)
	}
	rule := rules[0].(map[string]any)
	backend := rule["backendRefs"].([]any)[0].(map[string]any)
	path, _, _ := unstructured.NestedString(rule, "matches")
	if _ = path; backend["name"] != hubName || backend["port"] != int64(8443) {
		t.Errorf("route backend = %v, want %s:8443", backend, hubName)
	}
	if timeouts, _, _ := unstructured.NestedStringMap(rule, "timeouts"); timeouts["request"] != "0s" {
		t.Errorf("route timeouts = %v, want them off", timeouts)
	}
	policy := &unstructured.Unstructured{}
	policy.SetGroupVersionKind(resources.BackendTLSPolicyGVK)
	h.get("railgrid-hub", policy)
	if got, _, _ := unstructured.NestedString(policy.Object, "spec", "validation", "hostname"); got != "console.example.com" {
		t.Errorf("policy hostname = %q, want the console's host", got)
	}
	if got := p.Status.Services.Console; got == nil || got.Port != 8443 {
		t.Errorf("status.services.console = %+v", got)
	}

	// Routes turned off: the route and the policy go.
	p.Spec.Gateway.ManageRoutes = ptr.To(false)
	h.reconcile(p)
	if h.exists("railgrid-hub", route) || h.exists("railgrid-hub", policy) {
		t.Error("the route or its policy survived manageRoutes false")
	}

	// Managed routes with no Gateway named: not Ready, and says so.
	p.Spec.Gateway = operatorv1alpha1.PlatformGateway{}
	if result := h.reconcile(p); result.Ready || result.Reason != ReasonGatewayNotConfigured {
		t.Errorf("without a Gateway: %+v, want %s", result, ReasonGatewayNotConfigured)
	}
}

// meteringShardConfig is what the kcp sub-reconciler writes for embedded kcp
// to call metering.
func meteringShardConfig(policy string) []client.Object {
	return []client.Object{
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-metering-shard"},
			Data:       map[string]string{"admission.yaml": "a", "globalwebhook.yaml": "w", "audit-policy.yaml": policy},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-metering-shard"},
			Data:       map[string][]byte{"kubeconfig": []byte("k")},
		},
	}
}

var meteringFlags = []string{"--kcp-admission-config-file", "--kcp-audit-policy-file", "--kcp-audit-webhook-config-file"}

func TestEmbeddedKCPCallsMetering(t *testing.T) {
	p := newPlatform(embedded())
	p.Spec.Metering = &operatorv1alpha1.PlatformMetering{Image: "metering:v1", DefaultPlan: "free"}

	// Before the kcp sub-reconciler wrote the files there is nothing to
	// start kcp with.
	h := newHarness(t, adminSecret(""))
	if result := h.reconcile(p); result.Ready || result.Reason != ReasonMeteringShardConfigNotFound {
		t.Fatalf("got Ready=%v reason %q, want %s", result.Ready, result.Reason, ReasonMeteringShardConfigNotFound)
	}

	h = newHarness(t, append(meteringShardConfig("p"), adminSecret(""))...)
	h.reconcile(p)
	template := h.statefulSet().Spec.Template
	assertArgs(t, hubArgs(t, template),
		"--kcp-admission-config-file=/etc/railgrid/metering/admission.yaml",
		"--kcp-audit-policy-file=/etc/railgrid/metering/audit-policy.yaml",
		"--kcp-audit-webhook-config-file=/etc/railgrid/metering/audit-webhook.kubeconfig",
		"--metering-default-plan=free",
	)
	var volume *corev1.Volume
	for _, mount := range template.Spec.Containers[0].VolumeMounts {
		if mount.MountPath != "/etc/railgrid/metering" {
			continue
		}
		if !mount.ReadOnly {
			t.Error("the metering files are mounted writable")
		}
		for i := range template.Spec.Volumes {
			if template.Spec.Volumes[i].Name == mount.Name {
				volume = &template.Spec.Volumes[i]
			}
		}
	}
	if volume == nil || volume.Projected == nil || len(volume.Projected.Sources) != 2 {
		t.Fatalf("the metering files are not projected into /etc/railgrid/metering: %+v", volume)
	}
	configMap, secret := volume.Projected.Sources[0].ConfigMap, volume.Projected.Sources[1].Secret
	if configMap == nil || configMap.Name != "railgrid-metering-shard" || len(configMap.Items) != 0 {
		t.Errorf("projected ConfigMap = %+v, want all of railgrid-metering-shard", configMap)
	}
	if secret == nil || secret.Name != "railgrid-metering-shard" ||
		!reflect.DeepEqual(secret.Items, []corev1.KeyToPath{{Key: "kubeconfig", Path: "audit-webhook.kubeconfig"}}) {
		t.Errorf("projected Secret = %+v, want its kubeconfig as audit-webhook.kubeconfig", secret)
	}
	hash := template.Annotations[annotationMeteringHash]
	if hash == "" {
		t.Fatal("the pod template has no hash of the metering files")
	}

	// kcp reads the files once: a change rolls the pod.
	var cm corev1.ConfigMap
	h.get("railgrid-metering-shard", &cm)
	cm.Data["audit-policy.yaml"] = "another policy"
	if err := h.client.Update(context.Background(), &cm); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	if got := h.statefulSet().Spec.Template.Annotations[annotationMeteringHash]; got == hash || got == "" {
		t.Error("a changed metering ConfigMap left the hash as it was")
	}

	// Without spec.metering the flags, the mount and the hash go.
	p.Spec.Metering = nil
	h.reconcile(p)
	template = h.statefulSet().Spec.Template
	assertNoArg(t, hubArgs(t, template), meteringFlags...)
	for _, mount := range template.Spec.Containers[0].VolumeMounts {
		if mount.MountPath == "/etc/railgrid/metering" {
			t.Error("the metering files are still mounted")
		}
	}
	if _, ok := template.Annotations[annotationMeteringHash]; ok {
		t.Error("the metering hash is still on the pod template")
	}
}

func TestOnlyEmbeddedKCPIsGivenMeteringFlags(t *testing.T) {
	p := newPlatform(operatorKCP())
	p.Spec.Metering = &operatorv1alpha1.PlatformMetering{Image: "metering:v1"}
	h := newHarness(t, adminSecret("a kubeconfig"))
	h.reconcile(p)
	template := h.deployment().Spec.Template
	// kcp-operator's shards are given the files; the hub runs no kcp.
	assertNoArg(t, hubArgs(t, template), meteringFlags...)
	if _, ok := template.Annotations[annotationMeteringHash]; ok {
		t.Error("a hub without kcp carries the metering hash")
	}
}

func TestHubTelemetryFlags(t *testing.T) {
	telemetryFlags := []string{"--telemetry=", "--telemetry-instance-report=", "--telemetry-url=", "--telemetry-website-id="}

	// Default: no telemetry flags emitted.
	got := args(newPlatform(embedded()), inputs{embedded: true})
	for _, flag := range telemetryFlags {
		for _, arg := range got {
			if strings.HasPrefix(arg, flag) {
				t.Errorf("default args unexpectedly contain %q", arg)
			}
		}
	}

	// Disabled + instance report disabled + custom backend.
	p := newPlatform(embedded())
	p.Spec.Hub = &operatorv1alpha1.PlatformHub{
		Telemetry: &operatorv1alpha1.PlatformTelemetry{
			Enabled:        ptr.To(false),
			InstanceReport: ptr.To(false),
			URL:            "https://telemetry.example.com",
			WebsiteID:      "site-123",
		},
	}
	got = args(p, inputs{embedded: true})
	for _, want := range []string{
		"--telemetry=false",
		"--telemetry-instance-report=false",
		"--telemetry-url=https://telemetry.example.com",
		"--telemetry-website-id=site-123",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("args missing %q; got %v", want, got)
		}
	}
}

func TestHubNotificationWebhookFlagsAndSecretHash(t *testing.T) {
	ref := operatorv1alpha1.SecretKeyReference{Name: "notify-secret", Key: "secret"}
	p := newPlatform(embedded())
	p.Spec.Hub = &operatorv1alpha1.PlatformHub{
		Notifications: &operatorv1alpha1.PlatformNotifications{
			WebhookURL: "https://notify.example.com/hooks/railgrid",
			SecretRef:  ref,
		},
	}

	got := args(p, inputs{embedded: true, notificationSecret: &ref, notificationSecretHash: "abc123"})
	for _, want := range []string{
		"--notification-webhook-url=https://notify.example.com/hooks/railgrid",
		"--notification-webhook-secret-file=" + notificationSecretMount + "/" + notificationSecretFile,
	} {
		if !slices.Contains(got, want) {
			t.Errorf("args missing %q; got %v", want, got)
		}
	}

	tpl := podTemplate(p, inputs{embedded: true, notificationSecret: &ref, notificationSecretHash: "abc123"}, nil, corev1.PodTemplateSpec{})
	if tpl.Annotations[annotationNotificationSecretHash] != "abc123" {
		t.Errorf("annotation %s = %q, want abc123", annotationNotificationSecretHash, tpl.Annotations[annotationNotificationSecretHash])
	}
	var mounted bool
	for _, v := range tpl.Spec.Volumes {
		if v.Name == notificationSecretVolume {
			mounted = true
		}
	}
	if !mounted {
		t.Errorf("expected volume %q to be mounted", notificationSecretVolume)
	}
}

func TestNotificationWebhookReconcileLifecycle(t *testing.T) {
	ref := operatorv1alpha1.SecretKeyReference{Name: "notify-secret", Key: "secret"}
	newNotifyPlatform := func(url string) *operatorv1alpha1.Platform {
		p := newPlatform(operatorKCP())
		p.Spec.Hub = &operatorv1alpha1.PlatformHub{
			Notifications: &operatorv1alpha1.PlatformNotifications{
				WebhookURL: url,
				SecretRef:  ref,
			},
		}
		return p
	}
	notifySecret := func(val string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: ref.Name},
			Data:       map[string][]byte{ref.Key: []byte(val)},
		}
	}

	// Invalid webhook URL -> ReasonInvalidNotificationWebhook.
	hBad := newHarness(t, adminSecret("a kubeconfig"), notifySecret("whsec_1"))
	if res := hBad.reconcile(newNotifyPlatform("https://:8080/hook")); res.Ready || res.Reason != ReasonInvalidNotificationWebhook {
		t.Fatalf("invalid url result = %+v, want %s", res, ReasonInvalidNotificationWebhook)
	}

	// Missing secret -> ReasonNotificationSecretNotFound.
	hMissing := newHarness(t, adminSecret("a kubeconfig"))
	p := newNotifyPlatform("https://notify.example.com/hook")
	if res := hMissing.reconcile(p); res.Ready || res.Reason != ReasonNotificationSecretNotFound {
		t.Fatalf("missing secret result = %+v, want %s", res, ReasonNotificationSecretNotFound)
	}

	// Whitespace-only secret -> ReasonNotificationSecretNotFound.
	hBlank := newHarness(t, adminSecret("a kubeconfig"), notifySecret("  \n\t "))
	if res := hBlank.reconcile(p); res.Ready || res.Reason != ReasonNotificationSecretNotFound {
		t.Fatalf("blank secret result = %+v, want %s", res, ReasonNotificationSecretNotFound)
	}

	// Valid secret sets hash, mounts volume, and adds flags; rotating secret changes hash; removing clears all.
	h := newHarness(t, adminSecret("a kubeconfig"), notifySecret("whsec_1"))
	h.reconcile(p)
	d1 := h.deployment()
	hash1 := d1.Spec.Template.Annotations[annotationNotificationSecretHash]
	if hash1 == "" {
		t.Fatal("expected notification secret hash annotation")
	}

	s := notifySecret("whsec_2")
	if err := h.client.Update(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)
	hash2 := h.deployment().Spec.Template.Annotations[annotationNotificationSecretHash]
	if hash2 == "" || hash2 == hash1 {
		t.Fatalf("expected rotated hash != %q, got %q", hash1, hash2)
	}

	p.Spec.Hub.Notifications = nil
	h.reconcile(p)
	d3 := h.deployment()
	if _, ok := d3.Spec.Template.Annotations[annotationNotificationSecretHash]; ok {
		t.Error("expected notification secret hash annotation to be removed")
	}
	for _, arg := range d3.Spec.Template.Spec.Containers[0].Args {
		if strings.HasPrefix(arg, "--notification-webhook-") {
			t.Errorf("unexpected leftover notification arg: %q", arg)
		}
	}
}
