package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/ext"
	"cel.dev/cel-go/interpreter"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
)

// Limits that keep an expression from running forever or eating memory.
const (
	costLimit      = 1_000_000 // CEL's unit of work, checked as it evaluates
	maxExprSize    = 4096      // characters in one ${...}
	maxJSONBytes   = 1 << 20   // 1 MiB cap for parse_json / to_json
	interruptEvery = 100       // comprehension steps between context checks
)

// Template is a string value holding one or more ${...} expressions.
type Template struct {
	parts []part
	whole bool // the string is exactly one ${...}: keep the value's type
}

type part struct {
	text string      // literal text, when prg is nil
	src  string      // the expression's source
	prg  cel.Program // nil for literal text
	// partial evaluates with some inputs unknown, to tell whether the
	// value depends on them (Reads).
	partial cel.Program
}

// rawPart is a piece of a scanned string: text or an expression's source.
type rawPart struct {
	text   string
	isExpr bool
}

// scanTemplate splits s into literal text and ${...} sources. $${ is a
// literal ${.
func scanTemplate(s string) ([]rawPart, string) {
	var parts []rawPart
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			parts = append(parts, rawPart{text: text.String()})
			text.Reset()
		}
	}
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "$${"):
			text.WriteString("${")
			i += 3
		case strings.HasPrefix(s[i:], "${"):
			end := exprEnd(s, i+2)
			if end < 0 {
				return nil, "an expression is not closed: add } after it (a literal ${ is written $${)"
			}
			src := s[i+2 : end]
			if strings.TrimSpace(src) == "" {
				return nil, "${} is empty; put an expression inside"
			}
			flush()
			parts = append(parts, rawPart{text: src, isExpr: true})
			i = end + 1
		default:
			text.WriteByte(s[i])
			i++
		}
	}
	flush()
	return parts, ""
}

// exprEnd returns the index of the } that closes an expression starting at
// i, skipping braces inside the expression and quoted strings, or -1.
func exprEnd(s string, i int) int {
	depth := 0
	for ; i < len(s); i++ {
		switch c := s[i]; c {
		case '\'', '"':
			for i++; i < len(s) && s[i] != c; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '{':
			depth++
		case '}':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

// scope is the set of names an expression may use where it is written.
type scope struct {
	roots    []string       // allowed names, in the order messages list them
	steps    map[string]int // every step's index
	kinds    []string       // every step's kind
	forEach  []bool         // whether step i iterates with for_each
	self     int            // this step's index; -1 outside steps
	secrets  secrets.Store
	usedItem bool // set during compilation if an expression references item
}

func (s *scope) withForEach() *scope {
	cp := *s
	cp.roots = append(append([]string(nil), s.roots...), "item", "index")
	return &cp
}

// forEachOutputs are the output fields of any step with for_each.
var forEachOutputs = map[string]steps.Type{
	"results": steps.List,
	"count":   steps.Int,
}

func (s *scope) allows(name string) bool {
	for _, r := range s.roots {
		if r == name {
			return true
		}
	}
	return false
}

// responseFields are the fields of a poll response.
var responseFields = map[string]steps.Type{"status": steps.Int, "headers": steps.Map, "body": steps.Any, "ok": steps.Bool}

// runFields are the fields of run in step scope.
var runFields = map[string]steps.Type{
	"id":          steps.Int,
	"workflow":    steps.Text,
	"error":       steps.Text,
	"failed_step": steps.Text,
}

// extNamespaces are CEL extension namespaces (e.g. base64.encode, math.floor)
// that look like receiver identifiers in the parsed AST.
var extNamespaces = map[string]bool{
	"base64": true,
	"math":   true,
}

var baseEnv = mustEnv()

func mustEnv(opts ...cel.EnvOption) *cel.Env {
	opts = append([]cel.EnvOption{
		cel.CrossTypeNumericComparisons(true),
		cel.ParserExpressionSizeLimit(maxExprSize),
		ext.Strings(),
		ext.Encoders(),
		ext.Math(),
		cel.Function("parse_json",
			cel.Overload("parse_json_string",
				[]*cel.Type{cel.StringType}, cel.DynType,
				cel.UnaryBinding(func(v ref.Val) ref.Val {
					s, ok := v.(types.String)
					if !ok {
						return types.NewErr("parse_json: expected string")
					}
					if len(s) > maxJSONBytes {
						return types.NewErr("parse_json: input exceeds %d bytes", maxJSONBytes)
					}
					// Whole numbers stay int64, as in trigger.body, so a large id is exact.
					out, err := steps.DecodeJSON(strings.NewReader(string(s)))
					if err != nil {
						return types.NewErr("parse_json: %v", err)
					}
					return types.DefaultTypeAdapter.NativeToValue(out)
				}),
			),
		),
		cel.Function("to_json",
			cel.Overload("to_json_dyn",
				[]*cel.Type{cel.DynType}, cel.StringType,
				cel.UnaryBinding(func(v ref.Val) ref.Val {
					goVal, err := native(v)
					if err != nil {
						return types.NewErr("to_json: %v", err)
					}
					b, err := json.Marshal(goVal)
					if err != nil {
						return types.NewErr("to_json: %v", err)
					}
					if len(b) > maxJSONBytes {
						return types.NewErr("to_json: output exceeds %d bytes", maxJSONBytes)
					}
					return types.String(b)
				}),
			),
		),
		cel.Function("now",
			cel.Overload("now_utc",
				nil, cel.StringType,
				cel.FunctionBinding(func(...ref.Val) ref.Val {
					return types.String(time.Now().UTC().Format(time.RFC3339))
				}),
			),
		),
	}, opts...)
	env, err := cel.NewEnv(opts...)
	if err != nil {
		panic(err)
	}
	return env
}

// env returns a CEL environment declaring the names of s, typed as far as
// they are known.
func (s *scope) env() (*cel.Env, error) {
	var opts []cel.EnvOption
	for _, r := range s.roots {
		switch r {
		case "trigger", "response", "item":
			opts = append(opts, cel.Variable(r, cel.DynType))
		case "cursor":
			opts = append(opts, cel.Variable(r, cel.StringType))
		case "index":
			opts = append(opts, cel.Variable(r, cel.IntType))
		case "secrets":
			opts = append(opts, cel.Variable(r, cel.MapType(cel.StringType, cel.StringType)))
		case "run":
			opts = append(opts, cel.Variable("run", cel.MapType(cel.StringType, cel.DynType)))
			for f, t := range runFields {
				opts = append(opts, cel.Variable("run."+f, celType(t)))
			}
		}
	}
	if s.allows("steps") {
		for name, i := range s.steps {
			if i >= s.self {
				continue
			}
			opts = append(opts, cel.Variable("steps."+name, cel.MapType(cel.StringType, cel.DynType)))
			opts = append(opts, cel.Variable("steps."+name+".ran", cel.BoolType))
			if i < len(s.forEach) && s.forEach[i] {
				for f, t := range forEachOutputs {
					opts = append(opts, cel.Variable("steps."+name+"."+f, celType(t)))
				}
				continue
			}
			k, _ := steps.Lookup(s.kinds[i])
			if k == nil {
				continue
			}
			for f, t := range k.Outputs() {
				opts = append(opts, cel.Variable("steps."+name+"."+f, celType(t)))
			}
		}
	}
	return baseEnv.Extend(opts...)
}

func celType(t steps.Type) *cel.Type {
	switch t {
	case steps.Text:
		return cel.StringType
	case steps.Int:
		return cel.IntType
	case steps.Float:
		return cel.DoubleType
	case steps.Bool:
		return cel.BoolType
	case steps.Map:
		return cel.MapType(cel.StringType, cel.DynType)
	case steps.List:
		return cel.ListType(cel.DynType)
	}
	return cel.DynType
}

// typeOf maps a checked expression's type to a steps.Type.
func typeOf(t *cel.Type) steps.Type {
	switch t.Kind() {
	case types.StringKind:
		return steps.Text
	case types.IntKind, types.UintKind:
		return steps.Int
	case types.DoubleKind:
		return steps.Float
	case types.BoolKind:
		return steps.Bool
	case types.MapKind:
		return steps.Map
	case types.ListKind:
		return steps.List
	case types.NullTypeKind:
		return steps.Null
	}
	return steps.Any
}

// compileString parses s, checks each expression against sc and returns
// its Template, or nil when s has no expression. Messages describe errors.
func compileString(s string, sc *scope) (*Template, steps.Type, []string) {
	raw, msg := scanTemplate(s)
	if msg != "" {
		return nil, steps.Any, []string{msg}
	}
	if len(raw) == 0 || (len(raw) == 1 && !raw[0].isExpr) {
		return nil, steps.Text, nil
	}
	t := &Template{whole: len(raw) == 1}
	typ := steps.Text
	var msgs []string
	for _, r := range raw {
		if !r.isExpr {
			t.parts = append(t.parts, part{text: r.text})
			continue
		}
		prg, partial, et, errs := compileExpr(r.text, sc)
		msgs = append(msgs, errs...)
		if len(errs) > 0 {
			continue
		}
		if t.whole {
			typ = et
		} else if et != steps.Text && et != steps.Int && et != steps.Float && et != steps.Bool && et != steps.Any {
			msgs = append(msgs, fmt.Sprintf("${%s} gives %s, but an expression inside text must give text, a number or true or false", r.text, et.Word()))
		}
		t.parts = append(t.parts, part{src: r.text, prg: prg, partial: partial})
	}
	if len(msgs) > 0 {
		return nil, steps.Any, msgs
	}
	if !t.whole {
		typ = steps.Text
	}
	return t, typ, nil
}

// compileExpr parses, checks and plans one expression, once to evaluate
// it and once to evaluate it with some inputs unknown.
func compileExpr(src string, sc *scope) (cel.Program, cel.Program, steps.Type, []string) {
	parsed, iss := baseEnv.Parse(src)
	if iss.Err() != nil {
		return nil, nil, steps.Any, []string{parseMessage(src, iss.Errors())}
	}
	var msgs []string
	sc.refs(parsed.NativeRep().Expr(), map[string]bool{}, &msgs)
	if len(msgs) > 0 {
		return nil, nil, steps.Any, msgs
	}
	env, err := sc.env()
	if err != nil {
		return nil, nil, steps.Any, []string{err.Error()}
	}
	checked, iss := env.Check(parsed)
	if iss.Err() != nil {
		return nil, nil, steps.Any, celMessages(src, iss.Errors())
	}
	prg, err := env.Program(checked, cel.CostLimit(costLimit), cel.InterruptCheckFrequency(interruptEvery))
	if err != nil {
		return nil, nil, steps.Any, []string{err.Error()}
	}
	partial, err := env.Program(checked, cel.CostLimit(costLimit), cel.InterruptCheckFrequency(interruptEvery), cel.EvalOptions(cel.OptPartialEval))
	if err != nil {
		return nil, nil, steps.Any, []string{err.Error()}
	}
	return prg, partial, typeOf(checked.OutputType()), nil
}

// refs checks every name e uses against the scope. bound holds the
// variables of enclosing comprehensions such as map(x, ...).
func (sc *scope) refs(e celast.Expr, bound map[string]bool, msgs *[]string) {
	switch e.Kind() {
	case celast.IdentKind:
		if name := e.AsIdent(); !bound[name] {
			sc.root(name, nil, msgs)
		}
	case celast.SelectKind:
		var chain []string
		x := e
		for x.Kind() == celast.SelectKind {
			chain = append([]string{x.AsSelect().FieldName()}, chain...)
			x = x.AsSelect().Operand()
		}
		if x.Kind() == celast.IdentKind && !bound[x.AsIdent()] {
			sc.root(x.AsIdent(), chain, msgs)
		} else {
			sc.refs(x, bound, msgs)
		}
	case celast.CallKind:
		c := e.AsCall()
		if c.IsMemberFunction() {
			t := c.Target()
			if t.Kind() != celast.IdentKind || !extNamespaces[t.AsIdent()] || bound[t.AsIdent()] {
				sc.refs(t, bound, msgs)
			}
		}
		for _, a := range c.Args() {
			sc.refs(a, bound, msgs)
		}
	case celast.ListKind:
		for _, el := range e.AsList().Elements() {
			sc.refs(el, bound, msgs)
		}
	case celast.MapKind:
		for _, en := range e.AsMap().Entries() {
			sc.refs(en.AsMapEntry().Key(), bound, msgs)
			sc.refs(en.AsMapEntry().Value(), bound, msgs)
		}
	case celast.StructKind:
		for _, f := range e.AsStruct().Fields() {
			sc.refs(f.AsStructField().Value(), bound, msgs)
		}
	case celast.ComprehensionKind:
		c := e.AsComprehension()
		sc.refs(c.IterRange(), bound, msgs)
		sc.refs(c.AccuInit(), bound, msgs)
		inner := map[string]bool{c.IterVar(): true, c.AccuVar(): true}
		if c.HasIterVar2() {
			inner[c.IterVar2()] = true
		}
		for k := range bound {
			inner[k] = true
		}
		sc.refs(c.LoopCondition(), inner, msgs)
		sc.refs(c.LoopStep(), inner, msgs)
		result := map[string]bool{c.AccuVar(): true}
		for k := range bound {
			result[k] = true
		}
		sc.refs(c.Result(), result, msgs)
	}
}

// root checks a top-level name and the fields selected from it.
func (sc *scope) root(name string, chain []string, msgs *[]string) {
	add := func(format string, a ...any) { *msgs = append(*msgs, fmt.Sprintf(format, a...)) }
	if !sc.allows(name) {
		if len(sc.roots) == 1 {
			add("unknown name %q%s; the only name here is %s", name, steps.Suggest(name, sc.roots), sc.roots[0])
			return
		}
		hint := ""
		if strings.ToUpper(name) == name {
			hint = fmt.Sprintf("; for a shell variable, write $${%s} or $%s", name, name)
		}
		add("unknown name %q%s; the names are %s%s", name, steps.Suggest(name, sc.roots), steps.JoinWords(sc.roots, "and"), hint)
		return
	}
	switch name {
	case "item":
		sc.usedItem = true
	case "secrets":
		if len(chain) == 0 {
			add("use one secret by name: secrets.<name>")
			return
		}
		if _, ok := sc.secrets.Get(chain[0]); !ok {
			add("secret %q is not defined", chain[0])
		}
	case "response":
		if len(chain) > 0 {
			if _, ok := responseFields[chain[0]]; !ok {
				add("the response has no field %q%s; it has status, headers, body and ok", chain[0], steps.Suggest(chain[0], []string{"status", "headers", "body", "ok"}))
			}
		}
	case "run":
		if len(chain) > 0 {
			if _, ok := runFields[chain[0]]; !ok {
				add("run has no field %q%s; it has id, workflow, error and failed_step", chain[0], steps.Suggest(chain[0], []string{"id", "workflow", "error", "failed_step"}))
			}
		}
	case "steps":
		if len(chain) == 0 {
			add("use a step's output by name: steps.<name>.<output>")
			return
		}
		step := chain[0]
		i, ok := sc.steps[step]
		names := make([]string, 0, len(sc.steps))
		for n := range sc.steps {
			names = append(names, n)
		}
		sort.Strings(names)
		switch {
		case !ok:
			add("step %q does not exist%s", step, steps.Suggest(step, names))
		case i == sc.self:
			add("a step cannot use its own output")
		case i > sc.self:
			add("step %q runs after this one; a step can only use the steps before it", step)
		case len(chain) > 1:
			if chain[1] == "ran" {
				return
			}
			var outs map[string]steps.Type
			kindLabel := sc.kinds[i]
			if i < len(sc.forEach) && sc.forEach[i] {
				outs = forEachOutputs
				kindLabel = "for_each"
			} else {
				k, _ := steps.Lookup(sc.kinds[i])
				if k == nil || k.Outputs() == nil {
					return
				}
				outs = k.Outputs()
			}
			if _, ok := outs[chain[1]]; !ok {
				fields := make([]string, 0, len(outs))
				for f := range outs {
					fields = append(fields, f)
				}
				sort.Strings(fields)
				add("step %q has no output %q%s; %s steps give %s", step, chain[1], steps.Suggest(chain[1], fields), kindLabel, steps.JoinWords(fields, "and"))
			}
		}
	}
}

var overload = regexp.MustCompile(`^found no matching overload for '([^']+)' applied to '\((.*)\)'`)

// celMessages turns CEL's issues into messages a workflow author can act on.
func celMessages(src string, errs []*cel.Error) []string {
	var out []string
	for _, e := range errs {
		msg := e.Message
		if m := overload.FindStringSubmatch(msg); m != nil {
			msg = overloadMessage(m[1], splitTypes(m[2]))
		} else if strings.HasPrefix(msg, "undeclared reference to '") {
			name := strings.SplitN(msg[len("undeclared reference to '"):], "'", 2)[0]
			msg = fmt.Sprintf("unknown function or name %q", name)
		} else {
			msg = fmt.Sprintf("${%s}: %s", src, msg)
		}
		out = append(out, msg)
	}
	return out
}

var leadingName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)

// parseMessage is one plain message for an expression that does not
// parse: the first parser complaint without its token list, then the fix
// for the usual cause, a shell ${VAR} taken for an expression.
func parseMessage(src string, errs []*cel.Error) string {
	msg := fmt.Sprintf("%q is not a valid expression", "${"+src+"}")
	if len(errs) > 0 {
		first, _, _ := strings.Cut(errs[0].Message, " expecting ")
		msg += " (" + strings.TrimPrefix(first, "Syntax error: ") + ")"
	}
	msg += "; write $${ for a literal ${"
	if name := leadingName.FindString(src); name != "" && name != "trigger" && name != "steps" && name != "secrets" && name != "run" && name != "item" && name != "index" && name != "cursor" {
		msg += ", or use $" + name + " without braces"
	}
	return msg
}

var operators = map[string]string{
	"_==_": "==", "_!=_": "!=", "_<_": "<", "_<=_": "<=", "_>_": ">", "_>=_": ">=",
	"_+_": "+", "_-_": "-", "_*_": "*", "_/_": "/", "_%_": "%", "_&&_": "&&", "_||_": "||",
	"!_": "!", "-_": "-", "@in": "in", "_?_:_": "?:",
}

func overloadMessage(fn string, args []string) string {
	words := make([]string, len(args))
	for i, a := range args {
		words[i] = celTypeWord(a)
	}
	op, isOp := operators[fn]
	switch {
	case isOp && strings.ContainsAny(op, "=<>") && len(words) == 2:
		hint := ""
		if (words[0] == "text") != (words[1] == "text") {
			hint = "; convert one side first, e.g. int(x) or string(x)"
		}
		return fmt.Sprintf("cannot compare %s with %s%s", words[0], words[1], hint)
	case isOp:
		return fmt.Sprintf("%s cannot be used on %s", op, steps.JoinWords(words, "and"))
	}
	return fmt.Sprintf("%s cannot be called with %s", strings.TrimPrefix(fn, "@"), steps.JoinWords(words, "and"))
}

// splitTypes splits "int, map(string, dyn)" at top-level commas.
func splitTypes(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}

func celTypeWord(t string) string {
	switch {
	case t == "string":
		return "text"
	case t == "int" || t == "uint" || t == "double":
		return "a number"
	case t == "bool":
		return "true or false"
	case t == "null_type":
		return "null"
	case strings.HasPrefix(t, "map("):
		return "a map"
	case strings.HasPrefix(t, "list("):
		return "a list"
	}
	return t
}

// Vars are the values the names stand for in one run.
type Vars struct {
	Trigger       any
	Steps         map[string]any  // outputs of the steps that have run
	StepRan       map[string]bool // whether each step actually ran (false when skipped or not reached)
	Secrets       secrets.Store
	Response      any    // poll items / cursor
	Item          any    // poll key / cursor and for_each
	Cursor        string // poll url / headers when cursor is configured
	Index         int64  // for_each 0-based index
	RunID         int64
	RunWorkflow   string
	RunError      string
	RunFailedStep string
}

type varsActivation struct {
	m map[string]any
}

func (a varsActivation) ResolveName(name string) (any, bool) {
	if v, ok := a.m[name]; ok {
		return v, true
	}
	if strings.HasPrefix(name, "steps.") && strings.HasSuffix(name, ".ran") {
		return false, true
	}
	return nil, false
}

func (a varsActivation) Parent() interpreter.Activation { return nil }

func (v Vars) activation() interpreter.Activation {
	sec := map[string]string{}
	if v.Secrets != nil {
		for _, n := range v.Secrets.Names() {
			sec[n], _ = v.Secrets.Get(n)
		}
	}
	trigger := v.Trigger
	if trigger == nil {
		trigger = map[string]any{}
	}
	runMap := map[string]any{
		"id":          v.RunID,
		"workflow":    v.RunWorkflow,
		"error":       v.RunError,
		"failed_step": v.RunFailedStep,
	}
	act := map[string]any{
		"trigger":         trigger,
		"secrets":         sec,
		"response":        v.Response,
		"item":            v.Item,
		"cursor":          v.Cursor,
		"index":           v.Index,
		"run":             runMap,
		"run.id":          v.RunID,
		"run.workflow":    v.RunWorkflow,
		"run.error":       v.RunError,
		"run.failed_step": v.RunFailedStep,
	}
	for name, out := range v.Steps {
		act["steps."+name] = out
		act["steps."+name+".ran"] = true
		if m, ok := out.(map[string]any); ok {
			for f, fv := range m {
				act["steps."+name+"."+f] = fv
			}
		}
	}
	for name, ran := range v.StepRan {
		act["steps."+name+".ran"] = ran
	}
	return varsActivation{m: act}
}

// ErrStepUnresolved indicates an expression could not be evaluated because
// it depends on a prior step's runtime output.
var ErrStepUnresolved = errors.New("step output unavailable")

type unresolvedStepError struct {
	msg string
}

func (e unresolvedStepError) Error() string { return e.msg }
func (e unresolvedStepError) Unwrap() error { return ErrStepUnresolved }

// Resolve returns n with every expression replaced by its value: maps,
// lists and scalars as plain Go values.
func Resolve(ctx context.Context, n *steps.Node, v Vars) (any, error) {
	return resolve(ctx, n, v.activation())
}

// ResolvePartial resolves as many expressions in n as possible for dry-run
// previews. Expressions that depend on a prior step's runtime output are kept
// in placeholder form and recorded in unresolved; other expression errors are
// recorded in errs without aborting sibling fields.
func ResolvePartial(ctx context.Context, n *steps.Node, v Vars) (val any, unresolved []string, errs []string) {
	return resolvePartial(ctx, n, v.activation(), "")
}

func resolvePartial(ctx context.Context, n *steps.Node, act interpreter.Activation, prefix string) (any, []string, []string) {
	if n == nil {
		return nil, nil, nil
	}
	switch n.Kind {
	case steps.MapNode:
		out := make(map[string]any, len(n.Keys))
		var unres, errs []string
		for _, k := range n.Keys {
			childPrefix := k
			if prefix != "" {
				childPrefix = prefix + "." + k
			}
			v, u, e := resolvePartial(ctx, n.Map[k], act, childPrefix)
			out[k] = v
			unres = append(unres, u...)
			errs = append(errs, e...)
		}
		return out, unres, errs
	case steps.ListNode:
		out := make([]any, len(n.List))
		var unres, errs []string
		for i, item := range n.List {
			childPrefix := fmt.Sprintf("%s[%d]", prefix, i)
			v, u, e := resolvePartial(ctx, item, act, childPrefix)
			out[i] = v
			unres = append(unres, u...)
			errs = append(errs, e...)
		}
		return out, unres, errs
	}
	t, ok := n.Expr.(*Template)
	if !ok {
		return n.Value, nil, nil
	}
	v, unres, errs := t.evalPartial(ctx, act, n.Value)
	if prefix != "" {
		for i, s := range unres {
			unres[i] = prefix + ": " + s
		}
		for i, s := range errs {
			errs[i] = prefix + ": " + s
		}
	}
	return v, unres, errs
}

func (t *Template) evalPartial(ctx context.Context, act interpreter.Activation, raw any) (any, []string, []string) {
	if t.whole {
		p := t.parts[0]
		if p.prg == nil {
			return p.text, nil, nil
		}
		val, _, err := p.prg.ContextEval(ctx, act)
		if err != nil {
			e := evalError(p.src, err)
			if errors.Is(e, ErrStepUnresolved) {
				return "${" + p.src + "}", []string{e.Error()}, nil
			}
			return raw, nil, []string{e.Error()}
		}
		v, err := native(val)
		if err != nil {
			return raw, nil, []string{fmt.Sprintf("${%s}: %v", p.src, err)}
		}
		return v, nil, nil
	}
	var b strings.Builder
	var unres, errs []string
	for _, p := range t.parts {
		if p.prg == nil {
			b.WriteString(p.text)
			continue
		}
		val, _, err := p.prg.ContextEval(ctx, act)
		if err != nil {
			e := evalError(p.src, err)
			b.WriteString("${" + p.src + "}")
			if errors.Is(e, ErrStepUnresolved) {
				unres = append(unres, e.Error())
			} else {
				errs = append(errs, e.Error())
			}
			continue
		}
		v, err := native(val)
		if err != nil {
			b.WriteString("${" + p.src + "}")
			errs = append(errs, fmt.Sprintf("${%s}: %v", p.src, err))
			continue
		}
		s, err := textOf(v)
		if err != nil {
			b.WriteString("${" + p.src + "}")
			errs = append(errs, fmt.Sprintf("${%s} %v, but an expression inside text must give text, a number or true or false", p.src, err))
			continue
		}
		b.WriteString(s)
	}
	return b.String(), unres, errs
}

func resolve(ctx context.Context, n *steps.Node, act interpreter.Activation) (any, error) {
	switch n.Kind {
	case steps.MapNode:
		out := make(map[string]any, len(n.Keys))
		for _, k := range n.Keys {
			v, err := resolve(ctx, n.Map[k], act)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			out[k] = v
		}
		return out, nil
	case steps.ListNode:
		out := make([]any, len(n.List))
		for i, item := range n.List {
			v, err := resolve(ctx, item, act)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = v
		}
		return out, nil
	}
	t, ok := n.Expr.(*Template)
	if !ok {
		return n.Value, nil
	}
	return t.eval(ctx, act)
}

func (t *Template) eval(ctx context.Context, act interpreter.Activation) (any, error) {
	var b strings.Builder
	for _, p := range t.parts {
		if p.prg == nil {
			b.WriteString(p.text)
			continue
		}
		val, _, err := p.prg.ContextEval(ctx, act)
		if err != nil {
			return nil, evalError(p.src, err)
		}
		v, err := native(val)
		if err != nil {
			return nil, fmt.Errorf("${%s}: %v", p.src, err)
		}
		if t.whole {
			return v, nil
		}
		s, err := textOf(v)
		if err != nil {
			return nil, fmt.Errorf("${%s} %v, but an expression inside text must give text, a number or true or false", p.src, err)
		}
		b.WriteString(s)
	}
	return b.String(), nil
}

var missingStep = regexp.MustCompile(`no such attribute\(s\): steps\.([a-z][a-z0-9_]*)`)

func evalError(src string, err error) error {
	msg := err.Error()
	if m := missingStep.FindStringSubmatch(msg); m != nil {
		return unresolvedStepError{msg: fmt.Sprintf("${%s}: step %q did not run, so it has no output", src, m[1])}
	}
	if strings.Contains(msg, "cost limit exceeded") {
		return fmt.Errorf("${%s}: the expression does too much work and was stopped", src)
	}
	return fmt.Errorf("${%s}: %s", src, msg)
}

// textOf formats a scalar for use inside text.
func textOf(v any) (string, error) {
	switch t := v.(type) {
	case string:
		return t, nil
	case int64:
		return strconv.FormatInt(t, 10), nil
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), nil
	case bool:
		return strconv.FormatBool(t), nil
	case nil:
		return "", errors.New("gave null")
	case map[string]any:
		return "", errors.New("gave a map")
	case []any:
		return "", errors.New("gave a list")
	}
	return "", fmt.Errorf("gave %T", v)
}

// native converts a CEL value to plain Go: string, int64, float64, bool,
// nil, map[string]any or []any.
func native(v ref.Val) (any, error) {
	switch t := v.(type) {
	case types.String:
		return string(t), nil
	case types.Int:
		return int64(t), nil
	case types.Uint:
		if uint64(t) > math.MaxInt64 {
			return nil, fmt.Errorf("%d is too large", uint64(t))
		}
		return int64(t), nil
	case types.Double:
		return float64(t), nil
	case types.Bool:
		return bool(t), nil
	case types.Null:
		return nil, nil
	case types.Bytes:
		return string(t), nil
	case types.Timestamp:
		return t.Time.UTC().Format(time.RFC3339Nano), nil
	case types.Duration:
		return t.Duration.String(), nil
	case *types.Err:
		return nil, t
	}
	if m, ok := v.(traits.Mapper); ok {
		out := map[string]any{}
		it := m.Iterator()
		for it.HasNext() == types.True {
			k := it.Next()
			ks, ok := k.(types.String)
			if !ok {
				return nil, fmt.Errorf("a map key is %s; keys must be text", k.Type().TypeName())
			}
			ev, err := native(m.Get(k))
			if err != nil {
				return nil, err
			}
			out[string(ks)] = ev
		}
		return out, nil
	}
	if l, ok := v.(traits.Lister); ok {
		var out []any
		it := l.Iterator()
		for it.HasNext() == types.True {
			ev, err := native(it.Next())
			if err != nil {
				return nil, err
			}
			out = append(out, ev)
		}
		if out == nil {
			out = []any{}
		}
		return out, nil
	}
	return nil, fmt.Errorf("gave a value of type %s", v.Type().TypeName())
}

// Reads reports which of paths the expressions in n depend on when
// evaluated with v: each path is keys from trigger (a string for a map key,
// an int for a list index). An expression depends on a path when its value
// cannot be known without the value there; a mere mention that does not
// change the value (false && ..., x || true) is not a dependence, and
// neither is an expression that fails for another reason. It returns the
// indexes of the paths read, in order.
func Reads(ctx context.Context, n *steps.Node, v Vars, paths [][]any) []int {
	var parts []part
	collectParts(n, &parts)
	if len(parts) == 0 || len(paths) == 0 {
		return nil
	}
	act := v.activation()
	var read []int
	for i, path := range paths {
		pat := cel.AttributePattern("trigger")
		for _, q := range path {
			switch k := q.(type) {
			case string:
				pat = pat.QualString(k)
			case int:
				pat = pat.QualInt(int64(k))
			}
		}
		pact, err := cel.PartialVars(act, pat)
		if err != nil {
			continue
		}
		for _, p := range parts {
			if val, _, err := p.partial.ContextEval(ctx, pact); err == nil && types.IsUnknown(val) {
				read = append(read, i)
				break
			}
		}
	}
	return read
}

// collectParts appends every expression in n.
func collectParts(n *steps.Node, out *[]part) {
	if n == nil {
		return
	}
	switch n.Kind {
	case steps.MapNode:
		for _, k := range n.Keys {
			collectParts(n.Map[k], out)
		}
		return
	case steps.ListNode:
		for _, e := range n.List {
			collectParts(e, out)
		}
		return
	}
	if t, ok := n.Expr.(*Template); ok {
		for _, p := range t.parts {
			if p.partial != nil {
				*out = append(*out, p)
			}
		}
	}
}
