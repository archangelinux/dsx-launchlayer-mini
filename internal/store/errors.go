package store

import "errors"

var (
	ErrNotFound      = errors.New("not found")
	ErrDuplicateKey  = errors.New("duplicate idempotency key")
	ErrQuotaExceeded = errors.New("quota exceeded")
)
