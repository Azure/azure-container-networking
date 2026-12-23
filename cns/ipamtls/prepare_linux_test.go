package ipamtls

import (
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
	parent := t.TempDir()
	dir := filepath.Join(parent, "mtls")
	boot := uuid.New()
	if os.Geteuid() != 0 {
		_, err := prepareLocal(dir, defaultServerName, boot, true)
		require.Error(t, err)
		t.Skip("credential ownership tests require root")
	}
	_, err := prepareLocal(dir, defaultServerName, boot, false)
	require.Error(t, err)
	require.NoDirExists(t, dir)
	first, err := prepareLocal(dir, defaultServerName, boot, true)
	require.NoError(t, err)
	require.Equal(t, localSettings(dir, defaultServerName).clientConfig(), *first.Client)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 4)
	for _, entry := range entries {
		info, err := entry.Info()
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		if entry.Name() == "boot-id" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		block, rest := pem.Decode(data)
		require.NotNil(t, block)
		cert, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		require.Equal(t, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), cert.NotAfter)
		if entry.Name() == "ca.pem" {
			require.Empty(t, rest)
		}
	}
	for _, generate := range []bool{true, false} {
		reused, err := prepareLocal(dir, defaultServerName, boot, generate)
		require.NoError(t, err)
		require.Equal(t, first.Server.Certificates[0].Certificate, reused.Server.Certificates[0].Certificate)
	}
	nextBoot := uuid.New()
	_, err = prepareLocal(dir, defaultServerName, nextBoot, false)
	require.Error(t, err)
	replaced, err := prepareLocal(dir, defaultServerName, nextBoot, true)
	require.NoError(t, err)
	require.NotEqual(t, first.Server.Certificates[0].Certificate, replaced.Server.Certificates[0].Certificate)
	entries, err = os.ReadDir(parent)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.NoError(t, os.Chmod(replaced.Client.ClientCertPath, 0o644))
	_, err = prepareLocal(dir, defaultServerName, nextBoot, true)
	require.Error(t, err)
	require.NoError(t, os.Chmod(replaced.Client.ClientCertPath, 0o600))
	require.NoError(t, os.WriteFile(replaced.Client.ClientCertPath, []byte("broken"), 0o600))
	_, err = prepareLocal(dir, defaultServerName, nextBoot, true)
	require.Error(t, err)
}
