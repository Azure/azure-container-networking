package log

import (
	"errors"
	"fmt"
	"io"

	"github.com/Azure/azure-container-networking/internal/errutils"
)

type ErrorWithoutStackTrace struct {
	error
}

func (l *ErrorWithoutStackTrace) Error() string {
	if l == nil || l.error == nil {
		return ""
	}
	return l.error.Error()
}

func (l *ErrorWithoutStackTrace) Format(s fmt.State, verb rune) {
	// if the error is nil, nothing should happen
	if l == nil || l.error == nil {
		return
	}
	v := verb
	// replace uses of %v with %s
	if v == 'v' {
		v = 's'
	}
	// if the error implements formatter (which it should)
	var formatter fmt.Formatter
	if errors.As(l.error, &formatter) {
		formatter.Format(s, v)
	} else {
		_, _ = io.WriteString(s, l.error.Error())
	}
}

func (l *ErrorWithoutStackTrace) Unwrap() error {
	if l == nil {
		return nil
	}
	return l.error
}

func NewErrorWithoutStackTrace(err error) *ErrorWithoutStackTrace {
	if errutils.HasTypedNil(err) {
		err = nil
	}
	return &ErrorWithoutStackTrace{err}
}
