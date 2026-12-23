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

// Prepare loads external files or the credentials for the current boot.
func (s Settings) Prepare(generate bool) (Credentials, error) {
	if s.ServerName == "" {
		s.ServerName = defaultServerName
	}
	if err := validateName(s.ServerName); err != nil {
		return Credentials{}, err
	}
	if s.external() {
		if generate {
			return Credentials{}, errors.New("IPAM certificate generation conflicts with external paths")
		}
		if !filepath.IsAbs(s.TLSCertificatePath) {
			return Credentials{}, errors.New("IPAM server certificate path must be absolute")
		}
		return s.load()
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return Credentials{}, fmt.Errorf("reading boot ID: %w", err)
	}
	return prepareLocal(filepath.Dir(SocketPath), strings.TrimSpace(string(boot)), s.ServerName, generate)
}

func localSettings(dir, name string) Settings {
	return Settings{
		TLSCertificatePath:       filepath.Join(dir, "server.pem"),
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"),
		TLSCAFilePath:            filepath.Join(dir, "ca.pem"),
		ServerName:               name,
	}
}

func prepareLocal(parent, boot, name string, generate bool) (Credentials, error) {
	if boot == "" {
		return Credentials{}, errors.New("empty boot ID")
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return Credentials{}, err
	}
	if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0o022 != 0 || os.Geteuid() != 0 {
		return Credentials{}, fmt.Errorf("IPAM requires a directory that only root can modify: %s", parent)
	}
	// Serialize the boot check and publication across overlapping CNS starts.
	lock, err := os.Open(parent)
	if err != nil {
		return Credentials{}, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return Credentials{}, fmt.Errorf("locking IPAM directory: %w", err)
	}

	dir := filepath.Join(parent, "mtls")
	previous, err := storedBoot(dir)
	switch {
	case err != nil:
		return Credentials{}, err
	case previous == boot:
		return localSettings(dir, name).load()
	case !generate:
		return Credentials{}, errors.New("no prepared IPAM credentials for this boot")
	}

	stage, err := os.MkdirTemp(parent, ".mtls-")
	if err != nil {
		return Credentials{}, err
	}
	defer os.RemoveAll(stage)
	if err := generateFiles(stage, name, boot); err != nil {
		return Credentials{}, fmt.Errorf("generating IPAM credentials: %w", err)
	}
	if _, err := localSettings(stage, name).load(); err != nil {
		return Credentials{}, fmt.Errorf("validating new IPAM credentials: %w", err)
	}
	// Exchange directories so the CNI never sees a partially written set.
	flags := uint(unix.RENAME_NOREPLACE)
	if previous != "" {
		flags = unix.RENAME_EXCHANGE
	}
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, dir, flags); err != nil {
		return Credentials{}, fmt.Errorf("publishing IPAM credentials: %w", err)
	}
	return localSettings(dir, name).load()
}

// storedBoot returns an empty ID only when the entire directory is absent.
func storedBoot(dir string) (string, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode() != os.ModeDir|0o700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return "", fmt.Errorf("unsafe IPAM credential directory: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	files := []string{"boot-id", "ca.pem", "server.pem", "client.pem"}
	if len(entries) != len(files) {
		return "", fmt.Errorf("unexpected contents in IPAM credential directory: %s", dir)
	}
	for _, file := range files {
		path := filepath.Join(dir, file)
		fi, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		stat := fi.Sys().(*syscall.Stat_t)
		if fi.Mode() != 0o600 || stat.Uid != 0 || stat.Nlink != 1 {
			return "", fmt.Errorf("unsafe IPAM credential file: %s", path)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "boot-id"))
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", errors.New("empty IPAM boot ID")
	}
	return id, nil
}
