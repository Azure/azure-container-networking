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

// Prepare loads external files or resolves the node credentials for this boot.
func Prepare(files Files, generateCerts bool) (Credentials, error) {
	if files.ServerName == "" {
		files.ServerName = defaultServerName
	}
	if files.TLSCertificatePath != "" || files.TLSClientCertificatePath != "" || files.TLSCAFilePath != "" {
		if generateCerts {
			return Credentials{}, errors.New("cannot generate IPAM certificates with external paths")
		}
		return files.load()
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return Credentials{}, fmt.Errorf("reading boot ID: %w", err)
	}
	return prepareBoot(filepath.Dir(SocketPath), strings.TrimSpace(string(boot)), files.ServerName, generateCerts)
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
		return Credentials{}, errors.New("missing boot ID or unsafe IPAM runtime directory")
	}
	dir := filepath.Join(parent, "mtls")
	files := bootFiles(dir, name)
	// Serialize generation across overlapping CNS starts without creating a lock file.
	if generateCerts {
		root, err := os.Open(parent)
		if err != nil {
			return Credentials{}, fmt.Errorf("opening IPAM runtime directory: %w", err)
		}
		defer root.Close()
		if err := unix.Flock(int(root.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return Credentials{}, fmt.Errorf("locking IPAM runtime directory: %w", err)
		}
	}
	_, err = os.Lstat(dir)
	switch {
	case err == nil:
		current, err := storedBootID(dir)
		if err != nil {
			return Credentials{}, err
		}
		if current == bootID {
			return files.load()
		}
		if !generateCerts {
			return Credentials{}, errors.New("IPAM certificates belong to a different boot")
		}
		if err := publish(parent, bootID, name, unix.RENAME_EXCHANGE); err != nil {
			return Credentials{}, err
		}
	case errors.Is(err, os.ErrNotExist) && generateCerts:
		if err := publish(parent, bootID, name, unix.RENAME_NOREPLACE); err != nil {
			return Credentials{}, err
		}
	default:
		return Credentials{}, fmt.Errorf("checking IPAM certificate directory: %w", err)
	}
	return files.load()
}

func storedBootID(dir string) (string, error) {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode() != os.ModeDir|0o700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return "", errors.New("unsafe IPAM certificate directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("reading IPAM certificate directory: %w", err)
	}
	expected := []string{"ca.pem", "client.pem", "server.pem", "boot-id"}
	if len(entries) != len(expected) {
		return "", errors.New("unexpected IPAM certificate directory contents")
	}
	for _, file := range expected {
		info, err := os.Lstat(filepath.Join(dir, file))
		if err != nil {
			return "", fmt.Errorf("checking %s: %w", file, err)
		}
		stat := info.Sys().(*syscall.Stat_t)
		if info.Mode() != 0o600 || stat.Uid != 0 || stat.Nlink != 1 {
			return "", fmt.Errorf("unsafe IPAM credential %s", file)
		}
	}
	id, err := os.ReadFile(filepath.Join(dir, "boot-id"))
	if err != nil {
		return "", fmt.Errorf("reading IPAM boot ID: %w", err)
	}
	return strings.TrimSpace(string(id)), nil
}

func publish(parent, bootID, name string, flags uint) error {
	files, err := generate(name)
	if err != nil {
		return err
	}
	files["boot-id"] = []byte(bootID)
	stage, err := os.MkdirTemp(parent, ".mtls-")
	if err != nil {
		return fmt.Errorf("staging IPAM credentials: %w", err)
	}
	// After an exchange, stage holds the previous boot's credentials.
	defer os.RemoveAll(stage)
	for file, data := range files {
		if err := os.WriteFile(filepath.Join(stage, file), data, 0o600); err != nil {
			return fmt.Errorf("writing IPAM credential %s: %w", file, err)
		}
	}
	if _, err := storedBootID(stage); err != nil {
		return err
	}
	if _, err := bootFiles(stage, name).load(); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, filepath.Join(parent, "mtls"), flags); err != nil {
		return fmt.Errorf("publishing IPAM credentials: %w", err)
	}
	return nil
}
