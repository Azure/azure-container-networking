package log

import (
	"bytes"
	stderrors "errors"
	"fmt"
	"os"
	"testing"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var errInternal = errors.New("internal error")

func TestLoggerError(t *testing.T) {
	require := require.New(t) //nolint:gocritic

	var buf bytes.Buffer

	// Create a zap core that writes logs to the buffer
	core := zapcore.NewCore(
		zapcore.NewJSONEncoder(zapcore.EncoderConfig{}),
		zapcore.AddSync(&buf),
		zapcore.DebugLevel,
	)
	logger := zap.New(core)

	wrappedError := errors.Wrap(errInternal, "wrapped message")
	errorNoStack := NewErrorWithoutStackTrace(wrappedError)

	logger.Info("Error", zap.Error(wrappedError))
	require.Contains(buf.String(), "errorVerbose")
	fmt.Println(buf.String())
	buf.Reset()

	// Error verbose field should be omitted from the error without stack trace error
	logger.Info("ErrorWithoutStackTrace", zap.Error(errorNoStack))
	require.NotContains(buf.String(), "errorVerbose")
	require.Contains(buf.String(), "wrapped message")
	require.Contains(buf.String(), "internal error")
	fmt.Println(buf.String())
	buf.Reset()

	// Even if the embedded error is nil, the error should still display an empty string and not panic
	logger.Info("ErrorWithoutStackTrace nil internal error", zap.Error(NewErrorWithoutStackTrace(nil)))
	require.Contains(buf.String(), "\"error\":\"\"")
	fmt.Println(buf.String())
	buf.Reset()

	// A typed nil wrapper should also remain safe when passed through an error interface.
	var nilErrorNoStack *ErrorWithoutStackTrace
	logger.Info("ErrorWithoutStackTrace nil receiver", zap.Error(nilErrorNoStack))
	require.Contains(buf.String(), "\"error\":\"\"")
	fmt.Println(buf.String())
	buf.Reset()

	typedNilError := NewErrorWithoutStackTrace((*os.PathError)(nil))
	logger.Info("ErrorWithoutStackTrace typed nil error", zap.Error(typedNilError))
	require.Contains(buf.String(), "\"error\":\"\"")
	require.Empty(typedNilError.Error())
	require.NoError(typedNilError.Unwrap())
	buf.Reset()

	wrappedTypedNilError := NewErrorWithoutStackTrace(errors.Wrap((*os.PathError)(nil), "wrapped"))
	logger.Info("ErrorWithoutStackTrace wrapped typed nil error", zap.Error(wrappedTypedNilError))
	require.Contains(buf.String(), "\"error\":\"\"")
	require.Empty(wrappedTypedNilError.Error())
	require.NoError(wrappedTypedNilError.Unwrap())
	buf.Reset()

	joinedTypedNilError := NewErrorWithoutStackTrace(stderrors.Join(errInternal, (*os.PathError)(nil)))
	logger.Info("ErrorWithoutStackTrace joined typed nil error", zap.Error(joinedTypedNilError))
	require.Contains(buf.String(), "internal error")
	require.Equal("internal error", joinedTypedNilError.Error())
	require.ErrorIs(joinedTypedNilError, errInternal)
	buf.Reset()

	// should be able to unwrap the error without a stack trace
	require.ErrorIs(errorNoStack, errInternal)
	// Even if the embedded error is nil, should function properly
	require.NotErrorIs(&ErrorWithoutStackTrace{error: nil}, errorNoStack)
	require.NoError(nilErrorNoStack.Unwrap())
}

func TestErrorWithoutStackTraceFormatting(t *testing.T) {
	wrapped := errors.Wrap(errInternal, "wrapped message")
	err := NewErrorWithoutStackTrace(wrapped)

	require.Equal(t, "wrapped message: internal error", fmt.Sprintf("%s", err))
	require.Equal(t, "wrapped message: internal error", fmt.Sprintf("%v", err))
	require.Contains(t, fmt.Sprintf("%+v", err), "wrapped message")
	require.Contains(t, fmt.Sprintf("%+v", err), "internal error")
}

func TestErrorWithoutStackTraceDoesNotFormatContaminatedTree(t *testing.T) {
	errorCalled := false
	err := NewErrorWithoutStackTrace(&lazyLogError{
		err:         stderrors.Join(errInternal, (*os.PathError)(nil)),
		errorCalled: &errorCalled,
	})

	require.Equal(t, "internal error", fmt.Sprintf("%+v", err))
	require.False(t, errorCalled)
	require.ErrorIs(t, err, errInternal)
}

type lazyLogError struct {
	err         error
	errorCalled *bool
}

func (e *lazyLogError) Error() string {
	*e.errorCalled = true
	panic("Error must not be called")
}

func (e *lazyLogError) Unwrap() error {
	return e.err
}
