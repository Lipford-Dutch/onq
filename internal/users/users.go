// Package users keeps the web UI's accounts in users.yaml in the data
// folder: each account's name, display name, role and password hash. The
// file is private like the secrets file, written atomically, and at least
// one admin always remains once there is an account.
package users

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	yaml "go.yaml.in/yaml/v4"

	"github.com/Lipford-Dutch/onq/internal/filelock"
	"github.com/Lipford-Dutch/onq/internal/fsutil"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// FileName is the accounts file inside the data folder.
const FileName = "users.yaml"

// retiredMarker is created beside users.yaml the first time an account is
// saved so emptying users.yaml later never re-enables web_password.
const retiredMarker = ".accounts-enabled"

func retiredPath(usersPath string) string {
	return filepath.Join(filepath.Dir(usersPath), retiredMarker)
}

// Retired reports whether accounts have ever been enabled in the data folder
// holding usersPath, retiring the shared web_password permanently.
func Retired(usersPath string) bool {
	if usersPath == "" {
		return false
	}
	_, err := os.Stat(retiredPath(usersPath))
	return err == nil
}

func markRetired(usersPath string) error {
	if usersPath == "" {
		return nil
	}
	p := retiredPath(usersPath)
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	return os.WriteFile(p, []byte("# Accounts have been enabled; web_password is retired.\n"), 0o600)
}

// Role is what an account may do. Each role may do everything the one
// before it may.
type Role string

// The roles, least first.
const (
	Viewer Role = "viewer" // reads workflows and runs
	Editor Role = "editor" // also fires, re-runs and changes workflows
	Admin  Role = "admin"  // also sees the settings and manages accounts
)

// Roles lists the roles, least first.
var Roles = []Role{Viewer, Editor, Admin}

// Rank orders the roles: 1 for viewer up to 3 for admin, 0 for no role.
func (r Role) Rank() int {
	for i, x := range Roles {
		if r == x {
			return i + 1
		}
	}
	return 0
}

// Valid reports whether r is one of the roles.
func (r Role) Valid() bool { return r.Rank() > 0 }

// Account is one login.
type Account struct {
	Name     string `yaml:"name"`     // typed at login
	Display  string `yaml:"display"`  // shown in the header; Name when empty
	Role     Role   `yaml:"role"`     // viewer, editor or admin
	Password string `yaml:"password"` // the hash; never the password
}

// Shown is the name the header shows.
func (a Account) Shown() string {
	if strings.TrimSpace(a.Display) != "" {
		return a.Display
	}
	return a.Name
}

// Errors the changes return.
var (
	ErrNotFound  = errors.New("no such account")
	ErrExists    = errors.New("an account with that name already exists")
	ErrLastAdmin = errors.New("it is the last admin; give another account the admin role first")
)

// Limits on names and display names.
const (
	MaxName    = 32
	MaxDisplay = 64
)

var nameRE = regexp.MustCompile(`^[a-z0-9_-]+$`)

// CheckName says what is wrong with a name, or nil.
func CheckName(name string) error {
	if name == "" || len(name) > MaxName || !nameRE.MatchString(name) {
		return fmt.Errorf("%q is not an account name; use 1 to %d lower case letters, digits, - and _", name, MaxName)
	}
	return nil
}

// CheckRole says what is wrong with a role, or nil.
func CheckRole(r Role) error {
	if !r.Valid() {
		return fmt.Errorf("%q is not a role; a role is viewer, editor or admin", string(r))
	}
	return nil
}

func checkDisplay(d string) error {
	if !utf8.ValidString(d) {
		return errors.New("the display name is not valid UTF-8 text")
	}
	if utf8.RuneCountInString(d) > MaxDisplay {
		return fmt.Errorf("the display name is longer than %d characters", MaxDisplay)
	}
	for _, r := range d {
		if unicode.IsControl(r) {
			return errors.New("the display name holds a control character")
		}
	}
	if out.FirstRefusedInName(d) != "" {
		return errors.New("the display name holds a control, bidirectional or invisible character")
	}
	return nil
}

// Set is the accounts as one load of the file found them. A Set that
// Load or Live returned is never changed; Update changes a fresh one.
type Set struct {
	accounts []Account // sorted by name
}

// Len is how many accounts there are.
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	return len(s.accounts)
}

// List returns the accounts sorted by name.
func (s *Set) List() []Account {
	if s == nil {
		return nil
	}
	return append([]Account(nil), s.accounts...)
}

// Get returns the account with this name.
func (s *Set) Get(name string) (Account, bool) {
	if s == nil {
		return Account{}, false
	}
	for _, a := range s.accounts {
		if a.Name == name {
			return a, true
		}
	}
	return Account{}, false
}

func (s *Set) index(name string) int {
	for i, a := range s.accounts {
		if a.Name == name {
			return i
		}
	}
	return -1
}

func (s *Set) admins() int {
	n := 0
	for _, a := range s.accounts {
		if a.Role == Admin {
			n++
		}
	}
	return n
}

// Add adds an account with this password. The first account must be an
// admin, so there is always one who can manage the rest.
func (s *Set) Add(name, display string, role Role, password string) error {
	display = strings.TrimSpace(display)
	if err := CheckName(name); err != nil {
		return err
	}
	if err := CheckRole(role); err != nil {
		return err
	}
	if err := checkDisplay(display); err != nil {
		return err
	}
	if s.index(name) >= 0 {
		return ErrExists
	}
	if len(s.accounts) == 0 && role != Admin {
		return errors.New("the first account must have the admin role, so someone can manage the others")
	}
	h, err := Hash(password)
	if err != nil {
		return err
	}
	s.accounts = append(s.accounts, Account{Name: name, Display: display, Role: role, Password: h})
	sort.Slice(s.accounts, func(i, j int) bool { return s.accounts[i].Name < s.accounts[j].Name })
	return nil
}

// Remove removes an account; the last admin cannot be removed.
func (s *Set) Remove(name string) error {
	i := s.index(name)
	if i < 0 {
		return ErrNotFound
	}
	if s.accounts[i].Role == Admin && s.admins() == 1 {
		return ErrLastAdmin
	}
	s.accounts = append(s.accounts[:i], s.accounts[i+1:]...)
	return nil
}

// SetRole changes an account's role; the last admin keeps admin.
func (s *Set) SetRole(name string, role Role) error {
	if err := CheckRole(role); err != nil {
		return err
	}
	i := s.index(name)
	if i < 0 {
		return ErrNotFound
	}
	if s.accounts[i].Role == Admin && role != Admin && s.admins() == 1 {
		return ErrLastAdmin
	}
	s.accounts[i].Role = role
	return nil
}

// SetPassword gives an account a new password.
func (s *Set) SetPassword(name, password string) error {
	i := s.index(name)
	if i < 0 {
		return ErrNotFound
	}
	h, err := Hash(password)
	if err != nil {
		return err
	}
	s.accounts[i].Password = h
	return nil
}

// SetDisplay changes an account's display name.
func (s *Set) SetDisplay(name, display string) error {
	i := s.index(name)
	if i < 0 {
		return ErrNotFound
	}
	if err := checkDisplay(display); err != nil {
		return err
	}
	s.accounts[i].Display = strings.TrimSpace(display)
	return nil
}

// Verify returns the account when the password is its own. A name with
// no account costs the same time as a wrong password, so the time taken
// does not tell which names exist.
func (s *Set) Verify(name, password string) (Account, bool) {
	a, ok := s.Get(name)
	if !ok {
		dummyVerify(password)
		return Account{}, false
	}
	if !Check(a.Password, password) {
		return Account{}, false
	}
	return a, true
}

// file is users.yaml.
type file struct {
	Users []Account `yaml:"users"`
}

// Load reads the accounts file. A missing file holds no accounts. A file
// other users can read or write, or that another user owns, is refused as
// the secrets file is.
func Load(path string) (*Set, error) {
	fh, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Set{}, nil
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
	if err := secrets.CheckAccess(fh, fi); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(fh)
	if err != nil {
		return nil, err
	}
	return parse(path, b)
}

var lineRE = regexp.MustCompile(`line \d+`)

// parse checks the file strictly. Its errors never quote the file, which
// holds password hashes.
func parse(path string, b []byte) (*Set, error) {
	var f file
	if len(bytes.TrimSpace(b)) > 0 {
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
			where := ""
			if m := lineRE.FindString(err.Error()); m != "" {
				where = " at " + m
			}
			return nil, fmt.Errorf("%s: the file is not a list of accounts%s; each has name, display, role and password", path, where)
		}
	}
	s := &Set{}
	seen := map[string]bool{}
	for i, a := range f.Users {
		where := fmt.Sprintf("%s: account %d", path, i+1)
		if err := CheckName(a.Name); err != nil {
			return nil, fmt.Errorf("%s: %v", where, err)
		}
		where = fmt.Sprintf("%s: account %s", path, a.Name)
		if seen[a.Name] {
			return nil, fmt.Errorf("%s: the name is used twice", where)
		}
		seen[a.Name] = true
		if err := CheckRole(a.Role); err != nil {
			return nil, fmt.Errorf("%s: %v", where, err)
		}
		if err := checkDisplay(a.Display); err != nil {
			return nil, fmt.Errorf("%s: %v", where, err)
		}
		if _, _, _, err := parseHash(a.Password); err != nil {
			return nil, fmt.Errorf("%s: the password is not a hash onq made; set it with: onq users passwd %s", where, a.Name)
		}
		s.accounts = append(s.accounts, a)
	}
	if len(s.accounts) > 0 && s.admins() == 0 {
		return nil, fmt.Errorf("%s: no account has the admin role; give one role: admin", path)
	}
	sort.Slice(s.accounts, func(i, j int) bool { return s.accounts[i].Name < s.accounts[j].Name })
	return s, nil
}

// save replaces the file atomically: a temp file in the same folder, mode
// 0600, synced, then renamed over the old one.
func (s *Set) save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var b bytes.Buffer
	b.WriteString("# OnQ accounts. Change them with onq users, or on the Users page.\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(file{Users: s.accounts}); err != nil {
		return err
	}
	enc.Close()
	tmp, err := os.CreateTemp(dir, ".users-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	if err := secrets.PreparePrivate(tmp); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b.Bytes()); err != nil {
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
	if err := fsutil.Rename(tmp.Name(), path); err != nil {
		return err
	}
	if len(s.accounts) > 0 {
		return markRetired(path)
	}
	return nil
}

// Update reads the file, lets change alter the accounts and writes the
// result, holding a lock so two changes at once (the CLI and serve) do
// not lose one another. Nothing is written when change fails. It returns
// the accounts as written.
func Update(path string, change func(*Set) error) (*Set, error) {
	s, _, err := update(path, change)
	return s, err
}

// afterUpdate, when set by a test, runs as soon as an update has released
// the lock: where another process's change can land.
var afterUpdate func()

// update is Update, also returning the file's stat as written, taken while
// the lock is still held so it belongs to this write and no later one.
func update(path string, change func(*Set) error) (*Set, stat, error) {
	s, st, err := func() (*Set, stat, error) {
		unlock, err := filelock.Lock(path)
		if errors.Is(err, filelock.ErrBusy) {
			return nil, stat{}, errors.New("another onq is changing the accounts file; try again")
		}
		if err != nil {
			return nil, stat{}, err
		}
		defer unlock()
		s, err := Load(path)
		if err != nil {
			return nil, stat{}, err
		}
		if err := change(s); err != nil {
			return nil, stat{}, err
		}
		if len(s.accounts) > 0 && s.admins() == 0 {
			return nil, stat{}, ErrLastAdmin
		}
		if err := s.save(path); err != nil {
			return nil, stat{}, err
		}
		return s, statOf(path), nil
	}()
	if afterUpdate != nil {
		afterUpdate()
	}
	return s, st, err
}
