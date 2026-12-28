// Package ipamtest creates external certificates for IPAM transport tests.
package ipamtest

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

// Certificates returns a read-only set and a second client signed by the same CA.
func Certificates(t *testing.T) (files ipamtls.Files, otherClientPath string) {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: "test CA"},
		IsCA:    true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	require.NoError(t, err)
	caFile := filepath.Join(dir, "root.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o400))
	const name = "ipam.example.test"
	issue := func(file string, usage x509.ExtKeyUsage) string {
		t.Helper()
		leaf := &x509.Certificate{
			NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{usage},
			KeyUsage: x509.KeyUsageDigitalSignature,
		}
		if usage == x509.ExtKeyUsageServerAuth {
			leaf.DNSNames = []string{name}
		}
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		cert, err := x509.CreateCertificate(rand.Reader, leaf, ca, &k.PublicKey, key)
		require.NoError(t, err)
		privateKey, err := x509.MarshalECPrivateKey(k)
		require.NoError(t, err)
		data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: privateKey})...)
		path := filepath.Join(dir, file)
		require.NoError(t, os.WriteFile(path, data, 0o400))
		return path
	}
	return ipamtls.Files{
		TLSCAFilePath: caFile, ServerName: name,
		TLSCertificatePath:       issue("server.pem", x509.ExtKeyUsageServerAuth),
		TLSClientCertificatePath: issue("client.pem", x509.ExtKeyUsageClientAuth),
	}, issue("other.pem", x509.ExtKeyUsageClientAuth)
}
