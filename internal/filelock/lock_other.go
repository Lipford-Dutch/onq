//go:build !unix && !windows

package filelock

import "sync"

var mu sync.Mutex

// Lock serializes changes within this process; there is no file lock here.
func Lock(string) (func(), error) {
	mu.Lock()
	return mu.Unlock, nil
}
