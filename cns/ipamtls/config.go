// Package ipamtls manages the credentials for the Linux IPAM socket.
package ipamtls

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// SocketPath is reserved for authenticated IPAM requests.
	SocketPath        = "/var/run/azure-cns/cns-mtls.sock"
	defaultServerName = "cns-ipam.local"
)

// Files contains the optional IPAMTLS settings in the CNS configuration.
type Files struct {
	TLSCertificatePath       string
	TLSClientCertificatePath string
	TLSCAFilePath            string
	ServerName               string
}

// ClientConfig identifies the client credentials and the expected server name.
type ClientConfig struct {
	ClientCertPath string `json:"clientCertPath"`
	CAFilePath     string `json:"caFilePath"`
	ServerName     string `json:"serverName"`
}

type Credentials struct {
	Server    *tls.Config
	Client    *ClientConfig
	ClientTLS *tls.Config
}

var ErrInvalidConfig = errors.New("ipamtls: invalid configuration")

var (
	errRelativeClientPaths    = errors.New("IPAM client and CA paths must be absolute")
	errInvalidCAPEM           = errors.New("IPAM CA file contains no valid PEM certificates")
	errRelativeServerPath     = errors.New("IPAM server certificate path must be absolute")
	errSharedEndpointKey      = errors.New("IPAM server and client must use different keys")
	errUnexpectedClientKey    = errors.New("unexpected IPAM client key")
	errInvalidCertificateRole = errors.New("invalid IPAM certificate role")
	errMissingSeparateCA      = errors.New("IPAM certificate must chain to a separate CA")
)

func (c ClientConfig) Validate() error {
	if !filepath.IsAbs(c.ClientCertPath) || !filepath.IsAbs(c.CAFilePath) {
		return errRelativeClientPaths
	}
	return validateName(c.ServerName)
}

func validateName(name string) error {
	if _, err := netip.ParseAddr(name); err == nil || len(validation.IsDNS1123Subdomain(strings.ToLower(name))) != 0 {
		return fmt.Errorf("%w: server name must be a DNS name", ErrInvalidConfig)
	}
	return nil
}

func (c ClientConfig) TLSConfig() (*tls.Config, error) {
	load, err := c.TLSLoader()
	if err != nil {
		return nil, err
	}
	return load()
}

// TLSLoader validates the paths and server name now. The returned function
// reads the files only when the caller needs the credentials.
func (c ClientConfig) TLSLoader() (func() (*tls.Config, error), error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c.loadTLS, nil
}

func (c ClientConfig) loadTLS() (*tls.Config, error) {
	ca, err := os.ReadFile(c.CAFilePath)
	if err != nil {
		return nil, fmt.Errorf("reading IPAM CA: %w", err)
	}
	data, err := os.ReadFile(c.ClientCertPath)
	if err != nil {
		return nil, fmt.Errorf("reading IPAM client certificate: %w", err)
	}
	return c.parse(ca, data)
}

func (c ClientConfig) parse(ca, data []byte) (*tls.Config, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errInvalidCAPEM
	}
	client, err := parseEndpoint(data, roots, x509.ExtKeyUsageClientAuth, "")
	if err != nil {
		return nil, fmt.Errorf("loading IPAM client certificate: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		ServerName:   c.ServerName,
		RootCAs:      roots,
		Certificates: []tls.Certificate{client},
	}, nil
}

func (f Files) clientConfig() ClientConfig {
	return ClientConfig{ClientCertPath: f.TLSClientCertificatePath, CAFilePath: f.TLSCAFilePath, ServerName: f.ServerName}
}

func (f Files) load() (Credentials, error) {
	if f.ServerName == "" {
		f.ServerName = defaultServerName
	}
	if !filepath.IsAbs(f.TLSCertificatePath) {
		return Credentials{}, errRelativeServerPath
	}
	client, err := f.clientConfig().TLSConfig()
	if err != nil {
		return Credentials{}, err
	}
	data, err := os.ReadFile(f.TLSCertificatePath)
	if err != nil {
		return Credentials{}, fmt.Errorf("reading IPAM server certificate: %w", err)
	}
	return f.credentials(client, data)
}

func (f Files) credentials(client *tls.Config, data []byte) (Credentials, error) {
	server, err := parseEndpoint(data, client.RootCAs, x509.ExtKeyUsageServerAuth, f.ServerName)
	if err != nil {
		return Credentials{}, fmt.Errorf("loading IPAM server certificate: %w", err)
	}
	clientKey := client.Certificates[0].Leaf.RawSubjectPublicKeyInfo
	if bytes.Equal(clientKey, server.Leaf.RawSubjectPublicKeyInfo) {
		return Credentials{}, errSharedEndpointKey
	}
	c := f.clientConfig()
	return Credentials{Client: &c, ClientTLS: client, Server: &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{server},
		ClientCAs:    client.RootCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		VerifyConnection: func(state tls.ConnectionState) error {
			// An external CA can also sign certificates for other clients.
			if len(state.VerifiedChains) == 0 || !bytes.Equal(state.VerifiedChains[0][0].RawSubjectPublicKeyInfo, clientKey) {
				return errUnexpectedClientKey
			}
			return nil
		},
	}}, nil
}

func parseEndpoint(data []byte, roots *x509.CertPool, usage x509.ExtKeyUsage, name string) (tls.Certificate, error) {
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parsing key pair: %w", err)
	}
	if pair.Leaf == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("parsing leaf: %w", err)
		}
	}
	leaf := pair.Leaf
	if leaf.IsCA || !slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{usage}) ||
		(leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
		return tls.Certificate{}, errInvalidCertificateRole
	}
	intermediates := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		cert, parseErr := x509.ParseCertificate(der)
		if parseErr != nil {
			return tls.Certificate{}, fmt.Errorf("parsing intermediate certificate: %w", parseErr)
		}
		intermediates.AddCert(cert)
	}
	chains, err := leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{usage}, DNSName: name,
	})
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("verifying IPAM certificate: %w", err)
	}
	if len(chains[0]) < 2 {
		return tls.Certificate{}, errMissingSeparateCA
	}
	return pair, nil
}
