// Copyright 2024 Microsoft. All rights reserved.
// MIT License

package main

import (
	"cmp"
	"time"

	"github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/logger/v2"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
)

type aiClients struct {
	connection func(string, aitelemetry.AIConfig) (aitelemetry.TelemetryHandle, error)
	key        func(string, string, aitelemetry.AIConfig) (aitelemetry.TelemetryHandle, error)
}

// Select the client now, but open it only after the local log destinations are ready.
func telemetryConfig(cfg *cores.AppInsightsConfig, ts configuration.TelemetrySettings, clients aiClients) *logger.TelemetryConfig {
	if ts.DisableAll {
		return nil
	}
	t := &logger.TelemetryConfig{Metrics: !ts.DisableMetric, Events: !ts.DisableEvent}
	var ai cores.AppInsightsConfig
	if cfg != nil {
		ai = *cfg
	}
	if !ts.DisableTrace {
		t.Traces = &ai
	}
	if t.Traces == nil && !t.Metrics && !t.Events {
		return nil
	}
	t.CloseTimeoutSeconds = int(cmp.Or(ai.GracePeriod.Duration, 10*time.Second) / time.Second)
	settings := aitelemetry.AIConfig{
		AppName:                      name,
		AppVersion:                   version,
		BatchSize:                    cmp.Or(ai.MaxBatchSize, ts.TelemetryBatchSizeBytes, 32000),
		BatchInterval:                int(cmp.Or(ai.MaxBatchInterval.Duration, time.Duration(ts.TelemetryBatchIntervalInSecs)*time.Second, 30*time.Second) / time.Second),
		RefreshTimeout:               ts.RefreshIntervalInSecs,
		DisableMetadataRefreshThread: ts.DisableMetadataRefreshThread,
		DebugMode:                    ts.DebugMode,
	}
	if connection := ts.AppInsightsConnectionString; connection != "" {
		t.Open = func() (aitelemetry.TelemetryHandle, error) {
			return clients.connection(connection, settings)
		}
	} else {
		key := cmp.Or(ts.AppInsightsInstrumentationKey, ai.IKey, logger.DefaultIKey())
		t.Open = func() (aitelemetry.TelemetryHandle, error) {
			return clients.key("", key, settings)
		}
	}
	return t
}
