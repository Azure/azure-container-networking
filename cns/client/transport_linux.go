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
	"time"
)

var errRelativeUnixSocket = stderrors.New("cns Unix socket path must be absolute")

func newUnixIPAMTransport(socketPath string, loadTLS tlsLoader) (*http.Transport, error) {
	if !filepath.IsAbs(socketPath) {
		return nil, fmt.Errorf("%w: %q", errRelativeUnixSocket, socketPath)
	}
	var unixDialer net.Dialer
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return unixDialer.DialContext(ctx, "unix", socketPath)
	}
	// Do not inherit proxies or custom TLS dialers from the TCP transport.
	if loadTLS == nil {
		return &http.Transport{
			DialContext:         dial,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		}, nil
	}
	return &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, stderrors.New("IPAM mTLS requires HTTPS")
		},
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			// The HTTP transport can keep a dial alive after the request ends.
			ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
			defer cancel()
			// DEL can arrive while both the socket and credentials are absent.
			conn, err := dial(ctx, network, addr)
			if err != nil {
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
	}, nil
}
