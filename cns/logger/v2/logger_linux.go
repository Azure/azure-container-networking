package logger

import (
	"fmt"
	"log/syslog"

	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"go.uber.org/zap/zapcore"
)

func syslogCore(level zapcore.Level) (zapcore.Core, func(), error) {
	writer, err := syslog.New(syslog.LOG_ERR, "azure-cns")
	if err != nil {
		return nil, nil, fmt.Errorf("open syslog: %w", err)
	}
	return cores.StreamCore(level, writer), func() { _ = writer.Close() }, nil
}

// On Linux, platformCore returns a no-op core.
func platformCore(*Config) (zapcore.Core, func(), error) {
	return zapcore.NewNopCore(), func() {}, nil
}
