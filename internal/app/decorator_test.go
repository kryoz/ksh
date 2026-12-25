package app_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/tools"
)

// markedTool is what a decorator hands back: every method delegates, and the
// type itself is the mark the test looks for.
type markedTool struct {
	tools.Tool
}

// TestAppToolDecoratorWrapsEveryTool pins the contract of the option: every
// tool the project offers is wrapped, the tools that join after the build
// included, and the wrapper keeps the schema of the tool it wraps.
func TestAppToolDecoratorWrapsEveryTool(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeProjectConfig(t, root, `{"research":{"enabled":true}}`)

	application, err := app.New(app.Options{
		Root: root,
		ToolDecorator: func(tool tools.Tool) tools.Tool {
			return &markedTool{Tool: tool}
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	registry := application.Agent.Tools()
	names := registry.Names()
	if len(names) < 10 {
		t.Fatalf("Tools().Names() = %v, want a full registry", names)
	}
	wrapped := map[string]bool{}
	for _, name := range names {
		tool, ok := registry.Get(name)
		if !ok {
			t.Fatalf("tool %q is listed and missing", name)
		}
		marked, isMarked := tool.(*markedTool)
		if !isMarked {
			t.Fatalf("tool %q = %T, want the decorator's wrapper", name, tool)
		}
		if marked.Name() != name || marked.Description() == "" || len(marked.Schema()) == 0 {
			t.Fatalf("the wrapper of %q lost its name, description or schema", name)
		}
		wrapped[name] = true
	}
	// The tool that joins the registry in wire(), after the build, is wrapped too.
	if !wrapped["research"] {
		t.Fatalf("Tools().Names() = %v, want research, which joins after the build", names)
	}

	// The specs the model sees are the specs of the wrapped tools.
	specs := registry.Specs()
	for _, spec := range specs {
		marked := wrapped[spec.Name]
		if !marked || !json.Valid(spec.Parameters) {
			t.Fatalf("spec %+v does not come from a wrapped tool", spec)
		}
	}
	// A run through a wrapped tool still works.
	if err := application.Agent.Prompt(context.Background(), "hello"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	for event := range application.Agent.Events() {
		if event.Type == "agent_settled" {
			break
		}
	}
}
