package storage

import "errors"

var (
	// ErrNotFound indicates a missing row or a resource invisible to the caller.
	ErrNotFound = errors.New("not found")
	// ErrConflict indicates a uniqueness or optimistic-concurrency conflict.
	ErrConflict = errors.New("conflict")
	// ErrInvalidInput indicates user-supplied data failed validation.
	ErrInvalidInput = errors.New("invalid input")
)
