package logger

import (
	"maps"
	"os"
	"sync"

	ai "github.com/Azure/azure-container-networking/aitelemetry"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// TelemetryConfig selects the outputs that share the Application Insights client.
type TelemetryConfig struct {
	Open                func() (ai.TelemetryHandle, error)
	CloseTimeoutSeconds int
	Traces              *cores.AppInsightsConfig
	Metrics             bool
	Events              bool
}

// Telemetry shares node metadata across zap child loggers, metrics and events.
type Telemetry struct {
	events     []func(ai.Event)
	metric     func(ai.Metric)
	mu         sync.RWMutex
	dimensions map[string]string
}

func newTelemetry(cfg TelemetryConfig, client ai.TelemetryHandle, platform zapcore.Core, fields []zap.Field) *Telemetry {
	t := &Telemetry{}
	if cfg.Events {
		if platform != nil {
			events := zap.New(platform).With(zap.Int("pid", os.Getpid())).With(fields...)
			t.events = append(t.events, func(event ai.Event) {
				events.Info(event.EventName, zap.String("resource_id", event.ResourceID), zap.Reflect("properties", event.Properties))
			})
		}
		if client != nil {
			t.events = append(t.events, func(event ai.Event) {
				event.Properties = t.properties(event.Properties)
				client.TrackEvent(event)
			})
		}
	}
	if cfg.Metrics && client != nil {
		t.metric = func(metric ai.Metric) {
			metric.CustomDimensions = t.properties(metric.CustomDimensions)
			client.TrackMetric(metric)
		}
	}
	return t
}

func (t *Telemetry) HasEvents() bool  { return t != nil && len(t.events) != 0 }
func (t *Telemetry) HasMetrics() bool { return t != nil && t.metric != nil }

func (t *Telemetry) SetNode(orchestrator, nodeID, partition string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dimensions == nil {
		t.dimensions = make(map[string]string)
	}
	t.dimensions["OrchestratorType"] = orchestrator
	t.dimensions["NodeID"] = nodeID
	if partition == "" {
		delete(t.dimensions, "DncPartitionKey")
	} else {
		t.dimensions["DncPartitionKey"] = partition
	}
}

func (t *Telemetry) SetAPIServer(host string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dimensions == nil {
		t.dimensions = make(map[string]string)
	}
	t.dimensions["APIServer"] = host
}

func (t *Telemetry) properties(fields map[string]string) map[string]string {
	props := make(map[string]string, len(fields)+4)
	maps.Copy(props, fields)
	t.addDimensions(props)
	return props
}

func (t *Telemetry) addDimensions(props map[string]string) {
	t.mu.RLock()
	maps.Copy(props, t.dimensions)
	t.mu.RUnlock()
}

func (t *Telemetry) traceHandler(track func(ai.Report)) func(*appinsights.TraceTelemetry) {
	return func(trace *appinsights.TraceTelemetry) {
		trace.Properties["Level"] = trace.SeverityLevel.String()
		t.addDimensions(trace.Properties)
		track(ai.Report{
			Message:          trace.Message,
			Level:            trace.SeverityLevel,
			Tags:             trace.Tags,
			CustomDimensions: trace.Properties,
			Context:          trace.Properties["NodeID"],
		})
	}
}

func (t *Telemetry) TrackEvent(event ai.Event) {
	if t == nil {
		return
	}
	for _, send := range t.events {
		send(event)
	}
}

func (t *Telemetry) TrackMetric(metric ai.Metric) {
	if t.HasMetrics() {
		t.metric(metric)
	}
}
