package nico

import (
	"errors"
	"fmt"
)

// a non-2xx response or a transport failure from NICo
type Error struct {
	Status    int // 0 for a transport failure such as a timeout
	Message   string
	Retryable bool
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return "nico: " + e.Message
	}
	return fmt.Sprintf("nico: %d %s", e.Status, e.Message)
}

// true when the operations engine should retry the step
func IsRetryable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Retryable
}

// true when NICo says the resource does not exist
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == 404
}
