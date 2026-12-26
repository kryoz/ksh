package app_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
		ToolDecorator: func(string) func(tools.Tool) tools.Tool {
			return func(tool tools.Tool) tools.Tool { return &markedTool{Tool: tool} }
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

// assertToolsDecorated fails unless every tool in the registry is the wrapper.
func assertToolsDecorated(t *testing.T, application *app.App) {
	t.Helper()

	registry := application.Agent.Tools()
	for _, name := range registry.Names() {
		tool, ok := registry.Get(name)
		if !ok {
			t.Fatalf("tool %q is listed and missing", name)
		}
		if _, marked := tool.(*markedTool); !marked {
			t.Fatalf("tool %q = %T, want the decorator's wrapper", name, tool)
		}
	}
}

// TestAppKeepsBuildOptionsAcrossReopen pins that a session rotation and a
// project switch rebuild the project with the options the app started with:
// the permission gate must not drop out after /new or /resume.
func TestAppKeepsBuildOptionsAcrossReopen(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	second := filepath.Join(t.TempDir(), "second")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	writeProject(t, second, "demo")

	application, err := app.New(app.Options{
		Root: root,
		ToolDecorator: func(string) func(tools.Tool) tools.Tool {
			return func(tool tools.Tool) tools.Tool { return &markedTool{Tool: tool} }
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	assertToolsDecorated(t, application)
	if _, err := application.NewSession(); err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	assertToolsDecorated(t, application)
	if _, err := application.SetProject(second); err != nil {
		t.Fatalf("SetProject() error = %v", err)
	}
	assertToolsDecorated(t, application)
}
