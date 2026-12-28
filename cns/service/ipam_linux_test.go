package main

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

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

func TestIPAMDisabled(t *testing.T) {
	for _, key := range []string{configuration.EnvIPAMGenerateMTLSCerts, configuration.EnvIPAMEnforceMTLS} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	prepare := func(ipamtls.Files, bool) (ipamtls.Credentials, error) {
		t.Fatal("disabled IPAM mTLS must not access credentials")
		return ipamtls.Credentials{}, nil
	}
	endpoint, err := configureIPAM(zap.NewNop(), false, false, ipamtls.Files{}, prepare)
	require.NoError(t, err)
	require.Empty(t, endpoint)

	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "false")
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "false")
	endpoint, err = configureIPAM(zap.NewNop(), true, false, ipamtls.Files{}, prepare)
	require.NoError(t, err)
	require.Equal(t, ipamEndpoint{path: restserver.IPAMUnixSocketPath}, endpoint)
}

func TestIPAMInvalidConfiguration(t *testing.T) {
	files, _ := ipamtest.Certificates(t)
	const on, off = "true", "false"
	for _, tc := range []struct {
		name, generate, enforce string
		socket, conflist        bool
	}{
		{"empty generation flag", "", off, true, true},
		{"invalid enforcement flag", off, "invalid", true, true},
		{"external files with generation", on, off, false, false},
		{"no socket", off, on, false, true},
		{"no conflist", off, on, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, tc.generate)
			t.Setenv(configuration.EnvIPAMEnforceMTLS, tc.enforce)
			_, err := configureIPAM(zap.NewNop(), tc.socket, tc.conflist, files, ipamtls.Prepare)
			require.Error(t, err)
		})
	}
}

func TestIPAMGeneration(t *testing.T) {
	files, _ := ipamtest.Certificates(t)
	prepared, err := ipamtls.Prepare(files, false)
	require.NoError(t, err)
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "true")
	for _, tc := range []struct {
		name            string
		socket, enforce bool
		prepErr         error
		want            ipamEndpoint
	}{
		{"prepare without a listener", false, false, nil, ipamEndpoint{}},
		{"keep plaintext", true, false, nil, ipamEndpoint{path: restserver.IPAMUnixSocketPath}},
		{"warn without enforcement", false, false, os.ErrPermission, ipamEndpoint{}},
		{"stop with enforcement", true, true, os.ErrPermission, ipamEndpoint{}},
		{"prepare and enforce", true, true, nil, ipamEndpoint{path: ipamtls.SocketPath, credentials: prepared}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(configuration.EnvIPAMEnforceMTLS, strconv.FormatBool(tc.enforce))
			core, logs := observer.New(zap.WarnLevel)
			calls := 0
			got, err := configureIPAM(zap.New(core), tc.socket, tc.enforce, ipamtls.Files{}, func(_ ipamtls.Files, generate bool) (ipamtls.Credentials, error) {
				calls++
				require.True(t, generate)
				return prepared, tc.prepErr
			})
			require.Equal(t, 1, calls)
			if tc.enforce && tc.prepErr != nil {
				require.ErrorIs(t, err, tc.prepErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.prepErr != nil, logs.FilterLevelExact(zap.WarnLevel).Len() != 0)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestIPAMWatcherUsesStartupCredentials(t *testing.T) {
	t.Setenv(configuration.EnvIPAMGenerateMTLSCerts, "false")
	t.Setenv(configuration.EnvIPAMEnforceMTLS, "true")
	t.Setenv(envVarEnableCNIConflistGeneration, "")
	files, _ := ipamtest.Certificates(t)
	endpoint, err := configureIPAM(zap.NewNop(), true, conflistEnabled(false), files, ipamtls.Prepare)
	require.NoError(t, err)
	require.Equal(t, ipamtls.SocketPath, endpoint.path)
	require.Equal(t, files.TLSClientCertificatePath, endpoint.credentials.Client.ClientCertPath)
	require.NoError(t, os.Remove(files.TLSCAFilePath))
	require.NoError(t, os.Remove(files.TLSClientCertificatePath))

	endpoint.path = filepath.Join(t.TempDir(), "ipam.sock")
	client, err := endpoint.newPodDeleteClient()
	require.NoError(t, err)
	var listen net.ListenConfig
	l, err := listen.Listen(t.Context(), "unix", endpoint.path)
	require.NoError(t, err)
	s := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, cns.ReleaseIPConfigs, r.URL.Path)
		assert.NotNil(t, r.TLS)
		_, _ = io.WriteString(w, `{}`)
	})}
	go func() { _ = s.Serve(tls.NewListener(l, endpoint.credentials.Server)) }()
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
}
