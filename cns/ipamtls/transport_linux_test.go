//go:build integration

package ipamtls_test

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/client"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/stretchr/testify/require"
)

func fixture(t *testing.T) ipamtls.Settings {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, ipamtls.GenerateTestFiles(dir, "local.test", "test"))
	return ipamtls.Settings{
		TLSCertificatePath:       filepath.Join(dir, "server.pem"),
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"),
		TLSCAFilePath:            filepath.Join(dir, "ca.pem"),
		ServerName:               "local.test",
	}
}

func TestIPAMMTLSOverUnix(t *testing.T) {
	settings := fixture(t)
	other := fixture(t)
	// Both CAs are trusted. Only the configured CNI public key can authenticate.
	root, err := os.ReadFile(other.TLSCAFilePath)
	require.NoError(t, err)
	f, err := os.OpenFile(settings.TLSCAFilePath, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.Write(root)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	credentials, err := settings.Prepare(false)
	require.NoError(t, err)

	var tcpRequests, requests atomic.Int32
	tcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tcpRequests.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(tcp.Close)
	var status atomic.Int32
	status.Store(http.StatusOK)
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("IPAM request lacks a verified client")
		}
		requests.Add(1)
		w.Header().Set("Location", tcp.URL+"/redirect")
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, `{}`)
	})}
	socket := filepath.Join(t.TempDir(), "secure.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	go func() { _ = server.Serve(tls.NewListener(listener, credentials.Server)) }()
	t.Cleanup(func() { _ = server.Close() })
	c, err := client.NewWithIPAM(tcp.URL, socket, credentials.Client, time.Second)
	require.NoError(t, err)
	_, err = c.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.NoError(t, err)
	require.NoError(t, c.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	_, err = c.RequestIPAddress(t.Context(), cns.IPConfigRequest{})
	require.NoError(t, err)
	require.NoError(t, c.ReleaseIPAddress(t.Context(), cns.IPConfigRequest{}))
	require.EqualValues(t, 4, requests.Load())
	require.Zero(t, tcpRequests.Load())
	_, err = c.GetHomeAz(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, tcpRequests.Load())

	base, err := client.New(tcp.URL, time.Second)
	require.NoError(t, err)
	field, err := json.Marshal(credentials.Client)
	require.NoError(t, err)
	delegated, err := base.WithIPAMMTLS(socket, field)
	require.NoError(t, err)
	_, err = delegated.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.NoError(t, err)
	require.NoError(t, delegated.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	require.EqualValues(t, 6, requests.Load())
	for _, code := range []int32{http.StatusTemporaryRedirect, http.StatusNotFound} {
		status.Store(code)
		err = c.ReleaseIPs(t.Context(), cns.IPConfigsRequest{})
		require.Error(t, err)
		require.False(t, client.IsUnsupportedAPI(err))
	}
	require.EqualValues(t, 8, requests.Load())
	status.Store(http.StatusOK)

	for _, tt := range []struct {
		name   string
		change func(*ipamtls.ClientConfig)
	}{
		{"wrong server name", func(cfg *ipamtls.ClientConfig) { cfg.ServerName = "other.test" }},
		{"wrong pinned key", func(cfg *ipamtls.ClientConfig) { cfg.ClientCertPath = other.TLSClientCertificatePath }},
		{"missing key", func(cfg *ipamtls.ClientConfig) { cfg.ClientCertPath += ".missing" }},
		{"untrusted server", func(cfg *ipamtls.ClientConfig) {
			cfg.ClientCertPath = other.TLSClientCertificatePath
			cfg.CAFilePath = other.TLSCAFilePath
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := *credentials.Client
			tt.change(&cfg)
			bad, err := client.NewWithIPAM(tcp.URL, socket, &cfg, time.Second)
			require.NoError(t, err)
			err = bad.ReleaseIPs(t.Context(), cns.IPConfigsRequest{})
			require.Error(t, err)
			var down *client.ConnectionFailureErr
			require.NotErrorAs(t, err, &down)
		})
	}
	plain, err := client.NewWithUnixSocket(tcp.URL, socket, time.Second)
	require.NoError(t, err)
	require.Error(t, plain.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	require.EqualValues(t, 8, requests.Load())
	require.NoError(t, server.Close())
	require.NoError(t, os.Remove(settings.TLSClientCertificatePath))
	down, err := client.NewWithIPAM(tcp.URL, socket, credentials.Client, time.Second)
	require.NoError(t, err)
	var connErr *client.ConnectionFailureErr
	require.ErrorAs(t, down.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}), &connErr)
	require.EqualValues(t, 1, tcpRequests.Load())
}
