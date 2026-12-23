// Package ipamtls manages the credentials for the CNS IPAM Unix socket.
package ipamtls

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	SocketPath        = "/var/run/azure-cns/cns-mtls.sock"
	defaultServerName = "cns-ipam.local"
)

// Settings holds the IPAMTLS section of the CNS configuration.
type Settings struct {
	TLSCertificatePath       string
	TLSClientCertificatePath string
	TLSCAFilePath            string
	ServerName               string
}

// ClientConfig contains only the fields that CNS publishes to the CNI.
type ClientConfig struct {
	ClientCertPath string `json:"clientCertPath"`
	CAFilePath     string `json:"caFilePath"`
	ServerName     string `json:"serverName"`
}

// Credentials binds the listener to the CNI identity that CNS validated at startup.
type Credentials struct {
	Server *tls.Config
	Client *ClientConfig
}

func (s Settings) external() bool {
	return s.TLSCertificatePath != "" || s.TLSClientCertificatePath != "" || s.TLSCAFilePath != ""
}

func validateName(name string) error {
	if _, err := netip.ParseAddr(name); err == nil || len(validation.IsDNS1123Subdomain(strings.ToLower(name))) != 0 {
		return fmt.Errorf("invalid IPAM server DNS name %q", name)
	}
	return nil
}

// Validate checks the CNI configuration before the client connects to the socket.
func (c ClientConfig) Validate() error {
	if !filepath.IsAbs(c.ClientCertPath) || !filepath.IsAbs(c.CAFilePath) {
		return errors.New("IPAM client certificate and CA paths must be absolute")
	}
	return validateName(c.ServerName)
}

// TLSConfig uses only the configured IPAM CA. It never adds system roots.
func (c ClientConfig) TLSConfig() (*tls.Config, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	roots, err := readCA(c.CAFilePath)
	if err != nil {
		return nil, fmt.Errorf("loading IPAM CA: %w", err)
	}
	client, err := readIdentity(c.ClientCertPath, roots, x509.ExtKeyUsageClientAuth, "")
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

func (s Settings) load() (Credentials, error) {
	client := &ClientConfig{
		ClientCertPath: s.TLSClientCertificatePath,
		CAFilePath:     s.TLSCAFilePath,
		ServerName:     s.ServerName,
	}
	clientTLS, err := client.TLSConfig()
	if err != nil {
		return Credentials{}, err
	}
	server, err := readIdentity(s.TLSCertificatePath, clientTLS.RootCAs, x509.ExtKeyUsageServerAuth, s.ServerName)
	if err != nil {
		return Credentials{}, fmt.Errorf("loading IPAM server certificate: %w", err)
	}
	clientKey := clientTLS.Certificates[0].Leaf.RawSubjectPublicKeyInfo
	if bytes.Equal(clientKey, server.Leaf.RawSubjectPublicKeyInfo) {
		return Credentials{}, errors.New("IPAM client and server must use different keys")
	}
	return Credentials{Client: client, Server: &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{server},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clientTLS.RootCAs,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.VerifiedChains) == 0 || !bytes.Equal(cs.VerifiedChains[0][0].RawSubjectPublicKeyInfo, clientKey) {
				return errors.New("IPAM client key does not match the configured CNI key")
			}
			return nil
		},
	}}, nil
}

func readCA(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	for {
		block, rest := pem.Decode(data)
		if block == nil || block.Type != "CERTIFICATE" {
			return nil, errors.New("expected CA certificates in PEM format")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		if !cert.IsCA {
			return nil, errors.New("expected a CA certificate")
		}
		roots.AddCert(cert)
		data = bytes.TrimSpace(rest)
		if len(data) == 0 {
			return roots, nil
		}
	}
}

func readIdentity(path string, roots *x509.CertPool, usage x509.ExtKeyUsage, name string) (tls.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return tls.Certificate{}, err
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf := pair.Leaf
	if leaf == nil {
		leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return tls.Certificate{}, err
		}
		pair.Leaf = leaf
	}
	// x509.Verify also accepts certificates without a role restriction.
	if leaf.IsCA || len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != usage {
		return tls.Certificate{}, errors.New("certificate lacks a dedicated endpoint role")
	}
	intermediates := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return tls.Certificate{}, err
		}
		intermediates.AddCert(cert)
	}
	_, err = leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{usage}, DNSName: name,
	})
	if err != nil {
		return tls.Certificate{}, err
	}
	return pair, nil
}
