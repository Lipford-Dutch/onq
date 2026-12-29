// Command checkcss fails when onq.css styles a class nothing uses, or when a
// template or Go code names a class onq.css has no rule for. Run it from the
// top of the repository: go run ./scripts/checkcss
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func main() {
	const web = "internal/web/"
	css, err := os.ReadFile(web + "static/onq.css")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	templates, err := read(web + "templates/*.html")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code, err := read(web + "*.go")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	maps.DeleteFunc(code, func(name, _ string) bool { return strings.HasSuffix(name, "_test.go") })
	problems := check(string(css), templates, code)
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}

func read(pattern string) (map[string]string, error) {
	names, err := filepath.Glob(pattern)
	if err == nil && len(names) == 0 {
		err = fmt.Errorf("no file matches %s", pattern)
	}
	files := map[string]string{}
	for _, n := range names {
		b, readErr := os.ReadFile(n)
		if readErr != nil {
			return nil, readErr
		}
		files[n] = string(b)
	}
	return files, err
}

// uses collects the classes a page can carry.
type uses struct {
	named    map[string]string // class: the file that names it
	prefixes map[string]bool   // "status--" from class="status--{{.}}"
	problems []string
}

// check returns one line per problem, sorted.
func check(css string, templates, code map[string]string) []string {
	u := &uses{named: map[string]string{}, prefixes: map[string]bool{}}
	for name, src := range templates {
		u.markup(name, src)
	}
	statuses := u.code(code)
	rules := cssClasses(css)
	for class, file := range u.named {
		if !rules[class] {
			u.problems = append(u.problems, fmt.Sprintf("%s: class %s has no rule in onq.css", file, class))
		}
	}
	// A template finishes a prefix with a status, never with anything else.
	for prefix := range u.prefixes {
		for _, s := range statuses {
			u.named[prefix+s] = ""
		}
	}
	for class := range rules {
		if _, ok := u.named[class]; !ok {
			u.problems = append(u.problems, "onq.css: nothing uses class "+class)
		}
	}
	slices.Sort(u.problems)
	return slices.Compact(u.problems)
}

var (
	cssNoise   = regexp.MustCompile(`(?s)/\*.*?\*/|"[^"]*"|'[^']*'|url\([^)]*\)`)
	cssPrelude = regexp.MustCompile(`[^{};]*\{`)
	cssClass   = regexp.MustCompile(`\.([a-zA-Z_][a-zA-Z0-9_-]*)`)
)

// cssClasses is every class in a selector.
func cssClasses(css string) map[string]bool {
	classes := map[string]bool{}
	for _, selector := range cssPrelude.FindAllString(cssNoise.ReplaceAllString(css, " "), -1) {
		for _, m := range cssClass.FindAllStringSubmatch(selector, -1) {
			classes[m[1]] = true
		}
	}
	return classes
}

// Stand-ins for a template action inside a class attribute: one that prints a
// value, and one that only chooses ({{if}}, {{else}}, {{end}} and the like).
const (
	value  = "\x00"
	choice = "\x01"
)

var (
	htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	action      = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	control     = regexp.MustCompile(`^\{\{-?\s*(if|else|end|range|with|/\*)`)
	classStart  = regexp.MustCompile(`\bclass\s*=`)
	classAttr   = regexp.MustCompile(`(?s)\bclass\s*=\s*(?:"([^"]*)"|'([^']*)')`)
)

// markup notes the classes in every class attribute of src.
func (u *uses) markup(file, src string) {
	src = htmlComment.ReplaceAllString(src, "")
	src = action.ReplaceAllStringFunc(src, func(a string) string {
		if control.MatchString(a) {
			return choice
		}
		return value
	})
	attrs := classAttr.FindAllStringSubmatch(src, -1)
	if len(attrs) != len(classStart.FindAllString(src, -1)) {
		u.problems = append(u.problems, file+": a class attribute without its whole value in quotes")
	}
	for _, a := range attrs {
		for _, word := range strings.Fields(a[1] + a[2]) {
			u.word(file, word)
		}
	}
}

// word notes one word of a class attribute: a class, or a prefix ending in
// "--" and what the actions after it add.
func (u *uses) word(file, word string) {
	parts := strings.FieldsFunc(word, func(r rune) bool { return string(r) == value || string(r) == choice })
	switch {
	case len(parts) == 0: // class="{{.Class}}": Go code names it.
	case strings.HasSuffix(parts[0], "--"):
		for _, p := range parts[1:] {
			u.named[parts[0]+p] = file
		}
		if strings.Contains(word, value) {
			u.prefixes[parts[0]] = true
		}
	case len(parts) == 1 && !strings.Contains(word, value):
		u.named[parts[0]] = file
	case !strings.Contains(word, value) && strings.HasPrefix(word, choice) && strings.HasSuffix(word, choice):
		// {{if .X}}one{{else}}other{{end}}: either class.
		for _, p := range parts {
			u.named[p] = file
		}
	default:
		u.problems = append(u.problems, fmt.Sprintf("%s: cannot tell which class %q gives", file, strings.NewReplacer(value, "{{...}}", choice, "{{...}}").Replace(word)))
	}
}

// code notes the classes Go code names: class attributes inside its strings,
// and what it sets a Class field to. It returns the statuses, the keys of the
// statusIcons map.
func (u *uses) code(files map[string]string) (statuses []string) {
	fset := token.NewFileSet()
	parsed := map[string]*ast.File{}
	params := map[string]map[int]bool{} // function: the parameters that become a Class
	for name, src := range files {
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			u.problems = append(u.problems, err.Error())
			continue
		}
		parsed[name] = f
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				if !ok {
					u.classFields(name, d, nil)
				}
				continue
			}
			index := map[string]int{}
			n := 0
			for _, field := range fn.Type.Params.List {
				for _, id := range field.Names {
					index[id.Name] = n
					n++
				}
			}
			for _, i := range u.classFields(name, fn.Body, index) {
				if params[fn.Name.Name] == nil {
					params[fn.Name.Name] = map[int]bool{}
				}
				params[fn.Name.Name][i] = true
			}
		}
	}
	for name, f := range parsed {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				if s, ok := text(n); ok && strings.Contains(s, "class") {
					u.markup(name, s)
				}
			case *ast.CallExpr:
				fn, _ := n.Fun.(*ast.Ident)
				if fn == nil {
					break
				}
				for i := range params[fn.Name] {
					u.goClass(name, n.Args[i])
				}
			case *ast.ValueSpec:
				for i, id := range n.Names {
					if id.Name == "statusIcons" && i < len(n.Values) {
						statuses = keys(n.Values[i])
					}
				}
			}
			return true
		})
	}
	if len(statuses) == 0 && len(u.prefixes) > 0 {
		u.problems = append(u.problems, "no statusIcons map in the Go code, so no statuses to finish a class with")
	}
	return statuses
}

// classFields notes every "Class: ..." in a composite literal under n, and
// returns the indexes of the parameters used as one.
func (u *uses) classFields(file string, n ast.Node, params map[string]int) (used []int) {
	ast.Inspect(n, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != "Class" {
			return true
		}
		if id, ok := kv.Value.(*ast.Ident); ok {
			if i, ok := params[id.Name]; ok {
				used = append(used, i)
				return true
			}
		}
		u.goClass(file, kv.Value)
		return true
	})
	return used
}

// goClass notes the class a Go expression names. Only a string literal can be
// read; "" is no class.
func (u *uses) goClass(file string, e ast.Expr) {
	lit, _ := e.(*ast.BasicLit)
	s, ok := text(lit)
	if !ok {
		u.problems = append(u.problems, file+": a Class that is not a string literal")
		return
	}
	for _, class := range strings.Fields(s) {
		u.named[class] = file
	}
}

func text(lit *ast.BasicLit) (string, bool) {
	if lit == nil || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// keys is the string keys of a map literal.
func keys(e ast.Expr) (out []string) {
	m, _ := e.(*ast.CompositeLit)
	if m == nil {
		return nil
	}
	for _, el := range m.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			lit, _ := kv.Key.(*ast.BasicLit)
			if s, ok := text(lit); ok {
				out = append(out, s)
			}
		}
	}
	return out
}
