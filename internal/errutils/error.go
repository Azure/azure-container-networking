package errutils

import (
	"errors"
	"reflect"
	"strings"
)

type normalizedWrapper struct {
	message string
	err     error
}

func (e *normalizedWrapper) Error() string {
	return e.message
}

func (e *normalizedWrapper) Unwrap() error {
	return e.err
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
		child := wrapped.Unwrap()
		changed, normalizedChild := normalize(child)
		if !changed {
			break
		}
		if normalizedChild == nil {
			return true, nil
		}

		message, ok := safeErrorMessage(err)
		if !ok {
			return true, normalizedChild
		}
		childMessage, childOK := safeErrorMessage(child)
		normalizedChildMessage, normalizedChildOK := safeErrorMessage(normalizedChild)
		if childOK && normalizedChildOK && childMessage != "" && strings.HasSuffix(message, childMessage) {
			message = strings.TrimSuffix(message, childMessage) + normalizedChildMessage
		}
		return true, &normalizedWrapper{message: message, err: normalizedChild}
	case interface{ Unwrap() []error }:
		children := wrapped.Unwrap()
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

func safeErrorMessage(err error) (message string, ok bool) {
	defer func() {
		if recover() != nil {
			message = ""
			ok = false
		}
	}()
	return err.Error(), true
}

func isNilable(kind reflect.Kind) bool {
	return kind == reflect.Chan ||
		kind == reflect.Func ||
		kind == reflect.Interface ||
		kind == reflect.Map ||
		kind == reflect.Pointer ||
		kind == reflect.Slice
}
