// Package steps holds the step kinds (HTTP request, command, stop; M4 adds
// the MCP tool call) and the registry the validator and the engine use to
// find them. Neither knows a kind by name.
package steps

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Kind is one step kind: it checks a step's config before a run and runs it.
type Kind interface {
	// Check validates the config written under the kind's key. Field paths
	// in the errors are relative to that key ("url", "headers.Accept").
	Check(cfg *Node) []FieldError
	// Outputs declares the step's output fields and their types, so a
	// misspelt output is caught before a run. Nil means not known ahead.
	Outputs() map[string]Type
	// Run runs the step with its resolved config (expressions replaced by
	// their values) and returns its output.
	Run(ctx context.Context, input any) (any, error)
}

// ErrStop, returned by a kind's Run, ends the run early as a success.
var ErrStop = errors.New("stop")

// FieldError is one problem with a step's config.
type FieldError struct {
	Field   string
	Line    int
	Message string
}

var (
	mu       sync.RWMutex
	registry = map[string]Kind{}
)

// Register adds a kind under the key a step uses for it. It panics on a
// name registered twice, so a clash fails at startup.
func Register(name string, k Kind) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := registry[name]; dup {
		panic("steps: register twice: " + name)
	}
	registry[name] = k
}

// Lookup returns the kind registered under name.
func Lookup(name string) (Kind, bool) {
	mu.RLock()
	defer mu.RUnlock()
	k, ok := registry[name]
	return k, ok
}

// Names returns every registered kind name, sorted.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Type is the type of a config field or an output, as far as it is known
// before a run.
type Type int

const (
	Any      Type = iota // anything; checked when the step runs
	Text                 // a string
	Int                  // a whole number
	Float                // a number with a fraction
	Bool                 // true or false
	Map                  // a map with text keys
	List                 // a list
	Null                 // null
	TextMap              // a map of text to text (config fields only)
	TextList             // a list of text (config fields only)
)

// Word names a type the way an error message says it.
func (t Type) Word() string {
	switch t {
	case Text:
		return "text"
	case Int, Float:
		return "a number"
	case Bool:
		return "true or false"
	case Map:
		return "a map"
	case List:
		return "a list"
	case Null:
		return "null"
	case TextMap:
		return "a map of text"
	case TextList:
		return "a list of text"
	}
	return "any value"
}

// errorf builds a FieldError.
func errorf(field string, line int, format string, a ...any) FieldError {
	return FieldError{Field: field, Line: line, Message: fmt.Sprintf(format, a...)}
}
