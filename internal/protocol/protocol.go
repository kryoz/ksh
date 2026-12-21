// Package protocol implements ksh wire framing: one JSON object per
// LF-terminated line, as used by the stdio and WebSocket transports.
package protocol

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// MaxRecordBytes bounds one record so a runaway line cannot exhaust memory.
const MaxRecordBytes = 32 << 20

var (
	// ErrRecordTooLarge is returned when a record exceeds MaxRecordBytes.
	ErrRecordTooLarge = errors.New("protocol: record exceeds limit")
	// ErrInvalidRecord is returned when a record is not a JSON object.
	ErrInvalidRecord = errors.New("protocol: record is not a JSON object")
)

// Reader decodes LF-terminated JSON records from a byte stream. Records are
// returned in arrival order; blank lines are skipped.
type Reader struct {
	scanner *bufio.Scanner
}

// Writer encodes records as LF-terminated JSON lines.
type Writer struct {
	w io.Writer
}

// NewReader returns a Reader that splits on LF only. Unicode line separators
// U+2028 and U+2029 stay inside the record: they are valid JSON string bytes.
func NewReader(r io.Reader) *Reader {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), MaxRecordBytes)
	scanner.Split(bufio.ScanLines)
	return &Reader{scanner: scanner}
}

// NewWriter returns a Writer that terminates every record with LF.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w}
}

// Read returns the next record. It returns io.EOF when the stream is spent.
func (r *Reader) Read() (json.RawMessage, error) {
	for r.scanner.Scan() {
		line := r.scanner.Bytes()
		if len(trimSpace(line)) == 0 {
			continue
		}
		if !isJSONObject(line) {
			return nil, fmt.Errorf("%w: %s", ErrInvalidRecord, preview(line))
		}
		// Scanner reuses its buffer, so the record must be copied out.
		rec := make(json.RawMessage, len(line))
		copy(rec, line)
		return rec, nil
	}
	if err := r.scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, fmt.Errorf("%w: %d bytes", ErrRecordTooLarge, MaxRecordBytes)
		}
		return nil, fmt.Errorf("reading protocol record: %w", err)
	}
	return nil, io.EOF
}

// Write encodes v as one record. Values that are not JSON objects are
// rejected, because the protocol has no record form for them.
func (w *Writer) Write(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encoding protocol record: %w", err)
	}
	if !isJSONObject(data) {
		return fmt.Errorf("%w: %s", ErrInvalidRecord, preview(data))
	}
	if len(data) > MaxRecordBytes {
		return fmt.Errorf("%w: %d bytes", ErrRecordTooLarge, len(data))
	}
	data = append(data, '\n')
	if _, err := w.w.Write(data); err != nil {
		return fmt.Errorf("writing protocol record: %w", err)
	}
	return nil
}

func isJSONObject(data []byte) bool {
	for _, b := range data {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '{':
			return true
		default:
			return false
		}
	}
	return false
}

func trimSpace(data []byte) []byte {
	start, end := 0, len(data)
	for start < end && isSpace(data[start]) {
		start++
	}
	for end > start && isSpace(data[end-1]) {
		end--
	}
	return data[start:end]
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func preview(data []byte) string {
	const limit = 120
	if len(data) > limit {
		return string(data[:limit]) + "..."
	}
	return string(data)
}
