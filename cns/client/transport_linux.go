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
	var ipamTransport *http.Transport
	if mtls == nil {
		ipamTransport = tcpTransport.Clone()
	} else {
		cfg, err := mtls.Load()
		if err != nil {
			return nil, fmt.Errorf("loading IPAM client credentials: %w", err)
		}
		// Do not inherit a proxy, custom TLS dialer or trust roots from the TCP transport.
		ipamTransport = &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
	}
	var unixDialer net.Dialer
	ipamTransport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return unixDialer.DialContext(ctx, "unix", socketPath)
	}
	return ipamTransport, nil
}
