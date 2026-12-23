//go:build linux

package client

import (
	"context"
	stderrors "errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"

	"github.com/Azure/azure-container-networking/cns/ipamtls"
)

var errRelativeUnixSocket = stderrors.New("cns Unix socket path must be absolute")

func newUnixIPAMTransport(socketPath string, tcpTransport *http.Transport, mtls *ipamtls.ClientConfig) (http.RoundTripper, error) {
	if !filepath.IsAbs(socketPath) {
		return nil, fmt.Errorf("%w: %q", errRelativeUnixSocket, socketPath)
	}
	ipamTransport := tcpTransport.Clone()
	if mtls != nil {
		cfg, err := mtls.TLSConfig()
		if err != nil {
			return nil, fmt.Errorf("configuring IPAM mTLS: %w", err)
		}
		// Do not inherit proxies, custom TLS dialers or trust from the TCP client.
		ipamTransport = &http.Transport{TLSClientConfig: cfg}
	}
	var unixDialer net.Dialer
	ipamTransport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return unixDialer.DialContext(ctx, "unix", socketPath)
	}
	return ipamTransport, nil
}
