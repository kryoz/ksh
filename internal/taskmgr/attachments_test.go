package taskmgr

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
)

func encodeTestFile(raw string) string {
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

func TestPrepareAttachmentsValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		items   []protocol.TaskAttachmentInput
		wantErr string
	}{
		{
			name:  "valid file",
			items: []protocol.TaskAttachmentInput{{Name: "notes.txt", MIME: "text/plain", DataB64: encodeTestFile("hello")}},
		},
		{
			name:    "not base64",
			items:   []protocol.TaskAttachmentInput{{Name: "a.txt", DataB64: "%%%"}},
			wantErr: "not base64",
		},
		{
			name:    "empty payload",
			items:   []protocol.TaskAttachmentInput{{Name: "a.txt", DataB64: ""}},
			wantErr: "is empty",
		},
		{
			name:    "empty name",
			items:   []protocol.TaskAttachmentInput{{Name: "  ", DataB64: encodeTestFile("x")}},
			wantErr: "name is required",
		},
		{
			name:    "path separator in name",
			items:   []protocol.TaskAttachmentInput{{Name: "../secret.txt", DataB64: encodeTestFile("x")}},
			wantErr: "unsafe character",
		},
		{
			name:    "duplicate name",
			items:   []protocol.TaskAttachmentInput{{Name: "a.txt", DataB64: encodeTestFile("x")}, {Name: "A.txt", DataB64: encodeTestFile("y")}},
			wantErr: "duplicate attachment name",
		},
		{
			name:    "too many files",
			items:   repeatedInputs(maxTaskAttachments + 1),
			wantErr: "too many attachments",
		},
		{
			name:    "single file over limit",
			items:   []protocol.TaskAttachmentInput{{Name: "big.bin", DataB64: base64.StdEncoding.EncodeToString(make([]byte, maxTaskAttachmentBytes+1))}},
			wantErr: "byte limit",
		},
		{
			name:    "unknown existing id",
			items:   []protocol.TaskAttachmentInput{{ID: "missing"}},
			wantErr: "does not exist",
		},
		{
			name:    "control character in name",
			items:   []protocol.TaskAttachmentInput{{Name: "bad\r\nname.txt", DataB64: encodeTestFile("x")}},
			wantErr: "unsafe character",
		},
		{
			name:    "dot name",
			items:   []protocol.TaskAttachmentInput{{Name: "..", DataB64: encodeTestFile("x")}},
			wantErr: "name is required",
		},
		{
			name:    "name too long",
			items:   []protocol.TaskAttachmentInput{{Name: strings.Repeat("x", maxAttachmentNameRunes+1), DataB64: encodeTestFile("x")}},
			wantErr: "name is too long",
		},
		{
			name:    "unknown existing id",
			items:   []protocol.TaskAttachmentInput{{ID: "missing"}},
			wantErr: "does not exist",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, err := prepareAttachments(test.items, nil, 1000)
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("prepareAttachments() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("prepareAttachments() error = %v, want %q", err, test.wantErr)
			}
		})
	}

	prepared, err := prepareAttachments([]protocol.TaskAttachmentInput{{
		Name: "page.html", MIME: "image/png", DataB64: encodeTestFile("<html><body>hi</body></html>"),
	}}, nil, 1000)
	if err != nil {
		t.Fatalf("prepareAttachments() error = %v", err)
	}
	if prepared[0].MIME != "text/html" {
		t.Fatalf("sniffed MIME = %q, want text/html", prepared[0].MIME)
	}
	kept := map[string]protocol.TaskAttachmentData{
		"big1": {ID: "big1", Name: "one.bin", MIME: "application/octet-stream", Data: make([]byte, 9<<20)},
		"big2": {ID: "big2", Name: "two.bin", MIME: "application/octet-stream", Data: make([]byte, 9<<20)},
	}
	if _, err := prepareAttachments([]protocol.TaskAttachmentInput{{ID: "big1"}, {ID: "big2"}}, kept, 1000); err == nil ||
		!strings.Contains(err.Error(), "byte limit") {
		t.Fatalf("prepareAttachments() over total limit error = %v", err)
	}

	declared, err := prepareAttachments([]protocol.TaskAttachmentInput{{
		Name: "data.bin", MIME: "application/x-custom", DataB64: encodeTestFile("\x00\x01\x02\x03"),
	}}, nil, 1000)
	if err != nil || declared[0].MIME != "application/x-custom" {
		t.Fatalf("MIME fallback = %v, err = %v", declared, err)
	}
	if got := attachmentFilename("файл с пробелами.txt"); got != strings.Repeat("_", 16)+".txt" {
		t.Fatalf("attachmentFilename() = %q", got)
	}
}

func repeatedInputs(n int) []protocol.TaskAttachmentInput {
	out := make([]protocol.TaskAttachmentInput, n)
	for i := range out {
		out[i] = protocol.TaskAttachmentInput{
			Name:    "file" + string(rune('a'+i)) + ".txt",
			DataB64: encodeTestFile("x"),
		}
	}
	return out
}

func TestStoreTaskAttachmentsLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	first := []preparedAttachment{{
		ID: "att-1", Name: "one.txt", MIME: "text/plain", Data: []byte("first"), CreatedAt: 1000,
	}, {
		ID: "att-2", Name: "two.txt", MIME: "text/plain", Data: []byte("second"), CreatedAt: 1000,
	}}
	task, err := store.CreateWithAttachments(ctx, "/proj/alpha", "desc", protocol.TaskTypeCoding,
		"", "restrained", true, false, "", "", first, 1000)
	if err != nil {
		t.Fatalf("CreateWithAttachments() error = %v", err)
	}
	if len(task.Attachments) != 2 || task.Attachments[0].Name != "one.txt" || task.Attachments[0].Size != 5 {
		t.Fatalf("task attachments = %+v", task.Attachments)
	}
	got, err := store.Get(ctx, task.ID)
	if err != nil || len(got.Attachments) != 2 {
		t.Fatalf("Get() attachments = %+v, err = %v", got, err)
	}
	page, err := store.List(ctx, ListFilter{Status: protocol.TaskStatusNew})
	if err != nil || len(page.Tasks) != 1 || len(page.Tasks[0].Attachments) != 2 {
		t.Fatalf("List() attachments = %+v, err = %v", page.Tasks, err)
	}
	file, err := store.Attachment(ctx, "att-2")
	if err != nil || string(file.Data) != "second" || file.ID != "att-2" {
		t.Fatalf("Attachment() = %+v, err = %v", file, err)
	}

	// Editing without an attachment list keeps the stored files.
	kept, err := store.Edit(ctx, task.ID, "/proj/alpha", "desc2", protocol.TaskTypeCoding,
		"", "restrained", true, false, "", "", 2000)
	if err != nil || len(kept.Attachments) != 2 {
		t.Fatalf("Edit() attachments = %+v, err = %v", kept, err)
	}

	// Replacing keeps one file by id and adds a new one.
	replacement := []preparedAttachment{
		{ID: "att-1", Name: "one.txt", MIME: "text/plain", Data: []byte("first"), CreatedAt: 1000},
		{ID: "att-3", Name: "three.txt", MIME: "text/plain", Data: []byte("third"), CreatedAt: 3000},
	}
	updated, err := store.EditWithAttachments(ctx, task.ID, "/proj/alpha", "desc3", protocol.TaskTypeCoding,
		"", "restrained", true, false, "", "", true, replacement, 3000)
	if err != nil {
		t.Fatalf("EditWithAttachments() error = %v", err)
	}
	if len(updated.Attachments) != 2 || updated.Attachments[0].CreatedAt != 1000 || updated.Attachments[1].Name != "three.txt" {
		t.Fatalf("replaced attachments = %+v", updated.Attachments)
	}
	if _, err := store.Attachment(ctx, "att-2"); err != ErrNotFound {
		t.Fatalf("removed attachment = %v, want ErrNotFound", err)
	}

	if _, err := store.Delete(ctx, task.ID, protocol.TaskStatusNew); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := store.Attachment(ctx, "att-3"); err != ErrNotFound {
		t.Fatalf("attachment after delete = %v, want ErrNotFound", err)
	}
}

func TestManagerMaterializesAttachmentsForPrompt(t *testing.T) {
	backend := provider.NewFake(provider.TextTurn("done", provider.Usage{}))
	env := newTestEnv(t, config.TasksConfig{Enabled: false, MaxWorkers: 1}, backend)
	ctx := context.Background()

	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project:     env.root,
		Description: "read the attached note",
		Attachments: []protocol.TaskAttachmentInput{{
			Name: "note.txt", MIME: "text/plain", DataB64: encodeTestFile("secret note body"),
		}},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if len(task.Attachments) != 1 {
		t.Fatalf("Create() attachments = %+v", task.Attachments)
	}
	attachID := task.Attachments[0].ID

	if _, err := env.manager.Transition(ctx, protocol.TaskTransitionParams{ID: task.ID, Action: "start"}); err != nil {
		t.Fatalf("Transition(start) error = %v", err)
	}
	awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusDone)

	calls := backend.Calls()
	if len(calls) == 0 {
		t.Fatal("provider received no calls")
	}
	var prompt string
	for _, msg := range calls[0].Messages {
		if msg.Role == "user" && strings.Contains(msg.Content, "read the attached note") {
			prompt = msg.Content
		}
	}
	if prompt == "" {
		t.Fatalf("task prompt was not sent: %+v", calls[0].Messages)
	}
	path := filepath.Join(env.manager.attachmentRoot(), task.ID, attachID+"-note.txt")
	if !strings.Contains(prompt, path) {
		t.Fatalf("prompt = %q, want path %q", prompt, path)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "secret note body" {
		t.Fatalf("materialized file = %q, err = %v", data, err)
	}

	if err := env.manager.Delete(ctx, protocol.TaskDeleteParams{ID: task.ID}); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("materialized file survived delete: %v", err)
	}
}
