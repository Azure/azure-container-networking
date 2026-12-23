package main

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cni"
	"github.com/Azure/azure-container-networking/cns"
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
		name, generate, enforce   string
		socket, conflist, wantErr bool
		path                      string
	}{
		{"disabled", "false", "false", false, false, false, ""},
		{"plain socket", "false", "false", true, true, false, restserver.IPAMUnixSocketPath},
		{"generation conflict", "true", "false", true, true, true, ""},
		{"external certificates", "false", "true", true, true, false, ipamtls.SocketPath},
		{"external and generate", "true", "true", true, true, true, ""},
		{"no socket", "false", "true", false, true, true, ""},
		{"no conflist", "false", "true", true, false, true, ""},
		{"invalid generation", "", "false", true, true, true, ""},
		{"invalid enforcement", "false", "invalid", true, true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, tc.generate)
			t.Setenv(configuration.EnvIPAMEnforceMTLS, tc.enforce)
			creds, err := configureIPAM(zap.NewNop(), tc.socket, tc.conflist, files, func(f ipamtls.Files, generate bool) (ipamtls.Credentials, error) {
				require.True(t, tc.generate == "true" || tc.enforce == "true")
				return ipamtls.Prepare(f, generate)
			})
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			endpoint := clientEndpoint(tc.socket, creds.Client)
			assert.Equal(t, tc.path, endpoint.path)
			assert.Equal(t, tc.path == ipamtls.SocketPath, endpoint.client != nil && creds.Server != nil)
		})
	}
}

func TestIPAMGeneration(t *testing.T) {
	files, _ := ipamtest.Certificates(t)
	prepared, err := ipamtls.Prepare(files, false)
	require.NoError(t, err)
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "true")
	for _, tc := range []struct {
		name, enforce string
		prepErr       error
	}{
		{"prepare only", "false", nil},
		{"prepare and enforce", "true", nil},
		{"warn without enforcement", "false", os.ErrPermission},
		{"stop with enforcement", "true", os.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(configuration.EnvIPAMEnforceMTLS, tc.enforce)
			core, logs := observer.New(zap.WarnLevel)
			called := false
			creds, err := configureIPAM(zap.New(core), true, true, ipamtls.Files{}, func(_ ipamtls.Files, generate bool) (ipamtls.Credentials, error) {
				called = true
				require.True(t, generate)
				return prepared, tc.prepErr
			})
			require.True(t, called)
			if tc.enforce == "true" && tc.prepErr != nil {
				require.ErrorIs(t, err, tc.prepErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.prepErr != nil, logs.Len() != 0)
			if tc.enforce == "true" {
				assert.Same(t, prepared.ClientTLS, creds.ClientTLS)
				assert.Same(t, prepared.Server, creds.Server)
			} else {
				assert.Empty(t, creds)
			}
		})
	}
}

func TestIPAMWatcherUsesStartupCredentials(t *testing.T) {
	files, _ := ipamtest.Certificates(t)
	creds, err := ipamtls.Prepare(files, false)
	require.NoError(t, err)
	_, err = newPodDeleteClient(ipamtls.SocketPath, nil)
	require.Error(t, err)
	_, err = newPodDeleteClient("", creds.ClientTLS)
	require.Error(t, err)

	path := filepath.Join(t.TempDir(), "ipam.sock")
	require.NoError(t, os.Remove(files.TLSCAFilePath))
	require.NoError(t, os.Remove(files.TLSClientCertificatePath))
	client, err := newPodDeleteClient(path, creds.ClientTLS)
	require.NoError(t, err)
	var listen net.ListenConfig
	l, err := listen.Listen(t.Context(), "unix", path)
	require.NoError(t, err)
	s := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, cns.ReleaseIPConfigs, r.URL.Path)
		assert.NotNil(t, r.TLS)
		_, _ = io.WriteString(w, `{}`)
	})}
	go func() { _ = s.Serve(tls.NewListener(l, creds.Server)) }()
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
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
	creds, err := configureIPAM(zap.NewNop(), cfg.EnableIPAMUnixSocket, conflistEnabled(cfg.EnableCNIConflistGeneration), cfg.IPAMTLS, ipamtls.Prepare)
	require.NoError(t, err)
	for _, scenario := range []string{"overlay", "v4overlay", "dualStackOverlay", "swift", "cilium", "azurecni-chained-cilium"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "azure.conflist")
			generator, err := newConflistGenerator(path, cniConflistScenario(scenario), clientEndpoint(true, creds.Client))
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
