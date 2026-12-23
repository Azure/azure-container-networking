package ipamtls

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

const (
	credentialsDir = "/var/run/azure-cns/mtls"
	bootIDFile     = "/proc/sys/kernel/random/boot_id"
)

// Prepare loads external credentials or the local set for this boot.
func Prepare(settings Settings, generate bool) (Credentials, error) {
	if settings.ServerName == "" {
		settings.ServerName = defaultServerName
	}
	if !validDNSName(settings.ServerName) {
		return Credentials{}, errors.New("ipamtls: invalid server DNS name")
	}
	if settings.TLSCertificatePath != "" || settings.TLSClientCertificatePath != "" || settings.TLSCAFilePath != "" {
		if generate {
			return Credentials{}, errors.New("ipamtls: generation conflicts with external files")
		}
		return settings.load()
	}
	bootID, err := readBootID(bootIDFile)
	if err != nil {
		return Credentials{}, err
	}
	return prepareLocal(credentialsDir, settings.ServerName, bootID, generate)
}

func readBootID(path string) (uuid.UUID, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return uuid.Nil, fmt.Errorf("reading boot ID: %w", err)
	}
	id, err := uuid.Parse(strings.TrimSpace(string(data)))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errors.New("ipamtls: invalid boot ID")
	}
	return id, nil
}

func localSettings(dir, name string) Settings {
	return Settings{
		TLSCertificatePath:       filepath.Join(dir, "server.pem"),
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"),
		TLSCAFilePath:            filepath.Join(dir, "ca.pem"),
		ServerName:               name,
	}
}

func prepareLocal(dir, name string, bootID uuid.UUID, generate bool) (Credentials, error) {
	parent := filepath.Dir(dir)
	info, err := os.Lstat(parent)
	if err != nil {
		return Credentials{}, fmt.Errorf("checking IPAM directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 || os.Geteuid() != 0 {
		return Credentials{}, errors.New("ipamtls: expected a root-owned directory that only root can modify")
	}
	// Serialize startup across overlapping CNS processes without creating a lock file.
	lock, err := os.Open(parent)
	if err != nil {
		return Credentials{}, fmt.Errorf("opening IPAM directory: %w", err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return Credentials{}, fmt.Errorf("locking IPAM directory: %w", err)
	}
	flags := uint(unix.RENAME_NOREPLACE)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		previous, err := validateDirectory(dir)
		if err != nil {
			return Credentials{}, err
		}
		if previous == bootID {
			return localSettings(dir, name).load()
		}
		flags = unix.RENAME_EXCHANGE
	}
	if !generate {
		return Credentials{}, errors.New("ipamtls: no credentials for this boot")
	}
	staging, err := os.MkdirTemp(parent, ".mtls-")
	if err != nil {
		return Credentials{}, fmt.Errorf("creating IPAM staging directory: %w", err)
	}
	defer os.RemoveAll(staging)
	if err := generateFiles(staging, name, bootID); err != nil {
		return Credentials{}, fmt.Errorf("generating IPAM credentials: %w", err)
	}
	if _, err := validateDirectory(staging); err != nil {
		return Credentials{}, err
	}
	credentials, err := localSettings(staging, name).load()
	if err != nil {
		return Credentials{}, err
	}
	// On reboot, exchange whole directories. The old set moves to staging for cleanup.
	if err := unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, dir, flags); err != nil {
		return Credentials{}, fmt.Errorf("publishing IPAM credentials: %w", err)
	}
	client := localSettings(dir, name).clientConfig()
	credentials.Client = &client
	return credentials, nil
}

func validateDirectory(dir string) (uuid.UUID, error) {
	for _, file := range []string{"", "boot-id", "ca.pem", "server.pem", "client.pem"} {
		mode := os.FileMode(0o600)
		if file == "" {
			mode = os.ModeDir | 0o700
		}
		path := filepath.Join(dir, file)
		info, err := os.Lstat(path)
		if err != nil {
			return uuid.Nil, fmt.Errorf("checking IPAM credentials: %w", err)
		}
		if info.Mode() != mode || info.Sys().(*syscall.Stat_t).Uid != 0 {
			return uuid.Nil, fmt.Errorf("ipamtls: invalid type, owner or mode for %q", path)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return uuid.Nil, fmt.Errorf("reading IPAM directory: %w", err)
	}
	if len(entries) != 4 {
		return uuid.Nil, errors.New("ipamtls: unexpected files in credential directory")
	}
	return readBootID(filepath.Join(dir, "boot-id"))
}
