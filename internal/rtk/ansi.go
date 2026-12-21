package rtk

import (
	"regexp"
	"strings"
)

var (
	ansiCSI = regexp.MustCompile("\x1b\\[[0-9;]*[a-zA-Z]")
	ansiOSC = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
)

// stripANSI removes terminal escape codes. Colour codes carry no information
// the model can use, and a progress bar redraw costs a line each.
func stripANSI(text string) string {
	if !strings.ContainsRune(text, '\x1b') {
		return text
	}
	text = ansiOSC.ReplaceAllString(text, "")

	return ansiCSI.ReplaceAllString(text, "")
}
