// Package ipamtls keeps IPAM credentials separate from the CNS TCP listener.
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

// Config holds the optional IPAMTLS section of the CNS configuration.
type Config struct {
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
	Client ClientConfig
}

func (c Config) load() (*Credentials, error) {
	client := ClientConfig{ClientCertPath: c.TLSClientCertificatePath, CAFilePath: c.TLSCAFilePath, ServerName: c.ServerName}
	if !filepath.IsAbs(c.TLSCertificatePath) || c.TLSCertificatePath == client.CAFilePath {
		return nil, errors.New("IPAM server certificate requires a separate absolute path")
	}
	clientTLS, err := client.TLSConfig()
	if err != nil {
		return nil, err
	}
	server, err := loadEndpoint(c.TLSCertificatePath, clientTLS.RootCAs, x509.ExtKeyUsageServerAuth, c.ServerName)
	if err != nil {
		return nil, fmt.Errorf("loading IPAM server certificate: %w", err)
	}
	clientKey := clientTLS.Certificates[0].Leaf.RawSubjectPublicKeyInfo
	if bytes.Equal(server.Leaf.RawSubjectPublicKeyInfo, clientKey) {
		return nil, errors.New("IPAM server and client keys must differ")
	}
	return &Credentials{
		Client: client,
		Server: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{server},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    clientTLS.RootCAs,
			VerifyConnection: func(state tls.ConnectionState) error {
				// A supplied CA can also issue certificates to other clients.
				if len(state.VerifiedChains) == 0 || !bytes.Equal(state.VerifiedChains[0][0].RawSubjectPublicKeyInfo, clientKey) {
					return errors.New("IPAM client key does not match the configured CNI key")
				}
				return nil
			},
		},
	}, nil
}

func (c ClientConfig) TLSConfig() (*tls.Config, error) {
	if !filepath.IsAbs(c.ClientCertPath) || !filepath.IsAbs(c.CAFilePath) || c.ClientCertPath == c.CAFilePath {
		return nil, errors.New("IPAM client certificate and CA require separate absolute paths")
	}
	if _, err := netip.ParseAddr(c.ServerName); err == nil || len(validation.IsDNS1123Subdomain(strings.ToLower(c.ServerName))) != 0 {
		return nil, errors.New("IPAM server name must be a DNS name")
	}
	roots, err := localtls.LoadRootCAs(c.CAFilePath)
	if err != nil {
		return nil, fmt.Errorf("loading IPAM CA: %w", err)
	}
	cert, err := loadEndpoint(c.ClientCertPath, roots, x509.ExtKeyUsageClientAuth, "")
	if err != nil {
		return nil, fmt.Errorf("loading IPAM client certificate: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		RootCAs:      roots,
		ServerName:   c.ServerName,
	}, nil
}

func loadEndpoint(path string, roots *x509.CertPool, role x509.ExtKeyUsage, name string) (tls.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("reading certificate: %w", err)
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("loading key pair: %w", err)
	}
	if pair.Leaf == nil { // GODEBUG=x509keypairleaf=0
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("parsing IPAM certificate: %w", err)
		}
	}
	leaf := pair.Leaf
	if leaf.IsCA || !slices.Contains(leaf.ExtKeyUsage, role) ||
		(leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
		return tls.Certificate{}, errors.New("invalid IPAM certificate role")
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
		Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{role}, DNSName: name,
	})
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("verifying certificate: %w", err)
	}
	if len(chains[0]) < 2 {
		return tls.Certificate{}, errors.New("IPAM certificate requires a separate CA")
	}
	return pair, nil
}
