package secrets

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/filelock"
)

func TestFromEnv(t *testing.T) {
	s := FromEnv([]string{"ONQ_SECRET_CHAT_WEBHOOK=https://x/y", "ONQ_SECRET_=nope", "PATH=/bin", "ONQ_SECRET_TOKEN=a=b"})
	if got := s.Names(); !reflect.DeepEqual(got, []string{"chat_webhook", "token"}) {
		t.Errorf("Names() = %v", got)
	}
	if v, ok := s.Get("token"); !ok || v != "a=b" {
		t.Errorf("token = %q, %v", v, ok)
	}
	if _, ok := s.Get("path"); ok {
		t.Error("PATH is not a secret")
	}
	if EnvName("chat_webhook") != "ONQ_SECRET_CHAT_WEBHOOK" {
		t.Error(EnvName("chat_webhook"))
	}
}

func TestEmptyIsNotDefined(t *testing.T) {
	s := FromEnv([]string{"ONQ_SECRET_TOK=", "ONQ_SECRET_SET=x"})
	if _, ok := s.Get("tok"); ok {
		t.Error("an empty secret counts as defined")
	}
	if got := s.Names(); !reflect.DeepEqual(got, []string{"set"}) {
		t.Errorf("Names() = %v", got)
	}
}

func TestRedactorForms(t *testing.T) {
	const tok = "s3cr3t/t0ken+&<x>"
	r := NewRedactor(Map{"tok": tok})
	basic := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+tok))
	cases := []struct{ name, in string }{
		{"plain", "the token is " + tok + "."},
		{"in a URL query", "https://x.example/?key=" + url.QueryEscape(tok) + "&a=1"},
		{"in a URL path", "https://x.example/" + url.PathEscape(tok) + "/go"},
		{"in a header", "Authorization: Bearer " + tok},
		{"in JSON", `{"token":"s3cr3t/t0ken+&<x>"}`},
		{"in JSON unescaped html", `{"token":"` + tok + `"}`},
		{"base64 basic header", basic},
		{"base64 url alphabet", base64.RawURLEncoding.EncodeToString([]byte("ab" + tok + "cd"))},
		{"in a command's output", "line one\nprinted " + tok + "\nline three"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := r.String(c.in)
			if !strings.Contains(got, Mask+" ${secrets.tok}") {
				t.Errorf("not redacted: %q", got)
			}
			for _, leak := range []string{tok, "s3cr3t", "t0ken"} {
				if strings.Contains(got, leak) {
					t.Errorf("%q still holds %q", got, leak)
				}
			}
		})
	}
}

func TestRedactorOverlaps(t *testing.T) {
	r := NewRedactor(Map{"inner": "abcdefgh", "outer": "xxabcdefghxx", "left": "11112222", "right": "22223333"})
	cases := []struct{ in, want string }{
		{"key abcdefgh here", "key •••• ${secrets.inner} here"},
		{"xxabcdefghxx", "•••• ${secrets.outer}"},
		{"111122223333", "•••• ${secrets.left}"}, // overlapping secrets are hidden as one stretch
		{"abcdefghabcdefgh", "•••• ${secrets.inner}•••• ${secrets.inner}"},
		{"nothing", "nothing"},
		{"", ""},
	}
	for _, c := range cases {
		if got := r.String(c.in); got != c.want {
			t.Errorf("String(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRedactorValue(t *testing.T) {
	r := NewRedactor(Map{"short": "abcdefgh"})
	in := map[string]any{"a": []any{"abcdefgh", int64(1)}, "abcdefgh": true, "h": map[string]string{"k": "abcdefgh"}}
	got := r.Value(in)
	want := map[string]any{
		"a": []any{"•••• ${secrets.short}", int64(1)}, "•••• ${secrets.short}": true,
		"h": map[string]any{"k": "•••• ${secrets.short}"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Value() = %v", got)
	}
	if in["a"].([]any)[0] != "abcdefgh" {
		t.Error("Value changed its input")
	}
}

func TestFileSetListRemove(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", FileName)
	f, err := OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Set("api_token", "value-1234"); err != nil {
		t.Fatal(err)
	}
	if err := f.Set("b", "multi\nline value"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	f, err = OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Get("b"); v != "multi\nline value" {
		t.Errorf("b = %q", v)
	}
	if got := f.Names(); !reflect.DeepEqual(got, []string{"api_token", "b"}) {
		t.Errorf("Names() = %v", got)
	}
	if ok, err := f.Remove("b"); !ok || err != nil {
		t.Errorf("Remove = %v, %v", ok, err)
	}
	if ok, _ := f.Remove("b"); ok {
		t.Error("removed b twice")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("temp files left behind: %v", entries)
	}
}

func TestFileSetRefuses(t *testing.T) {
	f, _ := OpenFile(filepath.Join(t.TempDir(), FileName))
	cases := []struct{ name, value, err string }{
		{"Bad", "long enough value", "not a secret name"},
		{"1x", "long enough value", "not a secret name"},
		{"ok", "", "empty"},
		{"ok", "short", "at least 8"},
	}
	for _, c := range cases {
		if err := f.Set(c.name, c.value); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("Set(%q, %q) = %v, want %q", c.name, c.value, err, c.err)
		}
	}
}

func TestFileRefusedWhenOthersCanRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	path := filepath.Join(t.TempDir(), FileName)
	for _, mode := range []os.FileMode{0o640, 0o604, 0o660, 0o644} {
		if err := os.WriteFile(path, []byte(`{"a":"long enough"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, err := OpenFile(path)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "chmod 600 "+path) {
			t.Errorf("mode %o: err = %v", mode, err)
		}
	}
	os.Chmod(path, 0o600)
	if _, err := OpenFile(path); err != nil {
		t.Errorf("mode 0600 refused: %v", err)
	}
}

func TestLoadEnvironmentWins(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	f, _ := OpenFile(path)
	f.Set("both", "from-the-file")
	f.Set("file_only", "file-only-value")
	s, warnings, err := Load(path, []string{"ONQ_SECRET_BOTH=from-the-environment", "ONQ_SECRET_TINY=abc"})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := s.Get("both"); v != "from-the-environment" {
		t.Errorf("both = %q", v)
	}
	if v, _ := s.Get("file_only"); v != "file-only-value" {
		t.Errorf("file_only = %q", v)
	}
	if _, ok := s.Get("tiny"); ok || len(warnings) != 1 || !strings.Contains(warnings[0], "tiny") {
		t.Errorf("a short secret was kept, or not warned about: %v", warnings)
	}
}

func TestRedactorValueOtherShapes(t *testing.T) {
	r := NewRedactor(Map{"k": "abcdefgh"})
	got := r.Value([]map[string]any{{"x": "abcdefgh"}})
	want := []any{map[string]any{"x": "•••• ${secrets.k}"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Value() = %#v", got)
	}
}

func TestSecretsConcurrentHelper(t *testing.T) {
	if os.Getenv("ONQ_TEST_SECRETS_HELPER") != "1" {
		return
	}
	path := os.Getenv("ONQ_TEST_SECRETS_PATH")
	prefix := os.Getenv("ONQ_TEST_SECRETS_PREFIX")
	count, err := strconv.Atoi(os.Getenv("ONQ_TEST_SECRETS_COUNT"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("%s_%02d", prefix, i)
		val := fmt.Sprintf("value-%s-%02d", prefix, i)
		if err := SetInFile(path, name, val); err != nil {
			t.Fatalf("SetInFile(%s): %v", name, err)
		}
	}
}

func TestSecretsConcurrentTwoProcessesLoseNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	const perProc = 25 // 2 processes * 25 = 50 concurrent sets of distinct names
	prefixes := []string{"proc_a", "proc_b"}
	errs := make([]error, len(prefixes))
	outs := make([][]byte, len(prefixes))
	var wg sync.WaitGroup
	for i, prefix := range prefixes {
		wg.Add(1)
		go func(idx int, pfx string) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestSecretsConcurrentHelper$")
			cmd.Env = append(os.Environ(),
				"ONQ_TEST_SECRETS_HELPER=1",
				"ONQ_TEST_SECRETS_PATH="+path,
				"ONQ_TEST_SECRETS_PREFIX="+pfx,
				"ONQ_TEST_SECRETS_COUNT="+strconv.Itoa(perProc),
			)
			outs[idx], errs[idx] = cmd.CombinedOutput()
		}(i, prefix)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("helper %s failed: %v\n%s", prefixes[i], err, outs[i])
		}
	}
	f, err := OpenFile(path)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	for _, pfx := range prefixes {
		for i := 0; i < perProc; i++ {
			name := fmt.Sprintf("%s_%02d", pfx, i)
			want := fmt.Sprintf("value-%s-%02d", pfx, i)
			got, ok := f.Get(name)
			if !ok || got != want {
				t.Errorf("secret %s = (%q, %v), want (%q, true)", name, got, ok, want)
			}
		}
	}
	if len(f.Names()) != len(prefixes)*perProc {
		t.Fatalf("got %d secrets, want %d", len(f.Names()), len(prefixes)*perProc)
	}
}

func TestSecretsHeldLockTimesOut(t *testing.T) {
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
	err = SetInFile(path, "held_one", "value-123456")
	if err == nil || !strings.Contains(err.Error(), "another onq is changing the secrets file; try again") {
		t.Fatalf("SetInFile with held lock = %v, want plain busy message", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("SetInFile took %v, expected bounded timeout", elapsed)
	}
}

// A value of a shape Value does not know goes through JSON, which keeps a
// whole number past 2^53 exact.
func TestRedactorKeepsWholeNumbersExact(t *testing.T) {
	r := NewRedactor(Map{"k": "abcdefgh"})
	b, err := json.Marshal(r.Value([]map[string]any{{"id": int64(9007199254740993), "s": "abcdefgh"}}))
	if want := `[{"id":9007199254740993,"s":"•••• ${secrets.k}"}]`; err != nil || string(b) != want {
		t.Errorf("got %s, %v; want %s", b, err, want)
	}
}
