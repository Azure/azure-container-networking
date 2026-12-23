package logger

import (
	"maps"
	"os"
	"sync"

	ai "github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// TelemetryConfig selects the outputs that share the Application Insights client.
type TelemetryConfig struct {
	Client        ai.TelemetryHandle
	DisableTrace  bool
	DisableMetric bool
	DisableEvent  bool
}

// Telemetry shares node metadata across zap child loggers, metrics and events.
type Telemetry struct {
	events     []func(ai.Event)
	metric     func(ai.Metric)
	mu         sync.RWMutex
	dimensions map[string]string
}

func newTelemetry(cfg TelemetryConfig, platform zapcore.Core, fields []zap.Field) *Telemetry {
	t := &Telemetry{}
	client := cfg.Client
	if !cfg.DisableEvent {
		events := zap.New(platform).With(zap.Int("pid", os.Getpid())).With(fields...)
		t.events = append(t.events, func(event ai.Event) {
			events.Info(event.EventName, zap.String("resource_id", event.ResourceID), zap.Reflect("properties", event.Properties))
		})
		if client != nil {
			t.events = append(t.events, func(event ai.Event) {
				event.Properties = t.properties(event.Properties)
				client.TrackEvent(event)
			})
		}
	}
	if !cfg.DisableMetric && client != nil {
		t.metric = func(metric ai.Metric) {
			metric.CustomDimensions = t.properties(metric.CustomDimensions)
			client.TrackMetric(metric)
		}
	}
	return t
}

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
	if t != nil && t.metric != nil {
		t.metric(metric)
	}
}
