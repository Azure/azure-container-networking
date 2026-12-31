//go:build integration

package zapai

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"github.com/microsoft/ApplicationInsights-Go/appinsights/contracts"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type envelope struct {
	Tags map[string]string
	Data struct {
		BaseData contracts.MessageData
	}
}

func TestSDKTrace(t *testing.T) {
	t.Run("zap.Open", func(t *testing.T) {
		testSDKTrace(t, func(cfg SinkConfig) (*Core, func()) {
			out, closeSink, err := zap.Open(cfg.URI())
			if err != nil {
				t.Fatal(err)
			}
			return NewCore(zapcore.InfoLevel, out), closeSink
		})
	})
	t.Run("shared client", func(t *testing.T) {
		testSDKTrace(t, func(cfg SinkConfig) (*Core, func()) {
			client := appinsights.NewTelemetryClientFromConfig(&cfg.TelemetryConfiguration)
			core := NewTraceCore(zapcore.InfoLevel, func(trace *appinsights.TraceTelemetry) {
				client.Track(trace)
			}, client.Channel().Flush)
			return core, func() {
				select {
				case <-client.Channel().Close():
				case <-time.After(cfg.GracePeriod):
					t.Error("client close timed out")
				}
			}
		})
	})
}

func testSDKTrace(t *testing.T, open func(SinkConfig) (*Core, func())) {
	t.Helper()
	t.Parallel()
	received := make(chan envelope, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			reader, err := gzip.NewReader(body)
			if err != nil {
				t.Error(err)
				return
			}
			defer reader.Close()
			body = reader
		}
		dec := json.NewDecoder(body)
		for dec.More() {
			var record envelope
			if err := dec.Decode(&record); err != nil {
				t.Error(err)
				return
			}
			select {
			case received <- record:
			default:
				t.Error("received an extra trace")
			}
		}
	}))
	defer server.Close()
	cfg := SinkConfig{
		GracePeriod:            5 * time.Second,
		TelemetryConfiguration: *appinsights.NewTelemetryConfiguration("test"),
	}
	cfg.EndpointUrl = server.URL
	cfg.MaxBatchInterval = time.Hour
	core, closeSink := open(cfg)
	log := zap.New(core.WithFieldMappers(DefaultMappers), zap.AddCaller()).Named("worker").With(zap.String("version", "test-version"))
	response := strings.Repeat("x", 10000) + "end"
	log.Warn("request", zap.Duration("elapsed", 3*time.Second), zap.Float64("ratio", 0.75),
		zap.Error(errors.New("timeout")), zap.String("response", response),
		zap.Object("retry", zapcore.ObjectMarshalerFunc(func(enc zapcore.ObjectEncoder) error {
			enc.AddDuration("delay", time.Second)
			return nil
		})),
		zap.Reflect("request", struct{ ID int }{17}), zap.Namespace("scope"), zap.Ints("ids", []int{3, 4}))
	if err := log.Sync(); err != nil {
		t.Error(err)
	}
	var record envelope
	select {
	case record = <-received:
	case <-time.After(cfg.GracePeriod):
		t.Error("Sync did not deliver the trace before Close")
	}
	closeSink()
	if len(received) != 0 {
		t.Error("received an extra trace")
	}
	data := record.Data.BaseData
	if record.Tags["ai.application.ver"] != "test-version" || data.SeverityLevel != contracts.Warning {
		t.Errorf("tags = %v, severity = %v", record.Tags, data.SeverityLevel)
	}
	for key, want := range map[string]string{
		"elapsed": "3s", "ratio": "0.75", "error": "timeout", "retry_delay": "1s",
		"request": `{"ID":17}`, "scope_ids": "[3,4]", "logger": "worker",
	} {
		if got := data.Properties[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if !strings.Contains(data.Properties["caller"], "sdk_test.go:") {
		t.Errorf("caller = %q", data.Properties["caller"])
	}
	if data.Message != "request response="+response || !strings.HasSuffix(data.Properties["response"], "[truncated]") {
		t.Errorf("response lost: message %d bytes, property %d bytes", len(data.Message), len(data.Properties["response"]))
	}
}
