package ipamtls

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// Prepare reads external credentials or prepares the set for this Linux boot.
func Prepare(s Settings, generate bool, runtimeDir string) (Credentials, error) {
	if err := s.Validate(generate); err != nil {
		return Credentials{}, err
	}
	if s.ServerName == "" {
		s.ServerName = DefaultServerName
	}
	if s.external() {
		return s.load()
	}
	id, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return Credentials{}, fmt.Errorf("reading Linux boot ID: %w", err)
	}
	return prepareLocal(runtimeDir, strings.TrimSpace(string(id)), s.ServerName, generate)
}

func localSettings(dir, name string) Settings {
	return Settings{
		TLSCertificatePath:       filepath.Join(dir, "server.pem"),
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"),
		TLSCAFilePath:            filepath.Join(dir, "ca.pem"),
		ServerName:               name,
	}
}

func prepareLocal(parent, bootID, name string, generate bool) (Credentials, error) {
	if err := uuid.Validate(bootID); err != nil {
		return Credentials{}, fmt.Errorf("invalid Linux boot ID: %w", err)
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return Credentials{}, fmt.Errorf("checking IPAM directory: %w", err)
	}
	if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return Credentials{}, errors.New("ipamtls: IPAM directory must be root-owned and not writable by others")
	}
	// Serialize CNS starts, including the read before a boot change.
	lock, err := os.Open(parent)
	if err != nil {
		return Credentials{}, fmt.Errorf("opening IPAM directory: %w", err)
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return Credentials{}, fmt.Errorf("locking IPAM directory: %w", err)
	}

	dir := filepath.Join(parent, "mtls")
	current, err := storedBootID(dir)
	if err != nil {
		return Credentials{}, err
	}
	if current != bootID {
		if !generate {
			return Credentials{}, errors.New("ipamtls: no credentials for the current boot")
		}
		if err := publish(dir, bootID, name, current != ""); err != nil {
			return Credentials{}, err
		}
	}
	return localSettings(dir, name).load()
}

func storedBootID(dir string) (string, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("checking credentials directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return "", errors.New("ipamtls: expected a root-owned 0700 credentials directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("listing credentials: %w", err)
	}
	// Only exchange a directory that contains exactly the files CNS manages.
	if len(entries) != 4 {
		return "", errors.New("ipamtls: unexpected credential set")
	}
	for _, file := range []string{"boot-id", "ca.pem", "server.pem", "client.pem"} {
		info, err := os.Lstat(filepath.Join(dir, file))
		if err != nil {
			return "", fmt.Errorf("checking %s: %w", file, err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Sys().(*syscall.Stat_t).Uid != 0 {
			return "", fmt.Errorf("ipamtls: expected a root-owned 0600 file: %s", file)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "boot-id"))
	if err != nil {
		return "", fmt.Errorf("reading stored boot ID: %w", err)
	}
	id := strings.TrimSpace(string(data))
	if err := uuid.Validate(id); err != nil {
		return "", fmt.Errorf("invalid stored boot ID: %w", err)
	}
	return id, nil
}

func publish(dir, bootID, name string, replace bool) error {
	files, err := generatePEM(name, time.Now())
	if err != nil {
		return err
	}
	files["boot-id"] = []byte(bootID)
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".mtls-")
	if err != nil {
		return fmt.Errorf("staging credentials: %w", err)
	}
	defer os.RemoveAll(stage)
	for file, data := range files {
		if err := os.WriteFile(filepath.Join(stage, file), data, 0o600); err != nil {
			return fmt.Errorf("writing %s: %w", file, err)
		}
	}
	if _, err := storedBootID(stage); err != nil {
		return err
	}
	if _, err := localSettings(stage, name).load(); err != nil {
		return err
	}
	flags := uint(unix.RENAME_NOREPLACE)
	if replace {
		flags = unix.RENAME_EXCHANGE
	}
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, dir, flags); err != nil {
		return fmt.Errorf("publishing IPAM credentials: %w", err)
	}
	return nil
}
