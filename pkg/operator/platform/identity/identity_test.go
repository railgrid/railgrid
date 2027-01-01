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

package identity

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	namespace = "railgrid-system"
	name      = "railgrid"

	dexName          = "railgrid-dex"
	configSecretName = "railgrid-dex-config"
	clientSecretName = "railgrid-dex-client"
	staticSecretName = "railgrid-dex-admin"

	issuer = "https://console.example.com/dex"
)

func newPlatform(identity operatorv1alpha1.PlatformIdentity) *operatorv1alpha1.Platform {
	return &operatorv1alpha1.Platform{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: "platform-uid", Generation: 2},
		Spec: operatorv1alpha1.PlatformSpec{
			Version:     "v2.0.0",
			ExternalURL: "https://console.example.com",
			APIURL:      "https://api.example.com",
			Gateway: operatorv1alpha1.PlatformGateway{
				ParentRef: &operatorv1alpha1.GatewayParentReference{Name: "public", Namespace: "gateways"},
			},
			Identity: identity,
		},
		// Parts of status that belong to the controller and to the other
		// sub-reconcilers: none of it is this one's to touch.
		Status: operatorv1alpha1.PlatformStatus{
			ObservedGeneration: 1,
			Version:            "v1.9.0",
			Conditions:         []metav1.Condition{{Type: operatorv1alpha1.PlatformConditionHubReady, Status: metav1.ConditionTrue, Reason: "Ready"}},
			KCP:                &operatorv1alpha1.PlatformKCPStatus{InternalURL: "https://kcp:6443", ExternalURL: "https://console.example.com"},
			Database:           &operatorv1alpha1.PlatformDatabaseStatus{AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "pg", Key: "url"}},
			Services: &operatorv1alpha1.PlatformServicesStatus{
				Hub:        &operatorv1alpha1.ServiceReference{Name: "railgrid-hub", Port: 9443},
				FrontProxy: &operatorv1alpha1.ServiceReference{Name: "railgrid-hub", Port: 6443},
			},
		},
	}
}

func managed() operatorv1alpha1.PlatformIdentity {
	return operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{}}
}

func connector(raw string) operatorv1alpha1.DexConnector {
	return operatorv1alpha1.DexConnector{RawExtension: runtime.RawExtension{Raw: []byte(raw)}}
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := operatorv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

// cluster says which optional kinds the fake cluster serves.
type cluster struct {
	noGateway    bool
	noDexStorage bool
}

// newReconciler returns the sub-reconciler over a fake cluster holding objs.
func newReconciler(t *testing.T, kinds cluster, objs ...client.Object) (*reconciler, client.Client) {
	t.Helper()
	scheme := testScheme(t)
	mapper := meta.NewDefaultRESTMapper(nil)
	if !kinds.noGateway {
		mapper.Add(resources.HTTPRouteGVK, meta.RESTScopeNamespace)
	}
	if !kinds.noDexStorage {
		mapper.AddSpecific(dexStorageKind,
			schema.GroupVersionResource{Group: DexStorageGroup, Version: "v1", Resource: "signingkeies"},
			schema.GroupVersionResource{Group: DexStorageGroup, Version: "v1", Resource: "signingkey"},
			meta.RESTScopeNamespace)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(objs...).Build()
	sub := New(platform.Dependencies{Client: c, APIReader: c, Scheme: scheme})
	return sub.(*reconciler), c
}

func reconcile(t *testing.T, r *reconciler, p *operatorv1alpha1.Platform) platform.Result {
	t.Helper()
	result, err := r.Reconcile(context.Background(), p)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return result
}

func get[T client.Object](t *testing.T, c client.Client, obj T, objName string) T {
	t.Helper()
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: objName}, obj); err != nil {
		t.Fatalf("getting %T %s: %v", obj, objName, err)
	}
	return obj
}

func exists(t *testing.T, c client.Client, obj client.Object, objName string) bool {
	t.Helper()
	err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: objName}, obj)
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("getting %T %s: %v", obj, objName, err)
	}
	return err == nil
}

func route() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(resources.HTTPRouteGVK)
	return obj
}

// makeAvailable gives the Dex Deployment the status of one that rolled out.
func makeAvailable(t *testing.T, c client.Client) {
	t.Helper()
	deployment := get(t, c, &appsv1.Deployment{}, dexName)
	deployment.Status.ObservedGeneration = deployment.Generation
	deployment.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue}}
	if err := c.Status().Update(context.Background(), deployment); err != nil {
		t.Fatal(err)
	}
}

// config returns the rendered Dex configuration.
func config(t *testing.T, c client.Client) map[string]any {
	t.Helper()
	secret := get(t, c, &corev1.Secret{}, configSecretName)
	var parsed map[string]any
	if err := yaml.Unmarshal(secret.Data[resources.DexConfigKey], &parsed); err != nil {
		t.Fatalf("the rendered configuration is not YAML: %v", err)
	}
	return parsed
}

func podHash(t *testing.T, c client.Client) string {
	t.Helper()
	hash := get(t, c, &appsv1.Deployment{}, dexName).Spec.Template.Annotations[ConfigHashAnnotation]
	if hash == "" {
		t.Fatal("the pod template has no configuration hash")
	}
	return hash
}

func assertOwned(t *testing.T, obj client.Object, p *operatorv1alpha1.Platform) {
	t.Helper()
	if !metav1.IsControlledBy(obj, p) {
		t.Errorf("%T %s is not controlled by the Platform", obj, obj.GetName())
	}
}

func TestDefaultInstall(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{}, p)

	result := reconcile(t, r, p)
	if result.Ready || result.Reason != ReasonDexNotAvailable {
		t.Fatalf("a Deployment that has not rolled out: got %+v, want %s", result, ReasonDexNotAvailable)
	}
	// The issuer is handed on before Dex answers, as the database's
	// Secret is.
	if p.Status.Identity == nil || p.Status.Identity.IssuerURL != issuer || p.Status.Identity.ClientID != DefaultClientID {
		t.Fatalf("status.identity = %+v", p.Status.Identity)
	}

	for _, obj := range []client.Object{
		get(t, c, &appsv1.Deployment{}, dexName),
		get(t, c, &corev1.Service{}, dexName),
		get(t, c, &corev1.ServiceAccount{}, dexName),
		get(t, c, &rbacv1.Role{}, dexName),
		get(t, c, &rbacv1.RoleBinding{}, dexName),
		get(t, c, &corev1.Secret{}, configSecretName),
		get(t, c, &corev1.Secret{}, clientSecretName),
		get(t, c, &corev1.Secret{}, staticSecretName),
		get(t, c, route(), dexName),
	} {
		assertOwned(t, obj, p)
	}

	role := get(t, c, &rbacv1.Role{}, dexName)
	wantRules := []rbacv1.PolicyRule{{
		APIGroups: []string{"dex.coreos.com"}, Resources: []string{"*"},
		Verbs: []string{"get", "list", "create", "update", "delete"},
	}}
	if !reflect.DeepEqual(role.Rules, wantRules) {
		t.Errorf("Role rules = %+v", role.Rules)
	}
	binding := get(t, c, &rbacv1.RoleBinding{}, dexName)
	if binding.RoleRef.Kind != "Role" || binding.RoleRef.Name != dexName ||
		len(binding.Subjects) != 1 || binding.Subjects[0].Name != dexName || binding.Subjects[0].Namespace != namespace {
		t.Errorf("RoleBinding = %+v %+v", binding.RoleRef, binding.Subjects)
	}

	deployment := get(t, c, &appsv1.Deployment{}, dexName)
	pod := deployment.Spec.Template.Spec
	container := pod.Containers[0]
	if container.Image != "ghcr.io/railgrid/railgrid-dex:v2.0.0" {
		t.Errorf("image = %s", container.Image)
	}
	if want := []string{"/usr/local/bin/dex", "serve", "/etc/dex/config.yaml"}; !reflect.DeepEqual(container.Command, want) {
		t.Errorf("command = %v", container.Command)
	}
	if pod.ServiceAccountName != dexName || pod.Volumes[0].Secret.SecretName != configSecretName {
		t.Errorf("pod uses ServiceAccount %q and Secret %q", pod.ServiceAccountName, pod.Volumes[0].Secret.SecretName)
	}
	if container.ReadinessProbe.HTTPGet.Path != "/dex/healthz" {
		t.Errorf("readiness probe path = %s", container.ReadinessProbe.HTTPGet.Path)
	}

	service := get(t, c, &corev1.Service{}, dexName)
	if service.Spec.Ports[0].Port != 5556 || !reflect.DeepEqual(service.Spec.Selector, deployment.Spec.Selector.MatchLabels) {
		t.Errorf("Service = %+v", service.Spec)
	}
	if got := p.Status.Services.Dex; got == nil || got.Name != dexName || got.Port != 5556 {
		t.Errorf("status.services.dex = %+v", got)
	}

	cfg := config(t, c)
	if cfg["issuer"] != issuer {
		t.Errorf("issuer = %v", cfg["issuer"])
	}
	if !reflect.DeepEqual(cfg["storage"], map[string]any{"type": "kubernetes", "config": map[string]any{"inCluster": true}}) {
		t.Errorf("storage = %v", cfg["storage"])
	}
	wantWeb := map[string]any{
		"http":           "0.0.0.0:5556",
		"allowedOrigins": []any{"https://console.example.com"},
	}
	if !reflect.DeepEqual(cfg["web"], wantWeb) {
		t.Errorf("web = %v, want %v", cfg["web"], wantWeb)
	}
	wantExpiry := map[string]any{
		"refreshTokens": map[string]any{
			"reuseInterval": "30s",
		},
	}
	if !reflect.DeepEqual(cfg["expiry"], wantExpiry) {
		t.Errorf("expiry = %v, want %v", cfg["expiry"], wantExpiry)
	}
	wantClient := map[string]any{
		"id": "railgrid", "name": "Railgrid", "public": true,
		"redirectURIs": []any{
			"https://api.example.com/services/authentication/oidc/callback",
			"http://localhost:8000", "http://localhost:18000",
		},
	}
	if clients := cfg["staticClients"].([]any); len(clients) != 1 || !reflect.DeepEqual(clients[0], wantClient) {
		t.Errorf("staticClients = %v", clients)
	}

	// The local user: its password is in the Secret and its hash in the
	// configuration.
	static := get(t, c, &corev1.Secret{}, staticSecretName)
	password := static.Data[StaticUserPasswordKey]
	if len(password) < 32 || string(static.Data[StaticUserEmailKey]) != StaticUserEmail {
		t.Fatalf("local user Secret = %v", static.Data)
	}
	if cfg["enablePasswordDB"] != true {
		t.Errorf("enablePasswordDB = %v", cfg["enablePasswordDB"])
	}
	user := cfg["staticPasswords"].([]any)[0].(map[string]any)
	if user["email"] != StaticUserEmail || user["userID"] != string(static.Data[StaticUserIDKey]) || user["userID"] == "" {
		t.Errorf("staticPasswords = %v", user)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user["hash"].(string)), password); err != nil {
		t.Errorf("the configured hash is not the Secret's password's: %v", err)
	}
	if strings.Contains(string(get(t, c, &corev1.Secret{}, configSecretName).Data[resources.DexConfigKey]), string(password)) {
		t.Error("the rendered configuration holds the password itself")
	}

	// The client Secret names the client and holds no secret: the client
	// is public.
	clientSecret := get(t, c, &corev1.Secret{}, clientSecretName)
	if string(clientSecret.Data[resources.DexClientIDKey]) != "railgrid" || len(clientSecret.Data) != 1 {
		t.Errorf("client Secret = %v", clientSecret.Data)
	}

	httpRoute := get(t, c, route(), dexName)
	hostnames, _, _ := unstructured.NestedStringSlice(httpRoute.Object, "spec", "hostnames")
	rules, _, _ := unstructured.NestedSlice(httpRoute.Object, "spec", "rules")
	if !reflect.DeepEqual(hostnames, []string{"console.example.com"}) || len(rules) != 1 {
		t.Fatalf("route hostnames = %v, rules = %v", hostnames, rules)
	}
	match := rules[0].(map[string]any)["matches"].([]any)[0].(map[string]any)["path"].(map[string]any)["value"]
	backend := rules[0].(map[string]any)["backendRefs"].([]any)[0].(map[string]any)
	if match != "/dex" || backend["name"] != dexName || backend["port"] != int64(5556) {
		t.Errorf("route sends %v to %v", match, backend)
	}
}

func TestGeneratedSecretsAreStable(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{}, p)

	reconcile(t, r, p)
	static := get(t, c, &corev1.Secret{}, staticSecretName).DeepCopy()
	clientSecret := get(t, c, &corev1.Secret{}, clientSecretName).DeepCopy()
	rendered := get(t, c, &corev1.Secret{}, configSecretName).DeepCopy()
	deployment := get(t, c, &appsv1.Deployment{}, dexName).DeepCopy()

	for range 3 {
		reconcile(t, r, p)
	}
	if got := get(t, c, &corev1.Secret{}, staticSecretName); !equality.Semantic.DeepEqual(static, got) {
		t.Errorf("the local user's Secret changed between passes")
	}
	if got := get(t, c, &corev1.Secret{}, clientSecretName); !equality.Semantic.DeepEqual(clientSecret, got) {
		t.Errorf("the client Secret changed between passes")
	}
	if got := get(t, c, &corev1.Secret{}, configSecretName); !equality.Semantic.DeepEqual(rendered, got) {
		t.Errorf("the rendered configuration changed between passes")
	}
	// Nothing was written at all: the resourceVersion is the same.
	if got := get(t, c, &appsv1.Deployment{}, dexName); !equality.Semantic.DeepEqual(deployment, got) {
		t.Errorf("the Deployment changed between passes")
	}
}

func TestStaticUserPasswordChange(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{}, p)
	reconcile(t, r, p)
	before := podHash(t, c)
	userID := string(get(t, c, &corev1.Secret{}, staticSecretName).Data[StaticUserIDKey])

	// An administrator sets a password of their own.
	static := get(t, c, &corev1.Secret{}, staticSecretName)
	static.Data[StaticUserPasswordKey] = []byte("correct horse battery staple")
	if err := c.Update(context.Background(), static); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, p)

	static = get(t, c, &corev1.Secret{}, staticSecretName)
	if err := bcrypt.CompareHashAndPassword(static.Data[StaticUserHashKey], []byte("correct horse battery staple")); err != nil {
		t.Errorf("the hash does not follow the password: %v", err)
	}
	if string(static.Data[StaticUserIDKey]) != userID {
		t.Error("the user ID changed with the password")
	}
	if podHash(t, c) == before {
		t.Error("a new password did not roll the pods")
	}

	// A Secret without a password is reported, not filled.
	static.Data[StaticUserPasswordKey] = nil
	if err := c.Update(context.Background(), static); err != nil {
		t.Fatal(err)
	}
	if result := reconcile(t, r, p); result.Ready || result.Reason != ReasonStaticUserSecretInvalid {
		t.Errorf("got %+v, want %s", result, ReasonStaticUserSecretInvalid)
	}
	if p.Status.Identity != nil {
		t.Errorf("status.identity = %+v, want none", p.Status.Identity)
	}
}

func TestConnectors(t *testing.T) {
	identity := operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{
		Connectors: []operatorv1alpha1.DexConnector{
			connector(`{"type":"github","id":"github","name":"GitHub","config":{"orgs":[{"name":"railgrid"}]}}`),
		},
		ConfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "dex-connectors", Key: "connectors.yaml"},
	}}
	p := newPlatform(identity)
	connectors := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "dex-connectors"},
		Data: map[string][]byte{"connectors.yaml": []byte(`
- type: oidc
  id: google
  name: Google
  config:
    clientID: abc
    clientSecret: s3cret
`)},
	}
	r, c := newReconciler(t, cluster{}, p, connectors)

	result := reconcile(t, r, p)
	if result.Reason != ReasonDexNotAvailable {
		t.Fatalf("got %+v", result)
	}
	cfg := config(t, c)
	got := cfg["connectors"].([]any)
	if len(got) != 2 {
		t.Fatalf("connectors = %v", got)
	}
	// The spec's first, then the Secret's, each as written.
	first, second := got[0].(map[string]any), got[1].(map[string]any)
	if first["id"] != "github" || !reflect.DeepEqual(first["config"], map[string]any{"orgs": []any{map[string]any{"name": "railgrid"}}}) {
		t.Errorf("first connector = %v", first)
	}
	if second["id"] != "google" || second["config"].(map[string]any)["clientSecret"] != "s3cret" {
		t.Errorf("second connector = %v", second)
	}

	// With a connector there is no local user.
	if cfg["enablePasswordDB"] != false || cfg["staticPasswords"] != nil {
		t.Errorf("enablePasswordDB = %v, staticPasswords = %v", cfg["enablePasswordDB"], cfg["staticPasswords"])
	}
	if exists(t, c, &corev1.Secret{}, staticSecretName) {
		t.Error("a local user's Secret was created although a connector is configured")
	}
	makeAvailable(t, c)
	if result := reconcile(t, r, p); !result.Ready || result.Message != "" {
		t.Errorf("got %+v, want Ready without a word about a local user", result)
	}

	// A change to the Secret's connectors rolls the pods.
	before := podHash(t, c)
	connectors = get(t, c, &corev1.Secret{}, "dex-connectors")
	connectors.Data["connectors.yaml"] = []byte("- {type: oidc, id: google, name: Google, config: {clientID: other}}\n")
	if err := c.Update(context.Background(), connectors); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, p)
	if podHash(t, c) == before {
		t.Error("changed connectors did not change the pod template's hash")
	}
}

func TestConnectorProblems(t *testing.T) {
	secret := func(value string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "dex-connectors"},
			Data:       map[string][]byte{"connectors.yaml": []byte(value)},
		}
	}
	ref := &operatorv1alpha1.SecretKeyReference{Name: "dex-connectors", Key: "connectors.yaml"}
	github := connector(`{"type":"github","id":"github","name":"GitHub"}`)

	for name, tc := range map[string]struct {
		dex    operatorv1alpha1.DexIdentity
		objs   []client.Object
		reason string
	}{
		"no Secret":        {operatorv1alpha1.DexIdentity{ConfigSecretRef: ref}, nil, ReasonConfigSecretNotFound},
		"no key":           {operatorv1alpha1.DexIdentity{ConfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "dex-connectors", Key: "other"}}, []client.Object{secret("[]")}, ReasonConfigSecretKeyMissing},
		"not a list":       {operatorv1alpha1.DexIdentity{ConfigSecretRef: ref}, []client.Object{secret("connectors: {clientSecret: s3cret}")}, ReasonConnectorInvalid},
		"no id":            {operatorv1alpha1.DexIdentity{ConfigSecretRef: ref}, []client.Object{secret("- {type: oidc, name: Google, config: {clientSecret: s3cret}}")}, ReasonConnectorInvalid},
		"same id twice":    {operatorv1alpha1.DexIdentity{Connectors: []operatorv1alpha1.DexConnector{github}, ConfigSecretRef: ref}, []client.Object{secret("- {type: oidc, id: github, name: Other}")}, ReasonConnectorInvalid},
		"spec not object":  {operatorv1alpha1.DexIdentity{Connectors: []operatorv1alpha1.DexConnector{connector(`null`)}}, nil, ReasonConnectorInvalid},
		"spec has no type": {operatorv1alpha1.DexIdentity{Connectors: []operatorv1alpha1.DexConnector{connector(`{"id":"x","name":"X"}`)}}, nil, ReasonConnectorInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(operatorv1alpha1.PlatformIdentity{Dex: &tc.dex})
			r, c := newReconciler(t, cluster{}, append(tc.objs, p)...)
			result := reconcile(t, r, p)
			if result.Ready || result.Reason != tc.reason {
				t.Fatalf("got %+v, want %s", result, tc.reason)
			}
			if strings.Contains(result.Message, "s3cret") {
				t.Errorf("the message repeats the Secret's content: %s", result.Message)
			}
			if p.Status.Identity != nil {
				t.Errorf("status.identity = %+v, want none", p.Status.Identity)
			}
			if exists(t, c, &appsv1.Deployment{}, dexName) {
				t.Error("Dex was deployed with connectors that cannot be used")
			}
		})
	}
}

func TestEmptyConnectorListKeepsTheLocalUser(t *testing.T) {
	p := newPlatform(operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{
		ConfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "dex-connectors", Key: "connectors.yaml"},
	}})
	r, c := newReconciler(t, cluster{}, p, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "dex-connectors"},
		Data:       map[string][]byte{"connectors.yaml": []byte("[]\n")},
	})
	reconcile(t, r, p)
	if config(t, c)["enablePasswordDB"] != true {
		t.Error("no connector and no local user: nobody could sign in")
	}
}

func TestHostname(t *testing.T) {
	p := newPlatform(operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{Hostname: "login.example.com:8443"}})
	r, c := newReconciler(t, cluster{}, p)
	reconcile(t, r, p)

	if p.Status.Identity.IssuerURL != "https://login.example.com:8443/dex" {
		t.Errorf("issuer = %s", p.Status.Identity.IssuerURL)
	}
	if config(t, c)["issuer"] != "https://login.example.com:8443/dex" {
		t.Errorf("configured issuer = %v", config(t, c)["issuer"])
	}
	wantWeb := map[string]any{
		"http":           "0.0.0.0:5556",
		"allowedOrigins": []any{"https://console.example.com"},
	}
	if !reflect.DeepEqual(config(t, c)["web"], wantWeb) {
		t.Errorf("web = %v, want %v", config(t, c)["web"], wantWeb)
	}
	// A route matches a host, never a port.
	hostnames, _, _ := unstructured.NestedStringSlice(get(t, c, route(), dexName).Object, "spec", "hostnames")
	if !reflect.DeepEqual(hostnames, []string{"login.example.com"}) {
		t.Errorf("route hostnames = %v", hostnames)
	}
}

func TestRouteOnlyWhenManaged(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{}, p)
	reconcile(t, r, p)
	if !exists(t, c, route(), dexName) {
		t.Fatal("no route although the operator manages routes")
	}

	// Turned off, the route goes and the Service is still published.
	p.Spec.Gateway.ManageRoutes = ptr.To(false)
	p.Spec.Gateway.ParentRef = nil
	reconcile(t, r, p)
	if exists(t, c, route(), dexName) {
		t.Error("the route is still there with manageRoutes false")
	}
	if got := p.Status.Services.Dex; got == nil || got.Name != dexName {
		t.Errorf("status.services.dex = %+v", got)
	}

	// A route of the same name the administrator made is not the
	// operator's to delete.
	own := route()
	own.SetNamespace(namespace)
	own.SetName(dexName)
	if err := c.Create(context.Background(), own); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, p)
	if !exists(t, c, route(), dexName) {
		t.Error("an administrator's route was deleted")
	}
}

func TestUnmanagedRoutesNeedNoGatewayAPI(t *testing.T) {
	p := newPlatform(managed())
	p.Spec.Gateway = operatorv1alpha1.PlatformGateway{ManageRoutes: ptr.To(false)}
	r, c := newReconciler(t, cluster{noGateway: true}, p)
	reconcile(t, r, p)
	makeAvailable(t, c)
	if result := reconcile(t, r, p); !result.Ready {
		t.Errorf("got %+v, want Ready", result)
	}
}

func TestManagedRoutesWithoutGatewayAPI(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{noGateway: true}, p)
	reconcile(t, r, p)
	makeAvailable(t, c)
	if result := reconcile(t, r, p); result.Ready || result.Reason != ReasonGatewayAPINotInstalled {
		t.Errorf("got %+v, want %s", result, ReasonGatewayAPINotInstalled)
	}
}

func TestReadyFollowsTheDeployment(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{}, p)

	if result := reconcile(t, r, p); result.Ready || result.Reason != ReasonDexNotAvailable {
		t.Fatalf("got %+v, want %s", result, ReasonDexNotAvailable)
	}

	makeAvailable(t, c)
	result := reconcile(t, r, p)
	if !result.Ready {
		t.Fatalf("got %+v, want Ready", result)
	}
	// The message says where the local user's password is.
	for _, want := range []string{StaticUserEmail, namespace + "/" + staticSecretName, StaticUserPasswordKey} {
		if !strings.Contains(result.Message, want) {
			t.Errorf("message %q does not mention %q", result.Message, want)
		}
	}

	// A Deployment whose new generation has not been observed is not the
	// one its status describes.
	deployment := get(t, c, &appsv1.Deployment{}, dexName)
	deployment.Status.ObservedGeneration = deployment.Generation - 1
	if err := c.Status().Update(context.Background(), deployment); err != nil {
		t.Fatal(err)
	}
	if result := reconcile(t, r, p); result.Ready || result.Reason != ReasonDexNotAvailable {
		t.Errorf("an unobserved generation: got %+v, want %s", result, ReasonDexNotAvailable)
	}

	deployment = get(t, c, &appsv1.Deployment{}, dexName)
	deployment.Status.ObservedGeneration = deployment.Generation
	deployment.Status.Conditions[0].Status = corev1.ConditionFalse
	if err := c.Status().Update(context.Background(), deployment); err != nil {
		t.Fatal(err)
	}
	if result := reconcile(t, r, p); result.Ready || result.Reason != ReasonDexNotAvailable {
		t.Errorf("an unavailable Deployment: got %+v, want %s", result, ReasonDexNotAvailable)
	}
}

func TestStorageKindsMissing(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{noDexStorage: true}, p)

	result := reconcile(t, r, p)
	if result.Ready || result.Reason != ReasonDexStorageNotInstalled || result.RequeueAfter != 0 {
		t.Fatalf("got %+v, want %s and no requeue", result, ReasonDexStorageNotInstalled)
	}
	// Dex is deployed all the same: it finds the kinds when they appear,
	// and its Deployment becoming available reconciles the Platform.
	if !exists(t, c, &appsv1.Deployment{}, dexName) {
		t.Error("Dex was not deployed")
	}
	makeAvailable(t, c)
	if result := reconcile(t, r, p); !result.Ready {
		t.Errorf("an available Deployment: got %+v, want Ready", result)
	}
}

func TestOnlyOwnStatusIsMutated(t *testing.T) {
	for name, identity := range map[string]operatorv1alpha1.PlatformIdentity{
		"dex":  managed(),
		"oidc": {OIDC: &operatorv1alpha1.OIDCIdentity{IssuerURL: "https://accounts.example.com", ClientID: "railgrid"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(identity)
			r, c := newReconciler(t, cluster{}, p)
			original := p.DeepCopy()

			reconcile(t, r, p)
			if identity.Dex != nil {
				makeAvailable(t, c)
			}
			if result := reconcile(t, r, p); !result.Ready {
				t.Fatalf("got %+v, want Ready", result)
			}
			if p.Status.Identity == nil {
				t.Fatal("status.identity is not set")
			}

			// Put back the two parts this sub-reconciler owns: what
			// remains must be what was there.
			got := p.DeepCopy()
			got.Status.Identity = original.Status.Identity
			got.Status.Services.Dex = original.Status.Services.Dex
			if !equality.Semantic.DeepEqual(original, got) {
				t.Errorf("the Platform changed outside status.identity and status.services.dex:\n%+v\n%+v", original, got)
			}

			// And it never wrote the Platform itself.
			stored := get(t, c, &operatorv1alpha1.Platform{}, p.Name)
			if stored.Status.Identity != nil || !equality.Semantic.DeepEqual(stored.Spec, original.Spec) {
				t.Errorf("the sub-reconciler wrote the Platform: %+v", stored.Status)
			}
		})
	}
}

func TestOIDC(t *testing.T) {
	ca := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "idp-ca"},
		Data:       map[string][]byte{"ca.crt": testCertificate(t), "junk": []byte("not a certificate")},
	}
	oidc := func(mutate func(*operatorv1alpha1.OIDCIdentity)) operatorv1alpha1.PlatformIdentity {
		identity := &operatorv1alpha1.OIDCIdentity{
			IssuerURL:      "https://accounts.example.com/realms/railgrid",
			ClientID:       "platform",
			CASecretRef:    &operatorv1alpha1.SecretKeyReference{Name: "idp-ca", Key: "ca.crt"},
			BrowserAuthURL: "https://login.example.com/auth",
		}
		if mutate != nil {
			mutate(identity)
		}
		return operatorv1alpha1.PlatformIdentity{OIDC: identity}
	}

	t.Run("copied to status", func(t *testing.T) {
		p := newPlatform(oidc(nil))
		r, c := newReconciler(t, cluster{}, p, ca)
		result := reconcile(t, r, p)
		if !result.Ready || result.RequeueAfter != 0 {
			t.Fatalf("got %+v, want Ready and no requeue", result)
		}
		want := &operatorv1alpha1.PlatformIdentityStatus{
			IssuerURL:      "https://accounts.example.com/realms/railgrid",
			ClientID:       "platform",
			CASecretRef:    &operatorv1alpha1.SecretKeyReference{Name: "idp-ca", Key: "ca.crt"},
			BrowserAuthURL: "https://login.example.com/auth",
		}
		if !reflect.DeepEqual(p.Status.Identity, want) {
			t.Errorf("status.identity = %+v", p.Status.Identity)
		}
		if p.Status.Services.Dex != nil {
			t.Errorf("status.services.dex = %+v, want none", p.Status.Services.Dex)
		}
		if !strings.Contains(result.Message, "https://api.example.com/services/authentication/oidc/callback") {
			t.Errorf("message %q does not name the redirect URI to register", result.Message)
		}
		// Nothing of Dex is created.
		for _, obj := range []client.Object{&appsv1.Deployment{}, &corev1.Service{}, &corev1.ServiceAccount{}} {
			if exists(t, c, obj, dexName) {
				t.Errorf("%T %s was created for an external issuer", obj, dexName)
			}
		}
		for _, secret := range []string{configSecretName, clientSecretName, staticSecretName} {
			if exists(t, c, &corev1.Secret{}, secret) {
				t.Errorf("Secret %s was created for an external issuer", secret)
			}
		}
	})

	t.Run("system roots without a CA", func(t *testing.T) {
		p := newPlatform(oidc(func(o *operatorv1alpha1.OIDCIdentity) { o.CASecretRef = nil; o.BrowserAuthURL = "" }))
		r, _ := newReconciler(t, cluster{}, p)
		if result := reconcile(t, r, p); !result.Ready {
			t.Fatalf("got %+v, want Ready", result)
		}
		if p.Status.Identity.CASecretRef != nil || p.Status.Identity.BrowserAuthURL != "" {
			t.Errorf("status.identity = %+v", p.Status.Identity)
		}
	})

	for name, tc := range map[string]struct {
		mutate func(*operatorv1alpha1.OIDCIdentity)
		reason string
	}{
		"issuer over http":    {func(o *operatorv1alpha1.OIDCIdentity) { o.IssuerURL = "http://accounts.example.com" }, ReasonIssuerInvalid},
		"issuer without host": {func(o *operatorv1alpha1.OIDCIdentity) { o.IssuerURL = "https:///realms" }, ReasonIssuerInvalid},
		"issuer with query":   {func(o *operatorv1alpha1.OIDCIdentity) { o.IssuerURL = "https://accounts.example.com?x=1" }, ReasonIssuerInvalid},
		"issuer with user":    {func(o *operatorv1alpha1.OIDCIdentity) { o.IssuerURL = "https://u:p@accounts.example.com" }, ReasonIssuerInvalid},
		// The API admits http here and the hub does not.
		"browser URL over http": {func(o *operatorv1alpha1.OIDCIdentity) { o.BrowserAuthURL = "http://login.example.com/auth" }, ReasonIssuerInvalid},
		"no CA Secret":          {func(o *operatorv1alpha1.OIDCIdentity) { o.CASecretRef.Name = "missing" }, ReasonCASecretNotFound},
		"no CA key":             {func(o *operatorv1alpha1.OIDCIdentity) { o.CASecretRef.Key = "missing" }, ReasonCASecretInvalid},
		"CA not a certificate":  {func(o *operatorv1alpha1.OIDCIdentity) { o.CASecretRef.Key = "junk" }, ReasonCASecretInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(oidc(tc.mutate))
			r, _ := newReconciler(t, cluster{}, p, ca)
			result := reconcile(t, r, p)
			if result.Ready || result.Reason != tc.reason {
				t.Fatalf("got %+v, want %s", result, tc.reason)
			}
			if p.Status.Identity != nil {
				t.Errorf("status.identity = %+v, want none", p.Status.Identity)
			}
		})
	}
}

func TestSwitchToOIDCRemovesTheDexWorkload(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{}, p)
	reconcile(t, r, p)
	makeAvailable(t, c)
	reconcile(t, r, p)

	// A Service of the same name that is not the Platform's stays.
	service := get(t, c, &corev1.Service{}, dexName)
	service.OwnerReferences = nil
	if err := c.Update(context.Background(), service); err != nil {
		t.Fatal(err)
	}

	p.Spec.Identity = operatorv1alpha1.PlatformIdentity{OIDC: &operatorv1alpha1.OIDCIdentity{
		IssuerURL: "https://accounts.example.com", ClientID: "platform",
	}}
	result := reconcile(t, r, p)
	if !result.Ready {
		t.Fatalf("got %+v, want Ready", result)
	}
	if p.Status.Identity.IssuerURL != "https://accounts.example.com" || p.Status.Services.Dex != nil {
		t.Errorf("status = %+v, services.dex = %+v", p.Status.Identity, p.Status.Services.Dex)
	}

	for _, obj := range []client.Object{&appsv1.Deployment{}, &corev1.ServiceAccount{}, &rbacv1.Role{}, &rbacv1.RoleBinding{}, route()} {
		if exists(t, c, obj, dexName) {
			t.Errorf("%T %s is still there", obj, dexName)
		}
	}
	if exists(t, c, &corev1.Secret{}, configSecretName) {
		t.Error("the rendered configuration is still there")
	}
	if !exists(t, c, &corev1.Service{}, dexName) {
		t.Error("a Service the Platform does not control was deleted")
	}

	// What is left is said.
	for _, secret := range []string{clientSecretName, staticSecretName} {
		if !exists(t, c, &corev1.Secret{}, secret) {
			t.Errorf("Secret %s was deleted", secret)
		}
		if !strings.Contains(result.Message, secret) {
			t.Errorf("message %q does not name Secret %s", result.Message, secret)
		}
	}
	if !strings.Contains(result.Message, DexStorageGroup) {
		t.Errorf("message %q does not mention Dex's own objects", result.Message)
	}

	// Back to managed: the same local user, with the same password.
	static := get(t, c, &corev1.Secret{}, staticSecretName).DeepCopy()
	p.Spec.Identity = managed()
	reconcile(t, r, p)
	if got := get(t, c, &corev1.Secret{}, staticSecretName); !reflect.DeepEqual(static.Data, got.Data) {
		t.Error("the local user changed across the switch")
	}
	if !exists(t, c, &appsv1.Deployment{}, dexName) {
		t.Error("Dex was not deployed again")
	}
}

// testCertificate returns a self-signed certificate in PEM.
func testCertificate(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// TestGatewayCAIsTheManagedDexIssuersCA checks spec.gateway.caSecretRef with
// the managed Dex: Dex is served through the Gateway, so that bundle is what
// the hub and kcp verify the issuer with.
func TestGatewayCAIsTheManagedDexIssuersCA(t *testing.T) {
	ref := &operatorv1alpha1.SecretKeyReference{Name: "gateway-ca", Key: "ca.crt"}
	p := newPlatform(managed())
	p.Spec.Gateway.CASecretRef = ref

	r, c := newReconciler(t, cluster{})
	if result := reconcile(t, r, p); result.Ready || result.Reason != ReasonCASecretNotFound || p.Status.Identity != nil {
		t.Fatalf("without the Secret: %+v, status %+v", result, p.Status.Identity)
	}
	if exists(t, c, &appsv1.Deployment{}, dexName) {
		t.Error("Dex was started with a CA nobody can verify it by")
	}

	bundle := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: ref.Name}, Data: map[string][]byte{"ca.crt": []byte("not PEM")}}
	r, c = newReconciler(t, cluster{}, bundle)
	if result := reconcile(t, r, p); result.Ready || result.Reason != ReasonCASecretInvalid {
		t.Fatalf("with a Secret that holds no certificate: %+v", result)
	}

	bundle.Data["ca.crt"] = testCertificate(t)
	if err := c.Update(context.Background(), bundle); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, p)
	makeAvailable(t, c)
	if result := reconcile(t, r, p); !result.Ready {
		t.Fatalf("with the bundle: %+v", result)
	}
	if got := p.Status.Identity.CASecretRef; got == nil || *got != *ref {
		t.Errorf("status.identity.caSecretRef = %+v, want spec.gateway.caSecretRef", got)
	}

	// An external issuer has a certificate of its own: the Gateway's CA says
	// nothing about it.
	external := newPlatform(operatorv1alpha1.PlatformIdentity{OIDC: &operatorv1alpha1.OIDCIdentity{IssuerURL: "https://login.example.com", ClientID: "console"}})
	external.Spec.Gateway.CASecretRef = ref
	if result := reconcile(t, r, external); !result.Ready || external.Status.Identity.CASecretRef != nil {
		t.Errorf("external issuer: %+v, caSecretRef %+v", result, external.Status.Identity.CASecretRef)
	}
}

// TestLocalUserEmailOnlyWhileDexHasTheUser checks status.identity.localUserEmail:
// set with no connector, gone with one, and never with an external issuer.
func TestLocalUserEmailOnlyWhileDexHasTheUser(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{})
	reconcile(t, r, p)
	makeAvailable(t, c)
	if result := reconcile(t, r, p); !result.Ready || p.Status.Identity.LocalUserEmail != StaticUserEmail {
		t.Fatalf("without a connector: %+v, localUserEmail %q", result, p.Status.Identity.LocalUserEmail)
	}

	// An administrator's own email in the Secret is the user's.
	secret := get(t, c, &corev1.Secret{}, staticSecretName)
	secret.Data[StaticUserEmailKey] = []byte("root@example.com")
	if err := c.Update(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, p)
	if got := p.Status.Identity.LocalUserEmail; got != "root@example.com" {
		t.Errorf("localUserEmail = %q, want the Secret's", got)
	}

	p.Spec.Identity.Dex.Connectors = []operatorv1alpha1.DexConnector{connector(`{"type":"github","id":"github","name":"GitHub"}`)}
	reconcile(t, r, p)
	if got := p.Status.Identity.LocalUserEmail; got != "" {
		t.Errorf("localUserEmail = %q with a connector: nobody signs in as the local user", got)
	}

	external := newPlatform(operatorv1alpha1.PlatformIdentity{OIDC: &operatorv1alpha1.OIDCIdentity{IssuerURL: "https://login.example.com", ClientID: "console"}})
	reconcile(t, r, external)
	if got := external.Status.Identity.LocalUserEmail; got != "" {
		t.Errorf("localUserEmail = %q with an external issuer", got)
	}
}

// TestLinkedIssuersAreHandedOn checks linkVerifiedEmailIssuers in both modes:
// checked, and copied to status for the hub.
func TestLinkedIssuersAreHandedOn(t *testing.T) {
	issuers := []string{"https://old.example.com", "https://older.example.com/realms/x"}

	dex := newPlatform(operatorv1alpha1.PlatformIdentity{Dex: &operatorv1alpha1.DexIdentity{LinkVerifiedEmailIssuers: issuers}})
	r, c := newReconciler(t, cluster{})
	reconcile(t, r, dex)
	makeAvailable(t, c)
	if result := reconcile(t, r, dex); !result.Ready || !slices.Equal(dex.Status.Identity.LinkVerifiedEmailIssuers, issuers) {
		t.Fatalf("managed Dex: %+v, linked %v", result, dex.Status.Identity.LinkVerifiedEmailIssuers)
	}

	oidc := newPlatform(operatorv1alpha1.PlatformIdentity{OIDC: &operatorv1alpha1.OIDCIdentity{
		IssuerURL: "https://login.example.com", ClientID: "console", LinkVerifiedEmailIssuers: issuers,
	}})
	if result := reconcile(t, r, oidc); !result.Ready || !slices.Equal(oidc.Status.Identity.LinkVerifiedEmailIssuers, issuers) {
		t.Fatalf("external issuer: %+v, linked %v", result, oidc.Status.Identity.LinkVerifiedEmailIssuers)
	}

	for _, bad := range []string{"http://old.example.com", "old.example.com", "https://old.example.com?x=1"} {
		dex.Spec.Identity.Dex.LinkVerifiedEmailIssuers = []string{issuers[0], bad}
		if result := reconcile(t, r, dex); result.Ready || result.Reason != ReasonLinkedIssuerInvalid || !strings.Contains(result.Message, "[1]") {
			t.Errorf("%q: %+v", bad, result)
		}
		oidc.Spec.Identity.OIDC.LinkVerifiedEmailIssuers = []string{bad}
		if result := reconcile(t, r, oidc); result.Ready || result.Reason != ReasonLinkedIssuerInvalid {
			t.Errorf("%q with an external issuer: %+v", bad, result)
		}
	}
}

// TestDexNamesComeFromResources pins that the names this package creates
// objects under are the ones package resources gives, which the hub and the
// chart read.
func TestDexNamesComeFromResources(t *testing.T) {
	p := newPlatform(managed())
	r, c := newReconciler(t, cluster{})
	reconcile(t, r, p)
	for _, obj := range []struct {
		obj  client.Object
		name string
	}{
		{&corev1.Secret{}, resources.DexLocalUserSecretName(p)},
		{&corev1.ServiceAccount{}, resources.DexServiceAccountName(p)},
		{&rbacv1.Role{}, resources.DexRoleName(p)},
		{&rbacv1.RoleBinding{}, resources.DexRoleName(p)},
	} {
		if !exists(t, c, obj.obj, obj.name) {
			t.Errorf("no %T %s", obj.obj, obj.name)
		}
	}
	if resources.DexLocalUserSecretName(p) != staticSecretName || resources.DexServiceAccountName(p) != dexName {
		t.Errorf("names changed: %s, %s", resources.DexLocalUserSecretName(p), resources.DexServiceAccountName(p))
	}
}

func TestOriginOf(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://console.example.com", "https://console.example.com"},
		{"https://Console.Example.COM:443/some/path?x=1", "https://console.example.com"},
		{"http://localhost:80/callback", "http://localhost"},
		{"https://console.example.com:8443/app", "https://console.example.com:8443"},
		{"https://[::1]:443/app", "https://[::1]"},
		{"https://[2001:DB8::1]:8443/app", "https://[2001:db8::1]:8443"},
		{"ftp://console.example.com", ""},
		{"javascript:alert(1)", ""},
		{"not-a-url", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := originOf(tc.raw); got != tc.want {
			t.Errorf("originOf(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
