package logger

import (
	"encoding/json"
	"fmt"
	"slices"

	ai "github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/Azure/azure-container-networking/internal/time"
	"github.com/Azure/azure-container-networking/zapai"
	"github.com/pkg/errors"
	"go.uber.org/zap/zapcore"
)

type AppInsightsConfig struct {
	level            zapcore.Level   `json:"-"` // Zero value is default Info level.
	Level            string          `json:"level"`
	IKey             string          `json:"ikey"`
	GracePeriod      time.Duration   `json:"grace_period"`
	MaxBatchInterval time.Duration   `json:"max_batch_interval"`
	MaxBatchSize     int             `json:"max_batch_size"`
	Fields           []zapcore.Field `json:"fields"`
}

// UnmarshalJSON implements json.Unmarshaler for the Config.
// It only differs from the default by parsing the
// Level string into a zapcore.Level and setting the level field.
func (c *AppInsightsConfig) UnmarshalJSON(data []byte) error {
	type Alias AppInsightsConfig
	aux := &struct {
		*Alias
	}{
		Alias: (*Alias)(c),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return errors.Wrap(err, "failed to unmarshal AppInsightsConfig")
	}
	lvl, err := zapcore.ParseLevel(c.Level)
	if err != nil {
		return errors.Wrap(err, "failed to parse AppInsightsConfig Level")
	}
	c.level = lvl
	return nil
}

// Share the telemetry client with metrics and events instead of opening a second sink.
type traceCore struct {
	zapcore.LevelEnabler
	fields []zapcore.Field
	track  func(ai.Report)
	flush  func()
}

func ApplicationInsightsCore(cfg *AppInsightsConfig, level zapcore.Level, track func(ai.Report), flush func()) zapcore.Core {
	if cfg.Level != "" {
		level = cfg.level
	}
	return &traceCore{LevelEnabler: level, fields: cfg.Fields, track: track, flush: flush}
}

func (c *traceCore) With(fields []zapcore.Field) zapcore.Core {
	child := *c
	child.fields = slices.Concat(c.fields, fields)
	return &child
}

func (c *traceCore) Check(entry zapcore.Entry, checked *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(entry.Level) {
		return checked.AddCore(entry, c)
	}
	return checked
}

func (c *traceCore) Write(entry zapcore.Entry, fields []zapcore.Field) error {
	level := ai.PanicLevel
	switch entry.Level {
	case zapcore.DebugLevel:
		level = ai.DebugLevel
	case zapcore.InfoLevel:
		level = ai.InfoLevel
	case zapcore.WarnLevel:
		level = ai.WarnLevel
	case zapcore.ErrorLevel:
		level = ai.ErrorLevel
	case zapcore.DPanicLevel, zapcore.PanicLevel, zapcore.FatalLevel:
		level = ai.PanicLevel
	}
	enc := zapcore.NewMapObjectEncoder()
	for _, field := range c.fields {
		field.AddTo(enc)
	}
	for _, field := range fields {
		field.AddTo(enc)
	}
	report := ai.Report{Message: entry.Message, Level: level, CustomDimensions: make(map[string]string), Tags: make(map[string]string)}
	for k, v := range enc.Fields {
		if tag, ok := zapai.DefaultMappers[k]; ok {
			report.Tags[tag] = fmt.Sprint(v)
		} else {
			report.CustomDimensions[k] = fmt.Sprint(v)
		}
	}
	if entry.Caller.Defined {
		report.CustomDimensions["caller"] = entry.Caller.String()
	}
	if entry.LoggerName != "" {
		report.CustomDimensions["logger"] = entry.LoggerName
	}
	report.CustomDimensions["Level"] = level.String()
	c.track(report)
	return nil
}

func (c *traceCore) Sync() error {
	c.flush()
	return nil
}
