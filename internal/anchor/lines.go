package anchor

import "strings"

// Ending is the line terminator a file uses. Newlines inside the model-facing
// text are always LF; the ending only matters at the byte boundary.
type Ending string

// The endings a text file can use.
const (
	EndingLF   Ending = "\n"
	EndingCRLF Ending = "\r\n"
	EndingCR   Ending = "\r"
)

// BOM is the byte order mark of UTF-8 text, kept out of the content and put
// back on write.
const BOM = "\uFEFF"

// DetectEnding reports the dominant terminator, decided by the first control
// character seen, which is what an editor shows the user.
func DetectEnding(content string) Ending {
	carriage := strings.IndexByte(content, '\r')
	newline := strings.IndexByte(content, '\n')

	switch {
	case carriage == -1 && newline == -1:
		return EndingLF
	case carriage == -1:
		return EndingLF
	case newline == -1:
		return EndingCR
	case carriage < newline:
		if content[carriage+1] == '\n' {
			return EndingCRLF
		}
		return EndingCR
	default:
		return EndingLF
	}
}

// SplitLines cuts content into lines. A trailing newline yields a final empty
// line, which is what makes "delete the last line" expressible.
func SplitLines(content string) []string {
	return strings.Split(content, "\n")
}

// JoinLines is the inverse of SplitLines for LF content.
func JoinLines(lines []string) string {
	return strings.Join(lines, "\n")
}

// StripBOM separates a leading UTF-8 byte order mark from the content.
func StripBOM(content string) (bom, text string) {
	if strings.HasPrefix(content, BOM) {
		return BOM, content[len(BOM):]
	}
	return "", content
}

// RestoreEndings rewrites LF content to the file's original ending.
func RestoreEndings(text string, ending Ending) string {
	switch ending {
	case EndingCRLF:
		return strings.ReplaceAll(text, "\n", "\r\n")
	case EndingCR:
		return strings.ReplaceAll(text, "\n", "\r")
	default:
		return text
	}
}

// Clip shortens a line for display in a message, marking that it was cut.
func Clip(line string, limit int) string {
	if len(line) <= limit {
		return line
	}
	cut := truncateBytes(line, limit)
	return cut + "..."
}

// ClipDefault clips to the protocol's display limit.
func ClipDefault(line string) string {
	return Clip(line, ClipBytes)
}
