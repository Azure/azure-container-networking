package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/cns/logger"
	loggerv2 "github.com/Azure/azure-container-networking/cns/logger/v2"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestConfigureIPAMTLS(t *testing.T) {
	old := logger.Log
	logger.Log = loggerv2.AsV1(zap.NewNop(), func() {})
	t.Cleanup(func() { logger.Log = old })
	for _, tt := range []struct {
		name                                         string
		generate, enforce, socket, conflist, wantErr bool
	}{
		{name: "off"},
		{name: "generation failure does not block service", generate: true},
		{name: "missing socket", enforce: true, conflist: true, wantErr: true},
		{name: "missing conflist", enforce: true, socket: true, wantErr: true},
		{name: "no prepared credentials", enforce: true, socket: true, conflist: true, wantErr: true},
		{name: "generation failure blocks enforcement", generate: true, enforce: true, socket: true, conflist: true, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, strconv.FormatBool(tt.generate))
			t.Setenv(configuration.EnvIPAMEnforceMTLS, strconv.FormatBool(tt.enforce))
			got, err := configureIPAMTLS(ipamtls.Settings{}, tt.socket, tt.conflist, filepath.Join(t.TempDir(), "missing"))
			require.Equal(t, tt.wantErr, err != nil)
			require.Empty(t, got)
		})
	}
	for _, key := range []string{configuration.EnvIPAMGenerateMTLSCerts, configuration.EnvIPAMEnforceMTLS} {
		t.Setenv(key, "")
		_, err := configureIPAMTLS(ipamtls.Settings{}, true, true, t.TempDir())
		require.ErrorContains(t, err, key)
		require.NoError(t, os.Unsetenv(key))
	}
	var cfg configuration.CNSConfig
	require.NoError(t, json.Unmarshal([]byte(`{"UseMTLS":true,"TLSCAFilePath":"/dnc/ca.pem","IPAMTLS":{"TLSCertificatePath":"/missing"}}`), &cfg))
	got, err := configureIPAMTLS(cfg.IPAMTLS, true, true, t.TempDir())
	require.NoError(t, err)
	require.Empty(t, got)
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "true")
	_, err = configureIPAMTLS(cfg.IPAMTLS, true, true, t.TempDir())
	require.ErrorContains(t, err, "absolute")
}

func TestPrepareThenEnforce(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("local credentials require a root-owned directory")
	}
	dir := t.TempDir()
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "true")
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "false")
	got, err := configureIPAMTLS(ipamtls.Settings{}, false, false, dir)
	require.NoError(t, err)
	require.Empty(t, got)
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "true")
	for _, generate := range []string{"false", "true"} {
		t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, generate)
		got, err = configureIPAMTLS(ipamtls.Settings{}, true, true, dir)
		require.NoError(t, err)
		require.NotNil(t, got.Server)
		require.NotNil(t, got.Client)
		require.Equal(t, "cns-ipam.local", got.Client.ServerName)
	}
}
