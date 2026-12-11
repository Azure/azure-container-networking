package errutils

import (
	"errors"
	"reflect"
)

type uninspectableError struct {
	typeName string
}

func (e *uninspectableError) Error() string {
	return "error cannot be inspected because Unwrap panicked: " + e.typeName
}

// IsNil reports whether err is nil or contains a nil concrete value.
func IsNil(err error) bool {
	if err == nil {
		return true
	}

	value := reflect.ValueOf(err)
	return isNilable(value.Kind()) && value.IsNil()
}

// Normalize removes error branches containing typed nil values while preserving
// valid siblings in multi-errors.
func Normalize(err error) error {
	_, normalized := normalize(err)
	return normalized
}

func normalize(err error) (bool, error) {
	if IsNil(err) {
		return err != nil, nil
	}

	switch wrapped := err.(type) { //nolint:errorlint // errors.As can call Unwrap on a typed-nil error.
	case interface{ Unwrap() error }:
		ok, child := unwrap(wrapped)
		if !ok {
			return true, newUninspectableError(wrapped)
		}
		changed, normalizedChild := normalize(child)
		if !changed {
			break
		}
		return true, normalizedChild
	case interface{ Unwrap() []error }:
		children, ok := unwrapMany(wrapped)
		if !ok {
			return true, newUninspectableError(wrapped)
		}
		normalized := make([]error, 0, len(children))
		changed := false
		for _, child := range children {
			childChanged, normalizedChild := normalize(child)
			changed = changed || childChanged
			if normalizedChild != nil {
				normalized = append(normalized, normalizedChild)
			}
		}
		if changed {
			switch len(normalized) {
			case 0:
				return true, nil
			case 1:
				return true, normalized[0]
			default:
				return true, errors.Join(normalized...)
			}
		}
	}

	return false, err
}

func newUninspectableError(err any) error {
	return &uninspectableError{typeName: reflect.TypeOf(err).String()}
}

func unwrap(err interface{ Unwrap() error }) (ok bool, child error) {
	defer func() {
		if recover() != nil {
			ok = false
			child = nil
		}
	}()
	return true, err.Unwrap() //nolint:wrapcheck // The wrapped error is inspected, not returned from this package.
}

func unwrapMany(err interface{ Unwrap() []error }) (children []error, ok bool) {
	defer func() {
		if recover() != nil {
			children = nil
			ok = false
		}
	}()
	return err.Unwrap(), true
}

func isNilable(kind reflect.Kind) bool {
	return kind == reflect.Chan ||
		kind == reflect.Func ||
		kind == reflect.Interface ||
		kind == reflect.Map ||
		kind == reflect.Pointer ||
		kind == reflect.Slice
}
