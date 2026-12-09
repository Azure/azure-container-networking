package errutils

import (
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

var errTest = errors.New("test error")

func TestIsNil(t *testing.T) {
	require.True(t, IsNil(nil))
	require.True(t, IsNil((*net.OpError)(nil)))
	require.False(t, IsNil(errTest))
}

func TestHasTypedNil(t *testing.T) {
	typedNil := error((*net.OpError)(nil))

	require.False(t, HasTypedNil(nil))
	require.True(t, HasTypedNil(typedNil))
	require.True(t, HasTypedNil(fmt.Errorf("wrapped: %w", typedNil)))
	require.True(t, HasTypedNil(errors.Join(errTest, typedNil)))
	require.False(t, HasTypedNil(fmt.Errorf("wrapped: %w", errTest)))
}
