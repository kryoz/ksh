package tui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"

	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// Thinking blocks are collapsed by default: reasoning is long, and streaming it
// into the transcript buries the answer the model is writing.
const (
	thinkingKeyHelp = "ctrl+t"
)

// Layout sizes of the TUI, in terminal lines.
const (
	inputHeight  = 3
	statusHeight = 1
	noticeHeight = 1
	// linePrompt is the input marker of the non-terminal line mode.
	linePrompt = "> "
)

// The transcript is trimmed past this size: the viewport re-paginates its whole
// content on every update, so an unbounded transcript would cost a full copy
// per streamed token.
const maxTranscriptBytes = 256 << 10

// Keys of pending commands, stored per command id so a response is rendered by
// the command that asked for it.
const (
	pendingInspector     = "inspector"
	pendingListModels    = "list_models"
	pendingSetModel      = "set_model"
	pendingBash          = "bash"
	pendingAbort         = "abort"
	pendingNewSession    = "new_session"
	pendingListSessions  = "list_sessions"
	pendingResumeSession = "resume_session"
)

// Options configures Run.
type Options struct {
	// Command spawns the backend, e.g. {"ksh", "serve", "--stdio"}.
	Command []string
	// Title is shown in the status bar until the core reports its model.
	Title string
	// Stdin and Stdout are the terminal the UI renders to. Defaults: os.Stdin,
	// os.Stdout.
	Stdin  io.Reader
	Stdout io.Writer
}

// keyMap holds the bindings the chat owns; the input keeps everything else.
type keyMap struct {
	Abort        key.Binding
	Quit         key.Binding
	Submit       key.Binding
	Thinking     key.Binding
	Complete     key.Binding
	CompleteBack key.Binding
	MenuUp       key.Binding
	MenuDown     key.Binding
	Cancel       key.Binding
}

// newKeyMap returns the chat bindings.
func newKeyMap() keyMap {
	return keyMap{
		Abort:        key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "abort turn, quit when idle")),
		Quit:         key.NewBinding(key.WithKeys("ctrl+d"), key.WithHelp("ctrl+d", "quit")),
		Submit:       key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "submit")),
		Thinking:     key.NewBinding(key.WithKeys("ctrl+t"), key.WithHelp("ctrl+t", "expand or collapse thinking")),
		Complete:     key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "complete, cycle the menu")),
		CompleteBack: key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "cycle the menu back")),
		MenuUp:       key.NewBinding(key.WithKeys("up"), key.WithHelp("up", "previous completion")),
		MenuDown:     key.NewBinding(key.WithKeys("down"), key.WithHelp("down", "next completion")),
		Cancel:       key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close the completion menu")),
	}
}

// status is everything the one-line status bar shows.
type status struct {
	modelID  string
	running  bool
	steer    int
	followUp int
	usage    provider.Usage
	// turns and stopReason are the last turn's facts, which the status bar
	// carries instead of the transcript.
	turns      int
	stopReason string
	// generating names the tool call the model is writing, with how much of
	// its arguments has arrived: the one place a long write is visible.
	generating string
}

// analyzeResponse is the data of an analyze_request response.
type analyzeResponse struct {
	Report  analysis.Report `json:"report"`
	Verdict string          `json:"verdict"`
}

// bashResponse is the data of a bash response.
type bashResponse struct {
	Output  string `json:"output"`
	IsError bool   `json:"is_error"`
}

// setModelResponse is the data of a set_model response.
type setModelResponse struct {
	Model string `json:"model"`
}

// newSessionResponse is the data of a new_session response.
type newSessionResponse struct {
	SessionPath string `json:"session_path"`
}

// listSessionsResponse is the data of a list_sessions response.
type listSessionsResponse struct {
	Sessions []session.Summary `json:"sessions"`
}

// resumeSessionResponse is the data of a resume_session response.
type resumeSessionResponse struct {
	SessionPath string `json:"session_path"`
}

// eventMsg carries one protocol event into the bubbletea loop.
type eventMsg struct{ event protocol.Event }

// responseMsg carries one protocol response into the bubbletea loop.
type responseMsg struct{ response protocol.Response }

// streamEndMsg reports that the backend closed the record stream.
type streamEndMsg struct{}

// lineCommandTimeout bounds how long line mode waits for a slash command
// response before giving up and continuing.
const lineCommandTimeout = 5 * time.Second

// linePrinter renders protocol traffic as plain text for non-terminal output.
type linePrinter struct {
	out     io.Writer
	pending map[string]string
	// sessions is the list the last /resume showed, guarded by pmu: the pump
	// writes it when the response arrives, the input loop reads it on the next
	// "/resume <number>".
	sessions []session.Summary
	settled  chan struct{}
	idle     chan struct{}
	seq      int

	pmu sync.Mutex

	mu  sync.Mutex
	err error
}

// backend is the child process and its protocol client.
type backend struct {
	command *exec.Cmd
	client  *Client
}

// Model is the bubbletea model of the ksh chat UI: a scrolling transcript, a
// multi-line input and a status bar.
type Model struct {
	client   *Client
	keys     keyMap
	viewport viewport.Model
	input    textarea.Model

	blocks   []block
	size     int
	status   status
	pending  map[string]string
	bashArgs map[string]string
	seq      int
	notice   string
	quitting bool

	// thinkingExpanded is the ctrl+t preference: new reasoning blocks start
	// open when the user has asked to read reasoning, collapsed otherwise.
	thinkingExpanded bool

	// sessions is the list the last /resume showed, kept so "/resume 3" can
	// resolve a number into the path that command takes.
	sessions []session.Summary

	// menu is the open Tab completion of the slash commands.
	menu menu
	// termHeight is the terminal height the viewport was last fitted to: the
	// menu takes its lines from the transcript, so the fit is recomputed when
	// the menu opens or closes.
	termHeight int
}

// eventCmd waits for the next event and delivers it as a message. The program
// parks the wait in its own goroutine, and it ends when the stream closes.
func eventCmd(events <-chan protocol.Event) tea.Cmd {
	return func() tea.Msg {
		event, ok := <-events
		if !ok {
			return streamEndMsg{}
		}
		return eventMsg{event: event}
	}
}

// responseCmd waits for the next response and delivers it as a message.
func responseCmd(responses <-chan protocol.Response) tea.Cmd {
	return func() tea.Msg {
		response, ok := <-responses
		if !ok {
			return streamEndMsg{}
		}
		return responseMsg{response: response}
	}
}

// newModel returns a Model wired to client.
func newModel(client *Client, title string) Model {
	input := textarea.New()
	input.Prompt = glyphUser + " "
	input.FocusedStyle.Prompt = colorStyle(colorAccent)
	input.BlurredStyle.Prompt = colorStyle(colorDim)
	input.Placeholder = "ask ksh, or /help for commands"
	input.ShowLineNumbers = false
	// Enter submits, so a newline needs its own binding.
	input.KeyMap.InsertNewline.SetKeys("alt+enter")
	input.SetHeight(inputHeight)
	input.Focus()

	return Model{
		client:   client,
		keys:     newKeyMap(),
		viewport: viewport.New(80, 24),
		input:    input,
		pending:  make(map[string]string),
		bashArgs: make(map[string]string),
		status:   status{modelID: title},
	}
}

// Init starts listening to the protocol streams.
func (m Model) Init() tea.Cmd {
	return tea.Batch(
		eventCmd(m.client.Events()),
		responseCmd(m.client.Responses()),
	)
}

// Update handles one message.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg)
		return m, nil
	case eventMsg:
		return m, m.handleEvent(msg.event)
	case responseMsg:
		return m, m.handleResponse(msg.response)
	case streamEndMsg:
		m.notice = "backend stream closed"
		m.quitting = true
		return m, tea.Quit
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

// resize fits the viewport and the input to the terminal.
func (m *Model) resize(msg tea.WindowSizeMsg) {
	m.termHeight = msg.Height
	m.viewport.Width = msg.Width
	m.input.SetWidth(msg.Width)
	m.layout()
}

// layout fits the viewport to the terminal: an open completion menu takes its
// lines from the transcript, so the input and the status bar never move.
func (m *Model) layout() {
	if m.termHeight == 0 {
		return
	}
	m.viewport.Height = max(m.termHeight-inputHeight-statusHeight-noticeHeight-m.menuHeight(), 1)
	m.refresh()
}

// handleKey routes keys: the chat bindings first, everything else to the input.
// An open completion menu owns the keys that drive it.
func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.menu.open() {
		return m.handleMenuKey(msg)
	}

	switch {
	case key.Matches(msg, m.keys.Abort):
		if !m.status.running {
			m.quitting = true
			return m, tea.Quit
		}
		m.send(protocol.CmdAbort, pendingAbort, nil)
		m.notice = "abort requested"
		return m, nil
	case key.Matches(msg, m.keys.Quit):
		m.quitting = true
		return m, tea.Quit
	case key.Matches(msg, m.keys.Thinking):
		m.toggleThinking()
		return m, nil
	case key.Matches(msg, m.keys.Complete):
		m.openCompletion()
		return m, nil
	case key.Matches(msg, m.keys.Submit):
		return m, m.submit()
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

// handleMenuKey drives the open completion menu: tab and shift+tab cycle it,
// the arrows move the selection, enter keeps the completion, escape closes it.
// Any other key closes the menu and goes through the normal path, so typing
// never gets lost behind it.
func (m Model) handleMenuKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Complete):
		m.cycleCompletion()
		return m, nil
	case key.Matches(msg, m.keys.CompleteBack):
		m.menu.up()
		m.applyCompletion(m.menu.selected())
		return m, nil
	case key.Matches(msg, m.keys.MenuUp):
		m.menu.up()
		m.applyCompletion(m.menu.selected())
		return m, nil
	case key.Matches(msg, m.keys.MenuDown):
		m.menu.down()
		m.applyCompletion(m.menu.selected())
		return m, nil
	case key.Matches(msg, m.keys.Submit):
		return m, m.acceptCompletion()
	case key.Matches(msg, m.keys.Cancel):
		m.closeMenu()
		return m, nil
	}

	m.closeMenu()
	return m.handleKey(msg)
}

// submit sends the input: a slash command runs locally, anything else becomes a
// prompt. Submitting while a turn runs steers it, which is how the core treats
// a prompt on a busy agent, so the input stays live during a run.
func (m *Model) submit() tea.Cmd {
	text := strings.TrimSpace(m.input.Value())
	if text == "" {
		return nil
	}
	m.input.Reset()
	m.closeMenu()

	if strings.HasPrefix(text, "/") {
		return m.runSlash(text)
	}

	m.appendUser(text)
	m.send(protocol.CmdPrompt, "", protocol.PromptParams{Message: text})
	m.status.running = true
	return nil
}

// runSlash handles the client-side slash commands.
func (m *Model) runSlash(text string) tea.Cmd {
	name, args, _ := strings.Cut(strings.TrimPrefix(text, "/"), " ")
	args = strings.TrimSpace(args)

	switch name {
	case "inspector":
		m.send(protocol.CmdAnalyzeRequest, pendingInspector, protocol.AnalyzeParams{DryRun: true})
	case "model":
		if args == "" {
			m.notice = "usage: /model <id>"
			return nil
		}
		m.send(protocol.CmdSetModel, pendingSetModel, protocol.SetModelParams{Model: args})
	case "models":
		m.send(protocol.CmdListModels, pendingListModels, nil)
	case "bash":
		if args == "" {
			m.notice = "usage: /bash <command>"
			return nil
		}
		id := m.send(protocol.CmdBash, pendingBash, protocol.BashParams{Command: args})
		m.bashArgs[id] = args
	case "new":
		m.send(protocol.CmdNewSession, pendingNewSession, nil)
	case "resume":
		m.resume(args)
	case "abort":
		m.send(protocol.CmdAbort, pendingAbort, nil)
	case "help":
		m.appendRaw(helpText())
	case "quit", "exit":
		m.quitting = true
		return tea.Quit
	default:
		m.notice = fmt.Sprintf("unknown command: /%s", name)
	}
	return nil
}

// resume lists the sessions of this project, or opens the numbered entry of the
// list the last /resume showed: "/resume" shows the picker, "/resume 3" opens
// the third session. The cached list is dropped on a new /resume, so a number
// is never resolved against a list the user cannot see.
func (m *Model) resume(args string) {
	if args == "" {
		m.sessions = nil
		m.send(protocol.CmdListSessions, pendingListSessions, nil)
		return
	}
	pos, err := strconv.Atoi(args)
	if err != nil || pos < 1 || pos > len(m.sessions) {
		m.notice = "usage: /resume lists sessions, /resume <number> opens one"
		return
	}

	m.send(protocol.CmdResumeSession, pendingResumeSession,
		protocol.ResumeSessionParams{Path: m.sessions[pos-1].Path})
}

// send marshals params and fires one command, remembering its id when the
// response needs a specific renderer. It returns the id, so a caller can keep
// the request that belongs to it.
func (m *Model) send(command, pending string, params any) string {
	var raw json.RawMessage
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			m.notice = fmt.Sprintf("encoding %s params: %v", command, err)
			return ""
		}
		raw = encoded
	}

	m.seq++
	id := fmt.Sprintf("%s-%d", command, m.seq)
	if pending != "" {
		m.pending[id] = pending
	}

	if err := m.client.Send(protocol.Command{ID: id, Type: command, Params: raw}); err != nil {
		m.notice = fmt.Sprintf("sending %s: %v", command, err)
	}
	return id
}

// handleEvent applies one protocol event to the transcript and the status.
func (m *Model) handleEvent(event protocol.Event) tea.Cmd {
	switch event.Type {
	case protocol.EventAgentStart, protocol.EventTurnStart:
		m.status.running = true
		m.closeThinking()
	case protocol.EventTextDelta:
		var data protocol.TextDeltaData
		if decodeData(event.Data, &data) {
			m.closeThinking()
			m.appendAssistant(data.Text)
		}
	case protocol.EventThinkingDelta:
		var data protocol.ThinkingDeltaData
		if decodeData(event.Data, &data) {
			m.appendThinking(data.Thinking)
		}
	case protocol.EventToolCallDelta:
		var data protocol.ToolCallDeltaData
		if decodeData(event.Data, &data) {
			m.status.generating = generatingSummary(data)
		}
	case protocol.EventToolStart:
		var data protocol.ToolStartData
		if decodeData(event.Data, &data) {
			m.closeThinking()
			m.status.generating = ""
			m.appendTool(data.ID, data.Name, data.Args)
		}
	case protocol.EventToolUpdate:
		var data protocol.ToolUpdateData
		if decodeData(event.Data, &data) {
			m.updateTool(data.ID, data.Text)
		}
	case protocol.EventToolEnd:
		var data protocol.ToolEndData
		if decodeData(event.Data, &data) {
			m.closeThinking()
			m.finishTool(data.ID, data.Name, data.Content, data.IsError)
		}
	case protocol.EventTurnEnd:
		var data protocol.TurnEndData
		if decodeData(event.Data, &data) {
			m.status.turns++
			m.status.stopReason = data.StopReason
			var usage provider.Usage
			if decodeData(data.Usage, &usage) {
				m.status.usage = usage
			}
		}
	case protocol.EventCacheReport:
		var data protocol.CacheReportData
		if decodeData(event.Data, &data) {
			var usage provider.Usage
			if decodeData(data.Usage, &usage) {
				m.status.usage = usage
			}
		}
	case protocol.EventQueueUpdate:
		var data protocol.QueueUpdateData
		if decodeData(event.Data, &data) {
			m.status.steer, m.status.followUp = data.Steer, data.FollowUp
		}
	case protocol.EventModelChange:
		var data protocol.ModelChangeData
		if decodeData(event.Data, &data) {
			m.status.modelID = data.Model
		}
	case protocol.EventLog:
		var data protocol.LogData
		if decodeData(event.Data, &data) && (data.Level == "error" || data.Level == "warn") {
			m.appendMeta(data.Level + ": " + data.Message)
		}
	case protocol.EventAgentEnd:
		m.status.generating = ""
		m.status.running = false
	case protocol.EventAgentSettled:
		// Settled is the real end of work: the prompt response only means
		// "accepted", so the run state clears here.
		m.status.running = false
		m.status.steer, m.status.followUp = 0, 0
		m.closeThinking()
	}
	return eventCmd(m.client.Events())
}

// handleResponse renders one response with the renderer its command asked for,
// matched by id because responses arrive out of order.
func (m *Model) handleResponse(response protocol.Response) tea.Cmd {
	kind := m.pending[response.ID]
	delete(m.pending, response.ID)

	if !response.Success {
		m.notice = fmt.Sprintf("%s failed: %s", response.Command, responseMessage(response))
		return responseCmd(m.client.Responses())
	}

	switch kind {
	case pendingInspector:
		var data analyzeResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(renderReport(data.Report))
		}
	case pendingListModels:
		var models []provider.Model
		if decodeData(response.Data, &models) {
			m.appendRaw(renderModels(models))
		}
	case pendingBash:
		var data bashResponse
		if decodeData(response.Data, &data) {
			m.appendToolCard("bash", m.bashArgs[response.ID], data.Output, data.IsError)
		}
		delete(m.bashArgs, response.ID)
	case pendingSetModel:
		var data setModelResponse
		if decodeData(response.Data, &data) {
			m.status.modelID = data.Model
			m.notice = fmt.Sprintf("model set to %s", data.Model)
		}
	case pendingAbort:
		m.notice = "abort sent"
	case pendingNewSession:
		var data newSessionResponse
		if decodeData(response.Data, &data) {
			m.clearTranscript()
			m.appendMeta("new session " + data.SessionPath)
			m.notice = "new session started"
		}
	case pendingListSessions:
		var data listSessionsResponse
		if decodeData(response.Data, &data) {
			m.sessions = data.Sessions
			m.appendRaw(renderSessions(data.Sessions))
		}
	case pendingResumeSession:
		var data resumeSessionResponse
		if decodeData(response.Data, &data) {
			m.clearTranscript()
			m.appendMeta("resumed " + data.SessionPath)
			m.notice = "session resumed"
		}
	}
	return responseCmd(m.client.Responses())
}

// refresh re-renders the transcript into the viewport. Blocks are stored raw
// and styled here, so a resize re-wraps them and ctrl+t re-opens reasoning
// without touching the stored text.
func (m *Model) refresh() {
	m.viewport.SetContent(renderBlocks(m.blocks, m.viewport.Width, true))
	m.viewport.GotoBottom()
}

// lastBlock is the tail of the transcript, the block a stream appends to.
func (m *Model) lastBlock() *block {
	if len(m.blocks) == 0 {
		return nil
	}
	return &m.blocks[len(m.blocks)-1]
}

// appendBlock adds one block and repaints the transcript.
func (m *Model) appendBlock(entry block) {
	m.blocks = append(m.blocks, entry)
	m.size += blockSize(entry)
	m.trim()
	m.refresh()
}

// appendUser echoes a submitted prompt.
func (m *Model) appendUser(text string) {
	m.appendBlock(block{kind: blockUser, text: text})
}

// appendAssistant streams answer text into the open assistant block: one
// answer is one block, so a tool call in the middle opens the next one.
func (m *Model) appendAssistant(text string) {
	if last := m.lastBlock(); last == nil || last.kind != blockText {
		m.appendBlock(block{kind: blockText, text: text})
		return
	}

	m.lastBlock().text += text
	m.size += len(text)
	m.trim()
	m.refresh()
}

// appendMeta is a harness note: a warning, a turn line.
func (m *Model) appendMeta(text string) {
	m.appendBlock(block{kind: blockMeta, text: text})
}

// appendRaw is pre-rendered output: the inspector report, the model list.
func (m *Model) appendRaw(text string) {
	m.appendBlock(block{kind: blockRaw, text: text})
}

// appendTool opens a tool card, the row a running call updates in place. A
// groupable call joins the group at the tail instead of opening its own card.
func (m *Model) appendTool(id, name string, args json.RawMessage) {
	call := toolCall{id: id, name: name, args: args, state: toolRunning, started: time.Now()}
	if groupableTool(name) {
		// A group takes calls while it is the tail of the transcript: any other
		// block seals it, so a group is exactly one run of consecutive calls.
		if last := m.lastBlock(); last != nil && last.kind == blockToolGroup {
			last.tools = append(last.tools, call)
			m.size += blockSize(block{tools: []toolCall{call}})
			m.trim()
			m.refresh()
			return
		}
		m.appendBlock(block{kind: blockToolGroup, tools: []toolCall{call}})
		return
	}
	m.appendBlock(block{kind: blockTool, tool: call})
}

// appendToolCard renders a client-side command, the /bash slash command, as the
// same card the agent's tools get.
func (m *Model) appendToolCard(name, command, content string, isError bool) {
	args, _ := json.Marshal(map[string]string{"command": command})
	now := time.Now()
	m.appendBlock(block{
		kind: blockTool,
		tool: toolCall{name: name, args: args, content: content, state: stateOf(isError), started: now, ended: now},
	})
}

// updateTool records one streaming progress line of a running call.
func (m *Model) updateTool(id, text string) {
	tool := m.runningTool(id)
	if tool == nil {
		return
	}
	tool.progress = oneLine(text, previewRunes)
	m.refresh()
}

// finishTool settles a tool card with its result.
func (m *Model) finishTool(id, name, content string, isError bool) {
	tool := m.runningTool(id)
	if tool == nil {
		m.appendBlock(block{
			kind: blockTool,
			tool: toolCall{id: id, name: name, content: content, state: stateOf(isError), started: time.Now(), ended: time.Now()},
		})
		return
	}

	tool.state = stateOf(isError)
	tool.content = content
	tool.progress = ""
	tool.ended = time.Now()
	m.size += len(content)
	m.trim()
	m.refresh()
}

// runningTool is the open card of a call, matched by id. A result whose start
// event was never seen renders as a new card instead of being dropped.
func (m *Model) runningTool(id string) *toolCall {
	for index := len(m.blocks) - 1; index >= 0; index-- {
		entry := &m.blocks[index]
		switch entry.kind {
		case blockTool:
			if entry.tool.state != toolRunning {
				continue
			}
			if id == "" || entry.tool.id == id {
				return &entry.tool
			}
		case blockToolGroup:
			for at := len(entry.tools) - 1; at >= 0; at-- {
				tool := &entry.tools[at]
				if tool.state != toolRunning {
					continue
				}
				if id == "" || tool.id == id {
					return tool
				}
			}
		}
	}
	return nil
}

// stateOf maps a tool outcome onto the state chip of its card.
func stateOf(isError bool) toolState {
	if isError {
		return toolError
	}
	return toolDone
}

// blockSize is the footprint of a block on the transcript budget.
func blockSize(entry block) int {
	size := len(entry.text) + len(entry.tool.content) + len(entry.tool.progress) + len(entry.tool.args)
	for _, tool := range entry.tools {
		size += len(tool.content) + len(tool.progress) + len(tool.args)
	}
	return size
}

// trim drops the oldest blocks past the budget: the viewport re-paginates its
// whole content on every update, so an unbounded transcript would cost a full
// copy per streamed token.
func (m *Model) trim() {
	for m.size > maxTranscriptBytes && len(m.blocks) > 1 {
		m.size -= blockSize(m.blocks[0])
		m.blocks = m.blocks[1:]
	}
}

// clearTranscript empties the transcript and the per-conversation state shown
// in the status bar. It backs a new session: the old conversation is gone from
// the model's context, so showing it on screen would be a lie.
func (m *Model) clearTranscript() {
	m.blocks = nil
	m.size = 0
	m.status.usage = provider.Usage{}
	m.status.steer, m.status.followUp = 0, 0
	m.status.turns, m.status.stopReason, m.status.generating = 0, "", ""
	m.viewport.SetContent("")
}

// appendThinking streams one reasoning chunk into the live thinking block.
func (m *Model) appendThinking(text string) {
	if last := m.lastBlock(); last == nil || last.kind != blockThinking || !last.live {
		m.appendBlock(block{
			kind:    blockThinking,
			text:    text,
			live:    true,
			open:    m.thinkingExpanded,
			started: time.Now(),
		})
		return
	}

	m.lastBlock().text += text
	m.size += len(text)
	m.trim()
	m.refresh()
}

// closeThinking ends the live reasoning block: its head becomes "Thought for Ns".
func (m *Model) closeThinking() {
	last := m.lastBlock()
	if last == nil || last.kind != blockThinking || !last.live {
		return
	}

	last.live = false
	last.ended = time.Now()
	m.refresh()
}

// toggleThinking opens every reasoning block, or collapses them back: ctrl+t is
// one preference over the whole transcript, not per block.
func (m *Model) toggleThinking() {
	m.thinkingExpanded = !m.thinkingExpanded
	for index := range m.blocks {
		if m.blocks[index].kind == blockThinking {
			m.blocks[index].open = m.thinkingExpanded
		}
	}
	m.refresh()
}

// oneLine flattens text to a single line of at most limit runes. A limit below
// one keeps the whole text.
func oneLine(text string, limit int) string {
	flattened := strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " ")), " ")
	runes := []rune(flattened)
	if limit >= 0 && len(runes) > limit {
		return string(runes[:limit]) + "..."
	}

	return flattened
}

// startBackend spawns the backend and connects a Client to its stdio. stderr
// receives the child diagnostics; pass nil to discard them.
func startBackend(ctx context.Context, command []string, stderr io.Writer) (*backend, error) {
	if len(command) == 0 {
		return nil, errors.New("tui: backend command is required")
	}

	child := exec.CommandContext(ctx, command[0], command[1:]...)
	child.Stderr = stderr

	stdin, err := child.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("creating backend stdin: %w", err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("creating backend stdout: %w", err)
	}
	if err := child.Start(); err != nil {
		return nil, fmt.Errorf("starting backend %q: %w", command[0], err)
	}

	return &backend{command: child, client: NewClient(stdout, stdin)}, nil
}

// shutdown closes the protocol pipes so the backend sees EOF on its stdin, then
// kills and reaps it. Client.Close returns once its read loop is done, which is
// what makes it safe to reap the child afterwards.
func (b *backend) shutdown() error {
	// Pipe close errors on the way out are not actionable: the process is
	// going away anyway.
	_ = b.client.Close()

	var err error
	if process := b.command.Process; process != nil {
		if killErr := process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			err = errors.Join(err, fmt.Errorf("killing backend: %w", killErr))
		}
	}
	if waitErr := b.command.Wait(); waitErr != nil {
		var exit *exec.ExitError
		if !errors.As(waitErr, &exit) {
			err = errors.Join(err, fmt.Errorf("waiting for backend: %w", waitErr))
		}
	}
	return err
}

// Run spawns the backend as a child process and drives the chat UI against it.
// On a terminal it runs the bubbletea program; on a non-terminal stdout it runs
// a plain line mode, so the package stays usable in CI. A writer that is not an
// *os.File counts as a non-terminal. In both modes the child is killed when Run
// returns.
func Run(ctx context.Context, opts Options) (err error) {
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}

	// Backend diagnostics go to stderr only in line mode: in the TUI they
	// would scribble over the alternate screen.
	var backendStderr io.Writer
	if !isTerminal(opts.Stdout) {
		backendStderr = os.Stderr
	}

	child, startErr := startBackend(ctx, opts.Command, backendStderr)
	if startErr != nil {
		return startErr
	}
	defer func() {
		err = errors.Join(err, child.shutdown())
	}()

	if isTerminal(opts.Stdout) {
		return runProgram(ctx, child.client, opts)
	}
	return runLineMode(ctx, child.client, opts)
}

// runProgram runs the interactive bubbletea program.
func runProgram(ctx context.Context, client *Client, opts Options) error {
	program := tea.NewProgram(
		newModel(client, opts.Title),
		tea.WithContext(ctx),
		tea.WithInput(opts.Stdin),
		tea.WithOutput(opts.Stdout),
		tea.WithAltScreen(),
	)
	if _, err := program.Run(); err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		return fmt.Errorf("running tui program: %w", err)
	}
	return nil
}

// runLineMode is the non-interactive mode: it prints a prompt marker, sends
// every input line, and streams text deltas to stdout. The pump goroutine owns
// all output and ends when the client streams close, which this function
// triggers before returning.
func runLineMode(ctx context.Context, client *Client, opts Options) error {
	printer := &linePrinter{
		out:     opts.Stdout,
		pending: make(map[string]string),
		settled: make(chan struct{}, 1),
		idle:    make(chan struct{}, 1),
	}

	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		printer.pump(ctx, client)
	}()

	printer.prompt()

	var err error
	scanner := bufio.NewScanner(opts.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)

scan:
	for scanner.Scan() {
		text := strings.TrimSpace(scanner.Text())
		switch text {
		case "":
		case "/quit", "/exit":
			break scan
		default:
			if printer.submit(client, text) {
				select {
				case <-printer.settled:
				case <-ctx.Done():
					err = ctx.Err()
				}
			} else {
				printer.waitPending()
			}
		}
		printer.prompt()
	}
	err = errors.Join(err, scanner.Err())

	// Slash commands are answered asynchronously: drain them before closing,
	// otherwise a piped "/inspector | /quit" exits with no output.
	printer.waitPending()

	// Closing the client ends both streams, which is what stops the pump.
	_ = client.Close()
	<-pumpDone
	return errors.Join(err, printer.writeError())
}

// print writes rendered text, keeping the first failure for Run to report. The
// lock is needed because the input loop prints the marker while the pump prints
// the answer.
func (l *linePrinter) print(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.err != nil {
		return
	}
	if _, err := io.WriteString(l.out, text); err != nil {
		l.err = fmt.Errorf("writing line mode output: %w", err)
	}
}

// printf renders and writes one formatted line.
func (l *linePrinter) printf(format string, args ...any) {
	l.print(fmt.Sprintf(format, args...))
}

// prompt prints the input marker.
func (l *linePrinter) prompt() {
	l.print(linePrompt)
}

// writeError returns the first output failure.
func (l *linePrinter) writeError() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// submit sends one line: a slash command runs locally, anything else becomes a
// prompt. It reports whether the caller should wait for the turn to settle.
func (l *linePrinter) submit(client *Client, text string) bool {
	l.seq++
	id := fmt.Sprintf("line-%d", l.seq)

	if !strings.HasPrefix(text, "/") {
		l.printf("\n%s%s\n", userMarker, text)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdPrompt, Params: paramsOf(protocol.PromptParams{Message: text})})
		return true
	}

	name, args, _ := strings.Cut(strings.TrimPrefix(text, "/"), " ")
	args = strings.TrimSpace(args)
	switch name {
	case "inspector":
		l.setPending(id, pendingInspector)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdAnalyzeRequest, Params: paramsOf(protocol.AnalyzeParams{DryRun: true})})
	case "model":
		l.setPending(id, pendingSetModel)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdSetModel, Params: paramsOf(protocol.SetModelParams{Model: args})})
	case "models":
		l.setPending(id, pendingListModels)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdListModels})
	case "new":
		l.setPending(id, pendingNewSession)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdNewSession})
	case "resume":
		l.resume(client, id, args)
	case "bash":
		l.printf("\n[bash] $ %s\n", oneLine(args, -1))
		l.setPending(id, pendingBash)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdBash, Params: paramsOf(protocol.BashParams{Command: args})})
	default:
		l.printf("unknown command: /%s\n", name)
	}
	return false
}

// resume lists the sessions of this project, or opens the numbered entry of the
// list the last /resume showed. The cached list is dropped on a new /resume, so
// a number is never resolved against a list no longer on screen.
func (l *linePrinter) resume(client *Client, id, args string) {
	if args == "" {
		l.pmu.Lock()
		l.sessions = nil
		l.pmu.Unlock()
		l.setPending(id, pendingListSessions)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdListSessions})
		return
	}

	pos, err := strconv.Atoi(args)
	l.pmu.Lock()
	list := l.sessions
	l.pmu.Unlock()
	if err != nil || pos < 1 || pos > len(list) {
		l.printf("usage: /resume lists sessions, /resume <number> opens one\n")
		return
	}

	l.setPending(id, pendingResumeSession)
	l.send(client, protocol.Command{ID: id, Type: protocol.CmdResumeSession,
		Params: paramsOf(protocol.ResumeSessionParams{Path: list[pos-1].Path})})
}

// send fires one command and reports a transport failure on the output.
func (l *linePrinter) send(client *Client, command protocol.Command) {
	if err := client.Send(command); err != nil {
		l.printf("[error] %s: %v\n", command.Type, err)
	}
}

// pump reads both protocol streams until the events stream closes, which
// happens on client close, or the context ends.
func (l *linePrinter) pump(ctx context.Context, client *Client) {
	events := client.Events()
	responses := client.Responses()
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			l.printEvent(event)
		case response, ok := <-responses:
			if !ok {
				responses = nil
				continue
			}
			l.printResponse(response)
		}
	}
}

// printEvent renders the events a CI log needs: answer text, tool lines,
// model changes and problems.
func (l *linePrinter) printEvent(event protocol.Event) {
	switch event.Type {
	case protocol.EventTextDelta:
		var data protocol.TextDeltaData
		if decodeData(event.Data, &data) {
			l.print(data.Text)
		}
	case protocol.EventToolStart:
		var data protocol.ToolStartData
		if decodeData(event.Data, &data) {
			l.printf("\n[tool] %s\n", data.Name)
		}
	case protocol.EventToolEnd:
		var data protocol.ToolEndData
		if decodeData(event.Data, &data) {
			l.printf("[done] %s: %s\n", data.Name, firstLine(data.Content, previewRunes))
		}
	case protocol.EventModelChange:
		var data protocol.ModelChangeData
		if decodeData(event.Data, &data) {
			l.printf("[model] %s\n", data.Model)
		}
	case protocol.EventLog:
		var data protocol.LogData
		if decodeData(event.Data, &data) && (data.Level == "error" || data.Level == "warn") {
			l.printf("[%s] %s\n", data.Level, data.Message)
		}
	case protocol.EventAgentSettled:
		l.print("\n")
		l.turnSettled()
	}
}

// printResponse renders a response of a command the line mode registered a
// renderer for.
func (l *linePrinter) printResponse(response protocol.Response) {
	kind := l.takePending(response.ID)

	if !response.Success {
		l.printf("[error] %s: %s\n", response.Command, responseMessage(response))
		return
	}

	switch kind {
	case pendingInspector:
		var data analyzeResponse
		if decodeData(response.Data, &data) {
			l.print(renderReportPlain(data.Report))
		}
	case pendingListModels:
		var models []provider.Model
		if decodeData(response.Data, &models) {
			l.print(renderModels(models))
		}
	case pendingBash:
		var data bashResponse
		if decodeData(response.Data, &data) {
			limit := previewLinesCollapsed
			if data.IsError {
				limit = previewLinesError
			}
			l.print(trimmedLines(data.Output, limit) + "\n")
		}
	case pendingSetModel:
		var data setModelResponse
		if decodeData(response.Data, &data) {
			l.printf("[model] %s\n", data.Model)
		}
	case pendingNewSession:
		var data newSessionResponse
		if decodeData(response.Data, &data) {
			l.printf("[new session] %s\n", data.SessionPath)
		}
	case pendingListSessions:
		var data listSessionsResponse
		if decodeData(response.Data, &data) {
			l.pmu.Lock()
			l.sessions = data.Sessions
			l.pmu.Unlock()
			l.print(renderSessions(data.Sessions))
		}
	case pendingResumeSession:
		var data resumeSessionResponse
		if decodeData(response.Data, &data) {
			l.printf("[resume] %s\n", data.SessionPath)
		}
	}
}

// setPending registers the response renderer for one command id.
func (l *linePrinter) setPending(id, kind string) {
	l.pmu.Lock()
	l.pending[id] = kind
	l.pmu.Unlock()
}

// takePending removes and returns the renderer kind for one id, signalling
// waitPending once nothing is outstanding.
func (l *linePrinter) takePending(id string) string {
	l.pmu.Lock()
	kind := l.pending[id]
	delete(l.pending, id)
	empty := len(l.pending) == 0
	l.pmu.Unlock()

	if empty {
		select {
		case l.idle <- struct{}{}:
		default:
		}
	}
	return kind
}

// waitPending blocks until every sent command has its response, bounded so a
// dead backend cannot hang a piped run.
func (l *linePrinter) waitPending() {
	for l.outstanding() > 0 {
		select {
		case <-l.idle:
		case <-time.After(lineCommandTimeout):
			return
		}
	}
}

func (l *linePrinter) outstanding() int {
	l.pmu.Lock()
	defer l.pmu.Unlock()
	return len(l.pending)
}

// turnSettled wakes the input loop without blocking the pump when nobody is
// waiting.
func (l *linePrinter) turnSettled() {
	select {
	case l.settled <- struct{}{}:
	default:
	}
}

// paramsOf encodes command params, tolerating failure because every payload
// here is a static struct.
func paramsOf(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

// decodeData reports whether a payload decodes into target.
func decodeData(raw json.RawMessage, target any) bool {
	if len(raw) == 0 {
		return false
	}
	return json.Unmarshal(raw, target) == nil
}

// responseMessage extracts the text of a failed response.
func responseMessage(response protocol.Response) string {
	if response.Error == nil {
		return "unknown error"
	}
	return response.Error.Message
}

// isTerminal reports whether w is a terminal device.
func isTerminal(w io.Writer) bool {
	file, ok := w.(*os.File)
	return ok && term.IsTerminal(file.Fd())
}
