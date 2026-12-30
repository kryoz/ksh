package lsp

import (
	"fmt"
	"strings"
	"time"
)

// LSP wire types. Only the fields the harness reads are declared; unknown
// fields are dropped by encoding/json.

// Position is a zero-based UTF-16 offset inside a line.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range is a half-open span between two positions.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Location is a range inside a document.
type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// Diagnostic is one problem reported for a document.
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity,omitempty"`
	Source   string `json:"source,omitempty"`
	Code     any    `json:"code,omitempty"`
	Message  string `json:"message"`
}

// SeverityName is the model-facing severity word: error, warning, info, hint.
// LSP numbers start at 1 for Error; 0 means the server omitted the field.
func (d Diagnostic) SeverityName() string {
	switch d.Severity {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "info"
	case 4:
		return "hint"
	default:
		return "error"
	}
}

// CodeString renders the diagnostic code, which LSP allows to be a number, a
// string, or absent.
func (d Diagnostic) CodeString() string {
	switch code := d.Code.(type) {
	case string:
		return code
	case float64:
		return strings.TrimSuffix(fmt.Sprint(code), ".0")
	default:
		return ""
	}
}

// FileDiagnostics is what the harness remembers about one file.
type FileDiagnostics struct {
	// Path is project-relative, the form the model addresses files by.
	Path string
	// Version is the document version the report belongs to.
	Version int
	// CheckedAt is when the server last published for this file.
	CheckedAt time.Time
	// Items are the diagnostics, in server order.
	Items []Diagnostic
}

// Clean reports a finished check that found nothing. A nil report means the
// file was never checked, which is not the same claim.
func (f *FileDiagnostics) Clean() bool {
	return f != nil && len(f.Items) == 0
}

// versionedTextDocumentIdentifier names a document with its version.
type versionedTextDocumentIdentifier struct {
	URI     string `json:"uri"`
	Version int    `json:"version"`
}

// textDocumentItem is the payload of didOpen: the server takes the whole text.
type textDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

// didOpenParams is the argument of textDocument/didOpen.
type didOpenParams struct {
	TextDocument textDocumentItem `json:"textDocument"`
}

// didChangeParams is the argument of textDocument/didChange. The change is
// full: the harness replaces the whole document, never a range.
type didChangeParams struct {
	TextDocument   versionedTextDocumentIdentifier `json:"textDocument"`
	ContentChanges []struct {
		Text string `json:"text"`
	} `json:"contentChanges"`
}

// publishDiagnosticsParams is the payload of the diagnostics notification.
type publishDiagnosticsParams struct {
	URI         string       `json:"uri"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// initializeParams is the argument of the initialize request. The shape is
// checked by real servers, which refuse the handshake on a mismatch.
type initializeParams struct {
	ProcessID    int        `json:"processId"`
	ClientInfo   clientInfo `json:"clientInfo"`
	RootURI      string     `json:"rootUri"`
	Capabilities struct {
		Workspace struct {
			ApplyEdit bool `json:"applyEdit"`
		} `json:"workspace"`
		TextDocument struct {
			PublishDiagnostics struct {
				RelatedInformation bool `json:"relatedInformation"`
				VersionSupport     bool `json:"versionSupport"`
			} `json:"publishDiagnostics"`
		} `json:"textDocument"`
		Window struct {
			WorkDoneProgress bool `json:"workDoneProgress"`
		} `json:"window"`
	} `json:"capabilities"`
}

// clientInfo identifies the client to the server.
type clientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// initializeResult carries the server capabilities. Only the fields the
// harness branches on are decoded.
type initializeResult struct {
	Capabilities struct {
		DiagnosticProvider bool `json:"diagnosticProvider"`
	} `json:"capabilities"`
}

// clientCapabilities builds the initialize argument for one workspace root.
func clientCapabilities(rootURI string, processID int) initializeParams {
	params := initializeParams{
		ProcessID:  processID,
		ClientInfo: clientInfo{Name: "ksh"},
		RootURI:    rootURI,
	}
	params.Capabilities.Workspace.ApplyEdit = false
	params.Capabilities.TextDocument.PublishDiagnostics.RelatedInformation = true
	params.Capabilities.TextDocument.PublishDiagnostics.VersionSupport = true
	params.Capabilities.Window.WorkDoneProgress = false

	return params
}

// uriFromPath converts an absolute file path into a file: URI. Percent
// encoding is applied by the caller only for the characters LSP requires it
// for, which keeps URIs readable in logs.
func uriFromPath(path string) string {
	return "file://" + escapeURI(path)
}

// pathFromURI converts a file: URI back into a path.
func pathFromURI(uri string) string {
	path, ok := strings.CutPrefix(uri, "file://")
	if !ok {
		return uri
	}

	return unescapeURI(path)
}

// escapeURI percent-encodes the characters that break a URI.
func escapeURI(path string) string {
	var out strings.Builder
	for index := 0; index < len(path); index++ {
		switch char := path[index]; char {
		case ' ', '#', '?', '%', '[', ']', '"', '<', '>', '^', '{', '}', '|', '\\':
			fmt.Fprintf(&out, "%%%02X", char)
		default:
			out.WriteByte(char)
		}
	}

	return out.String()
}

// unescapeURI decodes the escapes escapeURI writes.
func unescapeURI(path string) string {
	if !strings.Contains(path, "%") {
		return path
	}

	var out strings.Builder
	for index := 0; index < len(path); index++ {
		if path[index] == '%' && index+2 < len(path) {
			var value int
			if _, err := fmt.Sscanf(path[index+1:index+3], "%02X", &value); err == nil {
				out.WriteByte(byte(value))
				index += 2

				continue
			}
		}
		out.WriteByte(path[index])
	}

	return out.String()
}

// method names the harness sends. Server-initiated methods are matched where
// they are handled, not here.
const (
	methodInitialize    = "initialize"
	methodInitialized   = "initialized"
	methodShutdown      = "shutdown"
	methodExit          = "exit"
	methodDidOpen       = "textDocument/didOpen"
	methodDidChange     = "textDocument/didChange"
	methodPublish       = "textDocument/publishDiagnostics"
	methodConfiguration = "workspace/configuration"
)
