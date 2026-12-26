package client

import (
	"fmt"
	"net/http"

	"github.com/Azure/azure-container-networking/cns/types"
	"github.com/Azure/azure-container-networking/internal/errutils"
)

const nilErrorString = "<nil>"

// FailedHTTPRequest describes an HTTP request to CNS that has returned a
// non-200 status code.
type FailedHTTPRequest struct {
	Code int
}

func (f *FailedHTTPRequest) Error() string {
	if f == nil {
		return nilErrorString
	}
	return fmt.Sprintf("http request failed: %s (%d)", http.StatusText(f.Code), f.Code)
}

// CNSClientError records an error and relevant code
type CNSClientError struct {
	Code types.ResponseCode
	Err  error
}

func (e *CNSClientError) Error() string {
	if e == nil {
		return nilErrorString
	}
	return fmt.Sprintf("[Azure cnsclient] Code: %d , Error: %v", e.Code, errutils.Normalize(e.Err))
}

// IsNotFound tests if the provided error is of type CNSClientError and then
// further tests if the error code is of type UnknowContainerID
func IsNotFound(err error) bool {
	e := findCNSClientError(err)
	return e != nil && e.Code == types.UnknownContainerID
}

// IsUnsupportedAPI tests if the provided error is of type CNSClientError and then
// further tests if the error code is of type UnsupportedAPI
func IsUnsupportedAPI(err error) bool {
	e := findCNSClientError(err)
	return e != nil && e.Code == types.UnsupportedAPI
}

func findCNSClientError(err error) *CNSClientError {
	if errutils.IsNil(err) {
		return nil
	}
	if clientErr, ok := err.(*CNSClientError); ok { //nolint:errorlint // Safe traversal checks each wrapped error before unwrapping.
		return clientErr
	}
	var clientErr *CNSClientError
	if matcher, ok := err.(interface{ As(any) bool }); ok && matcher.As(&clientErr) && clientErr != nil {
		return clientErr
	}

	switch wrapped := err.(type) { //nolint:errorlint // errors.As can call Unwrap on a typed-nil error.
	case interface{ Unwrap() error }:
		return findCNSClientError(wrapped.Unwrap())
	case interface{ Unwrap() []error }:
		for _, child := range wrapped.Unwrap() {
			if clientErr := findCNSClientError(child); clientErr != nil {
				return clientErr
			}
		}
	}

	return nil
}
