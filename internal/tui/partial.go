package tui

import (
	"strings"
	"unicode/utf16"
)

// Tolerant decoding of the arguments of a call the model is still writing. The
// arguments arrive as fragments of one JSON object, so a card reads its prefix
// by what has landed: the keys that are complete, and a string value that is
// still arriving. pi hands its presenters the same shape.

// jsonScanner walks a JSON document one byte at a time, and stops where the
// text ends rather than failing: a prefix is not a document.
type jsonScanner struct {
	src string
	i   int
}

func (p *jsonScanner) peek() byte {
	if p.i >= len(p.src) {
		return 0
	}
	return p.src[p.i]
}

func (p *jsonScanner) take(c byte) bool {
	if p.peek() != c {
		return false
	}
	p.i++

	return true
}

func (p *jsonScanner) skipSpace() {
	for p.i < len(p.src) && isJSONSpace(p.src[p.i]) {
		p.i++
	}
}

// scanValue reads one value of the object. A string returns its decoded text;
// any other value returns nil, because a card names only string arguments. The
// boolean says whether the value ended before the text ran out.
func (p *jsonScanner) scanValue() (any, bool) {
	switch c := p.peek(); c {
	case '"':
		p.i++
		text, complete := p.scanString()
		return text, complete
	case '{', '[':
		p.i++
		return nil, p.skipContainer(c)
	case 0:
		return nil, false
	default:
		return nil, p.skipLiteral()
	}
}

// scanString decodes the body of a string literal whose opening quote is spent.
func (p *jsonScanner) scanString() (string, bool) {
	var out strings.Builder
	for p.i < len(p.src) {
		c := p.src[p.i]
		if c == '"' {
			p.i++
			return out.String(), true
		}
		if c != '\\' {
			out.WriteByte(c)
			p.i++
			continue
		}
		if p.i+1 >= len(p.src) {
			break
		}

		switch escape := p.src[p.i+1]; escape {
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'r':
			out.WriteByte('\r')
		case 'b':
			out.WriteByte('\b')
		case 'f':
			out.WriteByte('\f')
		case '"', '\\', '/':
			out.WriteByte(escape)
		case 'u':
			decoded, width, ok := p.scanEscape(p.i)
			if !ok {
				return out.String(), false
			}
			out.WriteRune(decoded)
			p.i += width
			continue
		default:
			return out.String(), false
		}
		p.i += 2
	}
	p.i = len(p.src)

	return out.String(), false
}

// scanEscape decodes the \u escape at `at` and returns the rune and the bytes it
// spent. A high surrogate pulls its low half along, so a pair that has fully
// arrived becomes one rune.
func (p *jsonScanner) scanEscape(at int) (rune, int, bool) {
	high, ok := decodeHex(p.src[at+2:])
	if !ok {
		return 0, 0, false
	}
	if isHighSurrogate(high) && at+12 <= len(p.src) && p.src[at+6] == '\\' && p.src[at+7] == 'u' {
		if low, ok := decodeHex(p.src[at+8:]); ok && utf16.IsSurrogate(rune(low)) {
			return utf16.DecodeRune(rune(high), rune(low)), 12, true
		}
	}

	return rune(high), 6, true
}

// skipLiteral walks past a number, true, false or null.
func (p *jsonScanner) skipLiteral() bool {
	for p.i < len(p.src) && !isJSONSpace(p.src[p.i]) && p.src[p.i] != ',' && p.src[p.i] != '}' && p.src[p.i] != ']' {
		p.i++
	}

	return p.i < len(p.src)
}

// skipContainer walks past an object or an array, honoring nested strings.
func (p *jsonScanner) skipContainer(open byte) bool {
	close := byte('}')
	if open == '[' {
		close = ']'
	}
	depth := 1
	for p.i < len(p.src) && depth > 0 {
		switch c := p.src[p.i]; c {
		case '"':
			p.i++
			p.scanString()
			continue
		case open:
			depth++
		case close:
			depth--
		}
		p.i++
	}

	return depth == 0
}

// partialArgs decodes a prefix of a JSON object into its string fields. A field
// whose value is cut off mid-stream keeps the text decoded so far, which is what
// makes a card grow. Only string values are read: they are what a card shows.
func partialArgs(text string) map[string]any {
	p := &jsonScanner{src: text}
	p.skipSpace()
	if !p.take('{') {
		return nil
	}
	p.skipSpace()
	if p.peek() == '}' {
		return map[string]any{}
	}

	out := make(map[string]any)
	for {
		p.skipSpace()
		if !p.take('"') {
			return out
		}
		key, complete := p.scanString()
		if !complete || key == "" {
			return out
		}

		p.skipSpace()
		if !p.take(':') {
			return out
		}
		p.skipSpace()

		value, complete := p.scanValue()
		if value != nil {
			out[key] = value
		}
		if !complete {
			return out
		}

		p.skipSpace()
		if p.peek() != ',' {
			return out
		}
		p.i++
	}
}

func isJSONSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r':
		return true
	default:
		return false
	}
}

func isHighSurrogate(code int) bool {
	return code >= 0xd800 && code <= 0xdbff
}

// decodeHex reads the four hex digits of a \u escape.
func decodeHex(text string) (int, bool) {
	if len(text) < 4 {
		return 0, false
	}
	value := 0
	for _, c := range []byte(text[:4]) {
		digit, ok := hexDigit(c)
		if !ok {
			return 0, false
		}
		value = value*16 + digit
	}

	return value, true
}

func hexDigit(c byte) (int, bool) {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0'), true
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10, true
	default:
		return 0, false
	}
}
