//go:build linux && integration
// +build linux,integration

package client

import (
	"testing"

	ver "github.com/hashicorp/go-version"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/exec"
)

func TestGetVersion(t *testing.T) {
	c := New(exec.New())
	version, err := c.GetVersion()
	require.NoError(t, err)

	expectedVersion, err := ver.NewVersion("v1.4.0-2-g984c5a5e-dirty")
	require.NoError(t, err)

	require.Equal(t, expectedVersion, version)
}
