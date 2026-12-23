package ipamtls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// GenerateTestFiles gives the external transport test a temporary credential set.
var GenerateTestFiles = generateFiles

func TestBootCredentials(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the credential directory requires root")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "mtls")
	prepare := func(boot string, generate bool) (Credentials, error) {
		return prepareLocal(parent, boot, defaultServerName, generate)
	}
	_, err := prepare("first", false)
	require.Error(t, err)
	require.NoDirExists(t, dir)
	initial, err := prepare("first", true)
	require.NoError(t, err)
	require.Equal(t, tls.RequireAndVerifyClientCert, initial.Server.ClientAuth)
	require.Equal(t, filepath.Join(dir, "client.pem"), initial.Client.ClientCertPath)
	info, err := os.Lstat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	readSet := func() map[string][]byte {
		t.Helper()
		set := map[string][]byte{}
		for _, file := range []string{"boot-id", "ca.pem", "server.pem", "client.pem"} {
			path := filepath.Join(dir, file)
			info, err := os.Lstat(path)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0o600), info.Mode())
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			set[file] = data
			if file == "boot-id" {
				continue
			}
			block, rest := pem.Decode(data)
			require.NotNil(t, block)
			cert, err := x509.ParseCertificate(block.Bytes)
			require.NoError(t, err)
			require.Equal(t, "9999-12-31T23:59:59Z", cert.NotAfter.Format(time.RFC3339))
			if file == "ca.pem" {
				require.True(t, cert.IsCA)
				require.Empty(t, rest)
			}
		}
		return set
	}
	first := readSet()
	for _, generate := range []bool{true, false} {
		_, err := prepare("first", generate)
		require.NoError(t, err)
		require.Equal(t, first, readSet())
	}
	_, err = prepare("second", false)
	require.Error(t, err)
	require.Equal(t, first, readSet())
	_, err = prepare("second", true)
	require.NoError(t, err)
	second := readSet()
	for file := range first {
		require.NotEqual(t, first[file], second[file])
	}
	require.NoError(t, os.Chmod(filepath.Join(dir, "client.pem"), 0o644))
	_, err = prepare("second", true)
	require.Error(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ca.pem"), []byte("invalid"), 0o600))
	require.NoError(t, os.Chmod(filepath.Join(dir, "client.pem"), 0o600))
	_, err = prepare("second", true)
	require.Error(t, err)
}

func TestExternalCredentials(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, generateFiles(dir, defaultServerName, "test"))
	settings := localSettings(dir, "")
	before, err := os.ReadFile(settings.TLSClientCertificatePath)
	require.NoError(t, err)
	credentials, err := settings.Prepare(false)
	require.NoError(t, err)
	require.Equal(t, defaultServerName, credentials.Client.ServerName)
	_, err = settings.Prepare(true)
	require.Error(t, err)
	after, err := os.ReadFile(settings.TLSClientCertificatePath)
	require.NoError(t, err)
	require.Equal(t, before, after)

	other := t.TempDir()
	require.NoError(t, generateFiles(other, defaultServerName, "test"))
	for _, tt := range []struct {
		name   string
		change func(*Settings)
	}{
		{"wrong CA", func(s *Settings) { s.TLSCAFilePath = filepath.Join(other, "ca.pem") }},
		{"wrong DNS name", func(s *Settings) { s.ServerName = "wrong.test" }},
		{"IP instead of DNS", func(s *Settings) { s.ServerName = "127.0.0.1" }},
		{"missing client", func(s *Settings) { s.TLSClientCertificatePath = "" }},
		{"missing server", func(s *Settings) { s.TLSCertificatePath = "" }},
		{"relative CA", func(s *Settings) { s.TLSCAFilePath = "ca.pem" }},
		{"wrong role", func(s *Settings) { s.TLSClientCertificatePath = s.TLSCertificatePath }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bad := settings
			tt.change(&bad)
			_, err := bad.Prepare(false)
			require.Error(t, err)
		})
	}
}
