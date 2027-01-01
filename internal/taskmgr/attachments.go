package taskmgr

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/kryoz/ksh/internal/protocol"
)

const (
	maxTaskAttachments     = 10
	maxTaskAttachmentBytes = 8 << 20
	maxTaskAttachmentsSize = 16 << 20
	maxAttachmentNameRunes = 200
)

// preparedAttachment is a validated file ready to be written in one transaction.
type preparedAttachment struct {
	ID        string
	Name      string
	MIME      string
	Data      []byte
	CreatedAt int64
}

func (a preparedAttachment) meta() protocol.TaskAttachment {
	return protocol.TaskAttachment{
		ID:        a.ID,
		Name:      a.Name,
		MIME:      a.MIME,
		Size:      int64(len(a.Data)),
		CreatedAt: a.CreatedAt,
	}
}

// prepareAttachments validates the boundary payload of task_create and
// task_edit. Existing entries are identified by id and carry no new bytes.
func prepareAttachments(items []protocol.TaskAttachmentInput,
	existing map[string]protocol.TaskAttachmentData, now int64) ([]preparedAttachment, error) {
	if len(items) > maxTaskAttachments {
		return nil, fmt.Errorf("too many attachments: at most %d", maxTaskAttachments)
	}
	out := make([]preparedAttachment, 0, len(items))
	seen := make(map[string]bool, len(items))
	total := 0
	for _, item := range items {
		var prepared preparedAttachment
		if item.ID != "" && item.DataB64 == "" {
			data, ok := existing[item.ID]
			if !ok {
				return nil, fmt.Errorf("attachment %s does not exist", item.ID)
			}
			prepared = preparedAttachment{
				ID:        data.ID,
				Name:      data.Name,
				MIME:      data.MIME,
				Data:      data.Data,
				CreatedAt: data.CreatedAt,
			}
		} else {
			name, err := cleanAttachmentName(item.Name)
			if err != nil {
				return nil, err
			}
			raw, err := base64.StdEncoding.DecodeString(item.DataB64)
			if err != nil {
				return nil, fmt.Errorf("attachment %s is not base64: %w", name, err)
			}
			if len(raw) == 0 {
				return nil, fmt.Errorf("attachment %s is empty", name)
			}
			if len(raw) > maxTaskAttachmentBytes {
				return nil, fmt.Errorf("attachment %s is %d bytes, over the %d byte limit",
					name, len(raw), maxTaskAttachmentBytes)
			}
			id, err := newID()
			if err != nil {
				return nil, err
			}
			prepared = preparedAttachment{
				ID:        id,
				Name:      name,
				MIME:      cleanAttachmentMIME(item.MIME, raw),
				Data:      raw,
				CreatedAt: now,
			}
		}
		key := strings.ToLower(prepared.Name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate attachment name %q", prepared.Name)
		}
		seen[key] = true
		total += len(prepared.Data)
		if total > maxTaskAttachmentsSize {
			return nil, fmt.Errorf("attachments total %d bytes, over the %d byte limit",
				total, maxTaskAttachmentsSize)
		}
		out = append(out, prepared)
	}
	return out, nil
}

func cleanAttachmentName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("attachment name is required")
	}
	if len([]rune(name)) > maxAttachmentNameRunes {
		return "", fmt.Errorf("attachment name is too long")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '/' || r == '\\' {
			return "", fmt.Errorf("attachment name %q contains an unsafe character", name)
		}
	}
	return name, nil
}

func cleanAttachmentMIME(raw string, data []byte) string {
	// Sniffed bytes win over the client's claim: a payload named image/png with
	// HTML bytes must not be served as an image.
	if detected := http.DetectContentType(data); detected != "" {
		if i := strings.IndexByte(detected, ';'); i >= 0 {
			detected = strings.TrimSpace(detected[:i])
		}
		if detected != "application/octet-stream" && safeMIME(detected) {
			return detected
		}
	}
	mime := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.IndexByte(mime, ';'); i >= 0 {
		mime = strings.TrimSpace(mime[:i])
	}
	if safeMIME(mime) {
		return mime
	}
	return "application/octet-stream"
}

func safeMIME(mime string) bool {
	parts := strings.Split(mime, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	for _, part := range parts {
		for _, r := range part {
			if !mimeCharOK(r) {
				return false
			}
		}
	}
	return true
}

func mimeCharOK(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$&^_.+-", r)
}

// attachmentFilename turns an attachment name into a safe basename for the
// directory of files materialized for a running task.
func attachmentFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("._-", r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if out == "" {
		return "file"
	}
	return out
}

func encodeAttachmentMeta(items []protocol.TaskAttachment) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return "", fmt.Errorf("encoding attachment metadata: %w", err)
	}
	return string(raw), nil
}

func decodeAttachmentMeta(raw string) ([]protocol.TaskAttachment, error) {
	if raw == "" || raw == "[]" {
		return nil, nil
	}
	var items []protocol.TaskAttachment
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, fmt.Errorf("decoding attachment metadata: %w", err)
	}
	return items, nil
}
