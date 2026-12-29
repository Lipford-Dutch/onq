package fsutil

import (
	"os"
	"path/filepath"
)

// WriteAtomic replaces path only once its sibling temporary file is synced
// and closed. Private files must pass their access check before any write.
// The CLI instead sets the final mode after closing its temporary file.
func WriteAtomic(path, pattern string, data []byte, prepare func(*os.File) error, finalMode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() {
		if tmp != nil {
			tmp.Close()
		}
		if name != "" {
			os.Remove(name)
		}
	}()
	if prepare != nil {
		if err := prepare(tmp); err != nil {
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	err = tmp.Close()
	tmp = nil
	if err != nil {
		return err
	}
	if finalMode != 0 {
		if err := os.Chmod(name, finalMode); err != nil {
			return err
		}
	}
	if err := Rename(name, path); err != nil {
		return err
	}
	name = ""
	return nil
}
