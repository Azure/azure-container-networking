package ipamtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// Prepare reads external files or prepares one local set for the current boot.
func (c Config) Prepare(directory string, generate bool) (*Credentials, error) {
	if c.ServerName == "" {
		c.ServerName = defaultServerName
	}
	if c.TLSCertificatePath != "" || c.TLSClientCertificatePath != "" || c.TLSCAFilePath != "" {
		if generate {
			return nil, errors.New("cannot generate IPAM certificates with external paths")
		}
		return c.load()
	}
	bootID, err := readBootID("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return nil, err
	}
	return prepareLocal(directory, c.ServerName, bootID, generate)
}

func readBootID(path string) (uuid.UUID, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return uuid.Nil, fmt.Errorf("reading boot ID: %w", err)
	}
	id, err := uuid.Parse(strings.TrimSpace(string(data)))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, fmt.Errorf("invalid boot ID in %q", path)
	}
	return id, nil
}

func localConfig(dir, name string) Config {
	return Config{
		TLSCertificatePath:       filepath.Join(dir, "server.pem"),
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"),
		TLSCAFilePath:            filepath.Join(dir, "ca.pem"),
		ServerName:               name,
	}
}

func prepareLocal(parent, name string, bootID uuid.UUID, generate bool) (*Credentials, error) {
	info, err := os.Lstat(parent)
	if err != nil {
		return nil, fmt.Errorf("checking IPAM directory: %w", err)
	}
	if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0o022 != 0 || os.Geteuid() != 0 {
		return nil, errors.New("IPAM credentials require a directory writable only by root")
	}
	// Serialize overlapping CNS starts without creating a lock file.
	lock, err := os.Open(parent)
	if err != nil {
		return nil, fmt.Errorf("opening IPAM directory: %w", err)
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return nil, fmt.Errorf("locking IPAM directory: %w", err)
	}

	dir := filepath.Join(parent, "mtls")
	current := localConfig(dir, name)
	info, err = os.Lstat(dir)
	switch {
	case err == nil:
		if !info.IsDir() || info.Mode().Perm() != 0o700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
			return nil, errors.New("invalid IPAM credential directory")
		}
		marker := filepath.Join(dir, "boot-id")
		for _, path := range []string{marker, current.TLSCAFilePath, current.TLSCertificatePath, current.TLSClientCertificatePath} {
			file, statErr := os.Lstat(path)
			if statErr != nil {
				return nil, fmt.Errorf("checking IPAM credentials: %w", statErr)
			}
			if !file.Mode().IsRegular() || file.Mode().Perm() != 0o600 || file.Sys().(*syscall.Stat_t).Uid != 0 {
				return nil, fmt.Errorf("invalid IPAM credential file %q", path)
			}
		}
		previous, readErr := readBootID(marker)
		if readErr != nil {
			return nil, readErr
		}
		if previous == bootID {
			return current.load()
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("checking IPAM credentials: %w", err)
	}
	if !generate {
		return nil, errors.New("no IPAM credentials for this boot")
	}

	stage, err := os.MkdirTemp(parent, ".mtls-")
	if err != nil {
		return nil, fmt.Errorf("creating IPAM credential directory: %w", err)
	}
	defer os.RemoveAll(stage)
	staged := localConfig(stage, name)
	if err := staged.generate(); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(stage, "boot-id"), []byte(bootID.String()), 0o600); err != nil {
		return nil, fmt.Errorf("writing IPAM boot ID: %w", err)
	}
	if _, err := staged.load(); err != nil {
		return nil, err
	}
	// Exchange whole directories on reboot. The deferred cleanup removes the old set.
	flags := uint(unix.RENAME_NOREPLACE)
	if info != nil {
		flags = unix.RENAME_EXCHANGE
	}
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, dir, flags); err != nil {
		return nil, fmt.Errorf("publishing IPAM credentials: %w", err)
	}
	return current.load()
}

func (c Config) generate() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generating IPAM CA key: %w", err)
	}
	ca := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "CNS IPAM CA"},
		NotBefore: time.Now().Add(-time.Minute),
		NotAfter:  time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
		IsCA:      true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		return fmt.Errorf("issuing IPAM CA: %w", err)
	}
	if err := os.WriteFile(c.TLSCAFilePath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		return fmt.Errorf("writing IPAM CA: %w", err)
	}
	for _, endpoint := range []struct {
		path     string
		role     x509.ExtKeyUsage
		dnsNames []string
	}{
		{c.TLSCertificatePath, x509.ExtKeyUsageServerAuth, []string{c.ServerName}},
		{c.TLSClientCertificatePath, x509.ExtKeyUsageClientAuth, nil},
	} {
		leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return fmt.Errorf("generating IPAM key: %w", err)
		}
		leaf := &x509.Certificate{
			NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{endpoint.role},
			DNSNames: endpoint.dnsNames,
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, key)
		if err != nil {
			return fmt.Errorf("issuing IPAM certificate: %w", err)
		}
		private, err := x509.MarshalPKCS8PrivateKey(leafKey)
		if err != nil {
			return fmt.Errorf("encoding IPAM key: %w", err)
		}
		cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		pair := append(cert, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})...)
		if err := os.WriteFile(endpoint.path, pair, 0o600); err != nil {
			return fmt.Errorf("writing IPAM key pair: %w", err)
		}
	}
	return nil
}
