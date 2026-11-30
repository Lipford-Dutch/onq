package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExpand(t *testing.T) {
	get := func(n string) (string, bool) {
		v, ok := map[string]string{"tok": "abc", "host": "h.example"}[n]
		return v, ok
	}
	cases := []struct{ in, want, err string }{
		{"plain", "plain", ""},
		{"Bearer ${secrets.tok}", "Bearer abc", ""},
		{"https://${secrets.host}/${secrets.tok}", "https://h.example/abc", ""},
		{"cost $${5}", "cost ${5}", ""},
		{"${secrets.nope}", "", `secret "nope" is not defined`},
		{"${trigger.x}", "", "${trigger.x} is not allowed here"},
		{"${secrets.tok", "", "has ${ with no closing }"},
	}
	for _, c := range cases {
		got, err := Expand(c.in, get)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("Expand(%q) error %v, want %q", c.in, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("Expand(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	names, err := SecretNames("${secrets.a} and ${secrets.b}")
	if err != nil || !reflect.DeepEqual(names, []string{"a", "b"}) {
		t.Errorf("SecretNames = %v, %v", names, err)
	}
}

func TestLoadMCPServers(t *testing.T) {
	dir := t.TempDir()
	body := "mcp_servers:\n  files:\n    command: [npx, server]\n    env: {ROOT: /srv}\n    dir: /srv\n  remote:\n    url: https://mcp.example.com/mcp\n    headers: {Authorization: \"Bearer ${secrets.tok}\"}\n"
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if f := c.MCPServers["files"]; f.Transport() != "stdio" || f.Env["ROOT"] != "/srv" || f.Dir != "/srv" {
		t.Errorf("files = %+v", f)
	}
	if r := c.MCPServers["remote"]; r.Transport() != "http" || r.Headers["Authorization"] != "Bearer ${secrets.tok}" {
		t.Errorf("remote = %+v", r)
	}
}
