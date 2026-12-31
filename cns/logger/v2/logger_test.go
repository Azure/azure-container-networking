package logger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	ai "github.com/Azure/azure-container-networking/aitelemetry"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"github.com/Azure/azure-container-networking/log"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func eventProperties() map[string]string {
	return map[string]string{"network": "test"}
}

type recorder struct {
	traces         []ai.Report
	events         []ai.Event
	metrics        []ai.Metric
	flushes        int
	closed         []int
	flushedAtClose int
}

func (r *recorder) TrackLog(report ai.Report)    { r.traces = append(r.traces, report) }
func (r *recorder) TrackMetric(metric ai.Metric) { r.metrics = append(r.metrics, metric) }
func (r *recorder) TrackEvent(event ai.Event)    { r.events = append(r.events, event) }
func (r *recorder) Flush()                       { r.flushes++ }
func (r *recorder) Close(seconds int) {
	r.closed = append(r.closed, seconds)
	r.flushedAtClose = r.flushes
}

func TestTelemetryContext(t *testing.T) {
	var cfg Config
	require.NoError(t, json.Unmarshal([]byte(`{"appInsights":{"level":"warn"},"file":{"level":"debug"}}`), &cfg))
	dir := t.TempDir()
	r := &recorder{}
	options := &TelemetryConfig{
		Open:   func() (ai.TelemetryHandle, error) { return r, nil },
		Traces: cfg.AppInsights, Events: true, Metrics: true, CloseTimeoutSeconds: 11,
	}
	lookups := 0
	z, telemetry, closeLogger, err := New(
		cfg,
		Output{Target: log.TargetLogfile, Directory: dir},
		options,
		func() []zap.Field {
			lookups++
			return []zap.Field{zap.String("account", "subscription")}
		},
	)
	t.Cleanup(closeLogger)
	require.NoError(t, err)
	// Changing the construction inputs must not redirect an existing logger.
	*options = TelemetryConfig{}
	child := z.With(zap.String("module", "ipam"))
	telemetry.SetAPIServer("server")
	child.Debug("local only")
	event := ai.Event{EventName: "snapshot", ResourceID: "nc", Properties: eventProperties()}
	for i, partition := range []string{"first", "second", ""} {
		telemetry.SetNode("ServiceFabric", "node", partition)
		child.Warn("retry", zap.Int("attempt", i))
		telemetry.TrackEvent(event)
		telemetry.TrackMetric(ai.Metric{Name: "heartbeat", Value: 1})
		require.Len(t, r.traces, i+1)
		require.Len(t, r.events, i+1)
		require.Len(t, r.metrics, i+1)
		report := r.traces[i]
		require.Equal(t, ai.WarnLevel, report.Level)
		require.Equal(t, "node", report.Context)
		require.Equal(t, "subscription", report.Tags["ai.user.accountId"])
		require.Equal(t, "ipam", report.CustomDimensions["module"])
		require.Equal(t, "nc", r.events[i].ResourceID)
		for _, properties := range []map[string]string{report.CustomDimensions, r.events[i].Properties, r.metrics[i].CustomDimensions} {
			require.Equal(t, "server", properties["APIServer"])
			require.Equal(t, "ServiceFabric", properties["OrchestratorType"])
			require.Equal(t, "node", properties["NodeID"])
			if partition == "" {
				require.NotContains(t, properties, "DncPartitionKey")
			} else {
				require.Equal(t, partition, properties["DncPartitionKey"])
			}
		}
	}
	require.Equal(t, "first", r.events[0].Properties["DncPartitionKey"])
	require.Equal(t, eventProperties(), event.Properties)
	closeLogger()
	closeLogger()
	require.Equal(t, 1, r.flushes)
	require.Equal(t, 1, lookups)
	require.Equal(t, []int{11}, r.closed)
	require.Equal(t, 1, r.flushedAtClose)
	data, err := os.ReadFile(filepath.Join(dir, "azure-cns.log"))
	require.NoError(t, err)
	require.Contains(t, string(data), "local only")
}

func TestTelemetryFilters(t *testing.T) {
	for _, tc := range []struct {
		name                                      string
		disableTrace, disableMetric, disableEvent bool
		traces, metrics, events                   int
	}{
		{"trace", true, false, false, 0, 1, 1},
		{"metric", false, true, false, 1, 0, 1},
		{"event", false, false, true, 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &recorder{}
			dir := t.TempDir()
			options := &TelemetryConfig{
				Open:    func() (ai.TelemetryHandle, error) { return r, nil },
				Metrics: !tc.disableMetric, Events: !tc.disableEvent,
			}
			if !tc.disableTrace {
				options.Traces = &cores.AppInsightsConfig{}
			}
			z, telemetry, closeLogger, err := New(
				Config{},
				Output{Target: log.TargetLogfile, Directory: dir, Level: zap.DebugLevel},
				options, nil,
			)
			t.Cleanup(closeLogger)
			require.NoError(t, err)
			z.Debug("local log")
			telemetry.TrackMetric(ai.Metric{Name: "metric"})
			telemetry.TrackEvent(ai.Event{EventName: "event"})
			closeLogger()
			require.Equal(t, tc.traces, r.flushedAtClose)
			require.Len(t, r.closed, 1)
			require.Len(t, r.traces, tc.traces)
			require.Len(t, r.metrics, tc.metrics)
			require.Len(t, r.events, tc.events)
			data, err := os.ReadFile(filepath.Join(dir, "azure-cns.log"))
			require.NoError(t, err)
			require.Contains(t, string(data), "local log")
		})
	}
}

func TestPlatformEventsWithoutClient(t *testing.T) {
	t.Parallel()
	core, logs := observer.New(zap.InfoLevel)
	event := ai.Event{EventName: "snapshot", ResourceID: "nc", Properties: eventProperties()}
	telemetry := newTelemetry(TelemetryConfig{Events: true}, nil, core, []zap.Field{zap.String("node", "host")})
	telemetry.SetNode("ServiceFabric", "node", "")
	telemetry.TrackEvent(event)
	telemetry.TrackMetric(ai.Metric{Name: "heartbeat"})
	unused := &countingEventCore{Core: core}
	disabled := newTelemetry(TelemetryConfig{}, nil, unused, nil)
	disabled.TrackEvent(event)

	require.Zero(t, unused.binds)
	require.Equal(t, 1, logs.Len())
	entry := logs.All()[0]
	require.Equal(t, "host", entry.ContextMap()["node"])
	require.Equal(t, "snapshot", entry.Message)
	require.Equal(t, "nc", entry.ContextMap()["resource_id"])
	require.Equal(t, eventProperties(), entry.ContextMap()["properties"])
}

type countingEventCore struct {
	zapcore.Core
	binds int
}

func (c *countingEventCore) With(fields []zapcore.Field) zapcore.Core {
	c.binds++
	return c.Core.With(fields)
}

func TestNilTelemetry(t *testing.T) {
	t.Parallel()
	var telemetry *Telemetry
	telemetry.SetNode("ServiceFabric", "node", "")
	telemetry.TrackEvent(ai.Event{})
	telemetry.TrackMetric(ai.Metric{})
}

func TestLocalFailureDoesNotOpenTelemetry(t *testing.T) {
	t.Parallel()
	opened := false
	cfg := &TelemetryConfig{
		Open: func() (ai.TelemetryHandle, error) {
			opened = true
			return &recorder{}, nil
		},
		Metrics: true,
	}
	_, _, closeLogger, err := New(Config{}, Output{Target: -1}, cfg, nil)
	closeLogger()
	require.Error(t, err)
	require.False(t, opened)
}
