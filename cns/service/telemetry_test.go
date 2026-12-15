// Copyright 2024 Microsoft. All rights reserved.
// MIT License

package main

import (
	"testing"

	"github.com/Azure/azure-container-networking/cns/configuration"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"github.com/stretchr/testify/require"
)

func TestTelemetryConfig(t *testing.T) {
	t.Parallel()
	cfg := &cores.AppInsightsConfig{IKey: "logger", MaxBatchSize: 100}
	ts := configuration.TelemetrySettings{TelemetryBatchSizeBytes: 200, TelemetryBatchIntervalInSecs: 9}
	require.Equal(t, "logger", telemetryConfig(cfg, ts).IKey)
	ts.AppInsightsInstrumentationKey = "configured"
	got := telemetryConfig(cfg, ts)
	require.Equal(t, "configured", got.IKey)
	require.Equal(t, 100, got.MaxBatchSize)
	require.Equal(t, 9.0, got.MaxBatchInterval.Seconds())
	require.Equal(t, "logger", cfg.IKey)
	require.Equal(t, 200, telemetryConfig(nil, ts).MaxBatchSize)
	ts.DisableAll = true
	require.Nil(t, telemetryConfig(cfg, ts))
}

func TestSelectAIMode(t *testing.T) {
	tests := []struct {
		name string
		ts   configuration.TelemetrySettings
		want aiMode
	}{
		{
			name: "connection string only",
			ts: configuration.TelemetrySettings{
				AppInsightsConnectionString: "InstrumentationKey=abc;IngestionEndpoint=https://x/",
			},
			want: aiConnectionString,
		},
		{
			name: "instrumentation key only",
			ts: configuration.TelemetrySettings{
				AppInsightsInstrumentationKey: "abc",
			},
			want: aiInstrumentationKey,
		},
		{
			name: "both are set but connection string is selected",
			ts: configuration.TelemetrySettings{
				AppInsightsConnectionString:   "InstrumentationKey=abc;IngestionEndpoint=https://x/",
				AppInsightsInstrumentationKey: "abc",
			},
			want: aiConnectionString,
		},
		{
			name: "neither are set, use build-time default",
			ts:   configuration.TelemetrySettings{},
			want: aiDefault,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, selectAIMode(tt.ts))
		})
	}
}
