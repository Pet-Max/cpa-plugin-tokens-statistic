package errs

import (
	"fmt"
)

// StatusError pairs an HTTP status with an optional stable, machine-readable
// code. Clients act on the code (for example "the database changed, reload")
// instead of matching the human-readable message.
type StatusError struct {
	status int
	code   string
	err    error
}

func (e *StatusError) Error() string { return e.err.Error() }
func (e *StatusError) Unwrap() error { return e.err }
func (e *StatusError) Code() string  { return e.code }

func WithStatus(status int, format string, args ...any) error {
	return &StatusError{status: status, err: fmt.Errorf(format, args...)}
}

// WithCode is WithStatus for conditions that clients distinguish by code.
func WithCode(status int, code, format string, args ...any) error {
	return &StatusError{status: status, code: code, err: fmt.Errorf(format, args...)}
}

func HTTPStatus(err error) int {
	var target *StatusError
	if err != nil && asStatusError(err, &target) {
		return target.status
	}
	return 500
}

// Code returns the code of the first StatusError in err's chain, or "".
func Code(err error) string {
	var target *StatusError
	if err != nil && asStatusError(err, &target) {
		return target.code
	}
	return ""
}

func asStatusError(err error, target **StatusError) bool {
	for err != nil {
		if current, ok := err.(*StatusError); ok {
			*target = current
			return true
		}
		type unwrapper interface{ Unwrap() error }
		unwrapped, ok := err.(unwrapper)
		if !ok {
			break
		}
		err = unwrapped.Unwrap()
	}
	return false
}
