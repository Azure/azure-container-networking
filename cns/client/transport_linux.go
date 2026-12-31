//go:build linux

package client

import (
	"context"
	"crypto/tls"
	stderrors "errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"github.com/Azure/azure-container-networking/cns/ipamtls"
)

var (
	errRelativeUnixSocket = stderrors.New("cns Unix socket path must be absolute")
	errMissingIPAMTLS     = stderrors.New("missing mTLS configuration for the IPAM socket")
	errMissingTCP         = stderrors.New("missing default TCP transport")
	errIPAMRequiresHTTPS  = stderrors.New("IPAM mTLS requires HTTPS")
	errTooManyRedirects   = stderrors.New("stopped after 10 redirects")
)

func newUnixIPAMTransport(socketPath string, tcpTransport *http.Transport) (http.RoundTripper, error) {
	if !filepath.IsAbs(socketPath) {
		return nil, fmt.Errorf("%w: %q", errRelativeUnixSocket, socketPath)
	}
	if filepath.Clean(socketPath) == ipamtls.SocketPath {
		return nil, errMissingIPAMTLS
	}
	ipamTransport := tcpTransport.Clone()
	var unixDialer net.Dialer
	ipamTransport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return unixDialer.DialContext(ctx, "unix", socketPath)
	}
	return ipamTransport, nil
}

func newIPAMTLSClient(baseURL, socketPath string, loadTLS tlsLoader, requestTimeout time.Duration) (*Client, error) {
	if !filepath.IsAbs(socketPath) {
		return nil, fmt.Errorf("%w: %q", errRelativeUnixSocket, socketPath)
	}
	tcp := http.DefaultTransport
	if tcp == nil || tcp == (*http.Transport)(nil) {
		return nil, errMissingTCP
	}
	routes, err := clientRoutes(baseURL, tcpPaths)
	if err != nil {
		return nil, err
	}
	for path := range ipamPaths {
		routes[path] = url.URL{Scheme: "https", Host: "localhost", Path: path}
	}

	httpClient := &http.Client{
		Timeout:       requestTimeout,
		Transport:     &routeTransport{tcp: tcp, ipam: newIPAMTLSTransport(socketPath, loadTLS)},
		CheckRedirect: checkIPAMRedirect,
	}
	return &Client{
		client:       httpClient,
		routes:       routes,
		releaseError: func(err error) error { return fmt.Errorf("releasing IPs over mTLS: %w", err) },
	}, nil
}

// Do not inherit proxies or custom dialers from the TCP transport.
func newIPAMTLSTransport(socketPath string, loadTLS tlsLoader) *http.Transport {
	return &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errIPAMRequiresHTTPS
		},
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			// net/http can keep a dial alive after the request ends.
			ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
			defer cancel()
			var dialer net.Dialer
			conn, err := dialer.DialContext(ctx, "unix", socketPath)
			if err != nil {
				// Only a failed Unix dial permits deferred DEL.
				return nil, NewConnectionFailureErr(err)
			}
			config, err := loadTLS()
			if err != nil {
				_ = conn.Close()
				return nil, err
			}
			secure := tls.Client(conn, config)
			if err := secure.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("IPAM TLS handshake: %w", err)
			}
			return secure, nil
		},
	}
}

func checkIPAMRedirect(req *http.Request, via []*http.Request) error {
	_, fromIPAM := ipamPaths[via[0].URL.Path]
	_, toIPAM := ipamPaths[req.URL.Path]
	if fromIPAM || toIPAM {
		return http.ErrUseLastResponse
	}
	// Match the default net/http redirect limit for TCP.
	if len(via) >= 10 {
		return errTooManyRedirects
	}
	return nil
}
