package cni

import (
	"net"
	"testing"

	"github.com/Azure/azure-container-networking/common"
	cniTypes "github.com/containernetworking/cni/pkg/types"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestPluginErrorHandlesNil(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: "test"},
	}

	tests := []struct {
		name string
		err  error
	}{
		{
			name: "nil error",
		},
		{
			name: "typed nil CNI error",
			err:  (*cniTypes.Error)(nil),
		},
		{
			name: "typed nil wrapping error",
			err:  (*net.OpError)(nil),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cniErr := plugin.Error(tt.err)

			require.NotNil(t, cniErr)
			require.Equal(t, uint(100), cniErr.Code)
			require.Equal(t, nilErrorString, cniErr.Msg)
		})
	}
}

func TestPluginErrorPreservesWrappedCNIError(t *testing.T) {
	plugin := &Plugin{
		Plugin: &common.Plugin{Name: "test"},
	}
	cniErr := &cniTypes.Error{
		Code: 42,
		Msg:  "test error",
	}

	got := plugin.Error(errors.Wrap(cniErr, "wrapped"))

	require.Same(t, cniErr, got)
}
