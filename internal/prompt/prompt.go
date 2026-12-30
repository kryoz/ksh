// Package prompt compiles the layered system prompt (SYSTEM_HEAD + SYSTEM +
// APPEND_SYSTEM, global and project scope) and the prompt cache plan.
package prompt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/provider"
)

// Slots, in assembly order.
const (
	SlotSystemHead = "system_head"
	SlotSystem     = "system"
	SlotAppend     = "append_system"
	SlotContext    = "context"
	SlotTooling    = "tooling"
)

// Scopes of a prompt layer.
const (
	ScopeGlobal  = "global"
	ScopeProject = "project"
	ScopeBuiltin = "builtin"
)

// LayerJoin separates two layers of the same slot.
const LayerJoin = "\n\n"

// calibrateWeight is the share a new measurement takes in the token factor: the
// rest stays with the history of readings, so the factor walks toward the
// engine's tokenizer instead of jumping on the last request.
const calibrateWeight = 0.3

// Layer is one compiled piece of the system prompt.
type Layer struct {
	Slot      string `json:"slot"`
	Scope     string `json:"scope"`
	Path      string `json:"path"`
	Bytes     int    `json:"bytes"`
	Tokens    int    `json:"tokens"`
	Hash      string `json:"hash"`
	Cacheable bool   `json:"cacheable"`
	// Pinned marks built-in content stamped once per session. Its dates and
	// paths never change between two requests of the session, so the analytics
	// must not read them as prefix churn.
	Pinned bool   `json:"pinned"`
	Text   string `json:"-"`
}

// Plan is the compiled request: everything the analytics and the provider
// need, with token estimates and the cache prefix identity.
type Plan struct {
	Layers          []Layer             `json:"layers"`
	System          string              `json:"-"`
	SystemTokens    int                 `json:"system_tokens"`
	Tools           []provider.ToolSpec `json:"tools"`
	ToolsJSON       string              `json:"-"`
	ToolsTokens     int                 `json:"tools_tokens"`
	History         []provider.Message  `json:"-"`
	HistoryTokens   int                 `json:"history_tokens"`
	Tail            string              `json:"-"`
	TailTokens      int                 `json:"tail_tokens"`
	Model           provider.Model      `json:"model"`
	PrefixHash      string              `json:"prefix_hash"`
	PrevPrefixHash  string              `json:"prev_prefix_hash"`
	CacheableTokens int                 `json:"cacheable_tokens"`
	// RawPromptTokens is the uncalibrated estimate: the section counts before the
	// token factor was folded in. A measured usage count divides by this number,
	// not by the scaled one, so the ratio it yields is the factor itself.
	RawPromptTokens int     `json:"raw_prompt_tokens"`
	PromptTokens    int     `json:"prompt_tokens"`
	WindowUsed      float64 `json:"window_used"`
	// TokenFactor is the ratio the section counts were scaled by: 1 means the
	// bytes/4 estimate went out uncalibrated.
	TokenFactor float64 `json:"token_factor"`
	// Prefix carries the shared-prefix pinning state. The runner that knows it
	// fills it; the provider never does, so the analytics stay free of HTTP.
	Prefix PrefixPin `json:"prefix"`
}

// PrefixPin is the shared-prefix pinning state of a request: which run asked
// for the boundary to be held, and whether the engine confirmed it.
type PrefixPin struct {
	// Child marks a child run: the only request whose cost depends on a
	// pinned shared boundary.
	Child bool `json:"child,omitempty"`
	// Confirmed marks an engine that advertised shared-prefix support and
	// accepted the boundary. Without it the prefix is re-read in full.
	Confirmed bool `json:"confirmed,omitempty"`
	// Reason says why the boundary is not held, in words.
	Reason string `json:"reason,omitempty"`
}

// Options configures a Compiler.
type Options struct {
	GlobalDir  string
	ProjectDir string
	// Root is the project directory the context files (AGENTS.md and friends)
	// are read from. It is not ProjectDir: context files belong to the project,
	// prompt slots belong to its .ksh directory. Empty falls back to ProjectDir.
	Root         string
	LenientVars  bool
	ContextFiles []string
	Model        provider.Model
	// ToolingNote is optional built-in guidance glued to the tool protocol,
	// used when a harness feature changes what a tool returns. It is fixed
	// for the session, so it cannot move the cached prefix.
	ToolingNote string
	// RoleSystem replaces the whole system prompt with the text of a child role:
	// the run of a role that owns its context reads its own instructions, the
	// environment facts and the tool protocol, and carries nothing of the
	// parent's prompt. Empty keeps the authored slots of the project.
	RoleSystem string
	// PrimaryLang names the primary language of the project, read from
	// config.json. A language the harness has a built-in prompt for opens the
	// system slot with it; any other name adds nothing. It is fixed for the
	// session, so it cannot move the cached prefix.
	PrimaryLang string
	// Style names the change style of the project, restrained or creative.
	// The built-in style layer opens the system slot ahead of the language
	// profile, so one of the two scenarios always rules the change and no
	// later layer has to overrule it. It is fixed for the session, so it
	// cannot move the cached prefix.
	Style string
	// Now supplies the clock stamped into the environment layer. It is read
	// once per compiler, so a session carries one timestamp and the cached
	// prefix stays stable. Nil means time.Now.
	Now func() time.Time
	// Stamp freezes the session clock outright, so a child compiler built for a
	// research run shares the parent's environment layer byte for byte. A new
	// time.Now there would move the layer and void the provider cache. When set
	// it wins over Now.
	Stamp time.Time
	// TokenFactor seeds the token calibration of a compiler: the measured-to-
	// estimated ratio the parent measured, handed to a child compiler so both
	// count tokens the same way. 0 means no measurement, which is the raw
	// bytes/4 estimate.
	TokenFactor float64
	// MemoryNote is the project memory snapshot of the session: the core, or
	// the whole memory in the static_full mode. It is built once per session
	// by the memory of the project, so a change on disk waits for the next
	// session the way every prompt file does. Empty adds nothing.
	MemoryNote string
}

// Compiler turns prompt files, tools and history into a Plan.
type Compiler struct {
	// mu guards the fields below: Compile runs on the agent goroutine while
	// Preview compiles on the transport loop, and both touch the model, the
	// cached prompt and the previous prefix hash.
	mu   sync.Mutex
	opts Options
	prev string
	// env is the environment layer, stamped once so a session carries one
	// timestamp: a clock that ticks inside the cached prefix costs the whole
	// cache on every request.
	env string
	// vars is the template variable set, stamped with the same clock as env:
	// a date in a prompt slot must not move the cached prefix either.
	vars *Vars
	// system is the prompt read from disk once per session: a prompt file is
	// configuration, and re-reading it on every request lets an edit on disk
	// invalidate the provider cache in the middle of a conversation.
	system []Layer
	// systemText is the layers joined into the system prompt.
	systemText string
	// systemErr is cached with the layers: a broken template stays broken, and
	// the request does not touch the disk again to learn that.
	systemErr error
	// systemRead says the files have been read, so a failed read is replayed
	// from memory instead of opening them again.
	systemRead bool
	// stamp is the session clock the environment layer and the variables were
	// built from, kept so a child compiler can be built on the same one.
	stamp time.Time
	// factor is the measured-to-estimated token ratio of the model: the engine's
	// tokenizer counted this many tokens where the bytes/4 estimate counted one.
	// It is the calibration of DESIGN 6.4, fed by the core from usage.prompt_tokens
	// after every turn. 0 means no measurement, which is the raw estimate.
	factor float64
}

// New returns a compiler for the given layout.
func New(opts Options) *Compiler {
	if opts.ContextFiles == nil {
		opts.ContextFiles = DefaultContextFiles()
	}
	if opts.Root == "" {
		opts.Root = opts.ProjectDir
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	// One stamp for the session: the environment layer and the template
	// variables must agree, and neither may move between requests.
	compiler := &Compiler{opts: opts, factor: opts.TokenFactor}
	stamp := opts.Stamp
	if stamp.IsZero() {
		stamp = opts.Now()
	}
	compiler.stamp = stamp
	compiler.env = compiler.environment(stamp)
	compiler.vars = sessionVars(opts.Root, stamp)

	return compiler
}

// SetModel updates the model used for window and cache accounting. The token
// factor describes the tokenizer of the model that measured it, so a switch
// starts the calibration over.
func (c *Compiler) SetModel(model provider.Model) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.opts.Model = model
	c.factor = 0
}

// Calibrate folds one measured request into the token factor: the engine counted
// measured tokens for a prompt the compiler estimated at raw tokens. The reading
// is averaged with the previous one, so a single atypical request cannot move the
// window share by a large step. A non-positive side is a request the engine did
// not measure, and changes nothing.
func (c *Compiler) Calibrate(raw, measured int) {
	if raw <= 0 || measured <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	ratio := float64(measured) / float64(raw)
	if c.factor == 0 {
		c.factor = ratio
		return
	}
	c.factor += (ratio - c.factor) * calibrateWeight
}

// tokenFactorLocked returns the factor with the "no measurement" case resolved to
// the raw estimate. The caller holds the lock.
func (c *Compiler) tokenFactorLocked() float64 {
	if c.factor <= 0 {
		return 1
	}
	return c.factor
}

// ChildOptions returns the options of this compiler with the session clock
// frozen, so a child research compiler reads the same prompt files and stamps
// the same environment layer byte for byte as the parent.
func (c *Compiler) ChildOptions() Options {
	c.mu.Lock()
	defer c.mu.Unlock()

	out := c.opts
	out.Stamp = c.stamp
	out.TokenFactor = c.factor

	return out
}

// Root returns the project directory this compiler was built for. A project
// switch builds a new compiler, so the root a client reads here is the root the
// running prompt belongs to.
func (c *Compiler) Root() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.opts.Root
}

// Compile builds the plan for one request and records the previous prefix
// hash so analytics can detect cache invalidation.
func (c *Compiler) Compile(tools []provider.ToolSpec, history []provider.Message, tail string) (Plan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	layers, system := c.systemPrompt()
	if c.systemErr != nil {
		return Plan{}, c.systemErr
	}

	toolsJSON := ""
	if len(tools) > 0 {
		var err error
		toolsJSON, err = CanonicalJSON(tools)
		if err != nil {
			return Plan{}, err
		}
	}

	// The factor is the calibration of DESIGN 6.4: it puts the bytes/4 estimate on
	// the engine's tokenizer, so every count in the plan reads as the engine
	// counts it. The raw total stays as the denominator of the next measurement.
	factor := c.tokenFactorLocked()
	raw := EstimateTokens(system) + EstimateTokens(toolsJSON) + EstimateHistoryTokens(history) + EstimateTokens(tail)
	for i := range layers {
		layers[i].Tokens = ScaleTokens(layers[i].Tokens, factor)
	}
	plan := Plan{
		Layers:          layers,
		System:          system,
		SystemTokens:    ScaleTokens(EstimateTokens(system), factor),
		Tools:           tools,
		ToolsJSON:       toolsJSON,
		ToolsTokens:     ScaleTokens(EstimateTokens(toolsJSON), factor),
		History:         history,
		HistoryTokens:   ScaleTokens(EstimateHistoryTokens(history), factor),
		Tail:            tail,
		TailTokens:      ScaleTokens(EstimateTokens(tail), factor),
		Model:           c.opts.Model,
		RawPromptTokens: raw,
		TokenFactor:     factor,
	}
	plan.CacheableTokens = plan.ToolsTokens + plan.SystemTokens
	plan.PromptTokens = plan.SystemTokens + plan.ToolsTokens + plan.HistoryTokens + plan.TailTokens
	if plan.Model.ContextWindow > 0 {
		plan.WindowUsed = float64(plan.PromptTokens) / float64(plan.Model.ContextWindow)
	}
	plan.PrevPrefixHash = c.prev
	plan.PrefixHash = prefixHash(toolsJSON, layers)

	c.prev = plan.PrefixHash
	return plan, nil
}

// systemPrompt returns the compiled system prompt. The prompt files are read
// from disk on the first request of a session and kept in memory after that:
// they are configuration, and reading them per request lets an edit on disk
// move the cached prefix between two turns of one conversation.
func (c *Compiler) systemPrompt() ([]Layer, string) {
	if !c.systemRead {
		c.system, c.systemText, c.systemErr = c.buildSystem()
		c.systemRead = true
	}
	if c.systemErr != nil {
		return nil, ""
	}

	// The plan gets its own slice: a caller that sorts or truncates layers must
	// not damage what the next request of the session reads.
	layers := make([]Layer, len(c.system))
	copy(layers, c.system)

	return layers, c.systemText
}

func (c *Compiler) buildSystem() ([]Layer, string, error) {
	if role := strings.TrimSpace(c.opts.RoleSystem); role != "" {
		layers := c.roleSystem(role)

		return layers, joinLayers(layers), nil
	}
	var layers []Layer
	for _, slot := range slotFiles() {
		for _, scope := range []struct{ name, dir string }{
			{ScopeGlobal, c.opts.GlobalDir},
			{ScopeProject, c.opts.ProjectDir},
		} {
			if scope.dir == "" {
				continue
			}
			path := filepath.Join(scope.dir, slot.file)
			text, found, err := readText(path)
			if err != nil {
				return nil, "", err
			}
			if !found {
				continue
			}
			rendered, err := c.render(text, path, slot.slot)
			if err != nil {
				return nil, "", err
			}
			layers = append(layers, newLayer(slot.slot, scope.name, path, rendered))
		}
	}

	// The style layer opens the system slot ahead of the specialization profile:
	// one of the two scenarios rules the change from the first line, and the
	// specialization conventions below it are written without a size prescription,
	// so neither scenario needs a later layer to overrule it. An empty style
	// is restrained, the default of every project.
	if text := StylePrompt(c.opts.Style); text != "" {
		layers = insertSystemLayer(layers, newPinnedLayer(SlotSystem, ScopeBuiltin,
			"builtin://style/"+styleID(c.opts.Style), text))
	}
	// The specialization profile is the built-in base of the system slot: an authored
	// SYSTEM.md joins after it, the way an authored SYSTEM_HEAD.md replaces the
	// built-in head. A language with no built-in profile adds nothing.
	if text, ok := LangPrompt(c.opts.PrimaryLang); ok {
		layers = insertSystemLayer(layers, newPinnedLayer(SlotSystem, ScopeBuiltin,
			"builtin://system_lang/"+normalizeLang(c.opts.PrimaryLang), text))
	}

	// The append slot has a built-in text of its own: an authored
	// APPEND_SYSTEM.md at any scope replaces it whole, by the same rule the
	// head slot follows.
	if !hasSlot(layers, SlotAppend) {
		layers = append(layers, newLayer(SlotAppend, ScopeBuiltin,
			"builtin://append_system", DefaultAppendSystem))
	}

	// The head slot opens the prompt: the identity text, authored or built-in.
	// The environment facts follow it second and are replaced by nothing: a
	// model needs the project location and the clock whether or not the
	// identity text is authored. An authored SYSTEM_HEAD.md replaces the
	// built-in head whole, and the environment still rides behind it.
	var head, rest []Layer
	for _, layer := range layers {
		if layer.Slot == SlotSystemHead {
			head = append(head, layer)
		} else {
			rest = append(rest, layer)
		}
	}
	if len(head) == 0 {
		head = append(head, newLayer(SlotSystemHead, ScopeBuiltin, "builtin://system_head", DefaultHeadSystem))
	}
	head = append(head, newPinnedLayer(SlotSystemHead, ScopeBuiltin, "builtin://environment", c.env))
	layers = append(head, rest...)
	for _, rel := range c.opts.ContextFiles {
		if c.opts.Root == "" {
			break
		}
		path := filepath.Join(c.opts.Root, rel)
		text, found, err := readText(path)
		if err != nil {
			return nil, "", err
		}
		if !found {
			continue
		}
		// Context files are project data, not authored prompt slots: no
		// template runs on them, so a document that quotes the template
		// syntax verbatim cannot break the request. They ride inside a
		// frame naming the file they came from, so the model sees project
		// data as project data, not as harness-authored instruction.
		layers = append(layers, newLayer(SlotContext, ScopeProject, path, frameContextFile(rel, text)))
	}

	// The project memory snapshot is project data like the context files
	// above, built once per session by the memory of the project: it joins
	// the same slot, after what a human wrote, and carries no template.
	if note := strings.TrimSpace(c.opts.MemoryNote); note != "" {
		layers = append(layers, newPinnedLayer(SlotContext, ScopeProject, "builtin://memory_note", note))
	}

	// The tool protocol is appended after every prompt a human authors, so the
	// files fully own the system prompt and the contract of the tools that
	// edit files stays the harness's own.
	// Feature guidance rides with the tool protocol and never after it: the
	// protocol stays the layer that closes the cached prefix.
	// The fixation rule is built-in and replaces by nothing: it is a rule of the
	// harness, not a feature note, and it rides ahead of the protocol it closes.
	layers = append(layers, newPinnedLayer(SlotTooling, ScopeBuiltin, "builtin://fixation", Fixation))
	layers = append(layers, newPinnedLayer(SlotTooling, ScopeBuiltin, "builtin://memory_recall", MemoryRecall))

	if note := strings.TrimSpace(c.opts.ToolingNote); note != "" {
		layers = append(layers, newPinnedLayer(SlotTooling, ScopeBuiltin, "builtin://tooling_note", note))
	}

	layers = append(layers, newLayer(SlotTooling, ScopeBuiltin, "builtin://tooling", Base))

	return layers, joinLayers(layers), nil
}

// roleSystem is the system prompt of a child run that owns its context: the
// role text opens it, the environment facts follow it second, and the tool
// protocol closes every prompt. Nothing of the parent's prompt rides with it,
// so the run pays for its own, smaller prefix.
func (c *Compiler) roleSystem(role string) []Layer {
	return []Layer{
		newPinnedLayer(SlotSystemHead, ScopeBuiltin, "builtin://role", role),
		newPinnedLayer(SlotSystemHead, ScopeBuiltin, "builtin://environment", c.env),
		newPinnedLayer(SlotTooling, ScopeBuiltin, "builtin://tooling", Base),
	}
}

func (c *Compiler) render(text, path, slot string) (string, error) {
	baseDir := filepath.Dir(path)
	return render(text, c.vars, c.opts.LenientVars, slot, path, baseDir, 0)
}

// DefaultContextFiles returns project files appended to the cacheable prefix.
// The llm-wiki schema is not one of them: it is the operating manual of an
// external extension the harness does not implement, and it cost 1.1 KB of the
// prefix in every session that happened to carry a .llm-wiki directory.
func DefaultContextFiles() []string {
	return []string{"AGENTS.md"}
}

func slotFiles() []struct {
	slot string
	file string
} {
	return []struct {
		slot string
		file string
	}{
		{slot: SlotSystemHead, file: "SYSTEM_HEAD.md"},
		{slot: SlotSystem, file: "SYSTEM.md"},
		{slot: SlotAppend, file: "APPEND_SYSTEM.md"},
	}
}

// joinLayers is the system prompt: the layers in order, one blank line apart.
func joinLayers(layers []Layer) string {
	parts := make([]string, 0, len(layers))
	for _, layer := range layers {
		parts = append(parts, layer.Text)
	}

	return strings.Join(parts, LayerJoin)
}

// frameContextFile wraps a context file in a frame naming the file it came
// from, so the model can tell project data from harness-authored text. The
// body is the file as read, only its trailing newlines trimmed.
func frameContextFile(name, text string) string {
	return "<context_file name=\"" + name + "\">\n" + strings.TrimRight(text, "\n") + "\n</context_file>"
}

// hasSlot reports whether a layer of the slot was authored.
func hasSlot(layers []Layer, slot string) bool {
	for _, layer := range layers {
		if layer.Slot == slot {
			return true
		}
	}

	return false
}

// insertSystemLayer puts a built-in layer first in the system slot, ahead of
// every authored part of it. With no authored system file it goes last of the
// authored layers, which is still ahead of the context files appended later.
func insertSystemLayer(layers []Layer, layer Layer) []Layer {
	for index := range layers {
		// The style layer opens the slot ahead of every other system layer,
		// so a profile inserted here goes after it, not ahead of it.
		if layers[index].Slot == SlotSystem && !strings.HasPrefix(layers[index].Path, "builtin://style/") {
			layers = append(layers, Layer{})
			copy(layers[index+1:], layers[index:])
			layers[index] = layer

			return layers
		}
	}

	return append(layers, layer)
}

// newPinnedLayer is newLayer for built-in content stamped once per session: its
// dates and paths are frozen, so the analytics must not read them as churn.
func newPinnedLayer(slot, scope, path, text string) Layer {
	layer := newLayer(slot, scope, path, text)
	layer.Pinned = true

	return layer
}

func newLayer(slot, scope, path, text string) Layer {
	sum := sha256.Sum256([]byte(text))
	return Layer{
		Slot:      slot,
		Scope:     scope,
		Path:      path,
		Bytes:     len(text),
		Tokens:    EstimateTokens(text),
		Hash:      hex.EncodeToString(sum[:]),
		Cacheable: true,
		Text:      text,
	}
}

func prefixHash(toolsJSON string, layers []Layer) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "tools:%s\n", toolsJSON)
	for _, layer := range layers {
		_, _ = fmt.Fprintf(hash, "%s/%s:%s\n", layer.Slot, layer.Scope, layer.Hash)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// CanonicalJSON serializes a value with object keys sorted, so the bytes are
// stable across runs and safe to include in a cached prompt prefix.
func CanonicalJSON(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encoding canonical JSON: %w", err)
	}
	return string(raw), nil
}

func readText(path string) (string, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("reading prompt file %s: %w", path, err)
	}
	return string(data), true, nil
}

// EstimateTokens approximates token count from byte length. It is calibrated
// against real usage by the core; treat it as an estimate, not a measurement.
func EstimateTokens(text string) int {
	return (len(text) + 3) / 4
}

// EstimateHistoryTokens approximates the cost of a message list, including
// per-message framing overhead. An image is priced at the flat figure an
// endpoint charges for one, because its bytes are not text the estimator sees.
func EstimateHistoryTokens(messages []provider.Message) int {
	total := 0
	for _, msg := range messages {
		total += EstimateTokens(msg.Content) + EstimateTokens(msg.Thinking) + 4 + len(msg.Images)*provider.ImageTokenCost
		for _, call := range msg.ToolCalls {
			total += EstimateTokens(call.Name+string(call.Args)) + 4
		}
	}
	return total
}

// ScaleTokens puts an estimate on the engine's tokenizer. A factor of 1, or one
// the compiler never measured, leaves the number as it stands, so an
// uncalibrated session reports the raw estimate. Analytics weight one history
// entry with the same estimate the compiler priced the whole prompt with, so it
// scales through this function too.
func ScaleTokens(tokens int, factor float64) int {
	if factor <= 0 {
		factor = 1
	}
	if factor == 1 || tokens <= 0 {
		return tokens
	}
	return int(float64(tokens)*factor + 0.5)
}
