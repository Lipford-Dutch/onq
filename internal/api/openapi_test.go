package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

func loadSpec(t *testing.T) map[string]any {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal(OpenAPISpec(), &spec); err != nil {
		t.Fatalf("openapi.json: %v", err)
	}
	return spec
}

// resolve follows a local $ref like #/components/schemas/Run.
func resolve(spec map[string]any, ref string) (any, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	var cur any = spec
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[strings.NewReplacer("~1", "/", "~0", "~").Replace(part)]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// deref is v, or what its $ref names.
func deref(spec map[string]any, v any) map[string]any {
	m, _ := v.(map[string]any)
	if r, ok := m["$ref"].(string); ok {
		got, _ := resolve(spec, r)
		m, _ = got.(map[string]any)
	}
	return m
}

var methods = []string{"get", "put", "post", "delete", "patch", "head", "options"}

// TestOpenAPIStructure is A2: openapi.json is a 3.1 document whose every
// $ref resolves and whose every templated path declares its parameters.
func TestOpenAPIStructure(t *testing.T) {
	spec := loadSpec(t)
	if spec["openapi"] != "3.1.0" {
		t.Fatalf("openapi = %v", spec["openapi"])
	}
	info, _ := spec["info"].(map[string]any)
	if info["title"] == nil || info["version"] == nil {
		t.Error("info needs title and version")
	}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case map[string]any:
			if r, ok := x["$ref"].(string); ok {
				if _, ok := resolve(spec, r); !ok {
					t.Errorf("%s: $ref %s does not resolve", path, r)
				}
			}
			for k, c := range x {
				walk(path+"/"+k, c)
			}
		case []any:
			for i, c := range x {
				walk(fmt.Sprintf("%s/%d", path, i), c)
			}
		}
	}
	walk("#", spec)

	tmpl := regexp.MustCompile(`\{([^}]+)\}`)
	ids := map[string]string{}
	paths, _ := spec["paths"].(map[string]any)
	for p, item := range paths {
		if !strings.HasPrefix(p, "/") {
			t.Errorf("path %q does not start with /", p)
		}
		var want []string
		for _, m := range tmpl.FindAllStringSubmatch(p, -1) {
			want = append(want, m[1])
		}
		sort.Strings(want)
		for _, method := range methods {
			o, ok := item.(map[string]any)[method].(map[string]any)
			if !ok {
				continue
			}
			where := strings.ToUpper(method) + " " + p
			var got []string
			params, _ := o["parameters"].([]any)
			for _, raw := range params {
				prm := deref(spec, raw)
				if prm["name"] == nil || prm["in"] == nil || prm["schema"] == nil {
					t.Errorf("%s: parameter %v lacks name, in or schema", where, raw)
				}
				if prm["in"] == "path" {
					if prm["required"] != true {
						t.Errorf("%s: path parameter %v is not required", where, prm["name"])
					}
					got = append(got, fmt.Sprint(prm["name"]))
				}
			}
			sort.Strings(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s: path parameters %v, the path has %v", where, got, want)
			}
			id, _ := o["operationId"].(string)
			if id == "" || ids[id] != "" {
				t.Errorf("%s: operationId %q missing or also used by %s", where, id, ids[id])
			}
			ids[id] = where
			if rb, ok := o["requestBody"]; ok {
				for ct, media := range deref(spec, rb)["content"].(map[string]any) {
					if media.(map[string]any)["schema"] == nil {
						t.Errorf("%s: request body %s has no schema", where, ct)
					}
				}
			}
			rs, _ := o["responses"].(map[string]any)
			if len(rs) == 0 {
				t.Errorf("%s: no responses", where)
			}
			for code, r := range rs {
				if deref(spec, r)["description"] == nil {
					t.Errorf("%s: response %s has no description", where, code)
				}
			}
		}
	}
}

// specOps lists the document's operations as "METHOD /api/v1/path" with
// their x-onq-scope.
func specOps(t *testing.T) map[string]map[string]any {
	spec := loadSpec(t)
	ops := map[string]map[string]any{}
	for p, item := range spec["paths"].(map[string]any) {
		for _, method := range methods {
			if o, ok := item.(map[string]any)[method].(map[string]any); ok {
				ops[strings.ToUpper(method)+" /api/v1"+p] = o
			}
		}
	}
	return ops
}

// TestOpenAPIMatchesRoutes is A2: every route the API registers is in the
// document with its scope, and every documented operation is registered.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	h := New(Options{})
	ops := specOps(t)
	seen := map[string]bool{}
	for _, rt := range h.routes() {
		seen[rt.pattern] = true
		o, ok := ops[rt.pattern]
		if !ok {
			t.Errorf("route %s is not in openapi.json", rt.pattern)
			continue
		}
		if o["x-onq-scope"] != string(rt.scope) {
			t.Errorf("%s: openapi.json says scope %v, the route needs %q", rt.pattern, o["x-onq-scope"], rt.scope)
		}
		_, open := o["security"]
		if (rt.scope == "") != open {
			t.Errorf("%s: security in openapi.json does not match scope %q", rt.pattern, rt.scope)
		}
	}
	for k := range ops {
		if !seen[k] {
			t.Errorf("openapi.json documents %s, which is not served", k)
		}
	}
}

// TestOpenAPIRequestBodies checks that an operation documents a request
// body exactly when its handler reads one: one that answers INVALID_JSON
// to a broken body.
func TestOpenAPIRequestBodies(t *testing.T) {
	env := newTestEnv(t)
	rr := env.do("POST", "/api/v1/workflows/echo/run", env.adminToken, `{}`, nil)
	var started struct {
		RunID int64 `json:"run_id"`
	}
	decodeJSON(t, rr, &started)
	ops := specOps(t)
	for _, rt := range env.handler.routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		if method == http.MethodGet {
			continue
		}
		path = strings.NewReplacer("{slug}", "echo", "{id}", fmt.Sprint(started.RunID), "{name}", "x").Replace(path)
		if method == http.MethodDelete {
			// Nothing to delete: only whether the body is read matters.
			path = strings.Replace(path, "/echo", "/nope", 1)
		}
		got := env.do(method, path, env.adminToken, `{"broken`, nil)
		reads := got.Code == http.StatusBadRequest && strings.Contains(got.Body.String(), "INVALID_JSON")
		_, documented := ops[rt.pattern]["requestBody"]
		if reads != documented {
			t.Errorf("%s: reads a body %v, documents one %v (%d %s)", rt.pattern, reads, documented, got.Code, got.Body)
		}
	}
}

// TestOpenAPIListsBadParameterAnswers checks that every operation with a
// {slug} or {id} answers an unsafe slug or a bad id with a status the
// document lists for it.
func TestOpenAPIListsBadParameterAnswers(t *testing.T) {
	env := newTestEnv(t)
	ops := specOps(t)
	for _, bad := range []struct{ param, value string }{{"{slug}", ".hidden"}, {"{slug}", "a%5Cb"}, {"{id}", "abc"}, {"{id}", "0"}} {
		for _, rt := range env.handler.routes() {
			if !strings.Contains(rt.pattern, bad.param) {
				continue
			}
			method, path, _ := strings.Cut(rt.pattern, " ")
			got := env.do(method, strings.Replace(path, bad.param, bad.value, 1), env.adminToken, `{}`, nil)
			rs, _ := ops[rt.pattern]["responses"].(map[string]any)
			if _, ok := rs[fmt.Sprint(got.Code)]; !ok {
				t.Errorf("%s with %s %q: %d is not in openapi.json: %s", rt.pattern, bad.param, bad.value, got.Code, got.Body)
			}
		}
	}
}
