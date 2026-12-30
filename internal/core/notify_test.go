package core_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// recorder is a Notifier that remembers the paths it was asked about.
type recorder struct {
	mu     sync.Mutex
	paths  []string
	report string
}

// FileChanged implements core.Notifier.
func (r *recorder) FileChanged(_ context.Context, path string) string {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.paths = append(r.paths, path)

	return r.report
}

// seen returns the paths the notifier was called with.
func (r *recorder) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.paths...)
}

// TestNotifierSeesEditedFile pins the post-edit hook: the agent hands the
// notifier the file the tool changed, and the report reaches the model as part
// of the same tool result.
func TestNotifierSeesEditedFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	writeFile(t, dir, "a.txt", "file body\n")

	// The model is served the row by a read, and only then addresses it by
	// anchor; the registry is shared, so the grant is real.
	notify := &recorder{report: "a.txt: 1 diagnostics:\nerror [fake:E001] 1:1 undefined: nope"}
	agent, sess, _ := newAgentWithNotifier(t, dir, notify, []([]provider.Event){
		provider.ToolTurn("reading",
			provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}, provider.Usage{}),
		provider.ToolTurn("editing", provider.ToolCall{
			ID:   "c2",
			Name: "edit",
			Args: json.RawMessage(`{"path":"a.txt","remove_from":"` + anchorOf(t, dir) + `","remove_to":"` + anchorOf(t, dir) + `","text":"edited body\n"}`),
		}, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	})

	if err := agent.Prompt(context.Background(), "edit a.txt"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	if got := notify.seen(); len(got) != 1 || got[0] != "a.txt" {
		t.Fatalf("notifier saw %v, want exactly a.txt", got)
	}

	var toolResult string
	for _, message := range sess.Messages() {
		if message.Role == provider.RoleTool {
			toolResult = message.Content
		}
	}
	if !strings.Contains(toolResult, "undefined: nope") {
		t.Fatalf("tool result = %q, want the diagnostics appended to it", toolResult)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatalf("reading the edited file: %v", err)
	}
	if string(raw) != "edited body\n" {
		t.Fatalf("file = %q, want the edit applied", string(raw))
	}
}

// TestNotifierSilentForUnchangedFiles keeps reads from triggering checks: the
// hook is for edits, not for every tool that touches a path.
func TestNotifierSilentForUnchangedFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	writeFile(t, dir, "a.txt", "file body\n")

	notify := &recorder{report: "should not appear"}
	agent, _, _ := newAgentWithNotifier(t, dir, notify, []([]provider.Event){
		provider.ToolTurn("reading",
			provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	})

	if err := agent.Prompt(context.Background(), "read a.txt"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	if got := notify.seen(); len(got) != 0 {
		t.Fatalf("notifier saw %v, want no calls for a read", got)
	}
}

// anchorOf returns the anchor the shared registry gives the first line of
// a.txt. Anchors are deterministic, so the test and the agent agree on it.
func anchorOf(t *testing.T, dir string) string {
	t.Helper()

	rows, err := anchor.NewRegistry().Serve(filepath.Join(dir, "a.txt"), 1, 1)
	if err != nil {
		t.Fatalf("serving a.txt: %v", err)
	}
	// A row is "N:anchor|content" and an anchor is exactly five letters.
	handle, ok := anchor.AnchorOf(rows[0])
	if !ok {
		t.Fatalf("served row %q carries no anchor", rows[0])
	}

	return handle
}

// newAgentWithNotifier builds an agent with the same wiring as the harness,
// plus a notifier.
func newAgentWithNotifier(
	t *testing.T,
	dir string,
	notify core.Notifier,
	turns []([]provider.Event),
) (*core.Agent, *session.Session, *provider.Fake) {
	t.Helper()

	sess, err := session.New(filepath.Join(dir, "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	model := provider.Model{ID: "test-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256}
	compiler := prompt.New(prompt.Options{
		ProjectDir:   dir,
		ContextFiles: []string{},
		Model:        model,
	})
	anchors := anchor.NewRegistry()
	fake := provider.NewFake(turns...)

	agent := core.New(core.Config{
		Model:    model,
		Provider: fake,
		Session:  sess,
		Tools: tools.NewRegistry(
			tools.NewRead(dir, anchors),
			tools.NewReplace(dir, anchors),
		),
		Compiler: compiler,
		Notify:   notify,
	})

	return agent, sess, fake
}
