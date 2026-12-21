// Package filelock provides a cross-process exclusive lock on a sibling
// "<path>.lock" file so concurrent updates from the CLI and serve serialize.
package filelock

import (
	"errors"
	"time"
)

// ErrBusy is returned when another process holds the lock past Timeout.
var ErrBusy = errors.New("lock is held by another process")

// Timeout is how long Lock waits for a held sibling lock before returning ErrBusy.
var Timeout = 5 * time.Second

const retryInterval = 25 * time.Millisecond
