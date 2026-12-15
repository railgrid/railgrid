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

package metering

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	namespace = "railgrid-system"
	name      = "railgrid"
	image     = "ghcr.io/railgrid/contrib-metering:v0.0.14"
	workspace = "root:railgrid:system:services:metering"
)

// fakeWorkspaces is the hub's answer for metering's SystemWorkspace.
type fakeWorkspaces struct {
	ready bool
	err   error
	asked []string
}

func (f *fakeWorkspaces) EnsureWorkspace(_ context.Context, _ []byte, name, displayName, owner string) (string, bool, string, error) {
	f.asked = append(f.asked, name+"|"+displayName+"|"+owner)
	if f.err != nil {
		return "", false, "", f.err
	}
	if !f.ready {
		return "", false, "SystemWorkspace metering is not Ready yet", nil
	}
	return "metering-token", true, "", nil
}

func (f *fakeWorkspaces) DeleteWorkspace(context.Context, []byte, string, string) (bool, string, error) {
	return false, "", errors.New("metering never deletes its workspace")
}

func newPlatform() *operatorv1alpha1.Platform {
	ref := &operatorv1alpha1.SecretKeyReference{Name: "railgrid-kcp-admin-kubeconfig", Key: resources.KubeconfigKey}
	return &operatorv1alpha1.Platform{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: "platform-uid", Generation: 2},
		Spec: operatorv1alpha1.PlatformSpec{
			Version:     "v2.0.0",
			ExternalURL: "https://console.example.com",
			APIURL:      "https://api.example.com",
			Metering:    &operatorv1alpha1.PlatformMetering{Image: image, DefaultPlan: "free"},
		},
		Status: operatorv1alpha1.PlatformStatus{
			KCP: &operatorv1alpha1.PlatformKCPStatus{
				InternalURL:              "https://railgrid-kcp-front-proxy.railgrid-system.svc:6443",
				ExternalURL:              "https://api.example.com",
				AdminKubeconfigSecretRef: ref,
			},
			Database: &operatorv1alpha1.PlatformDatabaseStatus{AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "railgrid-postgres-admin", Key: resources.DatabaseURLKey}},
		},
	}
}

func adminKubeconfig(t *testing.T) *corev1.Secret {
	t.Helper()
	config := clientcmdapi.NewConfig()
	config.Clusters["root"] = &clientcmdapi.Cluster{Server: "https://railgrid-kcp-front-proxy.railgrid-system.svc:6443/clusters/root", CertificateAuthorityData: []byte("ca")}
	config.AuthInfos["admin"] = &clientcmdapi.AuthInfo{Token: "admin-token"}
	config.Contexts["root"] = &clientcmdapi.Context{Cluster: "root", AuthInfo: "admin"}
	config.CurrentContext = "root"
	data, err := clientcmd.Write(*config)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-kcp-admin-kubeconfig"},
		Data:       map[string][]byte{resources.KubeconfigKey: data},
	}
}

func postgresAdmin() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-postgres-admin"},
		Data:       map[string][]byte{resources.DatabaseURLKey: []byte("postgres://postgres:secret@railgrid-postgres.railgrid-system.svc:5432/postgres?sslmode=disable")},
	}
}

type harness struct {
	t      *testing.T
	client client.Client
	kcp    *fakeWorkspaces
	sub    *reconciler
}

func newHarness(t *testing.T, objs ...client.Object) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, batchv1.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
		WithStatusSubresource(&appsv1.Deployment{}, &batchv1.Job{}).Build()
	kcp := &fakeWorkspaces{ready: true}
	sub := New(platform.Dependencies{Client: c, APIReader: c, Scheme: scheme}).(*reconciler)
	sub.kcp = kcp
	return &harness{t: t, client: c, kcp: kcp, sub: sub}
}

func (h *harness) reconcile(p *operatorv1alpha1.Platform) platform.Result {
	h.t.Helper()
	result, err := h.sub.Reconcile(context.Background(), p)
	if err != nil {
		h.t.Fatalf("Reconcile: %v", err)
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

// finishDatabase completes the provisioning Job, as the Job controller
// would once psql succeeded.
func (h *harness) finishDatabase() {
	h.t.Helper()
	var jobs batchv1.JobList
	if err := h.client.List(context.Background(), &jobs, client.InNamespace(namespace)); err != nil {
		h.t.Fatal(err)
	}
	if len(jobs.Items) != 1 {
		h.t.Fatalf("%d database Jobs, want 1", len(jobs.Items))
	}
	job := &jobs.Items[0]
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Now()}}
	if err := h.client.Status().Update(context.Background(), job); err != nil {
		h.t.Fatal(err)
	}
}

// available reports every Deployment rolled out, as the Deployment
// controller would.
func (h *harness) available() {
	h.t.Helper()
	var deployments appsv1.DeploymentList
	if err := h.client.List(context.Background(), &deployments, client.InNamespace(namespace)); err != nil {
		h.t.Fatal(err)
	}
	for i := range deployments.Items {
		d := &deployments.Items[i]
		n := *d.Spec.Replicas
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: n, UpdatedReplicas: n, AvailableReplicas: n, ReadyReplicas: n}
		if err := h.client.Status().Update(context.Background(), d); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *harness) deployment(objName string) *appsv1.Deployment {
	h.t.Helper()
	d := &appsv1.Deployment{}
	h.get(objName, d)
	return d
}

func envOf(c corev1.Container) map[string]corev1.EnvVar {
	env := map[string]corev1.EnvVar{}
	for _, e := range c.Env {
		env[e.Name] = e
	}
	return env
}

func wantArgs(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s args:\n got  %q\n want %q", what, got, want)
	}
}

func wantSecretRef(t *testing.T, what string, env corev1.EnvVar, secret, key string) {
	t.Helper()
	if env.ValueFrom == nil || env.ValueFrom.SecretKeyRef == nil || env.ValueFrom.SecretKeyRef.Name != secret || env.ValueFrom.SecretKeyRef.Key != key {
		t.Errorf("%s: %+v, want Secret %s key %s", what, env, secret, key)
	}
}

// TestInstall walks a Platform with spec.metering from nothing to Ready: the
// workspace, its kubeconfig, the admin token, the database, and the three
// workloads with their Services.
func TestInstall(t *testing.T) {
	h := newHarness(t, adminKubeconfig(t), postgresAdmin())
	p := newPlatform()

	h.kcp.ready = false
	result := h.reconcile(p)
	if result.Ready || result.Reason != ReasonWorkspaceNotReady || result.RequeueAfter != workspacePoll {
		t.Fatalf("before the hub provisioned the workspace: %+v", result)
	}
	if p.Status.Metering != nil || h.exists("railgrid-metering", &appsv1.Deployment{}) {
		t.Fatal("metering was installed before its workspace was there")
	}
	if len(h.kcp.asked) != 1 || h.kcp.asked[0] != "metering|Metering|Platform railgrid-system/railgrid" {
		t.Fatalf("the hub was asked for %q", h.kcp.asked)
	}

	// The workspace is there: the database is next.
	h.kcp.ready = true
	result = h.reconcile(p)
	if result.Ready || result.Reason != "DatabaseProvisioning" {
		t.Fatalf("while the database is provisioned: %+v", result)
	}
	kubeconfig := &corev1.Secret{}
	h.get("railgrid-metering-kubeconfig", kubeconfig)
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig.Data[resources.KubeconfigKey])
	if err != nil {
		t.Fatal(err)
	}
	// What an administrator applies with it must land in metering's
	// workspace, not in the one kcp's admin kubeconfig names.
	if config.Host != "https://railgrid-kcp-front-proxy.railgrid-system.svc:6443/clusters/"+workspace || config.BearerToken != "metering-token" {
		t.Fatalf("metering's kubeconfig is for %s with token %q", config.Host, config.BearerToken)
	}
	if p.Status.Metering == nil || p.Status.Metering.WorkspacePath != workspace ||
		*p.Status.Metering.KubeconfigSecretRef != (operatorv1alpha1.SecretKeyReference{Name: "railgrid-metering-kubeconfig", Key: resources.KubeconfigKey}) {
		t.Fatalf("status.metering = %+v", p.Status.Metering)
	}
	token := &corev1.Secret{}
	h.get("railgrid-metering-admin", token)
	if !regexp.MustCompile(`^[0-9a-f]{48}$`).Match(token.Data[resources.MeteringAdminTokenKey]) {
		t.Fatalf("admin token %q", token.Data[resources.MeteringAdminTokenKey])
	}
	database := &corev1.Secret{}
	h.get("railgrid-metering-db", database)
	if url := string(database.Data[resources.DatabaseURLKey]); !strings.HasPrefix(url, "postgres://railgrid__metering:") || !strings.Contains(url, "/railgrid__metering?") {
		t.Fatalf("metering's database URL is %q", url)
	}

	h.finishDatabase()
	result = h.reconcile(p)
	if result.Ready || result.Reason != ReasonMeteringNotAvailable {
		t.Fatalf("while the workloads roll out: %+v", result)
	}
	cert := &corev1.Secret{}
	h.get("railgrid-metering-webhook-tls", cert)
	if len(cert.Data[resources.TLSCertKey]) == 0 || !metav1.IsControlledBy(cert, p) {
		t.Fatal("the webhook has no certificate of the Platform's")
	}
	for objName, port := range map[string]int32{"railgrid-metering": 8094, "railgrid-metering-webhook": 9443, "railgrid-metering-audit": 9444} {
		svc := &corev1.Service{}
		h.get(objName, svc)
		if svc.Spec.Type != corev1.ServiceTypeClusterIP || len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != port {
			t.Errorf("Service %s: %+v", objName, svc.Spec)
		}
		d := h.deployment(objName)
		if !metav1.IsControlledBy(d, p) || !metav1.IsControlledBy(svc, p) {
			t.Errorf("%s is not the Platform's", objName)
		}
		if got := d.Spec.Template.Spec.Containers[0].Ports[0]; got.ContainerPort != port || svc.Spec.Ports[0].TargetPort.StrVal != got.Name {
			t.Errorf("%s's Service does not send to its container port: %+v", objName, got)
		}
		for k, v := range svc.Spec.Selector {
			if d.Spec.Template.Labels[k] != v {
				t.Errorf("Service %s does not select its pods", objName)
			}
		}
		pod := d.Spec.Template.Spec
		if pod.SecurityContext == nil || !*pod.SecurityContext.RunAsNonRoot || *pod.AutomountServiceAccountToken {
			t.Errorf("%s does not run as non-root without a token", objName)
		}
		if d.Spec.Template.Annotations["prometheus.io/scrape"] != "true" || d.Spec.Template.Annotations["prometheus.io/path"] != "/metrics" {
			t.Errorf("%s has no scrape annotations: %v", objName, d.Spec.Template.Annotations)
		}
	}

	controller := h.deployment("railgrid-metering")
	if controller.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || *controller.Spec.Replicas != 1 {
		t.Errorf("the controller is not one replica replaced by Recreate: %+v", controller.Spec.Strategy)
	}
	if controller.Spec.Template.Annotations["prometheus.io/port"] != "8094" {
		t.Errorf("the controller's /metrics is on its own port: %v", controller.Spec.Template.Annotations)
	}
	pod := controller.Spec.Template.Spec
	initC := pod.InitContainers[0]
	wantArgs(t, "init", initC.Args, []string{
		"init",
		"--workspace-path=" + workspace,
		"--portal-url=http://railgrid-metering.railgrid-system.svc:8094",
		"--webhook-url=https://railgrid-metering-webhook.railgrid-system.svc:9443/validate",
		"--audit-url=http://railgrid-metering-audit.railgrid-system.svc:9444/audit",
		"--version=v0.0.14",
		"--timeout=2m",
	})
	wantSecretRef(t, "init's admin token", envOf(initC)["METERING_ADMIN_TOKEN"], "railgrid-metering-admin", "token")
	if envOf(initC)["KUBECONFIG"].Value != "/var/run/metering/kubeconfig" {
		t.Errorf("init's KUBECONFIG = %+v", envOf(initC)["KUBECONFIG"])
	}
	main := pod.Containers[0]
	wantArgs(t, "controller", main.Args, []string{
		"controller", "--listen=:8094", "--boundary-workspacetype-path=" + workspace, "--default-plan=free",
		"--db-dsn=$(DB_DSN)", "--backend=noop", "--billing=off",
	})
	env := envOf(main)
	wantSecretRef(t, "the controller's DSN", env["DB_DSN"], "railgrid-metering-db", resources.DatabaseURLKey)
	wantSecretRef(t, "the controller's admin token", env["METERING_ADMIN_TOKEN"], "railgrid-metering-admin", "token")
	if _, ok := env["STRIPE_API_KEY"]; ok {
		t.Error("the controller has Stripe credentials without billing")
	}
	if main.ReadinessProbe.HTTPGet.Path != "/readyz" || main.LivenessProbe.HTTPGet.Path != "/healthz" {
		t.Errorf("the controller's probes: %+v %+v", main.ReadinessProbe, main.LivenessProbe)
	}
	if pod.Volumes[0].Secret.SecretName != "railgrid-metering-kubeconfig" || initC.VolumeMounts[0].MountPath != "/var/run/metering" || main.VolumeMounts[0].MountPath != "/var/run/metering" {
		t.Errorf("the kubeconfig is not mounted: %+v", pod.Volumes)
	}

	webhook := h.deployment("railgrid-metering-webhook")
	if *webhook.Spec.Replicas != 2 || webhook.Spec.Template.Annotations["prometheus.io/port"] != "9090" {
		t.Errorf("webhook: %d replicas, annotations %v", *webhook.Spec.Replicas, webhook.Spec.Template.Annotations)
	}
	wc := webhook.Spec.Template.Spec.Containers[0]
	wantArgs(t, "webhook", wc.Args, []string{
		"webhook", "--listen=:9443", "--tls-cert-file=/tls/tls.crt", "--tls-private-key-file=/tls/tls.key",
		"--workspace-path=" + workspace, "--fail-open=true", "--metrics-listen=:9090",
	})
	if wc.ReadinessProbe.HTTPGet.Scheme != corev1.URISchemeHTTPS {
		t.Error("the webhook is probed over plain HTTP")
	}
	if v := webhook.Spec.Template.Spec.Volumes[1]; v.Secret == nil || v.Secret.SecretName != "railgrid-metering-webhook-tls" {
		t.Errorf("the webhook's certificate is not mounted: %+v", webhook.Spec.Template.Spec.Volumes)
	}

	audit := h.deployment("railgrid-metering-audit")
	ac := audit.Spec.Template.Spec.Containers[0]
	wantArgs(t, "audit", ac.Args, []string{
		"audit", "--listen=:9444", "--tls-cert-file=", "--usage-workspace=" + workspace, "--membership-path=" + workspace,
		"--reporter-id=$(POD_NAME)", "--metrics-listen=:9090",
	})
	if f := envOf(ac)["POD_NAME"].ValueFrom; f == nil || f.FieldRef == nil || f.FieldRef.FieldPath != "metadata.name" {
		t.Error("the audit sink has no POD_NAME to report under")
	}

	h.available()
	result = h.reconcile(p)
	if !result.Ready || result.RequeueAfter != workspaceRecheck {
		t.Fatalf("with every workload available: %+v", result)
	}

	// A pass after that keeps the token and the pods.
	hash := controller.Spec.Template.Annotations[inputsHashAnnotation]
	h.reconcile(p)
	again := &corev1.Secret{}
	h.get("railgrid-metering-admin", again)
	if string(again.Data[resources.MeteringAdminTokenKey]) != string(token.Data[resources.MeteringAdminTokenKey]) {
		t.Fatal("the admin token was rotated")
	}
	if h.deployment("railgrid-metering").Spec.Template.Annotations[inputsHashAnnotation] != hash {
		t.Fatal("an unchanged pass replaced the controller's pods")
	}

	// kcp not answering keeps a running metering as it is.
	h.kcp.err = errors.New("connection refused")
	if result := h.reconcile(p); !result.Ready || p.Status.Metering == nil {
		t.Fatalf("kcp not answering took metering down: %+v", result)
	}
}

// TestBillingAndExternalDatabase checks the controller with Stripe billing
// and a database URL of the administrator's: no Job, the Stripe credentials
// from the billing Secret.
func TestBillingAndExternalDatabase(t *testing.T) {
	billing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "stripe"},
		Data:       map[string][]byte{"apiKey": []byte("rk_test_x")},
	}
	ledger := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "ledger"},
		Data:       map[string][]byte{"dsn": []byte("postgres://metering:pw@db.example.com/metering")},
	}
	h := newHarness(t, adminKubeconfig(t), billing, ledger)
	p := newPlatform()
	p.Spec.Metering.DefaultPlan = "starter"
	p.Spec.Metering.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "ledger", Key: "dsn"}
	p.Spec.Metering.Billing = &operatorv1alpha1.MeteringBilling{
		SecretRef:      operatorv1alpha1.LocalObjectReference{Name: "stripe"},
		ResyncInterval: &metav1.Duration{Duration: 30 * time.Minute},
	}
	p.Spec.Metering.ExtraArgs = []string{"--sample-interval=30s"}

	if result := h.reconcile(p); result.Ready || result.Reason != ReasonBillingSecretNotReady || !strings.Contains(result.Message, "webhookSecret") {
		t.Fatalf("without the webhook secret: %+v", result)
	}
	billing.Data["webhookSecret"] = []byte("whsec_x")
	if err := h.client.Update(context.Background(), billing); err != nil {
		t.Fatal(err)
	}
	h.reconcile(p)

	var jobs batchv1.JobList
	if err := h.client.List(context.Background(), &jobs); err != nil || len(jobs.Items) != 0 {
		t.Fatalf("a database was provisioned next to the administrator's: %d Jobs, %v", len(jobs.Items), err)
	}
	main := h.deployment("railgrid-metering").Spec.Template.Spec.Containers[0]
	wantArgs(t, "controller", main.Args, []string{
		"controller", "--listen=:8094", "--boundary-workspacetype-path=" + workspace, "--default-plan=starter",
		"--db-dsn=$(DB_DSN)", "--backend=stripe", "--billing=stripe",
		"--billing-return-url=https://console.example.com", "--billing-resync-interval=30m0s",
		"--sample-interval=30s",
	})
	env := envOf(main)
	wantSecretRef(t, "the DSN", env["DB_DSN"], "ledger", "dsn")
	wantSecretRef(t, "the Stripe key", env["STRIPE_API_KEY"], "stripe", "apiKey")
	wantSecretRef(t, "the Stripe webhook secret", env["STRIPE_WEBHOOK_SECRET"], "stripe", "webhookSecret")
}

// TestWithoutMetering checks that a Platform without spec.metering reports
// MeteringReady True and loses what an earlier spec ran, and keeps the
// workspace's kubeconfig and the admin token.
func TestWithoutMetering(t *testing.T) {
	shard := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-metering-shard"}}
	h := newHarness(t, adminKubeconfig(t), postgresAdmin(), shard)
	p := newPlatform()
	h.reconcile(p)
	h.finishDatabase()
	h.reconcile(p)
	if !h.exists("railgrid-metering-audit", &appsv1.Deployment{}) {
		t.Fatal("metering was not installed")
	}

	p.Spec.Metering = nil
	result := h.reconcile(p)
	if !result.Ready || result.Reason != ReasonNotConfigured || p.Status.Metering != nil {
		t.Fatalf("without spec.metering: %+v, status %+v", result, p.Status.Metering)
	}
	for _, objName := range []string{"railgrid-metering", "railgrid-metering-webhook", "railgrid-metering-audit"} {
		if h.exists(objName, &appsv1.Deployment{}) || h.exists(objName, &corev1.Service{}) {
			t.Errorf("%s outlived spec.metering", objName)
		}
	}
	for _, objName := range []string{"railgrid-metering-webhook-tls", "railgrid-metering-db"} {
		if h.exists(objName, &corev1.Secret{}) {
			t.Errorf("Secret %s outlived spec.metering", objName)
		}
	}
	var jobs batchv1.JobList
	if err := h.client.List(context.Background(), &jobs); err != nil || len(jobs.Items) != 0 {
		t.Errorf("%d database Jobs outlived spec.metering (%v)", len(jobs.Items), err)
	}
	for _, objName := range []string{"railgrid-metering-kubeconfig", "railgrid-metering-admin"} {
		if !h.exists(objName, &corev1.Secret{}) {
			t.Errorf("Secret %s went with spec.metering", objName)
		}
	}
	if !h.exists("railgrid-metering-shard", &corev1.ConfigMap{}) {
		t.Error("the kcp sub-reconciler's shard configuration was deleted")
	}

	// A Platform that never had metering is not asked about.
	fresh := newHarness(t)
	if result := fresh.reconcile(&operatorv1alpha1.Platform{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}); !result.Ready || len(fresh.kcp.asked) != 0 {
		t.Fatalf("without metering: %+v, hub asked %v", result, fresh.kcp.asked)
	}
}

func TestImageVersion(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/railgrid/contrib-metering:v0.0.14":            "v0.0.14",
		"ghcr.io/railgrid/contrib-metering:v0.0.14@sha256:abc": "v0.0.14",
		"ghcr.io/railgrid/contrib-metering@sha256:abc":         "unknown",
		"registry.local:5000/contrib-metering":                 "unknown",
		"registry.local:5000/contrib-metering:0.0.0-main":      "0.0.0-main",
		"contrib-metering": "unknown",
	} {
		if got := imageVersion(image); got != want {
			t.Errorf("imageVersion(%q) = %q, want %q", image, got, want)
		}
	}
}

// TestKCPNotAnsweringRollsNothing checks that a pass in which kcp does not
// answer keeps the pods' inputs hash: the kept kubeconfig hashes as the
// written one does.
func TestKCPNotAnsweringRollsNothing(t *testing.T) {
	ledger := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "ledger"},
		Data:       map[string][]byte{"dsn": []byte("postgres://metering:pw@db.example.com/metering")},
	}
	h := newHarness(t, adminKubeconfig(t), ledger)
	p := newPlatform()
	p.Spec.Metering.DatabaseSecretRef = &operatorv1alpha1.SecretKeyReference{Name: "ledger", Key: "dsn"}
	h.reconcile(p)

	hashes := func() map[string]string {
		out := map[string]string{}
		for _, n := range []string{"railgrid-metering", "railgrid-metering-webhook", "railgrid-metering-audit"} {
			out[n] = h.deployment(n).Spec.Template.Annotations[inputsHashAnnotation]
		}
		return out
	}
	before := hashes()

	h.kcp.err = errors.New("connection refused")
	h.reconcile(p)
	if after := hashes(); !maps.Equal(before, after) {
		t.Fatalf("kcp not answering changed the inputs hashes:\n before %v\n after  %v", before, after)
	}
}
