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

func TestPreparedCredentials(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("credential ownership requires root")
	}
	parent := t.TempDir()
	id := uuid.New()
	first, err := prepareLocal(parent, defaultServerName, id, true)
	require.NoError(t, err)
	dir := filepath.Join(parent, "mtls")
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, files, 4)
	for _, filename := range []string{"server.pem", "client.pem", "ca.pem", "boot-id"} {
		path := filepath.Join(dir, filename)
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		if filename == "boot-id" {
			continue
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		block, rest := pem.Decode(data)
		require.NotNil(t, block)
		cert, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		require.Equal(t, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), cert.NotAfter)
		if filename == "ca.pem" {
			require.True(t, cert.IsCA)
			require.Empty(t, rest)
		}
	}
	for _, generate := range []bool{true, false} {
		restart, err := prepareLocal(parent, defaultServerName, id, generate)
		require.NoError(t, err)
		require.Equal(t, first.Server.Certificates[0].Certificate, restart.Server.Certificates[0].Certificate)
	}
	next := uuid.New()
	_, err = prepareLocal(parent, defaultServerName, next, false)
	require.Error(t, err)
	reboot, err := prepareLocal(parent, defaultServerName, next, true)
	require.NoError(t, err)
	require.NotEqual(t, first.Server.Certificates[0].Certificate, reboot.Server.Certificates[0].Certificate)
	require.False(t, first.Server.ClientCAs.Equal(reboot.Server.ClientCAs))

	require.NoError(t, os.Chmod(first.Client.ClientCertPath, 0o644))
	_, err = prepareLocal(parent, defaultServerName, next, true)
	require.Error(t, err)
	require.NoError(t, os.Remove(first.Client.ClientCertPath))
	require.NoError(t, os.Symlink(first.Client.CAFilePath, first.Client.ClientCertPath))
	_, err = prepareLocal(parent, defaultServerName, next, false)
	require.Error(t, err)
}

func TestExternalCredentials(t *testing.T) {
	cfg := localConfig(t.TempDir(), "ipam.example")
	require.NoError(t, cfg.generate())
	before, err := os.ReadFile(cfg.TLSCertificatePath)
	require.NoError(t, err)
	creds, err := cfg.Prepare("", false)
	require.NoError(t, err)
	require.Equal(t, cfg.ServerName, creds.Client.ServerName)
	require.Equal(t, tls.RequireAndVerifyClientCert, creds.Server.ClientAuth)
	other := localConfig(t.TempDir(), cfg.ServerName)
	require.NoError(t, other.generate())
	for _, tt := range []struct {
		name   string
		change func(*Config)
	}{
		{"missing path", func(c *Config) { c.TLSCertificatePath = "" }},
		{"relative path", func(c *Config) { c.TLSClientCertificatePath = "client.pem" }},
		{"wrong DNS name", func(c *Config) { c.ServerName = "other.example" }},
		{"wrong CA", func(c *Config) { c.TLSCAFilePath = other.TLSCAFilePath }},
		{"wrong client role", func(c *Config) { c.TLSClientCertificatePath = c.TLSCertificatePath }},
		{"wrong server role", func(c *Config) { c.TLSCertificatePath = c.TLSClientCertificatePath }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bad := cfg
			tt.change(&bad)
			_, err := bad.Prepare("", false)
			require.Error(t, err)
		})
	}
	_, err = cfg.Prepare("", true)
	require.Error(t, err)
	after, err := os.ReadFile(cfg.TLSCertificatePath)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
