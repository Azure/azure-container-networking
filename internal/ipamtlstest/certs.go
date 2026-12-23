// Package ipamtlstest issues short-lived test credentials for the IPAM socket.
package ipamtlstest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/stretchr/testify/require"
)

type Authority struct {
	ca       *x509.Certificate
	key      *ecdsa.PrivateKey
	Settings ipamtls.Settings
}

func New(t *testing.T) *Authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: "test CA"},
		IsCA:    true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	a := &Authority{ca: ca, key: key}
	a.Settings = ipamtls.Settings{
		TLSCAFilePath:            path,
		TLSCertificatePath:       a.Issue(t, ca.NotAfter, x509.ExtKeyUsageServerAuth),
		TLSClientCertificatePath: a.Issue(t, ca.NotAfter, x509.ExtKeyUsageClientAuth),
	}
	return a
}

func (a *Authority) Issue(t *testing.T, until time.Time, roles ...x509.ExtKeyUsage) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leaf := &x509.Certificate{
		NotBefore: a.ca.NotBefore, NotAfter: until, DNSNames: []string{"cns-ipam.local", "test.local"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: roles,
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, a.ca, &key.PublicKey, a.key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	data = append(data, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})...)
	path := filepath.Join(t.TempDir(), "endpoint.pem")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}
