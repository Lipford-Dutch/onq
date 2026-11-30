package secrets

import (
	"reflect"
	"testing"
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

func TestRedactor(t *testing.T) {
	r := NewRedactor(FromEnv([]string{"ONQ_SECRET_SHORT=abc", "ONQ_SECRET_LONG=xxabcxx", "ONQ_SECRET_EMPTY="}))
	cases := []struct{ in, want string }{
		{"key abc here", "key •••• ${secrets.short} here"},
		{"xxabcxx", "•••• ${secrets.long}"},
		{"nothing", "nothing"},
	}
	for _, c := range cases {
		if got := r.String(c.in); got != c.want {
			t.Errorf("String(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	in := map[string]any{"a": []any{"abc", int64(1)}, "abc": true}
	got := r.Value(in)
	want := map[string]any{"a": []any{"•••• ${secrets.short}", int64(1)}, "•••• ${secrets.short}": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Value() = %v", got)
	}
	if in["a"].([]any)[0] != "abc" {
		t.Error("Value changed its input")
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
