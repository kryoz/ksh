package app_test

import (
	"testing"

	"github.com/kryoz/ksh/internal/app"
)

// TestNewSessionRecordsItsModel pins that a model carried into a fresh session is
// written into that session file: a later run that opens the file on its own - a
// server restarted between the rotation and the resume - must start the
// conversation on the model it had, not on the project default.
func TestNewSessionRecordsItsModel(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	root := t.TempDir()
	writeProject(t, root, "demo")
	writeCatalog(t, root, `{"default":"demo","models":[`+
		`{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64},`+
		`{"id":"other","provider":"fake","contextWindow":4096,"maxOutput":64}]}`)

	first, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	other, known := first.Catalog().Get("other")
	if !known {
		t.Fatal("the catalog has no model other")
	}
	first.Agent.SetModel(other)
	if _, err := first.NewSession(); err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if got := first.Model().ID; got != "other" {
		t.Fatalf("the new session runs %q, want the carried other", got)
	}
	path := first.Session().Handle()
	if err := first.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// A run that opens the file with no agent to carry the model from still
	// starts the conversation on the model the file records.
	reopened, err := app.New(app.Options{Root: root, SessionPath: path})
	if err != nil {
		t.Fatalf("New() on the rotated session error = %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if got := reopened.Model().ID; got != "other" {
		t.Fatalf("reopened Model().ID = %q, want the model the rotation recorded", got)
	}
}
