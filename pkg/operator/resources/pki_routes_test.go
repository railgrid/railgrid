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
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

func pkiScheme(t *testing.T) *runtime.Scheme {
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

// gatewayClient is a fake client whose RESTMapper serves the given Gateway
// API kinds.
func gatewayClient(t *testing.T, platform *operatorv1alpha1.Platform, served ...schema.GroupVersionKind) (client.Client, *runtime.Scheme) {
	t.Helper()
	scheme := pkiScheme(t)
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(operatorv1alpha1.SchemeGroupVersion.WithKind("Platform"), meta.RESTScopeNamespace)
	for _, gvk := range served {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(platform).Build(), scheme
}

// compare returns what differs between two unstructured values, as JSON, or
// nothing when they are equal.
func compare(want, got any) string {
	if reflect.DeepEqual(want, got) {
		return ""
	}
	w, _ := json.MarshalIndent(want, "", "  ")
	g, _ := json.MarshalIndent(got, "", "  ")
	return "want " + string(w) + "\ngot " + string(g)
}

func controlledBy(obj metav1.Object, platform *operatorv1alpha1.Platform) bool {
	owner := metav1.GetControllerOf(obj)
	return owner != nil && owner.Kind == "Platform" && owner.Name == platform.Name && owner.UID == platform.UID
}

func getSecret(t *testing.T, c client.Client, platform *operatorv1alpha1.Platform, name string) *corev1.Secret {
	t.Helper()
	secret := &corev1.Secret{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: platform.Namespace, Name: name}, secret); err != nil {
		t.Fatal(err)
	}
	return secret
}

func TestCAIsCreatedOnce(t *testing.T) {
	ctx, platform, scheme := context.Background(), testPlatform(), pkiScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).Build()
	pki := PKI{Client: c, APIReader: c, Scheme: scheme}

	if _, err := CABundle(ctx, c, platform); !apierrors.IsNotFound(err) {
		t.Fatalf("CABundle before the CA exists: got %v, want NotFound", err)
	}

	first, err := pki.EnsureCA(ctx, platform)
	if err != nil {
		t.Fatal(err)
	}
	secret := getSecret(t, c, platform, InternalCASecretName(platform))
	if secret.Type != corev1.SecretTypeTLS {
		t.Errorf("CA Secret type: %s", secret.Type)
	}
	if !controlledBy(secret, platform) {
		t.Errorf("CA Secret is not controlled by the Platform: %v", secret.OwnerReferences)
	}
	if !bytes.Equal(secret.Data[CACertKey], first) || !bytes.Equal(secret.Data[TLSCertKey], first) || len(secret.Data[TLSKeyKey]) == 0 {
		t.Errorf("CA Secret does not hold the certificate under %s and %s with a key", TLSCertKey, CACertKey)
	}
	cert, err := parseCertificate(first)
	if err != nil {
		t.Fatal(err)
	}
	if !cert.IsCA || cert.NotAfter.Sub(cert.NotBefore) != caLifetime {
		t.Errorf("CA: IsCA=%v lifetime=%s", cert.IsCA, cert.NotAfter.Sub(cert.NotBefore))
	}

	// Every later call, through whichever entry point, sees the same CA.
	second, err := pki.EnsureCA(ctx, platform)
	if err != nil {
		t.Fatal(err)
	}
	published, err := pki.EnsureCAConfigMap(ctx, platform)
	if err != nil {
		t.Fatal(err)
	}
	read, err := CABundle(ctx, c, platform)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pki.EnsureServingCert(ctx, platform, ServingCertRequest{SecretName: HubServingCertSecretName(platform), Component: ComponentHub, DNSNames: []string{"hub"}}); err != nil {
		t.Fatal(err)
	}
	after := getSecret(t, c, platform, InternalCASecretName(platform))
	for name, got := range map[string][]byte{"second EnsureCA": second, "EnsureCAConfigMap": published, "CABundle": read, "Secret after": after.Data[TLSCertKey]} {
		if !bytes.Equal(got, first) {
			t.Errorf("%s: the CA changed", name)
		}
	}
	if after.ResourceVersion != secret.ResourceVersion {
		t.Errorf("CA Secret was written again: resourceVersion %s -> %s", secret.ResourceVersion, after.ResourceVersion)
	}

	configMap := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: platform.Namespace, Name: InternalCAConfigMapName(platform)}, configMap); err != nil {
		t.Fatal(err)
	}
	if configMap.Data[CACertKey] != string(first) {
		t.Errorf("CA ConfigMap does not hold the CA under %s", CACertKey)
	}
	if !controlledBy(configMap, platform) {
		t.Errorf("CA ConfigMap is not controlled by the Platform: %v", configMap.OwnerReferences)
	}
}

// A cache that does not have the CA yet must not lead to a second one.
func TestCAIsReadFromTheAPIServerWhenTheCacheLags(t *testing.T) {
	ctx, platform, scheme := context.Background(), testPlatform(), pkiScheme(t)
	live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).Build()
	first, err := PKI{Client: live, Scheme: scheme}.EnsureCA(ctx, platform)
	if err != nil {
		t.Fatal(err)
	}

	stale := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).Build()
	got, err := PKI{Client: stale, APIReader: live, Scheme: scheme}.EnsureCA(ctx, platform)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, first) {
		t.Error("a second CA was made although the API server had one")
	}
}

func TestCAThatCannotBeReadIsNotReplaced(t *testing.T) {
	ctx, platform, scheme := context.Background(), testPlatform(), pkiScheme(t)
	broken := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: platform.Namespace, Name: InternalCASecretName(platform)},
		Data:       map[string][]byte{TLSCertKey: []byte("not a certificate")},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform, broken).Build()
	if _, err := (PKI{Client: c, Scheme: scheme}).EnsureCA(ctx, platform); err == nil {
		t.Fatal("want an error for a CA Secret that cannot be read")
	}
	if got := getSecret(t, c, platform, broken.Name); string(got.Data[TLSCertKey]) != "not a certificate" {
		t.Error("the CA Secret was overwritten")
	}
}

func TestServingCert(t *testing.T) {
	ctx, platform, scheme := context.Background(), testPlatform(), pkiScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).Build()
	pki := PKI{Client: c, APIReader: c, Scheme: scheme}

	start := time.Now()
	now = func() time.Time { return start }
	t.Cleanup(func() { now = time.Now })

	name := HubServingCertSecretName(platform)
	dnsNames := ServiceDNSNames(HubServiceName(platform), platform.Namespace)
	req := ServingCertRequest{SecretName: name, Component: ComponentHub, DNSNames: dnsNames, IPs: []net.IP{net.ParseIP("10.0.0.1")}}

	issued, err := pki.EnsureServingCert(ctx, platform, req)
	if err != nil {
		t.Fatal(err)
	}
	secret := getSecret(t, c, platform, name)
	if secret.Type != corev1.SecretTypeTLS || !controlledBy(secret, platform) {
		t.Errorf("serving Secret: type %s, owners %v", secret.Type, secret.OwnerReferences)
	}
	if secret.Labels[LabelComponent] != ComponentHub {
		t.Errorf("serving Secret labels: %v", secret.Labels)
	}
	if !bytes.Equal(secret.Data[CACertKey], issued.CABundle) {
		t.Errorf("%s is not the CA", CACertKey)
	}

	// The certificate verifies against the CA for every name asked for.
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(issued.CABundle) {
		t.Fatal("CA bundle is not PEM")
	}
	leaf, err := parseCertificate(secret.Data[TLSCertKey])
	if err != nil {
		t.Fatal(err)
	}
	for _, dnsName := range append(dnsNames, "10.0.0.1") {
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: dnsName, CurrentTime: start, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
			t.Errorf("verifying for %s: %v", dnsName, err)
		}
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "other.example.com", CurrentTime: start}); err == nil {
		t.Error("the certificate verifies for a name it was not issued for")
	}
	if got := leaf.NotAfter.Sub(leaf.NotBefore); got != servingCertLifetime {
		t.Errorf("lifetime: %s", got)
	}
	if want := leaf.NotBefore.Add(servingCertLifetime / 3 * 2); !issued.RenewAt.Equal(want) {
		t.Errorf("RenewAt: got %s, want %s", issued.RenewAt, want)
	}
	if _, err := parseKey(secret.Data[TLSKeyKey]); err != nil {
		t.Errorf("key: %v", err)
	}

	// Same names, in another order and case: nothing is written.
	reordered := req
	reordered.DNSNames = []string{dnsNames[3], dnsNames[2], "RAILGRID-HUB", dnsNames[1], dnsNames[0]}
	same, err := pki.EnsureServingCert(ctx, platform, reordered)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := getSecret(t, c, platform, name)
	if same.Hash != issued.Hash || unchanged.ResourceVersion != secret.ResourceVersion {
		t.Errorf("the certificate was issued again for the same names: hash %s -> %s, resourceVersion %s -> %s",
			issued.Hash, same.Hash, secret.ResourceVersion, unchanged.ResourceVersion)
	}

	// Just before renewal it stays, at renewal it is issued again.
	now = func() time.Time { return issued.RenewAt.Add(-time.Second) }
	if kept, err := pki.EnsureServingCert(ctx, platform, req); err != nil || kept.Hash != issued.Hash {
		t.Errorf("before RenewAt: hash changed=%v err=%v", kept != nil && kept.Hash != issued.Hash, err)
	}
	now = func() time.Time { return issued.RenewAt }
	renewed, err := pki.EnsureServingCert(ctx, platform, req)
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Hash == issued.Hash {
		t.Error("the certificate was not renewed at RenewAt")
	}
	if !renewed.RenewAt.After(issued.RenewAt) {
		t.Errorf("renewed RenewAt %s is not after %s", renewed.RenewAt, issued.RenewAt)
	}

	// A changed name issues it again, with the new name and the same CA.
	changed := req
	changed.DNSNames = append([]string{"hub.example.com"}, dnsNames...)
	reissued, err := pki.EnsureServingCert(ctx, platform, changed)
	if err != nil {
		t.Fatal(err)
	}
	if reissued.Hash == renewed.Hash {
		t.Error("the certificate was not issued again for a new name")
	}
	if !bytes.Equal(reissued.CABundle, issued.CABundle) {
		t.Error("the CA changed")
	}
	leaf, err = parseCertificate(getSecret(t, c, platform, name).Data[TLSCertKey])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "hub.example.com", CurrentTime: now()}); err != nil {
		t.Errorf("verifying for the new name: %v", err)
	}

	// A removed name does too.
	if narrowed, err := pki.EnsureServingCert(ctx, platform, req); err != nil || narrowed.Hash == reissued.Hash {
		t.Errorf("after removing a name: reissued=%v err=%v", narrowed != nil && narrowed.Hash != reissued.Hash, err)
	}

	if _, err := pki.EnsureServingCert(ctx, platform, ServingCertRequest{SecretName: "x"}); err == nil {
		t.Error("want an error for a certificate with no name")
	}
}

func TestServingCertOfAnotherCAIsReplaced(t *testing.T) {
	ctx, platform, scheme := context.Background(), testPlatform(), pkiScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).Build()
	pki := PKI{Client: c, Scheme: scheme}
	req := ServingCertRequest{SecretName: KCPServingCertSecretName(platform), Component: ComponentKCP, DNSNames: []string{"kcp"}}

	first, err := pki.EnsureServingCert(ctx, platform, req)
	if err != nil {
		t.Fatal(err)
	}
	// The administrator deletes the CA to have a new one.
	if err := c.Delete(ctx, getSecret(t, c, platform, InternalCASecretName(platform))); err != nil {
		t.Fatal(err)
	}
	second, err := pki.EnsureServingCert(ctx, platform, req)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first.CABundle, second.CABundle) || first.Hash == second.Hash {
		t.Error("the certificate of the deleted CA was kept")
	}
	secret := getSecret(t, c, platform, req.SecretName)
	if !bytes.Equal(secret.Data[CACertKey], second.CABundle) {
		t.Errorf("%s is not the new CA", CACertKey)
	}
}

func testGatewayPlatform() *operatorv1alpha1.Platform {
	platform := testPlatform()
	platform.Spec.Gateway.ParentRef = &operatorv1alpha1.GatewayParentReference{Name: "public", Namespace: "gateway-system", SectionName: "https"}
	return platform
}

func getUnstructured(t *testing.T, c client.Client, gvk schema.GroupVersionKind, namespace, name string) *unstructured.Unstructured {
	t.Helper()
	obj := newUnstructured(gvk, namespace, name)
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(obj), obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func TestClientCert(t *testing.T) {
	ctx, platform, scheme := context.Background(), testPlatform(), pkiScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(platform).Build()
	pki := PKI{Client: c, APIReader: c, Scheme: scheme}

	start := time.Now()
	now = func() time.Time { return start }
	t.Cleanup(func() { now = time.Now })

	name := KCPAddonClientCertSecretName(platform)
	req := ClientCertRequest{SecretName: name, Component: ComponentKCP, CommonName: KCPAddonClientName}
	issued, err := pki.EnsureClientCert(ctx, platform, req)
	if err != nil {
		t.Fatal(err)
	}
	secret := getSecret(t, c, platform, name)
	if secret.Type != corev1.SecretTypeTLS || !controlledBy(secret, platform) {
		t.Errorf("client Secret: type %s, owners %v", secret.Type, secret.OwnerReferences)
	}
	if !bytes.Equal(secret.Data[CACertKey], issued.CABundle) {
		t.Errorf("%s is not the CA", CACertKey)
	}

	// A client certificate for the name, of the CA, and nothing a server
	// could serve with.
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(issued.CABundle) {
		t.Fatal("CA bundle is not PEM")
	}
	leaf, err := parseCertificate(secret.Data[TLSCertKey])
	if err != nil {
		t.Fatal(err)
	}
	if leaf.Subject.CommonName != KCPAddonClientName {
		t.Errorf("common name %q, want %q", leaf.Subject.CommonName, KCPAddonClientName)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: start, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("verifying as a client certificate: %v", err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: start, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Error("the client certificate verifies as a serving certificate")
	}
	if key, err := parseKey(secret.Data[TLSKeyKey]); err != nil || !key.PublicKey.Equal(leaf.PublicKey) {
		t.Errorf("key: %v", err)
	}

	// Asked again: nothing is written.
	same, err := pki.EnsureClientCert(ctx, platform, req)
	if err != nil {
		t.Fatal(err)
	}
	if same.Hash != issued.Hash || !bytes.Equal(getSecret(t, c, platform, name).Data[TLSCertKey], secret.Data[TLSCertKey]) {
		t.Error("an unchanged request issued the certificate again")
	}

	// Another name is another certificate.
	renamed := req
	renamed.CommonName = "someone-else"
	other, err := pki.EnsureClientCert(ctx, platform, renamed)
	if err != nil {
		t.Fatal(err)
	}
	if other.Hash == issued.Hash {
		t.Error("a changed common name kept the certificate")
	}
	if leaf, err := parseCertificate(getSecret(t, c, platform, name).Data[TLSCertKey]); err != nil || leaf.Subject.CommonName != "someone-else" {
		t.Errorf("common name after the change: %v, %v", leaf, err)
	}
}

func TestEnsureHTTPRoute(t *testing.T) {
	ctx, platform := context.Background(), testGatewayPlatform()
	c, scheme := gatewayClient(t, platform, HTTPRouteGVK)

	route := HTTPRoute{
		Name:      RouteName(platform, ComponentKCP),
		Component: ComponentKCP,
		Hostnames: []string{"console.example.com"},
		Rules: []HTTPRouteRule{
			{PathPrefix: "/clusters", ServiceName: "railgrid-hub", Port: 6443},
			{ServiceName: "railgrid-hub", Port: 8443},
		},
		DisableTimeouts: true,
	}
	if err := EnsureHTTPRoute(ctx, c, scheme, platform, platform, route); err != nil {
		t.Fatal(err)
	}
	got := getUnstructured(t, c, HTTPRouteGVK, platform.Namespace, route.Name)
	if !controlledBy(got, platform) {
		t.Errorf("owners: %v", got.GetOwnerReferences())
	}
	if got.GetLabels()[LabelPlatform] != platform.Name || got.GetLabels()[LabelComponent] != ComponentKCP {
		t.Errorf("labels: %v", got.GetLabels())
	}

	timeouts := map[string]any{"request": "0s", "backendRequest": "0s"}
	want := map[string]any{
		"parentRefs": []any{map[string]any{
			"group": GatewayGroup, "kind": "Gateway", "name": "public", "namespace": "gateway-system", "sectionName": "https",
		}},
		"hostnames": []any{"console.example.com"},
		"rules": []any{
			map[string]any{
				"matches":     []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/clusters"}}},
				"backendRefs": []any{map[string]any{"group": "", "kind": "Service", "name": "railgrid-hub", "port": int64(6443), "weight": int64(1)}},
				"timeouts":    timeouts,
			},
			map[string]any{
				"matches":     []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/"}}},
				"backendRefs": []any{map[string]any{"group": "", "kind": "Service", "name": "railgrid-hub", "port": int64(8443), "weight": int64(1)}},
				"timeouts":    timeouts,
			},
		},
	}
	if diff := compare(want, got.Object["spec"]); diff != "" {
		t.Errorf("spec:\n%s", diff)
	}

	// The same route again writes nothing.
	if err := EnsureHTTPRoute(ctx, c, scheme, platform, platform, route); err != nil {
		t.Fatal(err)
	}
	again := getUnstructured(t, c, HTTPRouteGVK, platform.Namespace, route.Name)
	if again.GetResourceVersion() != got.GetResourceVersion() {
		t.Errorf("an unchanged route was updated: resourceVersion %s -> %s", got.GetResourceVersion(), again.GetResourceVersion())
	}

	// A changed one is updated in place: no timeouts, no listener, the
	// Platform's own namespace for the Gateway.
	platform.Spec.Gateway.ParentRef = &operatorv1alpha1.GatewayParentReference{Name: "public"}
	route.DisableTimeouts = false
	route.Hostnames = []string{"console.example.com", "alt.example.com"}
	if err := EnsureHTTPRoute(ctx, c, scheme, platform, platform, route); err != nil {
		t.Fatal(err)
	}
	updated := getUnstructured(t, c, HTTPRouteGVK, platform.Namespace, route.Name)
	if updated.GetResourceVersion() == got.GetResourceVersion() {
		t.Error("a changed route was not updated")
	}
	parents, _, _ := unstructured.NestedSlice(updated.Object, "spec", "parentRefs")
	if diff := compare([]any{map[string]any{"group": GatewayGroup, "kind": "Gateway", "name": "public", "namespace": platform.Namespace}}, parents); diff != "" {
		t.Errorf("parentRefs:\n%s", diff)
	}
	rules, _, _ := unstructured.NestedSlice(updated.Object, "spec", "rules")
	for i, rule := range rules {
		if _, has := rule.(map[string]any)["timeouts"]; has {
			t.Errorf("rule %d still has timeouts", i)
		}
	}
	hostnames, _, _ := unstructured.NestedStringSlice(updated.Object, "spec", "hostnames")
	if len(hostnames) != 2 {
		t.Errorf("hostnames: %v", hostnames)
	}

	platform.Spec.Gateway.ParentRef = nil
	if err := EnsureHTTPRoute(ctx, c, scheme, platform, platform, route); err == nil {
		t.Error("want an error without a parentRef")
	}
}

func TestEnsureHTTPRouteWithoutGatewayAPI(t *testing.T) {
	platform := testGatewayPlatform()
	c, scheme := gatewayClient(t, platform)
	err := EnsureHTTPRoute(context.Background(), c, scheme, platform, platform, HTTPRoute{
		Name: RouteName(platform, ComponentHub), Component: ComponentHub, Rules: []HTTPRouteRule{{ServiceName: "railgrid-hub", Port: 8443}},
	})
	if !errors.Is(err, ErrGatewayKindNotServed) {
		t.Errorf("got %v, want ErrGatewayKindNotServed", err)
	}
}

func TestEnsureBackendTLSPolicy(t *testing.T) {
	for name, tc := range map[string]struct {
		served []schema.GroupVersionKind
		want   schema.GroupVersionKind
	}{
		"v1 when it is served":       {[]schema.GroupVersionKind{BackendTLSPolicyGVK, BackendTLSPolicyV1Alpha3GVK}, BackendTLSPolicyGVK},
		"v1 alone":                   {[]schema.GroupVersionKind{BackendTLSPolicyGVK}, BackendTLSPolicyGVK},
		"v1alpha3 on an old cluster": {[]schema.GroupVersionKind{HTTPRouteGVK, BackendTLSPolicyV1Alpha3GVK}, BackendTLSPolicyV1Alpha3GVK},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, platform := context.Background(), testGatewayPlatform()
			c, scheme := gatewayClient(t, platform, tc.served...)

			if gvk, err := ServedBackendTLSPolicyGVK(c.RESTMapper()); err != nil || gvk != tc.want {
				t.Fatalf("ServedBackendTLSPolicyGVK: got %v, %v, want %v", gvk, err, tc.want)
			}
			policy := BackendTLSPolicy{
				Name:        RouteName(platform, ComponentKCP),
				Component:   ComponentKCP,
				ServiceName: "railgrid-hub",
				Hostname:    "railgrid-hub.railgrid-system.svc",
			}
			if err := EnsureBackendTLSPolicy(ctx, c, scheme, platform, policy); err != nil {
				t.Fatal(err)
			}
			got := getUnstructured(t, c, tc.want, platform.Namespace, policy.Name)
			if got.GetAPIVersion() != tc.want.GroupVersion().String() {
				t.Errorf("apiVersion: %s", got.GetAPIVersion())
			}
			if !controlledBy(got, platform) {
				t.Errorf("owners: %v", got.GetOwnerReferences())
			}
			want := map[string]any{
				"targetRefs": []any{map[string]any{"group": "", "kind": "Service", "name": "railgrid-hub"}},
				"validation": map[string]any{
					"caCertificateRefs": []any{map[string]any{"group": "", "kind": "ConfigMap", "name": InternalCAConfigMapName(platform)}},
					"hostname":          "railgrid-hub.railgrid-system.svc",
				},
			}
			if diff := compare(want, got.Object["spec"]); diff != "" {
				t.Errorf("spec:\n%s", diff)
			}

			if err := EnsureBackendTLSPolicy(ctx, c, scheme, platform, policy); err != nil {
				t.Fatal(err)
			}
			again := getUnstructured(t, c, tc.want, platform.Namespace, policy.Name)
			if again.GetResourceVersion() != got.GetResourceVersion() {
				t.Error("an unchanged policy was updated")
			}
		})
	}

	t.Run("not served", func(t *testing.T) {
		platform := testGatewayPlatform()
		c, scheme := gatewayClient(t, platform, HTTPRouteGVK)
		err := EnsureBackendTLSPolicy(context.Background(), c, scheme, platform, BackendTLSPolicy{Name: "x", ServiceName: "y", Hostname: "z"})
		if !errors.Is(err, ErrGatewayKindNotServed) {
			t.Errorf("got %v, want ErrGatewayKindNotServed", err)
		}
		if route, policy := GatewayKindsServed(c.RESTMapper()); !route || policy {
			t.Errorf("GatewayKindsServed: route=%v policy=%v, want true, false", route, policy)
		}
	})
}

func TestGatewayKindsServed(t *testing.T) {
	platform := testGatewayPlatform()
	for name, tc := range map[string]struct {
		served        []schema.GroupVersionKind
		route, policy bool
	}{
		"nothing":       {nil, false, false},
		"routes only":   {[]schema.GroupVersionKind{HTTPRouteGVK}, true, false},
		"both":          {[]schema.GroupVersionKind{HTTPRouteGVK, BackendTLSPolicyGVK}, true, true},
		"old policy":    {[]schema.GroupVersionKind{HTTPRouteGVK, BackendTLSPolicyV1Alpha3GVK}, true, true},
		"policy only":   {[]schema.GroupVersionKind{BackendTLSPolicyGVK}, false, true},
		"old route API": {[]schema.GroupVersionKind{HTTPRouteGVK.GroupKind().WithVersion("v1beta1")}, false, false},
	} {
		c, _ := gatewayClient(t, platform, tc.served...)
		if route, policy := GatewayKindsServed(c.RESTMapper()); route != tc.route || policy != tc.policy {
			t.Errorf("%s: got route=%v policy=%v, want %v, %v", name, route, policy, tc.route, tc.policy)
		}
	}
}

func TestRoutesManagedAndDeleteRoutes(t *testing.T) {
	ctx, platform := context.Background(), testGatewayPlatform()
	if !RoutesManaged(platform) {
		t.Error("routes are managed when manageRoutes is unset")
	}
	platform.Spec.Gateway.ManageRoutes = ptr.To(true)
	if !RoutesManaged(platform) {
		t.Error("routes are managed when manageRoutes is true")
	}

	c, scheme := gatewayClient(t, platform, HTTPRouteGVK, BackendTLSPolicyV1Alpha3GVK)
	for _, component := range []string{ComponentHub, ComponentDex} {
		if err := EnsureHTTPRoute(ctx, c, scheme, platform, platform, HTTPRoute{
			Name: RouteName(platform, component), Component: component, Rules: []HTTPRouteRule{{ServiceName: "svc", Port: 80}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureBackendTLSPolicy(ctx, c, scheme, platform, BackendTLSPolicy{
		Name: RouteName(platform, ComponentHub), Component: ComponentHub, ServiceName: "svc", Hostname: "svc",
	}); err != nil {
		t.Fatal(err)
	}
	// The administrator's own route, with the operator's labels copied onto
	// it, is not the operator's to delete.
	foreign := newUnstructured(HTTPRouteGVK, platform.Namespace, "theirs")
	foreign.SetLabels(Labels(platform, ComponentHub))
	if err := c.Create(ctx, foreign); err != nil {
		t.Fatal(err)
	}

	platform.Spec.Gateway.ManageRoutes = ptr.To(false)
	if RoutesManaged(platform) {
		t.Error("routes are not managed when manageRoutes is false")
	}
	if err := DeleteRoutes(ctx, c, platform); err != nil {
		t.Fatal(err)
	}
	routes := &unstructured.UnstructuredList{}
	routes.SetGroupVersionKind(HTTPRouteGVK.GroupVersion().WithKind("HTTPRouteList"))
	if err := c.List(ctx, routes, client.InNamespace(platform.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(routes.Items) != 1 || routes.Items[0].GetName() != "theirs" {
		t.Errorf("routes left: %d, want only the administrator's", len(routes.Items))
	}
	policies := &unstructured.UnstructuredList{}
	policies.SetGroupVersionKind(BackendTLSPolicyV1Alpha3GVK.GroupVersion().WithKind("BackendTLSPolicyList"))
	if err := c.List(ctx, policies, client.InNamespace(platform.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(policies.Items) != 0 {
		t.Errorf("policies left: %d", len(policies.Items))
	}

	// Nothing left, and no Gateway API at all: both are fine.
	if err := DeleteRoutes(ctx, c, platform); err != nil {
		t.Errorf("second DeleteRoutes: %v", err)
	}
	bare, _ := gatewayClient(t, platform)
	if err := DeleteRoutes(ctx, bare, platform); err != nil {
		t.Errorf("DeleteRoutes without Gateway API: %v", err)
	}
}

func TestPKINames(t *testing.T) {
	platform := testPlatform()
	for got, want := range map[string]string{
		InternalCASecretName(platform):     "railgrid-internal-ca",
		InternalCAConfigMapName(platform):  "railgrid-internal-ca-bundle",
		HubServingCertSecretName(platform): "railgrid-hub-tls",
		KCPServingCertSecretName(platform): "railgrid-kcp-tls",
		DexServingCertSecretName(platform): "railgrid-dex-tls",
		RouteName(platform, ComponentKCP):  "railgrid-kcp",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
