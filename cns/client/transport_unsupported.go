//go:build !linux

package client

import (
	"errors"
	"net/http"
	"time"
)

var errUnsupportedUnixSocket = errors.New("CNS Unix sockets are not supported on this platform")

func newUnixIPAMTransport(string, *http.Transport) (http.RoundTripper, error) {
	return nil, errUnsupportedUnixSocket
}

func newIPAMTLSClient(string, string, tlsLoader, time.Duration) (*Client, error) {
	return nil, errUnsupportedUnixSocket
}
