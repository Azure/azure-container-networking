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

func newUnixIPAMTransport(socketPath string, mtls *ipamtls.ClientConfig) (http.RoundTripper, error) {
	if !filepath.IsAbs(socketPath) {
		return nil, fmt.Errorf("%w: %q", errRelativeUnixSocket, socketPath)
	}
	// The TCP transport can have a proxy or a custom TLS dialer.
	ipamTransport := &http.Transport{}
	if mtls != nil {
		config, err := mtls.TLSConfig()
		if err != nil {
			return nil, fmt.Errorf("configuring IPAM mTLS: %w", err)
		}
		ipamTransport.TLSClientConfig = config
		// Dial for each DEL so a stale idle connection cannot mask a missing socket.
		ipamTransport.DisableKeepAlives = true
	}
	var unixDialer net.Dialer
	ipamTransport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return unixDialer.DialContext(ctx, "unix", socketPath)
	}
	return ipamTransport, nil
}
