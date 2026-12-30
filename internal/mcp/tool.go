package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/tools"
)

// Tool is one tool a server reported, as the harness exposes it to the model.
// The model-facing name carries the server prefix, so two servers offering a
// tool called "query" do not overwrite each other, and the description names
// the server the call goes to.
type Tool struct {
	srv      *server
	def      ToolDef
	name     string
	schema   json.RawMessage
	maxBytes int
}

// Compile-time check: the adapter is a harness tool.
var _ tools.Tool = (*Tool)(nil)

// NewTool adapts one tool of one server. The schema is canonicalized here, once
// per session: tool schemas are prompt bytes, and a server that reported its
// properties in a different order on the next start must not move the cache
// prefix under a running conversation.
func NewTool(srv *server, def ToolDef, maxBytes int) *Tool {
	return &Tool{
		srv:      srv,
		def:      def,
		name:     prefixed(srv.def.Name, def.Name),
		schema:   canonicalSchema(def.InputSchema),
		maxBytes: maxBytes,
	}
}

// Name returns the prefixed tool name.
func (t *Tool) Name() string { return t.name }

// Description names the server the call is made to, so a refusal is readable.
func (t *Tool) Description() string {
	text := strings.TrimSpace(t.def.Description)
	if text == "" {
		text = "Tool provided by an MCP server."
	}

	return fmt.Sprintf("%s (MCP server %q)", text, t.srv.def.Name)
}

// Schema returns the canonicalized argument schema of the server.
func (t *Tool) Schema() json.RawMessage { return t.schema }

// Execute runs the tool on the server and renders its answer. A transport
// failure is a tool result, not a harness error: the model has to see why the
// endpoint refused and decide what to do.
func (t *Tool) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (tools.Result, error) {
	callCtx, cancel := context.WithTimeout(ctx, t.srv.timeouts.Call)
	defer cancel()

	out, err := t.srv.call(callCtx, t.def.Name, args)
	if err != nil {
		return tools.Result{
			Content: fmt.Sprintf("mcp tool %s: %v", t.name, describe(err, t.srv.stderr)),
			IsError: true,
		}, nil
	}

	return renderResult(out, t.maxBytes), nil
}

// renderResult flattens the content blocks of a tools/call result into one tool
// result: text and embedded resources as text, images as attachments, and the
// structured content appended when the server sent it.
func renderResult(res callResult, maxBytes int) tools.Result {
	var (
		text   []string
		images []provider.Image
	)
	for _, block := range res.Content {
		switch block.Type {
		case "text":
			text = append(text, block.Text)
		case "image":
			images = append(images, provider.Image{MIME: block.MIMEType, DataB64: block.Data})
		case "audio":
			text = append(text, fmt.Sprintf("[audio block: %s, not shown]", block.MIMEType))
		case "resource_link":
			text = append(text, fmt.Sprintf("[resource link: %s %s]", block.Name, block.URI))
		case "resource":
			text = append(text, renderResource(block.Resource))
		default:
			if block.Text != "" {
				text = append(text, block.Text)
			} else {
				text = append(text, fmt.Sprintf("[unsupported content block: %q]", block.Type))
			}
		}
	}
	if len(res.StructuredContent) > 0 {
		text = append(text, "structured content:\n"+string(res.StructuredContent))
	}

	body := strings.Join(text, "\n")
	if strings.TrimSpace(body) == "" {
		body = "(empty result)"
	}
	body = capBytes(body, maxBytes)

	return tools.Result{Content: body, IsError: res.IsError, Images: images}
}

// renderResource flattens one embedded resource. A binary payload is named, not
// pasted: base64 megabytes in the history are paid for on every later turn.
func renderResource(res *embeddedResource) string {
	if res == nil {
		return "[embedded resource: none]"
	}
	if res.Text != "" {
		return fmt.Sprintf("[resource %s]\n%s", res.URI, res.Text)
	}
	if res.Blob != "" {
		return fmt.Sprintf("[resource %s: %d bytes of %s, payload omitted]", res.URI, len(res.Blob), res.MIMEType)
	}

	return fmt.Sprintf("[resource %s: empty]", res.URI)
}

// capBytes cuts a result to the configured bound at a rune boundary and says so.
func capBytes(text string, maxBytes int) string {
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}

	cut := maxBytes
	for cut > 0 && !utf8Start(text[cut]) {
		cut--
	}

	return fmt.Sprintf("%s\n\n[truncated: %d of %d bytes]", text[:cut], cut, len(text))
}

// utf8Start reports a byte that begins a UTF-8 sequence.
func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// prefixed is the model-facing name: the server name plus the tool name, with
// the characters an endpoint schema accepts.
func prefixed(server, tool string) string {
	return sanitize(server) + "_" + sanitize(tool)
}

// sanitize keeps [A-Za-z0-9_-] and replaces the rest with an underscore, which
// is what an OpenAI-compatible tool name allows.
func sanitize(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}

	return string(out)
}

// canonicalSchema re-encodes the schema a server reported so its bytes are
// stable: keys sorted by the encoder, required sorted, an object assumed when
// the server named no type.
func canonicalSchema(raw json.RawMessage) json.RawMessage {
	doc := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc) == 0 {
			doc = map[string]any{}
		}
	}
	if _, ok := doc["type"]; !ok {
		doc["type"] = "object"
	}
	if required, ok := doc["required"].([]any); ok {
		names := make([]string, 0, len(required))
		for _, item := range required {
			if name, ok := item.(string); ok {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		doc["required"] = names
	}

	encoded, err := json.Marshal(doc)
	if err != nil {
		return json.RawMessage(`{"additionalProperties":true,"type":"object"}`)
	}

	return encoded
}
