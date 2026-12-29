package main

import (
	"slices"
	"testing"
)

// A small site with nothing wrong: each case below changes one part of it.
const (
	goodCSS = `/* .gone { } */
.step, .redacted > .s { margin: .5em; background: url(a.png); }
.icon { content: ".quoted"; }
@media (max-width: 1.5em) { .chain__step--ok { color: red; } }
.chain__step--skipped { color: gray; }`
	goodTemplate = `<!-- class="comment" --><li class="step chain__step--{{if .Stopped}}skipped{{else}}{{.Status}}{{end}}"><i class="{{.Class}}">x</i></li>`
	goodCode     = "package web\n" +
		"var statusIcons = map[string]string{\"ok\": \"check\", \"failed\": \"x\"}\n" +
		"var svg = `<svg class=\"icon\">`\n" +
		"func mark(text, cls string) []seg {\n\treturn []seg{{Class: cls, Text: text}, seg{Class: \"redacted\"}}\n}\n" +
		"var _ = mark(\"unstyled\", \"s\")\n"
)

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		name, css, template, code string
		want                      []string
	}{
		{name: "nothing wrong"},
		{name: "a Go segment written across lines",
			code: "package web\nvar statusIcons = map[string]string{\"ok\": \"check\"}\nvar svg = `<svg class='icon'>`\n" +
				"var _ = []seg{\n\tseg{\n\t\tClass:\n\t\t\t\"redacted\",\n\t},\n\t{\n\t\tClass: \"s\",\n\t},\n}\n"},
		{name: "single quotes",
			template: `<li class='step chain__step--{{if eq .Kind "x"}}skipped{{else}}{{.Status}}{{end}}'></li>`},
		{name: "single quotes with no rule",
			template: goodTemplate + `<b class='lost'></b>`,
			want:     []string{"t.html: class lost has no rule in onq.css"}},
		{name: "a dynamic prefix takes statuses only",
			css:  goodCSS + ` .chain__step--on-failure { color: red; }`,
			want: []string{"onq.css: nothing uses class chain__step--on-failure"}},
		{name: "a rule nothing uses, named elsewhere in Go",
			css:  goodCSS + ` .check { color: red; }`,
			want: []string{"onq.css: nothing uses class check"}},
		{name: "a chosen suffix with no rule",
			template: goodTemplate + `<b class="step--{{if .On}}open{{end}}"></b>`,
			want:     []string{"t.html: class step--open has no rule in onq.css"}},
		{name: "one class or the other",
			template: goodTemplate + `<b class="{{if .On}}step{{else}}lost{{end}}"></b>`,
			want:     []string{"t.html: class lost has no rule in onq.css"}},
		{name: "a class glued to a choice",
			template: goodTemplate + `<b class="step{{if .On}}s{{end}}"></b>`,
			want:     []string{`t.html: cannot tell which class "step{{...}}s{{...}}" gives`}},
		{name: "a Go class with no rule",
			code: goodCode + "var _ = mark(\"x\", \"lost\")\n",
			want: []string{"w.go: class lost has no rule in onq.css"}},
		{name: "a Go class that cannot be read",
			code: goodCode + "var _ = seg{Class: pick()}\n",
			want: []string{"w.go: a Class that is not a string literal"}},
		{name: "an attribute without quotes",
			template: goodTemplate + `<b class=step></b>`,
			want:     []string{"t.html: a class attribute without its whole value in quotes"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			or := func(s, good string) string {
				if s == "" {
					return good
				}
				return s
			}
			got := check(or(c.css, goodCSS), map[string]string{"t.html": or(c.template, goodTemplate)},
				map[string]string{"w.go": or(c.code, goodCode)})
			if !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
