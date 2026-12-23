// Package logger provides an opinionated logger for CNS which knows how to
// log to Application Insights, file, stdout and ETW (based on platform).
package logger

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"github.com/Azure/azure-container-networking/log"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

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
	metadata []zap.Field,
) (*zap.Logger, *Telemetry, func(), error) {
	closer := compoundCloser{}
	if cfg.Level == "" {
		cfg.level = out.Level
	}
	var sinks []zapcore.Core
	switch out.Target {
	case log.TargetStdout, log.TargetStdOutAndLogFile:
		sinks = append(sinks, cores.StreamCore(cfg.level, os.Stdout))
	case log.TargetStderr:
		sinks = append(sinks, cores.StreamCore(cfg.level, os.Stderr))
	case log.TargetSyslog:
		core, closeSyslog, err := syslogCore(cfg.level)
		if err != nil {
			return nil, nil, closer.Close, err
		}
		sinks = append(sinks, core)
		closer = append(closer, closeSyslog)
	case log.TargetLogfile:
		// The file core below handles both file targets.
	default:
		return nil, nil, closer.Close, fmt.Errorf("invalid log target %d", out.Target)
	}
	if cfg.File == nil && (out.Target == log.TargetLogfile || out.Target == log.TargetStdOutAndLogFile) {
		dir := out.Directory
		if dir == "" {
			dir = log.LogPath
		}
		cfg.File = &cores.FileConfig{Filepath: filepath.Join(dir, "azure-cns.log"), MaxSize: 5, MaxBackups: 7}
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
	closer = append(closer, platformCloser)
	platform = platform.With(metadata)
	sinks = append(sinks, platform)
	var t *Telemetry
	if telemetry != nil {
		events := zap.New(platform).With(zap.Int("pid", os.Getpid())).With(out.Fields...)
		t = newTelemetry(*telemetry, events)
		if client := telemetry.Client; cfg.AppInsights != nil && client != nil && !telemetry.DisableTrace {
			ai := cores.ApplicationInsightsCore(cfg.AppInsights, t.traceHandler(client.TrackLog), client.Flush)
			sinks = append(sinks, ai.With(metadata))
		}
	}
	z := zap.New(zapcore.NewTee(sinks...), zap.AddCaller()).With(zap.Int("pid", os.Getpid())).With(out.Fields...)
	return z, t, sync.OnceFunc(func() {
		_ = z.Sync()
		closer.Close()
	}), nil
}
