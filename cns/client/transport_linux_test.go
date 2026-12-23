//go:build linux

package client

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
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
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/internal/ipamtlstest"
	"github.com/stretchr/testify/require"
)

func TestIPAMMTLS(t *testing.T) {
	authority := ipamtlstest.New(t)
	credentials, err := ipamtls.Prepare(authority.Settings, false)
	require.NoError(t, err)
	var tcpRequests, unixRequests atomic.Int32
	tcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tcpRequests.Add(1)
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(tcp.Close)
	socket := filepath.Join(t.TempDir(), "cns-mtls.sock")
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	var redirect atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unixRequests.Add(1)
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			http.Error(w, "missing client", http.StatusUnauthorized)
			return
		}
		if redirect.Load() {
			http.Redirect(w, r, tcp.URL+"/other", http.StatusTemporaryRedirect)
			return
		}
		_, _ = io.WriteString(w, "{}")
	})}
	go func() { _ = srv.Serve(tls.NewListener(l, credentials.Server)) }()
	t.Cleanup(func() { _ = srv.Close() })

	c, err := NewWithIPAMTransport(tcp.URL, socket, credentials.Client, time.Second)
	require.NoError(t, err)
	_, err = c.RequestIPAddress(t.Context(), cns.IPConfigRequest{})
	require.NoError(t, err)
	_, err = c.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.NoError(t, err)
	require.NoError(t, c.ReleaseIPAddress(t.Context(), cns.IPConfigRequest{}))
	require.NoError(t, c.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	require.EqualValues(t, 4, unixRequests.Load())
	_, err = c.NumOfCPUCores(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, tcpRequests.Load())

	other := authority.Issue(t, time.Now().Add(time.Hour), x509.ExtKeyUsageClientAuth)
	for _, tt := range []struct {
		name   string
		client ipamtls.ClientConfig
	}{
		{"unrecognized key from same CA", ipamtls.ClientConfig{ClientCertPath: other, CAFilePath: credentials.Client.CAFilePath, ServerName: credentials.Client.ServerName}},
		{"wrong name", ipamtls.ClientConfig{ClientCertPath: credentials.Client.ClientCertPath, CAFilePath: credentials.Client.CAFilePath, ServerName: "wrong.local"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			otherClient, err := NewWithIPAMTransport(tcp.URL, socket, &tt.client, time.Second)
			require.NoError(t, err)
			err = otherClient.ReleaseIPs(t.Context(), cns.IPConfigsRequest{})
			require.Error(t, err)
			var down *ConnectionFailureErr
			require.False(t, errors.As(err, &down))
		})
	}
	require.EqualValues(t, 4, unixRequests.Load())
	redirect.Store(true)
	require.Error(t, c.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	require.EqualValues(t, 5, unixRequests.Load())
	require.NoError(t, srv.Close())
	var down *ConnectionFailureErr
	require.ErrorAs(t, c.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}), &down)
	require.EqualValues(t, 1, tcpRequests.Load())
	_, err = NewWithIPAMTransport("", "", credentials.Client, time.Second)
	require.Error(t, err)
	_, err = NewWithUnixSocket("", ipamtls.SocketPath, time.Second)
	require.Error(t, err)
}

func TestNewWithUnixSocketPrefersUnixSocket(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "cns.sock")
	var unixRequests atomic.Int32
	startUnixHTTPServer(t, socketPath, ipConfigsHandler(&unixRequests))

	var tcpRequests atomic.Int32
	tcpServer := httptest.NewServer(ipConfigsHandler(&tcpRequests))
	t.Cleanup(tcpServer.Close)

	client, err := NewWithUnixSocket(tcpServer.URL, socketPath, time.Second)
	require.NoError(t, err)

	_, err = client.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.NoError(t, err)
	require.EqualValues(t, 1, unixRequests.Load())
	require.Zero(t, tcpRequests.Load())
}

func TestNewWithUnixSocketKeepsNonIPAMRoutesOnTCP(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "cns.sock")
	var unixRequests atomic.Int32
	startUnixHTTPServer(t, socketPath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		unixRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))

	var tcpRequests atomic.Int32
	tcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tcpRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(tcpServer.Close)

	client, err := NewWithUnixSocket(tcpServer.URL, socketPath, time.Second)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tcpServer.URL+cns.GetNetworkContainerByOrchestratorContext, http.NoBody)
	require.NoError(t, err)
	response, err := client.client.Do(req)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.EqualValues(t, 1, tcpRequests.Load())
	require.Zero(t, unixRequests.Load())
}

func TestNewWithUnixSocketDoesNotFallBackToTCP(t *testing.T) {
	tests := []struct {
		name        string
		preparePath func(*testing.T, string)
	}{
		{name: "missing socket"},
		{
			name: "stale socket",
			preparePath: func(t *testing.T, socketPath string) {
				t.Helper()
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
				require.NoError(t, err)
				listener.SetUnlinkOnClose(false)
				require.NoError(t, listener.Close())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			socketPath := filepath.Join(t.TempDir(), "cns.sock")
			if tt.preparePath != nil {
				tt.preparePath(t, socketPath)
			}

			var tcpRequests atomic.Int32
			tcpServer := httptest.NewServer(ipConfigsHandler(&tcpRequests))
			t.Cleanup(tcpServer.Close)

			client, err := NewWithUnixSocket(tcpServer.URL, socketPath, time.Second)
			require.NoError(t, err)

			_, err = client.RequestIPs(t.Context(), cns.IPConfigsRequest{})
			require.Error(t, err)
			err = client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{})
			var connErr *ConnectionFailureErr
			require.ErrorAs(t, err, &connErr)
			require.Zero(t, tcpRequests.Load())
		})
	}
}

func TestNewWithUnixSocketDoesNotReplayAfterUnixConnect(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "cns.sock")
	unixListener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	require.NoError(t, err)
	unixListener.SetUnlinkOnClose(false)
	t.Cleanup(func() {
		_ = unixListener.Close()
		_ = os.Remove(socketPath)
	})

	requestReceived := make(chan struct{})
	go func() {
		conn, acceptErr := unixListener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()

		req, readErr := http.ReadRequest(bufio.NewReader(conn))
		if readErr != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		_ = req.Body.Close()
		close(requestReceived)
		_ = unixListener.Close()
	}()

	var tcpRequests atomic.Int32
	tcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tcpRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(tcpServer.Close)

	client, err := NewWithUnixSocket(tcpServer.URL, socketPath, time.Second)
	require.NoError(t, err)

	// RequestIPs releases after an error. Neither the request nor that release may reach TCP.
	_, err = client.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.Error(t, err)
	require.Eventually(t, func() bool {
		select {
		case <-requestReceived:
			return true
		default:
			return false
		}
	}, time.Second, time.Millisecond)
	require.Zero(t, tcpRequests.Load())
}

func TestNewWithUnixSocketRejectsRelativePath(t *testing.T) {
	_, err := NewWithUnixSocket("", "cns.sock", time.Second)
	require.Error(t, err)
}

func TestNewWithUnixSocketRejectsCustomRoundTripper(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	for _, tt := range []struct {
		name      string
		transport http.RoundTripper
	}{
		{name: "custom transport", transport: &routeTransport{}},
		{name: "nil transport"},
		{name: "typed nil transport", transport: (*http.Transport)(nil)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			http.DefaultTransport = tt.transport
			_, err := NewWithUnixSocket("", filepath.Join(t.TempDir(), "cns.sock"), time.Second)
			require.Error(t, err)
			_, err = NewWithUnixSocket("", "", time.Second)
			require.NoError(t, err)
		})
	}
}

func TestNewWithUnixSocketRoutesAllIPAMPaths(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "cns.sock")
	var unixRequests atomic.Int32
	startUnixHTTPServer(t, socketPath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		unixRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	var tcpRequests atomic.Int32
	server := httptest.NewServer(ipConfigsHandler(&tcpRequests))
	t.Cleanup(server.Close)

	client, err := NewWithUnixSocket(server.URL, socketPath, time.Second)
	require.NoError(t, err)
	for _, route := range []string{cns.RequestIPConfig, cns.RequestIPConfigs, cns.ReleaseIPConfig, cns.ReleaseIPConfigs} {
		t.Run(route, func(t *testing.T) {
			req, requestErr := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+route, http.NoBody)
			require.NoError(t, requestErr)
			response, responseErr := client.client.Do(req)
			require.NoError(t, responseErr)
			require.NoError(t, response.Body.Close())
			require.Equal(t, http.StatusNoContent, response.StatusCode)
		})
	}
	require.EqualValues(t, 4, unixRequests.Load())
	require.Zero(t, tcpRequests.Load())
}

func startUnixHTTPServer(t *testing.T, socketPath string, handler http.Handler) {
	t.Helper()

	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(t.Context(), "unix", socketPath)
	require.NoError(t, err)

	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	go func() {
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		_ = server.Close()
	})
}

func ipConfigsHandler(requests *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != cns.RequestIPConfigs {
			http.NotFound(w, req)
			return
		}

		requests.Add(1)
		w.Header().Set("Content-Type", contentTypeJSON)
		_, _ = io.WriteString(w, `{"response":{"ReturnCode":0}}`)
	})
}
