package tls

import (
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

// RootCAsFromFile creates a separate trust pool for each caller.
func RootCAsFromFile(path string) (*x509.CertPool, error) {
	caPEM, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read mTLS CA file: %w", err)
	}
	return RootCAsFromPEM(caPEM)
}

// RootCAsFromPEM trusts only certificates from the supplied bundle.
func RootCAsFromPEM(caPEM []byte) (*x509.CertPool, error) {
	rootCAs := x509.NewCertPool()
	if !rootCAs.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("mTLS CA file contains no valid PEM certificates")
	}
	return rootCAs, nil
}
