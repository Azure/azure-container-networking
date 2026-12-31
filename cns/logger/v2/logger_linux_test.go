package logger

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	ai "github.com/Azure/azure-container-networking/aitelemetry"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"github.com/Azure/azure-container-networking/log"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

var errClientUnavailable = errors.New("client unavailable")

func TestFailedClientKeepsLocalLogsOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	options := &TelemetryConfig{
		Open:   func() (ai.TelemetryHandle, error) { return nil, errClientUnavailable },
		Traces: &cores.AppInsightsConfig{}, Metrics: true, Events: true,
	}
	z, telemetry, closeLogger, err := New(Config{}, Output{Target: log.TargetLogfile, Directory: dir}, options, func() []zap.Field {
		t.Fatal("local logs do not need IMDS")
		return nil
	})
	t.Cleanup(closeLogger)
	require.NoError(t, err)
	require.False(t, telemetry.HasMetrics())
	require.False(t, telemetry.HasEvents())
	z.Info("local log")
	closeLogger()
	data, err := os.ReadFile(filepath.Join(dir, "azure-cns.log"))
	require.NoError(t, err)
	require.Contains(t, string(data), errClientUnavailable.Error())
	require.Contains(t, string(data), "local log")
}
