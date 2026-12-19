//go:build !unix && !windows

package users

import "sync"

var mu sync.Mutex

// lock serializes changes within this process; there is no file lock here.
func lock(string) (func(), error) {
	mu.Lock()
	return mu.Unlock, nil
}
