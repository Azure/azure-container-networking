//go:build linux

package client

import (
	"context"
	"crypto/tls"
	stderrors "errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"

	"github.com/Azure/azure-container-networking/cns/ipamtls"
)

var errRelativeUnixSocket = stderrors.New("cns Unix socket path must be absolute")

func newUnixIPAMTransport(socketPath string, mtls *ipamtls.ClientConfig) (http.RoundTripper, error) {
	if !filepath.IsAbs(socketPath) {
		return nil, fmt.Errorf("%w: %q", errRelativeUnixSocket, socketPath)
	}
	var unixDialer net.Dialer
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return unixDialer.DialContext(ctx, "unix", socketPath)
	}
	// Do not inherit proxies or custom TLS dialers from the TCP transport.
	if mtls == nil {
		return &http.Transport{DialContext: dial}, nil
	}
	cfg := *mtls
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, stderrors.New("IPAM mTLS requires HTTPS")
		},
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			// The HTTP transport can keep a dial alive after the request ends.
			ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
			defer cancel()
			// After a reboot, DEL can arrive before CNS creates the credentials.
			conn, err := dial(ctx, network, addr)
			if err != nil {
				return nil, NewConnectionFailureErr(err)
			}
			config, err := cfg.TLSConfig()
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
	}, nil
}
