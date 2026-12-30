// Package anchor implements content-addressed line anchors: every line of a
// file gets a five-letter handle derived from its canonical text, unique
// within the file, stable while the content is unchanged.
//
// The protocol is a Go port of the pi-hashline-edit-pro anchor scheme: a line
// is canonicalized, hashed with XXH32, mapped into an anchor space, and
// collisions inside one file are resolved by linear probing. Anchors carry no
// content, so a handle that no longer resolves means the file changed: the
// edit is refused, never fuzzy-matched.
package anchor

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// Protocol limits, ported from the reference implementation.
const (
	// AnchorLen is the number of letters in one anchor.
	AnchorLen = 5

	// Sep separates an anchor from its line content in served rows.
	Sep = "│"

	// NumSep separates the line number column from the anchor in served rows.
	NumSep = ":"

	// MaxHashSourceBytes bounds the part of a line that feeds the hash, so a
	// megabyte line costs the same as a short one.
	MaxHashSourceBytes = 500

	// MaxFileBytes is the largest file the tools open at all.
	MaxFileBytes = 100 << 20

	// SniffBytes is the prefix inspected for binary and image detection.
	SniffBytes = 8192

	// MaxGrepLineBytes clips a matched line in search output.
	MaxGrepLineBytes = 500

	// ClipBytes clips a line echoed in an error message.
	ClipBytes = 200

	// MaxRangeStaleLines caps the rows shown for a stale range.
	MaxRangeStaleLines = 100

	// MaxStaleMatches caps the relocated rows shown for one stale anchor;
	// more matches cannot tell which line the anchor meant.
	MaxStaleMatches = 3
)

// Space is the anchor index space: every index maps to one five-letter word,
// so the space is 26^5 and the mapping needs no lookup table.
const Space = 26 * 26 * 26 * 26 * 26

// probeStride steps the collision search. It must be coprime with Space
// (2^5 * 13^5) to cover the whole space; 1000003 is prime and neither 2 nor 13.
const probeStride = 1000003

// baseIdxShift aligns the hash with the space: XXH32 >> 14 lands in [0, 2^18),
// well inside Space, which keeps most anchors away from probing.
const baseIdxShift = 14

// AnchorAt maps an index in [0, Space) to its five-letter anchor. The mapping
// is the base-26 expansion of the index, a bijection onto the letter words.
func AnchorAt(index int) string {
	var letters [AnchorLen]byte
	for position := AnchorLen - 1; position >= 0; position-- {
		letters[position] = byte('a' + index%26)
		index /= 26
	}
	return string(letters[:])
}

// IndexOfAnchor is the inverse of AnchorAt, used to validate shape.
func IndexOfAnchor(anchor string) (int, bool) {
	if len(anchor) != AnchorLen {
		return 0, false
	}
	index := 0
	for position := 0; position < AnchorLen; position++ {
		letter := anchor[position]
		if letter < 'a' || letter > 'z' {
			return 0, false
		}
		index = index*26 + int(letter-'a')
	}
	return index, true
}

// Row is the one definition of a served row: the line number, the number
// separator, the anchor, the separator, the content. Every tool that shows a
// line renders it here, so the number column stays the same across read, grep
// and an edit echo.
func Row(line int, anchor, content string) string {
	return RowNumbered(line, NumSep, anchor, content)
}

// RowNumbered renders a served row with a chosen number separator: ":" for a
// row shown as a match, "-" for a search context row.
func RowNumbered(line int, numberSep, anchor, content string) string {
	return strconv.Itoa(line) + numberSep + anchor + Sep + content
}

// AnchorOf returns the anchor a served row carries, tolerating the ways a model
// echoes it back: a leading diff marker, the line number column, the content.
func AnchorOf(row string) (string, bool) {
	anchor, _, ok := parseRow(row)
	return anchor, ok
}

// RowContent strips the gutter of a served row and returns the line content it
// carries, so a row echoed back into an edit loses its gutter.
func RowContent(row string) (string, bool) {
	_, gutter, ok := parseRow(row)
	if !ok {
		return "", false
	}

	return row[gutter:], true
}

// parseRow splits a served row into its anchor and the length of the gutter in
// front of the line content. A row without a gutter is not a served row.
func parseRow(row string) (anchor string, gutter int, ok bool) {
	body := row

	// A diff row puts a marker in front of the number column.
	if len(body) > 0 && (body[0] == '+' || body[0] == '-') {
		body = body[1:]
		gutter++
	}

	// The number column is digits and one separator. A row that carries no
	// number is the bare anchor form, which a model may also send back.
	if digits := leadingDigits(body); digits > 0 {
		rest := body[digits:]
		if len(rest) == 0 || (rest[0] != ':' && rest[0] != '-') {
			return "", 0, false
		}
		body = rest[1:]
		gutter += digits + 1
	}

	if len(body) < AnchorLen {
		return "", 0, false
	}
	candidate := body[:AnchorLen]
	if _, valid := IndexOfAnchor(candidate); !valid {
		return "", 0, false
	}
	// A row is the anchor alone, or the anchor followed by the separator and
	// the content: a reference a model sends may be the bare numbered anchor.
	rest := body[AnchorLen:]
	if len(rest) > 0 && !strings.HasPrefix(rest, Sep) {
		return "", 0, false
	}
	gutter += AnchorLen
	if len(rest) > 0 {
		gutter += len(Sep)
	}

	return candidate, gutter, true
}

// leadingDigits counts the ASCII digits at the front of s.
func leadingDigits(s string) int {
	count := 0
	for count < len(s) && s[count] >= '0' && s[count] <= '9' {
		count++
	}

	return count
}

// Canon reduces a line to the bytes that feed its hash: carriage returns go
// away, trailing whitespace goes away, and the result is cut at
// MaxHashSourceBytes without splitting a rune.
func Canon(line string) string {
	if strings.ContainsRune(line, '\r') {
		line = strings.ReplaceAll(line, "\r", "")
	}
	line = strings.TrimRight(line, " \t\n\v\f\r")
	return truncateBytes(line, MaxHashSourceBytes)
}

// truncateBytes cuts s to at most n whole bytes, dropping a partial rune at
// the cut so the result stays valid UTF-8.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// LineChecksum fingerprints one line's hashed source. It is the token stored
// for a served anchor: an edit is allowed only where the token still matches.
func LineChecksum(line string) string {
	return shortHash(HashSource(line))
}

// HashSource is the canonical text of a line, the exact input to its hash.
func HashSource(line string) string {
	return Canon(line)
}

// ContentChecksum fingerprints whole file content.
func ContentChecksum(content string) string {
	return shortHash(content)
}

// shortHash is a stable 16-hex-character fingerprint. SHA-256 is used because
// the value is persisted in the registry and must survive a process restart.
func shortHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}
