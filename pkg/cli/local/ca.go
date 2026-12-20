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

package local

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The files of the Gateway's certificate in the state directory. ca.crt is
// what the browser and the railgrid command line are told to trust.
const (
	caCertFile  = "ca.crt"
	caKeyFile   = "ca.key"
	tlsCertFile = "tls.crt"
	tlsKeyFile  = "tls.key"
)

// gatewayCertificate makes a serving certificate for names in dir, signed by
// the CA of caDir, which it makes when there is none. A certificate already
// there is kept while it chains to that CA, is good for another day and
// covers every name. The CA outlives the clusters (local down keeps it), so
// that trusting it once is enough.
func gatewayCertificate(caDir, dir string, names []string) error {
	for _, d := range []string{caDir, dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if certificateCovers(caDir, dir, names) {
		return nil
	}

	caCert, caKey, err := loadCA(caDir)
	if err != nil {
		return err
	}
	if caCert == nil {
		if caCert, caKey, err = newCA(caDir); err != nil {
			return err
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: names[0]},
		DNSNames:     names,
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, caCert, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	if err := writeKey(filepath.Join(dir, tlsKeyFile), key); err != nil {
		return err
	}
	return writePEM(filepath.Join(dir, tlsCertFile), "CERTIFICATE", der, 0o644)
}

func newCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "railgrid local CA", Organization: []string{"railgrid local"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(5, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	if err := writeKey(filepath.Join(dir, caKeyFile), key); err != nil {
		return nil, nil, err
	}
	if err := writePEM(filepath.Join(dir, caCertFile), "CERTIFICATE", der, 0o644); err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

// loadCA reads the CA of dir; nil when there is none, or it expires within
// a month.
func loadCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, caCertFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, caKeyFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	certBlock, _ := pem.Decode(certPEM)
	keyBlock, _ := pem.Decode(keyPEM)
	if certBlock == nil || keyBlock == nil {
		return nil, nil, nil
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil || time.Now().AddDate(0, 1, 0).After(cert.NotAfter) {
		return nil, nil, nil //nolint:nilerr // an unusable CA is replaced
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, nil //nolint:nilerr // an unusable CA is replaced
	}
	return cert, key, nil
}

// servingCertificate is the CA of caDir and the serving certificate of dir;
// ok is false when either is missing or does not parse.
func servingCertificate(caDir, dir string) (ca, cert *x509.Certificate, ok bool) {
	ca, _, err := loadCA(caDir)
	if err != nil || ca == nil {
		return nil, nil, false
	}
	data, err := os.ReadFile(filepath.Join(dir, tlsCertFile))
	if err != nil {
		return nil, nil, false
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, nil, false
	}
	cert, err = x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, false
	}
	return ca, cert, true
}

// certificateCovers says whether the serving certificate of dir chains to
// the CA of caDir and is valid for another day and for every one of names.
func certificateCovers(caDir, dir string, names []string) bool {
	ca, cert, ok := servingCertificate(caDir, dir)
	if !ok || time.Now().Add(24*time.Hour).After(cert.NotAfter) {
		return false
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for _, name := range names {
		// A wildcard name is checked as one host below it.
		if rest, ok := strings.CutPrefix(name, "*."); ok {
			name = "probe." + rest
		}
		if _, err := cert.Verify(x509.VerifyOptions{DNSName: name, Roots: roots}); err != nil {
			return false
		}
	}
	return true
}

// certificateTrusted says whether this machine's trust store accepts the
// serving certificate of dir for host: whether the CA of caDir was added to
// it. The verification is the system's (the keychain's trust settings on
// macOS, the certificate bundle on Linux), so a yes is the system's yes; a
// no may also be a file that is missing, and then the trust step is shown to
// someone who does not need it, which costs them nothing.
func certificateTrusted(caDir, dir, host string) bool {
	ca, cert, ok := servingCertificate(caDir, dir)
	if !ok {
		return false
	}
	// The CA is offered for building the chain only. No Roots: the
	// system's.
	chain := x509.NewCertPool()
	chain.AddCert(ca)
	_, err := cert.Verify(x509.VerifyOptions{DNSName: host, Intermediates: chain})
	return err == nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(fmt.Sprintf("reading random bytes: %v", err))
	}
	return n
}

func writeKey(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	return writePEM(path, "EC PRIVATE KEY", der, 0o600)
}

func writePEM(path, typ string, der []byte, mode os.FileMode) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
}
