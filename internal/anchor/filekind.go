package anchor

import (
	"fmt"
	"os"
	"strings"
)

// KindError reports a path the text tools refuse to open. The code is part of
// the protocol: models branch on it.
type KindError struct {
	Code    string
	Message string
}

func (e *KindError) Error() string {
	return "[" + e.Code + "] " + e.Message
}

// protocolError builds a refusal whose text is model-facing: the code is a
// stable token the model branches on, and the sentence keeps the punctuation
// that makes it readable on its own.
func protocolError(code, format string, args ...any) error {
	return &KindError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// utf16BOMs and utf32BOMs are the byte order marks of encodings the tools do
// not decode; they are reported as binary, not silently mangled.
var (
	utf32LEBOM = []byte{0xFF, 0xFE, 0x00, 0x00}
	utf32BEBOM = []byte{0x00, 0x00, 0xFE, 0xFF}
	utf16LEBOM = []byte{0xFF, 0xFE}
	utf16BEBOM = []byte{0xFE, 0xFF}
)

// Classify decides whether a file is editable text, from its size and the
// first SniffBytes of content. A nil result means the file is text.
func Classify(path string, size int64, head []byte) error {
	if size > MaxFileBytes {
		return &KindError{
			Code:    "E_FILE_TOO_LARGE",
			Message: fmt.Sprintf("File %s is %d bytes, which exceeds the %d byte limit. Use bash for very large files.", path, size, MaxFileBytes),
		}
	}

	switch {
	case hasPrefix(head, utf32LEBOM), hasPrefix(head, utf32BEBOM):
		return &KindError{Code: "E_NOT_TEXT", Message: fmt.Sprintf("Path %s is UTF-32 encoded text, which the tools do not decode. Convert it with iconv first.", path)}
	case hasPrefix(head, utf16LEBOM), hasPrefix(head, utf16BEBOM):
		return &KindError{Code: "E_NOT_TEXT", Message: fmt.Sprintf("Path %s is UTF-16 encoded text, which the tools do not decode. Convert it with iconv first.", path)}
	}

	if mime := ImageMIME(head); mime != "" {
		return &KindError{Code: "E_NOT_TEXT", Message: fmt.Sprintf("Path %s is an image file (%s); it has no text lines to anchor.", path, mime)}
	}

	if strings.IndexByte(string(head), 0) >= 0 {
		return &KindError{Code: "E_NOT_TEXT", Message: fmt.Sprintf("Path %s contains NUL bytes and is binary.", path)}
	}

	return nil
}

// ImageMIME names the raster format of a file from its magic bytes, or "" when
// the bytes are not a recognized image. Detection is by content, never by
// extension: an image saved as .txt is still an image.
func ImageMIME(head []byte) string {
	switch {
	case hasPrefix(head, []byte("BM")):
		return "image/bmp"
	case hasPrefix(head, []byte("GIF8")):
		return "image/gif"
	case hasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case hasPrefix(head, []byte{0x89, 'P', 'N', 'G'}):
		return "image/png"
	case len(head) >= 12 && hasPrefix(head, []byte("RIFF")) && string(head[8:12]) == "WEBP":
		return "image/webp"
	default:
		return ""
	}
}

func hasPrefix(data, prefix []byte) bool {
	return len(data) >= len(prefix) && string(data[:len(prefix)]) == string(prefix)
}

// ReadText loads a file as editable text, applying the size, encoding and
// binary gates.
func ReadText(path string) (string, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", nil, &KindError{Code: "E_NOT_FOUND", Message: fmt.Sprintf("Path %s does not exist. Nothing was read.", path)}
	}
	if info.IsDir() {
		return "", nil, &KindError{Code: "E_NOT_TEXT", Message: fmt.Sprintf("Path %s is a directory; pass a file path, or list the directory.", path)}
	}
	if !info.Mode().IsRegular() {
		return "", nil, &KindError{Code: "E_NOT_TEXT", Message: fmt.Sprintf("Path %s is not a regular file.", path)}
	}

	file, err := os.Open(path)
	if err != nil {
		return "", nil, &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Opening %s: %v", path, err)}
	}
	defer func() { _ = file.Close() }()

	head := make([]byte, SniffBytes)
	read, err := file.Read(head)
	if err != nil && read == 0 {
		head = head[:0]
	} else {
		head = head[:read]
	}

	if err := Classify(path, info.Size(), head); err != nil {
		return "", nil, err
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return "", nil, &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Reading %s: %v", path, err)}
	}

	return string(content), info, nil
}
