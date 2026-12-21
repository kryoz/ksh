package tools_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/tools"
)

// pngBytes is a file whose magic bytes say PNG; the payload after the header is
// never decoded, only shipped.
var pngBytes = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 'd', 'a', 't', 'a'}

func TestReadImage(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "shot.png"), pngBytes, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	tests := []struct {
		name    string
		vision  func() bool
		wantErr bool
		want    string
		wantImg bool
	}{
		{
			name:    "vision model gets the attachment",
			vision:  func() bool { return true },
			want:    "Attached image shot.png (image/png,",
			wantImg: true,
		},
		{
			name:    "no capability reader keeps the text refusal",
			vision:  nil,
			want:    "image file",
			wantErr: true,
		},
		{
			name:    "capability off keeps the text refusal",
			vision:  func() bool { return false },
			want:    "no text lines to anchor",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			read := tools.NewRead(root, anchor.NewRegistry())
			if tt.vision != nil {
				read = read.WithVision(tt.vision)
			}

			result, err := read.Execute(context.Background(), json.RawMessage(`{"path":"shot.png"}`), nil)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if result.IsError != tt.wantErr {
				t.Fatalf("IsError = %v, want %v (content %q)", result.IsError, tt.wantErr, result.Content)
			}
			if !strings.Contains(result.Content, tt.want) {
				t.Fatalf("content = %q, want it to contain %q", result.Content, tt.want)
			}

			if len(result.Images) == 0 != !tt.wantImg {
				t.Fatalf("images = %v, want attachments: %v", result.Images, tt.wantImg)
			}
			if !tt.wantImg {
				return
			}

			image := result.Images[0]
			if image.MIME != "image/png" || image.Filename != "shot.png" {
				t.Fatalf("image = %+v, want image/png named shot.png", image)
			}
			raw, decodeErr := base64.StdEncoding.DecodeString(image.DataB64)
			if decodeErr != nil {
				t.Fatalf("DecodeString() error = %v", decodeErr)
			}
			if string(raw) != string(pngBytes) {
				t.Fatalf("payload = %v, want the file bytes", raw)
			}
		})
	}
}

func TestReadImageTooLarge(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	oversized := append(append([]byte{}, pngBytes...), make([]byte, 5<<20)...)
	if err := os.WriteFile(filepath.Join(root, "big.png"), oversized, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	read := tools.NewRead(root, anchor.NewRegistry()).WithVision(func() bool { return true })
	result, err := read.Execute(context.Background(), json.RawMessage(`{"path":"big.png"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "E_IMAGE_TOO_LARGE") {
		t.Fatalf("result = %+v, want an E_IMAGE_TOO_LARGE refusal", result)
	}
	if len(result.Images) != 0 {
		t.Fatalf("images = %v, want none", result.Images)
	}
}
