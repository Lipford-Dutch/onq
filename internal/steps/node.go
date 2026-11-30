package steps

import (
	"fmt"
	"sort"
	"strings"
)

// NodeKind says what a Node holds.
type NodeKind int

const (
	ScalarNode NodeKind = iota
	MapNode
	ListNode
)

// Node is one value of a workflow file as written, with its line.
type Node struct {
	Kind  NodeKind
	Line  int
	Value any              // ScalarNode: string, int64, float64, bool or nil
	Keys  []string         // MapNode: keys in file order
	Map   map[string]*Node // MapNode
	List  []*Node          // ListNode

	// Expr is set by the workflow package when a string holds ${...}; the
	// engine resolves it at run time. ExprType is the type the value will
	// have, as far as it is known before a run.
	Expr     any
	ExprType Type
}

// Type is the node's type before a run.
func (n *Node) Type() Type {
	if n.Expr != nil {
		return n.ExprType
	}
	switch n.Kind {
	case MapNode:
		return Map
	case ListNode:
		return List
	}
	switch n.Value.(type) {
	case string:
		return Text
	case int64:
		return Int
	case float64:
		return Float
	case bool:
		return Bool
	}
	return Null
}

// Literal reports whether the node is a string with no expression in it,
// and returns it.
func (n *Node) Literal() (string, bool) {
	s, ok := n.Value.(string)
	return s, ok && n.Kind == ScalarNode && n.Expr == nil
}

// Field describes one key a kind's config accepts.
type Field struct {
	Type     Type
	Required bool
}

// CheckMap checks that cfg is a map holding only the given fields, each of
// the right type, with every required one present. Errors are in file order.
func CheckMap(cfg *Node, fields map[string]Field) []FieldError {
	if cfg.Kind != MapNode {
		return []FieldError{errorf("", cfg.Line, "must be a map; its keys are %s", keyList(fields))}
	}
	var errs []FieldError
	for _, k := range cfg.Keys {
		v := cfg.Map[k]
		f, ok := fields[k]
		if !ok {
			errs = append(errs, errorf(k, v.Line, "unknown key %q%s; the keys are %s", k, Suggest(k, sortedKeys(fields)), keyList(fields)))
			continue
		}
		errs = append(errs, CheckType(k, v, f.Type)...)
	}
	for _, k := range sortedKeys(fields) {
		if _, ok := cfg.Map[k]; fields[k].Required && !ok {
			errs = append(errs, errorf(k, cfg.Line, "is required"))
		}
	}
	return errs
}

// CheckType checks that n can hold a value of type t. A value only known
// at run time passes unless its type is known and wrong.
func CheckType(field string, n *Node, t Type) []FieldError {
	got := n.Type()
	if t == Any || got == Any {
		return nil
	}
	switch t {
	case TextMap:
		if got != Map {
			break
		}
		if n.Expr != nil {
			return nil
		}
		var errs []FieldError
		for _, k := range n.Keys {
			errs = append(errs, CheckType(field+"."+k, n.Map[k], Text)...)
		}
		return errs
	case TextList:
		if got != List {
			break
		}
		if n.Expr != nil {
			return nil
		}
		var errs []FieldError
		for i, item := range n.List {
			errs = append(errs, CheckType(fmt.Sprintf("%s[%d]", field, i), item, Text)...)
		}
		return errs
	case Float:
		if got == Int || got == Float {
			return nil
		}
	default:
		if got == t {
			return nil
		}
	}
	hint := ""
	if t == Text && (got == Int || got == Float || got == Bool) && n.Expr == nil {
		hint = "; put it in quotes"
	}
	return []FieldError{errorf(field, n.Line, "must be %s, not %s%s", t.Word(), got.Word(), hint)}
}

func sortedKeys(fields map[string]Field) []string {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func keyList(fields map[string]Field) string {
	return JoinWords(sortedKeys(fields), "and")
}

// JoinWords joins words as "a, b and c".
func JoinWords(words []string, last string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " " + last + " " + words[len(words)-1]
}

// Suggest returns ` (did you mean "x"?)` for the closest candidate, when
// it is close enough to be a typo, or "".
func Suggest(word string, candidates []string) string {
	best, bestD := "", min(3, max(1, len(word)/2))+1
	for _, c := range candidates {
		if d := distance(word, c); d < bestD {
			best, bestD = c, d
		}
	}
	if best == "" {
		return ""
	}
	return fmt.Sprintf(" (did you mean %q?)", best)
}

// distance is the Levenshtein distance between a and b.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
