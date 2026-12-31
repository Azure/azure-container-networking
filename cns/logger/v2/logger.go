// Package logger provides an opinionated logger for CNS which knows how to
// log to Application Insights, file, stdout and ETW (based on platform).
package logger

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/Azure/azure-container-networking/aitelemetry"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"github.com/Azure/azure-container-networking/log"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var errInvalidTarget = errors.New("invalid log target")

type compoundCloser []func()

func (c compoundCloser) Close() {
	for _, closer := range c {
		closer()
	}
}

// Output holds the command-line defaults and host fields for CNS logs.
type Output struct {
	Target    int
	Directory string
	Level     zapcore.Level
	Fields    []zap.Field
}

// New builds the CNS logger and its optional telemetry. The caller owns the returned closer, even on error.
func New(
	cfg Config,
	out Output,
	telemetry *TelemetryConfig,
	metadata func() []zap.Field,
) (*zap.Logger, *Telemetry, func(), error) {
	closer := compoundCloser{}
	if cfg.Level == "" {
		cfg.level = out.Level
	}
	var sinks []zapcore.Core
	switch out.Target {
	case log.TargetStdout:
		sinks = append(sinks, cores.StreamCore(cfg.level, os.Stdout))
	case log.TargetStdOutAndLogFile:
		sinks = append(sinks, cores.StreamCore(cfg.level, os.Stdout))
		fallthrough
	case log.TargetLogfile:
		if cfg.File == nil {
			dir := cmp.Or(out.Directory, log.LogPath)
			cfg.File = &cores.FileConfig{Filepath: filepath.Join(dir, "azure-cns.log"), MaxSize: 5, MaxBackups: 7}
		}
	case log.TargetStderr:
		sinks = append(sinks, cores.StreamCore(cfg.level, os.Stderr))
	case log.TargetSyslog:
		core, closeSyslog, err := syslogCore(cfg.level)
		if err != nil {
			return nil, nil, closer.Close, err
		}
		sinks = append(sinks, core)
		closer = append(closer, closeSyslog)
	default:
		return nil, nil, closer.Close, fmt.Errorf("%w %d", errInvalidTarget, out.Target)
	}
	if cfg.File != nil {
		file := *cfg.File
		cfg.File = &file
		if out.Directory != "" && file.Filepath == "" {
			file.Filepath = filepath.Join(out.Directory, "azure-cns.log")
		}
		file.SetDefaultLevel(cfg.level)
	}
	cfg.Normalize()
	if cfg.File != nil {
		fileCore, fileCloser, err := cores.FileCore(cfg.File)
		if err != nil {
			return nil, nil, closer.Close, err //nolint:wrapcheck // it's an internal pkg
		}
		closer = append(closer, fileCloser)
		sinks = append(sinks, fileCore)
	}
	platform, platformCloser, err := platformCore(&cfg)
	if err != nil {
		return nil, nil, closer.Close, err
	}
	// Only ETW and AI traces need IMDS. Share a single lookup between them.
	hostFields := sync.OnceValue(func() []zap.Field {
		if metadata == nil {
			return nil
		}
		return metadata()
	})
	if platform != nil {
		closer = append(closer, platformCloser)
		platform = platform.With(hostFields())
		sinks = append(sinks, platform)
	}
	var t *Telemetry
	if telemetry != nil {
		var client aitelemetry.TelemetryHandle
		if telemetry.Open != nil {
			client, err = telemetry.Open()
			if err != nil {
				local := zap.New(zapcore.NewTee(sinks...)).With(out.Fields...)
				local.Error("failed to initialize Application Insights", zap.Error(err))
			}
		}
		t = newTelemetry(*telemetry, client, platform, out.Fields)
		if client != nil {
			timeout := telemetry.CloseTimeoutSeconds
			closer = append(closer, func() { client.Close(timeout) })
			if telemetry.Traces != nil {
				ai := cores.ApplicationInsightsCore(telemetry.Traces, t.traceHandler(client.TrackLog), client.Flush).With(hostFields())
				sinks = append(sinks, ai)
			}
		}
	}
	z := zap.New(zapcore.NewTee(sinks...), zap.AddCaller()).With(zap.Int("pid", os.Getpid())).With(out.Fields...)
	return z, t, sync.OnceFunc(func() {
		_ = z.Sync()
		closer.Close()
	}), nil
}
