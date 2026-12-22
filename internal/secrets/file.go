package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Lipford-Dutch/onq/internal/filelock"
	"github.com/Lipford-Dutch/onq/internal/fsutil"
)

// FileName is the secrets file inside the data folder.
const FileName = "secrets"

// File is the secrets file: a JSON object of name to value, mode 0600,
// owned by the user who runs onq.
type File struct {
	path   string
	values Map
}

// OpenFile reads the secrets file at path. A missing file holds no
// secrets. A file other users can read or write, or that another user
// owns, is refused with an error naming the path and the fix.
func OpenFile(path string) (*File, error) {
	f := &File{path: path, values: Map{}}
	fh, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if err := CheckAccess(fh, fi); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(fh)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(b, &f.values); err != nil {
		return nil, fmt.Errorf("%s is not a JSON object of name to value: %v", path, err)
	}
	return f, nil
}

// Path is where the file lives.
func (f *File) Path() string { return f.path }

// Get returns a secret's value.
func (f *File) Get(name string) (string, bool) { return f.values.Get(name) }

// Names returns the secrets in the file, sorted.
func (f *File) Names() []string { return f.values.Names() }

// ErrBusy is returned when another process holds the secrets file lock.
var ErrBusy = errors.New("another onq is changing the secrets file; try again")

// SetInFile takes a cross-process lock beside path, reads the secrets file,
// stores name=value, and atomically writes the result.
func SetInFile(path, name, value string) error {
	// A refused name or value creates nothing: no folder, no lock file.
	if err := CheckEntry(name, value); err != nil {
		return err
	}
	unlock, err := filelock.Lock(path)
	if errors.Is(err, filelock.ErrBusy) {
		return ErrBusy
	}
	if err != nil {
		return err
	}
	defer unlock()
	f, err := OpenFile(path)
	if err != nil {
		return err
	}
	return f.Set(name, value)
}

// RemoveFromFile takes a cross-process lock beside path, reads the secrets
// file, deletes name if present, and atomically writes the result. It reports
// false when the file did not hold name.
func RemoveFromFile(path, name string) (bool, error) {
	unlock, err := filelock.Lock(path)
	if errors.Is(err, filelock.ErrBusy) {
		return false, ErrBusy
	}
	if err != nil {
		return false, err
	}
	defer unlock()
	f, err := OpenFile(path)
	if err != nil {
		return false, err
	}
	return f.Remove(name)
}

// CheckEntry says why name and value cannot be stored, or nil.
func CheckEntry(name, value string) error {
	if !ValidName(name) {
		return fmt.Errorf("%q is not a secret name; use lowercase letters, digits and _, starting with a letter", name)
	}
	if value == "" {
		return errors.New("the value is empty; a secret needs a value")
	}
	if len(value) < MinLength {
		return fmt.Errorf("the value is %d characters; a secret needs at least %d, so that hiding it never hides ordinary text", len(value), MinLength)
	}
	return nil
}

// Set stores a secret and writes the file.
func (f *File) Set(name, value string) error {
	if err := CheckEntry(name, value); err != nil {
		return err
	}
	f.values[name] = value
	return f.write()
}

// Remove deletes a secret and writes the file. It reports false when the
// file did not hold the name.
func (f *File) Remove(name string) (bool, error) {
	if _, ok := f.values[name]; !ok {
		return false, nil
	}
	delete(f.values, name)
	return true, f.write()
}

// write replaces the file atomically: a temp file in the same folder,
// mode 0600, synced, then renamed over the old one.
func (f *File) write() error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f.values, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".secrets-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	if err := PreparePrivate(tmp); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return fsutil.Rename(tmp.Name(), f.path)
}

// PreparePrivate checks inherited Windows permissions before writing any data.
func PreparePrivate(f *os.File) error {
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	return CheckAccess(f, fi)
}
