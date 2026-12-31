package ipamtls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeneratedCertificates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set, err := generate(defaultServerName)
	require.NoError(t, err)
	require.Len(t, set, 3)
	for file, data := range set {
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), data, 0o400))
		block, rest := pem.Decode(data)
		require.NotNil(t, block)
		cert, parseErr := x509.ParseCertificate(block.Bytes)
		require.NoError(t, parseErr)
		assert.Equal(t, "9999-12-31T23:59:59Z", cert.NotAfter.Format(time.RFC3339))
		if file == "ca.pem" {
			assert.Empty(t, rest)
			assert.True(t, cert.IsCA)
		}
	}
	files := Files{
		TLSCertificatePath:       filepath.Join(dir, "server.pem"),
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"),
		TLSCAFilePath:            filepath.Join(dir, "ca.pem"),
	}
	creds, err := files.load()
	require.NoError(t, err)
	assert.Equal(t, defaultServerName, creds.Client.ServerName)
	assert.Equal(t, tls.RequireAndVerifyClientCert, creds.Server.ClientAuth)
	assert.EqualValues(t, tls.VersionTLS13, creds.Server.MinVersion)
	assert.EqualValues(t, tls.VersionTLS13, creds.ClientTLS.MinVersion)
	client := creds.ClientTLS.Certificates[0].Leaf
	server := creds.Server.Certificates[0].Leaf
	assert.NotEqual(t, server.RawSubjectPublicKeyInfo, client.RawSubjectPublicKeyInfo)
	assert.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, client.ExtKeyUsage)
	assert.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, server.ExtKeyUsage)

	// The key check runs after TLS verifies the certificate chain.
	verify := creds.Server.VerifyConnection
	require.NotNil(t, verify)
	require.NoError(t, verify(tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{client}}}))
	require.Error(t, verify(tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{server}}}))
	require.Error(t, verify(tls.ConnectionState{}))

	wrongName := files
	wrongName.ServerName = "another.test"
	_, err = wrongName.load()
	require.ErrorAs(t, err, new(x509.HostnameError))
	wrongRole := files
	wrongRole.TLSClientCertificatePath = files.TLSCertificatePath
	_, err = wrongRole.load()
	require.ErrorContains(t, err, "invalid IPAM certificate role")
	for file, data := range set {
		current, err := os.ReadFile(filepath.Join(dir, file))
		require.NoError(t, err)
		assert.Equal(t, data, current)
	}
}

func TestClientCertificateValidation(t *testing.T) {
	t.Parallel()
	set, err := generate(defaultServerName)
	require.NoError(t, err)
	other, err := generate(defaultServerName)
	require.NoError(t, err)
	expired, err := generateUntil(defaultServerName, time.Now().Add(-time.Second))
	require.NoError(t, err)

	cfg := ClientConfig{ServerName: defaultServerName}
	_, err = cfg.parse(other["ca.pem"], set["client.pem"])
	require.ErrorAs(t, err, new(x509.UnknownAuthorityError))
	_, err = cfg.parse(expired["ca.pem"], expired["client.pem"])
	var invalid x509.CertificateInvalidError
	require.ErrorAs(t, err, &invalid)
	assert.Equal(t, x509.Expired, invalid.Reason)
	_, err = cfg.parse([]byte("invalid"), set["client.pem"])
	require.Error(t, err)
}
