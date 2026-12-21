package web

import (
	"fmt"
	"html/template"
	"io/fs"
	"path"
	"regexp"
	"strings"
)

// icons holds each embedded icon as inline SVG, ready for a page. They are
// the project's own files, never data, so they may be template.HTML.
var icons = loadIcons()

func loadIcons() map[string]template.HTML {
	m := map[string]template.HTML{}
	names, _ := fs.Glob(staticFS, "icons/*.svg")
	for _, n := range names {
		b, _ := fs.ReadFile(staticFS, n)
		svg := strings.Replace(strings.TrimSpace(string(b)), "<svg ", `<svg class="icon" aria-hidden="true" focusable="false" `, 1)
		m[strings.TrimSuffix(path.Base(n), ".svg")] = template.HTML(svg)
	}
	return m
}

// icon returns one icon inline, so currentColor takes the text's color.
func icon(name string) (template.HTML, error) {
	svg, ok := icons[name]
	if !ok {
		return "", fmt.Errorf("no icon %q in static/icons", name)
	}
	return svg, nil
}

// markSVG is the logo mark for the header, hidden from screen readers since
// the word OnQ stands beside it.
var markSVG = func() template.HTML {
	b, err := templateFiles.ReadFile("templates/onq-mark.svg")
	if err != nil {
		panic(err)
	}
	svg := strings.TrimSpace(string(b))
	svg = strings.Replace(svg, ` role="img" aria-label="OnQ"`, ` aria-hidden="true" focusable="false"`, 1)
	return template.HTML(svg)
}()

// Icons by use: trigger kinds, step kinds and run statuses.
var (
	triggerIcons = map[string]string{"schedule": "clock", "webhook": "webhook", "poll": "refresh-cw", "run": "repeat", "manual": "play", "mcp": "plug"}
	kindIcons    = map[string]string{"http": "globe", "command": "terminal", "mcp": "plug", "agent": "user", "stop": "circle-stop"}
	statusIcons  = map[string]string{"reused": "rotate-cw", "queued": "clock", "running": "loader", "ok": "circle-check", "failed": "circle-x", "skipped": "circle-slash", "cancelled": "circle-stop"}
)

// iconFor picks a name from one of the maps above, or fallback.
func iconFor(m map[string]string, key, fallback string) string {
	if n, ok := m[key]; ok {
		return n
	}
	return fallback
}

var iconCall = regexp.MustCompile(`\bicon\s+"([^"]+)"`)

// checkIcons fails the template build for an icon name no file has.
func checkIcons(name, src string) {
	for _, m := range iconCall.FindAllStringSubmatch(src, -1) {
		if _, ok := icons[m[1]]; !ok {
			panic(fmt.Sprintf("template %s: no icon %q in static/icons", name, m[1]))
		}
	}
}
