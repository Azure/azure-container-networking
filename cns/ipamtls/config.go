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

	localtls "github.com/Azure/azure-container-networking/server/tls"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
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

// ClientConfig is the only part of the credentials that CNS writes to the conflist.
type ClientConfig struct {
	ClientCertPath string `json:"clientCertPath"`
	CAFilePath     string `json:"caFilePath"`
	ServerName     string `json:"serverName"`
}

type Credentials struct {
	Server *tls.Config
	Client *ClientConfig
}

func (c ClientConfig) Validate() error {
	if !filepath.IsAbs(c.ClientCertPath) || !filepath.IsAbs(c.CAFilePath) {
		return errors.New("IPAM client and CA paths must be absolute")
	}
	if _, err := netip.ParseAddr(c.ServerName); err == nil || len(validation.IsDNS1123Subdomain(strings.ToLower(c.ServerName))) != 0 {
		return errors.New("IPAM server name must be a DNS name")
	}
	return nil
}

func (c ClientConfig) TLSConfig() (*tls.Config, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	roots, err := localtls.RootCAsFromFile(c.CAFilePath)
	if err != nil {
		return nil, err
	}
	client, err := loadEndpoint(c.ClientCertPath, roots, x509.ExtKeyUsageClientAuth, "")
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

func (f Files) load() (Credentials, error) {
	if !filepath.IsAbs(f.TLSCertificatePath) {
		return Credentials{}, errors.New("IPAM server certificate path must be absolute")
	}
	c := ClientConfig{ClientCertPath: f.TLSClientCertificatePath, CAFilePath: f.TLSCAFilePath, ServerName: f.ServerName}
	client, err := c.TLSConfig()
	if err != nil {
		return Credentials{}, err
	}
	server, err := loadEndpoint(f.TLSCertificatePath, client.RootCAs, x509.ExtKeyUsageServerAuth, c.ServerName)
	if err != nil {
		return Credentials{}, fmt.Errorf("loading IPAM server certificate: %w", err)
	}
	clientKey := client.Certificates[0].Leaf.RawSubjectPublicKeyInfo
	if bytes.Equal(clientKey, server.Leaf.RawSubjectPublicKeyInfo) {
		return Credentials{}, errors.New("IPAM server and client must use different keys")
	}
	return Credentials{Client: &c, Server: &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{server},
		ClientCAs:    client.RootCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		VerifyConnection: func(state tls.ConnectionState) error {
			// An external CA can also sign certificates for other clients.
			if len(state.VerifiedChains) == 0 || !bytes.Equal(state.VerifiedChains[0][0].RawSubjectPublicKeyInfo, clientKey) {
				return errors.New("unexpected IPAM client key")
			}
			return nil
		},
	}}, nil
}

func loadEndpoint(path string, roots *x509.CertPool, usage x509.ExtKeyUsage, name string) (tls.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("reading %s: %w", path, err)
	}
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
		return tls.Certificate{}, errors.New("invalid IPAM certificate role")
	}
	intermediates := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("parsing intermediate certificate: %w", err)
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
		return tls.Certificate{}, errors.New("IPAM certificate must chain to a separate CA")
	}
	return pair, nil
}
