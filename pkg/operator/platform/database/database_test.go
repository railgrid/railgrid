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

package database

import (
	"context"
	"net/url"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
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

	stsName    = "railgrid-postgres"
	secretName = "railgrid-postgres-admin"
	claimName  = "data-railgrid-postgres-0"
)

func newPlatform(database operatorv1alpha1.PlatformDatabase) *operatorv1alpha1.Platform {
	return &operatorv1alpha1.Platform{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: "platform-uid", Generation: 2},
		Spec: operatorv1alpha1.PlatformSpec{
			Version:     "v2.0.0",
			ExternalURL: "https://console.example.com",
			Database:    database,
		},
		// What the sub-reconcilers before this one wrote, and a part of a
		// later one: none of it is this one's to touch.
		Status: operatorv1alpha1.PlatformStatus{
			ObservedGeneration: 1,
			Conditions:         []metav1.Condition{{Type: operatorv1alpha1.PlatformConditionIdentityReady, Status: metav1.ConditionTrue, Reason: "Ready"}},
			Identity:           &operatorv1alpha1.PlatformIdentityStatus{IssuerURL: "https://issuer.example.com", ClientID: "railgrid"},
			KCP:                &operatorv1alpha1.PlatformKCPStatus{InternalURL: "https://kcp:6443", ExternalURL: "https://console.example.com"},
			Services:           &operatorv1alpha1.PlatformServicesStatus{Hub: &operatorv1alpha1.ServiceReference{Name: "railgrid-hub", Port: 9443}},
		},
	}
}

func managed() operatorv1alpha1.PlatformDatabase {
	return operatorv1alpha1.PlatformDatabase{Managed: &operatorv1alpha1.ManagedDatabase{}}
}

func external() operatorv1alpha1.PlatformDatabase {
	return operatorv1alpha1.PlatformDatabase{External: &operatorv1alpha1.ExternalDatabase{
		AdminSecretRef: operatorv1alpha1.SecretKeyReference{Name: "my-postgres", Key: "admin-url"},
	}}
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
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithStatusSubresource(&appsv1.StatefulSet{}).Build()
	return &harness{t: t, client: c, sub: New(platform.Dependencies{Client: c, APIReader: c, Scheme: scheme})}
}

// reconcile runs one pass and fails the test when the sub-reconciler changed
// anything of the Platform but status.database.
func (h *harness) reconcile(p *operatorv1alpha1.Platform) platform.Result {
	h.t.Helper()
	before := p.DeepCopy()
	result, err := h.sub.Reconcile(context.Background(), p)
	if err != nil {
		h.t.Fatalf("Reconcile: %v", err)
	}
	after := p.DeepCopy()
	before.Status.Database, after.Status.Database = nil, nil
	if !equality.Semantic.DeepEqual(before, after) {
		h.t.Fatalf("the sub-reconciler changed more than status.database:\nbefore: %+v\nafter:  %+v", before, after)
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

// markReady reports the StatefulSet's one replica ready, as its controller
// would.
func (h *harness) markReady() {
	h.t.Helper()
	var sts appsv1.StatefulSet
	h.get(stsName, &sts)
	sts.Status.ObservedGeneration = sts.Generation
	sts.Status.Replicas, sts.Status.ReadyReplicas = 1, 1
	if err := h.client.Status().Update(context.Background(), &sts); err != nil {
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

func assertNotReady(t *testing.T, result platform.Result, reason string, inMessage ...string) {
	t.Helper()
	if result.Ready || result.Reason != reason {
		t.Fatalf("got Ready=%v reason %q, want not ready with reason %q (message %q)", result.Ready, result.Reason, reason, result.Message)
	}
	for _, want := range inMessage {
		if !strings.Contains(result.Message, want) {
			t.Errorf("message %q does not mention %q", result.Message, want)
		}
	}
}

func assertAdminRef(t *testing.T, p *operatorv1alpha1.Platform, secret, key string) {
	t.Helper()
	want := &operatorv1alpha1.PlatformDatabaseStatus{AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: secret, Key: key}}
	if !equality.Semantic.DeepEqual(p.Status.Database, want) {
		t.Fatalf("status.database = %+v, want %+v", p.Status.Database, want)
	}
}

func TestManagedCreatesPostgres(t *testing.T) {
	h := newHarness(t)
	p := newPlatform(managed())

	result := h.reconcile(p)
	assertNotReady(t, result, ReasonPostgresNotReady, "railgrid-system/railgrid-postgres")
	// The Secret is there to be read as soon as it is written; only the
	// server is not up.
	assertAdminRef(t, p, secretName, resources.DatabaseURLKey)

	var secret corev1.Secret
	h.get(secretName, &secret)
	assertOwned(t, &secret)
	password := string(secret.Data[resources.PostgresPasswordKey])
	if len(password) != 2*passwordBytes {
		t.Fatalf("password has %d characters, want %d", len(password), 2*passwordBytes)
	}
	wantURL := "postgres://postgres:" + password + "@railgrid-postgres.railgrid-system.svc:5432/postgres?sslmode=disable"
	if got := string(secret.Data[resources.DatabaseURLKey]); got != wantURL {
		t.Errorf("admin URL = %q, want %q", got, wantURL)
	}
	if problem := validateAdminURL(wantURL); problem != "" {
		t.Errorf("the managed admin URL would not pass as an external one: %s", problem)
	}

	var service corev1.Service
	h.get("railgrid-postgres", &service)
	assertOwned(t, &service)
	if len(service.Spec.Ports) != 1 || service.Spec.Ports[0].Port != 5432 {
		t.Errorf("Service ports = %+v", service.Spec.Ports)
	}

	var sts appsv1.StatefulSet
	h.get(stsName, &sts)
	assertOwned(t, &sts)
	if got := ptr.Deref(sts.Spec.Replicas, 0); got != 1 {
		t.Errorf("replicas = %d, want 1", got)
	}
	if sts.Spec.ServiceName != service.Name {
		t.Errorf("serviceName = %q, want %q", sts.Spec.ServiceName, service.Name)
	}
	if !equality.Semantic.DeepEqual(sts.Spec.Selector.MatchLabels, service.Spec.Selector) {
		t.Errorf("the Service selects %v and the StatefulSet %v", service.Spec.Selector, sts.Spec.Selector.MatchLabels)
	}
	for k, v := range service.Spec.Selector {
		if sts.Spec.Template.Labels[k] != v {
			t.Errorf("pod label %s = %q, want %q", k, sts.Spec.Template.Labels[k], v)
		}
	}

	if len(sts.Spec.VolumeClaimTemplates) != 1 {
		t.Fatalf("volume claim templates = %+v", sts.Spec.VolumeClaimTemplates)
	}
	claim := sts.Spec.VolumeClaimTemplates[0]
	if storage := claim.Spec.Resources.Requests[corev1.ResourceStorage]; storage.String() != "20Gi" || claim.Spec.StorageClassName != nil {
		t.Errorf("volume claim = %s, class %v; want the defaults", storage.String(), claim.Spec.StorageClassName)
	}
	if claim.Name+"-"+sts.Name+"-0" != claimName || volumeClaimName(p) != claimName {
		t.Errorf("volume claim name = %q, want %q", volumeClaimName(p), claimName)
	}
	if policy := sts.Spec.PersistentVolumeClaimRetentionPolicy; policy == nil || policy.WhenDeleted != appsv1.RetainPersistentVolumeClaimRetentionPolicyType {
		t.Errorf("the volume claim is not retained: %+v", policy)
	}

	pod := sts.Spec.Template.Spec
	if sc := pod.SecurityContext; sc == nil || !ptr.Deref(sc.RunAsNonRoot, false) || ptr.Deref(sc.RunAsUser, 0) == 0 || sc.FSGroup == nil {
		t.Errorf("pod security context = %+v, want non-root with an fsGroup", pod.SecurityContext)
	}
	container := pod.Containers[0]
	if container.Image != "postgres:17" {
		t.Errorf("image = %q, want the default", container.Image)
	}
	if container.Resources.Requests.Cpu().IsZero() || container.Resources.Requests.Memory().IsZero() {
		t.Errorf("no resource requests: %+v", container.Resources)
	}
	env := map[string]corev1.EnvVar{}
	for _, e := range container.Env {
		env[e.Name] = e
	}
	if ref := env["POSTGRES_PASSWORD"].ValueFrom; ref == nil || ref.SecretKeyRef == nil ||
		ref.SecretKeyRef.Name != secretName || ref.SecretKeyRef.Key != resources.PostgresPasswordKey {
		t.Errorf("POSTGRES_PASSWORD = %+v, want it from the admin Secret", env["POSTGRES_PASSWORD"])
	}
	// With OrderedReady a pod that never becomes Ready is never replaced.
	if sts.Spec.PodManagementPolicy != appsv1.ParallelPodManagement {
		t.Errorf("podManagementPolicy = %q, want Parallel", sts.Spec.PodManagementPolicy)
	}
	mount := container.VolumeMounts[0]
	if pgdata := env["PGDATA"].Value; mount.Name != claim.Name || !strings.HasPrefix(pgdata, mount.MountPath+"/") {
		t.Errorf("PGDATA %q is not a subdirectory of the %q mount at %q", pgdata, mount.Name, mount.MountPath)
	}
	for which, probe := range map[string]*corev1.Probe{"startup": container.StartupProbe, "readiness": container.ReadinessProbe, "liveness": container.LivenessProbe} {
		if probe == nil || probe.Exec == nil {
			t.Fatalf("no %s exec probe", which)
		}
		command := strings.Join(probe.Exec.Command, " ")
		if !strings.HasPrefix(command, "pg_isready -h 127.0.0.1 ") {
			t.Errorf("%s probe %q does not run pg_isready over TCP", which, command)
		}
	}
}

func TestManagedDefaultsWithoutSpec(t *testing.T) {
	// A Platform that did not pass through the API server has neither mode
	// set; managed is the default.
	h := newHarness(t)
	p := newPlatform(operatorv1alpha1.PlatformDatabase{})
	assertNotReady(t, h.reconcile(p), ReasonPostgresNotReady)
	assertAdminRef(t, p, secretName, resources.DatabaseURLKey)
}

func TestManagedSpecIsApplied(t *testing.T) {
	h := newHarness(t)
	p := newPlatform(operatorv1alpha1.PlatformDatabase{Managed: &operatorv1alpha1.ManagedDatabase{
		Storage: resource.MustParse("5Gi"), StorageClassName: ptr.To("fast"), Image: "postgres:16",
	}})
	h.reconcile(p)

	var sts appsv1.StatefulSet
	h.get(stsName, &sts)
	claim := sts.Spec.VolumeClaimTemplates[0].Spec
	if storage := claim.Resources.Requests[corev1.ResourceStorage]; storage.String() != "5Gi" || ptr.Deref(claim.StorageClassName, "") != "fast" {
		t.Errorf("volume claim = %s, class %v", storage.String(), claim.StorageClassName)
	}
	if image := sts.Spec.Template.Spec.Containers[0].Image; image != "postgres:16" {
		t.Errorf("image = %q", image)
	}

	// The image follows the spec; the volume claim cannot, and says so.
	p.Spec.Database.Managed.Image = "postgres:17"
	p.Spec.Database.Managed.Storage = resource.MustParse("50Gi")
	h.markReady()
	result := h.reconcile(p)
	if !result.Ready || !strings.Contains(result.Message, "50Gi") || !strings.Contains(result.Message, "5Gi") || !strings.Contains(result.Message, claimName) {
		t.Errorf("got Ready=%v message %q, want Ready naming the storage that was not applied", result.Ready, result.Message)
	}
	h.get(stsName, &sts)
	if image := sts.Spec.Template.Spec.Containers[0].Image; image != "postgres:17" {
		t.Errorf("image = %q after the change", image)
	}
	if storage := sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]; storage.String() != "5Gi" {
		t.Errorf("the volume claim was changed to %s", storage.String())
	}
}

func TestManagedReadyAndStable(t *testing.T) {
	h := newHarness(t)
	p := newPlatform(managed())

	assertNotReady(t, h.reconcile(p), ReasonPostgresNotReady)
	var first corev1.Secret
	h.get(secretName, &first)
	var firstSts appsv1.StatefulSet
	h.get(stsName, &firstSts)

	// A second pass without a ready replica is still not ready and writes
	// nothing.
	assertNotReady(t, h.reconcile(p), ReasonPostgresNotReady)
	var sts appsv1.StatefulSet
	h.get(stsName, &sts)
	if sts.ResourceVersion != firstSts.ResourceVersion {
		t.Errorf("an unchanged StatefulSet was updated: resourceVersion %s -> %s", firstSts.ResourceVersion, sts.ResourceVersion)
	}

	h.markReady()
	result := h.reconcile(p)
	if !result.Ready || result.Message != "" {
		t.Fatalf("got Ready=%v reason %q message %q, want Ready", result.Ready, result.Reason, result.Message)
	}
	assertAdminRef(t, p, secretName, resources.DatabaseURLKey)

	var secret corev1.Secret
	h.get(secretName, &secret)
	if !equality.Semantic.DeepEqual(secret.Data, first.Data) || secret.ResourceVersion != first.ResourceVersion {
		t.Errorf("the admin Secret changed across reconciles")
	}
}

func TestManagedAdoptsAndRepairsSecret(t *testing.T) {
	// A Secret with a password and nothing else: the administrator's own, or
	// one whose URL was edited.
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: secretName},
		Data:       map[string][]byte{resources.PostgresPasswordKey: []byte("chosen"), resources.DatabaseURLKey: []byte("postgres://wrong")},
	}
	h := newHarness(t, secret)
	p := newPlatform(managed())
	h.reconcile(p)

	var got corev1.Secret
	h.get(secretName, &got)
	assertOwned(t, &got)
	if string(got.Data[resources.PostgresPasswordKey]) != "chosen" {
		t.Errorf("the password was replaced")
	}
	if want := "postgres://postgres:chosen@railgrid-postgres.railgrid-system.svc:5432/postgres?sslmode=disable"; string(got.Data[resources.DatabaseURLKey]) != want {
		t.Errorf("admin URL = %q, want %q", got.Data[resources.DatabaseURLKey], want)
	}
}

func TestManagedSecretWithoutPassword(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: secretName},
		Data:       map[string][]byte{resources.DatabaseURLKey: []byte("postgres://postgres:x@h/postgres")},
	}
	h := newHarness(t, secret)
	p := newPlatform(managed())
	p.Status.Database = &operatorv1alpha1.PlatformDatabaseStatus{AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "stale", Key: "stale"}}

	assertNotReady(t, h.reconcile(p), ReasonAdminSecretKeyMissing, secretName, resources.PostgresPasswordKey)
	if p.Status.Database != nil {
		t.Errorf("status.database = %+v, want it cleared", p.Status.Database)
	}
	if h.exists(stsName, &appsv1.StatefulSet{}) {
		t.Errorf("a StatefulSet was created without a password to start it with")
	}
}

func TestManagedDoesNotRegenerateALostPassword(t *testing.T) {
	// The volume of an earlier Postgres is there and its Secret is not: a
	// Platform created again, or a deleted Secret.
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: claimName}}
	h := newHarness(t, claim)
	p := newPlatform(managed())

	assertNotReady(t, h.reconcile(p), ReasonAdminSecretLost, secretName, claimName)
	if p.Status.Database != nil {
		t.Errorf("status.database = %+v, want it unset", p.Status.Database)
	}
	if h.exists(secretName, &corev1.Secret{}) {
		t.Errorf("a new password was generated for a volume that has one")
	}
	if h.exists(stsName, &appsv1.StatefulSet{}) {
		t.Errorf("a StatefulSet was created")
	}
}

func TestExternal(t *testing.T) {
	const good = "postgres://admin:s3cret@db.example.com:5432/postgres?sslmode=require"
	secretWith := func(data map[string][]byte) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "my-postgres"}, Data: data}
	}

	for _, tc := range []struct {
		name      string
		secret    *corev1.Secret
		reason    string // empty: Ready
		inMessage []string
	}{
		{name: "valid", secret: secretWith(map[string][]byte{"admin-url": []byte(good)})},
		{name: "postgresql scheme", secret: secretWith(map[string][]byte{"admin-url": []byte("postgresql://admin@db.example.com/postgres")})},
		{name: "no Secret", reason: ReasonAdminSecretNotFound, inMessage: []string{"railgrid-system/my-postgres"}},
		{name: "no key", secret: secretWith(map[string][]byte{"url": []byte(good)}), reason: ReasonAdminSecretKeyMissing, inMessage: []string{"my-postgres", `"admin-url"`}},
		{name: "empty value", secret: secretWith(map[string][]byte{"admin-url": {}}), reason: ReasonAdminSecretKeyMissing},
		{name: "trailing newline", secret: secretWith(map[string][]byte{"admin-url": []byte(good + "\n")}), reason: ReasonAdminURLInvalid, inMessage: []string{"whitespace"}},
		{name: "not a URL", secret: secretWith(map[string][]byte{"admin-url": []byte("postgres://admin:s3cret@db.example.com:port/x")}), reason: ReasonAdminURLInvalid, inMessage: []string{"does not parse"}},
		{name: "other scheme", secret: secretWith(map[string][]byte{"admin-url": []byte("mysql://admin:s3cret@db.example.com/x")}), reason: ReasonAdminURLInvalid, inMessage: []string{"scheme"}},
		{name: "key=value form", secret: secretWith(map[string][]byte{"admin-url": []byte("host=db.example.com user=admin password=s3cret")}), reason: ReasonAdminURLInvalid},
		{name: "no host", secret: secretWith(map[string][]byte{"admin-url": []byte("postgres://admin:s3cret@/postgres")}), reason: ReasonAdminURLInvalid, inMessage: []string{"host"}},
		{name: "no user", secret: secretWith(map[string][]byte{"admin-url": []byte("postgres://db.example.com/postgres")}), reason: ReasonAdminURLInvalid, inMessage: []string{"user"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var objs []client.Object
			if tc.secret != nil {
				objs = append(objs, tc.secret)
			}
			h := newHarness(t, objs...)
			p := newPlatform(external())
			p.Status.Database = &operatorv1alpha1.PlatformDatabaseStatus{AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "stale", Key: "stale"}}

			result := h.reconcile(p)
			if strings.Contains(result.Message, "s3cret") {
				t.Errorf("the message leaks the password: %q", result.Message)
			}
			if tc.reason == "" {
				if !result.Ready || result.Message != "" {
					t.Fatalf("got Ready=%v reason %q message %q, want Ready", result.Ready, result.Reason, result.Message)
				}
				assertAdminRef(t, p, "my-postgres", "admin-url")
			} else {
				assertNotReady(t, result, tc.reason, tc.inMessage...)
				if p.Status.Database != nil {
					t.Errorf("status.database = %+v, want it unset", p.Status.Database)
				}
			}

			// Nothing is created for an external database.
			var list appsv1.StatefulSetList
			if err := h.client.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
				t.Errorf("StatefulSets = %v, %v", list.Items, err)
			}
			if h.exists(secretName, &corev1.Secret{}) {
				t.Errorf("an admin Secret was created")
			}
		})
	}
}

func TestSwitchingFromManagedToExternalAndBack(t *testing.T) {
	h := newHarness(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "my-postgres"},
		Data:       map[string][]byte{"admin-url": []byte("postgres://admin:s3cret@db.example.com:5432/postgres")},
	})
	p := newPlatform(managed())
	h.reconcile(p)
	h.markReady()
	if result := h.reconcile(p); !result.Ready {
		t.Fatalf("managed is not ready: %+v", result)
	}
	var stsBefore appsv1.StatefulSet
	h.get(stsName, &stsBefore)
	var secretBefore corev1.Secret
	h.get(secretName, &secretBefore)

	p.Spec.Database = external()
	result := h.reconcile(p)
	if !result.Ready {
		t.Fatalf("external is not ready: %+v", result)
	}
	assertAdminRef(t, p, "my-postgres", "admin-url")
	for _, want := range []string{"StatefulSet " + stsName, "Service railgrid-postgres", "Secret " + secretName, "PersistentVolumeClaim " + claimName, namespace} {
		if !strings.Contains(result.Message, want) {
			t.Errorf("message %q does not name %q", result.Message, want)
		}
	}

	// The managed Postgres is exactly as it was.
	var sts appsv1.StatefulSet
	h.get(stsName, &sts)
	if !equality.Semantic.DeepEqual(sts, stsBefore) {
		t.Errorf("the managed StatefulSet was changed by the switch")
	}
	var secret corev1.Secret
	h.get(secretName, &secret)
	if !equality.Semantic.DeepEqual(secret, secretBefore) {
		t.Errorf("the managed admin Secret was changed by the switch")
	}
	if !h.exists("railgrid-postgres", &corev1.Service{}) {
		t.Errorf("the managed Service was deleted")
	}

	// And going back finds it, password included.
	p.Spec.Database = managed()
	if result := h.reconcile(p); !result.Ready {
		t.Fatalf("managed is not ready after switching back: %+v", result)
	}
	assertAdminRef(t, p, secretName, resources.DatabaseURLKey)
	h.get(secretName, &secret)
	if !equality.Semantic.DeepEqual(secret.Data, secretBefore.Data) {
		t.Errorf("the password changed on the way back")
	}
}

func TestAdminURLParses(t *testing.T) {
	p := newPlatform(managed())
	u, err := url.Parse(adminURL(p, "abc123"))
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	if u.Scheme != "postgres" || u.User.Username() != "postgres" || password != "abc123" ||
		u.Host != "railgrid-postgres.railgrid-system.svc:5432" || u.Path != "/postgres" || u.Query().Get("sslmode") != "disable" {
		t.Errorf("admin URL = %s", u.Redacted())
	}
}

// TestManagedResourcesAndImageOverride checks spec.database.managed.resources
// and that spec.images["postgres"] is the server's image, as it is the image
// of the client the add-ons' databases are created with.
func TestManagedResourcesAndImageOverride(t *testing.T) {
	h := newHarness(t)
	want := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("1Gi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
	}
	p := newPlatform(operatorv1alpha1.PlatformDatabase{Managed: &operatorv1alpha1.ManagedDatabase{Image: "postgres:16", Resources: want}})
	p.Spec.Images = map[string]string{resources.ComponentPostgres: "mirror.example.com/postgres:16"}
	h.reconcile(p)

	var sts appsv1.StatefulSet
	h.get(stsName, &sts)
	container := sts.Spec.Template.Spec.Containers[0]
	if !equality.Semantic.DeepEqual(container.Resources, want) {
		t.Errorf("resources = %+v, want the spec's", container.Resources)
	}
	if container.Image != "mirror.example.com/postgres:16" || container.Image != resources.PostgresImage(p) {
		t.Errorf("image = %q, want spec.images[postgres]", container.Image)
	}

	// Back to none: the defaults, not an empty block.
	p.Spec.Database.Managed.Resources = corev1.ResourceRequirements{}
	h.reconcile(p)
	h.get(stsName, &sts)
	if requests := sts.Spec.Template.Spec.Containers[0].Resources.Requests; requests.Cpu().String() != "100m" || requests.Memory().String() != "256Mi" {
		t.Errorf("default requests = %v", requests)
	}
}
