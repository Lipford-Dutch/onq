package workflow

import (
	"testing"

	"cel.dev/cel-go/cel"
	yaml "go.yaml.in/yaml/v4"
)

// TestDependenciesBuild proves the M1 pins resolve and build without cgo.
func TestDependenciesBuild(t *testing.T) {
	var doc struct {
		Name string `yaml:"name"`
	}
	if err := yaml.Unmarshal([]byte("name: demo\n"), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Name != "demo" {
		t.Errorf("yaml name = %q, want demo", doc.Name)
	}

	env, err := cel.NewEnv()
	if err != nil {
		t.Fatal(err)
	}
	ast, iss := env.Compile("1 + 1 == 2")
	if iss.Err() != nil {
		t.Fatal(iss.Err())
	}
	prg, err := env.Program(ast)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := prg.Eval(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Value() != true {
		t.Errorf("1 + 1 == 2 evaluated to %v", got.Value())
	}
}
