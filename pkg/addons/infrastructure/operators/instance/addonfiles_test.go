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

package instance

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
)

const addonHost = "shop-abc123.apps.example.com"

func testEndpointCA(t *testing.T) *AddonEndpointCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "add-on endpoints"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &AddonEndpointCA{Cert: cert, Key: key}
}

func runtimeData(t *testing.T, secret *unstructured.Unstructured, key string) []byte {
	t.Helper()
	data, _, _ := unstructured.NestedStringMap(secret.Object, "data")
	out, err := base64.StdEncoding.DecodeString(data[key])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A slot's Secret is copied whole beside the workload under the name the
// Template mounts, follows its source, and goes when the slot is emptied.
func TestSecretFileFollowsItsSlot(t *testing.T) {
	ctx := context.Background()
	rt := runtimeClient()
	c := ownController(rt)
	src := tenantSecret("greetings-server-kubeconfig", map[string]string{"kubeconfig": "apiVersion: v1"}, "")
	tenant := tenantClient(t, src)
	filled := ownInstanceObj(map[string]any{"values": map[string]any{
		infrav1alpha1.SecretFilesField: map[string]any{"kubeconfig": "greetings-server-kubeconfig"},
	}})

	cond, _, err := c.bridgeAddonFiles(ctx, tenant, ownTenant, filled, []string{"kubeconfig"}, "")
	if err != nil || cond != nil {
		t.Fatalf("bridgeAddonFiles() = %+v, %v", cond, err)
	}
	name := kro.SecretFileSecretName(ownInstance, "kubeconfig")
	copied := getRuntimeSecret(t, rt, name)
	if copied == nil {
		t.Fatalf("no runtime Secret %s", name)
	}
	if got := string(runtimeData(t, copied, "kubeconfig")); got != "apiVersion: v1" {
		t.Fatalf("copied kubeconfig = %q", got)
	}

	// Another Instance whose name the first one's prefixes keeps its copy
	// when this one empties its slot.
	other := runtimeSecretObj(kro.SecretFileSecretName(ownInstance+"-file", "kubeconfig"), managedLabels)
	other.SetAnnotations(map[string]string{secretFileAnnotation: "kubeconfig", infrav1alpha1.RailgridInstanceNameAnnotation: ownInstance + "-file"})
	if _, err := rt.Resource(secretGVR).Namespace(ownRuntimeNamespace).Create(ctx, other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	empty := ownInstanceObj(map[string]any{"values": map[string]any{}})
	if _, _, err := c.bridgeAddonFiles(ctx, tenant, ownTenant, empty, []string{"kubeconfig"}, ""); err != nil {
		t.Fatal(err)
	}
	if getRuntimeSecret(t, rt, name) != nil {
		t.Fatal("the copy outlived its emptied slot")
	}
	if getRuntimeSecret(t, rt, other.GetName()) == nil {
		t.Fatal("another Instance's copy was withdrawn")
	}

	// A slot naming nothing is reported, never guessed at.
	missing := ownInstanceObj(map[string]any{"values": map[string]any{
		infrav1alpha1.SecretFilesField: map[string]any{"kubeconfig": "nope"},
	}})
	cond, _, err = c.bridgeAddonFiles(ctx, tenant, ownTenant, missing, []string{"kubeconfig"}, "")
	if err != nil || cond == nil || cond.reason != infrav1alpha1.ReasonSecretRefNotFound {
		t.Fatalf("bridgeAddonFiles(missing) = %+v, %v; want SecretRefNotFound", cond, err)
	}
}

// The serving certificate names the Instance's host only, chains to the add-on
// endpoint CA for server use, carries kcp's client CA beside it, is kept while
// current and issued again for another host.
func TestAddonServingCertificate(t *testing.T) {
	ctx := context.Background()
	rt := runtimeClient()
	c := ownController(rt)
	c.cfg.AddonEndpointCA = testEndpointCA(t)
	c.cfg.KCPClientCA = []byte("kcp client CA")
	inst := ownInstanceObj(map[string]any{"values": map[string]any{}})

	cond, renewAt, err := c.bridgeAddonFiles(ctx, tenantClient(t), ownTenant, inst, nil, addonHost)
	if err != nil || cond != nil {
		t.Fatalf("bridgeAddonFiles() = %+v, %v", cond, err)
	}
	secret := getRuntimeSecret(t, rt, kro.AddonServingSecretName(ownInstance))
	if secret == nil {
		t.Fatal("no serving Secret")
	}
	if got := string(runtimeData(t, secret, kro.AddonServingKCPClientCA)); got != "kcp client CA" {
		t.Fatalf("kcp client CA = %q", got)
	}
	block, _ := pem.Decode(runtimeData(t, secret, kro.AddonServingCertKey))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(c.cfg.AddonEndpointCA.Cert)
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: addonHost, Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		t.Fatalf("the serving certificate does not verify for %s: %v", addonHost, err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err == nil {
		t.Fatal("the serving certificate is good for client use")
	}
	if len(leaf.DNSNames) != 1 || leaf.IsCA {
		t.Fatalf("certificate names %v (CA %t), want only %s", leaf.DNSNames, leaf.IsCA, addonHost)
	}
	if want := leaf.NotAfter.Add(-servingRenewBefore); !renewAt.Equal(want) {
		t.Fatalf("renewAt = %v, want %v", renewAt, want)
	}

	// Current: kept as it is, not issued again.
	before := string(runtimeData(t, secret, kro.AddonServingCertKey))
	if _, _, err := c.bridgeAddonFiles(ctx, tenantClient(t), ownTenant, inst, nil, addonHost); err != nil {
		t.Fatal(err)
	}
	if got := string(runtimeData(t, getRuntimeSecret(t, rt, kro.AddonServingSecretName(ownInstance)), kro.AddonServingCertKey)); got != before {
		t.Fatal("a current certificate was issued again")
	}

	// Another host: issued again for it.
	if _, _, err := c.bridgeAddonFiles(ctx, tenantClient(t), ownTenant, inst, nil, "other-abc123.apps.example.com"); err != nil {
		t.Fatal(err)
	}
	if got := string(runtimeData(t, getRuntimeSecret(t, rt, kro.AddonServingSecretName(ownInstance)), kro.AddonServingCertKey)); got == before {
		t.Fatal("the certificate still names the old host")
	}

	// No longer an add-on: the Secret goes.
	if _, _, err := c.bridgeAddonFiles(ctx, tenantClient(t), ownTenant, inst, nil, ""); err != nil {
		t.Fatal(err)
	}
	if getRuntimeSecret(t, rt, kro.AddonServingSecretName(ownInstance)) != nil {
		t.Fatal("the serving Secret outlived the add-on")
	}
}

// Without the CA kcp trusts, nothing is issued and the Instance says why.
func TestAddonServingWithoutCA(t *testing.T) {
	c := ownController(runtimeClient())
	cond, _, err := c.bridgeAddonFiles(context.Background(), tenantClient(t), ownTenant, ownInstanceObj(map[string]any{}), nil, addonHost)
	if err != nil || cond == nil || cond.reason != infrav1alpha1.ReasonAddonEndpointUnavailable || cond.status != metav1.ConditionFalse {
		t.Fatalf("bridgeAddonFiles() = %+v, %v; want AddonEndpointUnavailable", cond, err)
	}
}

// A Template declares what it is given through its schema: the stamped
// serving Secret, and its secret-file slots.
func TestTraitsForAddonTemplate(t *testing.T) {
	schema, _ := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string"},
			"expose": map[string]any{"type": "object", "properties": map[string]any{
				"fqdn": map[string]any{"type": "string"},
			}},
			infrav1alpha1.RailgridAddonServingSecretField: map[string]any{"type": "string"},
			infrav1alpha1.SecretFilesField: map[string]any{"type": "object", "properties": map[string]any{
				"kubeconfig": map[string]any{"type": "string"},
				"ca":         map[string]any{"type": "string"},
				"Not_A_Slot": map[string]any{"type": "string"},
			}},
		},
	})
	tmpl := &infrav1alpha1.Template{Spec: infrav1alpha1.TemplateSpec{
		Exposure: infrav1alpha1.ExposurePublic, Schema: &runtime.RawExtension{Raw: schema},
	}}
	tr, err := traitsFor(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	if !tr.hasAddonServing || len(tr.secretFiles) != 2 || tr.secretFiles[0] != "ca" || tr.secretFiles[1] != "kubeconfig" {
		t.Fatalf("traits = %+v", tr)
	}
}

// Finalizing takes the secret files and the serving Secret with it.
func TestDeleteAddonFiles(t *testing.T) {
	ctx := context.Background()
	rt := runtimeClient()
	c := ownController(rt)
	c.cfg.AddonEndpointCA = testEndpointCA(t)
	c.cfg.KCPClientCA = []byte("ca")
	src := tenantSecret("kc", map[string]string{"kubeconfig": "x"}, "")
	inst := ownInstanceObj(map[string]any{"values": map[string]any{infrav1alpha1.SecretFilesField: map[string]any{"kubeconfig": "kc"}}})
	if _, _, err := c.bridgeAddonFiles(ctx, tenantClient(t, src), ownTenant, inst, []string{"kubeconfig"}, addonHost); err != nil {
		t.Fatal(err)
	}
	if err := c.deleteAddonFiles(ctx, ownTenant, "", ownInstance); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{kro.SecretFileSecretName(ownInstance, "kubeconfig"), kro.AddonServingSecretName(ownInstance)} {
		if getRuntimeSecret(t, rt, name) != nil {
			t.Fatalf("%s outlived the Instance", name)
		}
	}
}
