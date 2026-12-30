// Command fakemcp is the MCP server the package tests speak to. It is a stub,
// not an implementation: it answers the tools subset, and the environment
// switches make it do the awkward things a client has to survive.
//
// FAKE_MCP_PAGINATE=1  tools/list answers in two pages
// FAKE_MCP_ROOTS=1     the server sends a roots/list request of its own
// FAKE_MCP_FAIL=text   the server refuses initialize with this message
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func main() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 8<<20)

	for in.Scan() {
		var msg message
		if err := json.Unmarshal(in.Bytes(), &msg); err != nil || msg.Method == "" {
			continue
		}
		if msg.Method == "notifications/initialized" {
			continue
		}

		switch msg.Method {
		case "initialize":
			if fail := os.Getenv("FAKE_MCP_FAIL"); fail != "" {
				fmt.Fprintln(os.Stderr, "fake server cannot start: "+fail)
				os.Exit(1)
			}
			reply(msg.ID, map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "fakemcp", "version": "1"},
			})
			if os.Getenv("FAKE_MCP_ROOTS") == "1" {
				send(message{JSONRPC: "2.0", ID: json.RawMessage(`"s1"`), Method: "roots/list"})
			}
		case "tools/list":
			toolsList(msg.ID, msg.Params)
		case "tools/call":
			toolsCall(msg.ID, msg.Params)
		default:
			replyError(msg.ID, -32601, "unknown method "+msg.Method)
		}
	}
}

func toolsList(id json.RawMessage, raw json.RawMessage) {
	echo := map[string]any{
		"name":        "echo",
		"description": "Echo the text back",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string"},
			},
			"required": []string{"text"},
		},
	}
	rest := []map[string]any{
		{"name": "boom", "description": "Always fails"},
		{"name": "picture", "description": "Returns one image"},
		{"name": "wide", "description": "Returns a large text"},
	}

	var params struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(raw, &params)

	if os.Getenv("FAKE_MCP_PAGINATE") == "1" && params.Cursor == "" {
		reply(id, map[string]any{"tools": []map[string]any{echo}, "nextCursor": "p2"})

		return
	}
	if os.Getenv("FAKE_MCP_PAGINATE") == "1" {
		reply(id, map[string]any{"tools": rest})

		return
	}
	reply(id, map[string]any{"tools": append([]map[string]any{echo}, rest...)})
}

func toolsCall(id json.RawMessage, raw json.RawMessage) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		replyError(id, -32602, "bad call params")

		return
	}

	switch params.Name {
	case "echo":
		text, _ := params.Arguments["text"].(string)
		reply(id, map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": false,
		})
	case "boom":
		reply(id, map[string]any{
			"content": []map[string]any{{"type": "text", "text": "read-only statement expected"}},
			"isError": true,
		})
	case "picture":
		reply(id, map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": "one pixel"},
				{"type": "image", "data": "AAECAw==", "mimeType": "image/png"},
			},
		})
	case "wide":
		reply(id, map[string]any{
			"content": []map[string]any{{"type": "text", "text": strings.Repeat("x", 5000)}},
		})
	default:
		reply(id, map[string]any{
			"content": []map[string]any{{"type": "text", "text": "unknown tool " + params.Name}},
			"isError": true,
		})
	}
}

func reply(id json.RawMessage, result any) {
	send(message{JSONRPC: "2.0", ID: id, Result: result})
}

func replyError(id json.RawMessage, code int, text string) {
	send(message{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: text}})
}

func send(msg message) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	fmt.Fprintln(os.Stdout, string(data))
}
