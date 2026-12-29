package users

import (
	"sync"

	"github.com/Lipford-Dutch/onq/internal/fsutil"
)

// Live is the accounts file as serve sees it: loaded again whenever the
// file changes, so onq users takes effect without a restart. A change that
// does not load keeps the accounts as they were.
type Live struct {
	path string
	// OnReload, when set, is told of each reload: err is nil when the new
	// file loaded. It is called without Live's lock held.
	OnReload func(err error)

	mu       sync.Mutex
	snapshot fsutil.Snapshot[Set]
	retired  bool
}

// OpenLive loads the file; an error means it cannot be used.
func OpenLive(path string) (*Live, error) {
	st := fsutil.StatOf(path)
	s, err := Load(path)
	if err != nil {
		return nil, err
	}
	retired := s.Len() > 0 || Retired(path)
	if s.Len() > 0 {
		_ = markRetired(path)
	}
	return &Live{path: path, snapshot: fsutil.Snapshot[Set]{Set: s, Stat: st}, retired: retired}, nil
}

// Path is the accounts file.
func (l *Live) Path() string { return l.path }

// Retired reports whether accounts have ever existed in this data folder,
// retiring the shared web_password permanently.
func (l *Live) Retired() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.retired || l.snapshot.Set.Len() > 0 {
		l.retired = true
		return true
	}
	if Retired(l.path) {
		l.retired = true
		return true
	}
	return false
}

// Current returns the accounts, loading the file again if it changed.
func (l *Live) Current() *Set {
	st := fsutil.StatOf(l.path)
	l.mu.Lock()
	changed, err := l.snapshot.Refresh(l.path, st, Load)
	cur := l.snapshot.Set
	if changed && err == nil && cur.Len() > 0 {
		l.retired = true
		_ = markRetired(l.path)
	}
	l.mu.Unlock()
	if changed && l.OnReload != nil {
		l.OnReload(err)
	}
	return cur
}

// Update changes the file as Update does and returns the new accounts.
func (l *Live) Update(change func(*Set) error) (*Set, error) {
	s, st, err := update(l.path, change)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.snapshot = fsutil.Snapshot[Set]{Set: s, Stat: st}
	if s.Len() > 0 {
		l.retired = true
	}
	l.mu.Unlock()
	return s, nil
}
