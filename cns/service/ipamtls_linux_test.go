package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/stretchr/testify/require"
)

func TestIPAMTLSFlags(t *testing.T) {
	for _, key := range []string{configuration.EnvIPAMGenerateMTLSCerts, configuration.EnvIPAMEnforceMTLS} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	dir := t.TempDir()
	var cfg configuration.CNSConfig
	require.NoError(t, json.Unmarshal([]byte(`{"UseMTLS":true,"TLSCertificatePath":"/dnc/server.pem","TLSCAFilePath":"/dnc/ca.pem"}`), &cfg))
	creds, err := prepareIPAMTLS(cfg.IPAMTLS, dir, true, true)
	require.NoError(t, err)
	require.Nil(t, creds)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
	for _, key := range []string{configuration.EnvIPAMGenerateMTLSCerts, configuration.EnvIPAMEnforceMTLS} {
		t.Setenv(key, "invalid")
		_, err := prepareIPAMTLS(cfg.IPAMTLS, dir, true, true)
		require.Error(t, err)
		t.Setenv(key, "false")
	}
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "true")
	_, err = prepareIPAMTLS(cfg.IPAMTLS, dir, true, true)
	require.Error(t, err)
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "true")
	_, err = prepareIPAMTLS(cfg.IPAMTLS, dir, false, true)
	require.Error(t, err)
	_, err = prepareIPAMTLS(cfg.IPAMTLS, dir, true, false)
	require.Error(t, err)

	t.Setenv(configuration.EnvIPAMEnforceMTLS, "false")
	previous := logger.Log
	t.Cleanup(func() { logger.Log = previous })
	logger.Log, err = logger.New("test.log", 0, 0, t.TempDir()+"/")
	require.NoError(t, err)
	creds, err = prepareIPAMTLS(cfg.IPAMTLS, filepath.Join(dir, "missing"), false, false)
	require.NoError(t, err)
	require.Nil(t, creds)
}

func TestIPAMTLSActivation(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("credential ownership requires root")
	}
	dir := t.TempDir()
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "true")
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "false")
	creds, err := prepareIPAMTLS(ipamtls.Config{}, dir, false, false)
	require.NoError(t, err)
	require.Nil(t, creds)
	require.FileExists(t, filepath.Join(dir, "mtls", "client.pem"))
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "true")
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "false")
	creds, err = prepareIPAMTLS(ipamtls.Config{}, dir, true, true)
	require.NoError(t, err)
	require.Equal(t, "cns-ipam.local", creds.Client.ServerName)
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "true")
	restarted, err := prepareIPAMTLS(ipamtls.Config{}, dir, true, true)
	require.NoError(t, err)
	require.Equal(t, creds.Server.Certificates[0].Certificate, restarted.Server.Certificates[0].Certificate)
}
