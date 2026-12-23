package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"github.com/Azure/azure-container-networking/internal/ipamtlstest"
	"github.com/stretchr/testify/require"
)

func TestConfigureIPAMTLS(t *testing.T) {
	oldLogger := logger.Log
	logger.InitLogger("testlogs", 0, 0, t.TempDir()+"/")
	t.Cleanup(func() { logger.Log = oldLogger })
	var config configuration.CNSConfig
	require.NoError(t, json.Unmarshal([]byte(`{"UseMTLS":true,"TLSCertificatePath":"/dnc.pem","IPAMTLS":{"TLSCertificatePath":"/external.pem"}}`), &config))
	require.Equal(t, "/external.pem", config.IPAMTLS.TLSCertificatePath)
	for _, key := range []string{configuration.EnvIPAMGenerateMTLSCerts, configuration.EnvIPAMEnforceMTLS} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	disabled, err := configureIPAMTLS(config.IPAMTLS, true, true)
	require.NoError(t, err)
	require.Empty(t, disabled)
	require.Equal(t, restserver.IPAMUnixSocketPath, restserver.IPAMSocketPath(true, disabled.Server))
	for _, tt := range []struct {
		name, generate, enforce     string
		socket, conflist, wantError bool
	}{
		{"invalid generation", "maybe", "false", true, true, true},
		{"invalid enforcement", "false", "", true, true, true},
		{"nonfatal generation failure", "true", "false", false, false, false},
		{"no socket", "false", "true", false, true, true},
		{"no conflist", "false", "true", true, false, true},
		{"external conflict", "true", "true", true, true, true},
		{"external enforcement", "false", "true", true, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, tt.generate)
			t.Setenv(configuration.EnvIPAMEnforceMTLS, tt.enforce)
			settings := ipamtlstest.New(t).Settings
			settings.ServerName = "test.local"
			got, err := configureIPAMTLS(settings, tt.socket, tt.conflist)
			if tt.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tt.enforce == "true" {
				require.Equal(t, ipamtls.SocketPath, restserver.IPAMSocketPath(tt.socket, got.Server))
				require.Equal(t, settings.ServerName, got.Client.ServerName)
			} else {
				require.Empty(t, got)
			}
		})
	}
}
