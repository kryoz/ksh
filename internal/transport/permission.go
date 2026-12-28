package transport

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/tools"
)

// permissionWait bounds how long a gated call waits for an answer. A request
// nobody saw - a window that was never opened - must not park the turn, so the
// wait ends and the call is refused.
const permissionWait = 2 * time.Minute

// The results a gated call returns without running. They are tool results, so
// every call the model asked for still gets one, and the words tell the model
// the call did not happen.
const (
	rejectedResult = "[rejected: the user refused this call, so it did not run. " +
		"Do not repeat it unless the user asks for it.]"
	unboundResult = "[rejected: no client is connected to approve this call, so it did not run.]"
	expiredResult = "[rejected: the user did not answer the approval request in time, so it did not run.]"
)

// permissionOutcome is what a request came to.
type permissionOutcome int

const (
	permissionAllowed permissionOutcome = iota
	permissionRefused
	permissionUnbound
	permissionExpired
	permissionCancelled
)

// PermissionSet is the permission gate of every project one server runs: a root
// gets its gate the first time its tools are decorated, and the dispatcher of
// that project answers through the same gate. One gate per project keeps the
// decisions a user made always inside the project they were made for.
type PermissionSet struct {
	mu    sync.Mutex
	gates map[string]*Permissions
}

// NewPermissionSet returns a set with no project in it yet.
func NewPermissionSet() *PermissionSet {
	return &PermissionSet{gates: map[string]*Permissions{}}
}

// DecorateFor is the app.Options.ToolDecorator of the set: it returns the
// decorator of the project the root names. Without --paranoid it asks only for
// bash and for paths outside the project and the temp dir; inside writes run
// without a question.
func (s *PermissionSet) DecorateFor(root string) func(tools.Tool) tools.Tool {
	return s.For(root).Decorate
}

// DecorateForAll is DecorateFor with --paranoid: every mutating tool asks.
func (s *PermissionSet) DecoratingForAll(root string) func(tools.Tool) tools.Tool {
	gate := s.For(root)
	gate.askAll = true
	return gate.Decorate
}

// For returns the gate of one project, opening it the first time the root is
// named. An empty root is its own key: a client that names no project shares
// one gate, the way it shares one project.
func (s *PermissionSet) For(root string) *Permissions {
	s.mu.Lock()
	defer s.mu.Unlock()

	gate, ok := s.gates[root]
	if !ok {
		gate = NewPermissions()
		gate.root = root
		s.gates[root] = gate
	}

	return gate
}

// PermissionEmitter publishes one event to the clients of a project. It is the
// agent's method, injected so the gate owns no channel of its own.
type PermissionEmitter interface {
	Announce(ctx context.Context, typ string, data any)
}

// Permissions is the permission gate of one project: a mutating tool asks the
// clients before it runs, and the dispatcher of that same project answers. The
// decisions the user made always are remembered for the life of the project;
// nothing is written to disk.
type Permissions struct {
	mu sync.Mutex
	// root is the project the gate belongs to, used to tell a write inside the
	// project from one outside it.
	root string
	// askAll asks for every mutating tool, not only bash and outside writes.
	askAll bool
	// emitter is nil until the app of the project is built and bound: a gated
	// call that arrives with nobody to ask is refused, never run.
	emitter   PermissionEmitter
	pending   map[string]chan string
	naming    map[string]string
	dirNaming map[string]string
	allowed   map[string]bool
	rejected  map[string]bool
}

// NewPermissions returns a gate with no client bound to it yet.
func NewPermissions() *Permissions {
	return &Permissions{
		pending:   map[string]chan string{},
		naming:    map[string]string{},
		dirNaming: map[string]string{},
		allowed:   map[string]bool{},
		rejected:  map[string]bool{},
	}
}

// Bind makes emitter the way this gate reaches the clients of its project.
func (p *Permissions) Bind(emitter PermissionEmitter) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.emitter = emitter
}

// Decorate implements app.Options.ToolDecorator: a mutating tool is wrapped,
// every other tool is returned as it is. The wrapper keeps Name, Description
// and Schema, so the tool schema of the cached prefix is byte-identical.
func (p *Permissions) Decorate(tool tools.Tool) tools.Tool {
	if !tools.IsGated(tool.Name()) {
		return tool
	}

	return &gatedTool{tool: tool, gate: p}
}

// askKey is the memory key of a call: the tool name, plus the resolved path
// for an outside write, so an always grant for one outside file does not lift
// the bound for every other path.
func (p *Permissions) askKey(name string, args json.RawMessage) string {
	var fields struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &fields); err != nil || fields.Path == "" {
		return name
	}
	if _, err := tools.SafePath(context.Background(), p.root, fields.Path); err == nil {
		return name
	}
	if resolved, err := tools.ResolvePath(p.root, fields.Path); err == nil {
		return name + "\x00" + resolved
	}
	return name
}

// dirKeyFor is the memory key of the parent directory of a call's path, so a
// directory decision covers every later write under that directory, for any
// path tool. Empty when the call carries no resolvable path.
func (p *Permissions) dirKeyFor(args json.RawMessage) string {
	var fields struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &fields); err != nil || fields.Path == "" {
		return ""
	}
	resolved, err := tools.ResolvePath(p.root, fields.Path)
	if err != nil {
		return ""
	}
	return "dir\x00" + filepath.Dir(resolved)
}

// Answer settles one pending request with the decision a client sent.
// request is answered once: a second window that clicks the same button is
// told so, and the answer of the first stands.
func (p *Permissions) Answer(ctx context.Context, requestID, decision string) error {
	if !knownDecision(decision) {
		return fmt.Errorf("unknown permission decision %q", decision)
	}

	p.mu.Lock()
	answer, ok := p.pending[requestID]
	name := p.naming[requestID]
	dirKey := p.dirNaming[requestID]
	if ok {
		delete(p.pending, requestID)
		delete(p.naming, requestID)
		delete(p.dirNaming, requestID)
	}
	emitter := p.emitter
	p.mu.Unlock()

	if !ok {
		return fmt.Errorf("the permission request %s is not pending", requestID)
	}

	// An always is remembered for the tools the user answered for, the way the
	// ACP gate remembers it: the next call of that tool is settled without a
	// question.
	if decision == protocol.DecisionAllowAlways || decision == protocol.DecisionRejectAlways {
		p.remember(name, decision)
	}
	if (decision == protocol.DecisionAllowDirectory || decision == protocol.DecisionRejectDirectory) && dirKey != "" {
		p.remember(dirKey, decision)
	}
	answer <- decision

	if emitter != nil {
		emitter.Announce(ctx, protocol.EventPermissionSettled,
			protocol.PermissionSettledData{RequestID: requestID, Decision: decision})
	}

	return nil
}

// ask puts the request to the clients of the project and waits for the answer.
// A decision the user made always answers the next call of the same tool
// without a question. An outside write is remembered by its path, not by the
// tool, so an always grant for one outside file does not lift the bound for
// every other path.
func (p *Permissions) ask(ctx context.Context, name string, args json.RawMessage) permissionOutcome {
	key := p.askKey(name, args)
	dirKey := p.dirKeyFor(args)
	p.mu.Lock()
	emitter := p.emitter
	allowed, rejected := p.allowed[key], p.rejected[key]
	if dirKey != "" && !allowed && !rejected {
		allowed, rejected = p.allowed[dirKey], p.rejected[dirKey]
	}
	p.mu.Unlock()

	switch {
	case rejected:
		return permissionRefused
	case allowed:
		return permissionAllowed
	case emitter == nil:
		return permissionUnbound
	}

	request := protocol.PermissionRequestData{
		RequestID: newRequestID(name),
		Tool:      name,
		Title:     tools.CallTitle(name, args),
		Args:      args,
		Options:   protocol.PermissionOptionsFor(args),
	}
	if dirKey != "" {
		request.Directory = strings.TrimPrefix(dirKey, "dir\x00")
	}
	answer := make(chan string, 1)

	p.mu.Lock()
	p.pending[request.RequestID] = answer
	p.naming[request.RequestID] = key
	if dirKey != "" {
		p.dirNaming[request.RequestID] = dirKey
	}
	p.mu.Unlock()

	defer p.forget(request.RequestID)
	emitter.Announce(ctx, protocol.EventPermissionRequest, request)

	ctx, cancel := context.WithTimeout(ctx, permissionWait)
	defer cancel()

	select {
	case <-ctx.Done():
		// A request nobody answered is settled as well: the call is refused, so
		// the modal of every window watching the project has nothing left to
		// answer, and the badge of a window that saw it must stop counting it.
		if ctx.Err() == context.DeadlineExceeded {
			announceSettled(ctx, emitter, request.RequestID, protocol.DecisionExpired)

			return permissionExpired
		}

		announceSettled(ctx, emitter, request.RequestID, protocol.DecisionCancelled)

		return permissionCancelled
	case decision := <-answer:
		return settled(decision)
	}
}

// settled is the outcome of one decision: only an explicit allow runs the call.
func settled(decision string) permissionOutcome {
	if decision == protocol.DecisionAllowOnce || decision == protocol.DecisionAllowAlways || decision == protocol.DecisionAllowDirectory {
		return permissionAllowed
	}

	return permissionRefused
}

// forget drops a request that is answered, expired or cancelled: an answer for
// it is nothing to settle any more.
func (p *Permissions) forget(requestID string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	delete(p.pending, requestID)
	delete(p.naming, requestID)
	delete(p.dirNaming, requestID)
}

// remember stores the answer the user made always for one tool.
func (p *Permissions) remember(name, decision string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if decision == protocol.DecisionAllowAlways || decision == protocol.DecisionAllowDirectory {
		p.allowed[name] = true

		return
	}

	p.rejected[name] = true
}

// gatedTool is a mutating tool behind the permission gate.
type gatedTool struct {
	tool tools.Tool
	gate *Permissions
}

var _ tools.Tool = (*gatedTool)(nil)

// needsAsk reports whether a call needs the user before it runs: with
// --paranoid every mutating tool asks; without it only bash (unbounded) and a
// path outside the project and the temp dir ask, so a write inside the
// project runs without a question. SafePath still bounds the call, so an
// unapproved outside write is refused by the tool, not by the gate.
func (p *Permissions) needsAsk(name string, args json.RawMessage) bool {
	if p.askAll {
		return true
	}
	if name == "bash" {
		// bash is unbounded, but a read-only git command changes nothing, so
		// it runs without a question; anything else asks.
		var fields struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(args, &fields); err == nil && isReadOnlyGit(fields.Command) {
			return false
		}
		return true
	}
	var fields struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &fields); err != nil || fields.Path == "" {
		return false
	}
	_, err := tools.SafePath(context.Background(), p.root, fields.Path)
	return err != nil
}

// isReadOnlyGit reports whether a bash command only reads the repo: a
// whitelisted git subcommand, no shell chaining that could hide a write.
func isReadOnlyGit(command string) bool {
	if strings.ContainsAny(command, ";&|$`<>") {
		return false
	}
	fields := strings.Fields(command)
	if len(fields) < 2 || fields[0] != "git" {
		return false
	}
	// --output writes a file, --ext-diff and --textconv run external diff
	// drivers: all can write, so they ask like any other command.
	for _, arg := range fields[2:] {
		if arg == "--output" || strings.HasPrefix(arg, "--output=") ||
			arg == "--ext-diff" || arg == "--textconv" {
			return false
		}
	}
	switch fields[1] {
	case "status", "rev-parse", "ls-files", "cat-file":
		return true
	case "log", "diff", "show":
		// Patches run textconv drivers from .gitattributes, so a patch form
		// is read-only only with --no-textconv; a plain log lists commits.
		hasNoTextconv := false
		for _, arg := range fields[2:] {
			if arg == "--no-textconv" {
				hasNoTextconv = true
			}
		}
		if fields[1] == "log" && !hasPatchForm(fields[2:]) {
			return true
		}
		return hasNoTextconv
	case "branch":
		// Only the listing form: a positional name creates a ref, -f
		// force-resets, so any arg but a display flag asks.
		for _, arg := range fields[2:] {
			switch arg {
			case "-a", "--all", "-r", "--remotes", "-v", "--verbose", "--list", "--color", "--no-color":
			default:
				return false
			}
		}
		return true
	}
	return false
}

// hasPatchForm reports whether a log call shows patches: -p and its synonyms
// (-u, -c, --patch-with-raw, --patch-with-stat, -m/--diff-merges, --cc,
// --dd, --remerge-diff), including bundled short flags.
func hasPatchForm(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "-p", "-u", "-c", "--patch", "--patch-with-raw", "--patch-with-stat", "--diff-merges", "-m", "--diff-merges=first-parent", "--cc", "--dd", "--remerge-diff":
			return true
		}
		if strings.HasPrefix(arg, "--patch-with-") || strings.HasPrefix(arg, "--diff-merges=") {
			return true
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") {
			for _, r := range arg[1:] {
				if r == 'p' || r == 'u' || r == 'm' || r == 'c' {
					return true
				}
			}
		}
	}
	return false
}

// Name implements tools.Tool.
func (t *gatedTool) Name() string { return t.tool.Name() }

// Description implements tools.Tool.
func (t *gatedTool) Description() string { return t.tool.Description() }

// Schema implements tools.Tool.
func (t *gatedTool) Schema() json.RawMessage { return t.tool.Schema() }

// Execute implements tools.Tool: the question goes to the clients first, and
// the tool runs only on an allow. A refusal is a tool result like any other, so
// every call the model asked for still gets its result.
func (t *gatedTool) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (tools.Result, error) {
	if !t.gate.needsAsk(t.tool.Name(), args) {
		return t.tool.Execute(ctx, args, emit)
	}
	switch t.gate.ask(ctx, t.tool.Name(), args) {
	case permissionAllowed:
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
	case permissionUnbound:
		return tools.Result{Content: unboundResult, IsError: true}, nil
	case permissionExpired:
		return tools.Result{Content: expiredResult, IsError: true}, nil
	case permissionCancelled:
		// The turn was cancelled under the question: the core words it.
		return tools.Result{}, ctx.Err()
	default:
		return tools.Result{Content: rejectedResult, IsError: true}, nil
	}
}

// announceSettled closes one request in front of every window watching the
// project. A request that expired or was cancelled is already past the context
// of its call, and a done context drops an event, so the announcement rides a
// detached one: the windows must hear it even though the call is over.
func announceSettled(ctx context.Context, emitter PermissionEmitter, requestID, decision string) {
	if emitter == nil {
		return
	}

	emitter.Announce(context.WithoutCancel(ctx), protocol.EventPermissionSettled,
		protocol.PermissionSettledData{RequestID: requestID, Decision: decision})
}

// knownDecision reports whether a client sent one of the answers the server
// offers.
func knownDecision(decision string) bool {
	switch decision {
	case protocol.DecisionAllowOnce, protocol.DecisionRejectOnce,
		protocol.DecisionAllowAlways, protocol.DecisionRejectAlways,
		protocol.DecisionAllowDirectory, protocol.DecisionRejectDirectory:
		return true
	default:
		return false
	}
}

// newRequestID names one request: the tool it is about, so an answer that came
// late says what it was answering.
func newRequestID(name string) string {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "perm-" + name
	}

	return "perm-" + name + "-" + hex.EncodeToString(raw[:])
}
