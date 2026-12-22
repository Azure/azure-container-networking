package network

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParsePnPID(t *testing.T) {
	valid := []string{
		`PCI\VEN_15B3&DEV_101C&SUBSYS_000715B3&REV_00\5&8c5acce&0&0`,
		`ROOT\NET\0000`,
		`SWD\MMDEVAPI\{0.0.0.00000000}.{a1b2c3d4-0000-0000-0000-000000000000}`,
		`USB\VID_046D&PID_C52B\5&1A2B3C4D&0&2#1`,
	}
	for _, s := range valid {
		got, err := ParsePnPID(s)
		require.NoError(t, err, s)
		require.Equal(t, PnPID(s), got)
	}

	invalid := []string{
		"",
		`PCI\VEN_15B3"; Stop-Computer; "`,
		"PCI\\VEN_15B3$(whoami)",
		"PCI\\VEN_15B3`whoami`",
		`PCI\VEN 15B3`,
		strings.Repeat("A", maxPnPIDLen+1),
	}
	for _, s := range invalid {
		_, err := ParsePnPID(s)
		require.ErrorIs(t, err, ErrInvalidPnPID, s)
	}
}
