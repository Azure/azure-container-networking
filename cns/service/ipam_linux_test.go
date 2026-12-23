package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Azure/azure-container-networking/cni"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"github.com/Azure/azure-container-networking/internal/ipamtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestIPAMModes(t *testing.T) {
	files, _ := ipamtest.Certificates(t)
	for _, tc := range []struct {
		name, generate, enforce         string
		socket, conflist, wantErr, warn bool
		path                            string
	}{
		{"disabled", "false", "false", false, false, false, false, ""},
		{"plain socket", "false", "false", true, true, false, false, restserver.IPAMUnixSocketPath},
		{"generation conflict is nonfatal", "true", "false", true, true, false, true, restserver.IPAMUnixSocketPath},
		{"external certificates", "false", "true", true, true, false, false, ipamtls.SocketPath},
		{"external and generate", "true", "true", true, true, true, false, ""},
		{"no socket", "false", "true", false, true, true, false, ""},
		{"no conflist", "false", "true", true, false, true, false, ""},
		{"invalid generation", "", "false", true, true, true, false, ""},
		{"invalid enforcement", "false", "invalid", true, true, true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, tc.generate)
			t.Setenv(configuration.EnvIPAMEnforceMTLS, tc.enforce)
			core, logs := observer.New(zap.WarnLevel)
			creds, err := configureIPAM(zap.New(core), tc.socket, tc.conflist, files)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.warn, logs.Len() != 0)
			endpoint := clientEndpoint(tc.socket, creds.Client)
			assert.Equal(t, tc.path, endpoint.path)
			assert.Equal(t, tc.path == ipamtls.SocketPath, endpoint.client != nil && creds.Server != nil)
		})
	}
}

func TestIPAMConflist(t *testing.T) {
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "false")
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "true")
	t.Setenv(envVarEnableCNIConflistGeneration, "")
	files, _ := ipamtest.Certificates(t)
	cfg := &configuration.CNSConfig{
		EnableIPAMUnixSocket: true, IPAMTLS: files,
		UseHTTPS: true, UseMTLS: true, TLSCAFilePath: "/unrelated/dnc.pem", TLSCertificatePath: "/unrelated/server.pem",
	}
	creds, err := configureIPAM(zap.NewNop(), cfg.EnableIPAMUnixSocket, conflistEnabled(cfg.EnableCNIConflistGeneration), cfg.IPAMTLS)
	require.NoError(t, err)
	for _, scenario := range []string{"overlay", "v4overlay", "dualStackOverlay", "swift", "cilium", "azurecni-chained-cilium"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "azure.conflist")
			generator, err := newConflistGenerator(cfg, path, scenario, clientEndpoint(true, creds.Client))
			require.NoError(t, err)
			require.NoError(t, generator.Generate())
			require.NoError(t, generator.Close())
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var conf struct{ Plugins []json.RawMessage }
			require.NoError(t, json.Unmarshal(data, &conf))
			require.NotEmpty(t, conf.Plugins)
			first, err := cni.ParseNetworkConfig(conf.Plugins[0])
			require.NoError(t, err)
			assert.Equal(t, ipamtls.SocketPath, first.CNSSocketPath)
			assert.Equal(t, creds.Client, first.CNSIPAMMTLS)
			assert.NotContains(t, string(data), files.TLSCertificatePath)
			assert.NotContains(t, string(data), "unrelated")
			for _, plugin := range conf.Plugins[1:] {
				assert.NotContains(t, string(plugin), "cnsIPAMMTLS")
			}
		})
	}
}
