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

package integrations

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
)

func testCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "dev"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// The application trusts kcp with what the add-on trusts it with: the CA of
// its own client config, inline or in a file, and nothing when it has none.
func TestCABundle(t *testing.T) {
	ca := testCA(t)
	file := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(file, []byte(ca), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		config  *rest.Config
		want    string
		wantErr bool
	}{
		"inline":       {config: &rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: []byte(ca)}}, want: ca},
		"in a file":    {config: &rest.Config{TLSClientConfig: rest.TLSClientConfig{CAFile: file}}, want: ca},
		"none":         {config: &rest.Config{}},
		"no config":    {},
		"not PEM":      {config: &rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: []byte("nope")}}, wantErr: true},
		"missing file": {config: &rest.Config{TLSClientConfig: rest.TLSClientConfig{CAFile: file + ".gone"}}, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := CABundle(tc.config)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want an error: %t", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("bundle = %q, want %q", got, tc.want)
			}
		})
	}
	big := strings.Repeat(ca, maxCABundleBytes/len(ca)+1)
	if _, err := CABundle(&rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: []byte(big)}}); err == nil {
		t.Error("an oversized bundle was accepted")
	}
}

// The Instance's record of the token handed over is a time; one that does
// not read is due now.
func TestDeliveredUntil(t *testing.T) {
	inst := &unstructured.Unstructured{Object: map[string]any{}}
	if _, ok := DeliveredUntil(inst); ok {
		t.Fatal("an Instance with no record was handed a token")
	}
	inst.SetAnnotations(map[string]string{DeliveredAnnotation: "2026-12-05T10:10:00Z"})
	if at, ok := DeliveredUntil(inst); !ok || !at.Equal(time.Date(2026, 12, 5, 10, 10, 0, 0, time.UTC)) {
		t.Fatalf("DeliveredUntil = %s, %t", at, ok)
	}
	inst.SetAnnotations(map[string]string{DeliveredAnnotation: "soon"})
	if at, ok := DeliveredUntil(inst); !ok || !at.IsZero() {
		t.Fatalf("an unreadable record = %s, %t; want handed over and due", at, ok)
	}
	if due, _ := TokenDue(time.Time{}, time.Now()); !due {
		t.Fatal("a zero expiry is not due")
	}
}
