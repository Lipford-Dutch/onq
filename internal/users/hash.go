package users

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

// Password hashing: PBKDF2-HMAC-SHA256 with 16 random bytes of salt,
// stored as pbkdf2-sha256$<iterations>$<salt>$<hash>, base64 without
// padding. Verify reads the iterations from the string, so a later onq
// can raise them without making old hashes unreadable.
const (
	hashScheme    = "pbkdf2-sha256"
	Iterations    = 600000
	saltLen       = 16
	keyLen        = 32
	maxIterations = 10000000 // refused above this, so a hand-edited file cannot stall a login
)

// Password limits, counted in characters.
const (
	MinPassword = 10
	MaxPassword = 256
)

// CheckPassword says what is wrong with a new password, or nil.
func CheckPassword(p string) error {
	if !utf8.ValidString(p) {
		return errors.New("the password is not valid UTF-8 text")
	}
	n := utf8.RuneCountInString(p)
	if n < MinPassword {
		return fmt.Errorf("the password is %d characters; it needs at least %d", n, MinPassword)
	}
	if n > MaxPassword {
		return fmt.Errorf("the password is %d characters; it may have at most %d", n, MaxPassword)
	}
	return nil
}

// Hash checks a new password and returns its hash.
func Hash(password string) (string, error) {
	if err := CheckPassword(password); err != nil {
		return "", err
	}
	salt := make([]byte, saltLen)
	rand.Read(salt)
	n := cost()
	key, err := pbkdf2.Key(sha256.New, password, salt, n, keyLen)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", hashScheme, n, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// parseHash splits a stored hash, refusing anything onq did not write.
func parseHash(h string) (iter int, salt, key []byte, err error) {
	parts := strings.Split(h, "$")
	bad := errors.New("not a password hash")
	if len(parts) != 4 || parts[0] != hashScheme {
		return 0, nil, nil, bad
	}
	iter, err = strconv.Atoi(parts[1])
	if err != nil || iter < 1 || iter > maxIterations || parts[1] != strconv.Itoa(iter) {
		return 0, nil, nil, bad
	}
	enc := base64.RawStdEncoding.Strict()
	salt, err = enc.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return 0, nil, nil, bad
	}
	key, err = enc.DecodeString(parts[3])
	if err != nil || len(key) != keyLen {
		return 0, nil, nil, bad
	}
	return iter, salt, key, nil
}

// Check reports whether password matches the stored hash, comparing in
// constant time. A hash it cannot read matches nothing.
func Check(hash, password string) bool {
	iter, salt, key, err := parseHash(hash)
	if err != nil || len(password) > 4*MaxPassword {
		dummyVerify(password)
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, keyLen)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, key) == 1
}

// dummySalt is the salt of the work done for a name with no account.
var dummySalt = []byte("onq-no-such-name")

// dummyVerify does the work of checking a password and throws it away.
func dummyVerify(password string) {
	if len(password) > 4*MaxPassword {
		password = password[:4*MaxPassword]
	}
	got, _ := pbkdf2.Key(sha256.New, password, dummySalt, cost(), keyLen)
	subtle.ConstantTimeCompare(got, make([]byte, keyLen))
}

// testCost, when above zero, replaces Iterations for new hashes and the
// dummy check. Only tests set it, through SetTestCost.
var testCost atomic.Int64

func cost() int {
	if n := testCost.Load(); n > 0 {
		return int(n)
	}
	return Iterations
}

// SetTestCost makes hashing cheap for tests that log in many times, and
// returns the function that undoes it. Nothing else may call it.
func SetTestCost(iterations int) (restore func()) {
	old := testCost.Swap(int64(iterations))
	return func() { testCost.Store(old) }
}
