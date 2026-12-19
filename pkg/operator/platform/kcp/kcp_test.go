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

package kcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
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

	adminSecret  = "railgrid-kcp-admin-kubeconfig"
	hubService   = "railgrid-hub"
	hubHost      = "railgrid-hub.railgrid-system.svc"
	proxyService = "railgrid-kcp-front-proxy"
	proxyHost    = "railgrid-kcp-front-proxy.railgrid-system.svc"
	routeName    = "railgrid-kcp"
)

var (
	gatewayKinds = []schema.GroupVersionKind{resources.HTTPRouteGVK, resources.BackendTLSPolicyGVK}
	kcpKinds     = append([]schema.GroupVersionKind{issuerGVK}, operatorKinds...)
)

func embedded() operatorv1alpha1.PlatformKCP {
	return operatorv1alpha1.PlatformKCP{Embedded: &operatorv1alpha1.EmbeddedKCP{}}
}

func external() operatorv1alpha1.PlatformKCP {
	return operatorv1alpha1.PlatformKCP{External: &operatorv1alpha1.ExternalKCP{
		KubeconfigSecretRef: operatorv1alpha1.SecretKeyReference{Name: "my-kcp", Key: "admin.kubeconfig"},
	}}
}

func viaOperator(shards int32) operatorv1alpha1.PlatformKCP {
	return operatorv1alpha1.PlatformKCP{Operator: &operatorv1alpha1.OperatorKCP{
		Shards: shards,
		Etcd: operatorv1alpha1.KCPEtcd{
			Endpoints:    []string{"https://etcd-0.etcd:2379", "https://etcd-1.etcd:2379"},
			TLSSecretRef: &operatorv1alpha1.LocalObjectReference{Name: "etcd-client"},
		},
	}}
}

func newPlatform(kcp operatorv1alpha1.PlatformKCP) *operatorv1alpha1.Platform {
	return &operatorv1alpha1.Platform{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: "platform-uid", Generation: 2},
		Spec: operatorv1alpha1.PlatformSpec{
			Version:     "v2.0.0",
			ExternalURL: "https://console.example.com",
			APIURL:      "https://api.example.com",
			KCP:         kcp,
			Gateway: operatorv1alpha1.PlatformGateway{
				ParentRef: &operatorv1alpha1.GatewayParentReference{Name: "public", Namespace: "gateways"},
			},
		},
		// What the identity sub-reconciler wrote, and parts of later ones:
		// none of it is this one's to touch.
		Status: operatorv1alpha1.PlatformStatus{
			ObservedGeneration: 1,
			Conditions:         []metav1.Condition{{Type: operatorv1alpha1.PlatformConditionIdentityReady, Status: metav1.ConditionTrue, Reason: "Ready"}},
			Identity: &operatorv1alpha1.PlatformIdentityStatus{
				IssuerURL:   "https://console.example.com/dex",
				ClientID:    "railgrid",
				CASecretRef: &operatorv1alpha1.SecretKeyReference{Name: "issuer-ca", Key: "ca.crt"},
			},
			Database: &operatorv1alpha1.PlatformDatabaseStatus{AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: "pg", Key: "url"}},
			Services: &operatorv1alpha1.PlatformServicesStatus{
				Hub: &operatorv1alpha1.ServiceReference{Name: hubService, Port: 9443},
				Dex: &operatorv1alpha1.ServiceReference{Name: "railgrid-dex", Port: 5556},
			},
		},
	}
}

// harness is the sub-reconciler over a fake client that serves as both the
// cached client and the API reader, and whose RESTMapper knows the optional
// kinds the test says the cluster serves.
type harness struct {
	t      *testing.T
	client client.Client
	sub    *reconciler
}

func newHarness(t *testing.T, served []schema.GroupVersionKind, objs ...client.Object) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, operatorv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(operatorv1alpha1.SchemeGroupVersion.WithKind("Platform"), meta.RESTScopeNamespace)
	for _, gvk := range served {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(objs...).Build()
	sub := New(platform.Dependencies{Client: c, APIReader: c, Scheme: scheme}).(*reconciler)
	// As Setup leaves it on a cluster that had kcp-operator at start.
	sub.watchesOperatorKinds = true
	return &harness{t: t, client: c, sub: sub}
}

// reconcile runs one pass and fails the test when the sub-reconciler changed
// anything of the Platform but status.kcp and status.services.frontProxy.
func (h *harness) reconcile(p *operatorv1alpha1.Platform) platform.Result {
	h.t.Helper()
	before := p.DeepCopy()
	result, err := h.sub.Reconcile(context.Background(), p)
	if err != nil {
		h.t.Fatalf("Reconcile: %v", err)
	}
	after := p.DeepCopy()
	for _, o := range []*operatorv1alpha1.Platform{before, after} {
		o.Status.KCP = nil
		if o.Status.Services != nil {
			o.Status.Services.FrontProxy = nil
		}
	}
	if !equality.Semantic.DeepEqual(before, after) {
		h.t.Fatalf("the sub-reconciler changed more than status.kcp and status.services.frontProxy:\nbefore: %+v\nafter:  %+v", before, after)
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
	if err != nil && !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
		h.t.Fatal(err)
	}
	return err == nil
}

func (h *harness) object(gvk schema.GroupVersionKind, objName string) *unstructured.Unstructured {
	h.t.Helper()
	obj := newObject(gvk, namespace, objName)
	h.get(objName, obj)
	return obj
}

func (h *harness) create(obj client.Object) {
	h.t.Helper()
	if err := h.client.Create(context.Background(), obj); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) update(obj client.Object) {
	h.t.Helper()
	if err := h.client.Update(context.Background(), obj); err != nil {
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

func assertReady(t *testing.T, result platform.Result) {
	t.Helper()
	if !result.Ready {
		t.Fatalf("not ready: %s: %s", result.Reason, result.Message)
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

func assertStatus(t *testing.T, p *operatorv1alpha1.Platform, internalURL string, frontProxy *operatorv1alpha1.ServiceReference) {
	t.Helper()
	want := &operatorv1alpha1.PlatformKCPStatus{
		AdminKubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: adminSecret, Key: "kubeconfig"},
		InternalURL:              internalURL,
		ExternalURL:              "https://api.example.com",
	}
	if !equality.Semantic.DeepEqual(p.Status.KCP, want) {
		t.Errorf("status.kcp = %+v, want %+v", p.Status.KCP, want)
	}
	if !equality.Semantic.DeepEqual(p.Status.Services.FrontProxy, frontProxy) {
		t.Errorf("status.services.frontProxy = %+v, want %+v", p.Status.Services.FrontProxy, frontProxy)
	}
}

// assertRoute checks the HTTPRoute to kcp and its BackendTLSPolicy.
func (h *harness) assertRoute(service string, port int64, hostname, caConfigMap string) {
	h.t.Helper()
	route := h.object(resources.HTTPRouteGVK, routeName)
	assertOwned(h.t, route)
	hostnames, _, _ := unstructured.NestedStringSlice(route.Object, "spec", "hostnames")
	if len(hostnames) != 1 || hostnames[0] != "api.example.com" {
		h.t.Errorf("route hostnames = %v, want the API's host", hostnames)
	}
	rules, _, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
	// Every rule by "<type> <path>": the backend it names.
	type backendRef struct {
		name string
		port int64
	}
	got := map[string]backendRef{}
	for _, item := range rules {
		rule := item.(map[string]any)
		match := rule["matches"].([]any)[0].(map[string]any)
		matchType, _, _ := unstructured.NestedString(match, "path", "type")
		path, _, _ := unstructured.NestedString(match, "path", "value")
		if filters, ok := rule["filters"].([]any); ok {
			filter := filters[0].(map[string]any)
			to, _, _ := unstructured.NestedString(filter, "requestRedirect", "path", "replaceFullPath")
			code, _, _ := unstructured.NestedInt64(filter, "requestRedirect", "statusCode")
			got[matchType+" "+path] = backendRef{"redirect " + to, code}
			if _, has := rule["backendRefs"]; has {
				h.t.Errorf("rule %s %s has backendRefs next to its redirect", matchType, path)
			}
			continue
		}
		backend := rule["backendRefs"].([]any)[0].(map[string]any)
		got[matchType+" "+path] = backendRef{backend["name"].(string), backend["port"].(int64)}
		if timeouts, _, _ := unstructured.NestedStringMap(rule, "timeouts"); timeouts["request"] != "0s" || timeouts["backendRequest"] != "0s" {
			h.t.Errorf("rule %s %s timeouts = %v, want them off", matchType, path, timeouts)
		}
	}
	// Everything on the API's host goes to kcp. Nothing of the hub's is
	// routed here: the console is the hub's own host.
	want := map[string]backendRef{
		"PathPrefix /": {service, port},
	}
	if !reflect.DeepEqual(got, want) {
		h.t.Errorf("route rules = %v, want %v", got, want)
	}
	if h.exists("railgrid-hub", newObject(resources.BackendTLSPolicyGVK, namespace, "railgrid-hub")) {
		h.t.Error("a BackendTLSPolicy for the hub was created: nothing is routed to the hub")
	}

	policy := h.object(resources.BackendTLSPolicyGVK, routeName)
	assertOwned(h.t, policy)
	targets, _, _ := unstructured.NestedSlice(policy.Object, "spec", "targetRefs")
	if len(targets) != 1 || targets[0].(map[string]any)["name"] != service {
		h.t.Errorf("policy targets = %v, want Service %s", targets, service)
	}
	if got, _, _ := unstructured.NestedString(policy.Object, "spec", "validation", "hostname"); got != hostname {
		h.t.Errorf("policy hostname = %q, want %q", got, hostname)
	}
	cas, _, _ := unstructured.NestedSlice(policy.Object, "spec", "validation", "caCertificateRefs")
	if len(cas) != 1 || cas[0].(map[string]any)["name"] != caConfigMap {
		h.t.Errorf("policy CA = %v, want ConfigMap %s", cas, caConfigMap)
	}
	var configMap corev1.ConfigMap
	h.get(caConfigMap, &configMap)
	if !strings.Contains(configMap.Data[resources.CACertKey], "BEGIN CERTIFICATE") {
		h.t.Errorf("ConfigMap %s has no certificate under %s", caConfigMap, resources.CACertKey)
	}
}

func (h *harness) assertNoRoute() {
	h.t.Helper()
	if h.exists(routeName, newObject(resources.HTTPRouteGVK, namespace, routeName)) {
		h.t.Error("an HTTPRoute was created")
	}
	if h.exists(routeName, newObject(resources.BackendTLSPolicyGVK, namespace, routeName)) {
		h.t.Error("a BackendTLSPolicy was created")
	}
}

// kubeconfig builds a kubeconfig with one context, changed by mutate.
func kubeconfig(t *testing.T, server string, mutate func(*clientcmdapi.Config)) []byte {
	t.Helper()
	config := clientcmdapi.NewConfig()
	config.Clusters["kcp"] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: []byte(testCA)}
	config.AuthInfos["admin"] = &clientcmdapi.AuthInfo{ClientCertificateData: []byte("cert"), ClientKeyData: []byte("key")}
	config.Contexts["root"] = &clientcmdapi.Context{Cluster: "kcp", AuthInfo: "admin"}
	// What a kubeconfig written by a person or by kcp-operator also has.
	config.Clusters["other"] = &clientcmdapi.Cluster{Server: "https://other.example.com"}
	config.Contexts["other"] = &clientcmdapi.Context{Cluster: "other", AuthInfo: "admin"}
	config.CurrentContext = "root"
	if mutate != nil {
		mutate(config)
	}
	data, err := clientcmd.Write(*config)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const testCA = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"

// adminConfig reads the admin Secret's kubeconfig.
func (h *harness) adminConfig() *clientcmdapi.Config {
	h.t.Helper()
	var secret corev1.Secret
	h.get(adminSecret, &secret)
	assertOwned(h.t, &secret)
	config, err := clientcmd.Load(secret.Data[resources.KubeconfigKey])
	if err != nil {
		h.t.Fatal(err)
	}
	return config
}

func TestEmbedded(t *testing.T) {
	h := newHarness(t, gatewayKinds)
	p := newPlatform(embedded())

	assertReady(t, h.reconcile(p))
	assertStatus(t, p, "https://"+hubHost+":6443", &operatorv1alpha1.ServiceReference{Name: hubService, Port: 6443})

	// The Secret is there, empty, for the hub sub-reconciler to fill.
	var secret corev1.Secret
	h.get(adminSecret, &secret)
	assertOwned(t, &secret)
	if len(secret.Data) != 0 {
		t.Errorf("the admin Secret was created with data: %v", secret.Data)
	}
	if secret.Annotations[ModeAnnotation] != "embedded" {
		t.Errorf("mode annotation = %q", secret.Annotations[ModeAnnotation])
	}
	h.assertRoute(hubService, 6443, hubHost, "railgrid-internal-ca-bundle")

	// Once filled, it is left alone.
	secret.Data = map[string][]byte{resources.KubeconfigKey: []byte("what the hub wrote")}
	h.update(&secret)
	assertReady(t, h.reconcile(p))
	h.get(adminSecret, &secret)
	if got := string(secret.Data[resources.KubeconfigKey]); got != "what the hub wrote" {
		t.Errorf("the admin kubeconfig was overwritten: %q", got)
	}
}

func TestEmbeddedAdoptsAnUnmarkedSecret(t *testing.T) {
	// A Secret from before it carried the annotation, or one the hub
	// rewrote without it.
	h := newHarness(t, gatewayKinds, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: adminSecret},
		Data:       map[string][]byte{resources.KubeconfigKey: []byte("filled")},
	})
	assertReady(t, h.reconcile(newPlatform(embedded())))

	var secret corev1.Secret
	h.get(adminSecret, &secret)
	assertOwned(t, &secret)
	if secret.Annotations[ModeAnnotation] != "embedded" || string(secret.Data[resources.KubeconfigKey]) != "filled" {
		t.Errorf("Secret = %v %q", secret.Annotations, secret.Data[resources.KubeconfigKey])
	}
}

func TestRoutesNotManaged(t *testing.T) {
	// No Gateway API at all: with manageRoutes off it is not asked for.
	h := newHarness(t, nil)
	p := newPlatform(embedded())
	p.Spec.Gateway = operatorv1alpha1.PlatformGateway{ManageRoutes: ptr.To(false)}

	assertReady(t, h.reconcile(p))
	assertStatus(t, p, "https://"+hubHost+":6443", &operatorv1alpha1.ServiceReference{Name: hubService, Port: 6443})
	if h.exists("railgrid-internal-ca-bundle", &corev1.ConfigMap{}) {
		t.Error("the internal CA was published for a route that is not managed")
	}
}

func TestRouteWithoutGatewayAPI(t *testing.T) {
	for _, tc := range []struct {
		name   string
		served []schema.GroupVersionKind
		want   string
	}{
		{"nothing", nil, "HTTPRoute"},
		{"no policy", []schema.GroupVersionKind{resources.HTTPRouteGVK}, "BackendTLSPolicy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.served)
			p := newPlatform(embedded())
			assertNotReady(t, h.reconcile(p), ReasonGatewayAPINotServed, tc.want, "manageRoutes")
			// What the hub needs is resolved all the same.
			assertStatus(t, p, "https://"+hubHost+":6443", &operatorv1alpha1.ServiceReference{Name: hubService, Port: 6443})
		})
	}

	h := newHarness(t, gatewayKinds)
	p := newPlatform(embedded())
	p.Spec.Gateway.ParentRef = nil
	assertNotReady(t, h.reconcile(p), ReasonGatewayNotConfigured, "spec.gateway.parentRef")
	h.assertNoRoute()
}

func TestExternal(t *testing.T) {
	source := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "my-kcp"},
		Data:       map[string][]byte{"admin.kubeconfig": kubeconfig(t, "https://kcp.example.net:6443/clusters/root", nil)},
	}
	h := newHarness(t, gatewayKinds, source)
	p := newPlatform(external())

	result := h.reconcile(p)
	assertReady(t, result)
	for _, want := range []string{"railgrid-system/railgrid-kcp-hub-mappings", MappingsKey, KCPFlagsKey, "https://" + hubHost + ":9443"} {
		if !strings.Contains(result.Message, want) {
			t.Errorf("message %q does not mention %q", result.Message, want)
		}
	}
	// The address is the administrator's kcp, and it has no Service here.
	assertStatus(t, p, "https://kcp.example.net:6443", nil)
	if p.Status.Services.Hub == nil || p.Status.Services.Dex == nil {
		t.Error("the other Services of status were dropped")
	}

	// The copy: the current context alone, under the operator's key.
	config := h.adminConfig()
	if len(config.Contexts) != 1 || len(config.Clusters) != 1 || config.CurrentContext != "root" {
		t.Errorf("the copy is not cut down to the current context: %v %v", config.Contexts, config.Clusters)
	}
	cluster := config.Clusters["kcp"]
	if cluster.Server != "https://kcp.example.net:6443/clusters/root" || string(cluster.CertificateAuthorityData) != testCA {
		t.Errorf("cluster = %+v", cluster)
	}
	if user := config.AuthInfos["admin"]; string(user.ClientCertificateData) != "cert" || string(user.ClientKeyData) != "key" {
		t.Errorf("user = %+v", user)
	}

	// The administrator's Secret is theirs.
	h.get("my-kcp", source)
	if len(source.OwnerReferences) != 0 || len(source.Annotations) != 0 {
		t.Errorf("the administrator's Secret was changed: %+v", source.ObjectMeta)
	}

	var configMap corev1.ConfigMap
	h.get("railgrid-kcp-hub-mappings", &configMap)
	assertOwned(t, &configMap)
	mappings := configMap.Data[MappingsKey]
	for _, prefix := range hubPathPrefixes {
		if !strings.Contains(mappings, "path: "+prefix+"\n") {
			t.Errorf("mappings have no entry for %s:\n%s", prefix, mappings)
		}
	}
	if got := strings.Count(mappings, "backend: https://"+hubHost+":9443\n"); got != len(hubPathPrefixes) {
		t.Errorf("%d entries go to the hub, want %d:\n%s", got, len(hubPathPrefixes), mappings)
	}
	if !strings.Contains(mappings, "backend_server_ca: "+externalCAFile) || strings.Contains(mappings, "proxy_client_cert:") {
		t.Errorf("mappings:\n%s", mappings)
	}
	var ca corev1.Secret
	h.get("railgrid-internal-ca", &ca)
	if configMap.Data[resources.CACertKey] != string(ca.Data[resources.TLSCertKey]) {
		t.Error("the ConfigMap does not hold the internal CA")
	}
	wantFlags := "--feature-gates=CacheAPIs=true\n" +
		"--oidc-issuer-url=https://console.example.com/dex\n" +
		"--oidc-client-id=railgrid\n" +
		"--oidc-username-claim=email\n" +
		"--oidc-username-prefix=railgrid:\n" +
		"--oidc-groups-claim=groups\n" +
		"--oidc-groups-prefix=railgrid:\n" +
		"# --oidc-ca-file=<a file with key \"ca.crt\" of Secret railgrid-system/issuer-ca>\n"
	if configMap.Data[KCPFlagsKey] != wantFlags {
		t.Errorf("flags:\n%s\nwant:\n%s", configMap.Data[KCPFlagsKey], wantFlags)
	}

	// An external kcp is not published by the operator.
	h.assertNoRoute()

	// The copy follows the administrator's Secret.
	source.Data["admin.kubeconfig"] = kubeconfig(t, "https://kcp-2.example.net", nil)
	h.update(source)
	assertReady(t, h.reconcile(p))
	assertStatus(t, p, "https://kcp-2.example.net", nil)
	if got := h.adminConfig().Clusters["kcp"].Server; got != "https://kcp-2.example.net" {
		t.Errorf("server after the change = %q", got)
	}
}

func TestExternalKubeconfigProblems(t *testing.T) {
	const server = "https://kcp.example.net:6443"

	t.Run("no Secret", func(t *testing.T) {
		h := newHarness(t, nil)
		p := newPlatform(external())
		p.Status.KCP = &operatorv1alpha1.PlatformKCPStatus{InternalURL: "https://left-over"}
		assertNotReady(t, h.reconcile(p), ReasonKubeconfigSecretNotFound, "railgrid-system/my-kcp")
		if p.Status.KCP != nil {
			t.Errorf("a kubeconfig that is not there was handed on: %+v", p.Status.KCP)
		}
		if h.exists(adminSecret, &corev1.Secret{}) {
			t.Error("the admin Secret was created")
		}
	})

	t.Run("the operator's own Secret", func(t *testing.T) {
		h := newHarness(t, nil)
		p := newPlatform(external())
		p.Spec.KCP.External.KubeconfigSecretRef.Name = adminSecret
		assertNotReady(t, h.reconcile(p), ReasonKubeconfigInvalid, adminSecret)
	})

	for _, tc := range []struct {
		name   string
		data   map[string][]byte
		reason string
		want   string
	}{
		{"no key", map[string][]byte{"kubeconfig": kubeconfig(t, server, nil)}, ReasonKubeconfigSecretKeyMissing, `"admin.kubeconfig"`},
		{"empty", map[string][]byte{"admin.kubeconfig": nil}, ReasonKubeconfigSecretKeyMissing, ""},
		{"not a kubeconfig", map[string][]byte{"admin.kubeconfig": []byte("users: [{user: {token: hunter2")}, ReasonKubeconfigInvalid, "does not parse"},
		{"no current context", map[string][]byte{"admin.kubeconfig": kubeconfig(t, server, func(c *clientcmdapi.Config) { c.CurrentContext = "" })}, ReasonKubeconfigInvalid, "current-context"},
		{"unknown context", map[string][]byte{"admin.kubeconfig": kubeconfig(t, server, func(c *clientcmdapi.Config) { c.CurrentContext = "gone" })}, ReasonKubeconfigInvalid, `"gone"`},
		{"no cluster", map[string][]byte{"admin.kubeconfig": kubeconfig(t, server, func(c *clientcmdapi.Config) { delete(c.Clusters, "kcp") })}, ReasonKubeconfigInvalid, `cluster "kcp"`},
		{"no user", map[string][]byte{"admin.kubeconfig": kubeconfig(t, server, func(c *clientcmdapi.Config) { delete(c.AuthInfos, "admin") })}, ReasonKubeconfigInvalid, `user "admin"`},
		{"no server", map[string][]byte{"admin.kubeconfig": kubeconfig(t, "", nil)}, ReasonKubeconfigInvalid, "no server"},
		{"http server", map[string][]byte{"admin.kubeconfig": kubeconfig(t, "http://kcp.example.net", nil)}, ReasonKubeconfigInvalid, "https URL"},
		{"CA by file", map[string][]byte{"admin.kubeconfig": kubeconfig(t, server, func(c *clientcmdapi.Config) {
			c.Clusters["kcp"].CertificateAuthorityData, c.Clusters["kcp"].CertificateAuthority = nil, "/etc/kcp/ca.crt"
		})}, ReasonKubeconfigInvalid, "certificate-authority-data"},
		{"certificate by file", map[string][]byte{"admin.kubeconfig": kubeconfig(t, server, func(c *clientcmdapi.Config) {
			c.AuthInfos["admin"] = &clientcmdapi.AuthInfo{ClientCertificate: "/a.crt", ClientKey: "/a.key"}
		})}, ReasonKubeconfigInvalid, "by file"},
		{"exec", map[string][]byte{"admin.kubeconfig": kubeconfig(t, server, func(c *clientcmdapi.Config) {
			c.AuthInfos["admin"] = &clientcmdapi.AuthInfo{Exec: &clientcmdapi.ExecConfig{Command: "kubectl-oidc_login", APIVersion: "client.authentication.k8s.io/v1"}}
		})}, ReasonKubeconfigInvalid, "a pod cannot run"},
		{"no credential", map[string][]byte{"admin.kubeconfig": kubeconfig(t, server, func(c *clientcmdapi.Config) {
			c.AuthInfos["admin"] = &clientcmdapi.AuthInfo{}
		})}, ReasonKubeconfigInvalid, "no credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "my-kcp"}, Data: tc.data})
			p := newPlatform(external())
			result := h.reconcile(p)
			assertNotReady(t, result, tc.reason, tc.want)
			// The kubeconfig is a credential: no part of it is repeated.
			if strings.Contains(result.Message, "hunter2") {
				t.Errorf("the message repeats the Secret's value: %q", result.Message)
			}
			if p.Status.KCP != nil || h.exists(adminSecret, &corev1.Secret{}) {
				t.Error("a kubeconfig that does not hold up was handed on")
			}
		})
	}
}

func TestExternalAcceptsAToken(t *testing.T) {
	h := newHarness(t, nil, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "my-kcp"},
		Data: map[string][]byte{"admin.kubeconfig": kubeconfig(t, "https://kcp.example.net", func(c *clientcmdapi.Config) {
			// A public certificate and a token: nothing to inline.
			c.Clusters["kcp"].CertificateAuthorityData = nil
			c.AuthInfos["admin"] = &clientcmdapi.AuthInfo{Token: "t0ken"}
		})},
	})
	assertReady(t, h.reconcile(newPlatform(external())))
	if got := h.adminConfig().AuthInfos["admin"].Token; got != "t0ken" {
		t.Errorf("token = %q", got)
	}
}

func TestOperatorWithoutItsKinds(t *testing.T) {
	h := newHarness(t, gatewayKinds)
	p := newPlatform(viaOperator(1))
	result := h.reconcile(p)
	assertNotReady(t, result, ReasonKCPOperatorNotInstalled, "operator.kcp.io/v1alpha1 RootShard", "FrontProxy", "Kubeconfig")
	if result.RequeueAfter == 0 {
		t.Error("nothing reconciles the Platform when the CustomResourceDefinitions are installed: it has to be looked at again")
	}
	if p.Status.KCP != nil || h.exists(adminSecret, &corev1.Secret{}) {
		t.Error("something was created without kcp-operator")
	}

	// kcp-operator without cert-manager would create nothing that works.
	h = newHarness(t, append(gatewayKinds, operatorKinds...))
	result = h.reconcile(newPlatform(viaOperator(1)))
	assertNotReady(t, result, ReasonCertManagerNotInstalled, "cert-manager.io/v1 Issuer")
	if result.RequeueAfter == 0 {
		t.Error("no requeue")
	}
	if h.exists("railgrid-root", newObject(rootShardGVK, namespace, "railgrid-root")) {
		t.Error("a RootShard was created without cert-manager")
	}
}

func TestOperatorPlatformNameTooLong(t *testing.T) {
	h := newHarness(t, append(gatewayKinds, kcpKinds...))
	p := newPlatform(viaOperator(1))
	p.Name = strings.Repeat("a", maxOperatorPlatformNameLength+1)
	assertNotReady(t, h.reconcile(p), ReasonPlatformNameTooLong, "33 characters")
}

// wantAuth is the authentication every shard and the front proxy get.
var wantAuth = map[string]any{
	"serviceAccount": map[string]any{"enabled": true},
	"oidc": map[string]any{
		"issuerURL":      "https://console.example.com/dex",
		"clientID":       "railgrid",
		"usernameClaim":  "email",
		"usernamePrefix": "railgrid:",
		"groupsClaim":    "groups",
		"groupsPrefix":   "railgrid:",
		"caFileRef":      map[string]any{"name": "issuer-ca", "key": "ca.crt"},
	},
}

func wantEtcd(prefix string) map[string]any {
	etcd := map[string]any{
		"endpoints": []any{"https://etcd-0.etcd:2379", "https://etcd-1.etcd:2379"},
		"tlsConfig": map[string]any{"secretRef": map[string]any{"name": "etcd-client"}},
	}
	if prefix != "" {
		etcd["prefix"] = prefix
	}
	return etcd
}

func assertSpec(t *testing.T, obj *unstructured.Unstructured, want map[string]any) {
	t.Helper()
	assertOwned(t, obj)
	if obj.GetLabels()[resources.LabelPlatform] != name {
		t.Errorf("%s %s is not labelled for the Platform: %v", obj.GetKind(), obj.GetName(), obj.GetLabels())
	}
	if got := obj.Object["spec"]; !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("%s %s spec:\n got %#v\nwant %#v", obj.GetKind(), obj.GetName(), got, want)
	}
}

// What every shard gets to forward to the add-ons' servers.
var (
	wantAddonClientArgs = []any{
		"--feature-gates=CacheAPIs=true",
		"--virtual-resource-endpoint-client-cert-file=/etc/railgrid/kcp-addon-client/tls.crt",
		"--virtual-resource-endpoint-client-key-file=/etc/railgrid/kcp-addon-client/tls.key",
		"--virtual-resource-endpoint-ca-file=/etc/railgrid/kcp-addon-trust/ca.crt",
	}
	wantAddonClientVolumes = []any{
		map[string]any{"name": "railgrid-kcp-addon-client", "secret": map[string]any{"secretName": "railgrid-kcp-addon-client"}},
		map[string]any{"name": "railgrid-kcp-addon-trust", "configMap": map[string]any{"name": "railgrid-kcp-addon-trust"}},
	}
	wantAddonClientMounts = []any{
		map[string]any{"name": "railgrid-kcp-addon-client", "mountPath": "/etc/railgrid/kcp-addon-client", "readOnly": true},
		map[string]any{"name": "railgrid-kcp-addon-trust", "mountPath": "/etc/railgrid/kcp-addon-trust", "readOnly": true},
	}
	// The kcp the shards run unless spec.images["kcp"] says otherwise.
	wantDefaultImage = map[string]any{"repository": resources.DefaultKCPImageRepository, "tag": resources.DefaultKCPImageTag}
)

// wantTrustTemplate is the deploymentTemplate that carries the hash of the
// add-on trust bundle the shards mount, read from where it was published.
func wantTrustTemplate(t *testing.T, h *harness) map[string]any {
	t.Helper()
	var configMap corev1.ConfigMap
	h.get("railgrid-kcp-addon-trust", &configMap)
	bundle := configMap.Data[resources.CACertKey]
	if !strings.Contains(bundle, "BEGIN CERTIFICATE") {
		t.Fatalf("the add-on trust bundle holds no certificate: %q", bundle)
	}
	sum := sha256.Sum256([]byte(bundle))
	return map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": map[string]any{resources.AnnotationKCPAddonTrustHash: hex.EncodeToString(sum[:8])},
	}}}}
}

func TestOperatorObjects(t *testing.T) {
	h := newHarness(t, append(gatewayKinds, kcpKinds...))
	p := newPlatform(viaOperator(3))

	result := h.reconcile(p)
	assertNotReady(t, result, ReasonKCPNotAvailable, "RootShard railgrid-root", "Shard railgrid-shard-1", "Shard railgrid-shard-2", "FrontProxy railgrid-kcp")
	if result.RequeueAfter != 0 {
		t.Error("a watched object is waited for with a requeue")
	}
	// The names are known before kcp is up, and so is the mode.
	assertStatus(t, p, "https://"+proxyHost+":443", &operatorv1alpha1.ServiceReference{Name: proxyService, Port: 443})
	var secret corev1.Secret
	h.get(adminSecret, &secret)
	if len(secret.Data) != 0 || secret.Annotations[ModeAnnotation] != "operator" {
		t.Errorf("admin Secret before kcp is up: %v %v", secret.Annotations, secret.Data)
	}
	h.assertNoRoute()

	assertSpec(t, h.object(issuerGVK, "railgrid-kcp-selfsigned"), map[string]any{"selfSigned": map[string]any{}})

	assertSpec(t, h.object(rootShardGVK, "railgrid-root"), map[string]any{
		"image": wantDefaultImage,
		"external": map[string]any{
			"hostname":        "api.example.com",
			"port":            int64(443),
			"privateHostname": proxyHost,
			"privatePort":     int64(443),
		},
		"certificates":       map[string]any{"issuerRef": map[string]any{"group": "cert-manager.io", "kind": "Issuer", "name": "railgrid-kcp-selfsigned"}},
		"cache":              map[string]any{},
		"etcd":               wantEtcd(""),
		"auth":               wantAuth,
		"extraArgs":          wantAddonClientArgs,
		"extraVolumes":       wantAddonClientVolumes,
		"extraVolumeMounts":  wantAddonClientMounts,
		"deploymentTemplate": wantTrustTemplate(t, h),
	})

	// Three shards are the root shard and two more, each with its own
	// keys in the one etcd.
	for _, shard := range []string{"railgrid-shard-1", "railgrid-shard-2"} {
		assertSpec(t, h.object(shardGVK, shard), map[string]any{
			"image":              wantDefaultImage,
			"rootShard":          map[string]any{"ref": map[string]any{"name": "railgrid-root"}},
			"etcd":               wantEtcd("/" + shard),
			"auth":               wantAuth,
			"extraArgs":          wantAddonClientArgs,
			"extraVolumes":       wantAddonClientVolumes,
			"extraVolumeMounts":  wantAddonClientMounts,
			"deploymentTemplate": wantTrustTemplate(t, h),
		})
	}
	// What the shards mount exists: the client certificate they present
	// to the add-ons' servers.
	if !h.exists("railgrid-kcp-addon-client", &corev1.Secret{}) {
		t.Error("the client certificate Secret the shards mount was not issued")
	}
	if h.exists("railgrid-shard-3", newObject(shardGVK, namespace, "railgrid-shard-3")) {
		t.Error("a third Shard was created for three shards in all")
	}

	mappings := []any{}
	for _, prefix := range []string{"/services/authentication", "/services/tenancy", "/services/extensions", "/services/management", "/services/mcp", "/services/billing", "/services/telemetry"} {
		mappings = append(mappings, map[string]any{
			"path":              prefix,
			"backend":           "https://" + hubHost + ":9443",
			"backend_server_ca": "/etc/railgrid/internal-ca/ca.crt",
			"proxy_client_cert": "/etc/kcp-front-proxy/requestheader-client/tls.crt",
			"proxy_client_key":  "/etc/kcp-front-proxy/requestheader-client/tls.key",
		})
	}
	assertSpec(t, h.object(frontProxyGVK, "railgrid-kcp"), map[string]any{
		"image":                  wantDefaultImage,
		"rootShard":              map[string]any{"ref": map[string]any{"name": "railgrid-root"}},
		"auth":                   wantAuth,
		"additionalPathMappings": mappings,
		"extraArgs": []any{
			"--shard-peer-kubeconfig=/etc/kcp-front-proxy/kubeconfig/kubeconfig",
			"--unauthenticated-paths=/services/authentication,/services/tenancy,/services/extensions,/services/management,/services/mcp,/services/billing,/services/telemetry",
			"--cors-allowed-origins=^https://console\\.example\\.com$",
		},
		"extraVolumes": []any{map[string]any{
			"name": "railgrid-internal-ca", "configMap": map[string]any{"name": "railgrid-internal-ca-bundle"},
		}},
		"extraVolumeMounts": []any{map[string]any{
			"name": "railgrid-internal-ca", "mountPath": "/etc/railgrid/internal-ca", "readOnly": true,
		}},
	})
	// What the front proxy mounts exists.
	if !h.exists("railgrid-internal-ca-bundle", &corev1.ConfigMap{}) {
		t.Error("the internal CA ConfigMap the front proxy mounts was not published")
	}

	assertSpec(t, h.object(kubeconfigGVK, "railgrid-kcp-admin"), map[string]any{
		"target":    map[string]any{"frontProxyRef": map[string]any{"name": "railgrid-kcp"}},
		"username":  "kcp-admin",
		"groups":    []any{"system:kcp:admin"},
		"validity":  "8766h",
		"secretRef": map[string]any{"name": "railgrid-kcp-admin-source"},
	})
}

// markAvailable reports an object of kcp-operator Available, as kcp-operator
// would.
func (h *harness) markAvailable(gvk schema.GroupVersionKind, objName string) {
	h.t.Helper()
	obj := h.object(gvk, objName)
	obj.Object["status"] = map[string]any{
		"phase":      "Running",
		"conditions": []any{map[string]any{"type": "Available", "status": "True", "reason": "ReplicasUp"}},
	}
	h.update(obj)
}

// operatorKubeconfig is the kubeconfig kcp-operator writes for a Kubeconfig
// that targets a front proxy: the public address, twice.
func operatorKubeconfig(t *testing.T) []byte {
	return kubeconfig(t, "https://console.example.com:443/clusters/root", func(c *clientcmdapi.Config) {
		*c = *clientcmdapi.NewConfig()
		c.Clusters["default"] = &clientcmdapi.Cluster{Server: "https://console.example.com:443/clusters/root", CertificateAuthorityData: []byte(testCA)}
		c.Clusters["base"] = &clientcmdapi.Cluster{Server: "https://console.example.com:443", CertificateAuthorityData: []byte(testCA)}
		c.AuthInfos["kcp-admin"] = &clientcmdapi.AuthInfo{ClientCertificateData: []byte("cert"), ClientKeyData: []byte("key")}
		c.Contexts["default"] = &clientcmdapi.Context{Cluster: "default", AuthInfo: "kcp-admin"}
		c.Contexts["base"] = &clientcmdapi.Context{Cluster: "base", AuthInfo: "kcp-admin"}
		c.CurrentContext = "default"
	})
}

func TestOperatorBecomesReady(t *testing.T) {
	h := newHarness(t, append(gatewayKinds, kcpKinds...))
	p := newPlatform(viaOperator(2))
	assertNotReady(t, h.reconcile(p), ReasonKCPNotAvailable)

	// One at a time: each is waited for by name.
	h.markAvailable(rootShardGVK, "railgrid-root")
	h.markAvailable(shardGVK, "railgrid-shard-1")
	result := h.reconcile(p)
	assertNotReady(t, result, ReasonKCPNotAvailable, "FrontProxy railgrid-kcp (not reported yet)")
	if strings.Contains(result.Message, "RootShard") {
		t.Errorf("an Available RootShard is still waited for: %q", result.Message)
	}

	h.markAvailable(frontProxyGVK, "railgrid-kcp")
	assertNotReady(t, h.reconcile(p), ReasonAdminKubeconfigNotReady, "railgrid-system/railgrid-kcp-admin-source")
	var secret corev1.Secret
	h.get(adminSecret, &secret)
	if len(secret.Data) != 0 {
		t.Errorf("the admin Secret has data before kcp-operator wrote the kubeconfig: %v", secret.Data)
	}

	h.create(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-kcp-admin-source"},
		Data:       map[string][]byte{"kubeconfig": operatorKubeconfig(t)},
	})
	result = h.reconcile(p)
	assertReady(t, result)
	if result.Message != "" {
		t.Errorf("message = %q", result.Message)
	}
	assertStatus(t, p, "https://"+proxyHost+":443", &operatorv1alpha1.ServiceReference{Name: proxyService, Port: 443})

	// The admin kubeconfig reaches the front proxy at its Service, where
	// its certificate and the client certificate hold.
	config := h.adminConfig()
	if len(config.Clusters) != 1 || config.CurrentContext != "default" {
		t.Errorf("admin kubeconfig: %v", config.Clusters)
	}
	cluster := config.Clusters["default"]
	if cluster.Server != "https://"+proxyHost+":443/clusters/root" || string(cluster.CertificateAuthorityData) != testCA {
		t.Errorf("cluster = %+v", cluster)
	}
	if user := config.AuthInfos["kcp-admin"]; string(user.ClientCertificateData) != "cert" || string(user.ClientKeyData) != "key" {
		t.Errorf("user = %+v", user)
	}

	// The route verifies the front proxy against kcp's own authority.
	h.assertRoute(proxyService, 443, proxyHost, "railgrid-kcp-server-ca")
	var ca corev1.ConfigMap
	h.get("railgrid-kcp-server-ca", &ca)
	assertOwned(t, &ca)
	if ca.Data[resources.CACertKey] != testCA {
		t.Errorf("server CA ConfigMap = %q", ca.Data[resources.CACertKey])
	}

	// A pass that changes nothing writes nothing.
	versions := map[string]string{}
	for gvk, objName := range map[schema.GroupVersionKind]string{rootShardGVK: "railgrid-root", frontProxyGVK: "railgrid-kcp", kubeconfigGVK: "railgrid-kcp-admin", issuerGVK: "railgrid-kcp-selfsigned"} {
		versions[objName] = h.object(gvk, objName).GetResourceVersion()
	}
	h.get(adminSecret, &secret)
	versions[adminSecret] = secret.ResourceVersion
	assertReady(t, h.reconcile(p))
	for gvk, objName := range map[schema.GroupVersionKind]string{rootShardGVK: "railgrid-root", frontProxyGVK: "railgrid-kcp", kubeconfigGVK: "railgrid-kcp-admin", issuerGVK: "railgrid-kcp-selfsigned"} {
		if got := h.object(gvk, objName).GetResourceVersion(); got != versions[objName] {
			t.Errorf("%s %s was written by a pass that changed nothing", gvk.Kind, objName)
		}
	}
	h.get(adminSecret, &secret)
	if secret.ResourceVersion != versions[adminSecret] {
		t.Error("the admin Secret was written by a pass that changed nothing")
	}

	// A kubeconfig kcp-operator issued again is copied again.
	var source corev1.Secret
	h.get("railgrid-kcp-admin-source", &source)
	source.Data["kubeconfig"] = kubeconfig(t, "", func(c *clientcmdapi.Config) {
		renewed, _ := clientcmd.Load(operatorKubeconfig(t))
		renewed.AuthInfos["kcp-admin"].ClientCertificateData = []byte("renewed")
		*c = *renewed
	})
	h.update(&source)
	assertReady(t, h.reconcile(p))
	if got := string(h.adminConfig().AuthInfos["kcp-admin"].ClientCertificateData); got != "renewed" {
		t.Errorf("client certificate after renewal = %q", got)
	}
}

func TestOperatorOnAnExplicitPortWithoutRoutes(t *testing.T) {
	h := newHarness(t, kcpKinds)
	p := newPlatform(viaOperator(1))
	p.Spec.APIURL = "https://api.example.com:6443"
	p.Spec.Gateway = operatorv1alpha1.PlatformGateway{ManageRoutes: ptr.To(false)}
	p.Spec.KCP.Operator.Etcd.TLSSecretRef = nil
	p.Status.Identity.CASecretRef = nil
	h.reconcile(p)

	rootShard := h.object(rootShardGVK, "railgrid-root")
	if port, _, _ := unstructured.NestedInt64(rootShard.Object, "spec", "external", "port"); port != 6443 {
		t.Errorf("external port = %d", port)
	}
	if _, found, _ := unstructured.NestedMap(rootShard.Object, "spec", "etcd", "tlsConfig"); found {
		t.Error("etcd without client certificates has a tlsConfig")
	}
	if _, found, _ := unstructured.NestedMap(rootShard.Object, "spec", "auth", "oidc", "caFileRef"); found {
		t.Error("an issuer on the system roots has a caFileRef")
	}

	h.markAvailable(rootShardGVK, "railgrid-root")
	h.markAvailable(frontProxyGVK, "railgrid-kcp")
	h.create(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-kcp-admin-source"},
		Data:       map[string][]byte{"kubeconfig": kubeconfig(t, "https://api.example.com:6443/clusters/root", nil)},
	})
	assertReady(t, h.reconcile(p))
	if want := "https://api.example.com:6443"; p.Status.KCP.ExternalURL != want {
		t.Errorf("externalURL = %q", p.Status.KCP.ExternalURL)
	}
	assertStatusURL(t, p, "https://"+proxyHost+":6443", proxyService, 6443)
	if got := h.adminConfig().Clusters["kcp"].Server; got != "https://"+proxyHost+":6443/clusters/root" {
		t.Errorf("server = %q", got)
	}
	if h.exists("railgrid-kcp-server-ca", &corev1.ConfigMap{}) {
		t.Error("kcp's CA was published for a route that is not managed")
	}
}

func assertStatusURL(t *testing.T, p *operatorv1alpha1.Platform, internalURL, service string, port int32) {
	t.Helper()
	if p.Status.KCP.InternalURL != internalURL {
		t.Errorf("internalURL = %q, want %q", p.Status.KCP.InternalURL, internalURL)
	}
	if fp := p.Status.Services.FrontProxy; fp == nil || fp.Name != service || fp.Port != port {
		t.Errorf("frontProxy = %+v, want %s:%d", fp, service, port)
	}
}

func TestOperatorKeepsWhatItDidNotSet(t *testing.T) {
	h := newHarness(t, kcpKinds)
	p := newPlatform(viaOperator(1))
	p.Spec.Gateway = operatorv1alpha1.PlatformGateway{ManageRoutes: ptr.To(false)}
	h.reconcile(p)

	// A default of the API server, and an administrator's own setting.
	rootShard := h.object(rootShardGVK, "railgrid-root")
	if err := unstructured.SetNestedField(rootShard.Object, int64(3), "spec", "replicas"); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(rootShard.Object, "cluster.local", "spec", "clusterDomain"); err != nil {
		t.Fatal(err)
	}
	h.update(rootShard)
	version := h.object(rootShardGVK, "railgrid-root").GetResourceVersion()

	h.reconcile(p)
	rootShard = h.object(rootShardGVK, "railgrid-root")
	if replicas, _, _ := unstructured.NestedInt64(rootShard.Object, "spec", "replicas"); replicas != 3 {
		t.Errorf("replicas = %d: a field the operator does not set was dropped", replicas)
	}
	if rootShard.GetResourceVersion() != version {
		t.Error("the RootShard was written though nothing the operator sets changed")
	}

	// What it does set follows the Platform, a removal included.
	p.Status.Identity.CASecretRef = nil
	p.Status.Identity.IssuerURL = "https://login.example.com"
	h.reconcile(p)
	rootShard = h.object(rootShardGVK, "railgrid-root")
	oidc, _, _ := unstructured.NestedMap(rootShard.Object, "spec", "auth", "oidc")
	if oidc["issuerURL"] != "https://login.example.com" || oidc["caFileRef"] != nil {
		t.Errorf("oidc after the issuer changed = %v", oidc)
	}
}

func TestOperatorPollsWhenItDoesNotWatch(t *testing.T) {
	h := newHarness(t, kcpKinds)
	// kcp-operator was installed after this process started.
	h.sub.watchesOperatorKinds = false
	p := newPlatform(viaOperator(1))
	p.Spec.Gateway = operatorv1alpha1.PlatformGateway{ManageRoutes: ptr.To(false)}

	result := h.reconcile(p)
	assertNotReady(t, result, ReasonKCPNotAvailable)
	if result.RequeueAfter == 0 {
		t.Error("an object that is not watched is waited for without a requeue")
	}
}

func TestOperatorSurplusShards(t *testing.T) {
	h := newHarness(t, kcpKinds)
	p := newPlatform(viaOperator(3))
	p.Spec.Gateway = operatorv1alpha1.PlatformGateway{ManageRoutes: ptr.To(false)}
	h.reconcile(p)
	for gvk, names := range map[schema.GroupVersionKind][]string{
		rootShardGVK: {"railgrid-root"}, shardGVK: {"railgrid-shard-1", "railgrid-shard-2"}, frontProxyGVK: {"railgrid-kcp"},
	} {
		for _, objName := range names {
			h.markAvailable(gvk, objName)
		}
	}
	h.create(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-kcp-admin-source"},
		Data:       map[string][]byte{"kubeconfig": operatorKubeconfig(t)},
	})
	assertReady(t, h.reconcile(p))

	// Fewer shards: the ones beyond the count hold workspaces.
	p.Spec.KCP.Operator.Shards = 2
	result := h.reconcile(p)
	assertReady(t, result)
	if !strings.Contains(result.Message, "railgrid-shard-2") || strings.Contains(result.Message, "railgrid-shard-1") {
		t.Errorf("message = %q", result.Message)
	}
	if !h.exists("railgrid-shard-2", newObject(shardGVK, namespace, "railgrid-shard-2")) {
		t.Error("a Shard was deleted")
	}
}

func TestModeChangeIsRefused(t *testing.T) {
	owned := func(obj client.Object) client.Object {
		obj.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: operatorv1alpha1.SchemeGroupVersion.String(), Kind: "Platform", Name: name, UID: "platform-uid", Controller: ptr.To(true),
		}})
		return obj
	}
	marked := func(mode string) client.Object {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: adminSecret, Annotations: map[string]string{ModeAnnotation: mode}}}
	}
	hubStatefulSet := owned(&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: hubService}})
	rootShard := owned(newObject(rootShardGVK, namespace, "railgrid-root"))
	userSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "my-kcp"},
		Data:       map[string][]byte{"admin.kubeconfig": kubeconfig(t, "https://kcp.example.net", nil)},
	}

	for _, tc := range []struct {
		name     string
		spec     operatorv1alpha1.PlatformKCP
		existing []client.Object
		was      string
		evidence string
	}{
		{"embedded to operator, by the record", viaOperator(1), []client.Object{marked("embedded")}, "embedded", ModeAnnotation},
		{"embedded to external, by the record", external(), []client.Object{marked("embedded"), userSecret}, "embedded", ModeAnnotation},
		{"operator to embedded, by the record", embedded(), []client.Object{marked("operator")}, "operator", ModeAnnotation},
		{"external to operator, by the record", viaOperator(1), []client.Object{marked("external")}, "external", ModeAnnotation},
		{"embedded to operator, by the hub's volume", viaOperator(1), []client.Object{hubStatefulSet}, "embedded", "StatefulSet railgrid-hub"},
		{"embedded to external, by the hub's volume", external(), []client.Object{hubStatefulSet, userSecret}, "embedded", "StatefulSet railgrid-hub"},
		{"operator to embedded, by the RootShard", embedded(), []client.Object{rootShard}, "operator", "RootShard railgrid-root"},
		{"operator to external, by the RootShard", external(), []client.Object{rootShard, userSecret}, "operator", "RootShard railgrid-root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := make([]client.Object, 0, len(tc.existing))
			for _, obj := range tc.existing {
				objs = append(objs, obj.DeepCopyObject().(client.Object))
			}
			h := newHarness(t, append(gatewayKinds, kcpKinds...), objs...)
			p := newPlatform(tc.spec)
			p.Status.KCP = &operatorv1alpha1.PlatformKCPStatus{InternalURL: "https://the-old-kcp"}

			assertNotReady(t, h.reconcile(p), ReasonModeChanged, "already has "+tc.was+" kcp", tc.evidence, "back to "+tc.was)

			// Nothing of a second kcp, and the old one's address stays.
			if p.Status.KCP.InternalURL != "https://the-old-kcp" {
				t.Errorf("status.kcp was rewritten: %+v", p.Status.KCP)
			}
			if tc.was != "operator" && h.exists("railgrid-root", newObject(rootShardGVK, namespace, "railgrid-root")) {
				t.Error("a RootShard was created")
			}
			h.assertNoRoute()
			var secret corev1.Secret
			if h.exists(adminSecret, &secret) && (len(secret.Data) != 0 || (secret.Annotations[ModeAnnotation] != "" && secret.Annotations[ModeAnnotation] != tc.was)) {
				t.Errorf("the admin Secret was written: %v", secret.Annotations)
			}
		})
	}

	// The same objects are no obstacle to the mode they belong to, nor is
	// a hub StatefulSet somebody else owns.
	h := newHarness(t, gatewayKinds, marked("embedded"), hubStatefulSet.DeepCopyObject().(client.Object))
	assertReady(t, h.reconcile(newPlatform(embedded())))

	h = newHarness(t, append(gatewayKinds, kcpKinds...), &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: hubService}})
	assertNotReady(t, h.reconcile(newPlatform(viaOperator(1))), ReasonKCPNotAvailable)
}

// TestHubPathPrefixes keeps hubPathPrefixes equal to what package hub
// renders: the PathPrefix constants of the virtual workspaces in its
// virtualWorkspacePrefixes, and the other *PathPrefix constants it lists. Importing either would link kcp's server into
// the operator, so the source is read instead.
func TestHubPathPrefixes(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	fset := token.NewFileSet()

	mappings, err := parser.ParseFile(fset, filepath.Join(root, "pkg", "hub", "mappings.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	imports := map[string]string{}
	for _, imp := range mappings.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		imports[filepath.Base(path)] = path
	}
	type constant struct{ pkg, name string }
	var packages []constant
	ast.Inspect(mappings, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || spec.Names[0].Name != "virtualWorkspacePrefixes" {
			return true
		}
		ast.Inspect(spec, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && strings.HasSuffix(sel.Sel.Name, "PathPrefix") {
				packages = append(packages, constant{imports[sel.X.(*ast.Ident).Name], sel.Sel.Name})
			}
			return true
		})
		return false
	})
	if len(packages) == 0 {
		t.Fatal("pkg/hub/mappings.go no longer lists virtualWorkspacePrefixes as PathPrefix constants: update this test and hubPathPrefixes")
	}

	var want []string
	for _, c := range packages {
		dir := filepath.Join(root, strings.TrimPrefix(c.pkg, "github.com/railgrid/railgrid/"))
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				spec, ok := n.(*ast.ValueSpec)
				if !ok {
					return true
				}
				for i, ident := range spec.Names {
					if ident.Name != c.name || i >= len(spec.Values) {
						continue
					}
					if lit, ok := spec.Values[i].(*ast.BasicLit); ok {
						value, _ := strconv.Unquote(lit.Value)
						want = append(want, value)
						found = true
					}
				}
				return true
			})
		}
		if !found {
			t.Fatalf("no %s string constant in %s", c.name, dir)
		}
	}

	got := append([]string(nil), hubPathPrefixes...)
	sort.Strings(got)
	sort.Strings(want)
	if !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("hubPathPrefixes = %v, and package hub forwards %v", got, want)
	}
}

func TestPlatformName(t *testing.T) {
	p := &operatorv1alpha1.Platform{ObjectMeta: metav1.ObjectMeta{Name: strings.Repeat("a", 60)}}
	long := resources.KCPHubMappingsConfigMapName(p)
	if len(long) != 63 || long == resources.KCPServerCAConfigMapName(p) || long != resources.KCPHubMappingsConfigMapName(p) {
		t.Errorf("a long name is not cut to a distinct, stable DNS label: %q", long)
	}
	// The names kcp-operator derives from fit for the longest Platform
	// name the operator mode takes.
	p.Name = strings.Repeat("a", maxOperatorPlatformNameLength)
	for what, derived := range map[string]string{
		"front proxy Service":     resources.KCPFrontProxyServiceName(p),
		"shard Service":           resources.KCPShardName(p, 15) + "-shard-kcp",
		"request header CA name":  resources.KCPRootShardName(p) + "-requestheader-client-ca",
		"source kubeconfig":       resources.KCPSourceKubeconfigSecretName(p),
		"kubeconfig certificate":  "kubeconfig-cert-" + resources.KCPKubeconfigName(p),
		"front proxy certificate": resources.KCPRootShardName(p) + "-" + resources.KCPFrontProxyName(p) + "-requestheader",
	} {
		limit := 63
		if strings.Contains(what, "certificate") {
			limit = 253
		}
		if strings.Contains(what, "CA name") {
			limit = 64
		}
		if len(derived) > limit {
			t.Errorf("%s %q has %d characters, more than %d", what, derived, len(derived), limit)
		}
	}
}

// TestRouteIsTakenAwayWhenRoutesStopBeingManaged checks that turning
// spec.gateway.manageRoutes off removes the route and the policy an earlier
// pass made, and nothing of anybody else's.
func TestRouteIsTakenAwayWhenRoutesStopBeingManaged(t *testing.T) {
	h := newHarness(t, gatewayKinds)
	p := newPlatform(embedded())
	assertReady(t, h.reconcile(p))
	h.assertRoute(hubService, 6443, hubHost, "railgrid-internal-ca-bundle")

	// The managed Dex's route is the identity sub-reconciler's, and one of
	// the administrator's own is theirs.
	for _, other := range []string{"railgrid-dex", "theirs"} {
		route := newObject(resources.HTTPRouteGVK, namespace, other)
		if other == "railgrid-dex" {
			if err := resources.SetOwner(p, route, h.client.Scheme()); err != nil {
				t.Fatal(err)
			}
		}
		h.create(route)
	}

	p.Spec.Gateway.ManageRoutes = ptr.To(false)
	assertReady(t, h.reconcile(p))
	h.assertNoRoute()
	for _, other := range []string{"railgrid-dex", "theirs"} {
		if !h.exists(other, newObject(resources.HTTPRouteGVK, namespace, other)) {
			t.Errorf("HTTPRoute %s is not this sub-reconciler's and was deleted", other)
		}
	}
}

// TestOperatorRouteIsTakenAwayWhenRoutesStopBeingManaged is the same with
// kcp-operator's kcp: its route and policy go when manageRoutes is turned off.
func TestOperatorRouteIsTakenAwayWhenRoutesStopBeingManaged(t *testing.T) {
	h := newHarness(t, append(gatewayKinds, kcpKinds...))
	p := newPlatform(viaOperator(1))
	h.reconcile(p)
	h.markAvailable(rootShardGVK, "railgrid-root")
	h.markAvailable(frontProxyGVK, "railgrid-kcp")
	h.create(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "railgrid-kcp-admin-source"},
		Data:       map[string][]byte{"kubeconfig": operatorKubeconfig(t)},
	})
	assertReady(t, h.reconcile(p))
	h.assertRoute(proxyService, 443, proxyHost, "railgrid-kcp-server-ca")

	p.Spec.Gateway.ManageRoutes = ptr.To(false)
	assertReady(t, h.reconcile(p))
	h.assertNoRoute()
}

// TestExternalHubURL checks spec.kcp.external.hubURL: the mappings published
// for the administrator's kcp name it as their backend, the same address the
// hub sub-reconciler starts the hub with.
func TestExternalHubURL(t *testing.T) {
	source := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "my-kcp"},
		Data:       map[string][]byte{"admin.kubeconfig": kubeconfig(t, "https://kcp.example.net:6443/clusters/root", nil)},
	}
	h := newHarness(t, gatewayKinds, source)
	p := newPlatform(external())
	p.Spec.KCP.External.HubURL = "https://hub.example.com:8443"

	result := h.reconcile(p)
	assertReady(t, result)
	if !strings.Contains(result.Message, "https://hub.example.com:8443") {
		t.Errorf("message %q does not name the hub's address", result.Message)
	}
	var configMap corev1.ConfigMap
	h.get("railgrid-kcp-hub-mappings", &configMap)
	mappings := configMap.Data[MappingsKey]
	if strings.Count(mappings, "backend: https://hub.example.com:8443\n") != len(hubPathPrefixes) || strings.Contains(mappings, hubHost) {
		t.Errorf("mappings do not all name spec.kcp.external.hubURL:\n%s", mappings)
	}
	if got := resources.HubBackendURL(p); got != "https://hub.example.com:8443" {
		t.Errorf("the hub is started with --backend-url=%s", got)
	}
}

// TestOperatorIssuerAndImage checks spec.kcp.operator.certificates.issuerRef
// and spec.images["kcp"].
func TestOperatorIssuerAndImage(t *testing.T) {
	h := newHarness(t, append(gatewayKinds, kcpKinds...))
	p := newPlatform(viaOperator(2))
	p.Spec.KCP.Operator.Certificates = &operatorv1alpha1.KCPCertificates{
		IssuerRef: &operatorv1alpha1.KCPIssuerReference{Kind: "ClusterIssuer", Name: "corporate-ca"},
	}
	p.Spec.Images = map[string]string{resources.ComponentKCP: "registry.example.com:5000/kcp-dev/kcp:v0.31.0"}
	h.reconcile(p)

	if h.exists("railgrid-kcp-selfsigned", newObject(issuerGVK, namespace, "railgrid-kcp-selfsigned")) {
		t.Error("a self-signed Issuer was made although the spec names one")
	}
	issuer, _, _ := unstructured.NestedMap(h.object(rootShardGVK, "railgrid-root").Object, "spec", "certificates", "issuerRef")
	if want := map[string]any{"group": "cert-manager.io", "kind": "ClusterIssuer", "name": "corporate-ca"}; !equality.Semantic.DeepEqual(issuer, want) {
		t.Errorf("RootShard issuerRef = %v, want %v", issuer, want)
	}
	wantImage := map[string]any{"repository": "registry.example.com:5000/kcp-dev/kcp", "tag": "v0.31.0"}
	for gvk, objName := range map[schema.GroupVersionKind]string{rootShardGVK: "railgrid-root", shardGVK: "railgrid-shard-1", frontProxyGVK: "railgrid-kcp"} {
		image, _, _ := unstructured.NestedMap(h.object(gvk, objName).Object, "spec", "image")
		if !equality.Semantic.DeepEqual(image, wantImage) {
			t.Errorf("%s %s image = %v, want %v", gvk.Kind, objName, image, wantImage)
		}
	}

	// Without the override the image is the fork build the hub embeds,
	// which has the flags the shards are started with; kcp-operator's own
	// choice would not. Without an issuer the self-signed one is made.
	p.Spec.Images = nil
	p.Spec.KCP.Operator.Certificates = nil
	h.reconcile(p)
	wantImage = map[string]any{"repository": resources.DefaultKCPImageRepository, "tag": resources.DefaultKCPImageTag}
	for gvk, objName := range map[schema.GroupVersionKind]string{rootShardGVK: "railgrid-root", shardGVK: "railgrid-shard-1", frontProxyGVK: "railgrid-kcp"} {
		image, _, _ := unstructured.NestedMap(h.object(gvk, objName).Object, "spec", "image")
		if !equality.Semantic.DeepEqual(image, wantImage) {
			t.Errorf("%s %s image = %v, want the default %v", gvk.Kind, objName, image, wantImage)
		}
	}
	issuer, _, _ = unstructured.NestedMap(h.object(rootShardGVK, "railgrid-root").Object, "spec", "certificates", "issuerRef")
	if issuer["name"] != "railgrid-kcp-selfsigned" || issuer["kind"] != "Issuer" {
		t.Errorf("RootShard issuerRef = %v, want the self-signed Issuer", issuer)
	}
	assertSpec(t, h.object(issuerGVK, "railgrid-kcp-selfsigned"), map[string]any{"selfSigned": map[string]any{}})

	// An image kcp-operator cannot be given is refused before anything is
	// changed.
	p.Spec.Images = map[string]string{resources.ComponentKCP: "ghcr.io/kcp-dev/kcp@sha256:abc"}
	assertNotReady(t, h.reconcile(p), ReasonKCPImageInvalid, "digest")
}

// TestOIDCSettingsAreTheHubs pins the claims and prefixes every kcp of a
// Platform is given against the ones the hub gives an embedded kcp
// (pkg/hub/kcp/embedded.go, which cannot be imported here): the hub derives a
// user's kcp identity from them, so a kcp with others would know every user
// under another name.
func TestOIDCSettingsAreTheHubs(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "hub", "kcp", "embedded.go"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	for setting, value := range map[string]string{
		"UsernameClaim":  oidcUsernameClaim,
		"UsernamePrefix": oidcUsernamePrefix,
		"GroupsClaim":    oidcGroupsClaim,
		"GroupsPrefix":   oidcGroupsPrefix,
	} {
		if want := fmt.Sprintf("oidcOpts.%s = %q", setting, value); !strings.Contains(source, want) {
			t.Errorf("the hub's embedded kcp no longer defaults %s to %q: pkg/hub/kcp/embedded.go has no %s", setting, value, want)
		}
	}

	// The same four reach kcp-operator's kcp and an external one.
	p := newPlatform(viaOperator(1))
	oidc := authSpec(p)["oidc"].(map[string]any)
	if oidc["usernameClaim"] != oidcUsernameClaim || oidc["usernamePrefix"] != oidcUsernamePrefix ||
		oidc["groupsClaim"] != oidcGroupsClaim || oidc["groupsPrefix"] != oidcGroupsPrefix {
		t.Errorf("kcp-operator's OIDC block: %v", oidc)
	}
	flags := strings.Join(externalKCPFlags(p), "\n")
	for _, want := range []string{
		"--oidc-username-claim=" + oidcUsernameClaim, "--oidc-username-prefix=" + oidcUsernamePrefix,
		"--oidc-groups-claim=" + oidcGroupsClaim, "--oidc-groups-prefix=" + oidcGroupsPrefix,
	} {
		if !strings.Contains(flags, want) {
			t.Errorf("an external kcp's flags have no %s:\n%s", want, flags)
		}
	}
}
