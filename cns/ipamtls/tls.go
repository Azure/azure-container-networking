// Package ipamtls manages the trust between CNI and the CNS IPAM Unix socket.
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
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	SocketPath        = "/var/run/azure-cns/cns-mtls.sock"
	defaultServerName = "cns-ipam.local"
)

// Settings contains only IPAM credentials. Each endpoint PEM includes its private key.
type Settings struct {
	TLSCertificatePath       string
	TLSClientCertificatePath string
	TLSCAFilePath            string
	ServerName               string
}

// ClientConfig is the part of the configuration that CNS publishes to CNI.
type ClientConfig struct {
	ClientCertPath string `json:"clientCertPath"`
	CAFilePath     string `json:"caFilePath"`
	ServerName     string `json:"serverName"`
}

type Credentials struct {
	Server *tls.Config
	Client *ClientConfig
}

func validDNSName(name string) bool {
	_, err := netip.ParseAddr(name)
	return err != nil && len(validation.IsDNS1123Subdomain(strings.ToLower(name))) == 0
}

func (s Settings) clientConfig() ClientConfig {
	return ClientConfig{ClientCertPath: s.TLSClientCertificatePath, CAFilePath: s.TLSCAFilePath, ServerName: s.ServerName}
}

func (s Settings) load() (Credentials, error) {
	if !filepath.IsAbs(s.TLSCertificatePath) {
		return Credentials{}, errors.New("ipamtls: expected an absolute server certificate path")
	}
	client := s.clientConfig()
	cfg, err := client.Load()
	if err != nil {
		return Credentials{}, err
	}
	server, err := loadEndpoint(s.TLSCertificatePath, cfg.RootCAs, x509.ExtKeyUsageServerAuth, s.ServerName)
	if err != nil {
		return Credentials{}, fmt.Errorf("loading IPAM server certificate: %w", err)
	}
	clientKey := cfg.Certificates[0].Leaf.RawSubjectPublicKeyInfo
	if bytes.Equal(clientKey, server.Leaf.RawSubjectPublicKeyInfo) {
		return Credentials{}, errors.New("ipamtls: server and client must use different keys")
	}
	return Credentials{
		Client: &client,
		Server: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{server},
			ClientCAs:    cfg.RootCAs,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			VerifyConnection: func(state tls.ConnectionState) error {
				// An external CA can also sign certificates for clients other than CNI.
				if len(state.VerifiedChains) == 0 || !bytes.Equal(state.VerifiedChains[0][0].RawSubjectPublicKeyInfo, clientKey) {
					return errors.New("ipamtls: unexpected CNI public key")
				}
				return nil
			},
		},
	}, nil
}

// Load uses only the configured CA, never the system roots or the DNC trust store.
func (c ClientConfig) Load() (*tls.Config, error) {
	if !filepath.IsAbs(c.ClientCertPath) || !filepath.IsAbs(c.CAFilePath) || !validDNSName(c.ServerName) {
		return nil, errors.New("ipamtls: expected absolute client and CA paths and a server DNS name")
	}
	data, err := os.ReadFile(c.CAFilePath)
	if err != nil {
		return nil, fmt.Errorf("reading IPAM CA: %w", err)
	}
	roots := x509.NewCertPool()
	for {
		block, rest := pem.Decode(data)
		if block == nil || block.Type != "CERTIFICATE" {
			return nil, errors.New("ipamtls: invalid CA PEM")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA {
			return nil, errors.New("ipamtls: expected a CA certificate")
		}
		roots.AddCert(cert)
		data = bytes.TrimSpace(rest)
		if len(data) == 0 {
			break
		}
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

func loadEndpoint(path string, roots *x509.CertPool, role x509.ExtKeyUsage, name string) (tls.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("reading certificate: %w", err)
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parsing key pair: %w", err)
	}
	// GODEBUG=x509keypairleaf=0 can disable automatic leaf parsing.
	if pair.Leaf == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("parsing leaf: %w", err)
		}
	}
	if pair.Leaf.IsCA || !slices.Contains(pair.Leaf.ExtKeyUsage, role) ||
		(pair.Leaf.KeyUsage != 0 && pair.Leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
		return tls.Certificate{}, errors.New("ipamtls: invalid endpoint certificate usage")
	}
	intermediates := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("parsing intermediate: %w", err)
		}
		intermediates.AddCert(cert)
	}
	if _, err := pair.Leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{role}, DNSName: name,
	}); err != nil {
		return tls.Certificate{}, fmt.Errorf("verifying endpoint certificate: %w", err)
	}
	return pair, nil
}
