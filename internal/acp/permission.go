package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/tools"
	"sync"
)

// rejectedResult is the tool result of a call the client refused. It is an
// error, so the run does not read it as a change that was made.
const rejectedResult = "[rejected: the user refused this call in the editor, so it did not run. " +
	"Do not repeat it unless the user asks for it.]"

// unboundResult is the tool result of a gated call that arrived with no client
// connected to answer for it: nothing runs unchecked.
const unboundResult = "[rejected: no client is connected to approve this call, so it did not run.]"

// permissionTransport carries one permission question to the client and its
// answer back. An error means nobody answered: the turn was cancelled or the
// connection is gone. A refusal is an answer, not an error.
type permissionTransport interface {
	requestPermission(ctx context.Context, name string, args json.RawMessage) (permissionOutcome, error)
}

var _ permissionTransport = (*Server)(nil)

// Gate is the permission gate of the adapter: it wraps the mutating tools so
// each of them asks the client before it runs. One gate serves one connection:
// the server binds itself for the life of its Serve, and a gated call that
// arrives with nobody bound is refused rather than run. The decisions the
// client made always are remembered for the life of the connection; nothing
// is written to disk.
type Gate struct {
	mu        sync.Mutex
	root      string
	transport permissionTransport
	// allowed and rejected are the tools the client answered always for.
	allowed  map[string]bool
	rejected map[string]bool
	allowAll bool
}

// NewGate returns a gate no client is bound to yet.
func NewGate() *Gate {
	return &Gate{
		allowed:  map[string]bool{},
		rejected: map[string]bool{},
	}
}

// SetRoot records the project root the gate decorates, so an approved outside
// path can be marked for SafePath.
func (g *Gate) SetRoot(root string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.root = root
	if root != "" {
		if globalDir, projectDir := config.DefaultPaths(root); globalDir != "" {
			if allowAll, err := config.LoadPermissionsAllowAll(
				filepath.Join(globalDir, "config.json"),
				filepath.Join(projectDir, "config.json"),
			); err == nil {
				g.allowAll = allowAll
			}
		}
	}
}

// Decorate implements app.Options.ToolDecorator: a mutating tool is wrapped,
// every other tool is returned as it is. The wrapper keeps Name, Description
// and Schema, so the tool schema of the cached prefix is byte-identical.
func (g *Gate) Decorate(tool tools.Tool) tools.Tool {
	if !isGated(tool.Name()) {
		return tool
	}

	return &gatedTool{tool: tool, gate: g}
}

// bind makes transport the client the gate asks.
func (g *Gate) bind(transport permissionTransport) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.transport = transport
	g.allowed = map[string]bool{}
	g.rejected = map[string]bool{}
	g.allowAll = false
}

// unbind forgets the client: a question still waiting ends unanswered.
func (g *Gate) unbind() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.transport = nil
}

// askKey is the memory key of a call: the shared rule of
// tools.PermissionKey, so a bash grant stays on its exact command.
func (g *Gate) askKey(name string, args json.RawMessage) string {
	return tools.PermissionKey(name, args, g.root)
}

// dirKeyFor is the shared directory key of tools.PermissionDirKey.
func (g *Gate) dirKeyFor(args json.RawMessage) string {
	return tools.PermissionDirKey(args, g.root)
}

// permissionOptionsFor returns the answers for one call: the base set, plus
// the directory decisions when the call acts in one directory.
func permissionOptionsFor(args json.RawMessage, root string) []permissionOption {
	options := []permissionOption{
		{OptionID: optionAllowOnce, Name: "Allow", Kind: optionAllowOnce},
		{OptionID: optionAllowAlways, Name: "Always allow", Kind: optionAllowAlways},
		{OptionID: optionAllowAll, Name: "Allow all", Kind: optionAllowAll},
		{OptionID: optionRejectOnce, Name: "Reject", Kind: optionRejectOnce},
		{OptionID: optionRejectAlways, Name: "Always reject", Kind: optionRejectAlways},
	}
	if tools.PermissionDirKey(args, root) != "" {
		options = append(options,
			permissionOption{OptionID: optionAllowDirectory, Name: "Allow for directory", Kind: optionAllowDirectory},
			permissionOption{OptionID: optionRejectDirectory, Name: "Reject for directory", Kind: optionRejectDirectory},
		)
	}
	return options
}

// ask puts the question to the bound client and reads the option it chose.
// A decision the client made always answers the next call of the same
// command or path without a question.
func (g *Gate) ask(ctx context.Context, name string, args json.RawMessage) (bool, error) {
	key := g.askKey(name, args)
	dirKey := g.dirKeyFor(args)
	g.mu.Lock()
	transport := g.transport
	allowed, rejected := g.allowed[key], g.rejected[key]
	allowAll := g.allowAll
	if dirKey != "" && !allowed && !rejected {
		allowed, rejected = g.allowed[dirKey], g.rejected[dirKey]
	}
	g.mu.Unlock()
	if rejected {
		return false, nil
	}
	if allowAll {
		return true, nil
	}
	if allowed {
		return true, nil
	}
	if transport == nil {
		return false, errors.New("no client is connected to answer the permission request")
	}
	outcome, err := transport.requestPermission(ctx, name, args)
	if err != nil {
		return false, fmt.Errorf("asking the client for permission: %w", err)
	}
	switch {
	case outcome.Outcome == outcomeSelected && outcome.OptionID == optionAllowAlways:
		g.remember(key, true)
		return true, nil
	case outcome.Outcome == outcomeSelected && outcome.OptionID == optionAllowAll:
		g.mu.Lock()
		g.allowAll = true
		root := g.root
		g.mu.Unlock()
		if root != "" {
			if _, projectDir := config.DefaultPaths(root); projectDir != "" {
				_ = config.WritePermissionsAllowAll(filepath.Join(projectDir, "config.json"), true)
			}
		}
		return true, nil
	case outcome.Outcome == outcomeSelected && outcome.OptionID == optionRejectAlways:
		g.remember(key, false)
		return false, nil
	case outcome.Outcome == outcomeSelected && outcome.OptionID == optionAllowDirectory:
		if dirKey != "" {
			g.remember(dirKey, true)
		}
		return true, nil
	case outcome.Outcome == outcomeSelected && outcome.OptionID == optionRejectDirectory:
		if dirKey != "" {
			g.remember(dirKey, false)
		}
		return false, nil
	}
	// Only an explicit allow_once runs the tool. A cancelled question, an
	// unknown option id or a refusal all leave it unrun.
	allowed = outcome.Outcome == outcomeSelected && outcome.OptionID == optionAllowOnce
	return allowed, nil
}

// remember stores the answer the client gave always for one tool.
func (g *Gate) remember(name string, allowed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if allowed {
		g.allowed[name] = true
	} else {
		g.rejected[name] = true
	}
}

// gatedTool is a mutating tool behind the permission gate.
type gatedTool struct {
	tool tools.Tool
	gate *Gate
}

var _ tools.Tool = (*gatedTool)(nil)

// Name implements tools.Tool.
func (t *gatedTool) Name() string { return t.tool.Name() }

// Description implements tools.Tool.
func (t *gatedTool) Description() string { return t.tool.Description() }

// Schema implements tools.Tool.
func (t *gatedTool) Schema() json.RawMessage { return t.tool.Schema() }

// Execute implements tools.Tool: the question goes to the client first, and
// the tool runs only on allow_once. A refusal is a tool result like any other,
// so every call the model asked for still gets its result.
func (t *gatedTool) Execute(ctx context.Context, args json.RawMessage, emit func(chunk string)) (tools.Result, error) {
	// Unlike the web gate, the editor gate asks for every mutation, inside
	// the project included: that is its main value. Only a read-only bash
	// command runs without a question, the shared classification of
	// tools.IsReadOnlyBash, so a git status does not ask here either.
	if t.tool.Name() == "bash" {
		var fields struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(args, &fields); err == nil && tools.IsReadOnlyBash(fields.Command) {
			return t.tool.Execute(ctx, args, emit)
		}
	}
	allowed, err := t.gate.ask(ctx, t.tool.Name(), args)
	if err != nil {
		if ctx.Err() != nil {
			// The turn was cancelled under the question: the core words it.
			return tools.Result{}, ctx.Err()
		}

		return tools.Result{Content: unboundResult, IsError: true}, nil
	}
	if !allowed {
		return tools.Result{Content: rejectedResult, IsError: true}, nil
	}
	// An approved outside path passes SafePath on the resolved path the
	// gate asked about, so the tool does not refuse it a second time.
	var fields struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &fields); err == nil && fields.Path != "" {
		if resolved, err := tools.ResolvePath(t.gate.root, fields.Path); err == nil {
			ctx = tools.WithApprovedPath(ctx, resolved)
		}
	}
	return t.tool.Execute(ctx, args, emit)
}
