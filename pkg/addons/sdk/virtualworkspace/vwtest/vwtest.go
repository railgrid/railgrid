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

// Package vwtest stands in for kcp in front of an add-on's server: the
// certificates kcp and an add-on know each other by, for tests and for a
// development stack.
package vwtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// clientName is the common name of kcp's certificate: the SDK's
// virtualworkspace.KCPClientName, which this package cannot import (the
// SDK's own tests use it).
const clientName = "kcp-virtual-resources"

// Certificates are the files of one certificate authority and what it signed:
// the client certificate kcp presents to an add-on, and a serving certificate
// for add-ons kcp reaches on this machine.
type Certificates struct {
	// CAFile is the authority's certificate: what kcp verifies an add-on's
	// serving certificate against, and an add-on kcp's client certificate.
	CAFile string
	// ClientCertFile and ClientKeyFile are kcp's.
	ClientCertFile, ClientKeyFile string
	// ServingCertFile and ServingKeyFile are an add-on's, for localhost.
	ServingCertFile, ServingKeyFile string

	client *x509.Certificate
}

// Generate writes Certificates into dir.
func Generate(dir string) (*Certificates, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "railgrid add-on endpoints"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	out := &Certificates{
		CAFile:          filepath.Join(dir, "addon-ca.crt"),
		ClientCertFile:  filepath.Join(dir, "kcp-addon-client.crt"),
		ClientKeyFile:   filepath.Join(dir, "kcp-addon-client.key"),
		ServingCertFile: filepath.Join(dir, "addon-serving.crt"),
		ServingKeyFile:  filepath.Join(dir, "addon-serving.key"),
	}
	if err := writePEM(out.CAFile, "CERTIFICATE", caDER, 0o644); err != nil {
		return nil, err
	}
	sign := func(serial int64, template *x509.Certificate, certFile, keyFile string) (*x509.Certificate, error) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		template.SerialNumber = big.NewInt(serial)
		template.NotBefore, template.NotAfter = now.Add(-time.Hour), now.AddDate(10, 0, 0)
		template.KeyUsage = x509.KeyUsageDigitalSignature
		der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
		if err != nil {
			return nil, err
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, err
		}
		if err := writePEM(certFile, "CERTIFICATE", der, 0o644); err != nil {
			return nil, err
		}
		if err := writePEM(keyFile, "EC PRIVATE KEY", keyDER, 0o600); err != nil {
			return nil, err
		}
		return x509.ParseCertificate(der)
	}
	if out.client, err = sign(2, &x509.Certificate{
		Subject:     pkix.Name{CommonName: clientName},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, out.ClientCertFile, out.ClientKeyFile); err != nil {
		return nil, fmt.Errorf("kcp's client certificate: %w", err)
	}
	if _, err = sign(3, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "localhost"},
		DNSNames:    []string{"localhost"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, out.ServingCertFile, out.ServingKeyFile); err != nil {
		return nil, fmt.Errorf("the add-ons' serving certificate: %w", err)
	}
	return out, nil
}

// Vouch makes r a request kcp forwarded: one that came over a connection
// presenting kcp's client certificate. Who it is for goes in its X-Remote-*
// headers.
func (c *Certificates) Vouch(r *http.Request) {
	r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{c.client}}
}

func writePEM(path, kind string, der []byte, mode os.FileMode) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), mode)
}
