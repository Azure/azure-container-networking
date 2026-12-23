//go:build linux

package client

import (
	"bufio"
	"crypto/tls"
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
	"github.com/Azure/azure-container-networking/internal/ipamtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIPAMMTLSRoutes(t *testing.T) {
	files, other := ipamtest.Certificates(t)
	creds, err := ipamtls.Prepare(files, false)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "mtls.sock")
	var tcp, unix atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tcp.Add(1)
		assert.Equal(t, cns.GetNetworkContainerByOrchestratorContext, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	client, err := NewWithIPAM(server.URL, path, creds.Client, time.Second)
	require.NoError(t, err)
	var listen net.ListenConfig
	l, err := listen.Listen(t.Context(), "unix", path)
	require.NoError(t, err)
	var redirect atomic.Bool
	var legacy atomic.Bool
	var disconnect atomic.Bool
	s := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unix.Add(1)
		assert.NotNil(t, r.TLS)
		if disconnect.Load() {
			_, _ = io.Copy(io.Discard, r.Body)
			panic(http.ErrAbortHandler)
		}
		if legacy.Load() && (r.URL.Path == cns.RequestIPConfigs || r.URL.Path == cns.ReleaseIPConfigs) {
			http.NotFound(w, r)
			return
		}
		if redirect.Load() {
			http.Redirect(w, r, server.URL+"/redirect", http.StatusTemporaryRedirect)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	})}
	go func() { _ = s.Serve(tls.NewListener(l, creds.Server)) }()
	t.Cleanup(func() { _ = s.Close() })
	_, err = client.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.NoError(t, err)
	require.NoError(t, client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	_, err = client.RequestIPAddress(t.Context(), cns.IPConfigRequest{})
	require.NoError(t, err)
	require.NoError(t, client.ReleaseIPAddress(t.Context(), cns.IPConfigRequest{}))
	assert.EqualValues(t, 4, unix.Load())
	redirect.Store(true)
	require.Error(t, client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}))
	assert.EqualValues(t, 5, unix.Load())

	for _, tc := range []struct {
		name, file, serverName string
	}{
		{"different client from same CA", other, files.ServerName},
		{"wrong server name", files.TLSClientCertificatePath, "wrong.test"},
		{"missing credential", filepath.Join(t.TempDir(), "missing"), files.ServerName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := *creds.Client
			cfg.ClientCertPath, cfg.ServerName = tc.file, tc.serverName
			invalid, err := NewWithIPAM(server.URL, path, &cfg, time.Second)
			require.NoError(t, err)
			err = invalid.ReleaseIPs(t.Context(), cns.IPConfigsRequest{})
			require.Error(t, err)
			assert.False(t, IsUnsupportedAPI(err))
			var deferred *ConnectionFailureErr
			assert.False(t, errors.As(err, &deferred))
		})
	}
	assert.EqualValues(t, 5, unix.Load())
	redirect.Store(false)
	legacy.Store(true)
	_, err = client.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.True(t, IsUnsupportedAPI(err))
	_, err = client.RequestIPAddress(t.Context(), cns.IPConfigRequest{})
	require.NoError(t, err)
	require.True(t, IsUnsupportedAPI(client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{})))
	require.NoError(t, client.ReleaseIPAddress(t.Context(), cns.IPConfigRequest{}))
	assert.EqualValues(t, 9, unix.Load())

	disconnect.Store(true)
	err = client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{})
	require.Error(t, err)
	var deferred *ConnectionFailureErr
	assert.False(t, errors.As(err, &deferred))
	assert.False(t, IsUnsupportedAPI(err))
	assert.EqualValues(t, 10, unix.Load())
	assert.Zero(t, tcp.Load())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+cns.GetNetworkContainerByOrchestratorContext, http.NoBody)
	require.NoError(t, err)
	resp, err := client.client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.EqualValues(t, 1, tcp.Load())
}

func TestIPAMMTLSDeferredDelete(t *testing.T) {
	dir := t.TempDir()
	cfg := &ipamtls.ClientConfig{
		ClientCertPath: filepath.Join(dir, "client.pem"), CAFilePath: filepath.Join(dir, "ca.pem"), ServerName: "ipam.test",
	}
	_, err := NewWithIPAM("", "", cfg, time.Second)
	require.Error(t, err)
	_, err = NewWithIPAM("", ipamtls.SocketPath, nil, time.Second)
	require.Error(t, err)
	client, err := NewWithIPAM("", filepath.Join(dir, "missing.sock"), cfg, time.Second)
	require.NoError(t, err)
	var deferred *ConnectionFailureErr
	require.ErrorAs(t, client.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}), &deferred)
	require.ErrorAs(t, client.ReleaseIPAddress(t.Context(), cns.IPConfigRequest{}), &deferred)
}

func TestIPAMMTLSAddCleanup(t *testing.T) {
	for _, tc := range []struct {
		name, request, release string
	}{
		{"plural", cns.RequestIPConfigs, cns.ReleaseIPConfigs},
		{"legacy", cns.RequestIPConfig, cns.ReleaseIPConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, _ := ipamtest.Certificates(t)
			creds, err := ipamtls.Prepare(files, false)
			require.NoError(t, err)
			path := filepath.Join(t.TempDir(), "ipam.sock")
			var listen net.ListenConfig
			l, err := listen.Listen(t.Context(), "unix", path)
			require.NoError(t, err)
			var adds, releases atomic.Int32
			s := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case tc.request:
					adds.Add(1)
					_, _ = io.Copy(io.Discard, r.Body)
					// A lost response triggers cleanup in the same CNI invocation.
					assert.NoError(t, os.Remove(files.TLSClientCertificatePath))
					panic(http.ErrAbortHandler)
				case tc.release:
					releases.Add(1)
					_, _ = io.WriteString(w, `{}`)
				default:
					t.Errorf("unexpected IPAM request: %s", r.URL.Path)
				}
			})}
			go func() { _ = s.Serve(tls.NewListener(l, creds.Server)) }()
			t.Cleanup(func() { _ = s.Close() })
			client, err := NewWithIPAM("", path, creds.Client, time.Second)
			require.NoError(t, err)
			if tc.request == cns.RequestIPConfigs {
				_, err = client.RequestIPs(t.Context(), cns.IPConfigsRequest{})
			} else {
				_, err = client.RequestIPAddress(t.Context(), cns.IPConfigRequest{})
			}
			require.Error(t, err)
			require.EqualValues(t, 1, adds.Load())
			require.EqualValues(t, 1, releases.Load())

			next, err := NewWithIPAM("", path, creds.Client, time.Second)
			require.NoError(t, err)
			require.ErrorIs(t, next.ReleaseIPs(t.Context(), cns.IPConfigsRequest{}), os.ErrNotExist)
		})
	}
}

func TestUnixClientRejectsRedirectIntoIPAM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ipam.sock")
	var unix atomic.Int32
	startUnixHTTPServer(t, path, ipConfigsHandler(&unix))
	tcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case cns.EndpointAPI:
			http.Redirect(w, r, cns.RequestIPConfigs, http.StatusTemporaryRedirect)
		case cns.GetAllNetworkContainers:
			http.Redirect(w, r, cns.GetNetworkContainerByOrchestratorContext, http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(tcp.Close)
	client, err := NewWithUnixSocket(tcp.URL, path, time.Second)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, route string
		wantStatus  int
	}{
		{"TCP to IPAM", cns.EndpointAPI, http.StatusTemporaryRedirect},
		{"TCP to TCP", cns.GetAllNetworkContainers, http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tcp.URL+tc.route, http.NoBody)
			require.NoError(t, err)
			resp, err := client.client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, tc.wantStatus, resp.StatusCode)
			require.Zero(t, unix.Load())
		})
	}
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

type countingTransport struct {
	http.RoundTripper
	requests atomic.Int32
}

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.requests.Add(1)
	return c.RoundTripper.RoundTrip(req)
}

func TestNewWithUnixSocketAcceptsWrappedTCP(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	tcp := &countingTransport{RoundTripper: original}
	http.DefaultTransport = tcp
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "ipam.sock")
	var requests atomic.Int32
	startUnixHTTPServer(t, path, ipConfigsHandler(&requests))
	client, err := NewWithUnixSocket(server.URL, path, time.Second)
	require.NoError(t, err)
	_, err = client.RequestIPs(t.Context(), cns.IPConfigsRequest{})
	require.NoError(t, err)
	assert.EqualValues(t, 1, requests.Load())
	assert.Zero(t, tcp.requests.Load())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+cns.EndpointAPI, http.NoBody)
	require.NoError(t, err)
	resp, err := client.client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.EqualValues(t, 1, tcp.requests.Load())
}

func TestNewWithUnixSocketRejectsNilTransport(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	for _, tt := range []struct {
		name      string
		transport http.RoundTripper
	}{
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
