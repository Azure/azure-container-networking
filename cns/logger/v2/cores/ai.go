package logger

import (
	"encoding/json"

	"github.com/Azure/azure-container-networking/internal/time"
	"github.com/Azure/azure-container-networking/zapai"
	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"github.com/pkg/errors"
	"go.uber.org/zap/zapcore"
)

type AppInsightsConfig struct {
	level            zapcore.Level   `json:"-"`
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

func ApplicationInsightsCore(cfg *AppInsightsConfig, track func(*appinsights.TraceTelemetry), flush func()) zapcore.Core {
	// CNS sends debug traces even when local logs start at info.
	level := zapcore.DebugLevel
	if cfg.Level != "" {
		level = cfg.level
	}
	return zapai.NewTraceCore(level, track, flush).WithFieldMappers(zapai.DefaultMappers).With(cfg.Fields)
}
