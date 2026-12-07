package client

import (
	"testing"

	"github.com/Azure/azure-container-networking/cns/types"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestNilErrorReceivers(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{
			name: "connection failure",
			err:  (*ConnectionFailureErr)(nil),
		},
		{
			name: "failed HTTP request",
			err:  (*FailedHTTPRequest)(nil),
		},
		{
			name: "CNS client error",
			err:  (*CNSClientError)(nil),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, nilErrorString, tt.err.Error())
		})
	}
}

func TestIsNotFound(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "is not found",
			err: &CNSClientError{
				Code: types.UnknownContainerID,
				Err:  errors.New("unknown container id"),
			},
			want: true,
		},
		{
			name: "is not cnsclienterr",
			err:  errors.New("error"),
			want: false,
		},
		{
			name: "is other cnsclienterr",
			err: &CNSClientError{
				Code: types.UnexpectedError,
				Err:  errors.New("unexpected err"),
			},
			want: false,
		},
		{
			name: "typed nil cnsclienterr",
			err:  (*CNSClientError)(nil),
			want: false,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			if got := IsNotFound(tt.err); got != tt.want {
				t.Errorf("IsNotFound() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsUnsupportedAPIWithTypedNil(t *testing.T) {
	require.False(t, IsUnsupportedAPI((*CNSClientError)(nil)))
}
