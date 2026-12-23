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
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), data, 0o600))
		block, rest := pem.Decode(data)
		require.NotNil(t, block)
		cert, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		assert.Equal(t, "9999-12-31T23:59:59Z", cert.NotAfter.Format(time.RFC3339))
		if file == "ca.pem" {
			assert.Empty(t, rest)
			assert.True(t, cert.IsCA)
		}
	}
	files := bootFiles(dir, "")
	creds, err := Prepare(files, false)
	require.NoError(t, err)
	assert.Equal(t, defaultServerName, creds.Client.ServerName)
	assert.Equal(t, tls.RequireAndVerifyClientCert, creds.Server.ClientAuth)
	_, err = Prepare(files, true)
	require.Error(t, err)
	files.ServerName = "another.test"
	_, err = Prepare(files, false)
	require.Error(t, err)
	files.ServerName = defaultServerName
	files.TLSClientCertificatePath = files.TLSCertificatePath
	_, err = Prepare(files, false)
	require.Error(t, err)
}

func TestBootCredentials(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires a root-owned runtime directory")
	}
	parent := t.TempDir()
	prepare := func(boot string, generate bool) (Credentials, error) {
		return prepareBoot(parent, boot, defaultServerName, generate)
	}
	_, err := prepare("first", false)
	require.ErrorIs(t, err, os.ErrNotExist)
	first, err := prepare("first", true)
	require.NoError(t, err)
	dir := filepath.Join(parent, "mtls")
	for _, file := range []string{"", "ca.pem", "client.pem", "server.pem", "boot-id"} {
		info, err := os.Lstat(filepath.Join(dir, file))
		require.NoError(t, err)
		if file == "" {
			assert.Equal(t, os.ModeDir|0o700, info.Mode())
		} else {
			assert.Equal(t, os.FileMode(0o600), info.Mode())
		}
	}
	_, err = prepare("second", false)
	require.Error(t, err)
	for _, generate := range []bool{false, true} {
		restart, err := prepare("first", generate)
		require.NoError(t, err)
		assert.Equal(t, first.Server.Certificates[0].Certificate, restart.Server.Certificates[0].Certificate)
	}
	next, err := prepare("second", true)
	require.NoError(t, err)
	assert.NotEqual(t, first.Server.Certificates[0].Certificate, next.Server.Certificates[0].Certificate)
	assert.False(t, first.Server.ClientCAs.Equal(next.Server.ClientCAs))
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	assert.Len(t, entries, 1)

	require.NoError(t, os.Chmod(next.Client.ClientCertPath, 0o644))
	_, err = prepare("second", false)
	require.Error(t, err)
	require.NoError(t, os.Remove(next.Client.ClientCertPath))
	require.NoError(t, os.Symlink(first.Client.CAFilePath, next.Client.ClientCertPath))
	_, err = prepare("third", true)
	require.Error(t, err)
	assert.FileExists(t, first.Client.CAFilePath)
}
