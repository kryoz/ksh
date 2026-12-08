package protocol_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
)

func TestReaderFraming(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    []string
		wantErr error
	}{
		{
			name:  "splits on LF",
			input: "{\"id\":\"1\"}\n{\"id\":\"2\"}\n",
			want:  []string{`{"id":"1"}`, `{"id":"2"}`},
		},
		{
			name:  "last record without trailing LF",
			input: "{\"id\":\"1\"}\n{\"id\":\"2\"}",
			want:  []string{`{"id":"1"}`, `{"id":"2"}`},
		},
		{
			name:  "tolerates CRLF",
			input: "{\"id\":\"1\"}\r\n",
			want:  []string{`{"id":"1"}`},
		},
		{
			name:  "skips blank lines",
			input: "\n   \n{\"id\":\"1\"}\n\n",
			want:  []string{`{"id":"1"}`},
		},
		{
			name:  "keeps unicode line separators inside record",
			input: "{\"t\":\"a\u2028b\u2029c\"}\n",
			want:  []string{"{\"t\":\"a\u2028b\u2029c\"}"},
		},
		{
			name:  "keeps record with nested braces and newlines in strings",
			input: "{\"t\":\"line1\\nline2\"}\n",
			want:  []string{`{"t":"line1\nline2"}`},
		},
		{
			name:    "rejects JSON array",
			input:   "[1,2]\n",
			wantErr: protocol.ErrInvalidRecord,
		},
		{
			name:    "rejects scalar",
			input:   "true\n",
			wantErr: protocol.ErrInvalidRecord,
		},
		{
			name:    "rejects non-JSON",
			input:   "not json\n",
			wantErr: protocol.ErrInvalidRecord,
		},
		{
			name:    "rejects oversized record",
			input:   "{\"a\":\"" + strings.Repeat("x", protocol.MaxRecordBytes+1) + "\"}\n",
			wantErr: protocol.ErrRecordTooLarge,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reader := protocol.NewReader(strings.NewReader(tt.input))
			var got []string
			for {
				rec, err := reader.Read()
				if errors.Is(err, io.EOF) {
					break
				}
				if tt.wantErr != nil {
					if !errors.Is(err, tt.wantErr) {
						t.Fatalf("Read() error = %v, want %v", err, tt.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatalf("Read() error = %v", err)
				}
				got = append(got, string(rec))
			}

			if tt.wantErr != nil {
				t.Fatalf("Read() expected error %v, got records %q", tt.wantErr, got)
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Fatalf("Read() records = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReaderKeepsUnicodeSeparatorsDecodable(t *testing.T) {
	t.Parallel()

	reader := protocol.NewReader(strings.NewReader("{\"t\":\"a\u2028b\"}\n"))
	rec, err := reader.Read()
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}

	var payload struct {
		T string `json:"t"`
	}
	if err := json.Unmarshal(rec, &payload); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if payload.T != "a\u2028b" {
		t.Fatalf("t = %q, want %q", payload.T, "a\u2028b")
	}
}

func TestWriterRoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		records []any
		wantErr error
	}{
		{
			name:    "objects",
			records: []any{map[string]any{"id": "1"}, map[string]any{"id": "2"}},
		},
		{
			name:    "rejects array",
			records: []any{[]int{1, 2}},
			wantErr: protocol.ErrInvalidRecord,
		},
		{
			name:    "rejects scalar",
			records: []any{"plain text"},
			wantErr: protocol.ErrInvalidRecord,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			writer := protocol.NewWriter(&buf)
			for _, rec := range tt.records {
				err := writer.Write(rec)
				if tt.wantErr != nil {
					if !errors.Is(err, tt.wantErr) {
						t.Fatalf("Write() error = %v, want %v", err, tt.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatalf("Write() error = %v", err)
				}
			}
			if tt.wantErr != nil {
				t.Fatalf("Write() expected error %v", tt.wantErr)
			}

			out := buf.String()
			if !strings.HasSuffix(out, "\n") {
				t.Fatalf("output %q does not end with LF", out)
			}
			if strings.Count(out, "\n") != len(tt.records) {
				t.Fatalf("output %q has %d lines, want %d", out, strings.Count(out, "\n"), len(tt.records))
			}

			reader := protocol.NewReader(strings.NewReader(out))
			for range tt.records {
				rec, err := reader.Read()
				if err != nil {
					t.Fatalf("Read() error = %v", err)
				}
				if !json.Valid(rec) {
					t.Fatalf("Read() record %q is not valid JSON", rec)
				}
			}
		})
	}
}
