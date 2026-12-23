// Copyright 2024 Microsoft. All rights reserved.
// MIT License

package main

import (
	"time"

	"github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/logger/v2"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"go.uber.org/zap"
)

// aiMode is the AppInsights telemetry init path selected from the config.
type aiMode int

const (
	// aiDefault uses the build-time-injected instrumentation key.
	aiDefault aiMode = iota
	// aiInstrumentationKey uses the instrumentation key from config.
	aiInstrumentationKey
	// aiConnectionString uses the connection string from config.
	aiConnectionString
)

// selectAIMode picks the AppInsights init path. Connection string takes
// precedence over instrumentation key. If neither is set, the build-time
// default is used.
func selectAIMode(ts configuration.TelemetrySettings) aiMode {
	switch {
	case ts.AppInsightsConnectionString != "":
		return aiConnectionString
	case ts.AppInsightsInstrumentationKey != "":
		return aiInstrumentationKey
	default:
		return aiDefault
	}
}

// Keep the runtime defaults and build key out of the configuration snapshot.
func telemetryConfig(cfg *cores.AppInsightsConfig, ts configuration.TelemetrySettings) *cores.AppInsightsConfig {
	if ts.DisableAll || (ts.DisableTrace && ts.DisableMetric && ts.DisableEvent) {
		return nil
	}
	var ai cores.AppInsightsConfig
	if cfg != nil {
		ai = *cfg
	}
	if ts.AppInsightsInstrumentationKey != "" {
		ai.IKey = ts.AppInsightsInstrumentationKey
	}
	if ai.MaxBatchSize == 0 {
		ai.MaxBatchSize = ts.TelemetryBatchSizeBytes
	}
	if ai.MaxBatchInterval.Duration == 0 {
		ai.MaxBatchInterval.Duration = time.Duration(ts.TelemetryBatchIntervalInSecs) * time.Second
	}
	if ai.GracePeriod.Duration == 0 {
		ai.GracePeriod.Duration = 10 * time.Second
	}
	return &ai
}

func startTelemetry(z *zap.Logger, cfg *cores.AppInsightsConfig, ts configuration.TelemetrySettings) *logger.TelemetryConfig {
	t := &logger.TelemetryConfig{
		DisableTrace:  ts.DisableAll || ts.DisableTrace,
		DisableEvent:  ts.DisableAll || ts.DisableEvent,
		DisableMetric: ts.DisableAll || ts.DisableMetric,
	}
	if cfg == nil {
		return t
	}
	settings := aitelemetry.AIConfig{
		AppName: name, AppVersion: version,
		BatchSize:                    cfg.MaxBatchSize,
		BatchInterval:                int(cfg.MaxBatchInterval.Duration / time.Second),
		RefreshTimeout:               ts.RefreshIntervalInSecs,
		DisableMetadataRefreshThread: ts.DisableMetadataRefreshThread,
		DebugMode:                    ts.DebugMode,
	}
	var err error
	if selectAIMode(ts) == aiConnectionString {
		t.Client, err = aitelemetry.NewWithConnectionString(ts.AppInsightsConnectionString, settings)
	} else {
		t.Client, err = aitelemetry.NewAITelemetry("", cfg.IKey, settings)
	}
	if err != nil {
		z.Error("failed to initialize Application Insights", zap.Error(err))
	}
	return t
}
