package prompt_test

import (
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/provider"
)

const memoryNote = "<project_memory untrusted>\n[core]\nЯдро проекта: не ломать публичный API.\n</project_memory>"

// TestMemoryNoteJoinsThePrefixOnce pins the placement of the project memory:
// the snapshot rides the system prompt, so the prefix a turn compiles is byte
// for byte the one the previous turn compiled, whatever the tail carried.
func TestMemoryNoteJoinsThePrefixOnce(t *testing.T) {
	t.Parallel()

	compiler := prompt.New(prompt.Options{
		ProjectDir:   t.TempDir(),
		ContextFiles: []string{},
		MemoryNote:   memoryNote,
	})

	first, err := compiler.Compile(nil, []provider.Message{{Role: provider.RoleUser, Content: "ход один"}}, "хвост один")
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	second, err := compiler.Compile(nil, []provider.Message{{Role: provider.RoleUser, Content: "ход два"}}, "хвост два")
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}

	if first.System != second.System {
		t.Fatal("the system prompt moved between turns of one session")
	}
	if !strings.Contains(first.System, "Ядро проекта") {
		t.Fatalf("the system prompt lost the memory snapshot:\n%s", first.System)
	}
	if first.Tail != "хвост один" || second.Tail != "хвост два" {
		t.Fatalf("the tails mixed: %q, %q", first.Tail, second.Tail)
	}
}

// TestMemoryNoteOfAnEmptyMemoryAddsNothing pins the quiet case: a project
// whose memory carries nothing keeps the prefix it would have had.
func TestMemoryNoteOfAnEmptyMemoryAddsNothing(t *testing.T) {
	t.Parallel()

	with := prompt.New(prompt.Options{ProjectDir: t.TempDir(), ContextFiles: []string{}, MemoryNote: memoryNote})
	without := prompt.New(prompt.Options{ProjectDir: t.TempDir(), ContextFiles: []string{}})

	plan, err := without.Compile(nil, nil, "")
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if strings.Contains(plan.System, "project_memory") {
		t.Fatalf("an empty memory still joined the prompt:\n%s", plan.System)
	}

	notePlan, err := with.Compile(nil, nil, "")
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if !strings.Contains(notePlan.System, memoryNote) {
		t.Errorf("the snapshot did not join the prompt whole:\n%s", notePlan.System)
	}
}
