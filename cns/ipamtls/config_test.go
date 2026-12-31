package ipamtls

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadRejectsRelativeServerPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := Files{
		TLSCertificatePath:       "server.pem",
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"),
		TLSCAFilePath:            filepath.Join(dir, "ca.pem"),
	}
	_, err := files.load()
	require.ErrorIs(t, err, errRelativeServerPath)
}
