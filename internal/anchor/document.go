package anchor

import "strings"

// Document is a file's content split into lines with the terminator that
// followed each line. Anchors see LF-normalized lines; the separators are what
// gets written back, so CRLF files and files without a trailing newline
// survive an edit byte for byte.
type Document struct {
	BOM   string
	Lines []string
	Seps  []Ending
}

// ParseDocument splits raw file bytes into lines and terminators. The last
// separator is empty when the file has no trailing newline.
func ParseDocument(raw string) *Document {
	bom, text := StripBOM(raw)
	doc := &Document{BOM: bom}

	if text == "" {
		doc.Lines = []string{""}
		doc.Seps = []Ending{""}
		return doc
	}

	for {
		cut := indexAny(text)
		if cut < 0 {
			if text != "" {
				doc.Lines = append(doc.Lines, text)
				doc.Seps = append(doc.Seps, "")
			}
			return doc
		}

		ending := Ending(text[cut])
		rest := text[cut+1:]
		if text[cut] == '\r' && strings.HasPrefix(rest, "\n") {
			ending = EndingCRLF
			rest = rest[1:]
		}

		doc.Lines = append(doc.Lines, text[:cut])
		doc.Seps = append(doc.Seps, ending)
		text = rest
	}
}

// indexAny finds the first line terminator in text.
func indexAny(text string) int {
	for index := 0; index < len(text); index++ {
		if text[index] == '\n' || text[index] == '\r' {
			return index
		}
	}
	return -1
}

// Render writes the document back to bytes, BOM and terminators included.
func (d *Document) Render() string {
	var out strings.Builder
	out.WriteString(d.BOM)
	for index, line := range d.Lines {
		out.WriteString(line)
		if index < len(d.Seps) {
			out.WriteString(string(d.Seps[index]))
		}
	}
	return out.String()
}

// Content is the LF-normalized text anchors are computed from.
func (d *Document) Content() string {
	return JoinLines(d.Lines)
}

// DominantEnding is the terminator new lines inherit.
func (d *Document) DominantEnding() Ending {
	if len(d.Seps) == 0 {
		return EndingLF
	}
	for _, sep := range d.Seps {
		if sep != "" {
			return sep
		}
	}
	return EndingLF
}

// TextLines is the payload text of an edit: the lines to write plus whether
// the payload ended with a newline. A trailing line break terminates the last
// written line instead of adding a blank one, so it is consumed here.
type TextLines struct {
	Lines  []string
	Ending bool
}

// ParseTextLines interprets an edit payload. Empty text means "delete the
// range"; a lone newline means "one blank line".
func ParseTextLines(text string) TextLines {
	if text == "" {
		return TextLines{}
	}

	ending := strings.HasSuffix(text, "\n")
	body := text
	if ending {
		body = strings.TrimSuffix(text, "\n")
	}

	return TextLines{Lines: SplitLines(body), Ending: ending}
}
