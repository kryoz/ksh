package tui

import (
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"
)

// A terminal reports a modified Enter only under a keyboard protocol that
// disambiguates keys: without one Shift+Enter is the same byte as Enter. The
// two protocols the harness asks for are the kitty keyboard protocol, where a
// key arrives as ESC [ codepoint ; modifiers u, and xterm's modifyOtherKeys
// mode 2, where it arrives as ESC [ 27 ; modifiers ; codepoint ~.
//
// bubbletea decodes neither form: the key reaches the model as an unknown CSI
// event and is dropped, so the draft gets no newline. The filter below sits in
// front of the terminal reader and rewrites the keys the chat binds to the bytes
// bubbletea already understands.
const (
	csiUEnter  = 13
	csiUEscape = 27
	csiUShift  = 1
	csiUAlt    = 2
	csiUCtrl   = 4
	csiUMaxNum = 1 << 20
)

// The kitty keyboard protocol is what makes a terminal report a modified Enter
// at all: without it Shift+Enter is the same byte as Enter. Flag 1 asks for the
// disambiguated codes only, so keys that already have a legacy byte keep it.
//
// modifyOtherKeys mode 2 is the older xterm protocol, which a terminal that
// gates the kitty request still answers: a modified key arrives as
// ESC [ 27 ; modifiers ; codepoint ~. Both requests go out, and the filter
// below decodes both forms, so a newline works wherever the terminal speaks.
const (
	kittyKeysPush = "\x1b[>1u"
	kittyKeysPop  = "\x1b[<1u"
	otherKeysPush = "\x1b[>4;2m"
	otherKeysPop  = "\x1b[>4;0m"
)

// csiUState is what a look at the head of the buffer told about a CSI-u sequence.
type csiUState uint8

const (
	// csiUNotCSIU is a byte that starts no CSI-u sequence: it goes through as it is.
	csiUNotCSIU csiUState = iota
	// csiUComplete is a whole sequence: width names its bytes.
	csiUComplete
	// csiUPartial is a sequence the buffer has not finished delivering.
	csiUPartial
)

// keyFilter is the terminal reader with the CSI-u rewrite applied. It keeps the
// *os.File methods bubbletea and its cancel reader need: dropping them would
// leave the terminal out of raw mode and the input read uncancellable.
type keyFilter struct {
	file *os.File
}

// newKeyFilter wraps the terminal the UI reads its keys from.
func newKeyFilter(file *os.File) *keyFilter {
	return &keyFilter{file: file}
}

// Read returns the keys of the terminal with the CSI-u sequences rewritten. A
// sequence a short read cut in half goes out as it arrived: the input loop of
// bubbletea keeps an unfinished sequence and completes it with the next read.
func (k *keyFilter) Read(buf []byte) (int, error) {
	n, err := k.file.Read(buf)
	if n <= 0 {
		return n, err
	}

	return rewriteCSIKeys(buf[:n]), nil
}

func (k *keyFilter) Write(buf []byte) (int, error) { return k.file.Write(buf) }

func (k *keyFilter) Close() error { return k.file.Close() }

func (k *keyFilter) Fd() uintptr { return k.file.Fd() }

func (k *keyFilter) Name() string { return k.file.Name() }

// rewriteCSIKeys rewrites the CSI-u sequences of the keys the chat binds, in
// place, and returns the size of the result. A sequence the buffer has not
// finished delivering is copied out untouched, so a key is never lost.
//
// ponytail: the table covers the keys the chat binds; a terminal in
// report-all-keys mode keeps the functional keys it encodes untranslated,
// upgrade when those keys are bound.
func rewriteCSIKeys(b []byte) int {
	written := 0
	for i := 0; i < len(b); {
		if b[i] != 0x1b {
			b[written] = b[i]
			written++
			i++

			continue
		}

		width, codepoint, mods, state := csiUSequence(b[i:])
		switch state {
		case csiUNotCSIU:
			b[written] = b[i]
			written++
			i++
		case csiUPartial:
			written += copy(b[written:], b[i:])

			return written
		case csiUComplete:
			replacement, ok := csiUKey(codepoint, mods)
			if !ok {
				replacement = b[i : i+width]
			}
			written += copy(b[written:], replacement)
			i += width
		}
	}

	return written
}

// csiUSequence reads a modified-key sequence at the head of b: its width, its
// codepoint and its modifiers, and whether the buffer holds it whole. Two
// encodings are accepted. The kitty form is ESC [ codepoint ; modifiers u,
// where the modifier field is one above the bit set of the keys held. The xterm
// modifyOtherKeys form is ESC [ 27 ; modifiers ; codepoint ~, and counts the
// modifiers the same way.
func csiUSequence(b []byte) (width, codepoint, mods int, state csiUState) {
	if len(b) < 2 {
		return 0, 0, 0, csiUPartial
	}
	if b[1] != '[' {
		return 0, 0, 0, csiUNotCSIU
	}

	params := 2
	for params < len(b) && b[params] >= 0x30 && b[params] <= 0x3f {
		params++
	}
	if params == len(b) {
		return 0, 0, 0, csiUPartial
	}

	fields := strings.Split(string(b[2:params]), ";")
	switch b[params] {
	case 'u':
		return csiUNumbered(fields, params)
	case '~':
		// The xterm form names the modifier set first, so a legacy key
		// sequence ending in ~ is not this shape and stays untouched.
		if leader, ok := fieldNumber(fields, 0); !ok || leader != csiUEscape || len(fields) < 3 {
			return 0, 0, 0, csiUNotCSIU
		}
		mods, ok := fieldNumber(fields, 1)
		if !ok {
			return 0, 0, 0, csiUNotCSIU
		}
		codepoint, ok := fieldNumber(fields, 2)
		if !ok || codepoint == 0 {
			return 0, 0, 0, csiUNotCSIU
		}

		return csiUKeyWidth(params, codepoint, mods)
	default:
		return 0, 0, 0, csiUNotCSIU
	}
}

// csiUNumbered reads the kitty layout: the codepoint first, the modifiers next.
func csiUNumbered(fields []string, params int) (width, codepoint, mods int, state csiUState) {
	codepoint, ok := fieldNumber(fields, 0)
	if !ok || codepoint == 0 {
		return 0, 0, 0, csiUNotCSIU
	}
	mods, ok = fieldNumber(fields, 1)
	if !ok {
		return 0, 0, 0, csiUNotCSIU
	}

	return csiUKeyWidth(params, codepoint, mods)
}

// csiUKeyWidth finishes a decoded key: the modifiers are stored as the bit set,
// not as the terminal's one-above number.
func csiUKeyWidth(params, codepoint, mods int) (width, codepointOut, modsOut int, state csiUState) {
	if mods > 0 {
		mods--
	}

	return params + 1, codepoint, mods, csiUComplete
}

// csiUKey is the byte sequence a decoded key takes on a legacy terminal, and
// whether the filter knows the key at all.
func csiUKey(codepoint, mods int) ([]byte, bool) {
	switch codepoint {
	case csiUEnter:
		switch {
		case mods&csiUAlt != 0:
			return []byte("\x1b\r"), true
		case mods&(csiUShift|csiUCtrl) != 0:
			return []byte("\n"), true
		}

		return []byte("\r"), true
	case 9: // tab
		switch {
		case mods&csiUShift != 0:
			return []byte("\x1b[Z"), true
		case mods == 0:
			return []byte("\t"), true
		}
	case 32: // space
		switch mods {
		case 0:
			return []byte(" "), true
		case csiUAlt:
			return []byte("\x1b "), true
		}
	case 127: // backspace
		switch mods {
		case 0:
			return []byte{0x7f}, true
		case csiUAlt:
			return []byte("\x1b\x7f"), true
		}
	case 27: // escape
		if mods == 0 {
			return []byte{0x1b}, true
		}
	case 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', 'j', 'k', 'l', 'm',
		'n', 'o', 'p', 'q', 'r', 's', 't', 'u', 'v', 'w', 'x', 'y', 'z':
		switch mods {
		case 0:
			return []byte{byte(codepoint)}, true
		case csiUAlt:
			return []byte{'\x1b', byte(codepoint)}, true
		case csiUCtrl:
			return []byte{byte(codepoint - 'a' + 1)}, true
		}
	}

	return nil, false
}

// fieldNumber is the number of a parameter field, an absent field counting as
// zero. A field that is no number makes the whole sequence unknown.
func fieldNumber(fields []string, index int) (int, bool) {
	if index >= len(fields) {
		return 0, true
	}
	if fields[index] == "" {
		return 0, index == 0
	}

	value := 0
	for i := 0; i < len(fields[index]); i++ {
		digit := fields[index][i]
		if digit < '0' || digit > '9' {
			return 0, false
		}
		value = value*10 + int(digit-'0')
		if value > csiUMaxNum {
			return 0, false
		}
	}

	return value, true
}

// keyReporter is the claim the UI holds on the terminal's keyboard protocols. A
// child program that speaks no protocol, the editor ctrl+g opens, must get the
// terminal with the claim taken back: under kitty flag 1 a Ctrl+letter key
// arrives as a CSI-u sequence, and the child reads it as garbage instead of the
// control byte it binds.
type keyReporter struct {
	out      io.Writer
	terminal bool
}

// newKeyReporter is the reporter for the writer the UI renders to. A writer that
// is no terminal gets neither request, and a reporter with no writer at all, the
// one a test model carries, writes nothing.
func newKeyReporter(out io.Writer) *keyReporter {
	file, ok := out.(*os.File)
	return keyReporting(out, ok && term.IsTerminal(file.Fd()))
}

// keyReporting is the reporter over a known terminal-ness. The terminal test is a
// parameter so a test can drive the writer without a pty.
func keyReporting(out io.Writer, terminal bool) *keyReporter {
	return &keyReporter{out: out, terminal: terminal}
}

// resume asks the terminal for the disambiguated key codes. Both protocols are
// asked for at once: a terminal honours the one it implements and ignores the
// other, so neither needs to know which one the terminal speaks.
func (k *keyReporter) resume() {
	if k == nil || !k.terminal {
		return
	}
	_, _ = io.WriteString(k.out, kittyKeysPush+otherKeysPush)
}

// pause takes the requests back, leaving the terminal as a plain one: what a
// program that sets its own key handling expects.
func (k *keyReporter) pause() {
	if k == nil || !k.terminal {
		return
	}
	_, _ = io.WriteString(k.out, kittyKeysPop+otherKeysPop)
}

// terminalInput is the reader the UI takes keys from: the terminal wrapped by
// the CSI-u filter, anything else passed through as it is.
func terminalInput(in io.Reader) io.Reader {
	file, ok := in.(*os.File)
	if !ok {
		return in
	}

	return newKeyFilter(file)
}
