// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package credential

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"
)

func TestDescribeInlineClientCertificate(t *testing.T) {
	certPEM, keyPEM := makeTestClientCertificate(t)
	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
contexts:
- name: test
  context: {cluster: test, user: test}
clusters:
- name: test
  cluster: {server: https://kubernetes.example:6443}
users:
- name: test
  user:
    client-certificate-data: %s
    client-key-data: %s
`, base64.StdEncoding.EncodeToString(certPEM), base64.StdEncoding.EncodeToString(keyPEM))
	d, err := Describe([]byte(kubeconfig), "")
	if err != nil || d.Kind != KindClientCertificate || d.ClientCertificate == nil {
		t.Fatalf("Describe() = kind %q, cert present %t, error %v", d.Kind, d.ClientCertificate != nil, err)
	}
	if string(d.ClientCertificate.CertificatePEM) != string(certPEM) || string(d.ClientCertificate.PrivateKeyPEM) != string(keyPEM) {
		t.Fatal("Describe did not retain the inline certificate pair")
	}
	if got := fmt.Sprintf("%v %#v", d, d); strings.Contains(got, string(certPEM)) || strings.Contains(got, string(keyPEM)) {
		t.Fatal("Descriptor text leaked certificate material")
	}
}

func TestClientCertificateRejectsMismatchedOrExpiredPair(t *testing.T) {
	certPEM, keyPEM := makeTestClientCertificate(t)
	if _, err := validateClientCertificate(&ClientCertificate{CertificatePEM: certPEM, PrivateKeyPEM: keyPEM}, time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("valid certificate rejected: %v", err)
	}
	if _, err := validateClientCertificate(&ClientCertificate{CertificatePEM: certPEM, PrivateKeyPEM: []byte("not a key")}, time.Now()); err == nil {
		t.Fatal("mismatched certificate/key pair was accepted")
	}
	if _, err := validateClientCertificate(&ClientCertificate{CertificatePEM: certPEM, PrivateKeyPEM: keyPEM}, time.Date(2027, 1, 1, 10, 0, 1, 0, time.UTC)); err == nil {
		t.Fatal("expired certificate was accepted")
	}
}

func makeTestClientCertificate(t *testing.T) ([]byte, []byte) {
	t.Helper()
	now := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(17), Subject: pkix.Name{CommonName: "client-test"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}
