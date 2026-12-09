package client

import (
	stderrors "errors"
	"fmt"
	"net"
	"os"
	"testing"

	"github.com/Azure/azure-container-networking/cns/types"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
)

var errJoinedReal = stderrors.New("real error")

const cnsClientNilCauseError = "[Azure cnsclient] Code: 0 , Error: <nil>"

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

func TestConnectionFailureErrHandlesTypedNilCause(t *testing.T) {
	tests := []struct {
		name  string
		cause error
	}{
		{
			name:  "typed nil cause",
			cause: (*os.PathError)(nil),
		},
		{
			name:  "wrapped typed nil cause",
			cause: errors.Wrap((*os.PathError)(nil), "wrapped"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, nilErrorString, NewConnectionFailureErr(tt.cause).Error())
		})
	}
}

func TestConnectionFailureErrPreservesValidJoinedErrors(t *testing.T) {
	require.Equal(t, "real error", NewConnectionFailureErr(stderrors.Join(errJoinedReal, (*os.PathError)(nil))).Error())
}

func TestCNSClientErrorHandlesTypedNilCause(t *testing.T) {
	tests := []struct {
		name    string
		cause   error
		wantErr string
	}{
		{
			name:    "typed nil cause",
			cause:   (*os.PathError)(nil),
			wantErr: cnsClientNilCauseError,
		},
		{
			name:    "wrapped typed nil cause",
			cause:   errors.Wrap((*os.PathError)(nil), "wrapped"),
			wantErr: cnsClientNilCauseError,
		},
		{
			name:    "joined typed nil cause",
			cause:   stderrors.Join(errJoinedReal, (*os.PathError)(nil)),
			wantErr: "[Azure cnsclient] Code: 0 , Error: real error",
		},
		{
			name:    "all invalid joined causes",
			cause:   stderrors.Join((*os.PathError)(nil), (*net.OpError)(nil)),
			wantErr: cnsClientNilCauseError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := &CNSClientError{Err: tt.cause}

			require.EqualError(t, err, tt.wantErr)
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
			name: "is wrapped not found",
			err: errors.Wrap(&CNSClientError{
				Code: types.UnknownContainerID,
				Err:  errors.New("unknown container id"),
			}, "wrapped"),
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
		{
			name: "typed nil net error",
			err:  (*net.OpError)(nil),
			want: false,
		},
		{
			name: "wrapped typed nil net error",
			err:  fmt.Errorf("wrapped: %w", (*net.OpError)(nil)),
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

func TestIsUnsupportedAPI(t *testing.T) {
	unsupportedAPIError := &CNSClientError{
		Code: types.UnsupportedAPI,
		Err:  errors.New("unsupported API"),
	}

	require.True(t, IsUnsupportedAPI(unsupportedAPIError))
	require.True(t, IsUnsupportedAPI(errors.Wrap(unsupportedAPIError, "wrapped")))
	require.False(t, IsUnsupportedAPI((*CNSClientError)(nil)))
	require.False(t, IsUnsupportedAPI((*net.OpError)(nil)))
	require.False(t, IsUnsupportedAPI(fmt.Errorf("wrapped: %w", (*net.OpError)(nil))))
}
