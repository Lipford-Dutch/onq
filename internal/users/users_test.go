package users

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/filelock"
)

const pw = "a-long-password-1"

// TestMain makes hashing cheap; TestHashRoundTrip checks the real cost.
func TestMain(m *testing.M) {
	SetTestCost(1000)
	os.Exit(m.Run())
}

func TestHashRoundTrip(t *testing.T) {
	restore := SetTestCost(0)
	h, err := Hash(pw)
	restore()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "pbkdf2-sha256$600000$") || strings.Contains(h, pw) {
		t.Errorf("hash %q", h)
	}
	if !Check(h, pw) {
		t.Error("the right password does not match")
	}
	if Check(h, pw+"x") || Check(h, "") {
		t.Error("a wrong password matches")
	}
	h2, _ := Hash(pw)
	if h == h2 {
		t.Error("two hashes of one password are the same: no salt")
	}
}

func TestTamperedHash(t *testing.T) {
	h, _ := Hash(pw)
	parts := strings.Split(h, "$")
	for name, bad := range map[string]string{
		"scheme":     "pbkdf2-sha1$" + strings.Join(parts[1:], "$"),
		"iterations": parts[0] + "$1001$" + parts[2] + "$" + parts[3],
		"zero":       parts[0] + "$0$" + parts[2] + "$" + parts[3],
		"huge":       parts[0] + "$999999999$" + parts[2] + "$" + parts[3],
		"salt":       parts[0] + "$" + parts[1] + "$AAAAAAAAAAAAAAAAAAAAAA$" + parts[3],
		"key":        parts[0] + "$" + parts[1] + "$" + parts[2] + "$" + parts[3][:10],
		"padding":    h + "=",
		"empty":      "",
		"plain":      pw,
	} {
		if Check(bad, pw) {
			t.Errorf("%s: a tampered hash matches", name)
		}
	}
}

func TestPasswordRule(t *testing.T) {
	for _, p := range []string{"", "short", "123456789", strings.Repeat("x", 257)} {
		if _, err := Hash(p); err == nil {
			t.Errorf("%d characters accepted", len(p))
		}
	}
	for _, p := range []string{"1234567890", strings.Repeat("é", 10), strings.Repeat("x", 256)} {
		if err := CheckPassword(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
}

func TestNames(t *testing.T) {
	for _, n := range []string{"keith", "a", "ops-team_2", strings.Repeat("a", 32)} {
		if CheckName(n) != nil {
			t.Errorf("%q refused", n)
		}
	}
	for _, n := range []string{"", "Keith", "a b", "é", "a.b", strings.Repeat("a", 33), "../x"} {
		if CheckName(n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
	s := &Set{}
	if err := s.Add("keith", "", Admin, pw); err != nil {
		t.Fatal(err)
	}
	if err := s.Add("keith", "", Viewer, pw); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate: %v", err)
	}
	if err := s.Add("Bad", "", Viewer, pw); err == nil {
		t.Error("a bad name was added")
	}
	if err := s.Add("ann", "", Role("owner"), pw); err == nil {
		t.Error("a bad role was added")
	}
}

func TestFirstAccountIsAdmin(t *testing.T) {
	s := &Set{}
	if err := s.Add("ann", "", Viewer, pw); err == nil {
		t.Error("a first account that is not an admin was added")
	}
}

func TestLastAdmin(t *testing.T) {
	s := &Set{}
	s.Add("keith", "", Admin, pw)
	s.Add("ann", "", Viewer, pw)
	if err := s.Remove("keith"); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("remove: %v", err)
	}
	if err := s.SetRole("keith", Editor); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("demote: %v", err)
	}
	if err := s.SetRole("ann", Admin); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRole("keith", Viewer); err != nil {
		t.Errorf("with a second admin: %v", err)
	}
	if err := s.Remove("nobody"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
	if err := s.Remove("ann"); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("remove the other: %v", err)
	}
}

func TestVerify(t *testing.T) {
	s := &Set{}
	s.Add("keith", "Keith B", Admin, pw)
	if a, ok := s.Verify("keith", pw); !ok || a.Name != "keith" || a.Shown() != "Keith B" {
		t.Errorf("right password: %v %+v", ok, a)
	}
	if _, ok := s.Verify("keith", "wrong-password"); ok {
		t.Error("wrong password verified")
	}
	if _, ok := s.Verify("nobody", pw); ok {
		t.Error("unknown name verified")
	}
}

// TestVerifyTiming checks an unknown name takes about as long as a wrong
// password: the work is the same, so the time does not tell names apart.
func TestVerifyTiming(t *testing.T) {
	defer SetTestCost(50000)()
	s := &Set{}
	s.Add("keith", "", Admin, pw)
	took := func(name string) time.Duration {
		best := time.Hour
		for i := 0; i < 3; i++ {
			t0 := time.Now()
			s.Verify(name, "wrong-password")
			best = min(best, time.Since(t0))
		}
		return best
	}
	known, unknown := took("keith"), took("nobody")
	if unknown < known/2 || unknown > known*2 {
		t.Errorf("wrong password %v, unknown name %v", known, unknown)
	}
}

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if s, err := Load(path); err != nil || s.Len() != 0 {
		t.Fatalf("missing file: %v %v", s, err)
	}
	_, err := Update(path, func(s *Set) error { return s.Add("keith", "Keith", Admin, pw) })
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), pw) || !strings.Contains(string(b), "pbkdf2-sha256$") {
		t.Errorf("file:\n%s", b)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Verify("keith", pw); !ok {
		t.Error("the saved account does not verify")
	}
	// A failing change writes nothing.
	before, _ := os.ReadFile(path)
	if _, err := Update(path, func(s *Set) error { return s.Remove("keith") }); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("remove last admin: %v", err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("a refused change wrote the file")
	}
}

func TestFileModeRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	path := filepath.Join(t.TempDir(), FileName)
	Update(path, func(s *Set) error { return s.Add("keith", "", Admin, pw) })
	os.Chmod(path, 0o640)
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("group-readable: %v", err)
	}
	os.Chmod(path, 0o604)
	if _, err := Load(path); err == nil {
		t.Error("other-readable file loaded")
	}
}

func TestStrictLoad(t *testing.T) {
	h, _ := Hash(pw)
	for name, body := range map[string]string{
		"unknown key": "users:\n  - name: keith\n    role: admin\n    password: " + h + "\n    shoe: 9\n",
		"bad role":    "users:\n  - name: keith\n    role: boss\n    password: " + h + "\n",
		"bad name":    "users:\n  - name: Keith\n    role: admin\n    password: " + h + "\n",
		"twice":       "users:\n  - name: keith\n    role: admin\n    password: " + h + "\n  - name: keith\n    role: admin\n    password: " + h + "\n",
		"no admin":    "users:\n  - name: keith\n    role: viewer\n    password: " + h + "\n",
		"plain pw":    "users:\n  - name: keith\n    role: admin\n    password: hunter2hunter2\n",
		"not yaml":    "users: [\n",
		"type":        "users:\n  - name: keith\n    role: admin\n    password: [" + h + "]\n",
	} {
		path := filepath.Join(t.TempDir(), FileName)
		os.WriteFile(path, []byte(body), 0o600)
		_, err := Load(path)
		if err == nil {
			t.Errorf("%s: loaded", name)
			continue
		}
		if strings.Contains(err.Error(), h) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error quotes the password or hash: %v", name, err)
		}
	}
}

// TestConcurrentUpdates checks that changes at once all land and the file
// stays whole.
func TestConcurrentUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	h, _ := Hash(pw)
	os.WriteFile(path, []byte("users:\n  - name: admin\n    role: admin\n    password: "+h+"\n"), 0o600)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Update(path, func(s *Set) error {
				// Add with a stored hash, so the test does not spend the hashing time eight times.
				s.accounts = append(s.accounts, Account{Name: fmt.Sprintf("u%d", i), Role: Viewer, Password: h})
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Len() != 9 {
		t.Errorf("%d accounts, want 9", s.Len())
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".users-*"))
	if len(left) > 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestLiveReloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	l, err := OpenLive(path)
	if err != nil {
		t.Fatal(err)
	}
	if l.Current().Len() != 0 {
		t.Fatal("accounts in a missing file")
	}
	var reloads []error
	l.OnReload = func(err error) { reloads = append(reloads, err) }
	if _, err := Update(path, func(s *Set) error { return s.Add("keith", "", Admin, pw) }); err != nil {
		t.Fatal(err)
	}
	if l.Current().Len() != 1 || len(reloads) != 1 || reloads[0] != nil {
		t.Fatalf("after a change elsewhere: %d accounts, reloads %v", l.Current().Len(), reloads)
	}
	// A broken file keeps the accounts that were loaded.
	os.WriteFile(path, []byte("users: [\n"), 0o600)
	if l.Current().Len() != 1 || len(reloads) != 2 || reloads[1] == nil {
		t.Errorf("after a broken edit: %d accounts, reloads %v", l.Current().Len(), reloads)
	}
}

// TestDisplayRule refuses display names that are not plain text.
func TestDisplayRule(t *testing.T) {
	s := &Set{}
	s.Add("keith", "", Admin, pw)
	for name, d := range map[string]string{
		"invalid UTF-8": "Keith \xff",
		"newline":       "Keith\nB",
		"escape":        "Keith \x1b[31m",
		"C1 control":    "Keith \u0085B",
		"too long":      strings.Repeat("é", MaxDisplay+1),
	} {
		if err := s.SetDisplay("keith", d); err == nil {
			t.Errorf("%s accepted", name)
		}
		if err := s.Add("ann", d, Viewer, pw); err == nil {
			t.Errorf("%s accepted at add", name)
		}
	}
	if err := s.SetDisplay("keith", strings.Repeat("é", MaxDisplay)); err != nil {
		t.Errorf("64 characters: %v", err)
	}
}

// TestLiveUpdateRace: a change written by someone else just after Live's
// own change is not hidden behind Live's cache.
func TestLiveUpdateRace(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	l, err := OpenLive(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Update(func(s *Set) error { return s.Add("keith", "", Admin, pw) }); err != nil {
		t.Fatal(err)
	}
	afterUpdate = func() {
		afterUpdate = nil
		// Another process adds an account the moment the lock is free.
		if _, err := Update(path, func(s *Set) error { return s.Add("ann", "", Viewer, pw) }); err != nil {
			t.Error(err)
		}
	}
	defer func() { afterUpdate = nil }()
	if _, err := l.Update(func(s *Set) error { return s.Add("bo", "", Viewer, pw) }); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Current().Get("ann"); !ok {
		t.Error("the other change is hidden: the cached accounts lack ann")
	}
}

// TestLiveNoticesMode: making the file readable by others while serve runs
// is noticed, and the file is refused.
func TestLiveNoticesMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	path := filepath.Join(t.TempDir(), FileName)
	if _, err := Update(path, func(s *Set) error { return s.Add("keith", "", Admin, pw) }); err != nil {
		t.Fatal(err)
	}
	l, err := OpenLive(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []error
	l.OnReload = func(err error) { got = append(got, err) }
	os.Chmod(path, 0o644)
	l.Current()
	if len(got) != 1 || got[0] == nil || !strings.Contains(got[0].Error(), "chmod 600") {
		t.Errorf("reloads after chmod 644: %v", got)
	}
}

func TestAccountsHeldLockTimesOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	unlock, err := filelock.Lock(path)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	defer unlock()

	prev := filelock.Timeout
	filelock.Timeout = 150 * time.Millisecond
	t.Cleanup(func() { filelock.Timeout = prev })

	start := time.Now()
	_, err = Update(path, func(s *Set) error { return s.Add("keith", "", Admin, pw) })
	if err == nil || !strings.Contains(err.Error(), "another onq is changing the accounts file; try again") {
		t.Fatalf("Update with held lock = %v, want plain busy message", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Update took %v, expected bounded timeout", elapsed)
	}
}
