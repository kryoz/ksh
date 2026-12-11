package tui

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestRewriteCSIKeys(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain text passes through", in: "hello", want: "hello"},
		{name: "legacy enter passes through", in: "\r", want: "\r"},
		{name: "legacy arrow passes through", in: "\x1b[A", want: "\x1b[A"},
		{name: "legacy alt+enter passes through", in: "\x1b\r", want: "\x1b\r"},
		{name: "plain enter submits", in: "\x1b[13u", want: "\r"},
		{name: "plain enter with a modifiers field submits", in: "\x1b[13;1u", want: "\r"},
		{name: "shift+enter becomes a newline", in: "\x1b[13;2u", want: "\n"},
		{name: "ctrl+enter becomes a newline", in: "\x1b[13;5u", want: "\n"},
		{name: "shift+ctrl+enter becomes a newline", in: "\x1b[13;6u", want: "\n"},
		{name: "alt+enter stays alt+enter", in: "\x1b[13;3u", want: "\x1b\r"},
		{name: "shift+tab cycles back", in: "\x1b[9;2u", want: "\x1b[Z"},
		{name: "plain tab completes", in: "\x1b[9u", want: "\t"},
		{name: "ctrl+g opens the editor", in: "\x1b[103;5u", want: "\a"},
		{name: "alt+letter is the escaped rune", in: "\x1b[106;3u", want: "\x1bj"},
		{name: "plain letter passes through", in: "\x1b[97u", want: "a"},
		{name: "shift+letter is left alone", in: "\x1b[65;2u", want: "\x1b[65;2u"},
		{name: "escape is escape", in: "\x1b[27u", want: "\x1b"},
		{name: "functional key is left alone", in: "\x1b[57342u", want: "\x1b[57342u"},
		{name: "tab with alt is left alone", in: "\x1b[9;3u", want: "\x1b[9;3u"},
		{name: "known key with a subparameter is left alone", in: "\x1b[13:2u", want: "\x1b[13:2u"},
		{name: "known key with a modifier subparameter is left alone", in: "\x1b[13;2:3u", want: "\x1b[13;2:3u"},
		{name: "known key with an empty modifier is left alone", in: "\x1b[13;u", want: "\x1b[13;u"},
		{name: "modifyOtherKeys shift+enter becomes a newline", in: "\x1b[27;2;13~", want: "\n"},
		{name: "modifyOtherKeys ctrl+enter becomes a newline", in: "\x1b[27;5;13~", want: "\n"},
		{name: "modifyOtherKeys alt+enter stays alt+enter", in: "\x1b[27;3;13~", want: "\x1b\r"},
		{name: "modifyOtherKeys plain enter submits", in: "\x1b[27;1;13~", want: "\r"},
		{name: "modifyOtherKeys ctrl+g opens the editor", in: "\x1b[27;5;103~", want: "\a"},
		{name: "legacy function key ending in tilde is left alone", in: "\x1b[15~", want: "\x1b[15~"},
		{name: "legacy delete key is left alone", in: "\x1b[3~", want: "\x1b[3~"},
		{name: "legacy two-field tilde sequence is left alone", in: "\x1b[27;2~", want: "\x1b[27;2~"},
		{name: "bracketed paste marker is left alone", in: "\x1b[200~", want: "\x1b[200~"},
		{name: "unknown sequence passes through", in: "\x1b[1;2P", want: "\x1b[1;2P"},
		{name: "keys around a sequence keep their order", in: "a\x1b[13;2ub", want: "a\nb"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			buf := []byte(tc.in)
			written := rewriteCSIKeys(buf)
			if got := string(buf[:written]); got != tc.want {
				t.Errorf("rewriteCSIKeys(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestRewriteCSIKeysKeepsAPartialSequence pins the head of a sequence a short
// read delivered: it goes out untouched, and bubbletea completes it.
func TestRewriteCSIKeysKeepsAPartialSequence(t *testing.T) {
	t.Parallel()

	for _, in := range []string{"\x1b", "\x1b[", "\x1b[13", "\x1b[13;2"} {
		buf := []byte(in)
		written := rewriteCSIKeys(buf)
		if got := string(buf[:written]); got != in {
			t.Errorf("rewriteCSIKeys(%q) = %q, want it untouched", in, got)
		}
	}

	buf := []byte("a\x1b[13;")
	written := rewriteCSIKeys(buf)
	if got := string(buf[:written]); got != "a\x1b[13;" {
		t.Errorf("rewriteCSIKeys = %q, want %q", got, "a\x1b[13;")
	}
}

// TestKeyFilterReadsTheTerminal feeds keys through the filter over a pipe, the
// way a terminal delivers them, and checks what the input loop is handed.
func TestKeyFilterReadsTheTerminal(t *testing.T) {
	t.Parallel()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("opening a pipe: %v", err)
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()

	filter := newKeyFilter(reader)
	buf := make([]byte, 256)

	if _, err := writer.WriteString("a\x1b[13;2u"); err != nil {
		t.Fatalf("writing keys: %v", err)
	}

	n, err := filter.Read(buf)
	if err != nil {
		t.Fatalf("reading keys: %v", err)
	}
	if got := string(buf[:n]); got != "a\n" {
		t.Fatalf("read %q, want %q", got, "a\n")
	}
}

func TestTerminalInputPassesThroughANonTerminal(t *testing.T) {
	t.Parallel()

	in := strings.NewReader("x")
	if got := terminalInput(in); got != io.Reader(in) {
		t.Fatalf("terminalInput on a non-terminal returned %T, want the reader itself", got)
	}
}

// TestKeyReporterStaysQuietOnANonTerminal pins that a writer which is no
// terminal gets neither the request for the key protocols nor their release.
func TestKeyReporterStaysQuietOnANonTerminal(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	reporter := newKeyReporter(&out)
	reporter.resume()
	reporter.pause()
	if out.Len() != 0 {
		t.Fatalf("wrote %q to a non-terminal, want nothing", out.String())
	}
}

// TestKeyReporterAsksBothProtocols pins that the terminal is asked for the kitty
// codes and for xterm's modifyOtherKeys at once: a terminal that gates one request
// still answers the other, which is what makes shift+enter work in a terminal that
// implements only the older protocol.
func TestKeyReporterAsksBothProtocols(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	reporter := keyReporting(&out, true)
	reporter.resume()
	reporter.pause()
	written := out.String()
	for _, want := range []string{kittyKeysPush, otherKeysPush, kittyKeysPop, otherKeysPop} {
		if !strings.Contains(written, want) {
			t.Fatalf("wrote %q, want it to contain %q", written, want)
		}
	}
}

// TestKeyReporterReleasesForTheChild pins the order the editor run needs: the
// release goes out before the child starts and the request returns after it, so
// the child never sees a key in a protocol it did not ask for.
func TestKeyReporterReleasesForTheChild(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	reporter := keyReporting(&out, true)
	reporter.pause()
	reporter.resume()
	written := out.String()
	if strings.Index(written, kittyKeysPop) > strings.Index(written, kittyKeysPush) {
		t.Fatalf("wrote %q, want the release before the request", written)
	}
}
