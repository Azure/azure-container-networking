package zapai

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"go.uber.org/zap/zapcore"
)

type property struct {
	key, value string
}

type fieldEncoder struct {
	prefix string
	add    func(key, value string)
}

func (e *fieldEncoder) OpenNamespace(key string) {
	e.prefix += key + "_"
}

func (e *fieldEncoder) AddObject(key string, value zapcore.ObjectMarshaler) error {
	child := *e
	child.OpenNamespace(key)
	return value.MarshalLogObject(&child)
}

func (e *fieldEncoder) AddReflected(key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	e.AddString(key, string(b))
	return nil
}

// Use Zap's array encoder so nested arrays and objects follow the same
// time and duration formats as scalar fields.
func (e *fieldEncoder) AddArray(key string, value zapcore.ArrayMarshaler) error {
	enc := zapcore.NewJSONEncoder(zapcore.EncoderConfig{
		EncodeDuration: zapcore.StringDurationEncoder,
		EncodeTime:     zapcore.RFC3339NanoTimeEncoder,
	})
	if err := enc.AddArray("items", value); err != nil {
		return err
	}
	buf, err := enc.EncodeEntry(zapcore.Entry{}, nil)
	if err != nil {
		return err
	}
	defer buf.Free()
	var wrapper struct{ Items json.RawMessage }
	if err := json.Unmarshal(buf.Bytes(), &wrapper); err != nil {
		return err
	}
	e.AddString(key, string(wrapper.Items))
	return nil
}

func (e *fieldEncoder) AddString(k, v string) { e.add(e.prefix+k, v) }
func (e *fieldEncoder) AddBinary(k string, v []byte) {
	e.AddString(k, base64.StdEncoding.EncodeToString(v))
}
func (e *fieldEncoder) AddByteString(k string, v []byte)      { e.AddString(k, string(v)) }
func (e *fieldEncoder) AddBool(k string, v bool)              { e.AddString(k, strconv.FormatBool(v)) }
func (e *fieldEncoder) AddDuration(k string, v time.Duration) { e.AddString(k, v.String()) }
func (e *fieldEncoder) AddTime(k string, v time.Time)         { e.AddString(k, v.Format(time.RFC3339Nano)) }
func (e *fieldEncoder) AddComplex64(k string, v complex64) {
	e.AddString(k, strconv.FormatComplex(complex128(v), 'g', -1, 64))
}
func (e *fieldEncoder) AddComplex128(k string, v complex128) {
	e.AddString(k, strconv.FormatComplex(v, 'g', -1, 128))
}
func (e *fieldEncoder) AddFloat32(k string, v float32) {
	e.AddString(k, strconv.FormatFloat(float64(v), 'g', -1, 32))
}
func (e *fieldEncoder) AddFloat64(k string, v float64) {
	e.AddString(k, strconv.FormatFloat(v, 'g', -1, 64))
}
func (e *fieldEncoder) AddInt(k string, v int)         { e.AddInt64(k, int64(v)) }
func (e *fieldEncoder) AddInt8(k string, v int8)       { e.AddInt64(k, int64(v)) }
func (e *fieldEncoder) AddInt16(k string, v int16)     { e.AddInt64(k, int64(v)) }
func (e *fieldEncoder) AddInt32(k string, v int32)     { e.AddInt64(k, int64(v)) }
func (e *fieldEncoder) AddInt64(k string, v int64)     { e.AddString(k, strconv.FormatInt(v, 10)) }
func (e *fieldEncoder) AddUint(k string, v uint)       { e.AddUint64(k, uint64(v)) }
func (e *fieldEncoder) AddUint8(k string, v uint8)     { e.AddUint64(k, uint64(v)) }
func (e *fieldEncoder) AddUint16(k string, v uint16)   { e.AddUint64(k, uint64(v)) }
func (e *fieldEncoder) AddUint32(k string, v uint32)   { e.AddUint64(k, uint64(v)) }
func (e *fieldEncoder) AddUintptr(k string, v uintptr) { e.AddUint64(k, uint64(v)) }
func (e *fieldEncoder) AddUint64(k string, v uint64)   { e.AddString(k, strconv.FormatUint(v, 10)) }

// MessageData.Sanitize in ApplicationInsights-Go truncates by byte count.
// Mark cuts explicitly and never split a UTF-8 character at either limit.
func limitTrace(t *appinsights.TraceTelemetry) {
	const maxProperty, maxMessage = 8192, 32768
	var large []string
	for k, v := range t.Properties {
		if len(v) > maxProperty {
			large = append(large, k)
		}
	}
	slices.Sort(large)
	for _, k := range large {
		v := t.Properties[k]
		t.Properties[k] = truncate(v, maxProperty)
		if len(t.Message) <= maxMessage {
			t.Message += " " + k + "=" + v[:min(len(v), maxMessage+1)]
		}
	}
	t.Message = truncate(t.Message, maxMessage)
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	const marker = " [truncated]"
	end := limit - len(marker)
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + marker
}
