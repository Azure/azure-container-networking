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
	"sync"

	"github.com/Azure/azure-container-networking/cns/ipamtls"
)

var errRelativeUnixSocket = stderrors.New("cns Unix socket path must be absolute")

func newUnixIPAMTransport(socketPath string, tcpTransport *http.Transport, mtls *ipamtls.ClientConfig) (http.RoundTripper, error) {
	if !filepath.IsAbs(socketPath) {
		return nil, fmt.Errorf("%w: %q", errRelativeUnixSocket, socketPath)
	}
	var unixDialer net.Dialer
	if mtls != nil {
		if err := mtls.Validate(); err != nil {
			return nil, err
		}
		// Dial first so DEL can queue a release before CNS restores the boot credentials.
		load := sync.OnceValues(mtls.TLSConfig)
		return &http.Transport{
			IdleConnTimeout: tcpTransport.IdleConnTimeout,
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, stderrors.New("IPAM mTLS requires HTTPS")
			},
			DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				conn, err := unixDialer.DialContext(ctx, "unix", socketPath)
				if err != nil {
					return nil, &ConnectionFailureErr{cause: err}
				}
				cfg, err := load()
				if err != nil {
					_ = conn.Close()
					return nil, err
				}
				secure := tls.Client(conn, cfg)
				handshake, cancel := context.WithTimeout(ctx, DefaultTimeout)
				defer cancel()
				if err := secure.HandshakeContext(handshake); err != nil {
					_ = conn.Close()
					return nil, fmt.Errorf("IPAM TLS handshake: %w", err)
				}
				return secure, nil
			},
		}, nil
	}
	ipamTransport := tcpTransport.Clone()
	ipamTransport.Proxy = nil
	ipamTransport.DialTLS = nil
	ipamTransport.DialTLSContext = nil
	ipamTransport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return unixDialer.DialContext(ctx, "unix", socketPath)
	}
	return ipamTransport, nil
}
