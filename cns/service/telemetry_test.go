// Copyright 2024 Microsoft. All rights reserved.
// MIT License

package main

import (
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/logger/v2"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"github.com/stretchr/testify/require"
)

func TestTelemetryConfig(t *testing.T) {
	const loggerKey = "logger"
	for _, tc := range []struct {
		name, connection, key, loggerKey, want string
	}{
		{"connection", "conn", "", "", "connection:conn"},
		{"connection before keys", "conn", "configured", loggerKey, "connection:conn"},
		{"configured key", "", "configured", loggerKey, "key:configured"},
		{"logger key", "", "", loggerKey, "key:logger"},
		{"build key", "", "", "", "key:" + logger.DefaultIKey()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var got aitelemetry.AIConfig
			clients := aiClients{
				connection: func(s string, cfg aitelemetry.AIConfig) (aitelemetry.TelemetryHandle, error) {
					calls = append(calls, "connection:"+s)
					got = cfg
					return nil, nil
				},
				key: func(_, key string, cfg aitelemetry.AIConfig) (aitelemetry.TelemetryHandle, error) {
					calls = append(calls, "key:"+key)
					got = cfg
					return nil, nil
				},
			}
			cfg := &cores.AppInsightsConfig{IKey: tc.loggerKey, MaxBatchSize: 100}
			cfg.GracePeriod.Duration = 12 * time.Second
			ts := configuration.TelemetrySettings{
				AppInsightsConnectionString: tc.connection, AppInsightsInstrumentationKey: tc.key,
				TelemetryBatchSizeBytes: 200, TelemetryBatchIntervalInSecs: 9, DebugMode: true,
			}
			options := telemetryConfig(cfg, ts, clients)
			require.Empty(t, calls)
			require.Equal(t, tc.loggerKey, cfg.IKey)
			cfg.IKey = "changed"
			_, err := options.Open()
			require.NoError(t, err)
			require.Equal(t, []string{tc.want}, calls)
			require.Equal(t, 100, got.BatchSize)
			require.Equal(t, 9, got.BatchInterval)
			require.True(t, got.DebugMode)
			require.Equal(t, 12, options.CloseTimeoutSeconds)
		})
	}
}

func TestTelemetrySelection(t *testing.T) {
	ts := configuration.TelemetrySettings{DisableAll: true}
	require.Nil(t, telemetryConfig(nil, ts, aiClients{}))
	ts = configuration.TelemetrySettings{DisableMetric: true, DisableEvent: true, DisableTrace: true}
	require.Nil(t, telemetryConfig(nil, ts, aiClients{}))
	ts.DisableEvent = false
	events := telemetryConfig(nil, ts, aiClients{})
	require.True(t, events.Events)
	require.False(t, events.Metrics)
	require.Nil(t, events.Traces)
}
