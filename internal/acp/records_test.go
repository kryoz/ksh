package acp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
)

func TestDecodeWire(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		line    string
		method  string
		isReq   bool
		code    int
		wantMsg string
	}{
		{name: "request", line: `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{}}`, method: methodSessionPrompt, isReq: true},
		{name: "string id", line: `{"jsonrpc":"2.0","id":"abc","method":"initialize"}`, method: methodInitialize, isReq: true},
		{name: "notification", line: `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s"}}`, method: methodSessionCancel},
		// A response carries an id, so request() reads it as a call; the
		// server routes on the absent method before it ever asks.
		{name: "response", line: `{"jsonrpc":"2.0","id":"p-1","result":{"outcome":"selected"}}`, isReq: true},
		{name: "error response", line: `{"jsonrpc":"2.0","id":"p-1","error":{"code":-32800,"message":"x"}}`, isReq: true},
		{name: "not json", line: `{nope`, code: codeParseError, wantMsg: "not valid JSON"},
		{name: "array", line: `[1,2]`, code: codeParseError, wantMsg: "not valid JSON"},
		{name: "wrong version", line: `{"jsonrpc":"1.0","id":30,"method":"initialize"}`, code: codeInvalidRequest, wantMsg: "2.0"},
		{name: "no version", line: `{"id":31,"method":"initialize"}`, code: codeInvalidRequest, wantMsg: "2.0"},
		{name: "object id", line: `{"jsonrpc":"2.0","id":{"a":1},"method":"initialize"}`, code: codeInvalidRequest, wantMsg: "id must be"},
		{name: "bool id", line: `{"jsonrpc":"2.0","id":true,"method":"initialize"}`, code: codeInvalidRequest, wantMsg: "id must be"},
		{name: "null id notification", line: `{"jsonrpc":"2.0","id":null,"method":"session/cancel"}`, method: methodSessionCancel},
		{name: "request with result", line: `{"jsonrpc":"2.0","id":1,"method":"x","result":{}}`, code: codeInvalidRequest, wantMsg: "no result"},
		{name: "response with null id", line: `{"jsonrpc":"2.0","id":null,"result":{}}`, code: codeInvalidRequest, wantMsg: "id of its request"},
		{name: "result and error", line: `{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":1,"message":"m"}}`, code: codeInvalidRequest, wantMsg: "not both"},
		{name: "nothing", line: `{"jsonrpc":"2.0","id":1}`, code: codeInvalidRequest, wantMsg: "a method, a result or an error"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			msg, rpcErr := decodeWire([]byte(test.line))
			if test.code == 0 {
				if rpcErr != nil {
					t.Fatalf("decodeWire() error = %+v, want none", rpcErr)
				}
				req, isRequest := msg.request()
				if req.method != test.method || isRequest != test.isReq {
					t.Fatalf("request() = %q %v, want %q %v", req.method, isRequest, test.method, test.isReq)
				}

				return
			}
			if rpcErr == nil || rpcErr.Code != test.code || !strings.Contains(rpcErr.Message, test.wantMsg) {
				t.Fatalf("decodeWire() error = %+v, want %d with %q", rpcErr, test.code, test.wantMsg)
			}
			// A readable id is kept for the error answer.
			if strings.Contains(test.line, `"id":30`) && string(msg.ID) != "30" {
				t.Fatalf("the id of a malformed record was dropped: %q", msg.ID)
			}
		})
	}
}

// TestRecordShapes pins the JSON the adapter puts on the wire for the records
// that are built by hand rather than mapped from an event.
func TestRecordShapes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		v    any
		want string
	}{
		{name: "initialize", v: initializeResult{
			ProtocolVersion: protocolVersion,
			AgentCapabilities: agentCapabilities{
				LoadSession:        true,
				PromptCapabilities: promptCapabilities{Image: true},
			},
			AgentInfo:   AgentInfo{Name: "ksh", Version: "dev"},
			AuthMethods: []authMethod{},
		}, want: `{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"promptCapabilities":{"image":true},"mcpCapabilities":{},"sessionCapabilities":{"options":{},"list":{},"resume":{},"close":{},"delete":{}}},"agentInfo":{"name":"ksh","version":"dev"},"authMethods":[]}`},
		{name: "new session", v: newSessionResult{SessionID: "s-1"}, want: `{"sessionId":"s-1"}`},
		{name: "stopped", v: promptResult{StopReason: stopMaxTokens}, want: `{"stopReason":"max_tokens"}`},
		{name: "success", v: response{JSONRPC: jsonRPCVersion, ID: json.RawMessage(`7`), Result: promptResult{StopReason: stopEndTurn}},
			want: `{"jsonrpc":"2.0","id":7,"result":{"stopReason":"end_turn"}}`},
		{name: "failure under a null id", v: response{JSONRPC: jsonRPCVersion, Error: newError(codeParseError, "bad")},
			want: `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"bad"}}`},
		{name: "unknown session", v: response{JSONRPC: jsonRPCVersion, ID: json.RawMessage(`"x"`), Error: newError(codeUnknownSession, "gone").withData(sessionIDParams{SessionID: "s-9"})},
			want: `{"jsonrpc":"2.0","id":"x","error":{"code":-32002,"message":"gone","data":{"sessionId":"s-9"}}}`},
		{name: "notification", v: notification{JSONRPC: jsonRPCVersion, Method: methodSessionUpdate, Params: sessionUpdateParams{SessionID: "s-1", Update: chunkUpdate{SessionUpdate: updateAgentThought, Content: textBlock{Type: blockText, Text: "hm"}}}},
			want: `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"hm"}}}}`},
		{name: "permission", v: outgoingRequest{JSONRPC: jsonRPCVersion, ID: "permission-1", Method: methodRequestPermission, Params: requestPermissionParams{
			SessionID: "s-1",
			ToolCall:  toolCall{ToolCallID: "c", Title: "bash: ls", Kind: kindExecute, Status: statusPending, RawInput: json.RawMessage(`{"command":"ls"}`)},
			Options: []permissionOption{
				{OptionID: optionAllowOnce, Name: "Allow", Kind: optionAllowOnce},
				{OptionID: optionAllowAlways, Name: "Always allow", Kind: optionAllowAlways},
				{OptionID: optionRejectOnce, Name: "Reject", Kind: optionRejectOnce},
				{OptionID: optionRejectAlways, Name: "Always reject", Kind: optionRejectAlways},
			},
		}}, want: `{"jsonrpc":"2.0","id":"permission-1","method":"session/request_permission","params":{"sessionId":"s-1","toolCall":{"toolCallId":"c","title":"bash: ls","kind":"execute","status":"pending","rawInput":{"command":"ls"}},"options":[{"optionId":"allow_once","name":"Allow","kind":"allow_once"},{"optionId":"allow_always","name":"Always allow","kind":"allow_always"},{"optionId":"reject_once","name":"Reject","kind":"reject_once"},{"optionId":"reject_always","name":"Always reject","kind":"reject_always"}]}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			raw, err := json.Marshal(test.v)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != test.want {
				t.Fatalf("record = %s\nwant     %s", raw, test.want)
			}
		})
	}
}

func TestDecodeParams(t *testing.T) {
	t.Parallel()

	var params newSessionParams
	if rpcErr := decodeParams(nil, &params); rpcErr != nil {
		t.Fatalf("decodeParams(nil) = %+v, want none", rpcErr)
	}
	if rpcErr := decodeParams(json.RawMessage(`{"cwd":"/x","mcpServers":[],"unknown":1}`), &params); rpcErr != nil || params.Cwd != "/x" {
		t.Fatalf("decodeParams() = %+v %+v, want the cwd read and the unknown key ignored", rpcErr, params)
	}
	if rpcErr := decodeParams(json.RawMessage(`{"cwd":5}`), &params); rpcErr == nil || rpcErr.Code != codeInvalidParams {
		t.Fatalf("decodeParams(cwd as a number) = %+v, want -32602", rpcErr)
	}
}

func TestPromptPayload(t *testing.T) {
	t.Parallel()

	message, images, rpcErr := promptPayload([]promptBlock{
		{Type: blockText, Text: "first"},
		{Type: blockImage, Data: "AAAA", MimeType: "image/png"},
		{Type: blockText, Text: "second"},
	})
	if rpcErr != nil || message != "first\nsecond" || len(images) != 1 || images[0] != (protocol.ImagePayload{MIME: "image/png", DataB64: "AAAA"}) {
		t.Fatalf("promptPayload() = %q %+v %+v", message, images, rpcErr)
	}
	message, images, rpcErr = promptPayload([]promptBlock{{Type: blockImage, Data: "AAAA", MimeType: "image/png"}})
	if rpcErr != nil || message != "" || len(images) != 1 {
		t.Fatalf("an image-only prompt = %q %+v %+v, want the image alone", message, images, rpcErr)
	}
	message, images, rpcErr = promptPayload([]promptBlock{
		{Type: blockResourceLink, URI: "file:///proj/notes.txt", Name: "notes.txt"},
		{Type: blockText, Text: "read it"},
	})
	if rpcErr != nil || message != "notes.txt (file:///proj/notes.txt)\nread it" || len(images) != 0 {
		t.Fatalf("a resource_link prompt = %q %+v %+v, want a text reference", message, images, rpcErr)
	}
	if _, _, rpcErr := promptPayload([]promptBlock{{Type: blockResourceLink, Name: "no uri"}}); rpcErr == nil || rpcErr.Code != codeInvalidParams {
		t.Fatalf("a resource_link without a uri = %+v, want -32602", rpcErr)
	}
	for _, blocks := range [][]promptBlock{
		nil,
		{{Type: blockText, Text: ""}},
		{{Type: "audio", Data: "x"}},
		{{Type: blockImage, Data: "", MimeType: "image/png"}},
		{{Type: blockImage, Data: "AAAA", MimeType: ""}},
	} {
		if _, _, rpcErr := promptPayload(blocks); rpcErr == nil || rpcErr.Code != codeInvalidParams {
			t.Fatalf("promptPayload(%+v) = %+v, want -32602", blocks, rpcErr)
		}
	}
}

// TestParsePermissionOutcome pins the shapes a permission answer may take:
// the protocol carries the decision nested under result.outcome, the flat
// pair and the bare string are accepted the same way, and anything else is a
// cancelled decision.
func TestParsePermissionOutcome(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want permissionOutcome
		ok   bool
	}{
		{name: "the protocol shape", raw: `{"outcome":{"outcome":"selected","optionId":"allow_once"}}`,
			want: permissionOutcome{Outcome: outcomeSelected, OptionID: "allow_once"}, ok: true},
		{name: "cancelled in the protocol shape", raw: `{"outcome":{"outcome":"cancelled"}}`,
			want: permissionOutcome{Outcome: outcomeCancelled}, ok: true},
		{name: "flat pair", raw: `{"outcome":"selected","optionId":"reject_once"}`,
			want: permissionOutcome{Outcome: outcomeSelected, OptionID: "reject_once"}, ok: true},
		{name: "bare string", raw: `"cancelled"`,
			want: permissionOutcome{Outcome: outcomeCancelled}, ok: true},
		{name: "an unknown option rides through", raw: `{"outcome":{"outcome":"selected","optionId":"bogus"}}`,
			want: permissionOutcome{Outcome: outcomeSelected, OptionID: "bogus"}, ok: true},
		{name: "not an outcome", raw: `{"outcome":{"outcome":"maybe"}}`,
			want: permissionOutcome{Outcome: outcomeCancelled}, ok: false},
		{name: "not json", raw: `yes`,
			want: permissionOutcome{Outcome: outcomeCancelled}, ok: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, ok := parsePermissionOutcome([]byte(test.raw))
			if got != test.want || ok != test.ok {
				t.Fatalf("parsePermissionOutcome(%s) = %+v, %v; want %+v, %v", test.raw, got, ok, test.want, test.ok)
			}
		})
	}
}
