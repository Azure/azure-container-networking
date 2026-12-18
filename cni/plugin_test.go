package cni

import (
	stderrors "errors"
	"fmt"
	"net"
	"os"
	"testing"

	"github.com/Azure/azure-container-networking/common"
	cniTypes "github.com/containernetworking/cni/pkg/types"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
)

const testPluginName = "test"

var errJoinedReal = stderrors.New("real error")

func TestPluginErrorHandlesNil(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: testPluginName},
	}

	tests := []struct {
		name    string
		err     error
		wantMsg string
	}{
		{
			name:    "nil error",
			wantMsg: nilErrorString,
		},
		{
			name:    "typed nil CNI error",
			err:     (*cniTypes.Error)(nil),
			wantMsg: nilErrorString,
		},
		{
			name:    "typed nil net error",
			err:     (*net.OpError)(nil),
			wantMsg: nilErrorString,
		},
		{
			name:    "wrapped typed nil net error",
			err:     fmt.Errorf("wrapped: %w", (*net.OpError)(nil)),
			wantMsg: nilErrorString,
		},
		{
			name:    "lazily wrapped typed nil path error",
			err:     errors.Wrap((*os.PathError)(nil), "wrapped"),
			wantMsg: nilErrorString,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cniErr := plugin.Error(tt.err)

			require.NotNil(t, cniErr)
			require.Equal(t, uint(100), cniErr.Code)
			require.Equal(t, tt.wantMsg, cniErr.Msg)
		})
	}
}

func TestPluginErrorPreservesDirectCNIError(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: testPluginName},
	}
	cniErr := &cniTypes.Error{
		Code: 42,
		Msg:  "test error",
	}

	got := plugin.Error(cniErr)

	require.Same(t, cniErr, got)
}

func TestPluginErrorPreservesWrappedErrorContext(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: testPluginName},
	}
	cniErr := &cniTypes.Error{
		Code: 42,
		Msg:  "test error",
	}

	got := plugin.Error(errors.Wrap(cniErr, "wrapped"))

	require.NotSame(t, cniErr, got)
	require.Equal(t, uint(100), got.Code)
	require.Equal(t, "wrapped: test error", got.Msg)
}

func TestPluginErrorPreservesValidJoinedErrors(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: testPluginName},
	}

	got := plugin.Error(stderrors.Join(errJoinedReal, (*os.PathError)(nil)))

	require.Equal(t, uint(100), got.Code)
	require.Equal(t, "real error", got.Msg)
}

func TestPluginErrorDropsUnsafeOpaqueWrapperContext(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: testPluginName},
	}
	errorCalled := false
	err := &lazyPluginError{
		err:         stderrors.Join(errJoinedReal, (*os.PathError)(nil)),
		errorCalled: &errorCalled,
	}

	got := plugin.Error(err)

	require.False(t, errorCalled)
	require.Equal(t, "real error", got.Msg)
}

func TestPluginRetriableErrorHandlesTypedNil(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: testPluginName},
	}

	got := plugin.RetriableError(errors.Wrap((*os.PathError)(nil), "wrapped"))

	require.Equal(t, nilErrorString, got.Msg)
}

func TestPluginErrorPreservesPanickingUnwrap(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: testPluginName},
	}

	got := plugin.Error(&panickingPluginUnwrapper{})

	require.Contains(t, got.Msg, "error cannot be inspected because Unwrap panicked")
	require.NotEqual(t, nilErrorString, got.Msg)
}

type lazyPluginError struct {
	err         error
	errorCalled *bool
}

func (e *lazyPluginError) Error() string {
	*e.errorCalled = true
	panic("Error must not be called")
}

func (e *lazyPluginError) Unwrap() error {
	return e.err
}

type panickingPluginUnwrapper struct{}

func (*panickingPluginUnwrapper) Error() string {
	return "panicking plugin unwrapper"
}

func (*panickingPluginUnwrapper) Unwrap() error {
	panic("unwrap failed")
}
