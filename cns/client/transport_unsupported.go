//go:build !linux

package client

import (
	"errors"
	"net/http"

	"github.com/Azure/azure-container-networking/cns/ipamtls"
)

var errUnsupportedUnixSocket = errors.New("CNS Unix sockets are not supported on this platform")

func newUnixIPAMTransport(string, *http.Transport, *ipamtls.ClientConfig) (http.RoundTripper, error) {
	return nil, errUnsupportedUnixSocket
}
