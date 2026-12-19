package tokens

import (
	"os"
	"sync"
	"time"
)

// Live is tokens.yaml as serve sees it: reloaded whenever the file changes,
// so `onq tokens` takes effect without a restart. A broken file keeps the
// last good token set active.
type Live struct {
	path string
	// OnReload, when set, is called on each reload attempt without holding the lock.
	OnReload func(err error)

	mu   sync.Mutex
	set  *Set
	stat fileStat
}

type fileStat struct {
	size  int64
	mtime time.Time
	mode  os.FileMode
	ino   any
}

func statOf(path string) fileStat {
	fi, err := os.Stat(path)
	if err != nil {
		return fileStat{size: -1}
	}
	return fileStat{size: fi.Size(), mtime: fi.ModTime(), mode: fi.Mode(), ino: fileID(path, fi)}
}

// OpenLive loads tokens.yaml and prepares it for live reloading.
func OpenLive(path string) (*Live, error) {
	st := statOf(path)
	s, err := Load(path)
	if err != nil {
		return nil, err
	}
	return &Live{path: path, set: s, stat: st}, nil
}

// Path returns the path to tokens.yaml.
func (l *Live) Path() string { return l.path }

// Current returns the current token set, reloading from disk if changed.
func (l *Live) Current() *Set {
	st := statOf(l.path)
	l.mu.Lock()
	if st == l.stat {
		s := l.set
		l.mu.Unlock()
		return s
	}
	s, err := Load(l.path)
	l.stat = st
	if err == nil {
		l.set = s
	}
	cur := l.set
	l.mu.Unlock()
	if l.OnReload != nil {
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
	l.set, l.stat = s, st
	l.mu.Unlock()
	return s, nil
}
