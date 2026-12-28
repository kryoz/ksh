package prompt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdvisorRoleBuiltin(t *testing.T) {
	got, err := AdvisorRole("", "")
	if err != nil {
		t.Fatalf("AdvisorRole() error = %v", err)
	}
	if got != AdvisorHead {
		t.Fatalf("AdvisorRole() = %q, want builtin", got[:60])
	}
}

func TestAdvisorRoleGlobalWins(t *testing.T) {
	global := t.TempDir()
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(global, AdvisorHeadFile), []byte("global advisor"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, AdvisorHeadFile), []byte("project advisor"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := AdvisorRole(global, project)
	if err != nil {
		t.Fatalf("AdvisorRole() error = %v", err)
	}
	if got != "global advisor" {
		t.Fatalf("AdvisorRole() = %q, want global", got)
	}
}

func TestAdvisorRoleProjectFallback(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, AdvisorHeadFile), []byte("project advisor"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := AdvisorRole("", project)
	if err != nil {
		t.Fatalf("AdvisorRole() error = %v", err)
	}
	if got != "project advisor" {
		t.Fatalf("AdvisorRole() = %q, want project", got)
	}
}

func TestWatchdogTextSearchesUpward(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(filepath.Join(nested, ".ksh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, ".ksh", WatchdogFile), []byte("watch nested"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := WatchdogText("", "", nested)
	if err != nil {
		t.Fatalf("WatchdogText() error = %v", err)
	}
	if got != "watch nested" {
		t.Fatalf("WatchdogText() = %q, want nested", got)
	}
	got, err = WatchdogText("", "", t.TempDir())
	if err != nil {
		t.Fatalf("WatchdogText() error = %v", err)
	}
	if got != "" {
		t.Fatalf("WatchdogText() = %q, want empty", got)
	}
}
