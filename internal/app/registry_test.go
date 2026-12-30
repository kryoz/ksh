package app_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kryoz/ksh/internal/app"
)

// TestRegistryOpensOneAppPerRoot covers the registry as the owner of the running
// projects: the same root named twice is one app, and a root beside it is a
// second app that leaves the first one running.
func TestRegistryOpensOneAppPerRoot(t *testing.T) {
	isolateGlobalConfig(t)
	alpha := t.TempDir()
	beta := t.TempDir()
	writeProject(t, alpha, "demo")
	writeProject(t, beta, "demo")

	registry := app.NewRegistry(app.Options{})
	defer func() { _ = registry.Close() }()

	first, err := registry.Open(alpha)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	second, err := registry.Open(alpha)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if first != second {
		t.Fatal("Open() built a second app for one root")
	}

	report, err := registry.SetProject(beta)
	if err != nil {
		t.Fatalf("SetProject() error = %v", err)
	}
	var opened struct {
		Root        string `json:"root"`
		SessionPath string `json:"session_path"`
	}
	if err := json.Unmarshal(report, &opened); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if opened.Root != beta {
		t.Fatalf("report root = %q, want %q", opened.Root, beta)
	}

	betaApp, err := registry.Open(beta)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if betaApp == first {
		t.Fatal("SetProject() switched the app that was open instead of opening a second one")
	}
	// The project that was open first is still open on its own root and its own
	// session file: a second window reading it has nothing taken away.
	if first.Root() != alpha {
		t.Fatalf("first.Root() = %q, want %q", first.Root(), alpha)
	}
	// The session of a project belongs to that project's family, named for its
	// root: two projects of one process never write one file.
	if !strings.Contains(first.Session().Handle(), filepath.Base(alpha)) {
		t.Fatalf("first session = %q, want a file of the project it opened on", first.Session().Handle())
	}
	if !strings.Contains(opened.SessionPath, filepath.Base(beta)) {
		t.Fatalf("opened session = %q, want a file of the project it opened", opened.SessionPath)
	}
	if roots := registry.Roots(); len(roots) != 2 {
		t.Fatalf("Roots() = %v, want both projects open", roots)
	}
}

// TestProjectEnvStaysWithItsProject covers the isolation a server that runs many
// projects needs: a project's env files are applied for its build and leave the
// process with it, so the shell of each project gets the keys of its own project
// and the process carries none of them.
func TestProjectEnvStaysWithItsProject(t *testing.T) {
	isolateGlobalConfig(t)

	const key = "KSH_TEST_PROJECT_ENV"

	tests := []struct {
		name  string
		value string
	}{
		{name: "first project", value: "alpha"},
		{name: "project beside it", value: "beta"},
	}

	registry := app.NewRegistry(app.Options{})
	defer func() { _ = registry.Close() }()

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeProject(t, root, "demo")
			if err := os.WriteFile(filepath.Join(root, ".env"), []byte(key+"="+test.value+"\n"), 0o600); err != nil {
				t.Fatalf("WriteFile() error = %v", err)
			}

			application, err := registry.Open(root)
			if err != nil {
				t.Fatalf("Open() error = %v", err)
			}

			if got := os.Getenv(key); got != "" {
				t.Fatalf("process env %s = %q, want the project env out of the process", key, got)
			}

			tool, ok := application.Agent.Tools().Get("bash")
			if !ok {
				t.Fatal("the bash tool is not active")
			}
			result, err := tool.Execute(context.Background(),
				json.RawMessage(`{"command":"printf %s \"$`+key+`\""}`), nil)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if result.IsError || result.Content != test.value {
				t.Fatalf("shell saw %q, want %q", result.Content, test.value)
			}
		})
	}
}

// TestRegistryListsEveryOpenProject covers the picker of a server that runs many
// projects: the listing opens on the project that asked for it, and every root the
// process holds open is marked, where a single-project run marks the one it runs on.
func TestRegistryListsEveryOpenProject(t *testing.T) {
	isolateGlobalConfig(t)

	alpha := t.TempDir()
	beta := t.TempDir()
	writeProject(t, alpha, "demo")
	writeProject(t, beta, "demo")

	registry := app.NewRegistry(app.Options{})
	defer func() { _ = registry.Close() }()

	if _, err := registry.Open(alpha); err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if _, err := registry.Open(beta); err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	// beta opened last: a listing that followed the server's history would open on
	// it, and the window that asked from alpha would browse a neighbour's siblings.
	for _, root := range []string{alpha, beta} {
		report, err := registry.Switcher(root).ListProjects(filepath.Dir(root))
		if err != nil {
			t.Fatalf("ListProjects() error = %v", err)
		}

		var list struct {
			Root   string `json:"root"`
			Recent []struct {
				Path   string `json:"path"`
				Active bool   `json:"active"`
			} `json:"recent"`
		}
		if err := json.Unmarshal(report, &list); err != nil {
			t.Fatalf("Unmarshal() error = %v", err)
		}
		if list.Root != root {
			t.Fatalf("listing root = %q, want the project that asked for the listing", list.Root)
		}

		want := map[string]bool{alpha: true, beta: true}
		for _, ref := range list.Recent {
			delete(want, ref.Path)
			if !ref.Active {
				t.Fatalf("recent %q is not marked open, want every project of the process marked", ref.Path)
			}
		}
		if len(want) > 0 {
			t.Fatalf("recents = %+v, want both open projects listed", list.Recent)
		}
	}
}

// TestRegistryRenamingFollowsTheProject covers a client that owns the process
// switching its app to another directory: the root that was left stops naming that
// app, so a window reading it is not answered by a project that moved away.
func TestRegistryRenamingFollowsTheProject(t *testing.T) {
	isolateGlobalConfig(t)

	alpha := t.TempDir()
	beta := t.TempDir()
	writeProject(t, alpha, "demo")
	writeProject(t, beta, "demo")

	registry := app.NewRegistry(app.Options{})
	defer func() { _ = registry.Close() }()

	moved, err := registry.Open(alpha)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	registry.Rename(alpha, beta)

	opened, err := registry.Open(beta)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if opened != moved {
		t.Fatal("Open() built a second app for the root the project moved to")
	}
	if _, err := registry.Open(alpha); err != nil {
		t.Fatalf("Open() the left root error = %v", err)
	}
	if roots := registry.Roots(); len(roots) != 2 || roots[0] != beta {
		t.Fatalf("Roots() = %v, want the moved project listed once, at its new root", roots)
	}
}

// TestProjectBuildsDoNotShareTheProcessEnv covers the two ways a server builds a
// project at one moment: a new session rebuilding the project it runs on, and a
// command opening a project beside it. Both apply their env files to the process,
// so each project has to end with its own key and the process with none of them.
func TestProjectBuildsDoNotShareTheProcessEnv(t *testing.T) {
	isolateGlobalConfig(t)

	const key = "KSH_TEST_BUILD_ENV"

	alpha := t.TempDir()
	beta := t.TempDir()
	for _, project := range []struct {
		root  string
		value string
	}{
		{root: alpha, value: "alpha"},
		{root: beta, value: "beta"},
	} {
		writeProject(t, project.root, "demo")
		if err := os.WriteFile(filepath.Join(project.root, ".env"), []byte(key+"="+project.value+"\n"), 0o600); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
	}

	registry := app.NewRegistry(app.Options{})
	defer func() { _ = registry.Close() }()

	first, err := registry.Open(alpha)
	if err != nil {
		t.Fatalf("Open(alpha) error = %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := first.NewSession(); err != nil {
			t.Errorf("NewSession() error = %v", err)
		}
	}()

	var second *app.App
	go func() {
		defer wg.Done()
		opened, err := registry.Open(beta)
		if err != nil {
			t.Errorf("Open(beta) error = %v", err)

			return
		}
		second = opened
	}()
	wg.Wait()

	if got := os.Getenv(key); got != "" {
		t.Fatalf("process env %s = %q, want the project env out of the process", key, got)
	}

	for _, check := range []struct {
		application *app.App
		want        string
	}{
		{application: first, want: "alpha"},
		{application: second, want: "beta"},
	} {
		tool, ok := check.application.Agent.Tools().Get("bash")
		if !ok {
			t.Fatal("the bash tool is not active")
		}

		result, err := tool.Execute(context.Background(),
			json.RawMessage(`{"command":"printf %s \"$`+key+`\""}`), nil)
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if result.IsError || result.Content != check.want {
			t.Fatalf("the shell of %s saw %q, want %q",
				check.application.Root(), result.Content, check.want)
		}
	}
}

// TestRegistryOpenWithKeepsClientMCP pins the client MCP option: OpenWith
// merges the servers into the build, and a session rotation keeps them.
func TestRegistryOpenWithKeepsClientMCP(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	root := t.TempDir()
	writeProject(t, root, "demo")

	registry := app.NewRegistry(app.Options{})
	defer func() { _ = registry.Close() }()

	application, err := registry.OpenWith(root, func(opts *app.Options) {
		opts.ExtraMCP = []app.MCPServerOverride{{Name: "client", Command: "ksh-no-such-mcp"}}
	})
	if err != nil {
		t.Fatalf("OpenWith() error = %v", err)
	}
	if report := strings.Join(application.MCPReport(), "\n"); !strings.Contains(report, `"client"`) {
		t.Fatalf("MCP report = %q, want the client server in the build", report)
	}
	if _, err := application.NewSession(); err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if report := strings.Join(application.MCPReport(), "\n"); !strings.Contains(report, `"client"`) {
		t.Fatalf("MCP report after NewSession = %q, want the client server kept", report)
	}
}
