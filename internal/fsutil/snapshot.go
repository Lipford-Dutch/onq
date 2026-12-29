package fsutil

import (
	"os"
	"time"
)

// FileStat identifies a revision, including permission changes and replacements.
type FileStat struct {
	size  int64
	mtime time.Time
	mode  os.FileMode // a chmod alone is a change: the file may now be refused
	ino   any
}

func StatOf(path string) FileStat {
	fi, err := os.Stat(path)
	if err != nil {
		return FileStat{size: -1}
	}
	return FileStat{size: fi.Size(), mtime: fi.ModTime(), mode: fi.Mode(), ino: fileID(path, fi)}
}

// Snapshot retains the last good load, including when a changed file is invalid.
// Callers hold their own lock across refresh and any account-specific updates.
type Snapshot[T any] struct {
	Set  *T
	Stat FileStat
}

func (s *Snapshot[T]) Refresh(path string, st FileStat, load func(string) (*T, error)) (bool, error) {
	if st == s.Stat {
		return false, nil
	}
	next, err := load(path)
	s.Stat = st
	if err == nil {
		s.Set = next
	}
	return true, err
}
