//go:build linux

package client

import (
	"bufio"
	"crypto/tls"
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
	"github.com/stretchr/testify/require"
)

func TestIPAMMTLS(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("credential ownership requires root")
	}
	dir := t.TempDir()
	creds, err := (ipamtls.Config{}).Prepare(dir, true)
	require.NoError(t, err)
	other, err := (ipamtls.Config{}).Prepare(t.TempDir(), true)
	require.NoError(t, err)
	// Trust both issuers on the server. Only one verified key belongs to CNI.
	ca, err := os.ReadFile(other.Client.CAFilePath)
	require.NoError(t, err)
	require.True(t, creds.Server.ClientCAs.AppendCertsFromPEM(ca))
	roots, err := os.ReadFile(creds.Client.CAFilePath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(other.Client.CAFilePath, append(ca, roots...), 0o600))

	var tcp, unix atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tcp.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(dir, "ipam.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", path)
	require.NoError(t, err)
	var redirect atomic.Bool
	secure := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unix.Add(1)
		if redirect.Load() {
			http.Redirect(w, r, server.URL+"/other", http.StatusTemporaryRedirect)
			return
		}
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			http.Error(w, "no verified client", http.StatusUnauthorized)
			return
		}
		if _, ok := ipamPaths[r.URL.Path]; !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	})}
	go func() { _ = secure.Serve(tls.NewListener(listener, creds.Server)) }()
	t.Cleanup(func() { _ = secure.Close() })

	client, err := NewWithIPAM(server.URL, path, &creds.Client, time.Second)
	require.NoError(t, err)
	_, err = client.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.NoError(t, err)
	_, err = client.RequestIPAddress(t.Context(), cns.IPConfigRequest{})
	require.NoError(t, err)
	require.NoError(t, client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	require.NoError(t, client.ReleaseIPAddress(t.Context(), cns.IPConfigRequest{}))
	require.EqualValues(t, 4, unix.Load())
	redirect.Store(true)
	require.Error(t, client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	require.EqualValues(t, 5, unix.Load())
	require.Zero(t, tcp.Load())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+cns.PathDebugIPAddresses, nil)
	require.NoError(t, err)
	response, err := client.client.Do(req)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.EqualValues(t, 1, tcp.Load())

	wrongName := creds.Client
	wrongName.ServerName = "other.example"
	for _, tt := range []struct {
		name   string
		config *ipamtls.ClientConfig
	}{
		{"plaintext", nil},
		{"wrong server name", &wrongName},
		{"other verified client key", &other.Client},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bad, err := NewWithIPAM(server.URL, path, tt.config, time.Second)
			require.NoError(t, err)
			err = bad.ReleaseIPs(t.Context(), cns.IPConfigsRequest{})
			require.Error(t, err)
			var deferred *ConnectionFailureErr
			if tt.config != nil {
				require.NotErrorAs(t, err, &deferred)
			}
			require.EqualValues(t, 5, unix.Load())
			require.EqualValues(t, 1, tcp.Load())
		})
	}
	require.NoError(t, secure.Close())
	var deferred *ConnectionFailureErr
	require.ErrorAs(t, client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}), &deferred)
	require.EqualValues(t, 1, tcp.Load())
}

func TestIPAMMTLSRequiresSocketAndCredentials(t *testing.T) {
	_, err := NewWithIPAM("", "", &ipamtls.ClientConfig{}, time.Second)
	require.Error(t, err)
	_, err = NewWithIPAM("", ipamtls.SocketPath, nil, time.Second)
	require.Error(t, err)
	_, err = NewWithIPAM("", ipamtls.SocketPath, &ipamtls.ClientConfig{}, time.Second)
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
