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
	require.EqualError(t, normalized, "outer: test error")
	require.ErrorIs(t, normalized, errTest)

	require.NoError(t, Normalize(errors.Join(typedNil, fmt.Errorf("wrapped: %w", typedNil))))
}
