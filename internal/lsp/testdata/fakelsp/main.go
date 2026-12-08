// Command fakelsp is a language server used by the tests: it speaks just
// enough of LSP over stdio to exercise the client - initialize, didOpen,
// didChange, publishDiagnostics, shutdown - and it asks the client a request
// of its own, so the server-to-client path is covered too.
//
// Behaviour is driven by the file text: a document containing the word BAD
// gets two diagnostics, anything else gets an empty report.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
}

func main() {
	reader := bufio.NewReader(os.Stdin)
	out := os.Stdout

	delay := 50 * time.Millisecond
	if raw := os.Getenv("FAKE_LSP_DELAY"); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil {
			delay = time.Duration(ms) * time.Millisecond
		}
	}

	publish := func(uri string, version int, text string) {
		items := []map[string]any{}
		if strings.Contains(text, "BAD") {
			items = append(items,
				map[string]any{
					"range":    map[string]any{"start": map[string]int{"line": 1, "character": 0}, "end": map[string]int{"line": 1, "character": 3}},
					"severity": 1,
					"source":   "fake",
					"code":     "E001",
					"message":  "undefined: nope\nsecond line of the report",
				},
				map[string]any{
					"range":    map[string]any{"start": map[string]int{"line": 3, "character": 4}, "end": map[string]int{"line": 3, "character": 9}},
					"severity": 2,
					"source":   "fake",
					"message":  "declared and not used",
				},
			)
		}
		write(out, &message{
			JSONRPC: "2.0",
			Method:  "textDocument/publishDiagnostics",
			Params: must(json.Marshal(map[string]any{
				"uri":         uri,
				"diagnostics": items,
			})),
		})
	}

	for {
		body, err := readMessage(reader)
		if err != nil {
			return
		}

		var msg message
		if err := json.Unmarshal(body, &msg); err != nil {
			continue
		}

		switch msg.Method {
		case "initialize":
			write(out, &message{JSONRPC: "2.0", ID: msg.ID, Result: must(json.Marshal(map[string]any{
				"capabilities": map[string]any{"textDocumentSync": 1},
			}))})
		case "shutdown":
			write(out, &message{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage("null")})
		case "exit":
			os.Exit(0)
		case "textDocument/didOpen":
			var params struct {
				TextDocument struct {
					URI     string `json:"uri"`
					Version int    `json:"version"`
					Text    string `json:"text"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(msg.Params, &params)

			uri, version, text := params.TextDocument.URI, params.TextDocument.Version, params.TextDocument.Text

			ask(out)
			time.Sleep(delay)
			publish(uri, version, text)
		case "textDocument/didChange":
			var params struct {
				TextDocument struct {
					URI     string `json:"uri"`
					Version int    `json:"version"`
				} `json:"textDocument"`
				ContentChanges []struct {
					Text string `json:"text"`
				} `json:"contentChanges"`
			}
			_ = json.Unmarshal(msg.Params, &params)

			uri, version := params.TextDocument.URI, params.TextDocument.Version
			text := ""
			if len(params.ContentChanges) > 0 {
				text = params.ContentChanges[0].Text
			}

			// Ask the client something before publishing: a client that
			// ignores server requests never gets an answer and the test
			// times out, which is the point.
			ask(out)

			time.Sleep(delay)
			publish(uri, version, text)
		}
	}
}

// ask sends a server-initiated request. The client must answer it, otherwise
// the server is stuck, which is exactly what the test wants to observe.
func ask(out io.Writer) {
	if os.Getenv("FAKE_LSP_ASKS") != "1" {
		return
	}
	write(out, &message{
		JSONRPC: "2.0",
		ID:      json.RawMessage("9001"),
		Method:  "workspace/configuration",
		Params: must(json.Marshal(map[string]any{
			"items": []any{map[string]any{"section": "fake"}},
		})),
	})
}

func readMessage(reader *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		name, value, found := strings.Cut(trimmed, ":")
		if found && strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return nil, err
			}
			length = n
		}
	}
	if length < 0 {
		return nil, fmt.Errorf("no Content-Length")
	}

	body := make([]byte, length)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, err
	}

	return body, nil
}

func write(out io.Writer, msg *message) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	fmt.Fprintf(out, "Content-Length: %d\r\n\r\n%s", len(data), data)
}

func must(value []byte, err error) json.RawMessage {
	if err != nil {
		return json.RawMessage("null")
	}

	return value
}
