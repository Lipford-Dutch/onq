package workflow

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v4"

	"github.com/Lipford-Dutch/onq/internal/steps"
)

// pathErr is a problem found while decoding, at a path in the document.
type pathErr struct {
	path    []string // keys and [i] indexes from the top
	line    int
	message string
}

// decodeYAML parses src into a Node tree. Syntax errors stop decoding;
// duplicate keys, anchors and unsupported values are collected.
func decodeYAML(src []byte) (*steps.Node, []pathErr) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, []pathErr{syntaxErr(err)}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, []pathErr{{line: 1, message: "the file is empty; a workflow has name, on and steps"}}
	}
	var errs []pathErr
	n := convert(doc.Content[0], nil, &errs)
	return n, errs
}

var yamlLine = regexp.MustCompile(`^yaml: (?:line (\d+): )?`)

// syntaxErr turns a YAML parser error into a pathErr with its line.
func syntaxErr(err error) pathErr {
	line := 0
	var le *yaml.LoadError
	if errors.As(err, &le) {
		line = le.Mark.Line
	}
	msg := err.Error()
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		if line == 0 && m[1] != "" {
			line, _ = strconv.Atoi(m[1])
		}
		msg = msg[len(m[0]):]
	}
	return pathErr{line: line, message: "not valid YAML: " + msg}
}

func convert(y *yaml.Node, path []string, errs *[]pathErr) *steps.Node {
	n := &steps.Node{Line: y.Line}
	if y.Anchor != "" || y.Kind == yaml.AliasNode {
		*errs = append(*errs, pathErr{path, y.Line, "anchors and aliases (& and *) are not supported; write the value out"})
		return n
	}
	switch y.Kind {
	case yaml.MappingNode:
		n.Kind = steps.MapNode
		n.Map = map[string]*steps.Node{}
		for i := 0; i+1 < len(y.Content); i += 2 {
			k, v := y.Content[i], y.Content[i+1]
			if k.Kind != yaml.ScalarNode || k.ShortTag() == "!!merge" {
				*errs = append(*errs, pathErr{path, k.Line, "keys must be plain text"})
				continue
			}
			key := k.Value
			if _, dup := n.Map[key]; dup {
				*errs = append(*errs, pathErr{append(clone(path), key), k.Line, fmt.Sprintf("key %q appears twice", key)})
				continue
			}
			n.Keys = append(n.Keys, key)
			n.Map[key] = convert(v, append(clone(path), key), errs)
		}
	case yaml.SequenceNode:
		n.Kind = steps.ListNode
		for i, item := range y.Content {
			n.List = append(n.List, convert(item, append(clone(path), fmt.Sprintf("[%d]", i)), errs))
		}
	case yaml.ScalarNode:
		v, err := scalar(y)
		if err != "" {
			*errs = append(*errs, pathErr{path, y.Line, err})
		}
		n.Value = v
	}
	return n
}

// scalar returns the Go value of a YAML scalar.
func scalar(y *yaml.Node) (any, string) {
	switch y.ShortTag() {
	case "!!str":
		return y.Value, ""
	case "!!null":
		return nil, ""
	case "!!bool":
		var b bool
		if err := y.Decode(&b); err != nil {
			return nil, err.Error()
		}
		return b, ""
	case "!!int":
		var i int64
		if err := y.Decode(&i); err != nil {
			return nil, fmt.Sprintf("%s is not a whole number that fits", y.Value)
		}
		return i, ""
	case "!!float":
		var f float64
		if err := y.Decode(&f); err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Sprintf("%s is not a number OnQ accepts", y.Value)
		}
		return f, ""
	}
	return nil, fmt.Sprintf("values tagged %s are not supported", y.ShortTag())
}

func clone(path []string) []string { return append([]string(nil), path...) }

// joinPath joins path parts as a field path: a.b[0].c
func joinPath(parts []string) string {
	var b strings.Builder
	for _, p := range parts {
		if b.Len() > 0 && !strings.HasPrefix(p, "[") {
			b.WriteByte('.')
		}
		b.WriteString(p)
	}
	return b.String()
}
