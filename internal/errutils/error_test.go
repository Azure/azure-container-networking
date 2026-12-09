package errutils

import (
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

var errTest = errors.New("test error")

type nilSafeError struct{}

func (*nilSafeError) Error() string {
	return "<nil>"
}

type lazyWrapper struct {
	err         error
	errorCalled *bool
}

func (e *lazyWrapper) Error() string {
	*e.errorCalled = true
	panic("Error must not be called during normalization")
}

func (e *lazyWrapper) Unwrap() error {
	return e.err
}

type panickingUnwrapper struct{}

func (*panickingUnwrapper) Error() string {
	return "panicking unwrapper"
}

func (*panickingUnwrapper) Unwrap() error {
	panic("unwrap failed")
}

func TestIsNil(t *testing.T) {
	require.True(t, IsNil(nil))
	require.True(t, IsNil((*net.OpError)(nil)))
	require.False(t, IsNil(errTest))
}

func TestNormalize(t *testing.T) {
	typedNil := error((*net.OpError)(nil))

	require.NoError(t, Normalize(nil))
	require.NoError(t, Normalize(typedNil))
	require.NoError(t, Normalize(fmt.Errorf("wrapped: %w", typedNil)))

	wrapped := fmt.Errorf("wrapped: %w", errTest)
	require.Same(t, wrapped, Normalize(wrapped))

	normalized := Normalize(errors.Join(wrapped, typedNil))
	require.EqualError(t, normalized, "wrapped: test error")
	require.ErrorIs(t, normalized, errTest)
	require.Same(t, wrapped, normalized)

	wrappedJoin := fmt.Errorf("outer: %w", errors.Join(errTest, (*nilSafeError)(nil)))
	normalized = Normalize(wrappedJoin)
	require.EqualError(t, normalized, "test error")
	require.ErrorIs(t, normalized, errTest)
	require.Same(t, errTest, normalized)

	require.NoError(t, Normalize(errors.Join(typedNil, fmt.Errorf("wrapped: %w", typedNil))))
}

func TestNormalizeDoesNotFormatContaminatedTree(t *testing.T) {
	errorCalled := false
	wrapped := &lazyWrapper{
		err:         errors.Join(errTest, (*net.OpError)(nil)),
		errorCalled: &errorCalled,
	}

	normalized := Normalize(wrapped)

	require.False(t, errorCalled)
	require.Same(t, errTest, normalized)
	require.ErrorIs(t, normalized, errTest)
}

func TestNormalizeHandlesPanickingUnwrap(t *testing.T) {
	require.NotPanics(t, func() {
		require.NoError(t, Normalize(&panickingUnwrapper{}))
	})
}
