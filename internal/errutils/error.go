package errutils

import "reflect"

// IsNil reports whether err is nil or contains a nil concrete value.
func IsNil(err error) bool {
	if err == nil {
		return true
	}

	value := reflect.ValueOf(err)
	return isNilable(value.Kind()) && value.IsNil()
}

// HasTypedNil reports whether err or one of its wrapped errors contains a nil
// concrete value.
func HasTypedNil(err error) bool {
	if err == nil {
		return false
	}

	value := reflect.ValueOf(err)
	if isNilable(value.Kind()) && value.IsNil() {
		return true
	}

	switch wrapped := err.(type) { //nolint:errorlint // errors.As can call Unwrap on a typed-nil error.
	case interface{ Unwrap() error }:
		return HasTypedNil(wrapped.Unwrap())
	case interface{ Unwrap() []error }:
		for _, child := range wrapped.Unwrap() {
			if HasTypedNil(child) {
				return true
			}
		}
	}

	return false
}

func isNilable(kind reflect.Kind) bool {
	return kind == reflect.Chan ||
		kind == reflect.Func ||
		kind == reflect.Interface ||
		kind == reflect.Map ||
		kind == reflect.Pointer ||
		kind == reflect.Slice
}
