package zapai

import (
	"errors"
	"io"
	"maps"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"github.com/microsoft/ApplicationInsights-Go/appinsights/contracts"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestTraceFields(t *testing.T) {
	t.Parallel()
	var traces []*appinsights.TraceTelemetry
	node := "first"
	core := NewTraceCore(zap.InfoLevel, func(trace *appinsights.TraceTelemetry) {
		trace.Properties["node"] = node
		traces = append(traces, trace)
	}, func() {})
	log := zap.New(core.WithFieldMappers(DefaultMappers))
	request := struct {
		ID int `json:"id"`
	}{42}
	child := log.With(zap.String("version", "v1"), zap.Reflect("request", &request), zap.Namespace("http"))
	request.ID++
	child.Debug("filtered")
	child.Error("failed", zap.Skip(), zap.Error(errors.New("timeout")),
		zap.Object("details", zapcore.ObjectMarshalerFunc(func(enc zapcore.ObjectEncoder) error {
			enc.AddFloat32("ratio", 0.75)
			enc.AddDuration("duration", 3*time.Second)
			enc.AddTime("start", time.Unix(0, 1).UTC())
			enc.AddBinary("data", []byte{0, 1})
			enc.AddByteString("text", []byte("ok"))
			enc.AddUint64("count", math.MaxUint64)
			enc.OpenNamespace("nested")
			enc.AddInt8("offset", -3)
			return errors.New("partial")
		})),
		zap.Durations("wait", []time.Duration{time.Second, time.Millisecond}),
		zap.Reflect("bad", make(chan int)))
	node = "second"
	child.Info("next")
	log.Info("parent")

	if len(traces) != 3 {
		t.Fatalf("got %d traces, want 3", len(traces))
	}
	first := traces[0]
	if first.SeverityLevel != contracts.Error || first.Tags["ai.application.ver"] != "v1" {
		t.Errorf("severity = %v, tags = %v", first.SeverityLevel, first.Tags)
	}
	want := map[string]string{
		"request": `{"id":42}`, "node": "first", "http_error": "timeout",
		"http_details_ratio": "0.75", "http_details_duration": "3s",
		"http_details_start": "1970-01-01T00:00:00.000000001Z", "http_details_data": "AAE=",
		"http_details_text": "ok", "http_details_count": "18446744073709551615",
		"http_details_nested_offset": "-3", "http_detailsError": "partial",
		"http_wait": `["1s","1ms"]`, "http_badError": "json: unsupported type: chan int",
	}
	if !maps.Equal(first.Properties, want) {
		t.Errorf("first properties = %v, want %v", first.Properties, want)
	}
	if !maps.Equal(traces[1].Properties, map[string]string{"request": `{"id":42}`, "node": "second"}) {
		t.Errorf("child properties = %v", traces[1].Properties)
	}
	if len(traces[2].Tags) != 0 || !maps.Equal(traces[2].Properties, map[string]string{"node": "second"}) {
		t.Errorf("child fields leaked into parent: %v", traces[2])
	}
}

func TestTraceLimits(t *testing.T) {
	t.Parallel()
	var got *appinsights.TraceTelemetry
	log := zap.New(NewTraceCore(zap.InfoLevel, func(trace *appinsights.TraceTelemetry) {
		got = trace
	}, func() {}))
	boundary := strings.Repeat("a", 8192)
	log.Info("ok", zap.String("response", boundary))
	if got.Message != "ok" || got.Properties["response"] != boundary {
		t.Error("changed a property at the size limit")
	}
	large := strings.Repeat("\u20ac", 12000)
	log.Info("test", zap.String("response", large), zap.String("request", boundary+"x"))
	if !strings.HasPrefix(got.Message, "test request="+boundary+"x response=") {
		t.Error("missing large fields or inconsistent field order")
	}
	for _, item := range []struct {
		name, value string
		limit       int
	}{
		{"property", got.Properties["response"], 8192},
		{"message", got.Message, 32768},
	} {
		t.Run(item.name, func(t *testing.T) {
			if !utf8.ValidString(item.value) || !strings.HasSuffix(item.value, " [truncated]") ||
				len(item.value) > item.limit || len(item.value) < item.limit-2 {
				t.Errorf("incorrect truncation at %d bytes", len(item.value))
			}
		})
	}
}

func TestConcurrentLoggers(t *testing.T) {
	t.Parallel()
	seen := make(map[string]string)
	flushes := 0
	log := zap.New(NewTraceCore(zap.InfoLevel, func(trace *appinsights.TraceTelemetry) {
		seen[trace.Properties["worker"]] = trace.Properties["value"]
	}, func() { flushes++ })).With(zap.String("component", "shared"))
	var wg sync.WaitGroup
	const workers = 32
	for i := range workers {
		wg.Go(func() {
			child := log.With(zap.Int("worker", i))
			child.Info("work", zap.Int("value", i))
			if err := child.Sync(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(seen) != workers || flushes != workers {
		t.Fatalf("got %d workers and %d flushes", len(seen), flushes)
	}
	for i := range workers {
		if seen[strconv.Itoa(i)] != strconv.Itoa(i) {
			t.Errorf("wrong field for worker %d", i)
		}
	}
}

func TestSinkClose(t *testing.T) {
	t.Parallel()
	sink := newSink(&SinkConfig{
		GracePeriod:            5 * time.Second,
		TelemetryConfiguration: *appinsights.NewTelemetryConfiguration("test"),
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := sink.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := sink.Write(nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Write after close: %v", err)
	}
	if err := sink.Sync(); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Sync after close: %v", err)
	}
}
