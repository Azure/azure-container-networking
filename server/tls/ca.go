package tls

import (
	"crypto/x509"
	"os"

	"github.com/pkg/errors"
)

// LoadRootCAs returns a new trust pool with only the certificates from path.
func LoadRootCAs(path string) (*x509.CertPool, error) {
	caPEM, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read mTLS CA file")
	}
	rootCAs := x509.NewCertPool()
	if !rootCAs.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("mTLS CA file contains no valid PEM certificates")
	}
	return rootCAs, nil
}
