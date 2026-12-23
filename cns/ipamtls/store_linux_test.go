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
	for file, data := range set {
		current, err := os.ReadFile(filepath.Join(dir, file))
		require.NoError(t, err)
		assert.Equal(t, data, current)
	}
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

func TestBootCredentialsRepair(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires a root-owned runtime directory")
	}
	for _, tc := range []struct {
		name, serverName string
		damage           func(*testing.T, string)
	}{
		{"new DNS name", "new.test", nil},
		{"missing boot ID", defaultServerName, func(t *testing.T, dir string) {
			require.NoError(t, os.Remove(filepath.Join(dir, "boot-id")))
		}},
		{"missing server key pair", defaultServerName, func(t *testing.T, dir string) {
			require.NoError(t, os.Remove(filepath.Join(dir, "server.pem")))
		}},
		{"corrupt CA", defaultServerName, func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "ca.pem"), []byte("invalid"), 0o600))
		}},
		{"mismatched client", defaultServerName, func(t *testing.T, dir string) {
			other, err := generate(defaultServerName)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "client.pem"), other["client.pem"], 0o600))
		}},
		{"expired certificates", defaultServerName, func(t *testing.T, dir string) {
			expired, err := generateUntil(defaultServerName, time.Now().Add(-time.Second))
			require.NoError(t, err)
			for file, data := range expired {
				require.NoError(t, os.WriteFile(filepath.Join(dir, file), data, 0o600))
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			original, err := prepareBoot(parent, "boot", defaultServerName, true)
			require.NoError(t, err)
			dir := filepath.Join(parent, "mtls")
			if tc.damage != nil {
				tc.damage(t, dir)
			}
			before, err := os.Stat(dir)
			require.NoError(t, err)
			_, err = prepareBoot(parent, "boot", tc.serverName, false)
			require.ErrorIs(t, err, errInvalidSet)
			unchanged, err := os.Stat(dir)
			require.NoError(t, err)
			assert.True(t, os.SameFile(before, unchanged))

			repaired, err := prepareBoot(parent, "boot", tc.serverName, true)
			require.NoError(t, err)
			after, err := os.Stat(dir)
			require.NoError(t, err)
			assert.False(t, os.SameFile(before, after))
			assert.False(t, original.Server.ClientCAs.Equal(repaired.Server.ClientCAs))
			assert.Equal(t, tc.serverName, repaired.ClientTLS.ServerName)
			restart, err := prepareBoot(parent, "boot", tc.serverName, false)
			require.NoError(t, err)
			assert.True(t, restart.Server.ClientCAs.Equal(repaired.Server.ClientCAs))
		})
	}
}

func TestBootCredentialsRejectUnsafeRepair(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires a root-owned runtime directory")
	}
	for _, tc := range []struct {
		name   string
		change func(string) error
	}{
		{"unexpected entry", func(dir string) error { return os.WriteFile(filepath.Join(dir, "other"), nil, 0o600) }},
		{"unsafe directory", func(dir string) error { return os.Chmod(dir, 0o755) }},
		{"unsafe file mode", func(dir string) error { return os.Chmod(filepath.Join(dir, "ca.pem"), 0o644) }},
		{"unsafe file owner", func(dir string) error { return os.Chown(filepath.Join(dir, "ca.pem"), 1, -1) }},
		{"hard link", func(dir string) error { return os.Link(filepath.Join(dir, "ca.pem"), filepath.Join(dir, "..", "link")) }},
		{"directory instead of file", func(dir string) error { return os.Mkdir(filepath.Join(dir, "client.pem"), 0o700) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			original, err := prepareBoot(parent, "boot", defaultServerName, true)
			require.NoError(t, err)
			dir := filepath.Join(parent, "mtls")
			require.NoError(t, os.Remove(original.Client.ClientCertPath))
			require.NoError(t, tc.change(dir))
			_, err = prepareBoot(parent, "new boot", defaultServerName, true)
			require.Error(t, err)
			assert.NotErrorIs(t, err, errInvalidSet)
			assert.NoFileExists(t, original.Client.ClientCertPath)
		})
	}
}

func TestBootCredentialsReadFailure(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires a root-owned runtime directory")
	}
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	info, err := os.Lstat(dir)
	require.NoError(t, err)
	// Simulate a directory that disappears between inspection and read.
	require.NoError(t, os.Remove(dir))
	_, err = loadManaged(dir, info, "boot", bootFiles(dir, defaultServerName))
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.NotErrorIs(t, err, errInvalidSet)
}
