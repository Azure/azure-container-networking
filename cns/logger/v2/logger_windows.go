package logger

import (
	"errors"

	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"go.uber.org/zap/zapcore"
)

func syslogCore(zapcore.Level) (zapcore.Core, func(), error) {
	return nil, nil, errors.New("syslog is unavailable on Windows")
}

// On Windows, platformCore returns a zapcore.Core that sends logs to ETW.
func platformCore(cfg *Config) (zapcore.Core, func(), error) {
	return cores.ETWCore(cfg.ETW) //nolint:wrapcheck // ignore
}
