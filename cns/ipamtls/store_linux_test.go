package ipamtls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestLocalCredentials(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the local store requires a root-owned directory")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "mtls")
	boot := uuid.NewString()
	_, err := prepareLocal(parent, boot, DefaultServerName, false)
	require.Error(t, err)
	require.NoDirExists(t, dir)

	first, err := prepareLocal(parent, boot, DefaultServerName, true)
	require.NoError(t, err)
	require.Equal(t, tls.RequireAndVerifyClientCert, first.Server.ClientAuth)
	for _, file := range []string{"", "boot-id", "ca.pem", "client.pem", "server.pem"} {
		path := filepath.Join(dir, file)
		info, err := os.Lstat(path)
		require.NoError(t, err)
		if file == "" {
			require.Equal(t, os.ModeDir|0o700, info.Mode())
			continue
		}
		require.Equal(t, os.FileMode(0o600), info.Mode())
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		if file == "boot-id" {
			require.Equal(t, boot, string(data))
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
	for _, generate := range []bool{false, true} {
		restart, err := prepareLocal(parent, boot, DefaultServerName, generate)
		require.NoError(t, err)
		require.Equal(t, first.Server.Certificates[0].Leaf.Raw, restart.Server.Certificates[0].Leaf.Raw)
	}
	next := uuid.NewString()
	_, err = prepareLocal(parent, next, DefaultServerName, false)
	require.Error(t, err)
	_, err = prepareLocal(parent, boot, DefaultServerName, false)
	require.NoError(t, err)
	reboot, err := prepareLocal(parent, next, DefaultServerName, true)
	require.NoError(t, err)
	require.False(t, first.Server.ClientCAs.Equal(reboot.Server.ClientCAs))
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.NoError(t, os.Chmod(reboot.Client.ClientCertPath, 0o644))
	_, err = prepareLocal(parent, next, DefaultServerName, false)
	require.Error(t, err)
	require.NoError(t, os.Chmod(reboot.Client.ClientCertPath, 0o600))
	require.NoError(t, os.WriteFile(reboot.Client.ClientCertPath, []byte("invalid"), 0o600))
	_, err = prepareLocal(parent, next, DefaultServerName, true)
	require.Error(t, err)
}

func TestExternalCredentials(t *testing.T) {
	const name = "ipam.example.test"
	files, err := generatePEM(name, time.Now())
	require.NoError(t, err)
	dir := t.TempDir()
	for file, data := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), data, 0o600))
	}
	settings := localSettings(dir, name)
	creds, err := Prepare(settings, false, "")
	require.NoError(t, err)
	require.Equal(t, name, creds.Client.ServerName)
	require.Equal(t, settings.TLSClientCertificatePath, creds.Client.ClientCertPath)
	_, err = Prepare(settings, true, "")
	require.Error(t, err)
	for _, tt := range []struct {
		name string
		edit func(*Settings)
	}{
		{"missing client", func(s *Settings) { s.TLSClientCertificatePath = "" }},
		{"relative CA", func(s *Settings) { s.TLSCAFilePath = "ca.pem" }},
		{"wrong name", func(s *Settings) { s.ServerName = "other.example.test" }},
		{"IP address", func(s *Settings) { s.ServerName = "127.0.0.1" }},
		{"wrong role", func(s *Settings) { s.TLSClientCertificatePath = s.TLSCertificatePath }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := settings
			tt.edit(&s)
			_, err := Prepare(s, false, "")
			require.Error(t, err)
		})
	}
	for file, data := range files {
		got, err := os.ReadFile(filepath.Join(dir, file))
		require.NoError(t, err)
		require.True(t, string(data) == string(got), "changed %s", file)
	}
	other, err := generatePEM(name, time.Now())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(settings.TLSCAFilePath, other["ca.pem"], 0o600))
	_, err = Prepare(settings, false, "")
	require.Error(t, err)
}
