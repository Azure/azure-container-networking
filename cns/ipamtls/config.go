// Package ipamtls manages credentials for the local CNS IPAM socket.
package ipamtls

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	localtls "github.com/Azure/azure-container-networking/server/tls"
	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	RuntimeDir        = "/var/run/azure-cns"
	SocketPath        = RuntimeDir + "/cns-mtls.sock"
	DefaultServerName = "cns-ipam.local"
)

// Settings contains the optional CNS configuration for IPAM only.
type Settings struct {
	TLSCertificatePath       string
	TLSClientCertificatePath string
	TLSCAFilePath            string
	ServerName               string
}

// ClientConfig is the part of the configuration that CNS publishes to the host.
type ClientConfig struct {
	ClientCertPath string `json:"clientCertPath"`
	CAFilePath     string `json:"caFilePath"`
	ServerName     string `json:"serverName"`
}

type Credentials struct {
	Server *tls.Config
	Client *ClientConfig
}

func (s Settings) external() bool {
	return s.TLSCertificatePath != "" || s.TLSClientCertificatePath != "" || s.TLSCAFilePath != ""
}

func validateDNSName(name string) error {
	if _, err := netip.ParseAddr(name); err == nil || len(validation.IsDNS1123Subdomain(strings.ToLower(name))) != 0 {
		return errors.New("ipamtls: expected a DNS server name")
	}
	return nil
}

// Validate rejects conflicting credential sources before CNS accesses any files.
func (s Settings) Validate(generate bool) error {
	if s.ServerName != "" {
		if err := validateDNSName(s.ServerName); err != nil {
			return err
		}
	}
	if s.external() {
		if generate {
			return errors.New("ipamtls: certificate generation conflicts with external files")
		}
		if !filepath.IsAbs(s.TLSCertificatePath) || !filepath.IsAbs(s.TLSClientCertificatePath) || !filepath.IsAbs(s.TLSCAFilePath) {
			return errors.New("ipamtls: external credentials require absolute server, client and CA paths")
		}
	}
	return nil
}

// TLSConfig verifies the client credentials before the first request.
func (c ClientConfig) TLSConfig() (*tls.Config, error) {
	if !filepath.IsAbs(c.ClientCertPath) || !filepath.IsAbs(c.CAFilePath) {
		return nil, errors.New("ipamtls: expected absolute client and CA paths")
	}
	if err := validateDNSName(c.ServerName); err != nil {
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

func (s Settings) load() (Credentials, error) {
	client := &ClientConfig{
		ClientCertPath: s.TLSClientCertificatePath,
		CAFilePath:     s.TLSCAFilePath,
		ServerName:     s.ServerName,
	}
	cfg, err := client.TLSConfig()
	if err != nil {
		return Credentials{}, err
	}
	server, err := loadEndpoint(s.TLSCertificatePath, cfg.RootCAs, x509.ExtKeyUsageServerAuth, s.ServerName)
	if err != nil {
		return Credentials{}, fmt.Errorf("loading IPAM server certificate: %w", err)
	}
	clientKey := cfg.Certificates[0].Leaf.RawSubjectPublicKeyInfo
	if bytes.Equal(clientKey, server.Leaf.RawSubjectPublicKeyInfo) {
		return Credentials{}, errors.New("ipamtls: server and client keys must differ")
	}
	return Credentials{
		Client: client,
		Server: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{server},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    cfg.RootCAs,
			VerifyConnection: func(state tls.ConnectionState) error {
				// A supplied CA can also issue certificates for other clients.
				if len(state.VerifiedChains) == 0 || !bytes.Equal(state.VerifiedChains[0][0].RawSubjectPublicKeyInfo, clientKey) {
					return errors.New("ipamtls: unexpected client key")
				}
				return nil
			},
		},
	}, nil
}

func loadEndpoint(path string, roots *x509.CertPool, role x509.ExtKeyUsage, dnsName string) (tls.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("reading credential: %w", err)
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parsing credential: %w", err)
	}
	if pair.Leaf == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("parsing leaf: %w", err)
		}
	}
	leaf := pair.Leaf
	if leaf.IsCA || !slices.Contains(leaf.ExtKeyUsage, role) ||
		(leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
		return tls.Certificate{}, errors.New("ipamtls: invalid endpoint certificate usage")
	}
	intermediates := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		intermediate, parseErr := x509.ParseCertificate(der)
		if parseErr != nil {
			return tls.Certificate{}, fmt.Errorf("parsing intermediate: %w", parseErr)
		}
		intermediates.AddCert(intermediate)
	}
	chains, err := leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{role}, DNSName: dnsName,
	})
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("verifying certificate: %w", err)
	}
	if len(chains[0]) < 2 {
		return tls.Certificate{}, errors.New("ipamtls: expected a CA-signed certificate")
	}
	return pair, nil
}
