package tokens

import (
	"sync"

	"github.com/Lipford-Dutch/onq/internal/fsutil"
)

// Live is tokens.yaml as serve sees it: reloaded whenever the file changes,
// so `onq tokens` takes effect without a restart. A broken file keeps the
// last good token set active.
type Live struct {
	path string
	// OnReload, when set, is called on each reload attempt without holding the lock.
	OnReload func(err error)

	mu       sync.Mutex
	snapshot fsutil.Snapshot[Set]
}

// OpenLive loads tokens.yaml and prepares it for live reloading.
func OpenLive(path string) (*Live, error) {
	st := fsutil.StatOf(path)
	s, err := Load(path)
	if err != nil {
		return nil, err
	}
	return &Live{path: path, snapshot: fsutil.Snapshot[Set]{Set: s, Stat: st}}, nil
}

// Path returns the path to tokens.yaml.
func (l *Live) Path() string { return l.path }

// Current returns the current token set, reloading from disk if changed.
func (l *Live) Current() *Set {
	st := fsutil.StatOf(l.path)
	l.mu.Lock()
	changed, err := l.snapshot.Refresh(l.path, st, Load)
	cur := l.snapshot.Set
	l.mu.Unlock()
	if changed && l.OnReload != nil {
		l.OnReload(err)
	}
	return cur
}

// Update atomically modifies tokens.yaml and updates the in-memory snapshot.
func (l *Live) Update(change func(*Set) error) (*Set, error) {
	s, st, err := update(l.path, change)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.snapshot = fsutil.Snapshot[Set]{Set: s, Stat: st}
	l.mu.Unlock()
	return s, nil
}
