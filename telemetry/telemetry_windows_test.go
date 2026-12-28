package telemetry

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWindowsVersionIncludesRevision(t *testing.T) {
	t.Parallel()
	var report CNIReport
	report.GetOSDetails()
	require.Regexp(t, `^Microsoft Windows \[Version \d+\.\d+\.\d+\.\d+\]$`, report.OSDetails.OSVersion)
}
