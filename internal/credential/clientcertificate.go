// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package credential

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"time"
)

const maxClientCertificatePEM = 1 << 20

var ErrInvalidClientCertificate = errors.New("the client certificate is invalid or expired")

type storedClientCertificate struct {
	CertificatePEM []byte `json:"certificatePem"`
	PrivateKeyPEM  []byte `json:"privateKeyPem"`
}

func validateClientCertificate(cert *ClientCertificate, now time.Time) (time.Time, error) {
	if cert == nil || len(cert.CertificatePEM) == 0 || len(cert.PrivateKeyPEM) == 0 ||
		len(cert.CertificatePEM) > maxClientCertificatePEM || len(cert.PrivateKeyPEM) > maxClientCertificatePEM {
		return time.Time{}, ErrInvalidClientCertificate
	}
	pair, err := tls.X509KeyPair(cert.CertificatePEM, cert.PrivateKeyPEM)
	if err != nil || len(pair.Certificate) == 0 {
		return time.Time{}, ErrInvalidClientCertificate
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return time.Time{}, ErrInvalidClientCertificate
	}
	return leaf.NotAfter, nil
}

func marshalClientCertificate(cert *ClientCertificate, now time.Time) ([]byte, time.Time, error) {
	expiry, err := validateClientCertificate(cert, now)
	if err != nil {
		return nil, time.Time{}, err
	}
	data, err := json.Marshal(storedClientCertificate{CertificatePEM: cert.CertificatePEM, PrivateKeyPEM: cert.PrivateKeyPEM})
	return data, expiry, err
}

func unmarshalClientCertificate(data []byte, now time.Time) (*ClientCertificate, time.Time, error) {
	if len(data) == 0 || len(data) > 2*maxClientCertificatePEM+1024 {
		return nil, time.Time{}, ErrInvalidClientCertificate
	}
	var stored storedClientCertificate
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, time.Time{}, ErrInvalidClientCertificate
	}
	cert := &ClientCertificate{CertificatePEM: stored.CertificatePEM, PrivateKeyPEM: stored.PrivateKeyPEM}
	expiry, err := validateClientCertificate(cert, now)
	if err != nil {
		return nil, time.Time{}, err
	}
	return cert, expiry, nil
}
