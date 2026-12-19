package zapai

import (
	"bytes"
	"encoding/gob"
	"maps"
	"slices"
	"sync"

	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"github.com/microsoft/ApplicationInsights-Go/appinsights/contracts"
	"github.com/pkg/errors"
	"go.uber.org/zap/zapcore"
)

var levelToSev = map[zapcore.Level]contracts.SeverityLevel{
	zapcore.DebugLevel:  contracts.Verbose,
	zapcore.InfoLevel:   contracts.Information,
	zapcore.WarnLevel:   contracts.Warning,
	zapcore.ErrorLevel:  contracts.Error,
	zapcore.DPanicLevel: contracts.Critical,
	zapcore.PanicLevel:  contracts.Critical,
	zapcore.FatalLevel:  contracts.Critical,
}

var _ zapcore.Core = (*Core)(nil)

// Core sends one Application Insights trace per log entry.
// It joins object and namespace keys with underscores. Arrays and reflected
// objects use JSON. Properties over 8192 bytes retain a marked preview.
// The message includes those values in key order, up to 32768 bytes total.
type Core struct {
	zapcore.LevelEnabler
	fieldMappers map[string]string
	fields       []property
	namespace    string
	out          *output
}

// Child cores share the same output and serialize delivery with flushes.
type output struct {
	mu    sync.Mutex
	write func(*appinsights.TraceTelemetry) error
	sync  func() error
}

// NewCore writes to an Application Insights Sink from zap.Open.
func NewCore(le zapcore.LevelEnabler, out zapcore.WriteSyncer) *Core {
	write := func(t *appinsights.TraceTelemetry) error {
		// Each write carries its own type information so cores can share a sink.
		var buf bytes.Buffer
		if err := gob.NewEncoder(&buf).Encode(t); err != nil {
			return errors.Wrap(err, "core failed to encode trace")
		}
		_, err := out.Write(buf.Bytes())
		return errors.Wrap(err, "core failed to write to sink")
	}
	return &Core{LevelEnabler: le, out: &output{write: write, sync: out.Sync}}
}

// NewTraceCore sends traces directly to a caller-owned client without a sink.
// Both callbacks are required. Each call to track owns a new trace and can
// add current metadata before delivery. Sync calls flush. The caller closes
// the client after logging stops. Callbacks must not reenter this core.
func NewTraceCore(le zapcore.LevelEnabler, track func(*appinsights.TraceTelemetry), flush func()) *Core {
	if track == nil || flush == nil {
		panic("zapai: track and flush are required")
	}
	return &Core{LevelEnabler: le, out: &output{
		write: func(t *appinsights.TraceTelemetry) error {
			track(t)
			return nil
		},
		sync: func() error {
			flush()
			return nil
		},
	}}
}

// WithFieldMappers maps field names to Application Insights tags on a child core.
func (c *Core) WithFieldMappers(fieldMappers ...map[string]string) *Core {
	child := *c
	child.fieldMappers = make(map[string]string, len(c.fieldMappers))
	maps.Copy(child.fieldMappers, c.fieldMappers)
	for _, m := range fieldMappers {
		maps.Copy(child.fieldMappers, m)
	}
	return &child
}

// With captures field values now, including the namespace for subsequent writes.
func (c *Core) With(fields []zapcore.Field) zapcore.Core {
	child := *c
	child.fields = slices.Clone(c.fields)
	enc := fieldEncoder{prefix: c.namespace, add: func(key, value string) {
		child.fields = append(child.fields, property{key, value})
	}}
	for i := range fields {
		fields[i].AddTo(&enc)
	}
	child.namespace = enc.prefix
	return &child
}

// Check implements zapcore.Core
//
//nolint:gocritic // ignore hugeparam in interface impl
func (c *Core) Check(entry zapcore.Entry, checked *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(entry.Level) {
		return checked.AddCore(entry, c)
	}
	return checked
}

// Write implements zapcore.Core
//
//nolint:gocritic // ignore hugeparam in interface impl
func (c *Core) Write(entry zapcore.Entry, fields []zapcore.Field) error {
	t := appinsights.NewTraceTelemetry(entry.Message, levelToSev[entry.Level])
	if !entry.Time.IsZero() {
		t.SetTime(entry.Time)
	}
	enc := fieldEncoder{prefix: c.namespace, add: func(key, value string) {
		if tag, ok := c.fieldMappers[key]; ok {
			t.Tags[tag] = value
		} else {
			t.Properties[key] = value
		}
	}}
	for _, f := range c.fields {
		enc.add(f.key, f.value)
	}
	for i := range fields {
		fields[i].AddTo(&enc)
	}
	if entry.Caller.Defined {
		t.Properties["caller"] = entry.Caller.String()
	}
	if entry.LoggerName != "" {
		t.Properties["logger"] = entry.LoggerName
	}
	if entry.Stack != "" {
		t.Properties["stacktrace"] = entry.Stack
	}
	limitTrace(t)

	c.out.mu.Lock()
	defer c.out.mu.Unlock()
	return c.out.write(t)
}

func (c *Core) Sync() error {
	c.out.mu.Lock()
	defer c.out.mu.Unlock()
	return errors.Wrap(c.out.sync(), "core failed to sync")
}
