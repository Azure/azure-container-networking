package logger

import (
	"maps"
	"sync"

	ai "github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"go.uber.org/zap"
)

// Telemetry shares node metadata across zap child loggers, metrics and events.
type Telemetry struct {
	Client        ai.TelemetryHandle
	DisableTrace  bool
	DisableMetric bool
	DisableEvent  bool
	events        *zap.Logger
	mu            sync.RWMutex
	dimensions    map[string]string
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

func (t *Telemetry) trackTrace(trace *appinsights.TraceTelemetry) {
	trace.Properties["Level"] = trace.SeverityLevel.String()
	t.addDimensions(trace.Properties)
	t.Client.TrackLog(ai.Report{
		Message:          trace.Message,
		Level:            trace.SeverityLevel,
		Tags:             trace.Tags,
		CustomDimensions: trace.Properties,
		Context:          trace.Properties["NodeID"],
	})
}

func (t *Telemetry) TrackEvent(event ai.Event) {
	if t == nil || t.DisableEvent {
		return
	}
	if t.events != nil {
		t.events.Info(event.EventName, zap.String("resource_id", event.ResourceID), zap.Reflect("properties", event.Properties))
	}
	if t.Client != nil {
		event.Properties = t.properties(event.Properties)
		t.Client.TrackEvent(event)
	}
}

func (t *Telemetry) TrackMetric(metric ai.Metric) {
	if t == nil || t.DisableMetric || t.Client == nil {
		return
	}
	metric.CustomDimensions = t.properties(metric.CustomDimensions)
	t.Client.TrackMetric(metric)
}
