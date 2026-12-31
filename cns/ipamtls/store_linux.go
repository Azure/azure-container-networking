package ipamtls

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	errInvalidSet           = errors.New("ipamtls: invalid managed credentials")
	errUnsafeRuntime        = errors.New("missing boot ID or unsafe IPAM runtime directory")
	errUnsafeCertDir        = errors.New("unsafe IPAM certificate directory")
	errUnexpectedCredential = errors.New("unexpected IPAM credential")
	errUnsafeCredential     = errors.New("unsafe IPAM credential")
)

// Prepare reads supplied credentials or reuses the managed set for this boot.
// Only generation can create or replace a managed set.
func Prepare(files Files, generateCerts bool) (Credentials, error) {
	if files.TLSCertificatePath != "" || files.TLSClientCertificatePath != "" || files.TLSCAFilePath != "" {
		if generateCerts {
			return Credentials{}, fmt.Errorf("%w: cannot generate IPAM certificates with external paths", ErrInvalidConfig)
		}
		return files.load()
	}
	if files.ServerName == "" {
		files.ServerName = defaultServerName
	}
	if err := validateName(files.ServerName); err != nil {
		return Credentials{}, err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return Credentials{}, fmt.Errorf("reading boot ID: %w", err)
	}
	return prepareBoot("/var/run/azure-cns", strings.TrimSpace(string(boot)), files.ServerName, generateCerts)
}

func bootFiles(dir, name string) Files {
	return Files{
		TLSCertificatePath:       filepath.Join(dir, "server.pem"),
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"),
		TLSCAFilePath:            filepath.Join(dir, "ca.pem"),
		ServerName:               name,
	}
}

func prepareBoot(parent, bootID, name string, generateCerts bool) (Credentials, error) {
	info, err := os.Lstat(parent)
	if err != nil {
		return Credentials{}, fmt.Errorf("checking IPAM runtime directory: %w", err)
	}
	if bootID == "" || !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return Credentials{}, errUnsafeRuntime
	}
	dir := filepath.Join(parent, "mtls")
	files := bootFiles(dir, name)
	// Serialize generation across overlapping CNS starts without creating a lock file.
	if generateCerts {
		root, openErr := os.Open(parent)
		if openErr != nil {
			return Credentials{}, fmt.Errorf("opening IPAM runtime directory: %w", openErr)
		}
		defer root.Close()
		if lockErr := unix.Flock(int(root.Fd()), unix.LOCK_EX|unix.LOCK_NB); lockErr != nil {
			return Credentials{}, fmt.Errorf("locking IPAM runtime directory: %w", lockErr)
		}
	}
	info, err = os.Lstat(dir)
	switch {
	case err == nil:
		creds, loadErr := loadManaged(dir, info, bootID, files)
		if !generateCerts || !errors.Is(loadErr, errInvalidSet) {
			return creds, loadErr
		}
		return publish(parent, bootID, files, unix.RENAME_EXCHANGE)
	case errors.Is(err, os.ErrNotExist) && generateCerts:
		return publish(parent, bootID, files, unix.RENAME_NOREPLACE)
	default:
		return Credentials{}, fmt.Errorf("checking IPAM certificate directory: %w", err)
	}
}

// Only missing or invalid data permits replacement. Inspect all remaining
// entries first so a missing file cannot hide unsafe permissions or an I/O error.
func loadManaged(dir string, info os.FileInfo, bootID string, files Files) (Credentials, error) {
	if info.Mode() != os.ModeDir|0o700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return Credentials{}, errUnsafeCertDir
	}
	entries, readDirErr := os.ReadDir(dir)
	if readDirErr != nil {
		return Credentials{}, fmt.Errorf("reading IPAM certificate directory: %w", readDirErr)
	}
	data := map[string][]byte{"ca.pem": nil, "client.pem": nil, "server.pem": nil, "boot-id": nil}
	for _, entry := range entries {
		file := entry.Name()
		if _, ok := data[file]; !ok {
			return Credentials{}, fmt.Errorf("%w %q", errUnexpectedCredential, file)
		}
		info, err := entry.Info()
		if err != nil {
			return Credentials{}, fmt.Errorf("checking %s: %w", file, err)
		}
		stat := info.Sys().(*syscall.Stat_t)
		if info.Mode() != 0o600 || stat.Uid != 0 || stat.Nlink != 1 {
			return Credentials{}, fmt.Errorf("%w %s", errUnsafeCredential, file)
		}
		data[file], err = os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			return Credentials{}, fmt.Errorf("reading IPAM credential %s: %w", file, err)
		}
	}
	if len(entries) != len(data) {
		return Credentials{}, fmt.Errorf("%w: incomplete set", errInvalidSet)
	}
	if strings.TrimSpace(string(data["boot-id"])) != bootID {
		return Credentials{}, fmt.Errorf("%w: different boot ID", errInvalidSet)
	}
	client, err := files.clientConfig().parse(data["ca.pem"], data["client.pem"])
	if err != nil {
		return Credentials{}, fmt.Errorf("%w: %w", errInvalidSet, err)
	}
	creds, err := files.credentials(client, data["server.pem"])
	if err != nil {
		return Credentials{}, fmt.Errorf("%w: %w", errInvalidSet, err)
	}
	return creds, nil
}

func publish(parent, bootID string, paths Files, flags uint) (Credentials, error) {
	files, err := generate(paths.ServerName)
	if err != nil {
		return Credentials{}, err
	}
	files["boot-id"] = []byte(bootID)
	stage, err := os.MkdirTemp(parent, ".mtls-")
	if err != nil {
		return Credentials{}, fmt.Errorf("staging IPAM credentials: %w", err)
	}
	// After an exchange, stage holds the previous set.
	defer os.RemoveAll(stage)
	for file, data := range files {
		if writeErr := os.WriteFile(filepath.Join(stage, file), data, 0o600); writeErr != nil {
			return Credentials{}, fmt.Errorf("writing IPAM credential %s: %w", file, writeErr)
		}
	}
	info, err := os.Lstat(stage)
	if err != nil {
		return Credentials{}, fmt.Errorf("checking staged IPAM credentials: %w", err)
	}
	creds, err := loadManaged(stage, info, bootID, paths)
	if err != nil {
		return Credentials{}, err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, filepath.Join(parent, "mtls"), flags); err != nil {
		return Credentials{}, fmt.Errorf("publishing IPAM credentials: %w", err)
	}
	return creds, nil
}
