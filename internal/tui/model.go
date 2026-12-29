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
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"

	"github.com/kryoz/ksh/internal/advisor"
	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/deps"
	"github.com/kryoz/ksh/internal/files"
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
	// noticeHeight is the notice line the composer frame leaves room for.
	statusHeight = 1
	noticeHeight = 1
	// linePrompt is the input marker of the non-terminal line mode.
	linePrompt = "> "
)

// The transcript is trimmed past this size: the viewport re-paginates its whole
// content on every update, so an unbounded transcript would cost a full copy
// per streamed token.
const maxTranscriptBytes = 256 << 10

// historyWindow is how many messages a replayed conversation takes. The tail of
// a session is what a reader arrived for, and a session with image attachments
// is a snapshot of megabytes that must not come over the wire whole.
const historyWindow = 80

// Keys of pending commands, stored per command id so a response is rendered by
// the command that asked for it.
const (
	pendingInspector      = "inspector"
	pendingListModels     = "list_models"
	pendingSetModel       = "set_model"
	pendingBash           = "bash"
	pendingRTK            = "rtk"
	pendingDoctor         = "doctor"
	pendingResearch       = "research"
	pendingRemember       = "remember"
	pendingCompact        = "compact"
	pendingAbort          = "abort"
	pendingNewSession     = "new_session"
	pendingListSessions   = "list_sessions"
	pendingResumeSession  = "resume_session"
	pendingForkSession    = "fork_session"
	pendingForkList       = "get_messages_fork"
	pendingDeleteSession  = "delete_session"
	pendingDeleteSessions = "delete_all_sessions"
	pendingMessages       = "get_messages"
	pendingHistoryTail    = "get_messages_tail"
	pendingListProjects   = "list_projects"
	pendingSetProject     = "set_project"
	pendingSetEffort      = "set_effort"
	pendingSetLang        = "set_lang"
	pendingSetStyle       = "set_style"
	pendingSettings       = "get_settings"
	pendingSkills         = "skills"
	pendingUsage          = "usage"
	pendingMemoryReview   = "memory_review"
	pendingCtxSeed        = "ctx_seed"
	pendingState          = "get_state"
)

// deleteAllMark stands in pendingDelete for a delete-all that is waiting for its
// second ask: no session path names the whole family.
const deleteAllMark = "*"

// Options configures Run.
type Options struct {
	// Command spawns the backend, e.g. {"ksh", "serve", "--stdio"}.
	Command []string
	// Title is shown in the status bar until the core reports its model.
	Title string
	// Root is the project directory @ completion lists files from.
	Root string
	// Editor is the external editor command line ctrl+g opens, resolved by the
	// caller from config.json and the environment.
	Editor string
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
	Todo         key.Binding
	Expand       key.Binding
	Complete     key.Binding
	CompleteBack key.Binding
	MenuUp       key.Binding
	MenuDown     key.Binding
	Cancel       key.Binding
	HistoryOlder key.Binding
	HistoryNewer key.Binding
	EditDraft    key.Binding
	ScrollUp     key.Binding
	ScrollDown   key.Binding
	PageUp       key.Binding
	PageDown     key.Binding
	PromptUp     key.Binding
	PromptDown   key.Binding
	ScrollTop    key.Binding
	ScrollBottom key.Binding
}

// newKeyMap returns the chat bindings.
func newKeyMap() keyMap {
	return keyMap{
		Abort:        key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "abort turn, quit when idle")),
		Quit:         key.NewBinding(key.WithKeys("ctrl+d"), key.WithHelp("ctrl+d", "quit")),
		Submit:       key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "submit")),
		Thinking:     key.NewBinding(key.WithKeys("ctrl+t"), key.WithHelp("ctrl+t", "expand or collapse thinking")),
		Todo:         key.NewBinding(key.WithKeys("ctrl+o"), key.WithHelp("ctrl+o", "show or hide the todo panel")),
		Expand:       key.NewBinding(key.WithKeys("ctrl+x"), key.WithHelp("ctrl+x", "show the whole output of the last tool card")),
		Complete:     key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "complete, cycle the menu")),
		CompleteBack: key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "cycle the menu back")),
		MenuUp:       key.NewBinding(key.WithKeys("up"), key.WithHelp("up", "previous completion")),
		MenuDown:     key.NewBinding(key.WithKeys("down"), key.WithHelp("down", "next completion")),
		Cancel:       key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close the completion menu")),
		HistoryOlder: key.NewBinding(key.WithKeys("up"), key.WithHelp("up", "previous draft")),
		HistoryNewer: key.NewBinding(key.WithKeys("down"), key.WithHelp("down", "next draft")),
		EditDraft:    key.NewBinding(key.WithKeys("ctrl+g"), key.WithHelp("ctrl+g", "edit the draft in the editor")),
		ScrollUp:     key.NewBinding(key.WithKeys("ctrl+up"), key.WithHelp("ctrl+up", "scroll the transcript up one line")),
		ScrollDown:   key.NewBinding(key.WithKeys("ctrl+down"), key.WithHelp("ctrl+down", "scroll the transcript down one line")),
		PageUp:       key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", "scroll the transcript up a page")),
		PageDown:     key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", "scroll the transcript down a page")),
		PromptUp:     key.NewBinding(key.WithKeys("alt+pgup"), key.WithHelp("alt+pgup", "jump to the previous prompt")),
		PromptDown:   key.NewBinding(key.WithKeys("alt+pgdown"), key.WithHelp("alt+pgdown", "jump to the next prompt")),
		ScrollTop:    key.NewBinding(key.WithKeys("ctrl+home"), key.WithHelp("ctrl+home", "scroll the transcript to its start")),
		ScrollBottom: key.NewBinding(key.WithKeys("ctrl+end"), key.WithHelp("ctrl+end", "scroll to the end and follow the tail")),
	}
}

// status is everything the one-line status bar shows.
type status struct {
	modelID  string
	running  bool
	steer    int
	followUp int
	usage    provider.Usage
	// windowUsed and contextWindow come from the pre-flight report of the last
	// request: how much of the model window the compiled prompt takes.
	windowUsed    float64
	contextWindow int
	// speed is the last rates the endpoint of the model reported, kept between
	// turns so the line does not blink out when the engine goes idle.
	speed provider.Speed
	// project is the name of the project directory the agent runs on: the client
	// seeds it from the root it was started with and a project switch moves it.
	project string
	// branch is the checked-out branch of the project tree, read from get_state:
	// the answer to "which checkout am I editing". Empty outside a checkout.
	branch string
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

// rtkResponse is the data of an rtk response: the report is rendered by the
// server, so the client prints it as it arrives.
type rtkResponse struct {
	Action string `json:"action"`
	Text   string `json:"text"`
}

// doctorResponse is the data of a doctor response: the report is rendered by the
// server, so the client prints it as it arrives.
type doctorResponse struct {
	Action string `json:"action"`
	Text   string `json:"text"`
}

// compactResponse is the data of a compact response: the report is rendered by
// the server, so the client prints it as it arrives.
type compactResponse struct {
	Messages int    `json:"messages"`
	Kept     int    `json:"kept"`
	Chars    int    `json:"chars"`
	Text     string `json:"text"`
}

// researchResponse is the data of a research response: the report is rendered by
// the server, so the client prints it as it arrives.
type researchResponse struct {
	Mode         string `json:"mode"`
	PrefixPinned bool   `json:"prefix_pinned"`
	Requests     int    `json:"requests"`
	Text         string `json:"text"`
}

// skillsResponse is the data of a skills response: the catalog is rendered by
// the server, so the client prints it as it arrives.
type skillsResponse struct {
	Text string `json:"text"`
}

// usageResponse is the data of a usage response: the totals are rendered by the
// server, so the client prints them as they arrive.
type usageResponse struct {
	Text string `json:"text"`
}

// memoryReviewResponse is the data of a memory_review response: the report is
// rendered by the server, so the client prints it as it arrives.
type memoryReviewResponse struct {
	Text string `json:"text"`
}

// stateResponse is the data of a get_state response: the TUI reads the branch of
// the working tree, which is a fact of the directory and of no agent state it
// already has.
type stateResponse struct {
	Branch string `json:"branch"`
}

// rememberResponse is the data of a /remember response: the record the memory
// wrote and the report the server rendered.
type rememberResponse struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Text string `json:"text"`
}

// settingResponse is the data of a settings response: the report is rendered by
// the server, so the client prints it as it arrives.
type settingResponse struct {
	Text string `json:"text"`
}

// settingsResponse is the data of a get_settings response: the settings the open
// project runs on, and the vocabulary a client picks from.
type settingsResponse struct {
	Style     string   `json:"style"`
	Styles    []string `json:"styles"`
	Language  string   `json:"language"`
	Languages []string `json:"languages"`
	Effort    string   `json:"effort"`
	Efforts   []string `json:"efforts"`
}

// projectResponse is the data of a set_project response: the report is rendered
// by the server, so the client prints it as it arrives.
type projectResponse struct {
	Root        string `json:"root"`
	SessionPath string `json:"session_path"`
	Model       string `json:"model"`
	Text        string `json:"text"`
}

// projectListResponse is the data of a list_projects response: the directories a
// client can pick as the project, with the recents of this install.
type projectListResponse struct {
	Root   string `json:"root"`
	At     string `json:"at"`
	Parent string `json:"parent"`
	Dirs   []struct {
		Path    string `json:"path"`
		Name    string `json:"name"`
		Project bool   `json:"project"`
	} `json:"dirs"`
	Recent []struct {
		Path   string `json:"path"`
		Name   string `json:"name"`
		Exists bool   `json:"exists"`
		Active bool   `json:"active"`
	} `json:"recent"`
}

// setModelResponse is the data of a set_model response. Saved reports that the
// pick was stored as the default of the global catalog, and Config names the file
// it went into. Error carries a refusal to save: the switch itself succeeded.
type setModelResponse struct {
	Model  string `json:"model"`
	Saved  bool   `json:"saved"`
	Config string `json:"config"`
	Error  string `json:"error"`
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

// forkSessionResponse is the data of a fork_session response.
type forkSessionResponse struct {
	EntryID string `json:"entry_id"`
	Removed int    `json:"removed"`
}

// deleteSessionResponse is the data of a delete_session response.
type deleteSessionResponse struct {
	Deleted string `json:"deleted"`
}

// deleteAllSessionsResponse is the data of a delete_all_sessions response.
type deleteAllSessionsResponse struct {
	Removed int `json:"removed"`
}

// eventMsg carries one protocol event into the bubbletea loop.
type eventMsg struct{ event protocol.Event }

// responseMsg carries one protocol response into the bubbletea loop.
type responseMsg struct{ response protocol.Response }

// streamEndMsg reports that the backend closed the record stream.
type streamEndMsg struct{}

// tickMsg is the clock that repaints a running card: its elapsed time and its
// output tail move with the wall clock, and nothing else asks for a frame while
// a long command writes.
type tickMsg struct{}

// tickInterval is the cadence of that repaint, and the frame rate of the
// thinking animation: one animation frame per repaint, so the star turns and
// the label shimmers eight cells a second. It is a floor on frames, not a
// promise: a repaint costs one transcript render, so it stays well above the
// rate a reader can use.
const tickInterval = 120 * time.Millisecond

// tickCmd schedules the next repaint.
func tickCmd() tea.Cmd {
	return tea.Tick(tickInterval, func(time.Time) tea.Msg { return tickMsg{} })
}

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
	// forkTargets is the entry-id list the last /fork showed, guarded by pmu:
	// the pump fills it, the input loop resolves "/fork <number>" against it.
	forkTargets []string
	settled     chan struct{}
	idle        chan struct{}
	seq         int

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
	seq      int
	notice   string
	quitting bool
	// ticking marks the one repaint clock in flight, so a message burst does not
	// stack ticks.
	ticking bool
	// phase is the animation frame of the live thinking head: the tick clock
	// advances it, so the star turns and the label shimmers between events.
	phase int

	// grewAt is the last repaint a growing tool card paid for: the arguments of
	// a call the model writes arrive per fragment, and each one is drawn at most
	// once per tick.
	grewAt time.Time

	// thinkingExpanded is the ctrl+t preference: new reasoning blocks start
	// open when the user has asked to read reasoning, collapsed otherwise.
	thinkingExpanded bool

	// sessions is the list the last /resume showed, kept so "/resume 3" can
	// resolve a number into the path that command takes.
	sessions []session.Summary

	// menu is the open Tab completion of the slash commands and file mentions.
	menu menu
	// pendingDelete is the session a removal is waiting to be confirmed: a session
	// file is a history nobody can rebuild, so the first ask only names the row.
	// deleteAllMark stands for the whole family.
	pendingDelete string
	// deleteMode marks the picker the /delete command asked for: its enter removes
	// the selected row instead of opening it.
	deleteMode bool
	// forkTargets is the entry-id list the last /fork picker showed, kept so
	// "/fork <number>" can resolve a number into the entry it forks from.
	forkTargets []string
	// pendingFork is the entry a fork is waiting to be confirmed: the history
	// after it goes, so the first ask only names the message.
	pendingFork string
	// termHeight is the terminal height the viewport was last fitted to: the
	// menu takes its lines from the transcript, so the fit is recomputed when
	// the menu opens or closes.
	termHeight int
	// termWidth is the terminal width the layout was last fitted to. The
	// composer and the status line span it; the transcript gives a column to the
	// scrollbar lane and wraps narrower.
	termWidth int

	// following is the transcript window following the tail: new output scrolls
	// it along. Scrolling back stops it, landing on the end starts it again.
	following bool
	// wheel is the speed curve the mouse wheel drives the window with.
	wheel wheelRamp
	// droppedRows counts transcript rows trim took from the top since the last
	// repaint: the window pays them back so a scroll-back keeps its text.
	droppedRows int

	// mode is what the draft's prefix says the submitted text is: a prompt, a
	// shell command, a queued follow-up.
	mode inputMode
	// history holds the submitted drafts the arrows walk through.
	history history
	// editor is the external editor command line ctrl+g opens, empty when the
	// caller named none.
	editor string
	// stdin is the terminal the UI reads its keys from, handed to the external
	// editor as its stdin so the editor gets the terminal itself.
	stdin io.Reader
	// keyReport is the UI's claim on the terminal's keyboard protocols. The
	// external editor runs with it taken back, so the editor's own keys reach it.
	keyReport *keyReporter
	// draftFile is the file the external editor is editing, while it runs.
	draftFile string
	// files is the project file list @ completion matches against, loaded once.
	files []string
	// filesLoading marks the one load in flight so a key press never re-walks.
	filesLoading bool
	// filesFailed is why the list stayed empty, kept to say so once.
	filesFailed string
	// loadFiles lists the project files for @ completion. It is nil when the
	// caller gave no project root, which leaves file completion off.
	loadFiles func() ([]string, error)

	// todo is the plan the sticky panel above the composer shows, parsed from
	// the last todo result; todoHidden is the ctrl+o choice the user made.
	todo       []todoPhase
	todoHidden bool
}

// filesCmd lists the project files for @ completion in the background: walking
// a large repo is IO, and the update loop must not block on it.
func filesCmd(load func() ([]string, error)) tea.Cmd {
	return func() tea.Msg {
		paths, err := load()
		if err != nil {
			return fileListMsg{failure: err.Error()}
		}

		return fileListMsg{paths: paths}
	}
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

// newModel returns a Model wired to client. root is the project directory the @
// completion lists files from; an empty root leaves file completion off. editor
// is the command line ctrl+g opens; an empty editor leaves the key without an
// editor to open. stdin is the terminal the UI reads its keys from, the same
// file the external editor runs on. The key protocol reporter is the caller's to
// replace: the one set here writes nothing, which is what a test model wants.
func newModel(client *Client, title, root, editor string, stdin io.Reader) Model {
	input := textarea.New()
	input.Prompt = glyphUser + " "
	input.FocusedStyle.Prompt = colorStyle(colorAccent)
	input.BlurredStyle.Prompt = colorStyle(colorDim)
	input.Placeholder = "ask ksh, /help for commands, @ for a file"
	input.ShowLineNumbers = false
	// Enter submits, so a newline needs its own binding.
	input.KeyMap.InsertNewline.SetKeys("alt+enter", "ctrl+j")
	// ctrl+d quits the client, so it must not reach the input as a delete; the
	// delete key keeps its own job.
	input.KeyMap.DeleteCharacterForward.SetKeys("delete")
	input.MaxHeight = maxComposerLines
	// The textarea caps its own width, which would wrap a draft early on a wide
	// terminal while the frame spans it: the cap is lifted to the widest terminal.
	input.MaxWidth = maxTerminalWidth
	input.SetHeight(minComposerLines)
	input.Focus()

	// The status line names the project the client was started in; a project
	// switch moves it with the event the server emits.
	project := ""
	if root != "" {
		project = filepath.Base(root)
	}

	return Model{
		client:    client,
		keys:      newKeyMap(),
		viewport:  viewport.New(80, 24),
		following: true,
		wheel:     newWheelRamp(),
		input:     input,
		pending:   make(map[string]string),
		status:    status{modelID: title, project: project},
		history:   history{index: -1},
		loadFiles: func() ([]string, error) { return files.New(root, "").Load(context.Background()) },
		editor:    editor,
		stdin:     stdin,
		keyReport: newKeyReporter(nil),
	}
}

// Init starts listening to the protocol streams and hydrates the todo panel
// from the conversation the backend opened with.
func (m Model) Init() tea.Cmd {
	return tea.Batch(
		eventCmd(m.client.Events()),
		responseCmd(m.client.Responses()),
		func() tea.Msg { return hydrateTodoMsg{} },
	)
}

// Update handles one message.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg)
		return m, nil
	case eventMsg:
		return m, m.pumpCommands(m.handleEvent(msg.event))
	case responseMsg:
		return m, m.pumpCommands(m.handleResponse(msg.response))
	case hydrateTodoMsg:
		// The opening frame asks the two questions the status line cannot answer
		// from events: what the compiled prompt costs before the first turn, and
		// which branch the project tree has checked out.
		m.send(protocol.CmdAnalyzeRequest, pendingCtxSeed, protocol.AnalyzeParams{DryRun: true})
		m.send(protocol.CmdGetState, pendingState, nil)
		return m, m.requestMessages()
	case streamEndMsg:
		m.notice = "backend stream closed"
		m.quitting = true
		return m, tea.Quit
	case tea.KeyMsg:
		return m.handleKey(msg)
	case tea.MouseMsg:
		return m.handleMouse(msg)
	case editorFinishedMsg:
		return m.afterEditor(msg)
	case fileListMsg:
		m.applyFileList(msg)
		return m, nil
	case tickMsg:
		return m, m.handleTick()
	}

	return m, nil
}

// pumpCommands pairs the command one message produced with the repaint clock, so
// a running card keeps ticking between protocol events.
func (m *Model) pumpCommands(cmd tea.Cmd) tea.Cmd {
	tick := m.ensureTick()
	if tick == nil {
		return cmd
	}
	return tea.Batch(cmd, tick)
}

// ensureTick schedules the repaint clock once while work is on screen: a running
// card shows elapsed time and a moving output tail, and a command that prints
// nothing for a minute sends no event to repaint on.
func (m *Model) ensureTick() tea.Cmd {
	if m.ticking || !m.tickingNeeded() {
		return nil
	}

	m.ticking = true
	return tickCmd()
}

// tickingNeeded says whether a card on screen changes with the clock.
func (m Model) tickingNeeded() bool {
	for _, entry := range m.blocks {
		if entry.kind == blockThinking && entry.live {
			return true
		}
		if entry.kind == blockTool && entry.tool.state == toolRunning {
			return true
		}
		for _, tool := range entry.tools {
			if tool.state == toolRunning {
				return true
			}
		}
	}

	return false
}

// handleTick repaints the running cards and asks for the next frame.
func (m *Model) handleTick() tea.Cmd {
	m.ticking = false
	if !m.tickingNeeded() {
		return nil
	}

	m.phase++
	m.refresh()
	return m.ensureTick()
}

// afterEditor takes the draft back from the external editor and removes the
// temporary file, whatever the editor returned.
func (m Model) afterEditor(msg editorFinishedMsg) (tea.Model, tea.Cmd) {
	path := m.draftFile
	m.draftFile = ""
	if path == "" {
		return m, nil
	}

	defer func() { _ = os.Remove(path) }()

	if msg.err != nil {
		m.notice = fmt.Sprintf("editor finished with an error: %v", msg.err)
		return m, nil
	}

	text, err := draftFromEditor(path)
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}

	m.input.SetValue(text)
	m.input.CursorEnd()
	m.syncMode()
	m.layout()

	return m, nil
}

// applyFileList stores the project files @ completion matches against, and says
// once why the list stayed empty.
func (m *Model) applyFileList(msg fileListMsg) {
	m.filesLoading = false
	if msg.failure != "" {
		m.filesFailed = msg.failure
		m.notice = "file completion is off: " + msg.failure

		return
	}

	m.files = msg.paths
	m.filesFailed = ""
}

// resize fits the viewport and the composer to the terminal.
func (m *Model) resize(msg tea.WindowSizeMsg) {
	m.termHeight = msg.Height
	m.termWidth = msg.Width
	m.input.SetWidth(max(msg.Width-composerChromeCols, 0))
	m.layout()
}

// layout fits the viewport to the terminal: the composer grows with the draft
// and an open completion menu takes its lines from the transcript, so the
// status bar never moves.
func (m *Model) layout() {
	if m.termHeight == 0 {
		return
	}
	m.input.SetHeight(draftLines(m.input.LineCount()))
	// The scrollbar lane takes the rightmost column, and a plan with a column of
	// its own takes the rest of the right edge: the transcript wraps narrower
	// than the terminal so neither the lane nor the column pushes a row into a
	// wrap.
	m.viewport.Width = max(m.termWidth-scrollbarLaneCols-m.sidebarCols(), 0)
	m.viewport.Height = max(m.termHeight-m.composerHeight()-statusHeight-noticeHeight-m.menuHeight()-len(m.todoDockView()), 1)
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
		return m.interruptKey()
	case key.Matches(msg, m.keys.Quit):
		m.quitting = true
		return m, tea.Quit
	case key.Matches(msg, m.keys.Thinking):
		m.toggleThinking()
		return m, nil
	case key.Matches(msg, m.keys.Expand):
		m.toggleToolExpand()
		return m, nil
	case key.Matches(msg, m.keys.Todo):
		m.todoHidden = !m.todoHidden
		m.layout()
		return m, nil
	case key.Matches(msg, m.keys.EditDraft):
		return m, m.openEditor()
	case key.Matches(msg, m.keys.Cancel):
		return m.leaveMode()
	case key.Matches(msg, m.keys.ScrollUp):
		m.scrollBy(-1)

		return m, nil
	case key.Matches(msg, m.keys.ScrollDown):
		m.scrollBy(1)

		return m, nil
	case key.Matches(msg, m.keys.PageUp):
		m.scrollPage(-1)

		return m, nil
	case key.Matches(msg, m.keys.PageDown):
		m.scrollPage(1)

		return m, nil
	case key.Matches(msg, m.keys.PromptUp):
		m.scrollToPrompt(-1)

		return m, nil
	case key.Matches(msg, m.keys.PromptDown):
		m.scrollToPrompt(1)

		return m, nil
	case key.Matches(msg, m.keys.ScrollTop):
		m.scrollTo(0)

		return m, nil
	case key.Matches(msg, m.keys.ScrollBottom):
		m.followTail()

		return m, nil
	case key.Matches(msg, m.keys.Complete):
		return m, m.openCompletion()
	case key.Matches(msg, m.keys.HistoryOlder):
		// The arrows recall a draft from the first line and move the cursor
		// inside a multi-line draft, so both jobs stay possible.
		if m.input.Line() == 0 {
			m.recallHistory(true)

			return m, nil
		}
	case key.Matches(msg, m.keys.HistoryNewer):
		if m.input.Line() >= m.input.LineCount()-1 {
			m.recallHistory(false)

			return m, nil
		}
	case key.Matches(msg, m.keys.Submit):
		return m, m.submit()
	}

	beforeLines, beforeRows := m.input.LineCount(), m.inputLines()

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.syncMode()
	// A newline in the draft grows the form, and the transcript pays for it. The
	// draft's own lines report it: the rows it renders are clamped to the height
	// the last layout gave the form, so they stay put on the very key that grows it.
	if m.input.LineCount() != beforeLines || m.inputLines() != beforeRows {
		m.layout()
	}

	return m, cmd
}

// interruptKey is ctrl+c: an unsent draft is cleared before the turn is aborted
// and the client is quit, so the key never destroys typed text by surprise.
func (m Model) interruptKey() (tea.Model, tea.Cmd) {
	if strings.TrimSpace(m.input.Value()) != "" {
		m.history.push(m.input.Value())
		m.input.Reset()
		m.syncMode()
		m.layout()
		m.notice = draftClearedNotice

		return m, nil
	}
	if !m.status.running {
		m.quitting = true
		return m, tea.Quit
	}

	m.send(protocol.CmdAbort, pendingAbort, nil)
	m.notice = "abort requested"

	return m, nil
}

// leaveMode is escape on a draft that carries a shorthand prefix: the prefix
// goes, the text stays, so a mistyped "!" does not need retyping.
func (m Model) leaveMode() (tea.Model, tea.Cmd) {
	text := m.input.Value()
	if m.mode == modePrompt {
		return m, nil
	}

	m.input.SetValue(stripModePrefix(text))
	m.input.CursorEnd()
	m.syncMode()

	return m, nil
}

// syncMode keeps the mode of the draft in step with its text: the frame hint
// and what submit does both read the mode.
func (m *Model) syncMode() {
	m.mode = inputModeOf(m.input.Value())
}

// recallHistory moves the draft through the submitted prompts. The arrows reach
// the history only when the completion menu is closed, so the menu keeps them.
func (m *Model) recallHistory(older bool) {
	current := m.input.Value()

	var (
		text string
		ok   bool
	)
	if older {
		text, ok = m.history.older(current)
	} else {
		text, ok = m.history.newer(current)
	}
	if !ok {
		return
	}

	m.input.SetValue(text)
	m.input.CursorEnd()
	m.syncMode()
	m.layout()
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

// submit sends the draft: a slash command runs locally, a "!" draft runs in the
// shell, a "=>" draft queues behind the running turn, anything else becomes a
// prompt. Submitting while a turn runs steers it, which is how the core treats
// a prompt on a busy agent, so the input stays live during a run.
func (m *Model) submit() tea.Cmd {
	text := strings.TrimSpace(m.input.Value())
	if text == "" {
		return nil
	}

	m.input.Reset()
	m.closeMenu()
	m.history.push(text)
	m.layout()
	// Anything that is not the delete command itself drops a removal waiting for
	// its second ask: the confirmation is only ever the very next command.
	if !strings.HasPrefix(text, "/delete") {
		m.pendingDelete = ""
	}

	switch m.mode {
	case modeBash:
		return m.submitBash(bashCommand(text))
	case modeQueue:
		return m.submitQueued(queueBody(text))
	}

	if isSlashDraft(text) {
		return m.runSlash(text)
	}

	m.appendUser(text)
	m.send(protocol.CmdPrompt, "", protocol.PromptParams{Message: text})
	m.status.running = true

	return nil
}

// submitBash runs a "!" draft as the shell command the bash tool would run, so
// the shorthand and "/bash" share one path and one card in the transcript.
func (m *Model) submitBash(command string) tea.Cmd {
	if command == "" {
		m.notice = "type a command after !"
		return nil
	}

	// The card the command opens shows the command line, so no echo is added.
	return m.runBashCommand(command)
}

// runBashCommand sends one shell command and opens the card its progress
// streams into, keyed by the command id the backend echoes back. A transport
// failure leaves no card behind: nothing would ever settle it.
func (m *Model) runBashCommand(command string) tea.Cmd {
	raw, err := json.Marshal(protocol.BashParams{Command: command})
	if err != nil {
		m.notice = fmt.Sprintf("encoding bash params: %v", err)
		return nil
	}

	m.seq++
	id := fmt.Sprintf("%s-%d", protocol.CmdBash, m.seq)
	m.pending[id] = pendingBash
	if err := m.client.Send(protocol.Command{ID: id, Type: protocol.CmdBash, Params: raw}); err != nil {
		delete(m.pending, id)
		m.notice = fmt.Sprintf("sending bash: %v", err)
		return nil
	}

	args, _ := json.Marshal(map[string]string{"command": command})
	m.appendTool(id, "bash", args)
	return m.ensureTick()
}

// runResearchCommand sends one goal to a child run and opens the card its
// activity streams into, keyed by the command id the backend echoes back: the
// child writes one activity line per event, the way /bash streams its output.
func (m *Model) runResearchCommand(goal string) tea.Cmd {
	raw, err := json.Marshal(protocol.ResearchParams{Goal: goal})
	if err != nil {
		m.notice = fmt.Sprintf("encoding research params: %v", err)
		return nil
	}

	m.seq++
	id := fmt.Sprintf("%s-%d", protocol.CmdResearch, m.seq)
	m.pending[id] = pendingResearch
	if err := m.client.Send(protocol.Command{ID: id, Type: protocol.CmdResearch, Params: raw}); err != nil {
		delete(m.pending, id)
		m.notice = fmt.Sprintf("sending research: %v", err)
		return nil
	}

	args := paramsOf(protocol.ResearchParams{Goal: goal})
	m.appendTool(id, "research", args)
	return m.ensureTick()
}

// submitQueued sends a "=>" draft as a follow-up: the core runs it after the
// current turn settles, which is the difference from steering it mid-run.
func (m *Model) submitQueued(body string) tea.Cmd {
	if body == "" {
		m.notice = "type a message after =>"
		return nil
	}

	m.appendUser(body)
	m.send(protocol.CmdPrompt, "", protocol.PromptParams{Message: body, Mode: protocol.ModeFollowUp})

	return nil
}

// openEditor hands the draft to the external editor and reads it back once the
// editor closes: a long prompt is easier to fix in a real editor than in a
// three-line box.
func (m *Model) openEditor() tea.Cmd {
	program, ok := editorCommand(m.editor)
	if !ok {
		m.notice = "no external editor: set editor.command in config.json"
		return nil
	}

	path, err := os.CreateTemp("", "ksh-draft-*.md")
	if err != nil {
		m.notice = fmt.Sprintf("creating a draft file: %v", err)
		return nil
	}

	if _, err := path.WriteString(m.input.Value() + "\n"); err != nil {
		m.notice = fmt.Sprintf("writing the draft file: %v", err)
		_ = path.Close()
		_ = os.Remove(path.Name())

		return nil
	}
	if err := path.Close(); err != nil {
		m.notice = fmt.Sprintf("closing the draft file: %v", err)
		_ = os.Remove(path.Name())

		return nil
	}

	m.draftFile = path.Name()
	editor := editorProcess(program, path.Name(), m.stdin)

	return tea.Exec(&editorRun{cmd: editor, keys: m.keyReport}, func(err error) tea.Msg {
		return editorFinishedMsg{err: err, path: path.Name()}
	})
}

// runSlash handles the client-side slash commands.
func (m *Model) runSlash(text string) tea.Cmd {
	name, args, _ := strings.Cut(strings.TrimPrefix(text, "/"), " ")
	args = strings.TrimSpace(args)

	switch name {
	case "inspector":
		m.send(protocol.CmdAnalyzeRequest, pendingInspector, protocol.AnalyzeParams{DryRun: true})
	case "model":
		id, save := modelArgs(args)
		if id == "" {
			m.notice = "usage: /model <id> [--default]"
			return nil
		}
		m.send(protocol.CmdSetModel, pendingSetModel, protocol.SetModelParams{Model: id, Save: save})
	case "models":
		m.send(protocol.CmdListModels, pendingListModels, nil)
	case "bash":
		if args == "" {
			m.notice = "usage: /bash <command>"
			return nil
		}
		return m.runBashCommand(args)
	case "rtk":
		m.send(protocol.CmdRTK, pendingRTK, protocol.RTKParams{Action: args})
	case "doctor":
		m.notice = "checking the programs ksh calls on this machine"
		m.send(protocol.CmdDoctor, pendingDoctor, protocol.DoctorParams{Action: args})
	case "research":
		if args == "" {
			m.notice = "usage: /research <goal>"
			return nil
		}
		return m.runResearchCommand(args)
	case "memory":
		// The argument names the part of the review to print - inbox, stats,
		// stale, injection; the inbox is what a review opens with.
		action := args
		if action == "" {
			action = "inbox"
		}
		m.notice = "reading the project memory"
		m.send(protocol.CmdMemoryReview, pendingMemoryReview, protocol.MemoryReviewParams{Action: action})
	case "skills":
		m.send(protocol.CmdSkills, pendingSkills, protocol.SkillsParams{Name: args})
	case "usage":
		m.send(protocol.CmdUsage, pendingUsage, nil)
	case "remember":
		if args == "" {
			m.notice = "usage: /remember <type> <key> <title> [--claim ...] [--impact ...]"
			return nil
		}
		m.send(protocol.CmdRemember, pendingRemember, protocol.RememberParams{Text: args})
	case "style":
		if args == "" {
			m.send(protocol.CmdGetSettings, pendingSettings, nil)
		} else {
			m.send(protocol.CmdSetStyle, pendingSetStyle, protocol.SetStyleParams{Style: args})
		}
	case "lang":
		if args == "" {
			m.send(protocol.CmdGetSettings, pendingSettings, nil)
		} else {
			m.send(protocol.CmdSetLang, pendingSetLang, protocol.SetLangParams{Language: args})
		}
	case "effort":
		if args == "" {
			m.send(protocol.CmdGetSettings, pendingSettings, nil)
		} else {
			m.send(protocol.CmdSetEffort, pendingSetEffort, protocol.SetEffortParams{Effort: args})
		}
	case "project":
		if args == "" {
			m.notice = "listing the projects of this machine"
			m.send(protocol.CmdListProjects, pendingListProjects, nil)
		} else {
			m.notice = "switching the project: " + args
			m.send(protocol.CmdSetProject, pendingSetProject, protocol.ProjectParams{Path: args})
		}
	case "compact":
		m.notice = "compacting the session"
		m.send(protocol.CmdCompact, pendingCompact, nil)
	case "new":
		m.send(protocol.CmdNewSession, pendingNewSession, nil)
	case "resume":
		m.resume(args)
	case "fork":
		m.forkSlash(args)
	case "delete":
		m.deleteSlash(args)
	case "delete-all":
		m.deleteAllSessions()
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

// forkSlash is /fork: no argument fetches the history and opens a picker of
// messages to fork from, a number forks from the entry of the last picker.
// The history after the chosen message is deleted, so the fork asks twice,
// like /delete.
func (m *Model) forkSlash(args string) {
	if args == "" {
		if m.status.running {
			m.notice = "a turn is running: abort it before forking the session"
			return
		}
		m.forkTargets = nil
		m.pendingFork = ""
		m.sendMessages(0, 0, pendingForkList)
		return
	}
	pos, err := strconv.Atoi(args)
	if err != nil || pos < 1 || pos > len(m.forkTargets) {
		m.notice = "usage: /fork picks a message, /fork <number> forks from the last picker"
		return
	}
	m.forkTarget(m.forkTargets[pos-1], fmt.Sprintf("/fork %d", pos))
}

// forkTarget asks for the fork to entryID once, and sends it on the second
// ask: the history after the message is gone for good.
func (m *Model) forkTarget(entryID, again string) {
	if m.pendingFork != entryID {
		m.pendingFork = entryID
		m.notice = "run " + again + " again to fork from this message: history after it will be deleted"
		return
	}
	m.pendingFork = ""
	m.send(protocol.CmdForkSession, pendingForkSession, protocol.ForkSessionParams{EntryID: entryID})
	m.notice = "forking the session"
}

// deleteSlash is /delete: no argument lists the sessions and opens the picker in
// delete mode, a number removes the row of the list the last picker showed.
func (m *Model) deleteSlash(args string) {
	if args == "" {
		m.sessions = nil
		m.pendingDelete = ""
		m.deleteMode = true
		m.send(protocol.CmdListSessions, pendingListSessions, nil)

		return
	}
	pos, err := strconv.Atoi(args)
	if err != nil || pos < 1 || pos > len(m.sessions) {
		m.notice = "usage: /delete lists sessions, /delete <number> removes one"

		return
	}

	m.deleteSessionPath(m.sessions[pos-1].Path, "run /delete "+args+" again to remove ")
}

// deleteSessionPath removes one session file. A session is a history nobody can
// rebuild, so the ask is paid for twice: the first one only names the row.
func (m *Model) deleteSessionPath(path, ask string) {
	if m.pendingDelete != path {
		m.pendingDelete = path
		m.notice = ask + filepath.Base(path)

		return
	}

	m.pendingDelete = ""
	m.send(protocol.CmdDeleteSession, pendingDeleteSession, protocol.DeleteSessionParams{Path: path})
	m.notice = "deleting a session"
}

// deleteAllSessions removes every session of this project except the open one,
// and asks for the same command twice before it goes.
func (m *Model) deleteAllSessions() {
	if m.pendingDelete != deleteAllMark {
		m.pendingDelete = deleteAllMark
		m.notice = "run /delete-all again to remove every session of this project but the open one"

		return
	}

	m.pendingDelete = ""
	m.send(protocol.CmdDeleteAllSessions, pendingDeleteSessions, nil)
	m.notice = "deleting the sessions of this project"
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
			m.growTool(data.ID, data.Name, data.Args)
		}
	case protocol.EventToolStart:
		var data protocol.ToolStartData
		if decodeData(event.Data, &data) {
			m.closeThinking()
			m.startTool(data.ID, data.Name, data.Args)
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
	case protocol.EventRequestReport:
		var data protocol.RequestReportData
		if decodeData(event.Data, &data) {
			var report analysis.Report
			if decodeData(data.Report, &report) {
				m.status.windowUsed = report.Totals.WindowUsed
				m.status.contextWindow = report.Totals.ContextWindow
			}
		}
	case protocol.EventTurnEnd:
		var data protocol.TurnEndData
		if decodeData(event.Data, &data) {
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
	case protocol.EventSpeedReport:
		var data protocol.SpeedReportData
		if decodeData(event.Data, &data) {
			m.applySpeed(data)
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
	case protocol.EventProjectChange:
		var data protocol.ProjectChangeData
		if decodeData(event.Data, &data) {
			m.status.project = data.Project
			// A switched project is another checkout: its branch rides the state answer.
			m.send(protocol.CmdGetState, pendingState, nil)
		}
	case protocol.EventLog:
		var data protocol.LogData
		if decodeData(event.Data, &data) && (data.Level == "error" || data.Level == "warn") {
			m.appendMeta(data.Level + ": " + data.Message)
		}
	case protocol.EventAgentEnd:
		// The model is done writing: a call whose arguments never settled stops
		// streaming, so no card keeps spinning after the run.
		m.sealStreaming()
		m.status.running = false
	case protocol.EventAgentSettled:
		// Settled is the real end of work: the prompt response only means
		// "accepted", so the run state clears here.
		m.status.running = false
		m.status.steer, m.status.followUp = 0, 0
		m.closeThinking()
		// A settled turn is the moment a checkout moves under the client: a
		// commit, a branch the model switched. The branch rides the state answer.
		m.send(protocol.CmdGetState, pendingState, nil)
	}
	return eventCmd(m.client.Events())
}

// applySpeed takes one speed report into the status. A report that carries no
// numbers is the core saying the reading is gone (a switched model), so the
// rates leave the line with it.
func (m *Model) applySpeed(data protocol.SpeedReportData) {
	m.status.speed = provider.Speed{
		PrefillTokS: data.PrefillTokS,
		DecodeTokS:  data.DecodeTokS,
		Source:      data.Source,
		Reason:      data.Reason,
	}
}

// handleResponse renders one response with the renderer its command asked for,
// matched by id because responses arrive out of order.
func (m *Model) handleResponse(response protocol.Response) tea.Cmd {
	kind := m.pending[response.ID]
	delete(m.pending, response.ID)

	if !response.Success {
		m.notice = fmt.Sprintf("%s failed: %s", response.Command, responseMessage(response))
		if kind == pendingBash || kind == pendingResearch {
			// The card the command opened is running, so it settles here with the
			// refusal: leaving it open would tick forever.
			name := "bash"
			if kind == pendingResearch {
				name = "research"
			}
			m.finishTool(response.ID, name, m.notice, true)
		}
		return responseCmd(m.client.Responses())
	}

	switch kind {
	case pendingInspector:
		var data analyzeResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(renderReport(data.Report))
		}
	case pendingRTK:
		var data rtkResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(data.Text)
		}
	case pendingDoctor:
		var data doctorResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(data.Text)
		}
	case pendingCompact:
		var data compactResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(data.Text)
		}
	case pendingSkills:
		var data skillsResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(data.Text)
		}
	case pendingUsage:
		var data usageResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(data.Text)
		}
	case pendingMemoryReview:
		var data memoryReviewResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(data.Text)
		}
	case pendingCtxSeed:
		// The dry-run report seeds the ctx segment only: printing it on the
		// opening frame would bury the transcript under an inspector dump.
		var data analyzeResponse
		if decodeData(response.Data, &data) {
			m.status.windowUsed = data.Report.Totals.WindowUsed
			m.status.contextWindow = data.Report.Totals.ContextWindow
		}
	case pendingState:
		var data stateResponse
		if decodeData(response.Data, &data) {
			m.status.branch = data.Branch
		}
	case pendingResearch:
		// The card /research opened streamed the child activity, so it settles
		// with the report the child returned, opened whole: the report is what
		// the reader arrived for, not a preview of it.
		var data researchResponse
		if decodeData(response.Data, &data) {
			m.finishTool(response.ID, "research", data.Text, false)
			m.expandTool(response.ID)
		} else {
			m.finishTool(response.ID, "research", "the research run returned no report", true)
		}
	case pendingRemember:
		var data rememberResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(data.Text)
		}
	case pendingSettings:
		var data settingsResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(renderSettings(data))
		}
	case pendingSetLang, pendingSetEffort, pendingSetStyle:
		var data settingResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(data.Text)
		}
	case pendingListProjects:
		var data projectListResponse
		if decodeData(response.Data, &data) {
			m.appendRaw(renderProjects(data))
			m.notice = "projects of " + data.At + ": /project <path> opens one"
		}
	case pendingSetProject:
		var data projectResponse
		if decodeData(response.Data, &data) {
			// The conversation moved to another project: the transcript of the one
			// left behind is not this session's history any more.
			m.setTodo("")
			m.clearTranscript()
			m.appendRaw(data.Text)
			m.notice = "project: " + data.Root
		}
	case pendingListModels:
		var models []provider.Model
		if decodeData(response.Data, &models) {
			m.appendRaw(renderModels(models))
		}
	case pendingBash:
		// The card this command opened is running, so it settles here whatever
		// the response carried: leaving it open would tick forever.
		var data bashResponse
		if decodeData(response.Data, &data) {
			m.finishTool(response.ID, "bash", data.Output, data.IsError)
			break
		}
		m.finishTool(response.ID, "bash", "the bash command returned no output", true)
	case pendingSetModel:
		var data setModelResponse
		if decodeData(response.Data, &data) {
			m.status.modelID = data.Model
			m.notice = modelNotice(data)
		}
	case pendingAbort:
		m.notice = "abort sent"
	case pendingNewSession:
		var data newSessionResponse
		m.setTodo("")
		if decodeData(response.Data, &data) {
			m.clearTranscript()
			m.appendMeta("new session " + data.SessionPath)
			m.notice = "new session started"
		}
	case pendingListSessions:
		var data listSessionsResponse
		if decodeData(response.Data, &data) {
			// The list is cached so "/resume <number>" can still resolve a number
			// typed after it, and it opens the picker the arrows walk.
			m.sessions = data.Sessions
			m.openSessionPicker(data.Sessions)
			// A picker /delete asked for removes its row on enter instead of
			// opening it, and the flag is a one-shot for this list.
			m.menu.deleting = m.deleteMode
			m.deleteMode = false
		}
	case pendingResumeSession:
		var data resumeSessionResponse
		m.setTodo("")
		if decodeData(response.Data, &data) {
			m.clearTranscript()
			m.appendMeta("resumed " + data.SessionPath)
			m.notice = "session resumed"
			m.requestMessages()
		}
	case pendingForkList:
		var page protocol.MessagesPage
		if decodeData(response.Data, &page) {
			m.openForkPicker(page.Messages)
		}
	case pendingForkSession:
		var data forkSessionResponse
		m.setTodo("")
		if decodeData(response.Data, &data) {
			m.clearTranscript()
			m.appendMeta(fmt.Sprintf("forked from message: %d entries deleted", data.Removed))
			m.notice = "session forked"
			m.requestMessages()
		}
	case pendingDeleteSession:
		var data deleteSessionResponse
		if decodeData(response.Data, &data) {
			m.appendMeta("deleted session " + filepath.Base(data.Deleted))
			m.notice = "session deleted"
			if m.menu.deleting {
				// The picker stays on the list that lost a row, and it stays a
				// delete picker: the flag is what the fresh list reads.
				m.deleteMode = true
				m.send(protocol.CmdListSessions, pendingListSessions, nil)
			}
		}
	case pendingDeleteSessions:
		var data deleteAllSessionsResponse
		if decodeData(response.Data, &data) {
			m.notice = fmt.Sprintf("sessions deleted: %d", data.Removed)
		}
	case pendingMessages:
		m.handleHistory(response, false)
	case pendingHistoryTail:
		m.handleHistory(response, true)
	}
	return responseCmd(m.client.Responses())
}

// refresh re-renders the transcript into the viewport. Blocks are stored raw
// and styled here, so a resize re-wraps them and ctrl+t re-opens reasoning
// without touching the stored text.
func (m *Model) refresh() {
	// SetContent keeps the window's row and only clamps it into the new content:
	// streamed text lands below the window and must not drag it along. Rows trim
	// took from the top are paid back, so the window keeps showing the same text.
	m.viewport.SetContent(renderBlocks(m.blocks, m.viewport.Width, true, m.phase))
	if m.following {
		m.viewport.GotoBottom()
	} else {
		m.viewport.SetYOffset(m.viewport.YOffset - m.droppedRows)
	}
	m.droppedRows = 0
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
	// A submitted prompt is something the user wants to see: the echo follows
	// the tail even when a scroll-back left it behind.
	m.following = true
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
	m.toolBlockOf(toolCall{id: id, name: name, args: args, state: toolRunning, started: time.Now()})
}

// toolBlockOf places one call at the tail of the transcript: a groupable call
// joins the group that is already the tail, anything else opens its own card.
func (m *Model) toolBlockOf(call toolCall) {
	if groupableTool(call.name) {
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

// growTool opens or updates the card of a call the model is still writing: the
// card appears with the first fragment of its arguments and the arguments grow
// in place, so a long write is visible in the transcript while it is generated.
// A repaint costs the whole transcript, so the growth is drawn at the cadence
// of the tick clock and not per fragment: the clock repaints the open card
// anyway, and a reader cannot use more frames than it shows.
func (m *Model) growTool(id, name, args string) {
	tool := m.openTool(id, name)
	if tool == nil {
		m.closeThinking()
		m.toolBlockOf(toolCall{
			id: id, name: name, partial: args,
			streaming: true, state: toolRunning, started: time.Now(),
		})
		m.grewAt = time.Now()
		return
	}

	if name != "" {
		tool.name = name
	}
	// The core sends the whole prefix of the arguments on every fragment.
	m.size += len(args) - len(tool.partial)
	tool.partial = args
	m.trim()

	if time.Since(m.grewAt) < tickInterval {
		return
	}
	m.grewAt = time.Now()
	m.refresh()
}

// startTool settles the arguments of a call the model has finished writing: the
// card that grew during the call keeps its place, stops streaming and starts
// counting the time the tool runs.
func (m *Model) startTool(id, name string, args json.RawMessage) {
	tool := m.openTool(id, name)
	if tool == nil {
		m.appendTool(id, name, args)
		return
	}

	m.size += len(args) - len(tool.partial)
	tool.args = args
	tool.partial = ""
	tool.streaming = false
	tool.started = time.Now()
	m.trim()
	m.refresh()
}

// openTool is the card of a call the model is writing, matched by its id, or by
// its name when the provider sends no id.
func (m *Model) openTool(id, name string) *toolCall {
	for index := len(m.blocks) - 1; index >= 0; index-- {
		entry := &m.blocks[index]
		switch entry.kind {
		case blockTool:
			if !entry.tool.streaming {
				continue
			}
			if openToolMatches(entry.tool, id, name) {
				return &entry.tool
			}
		case blockToolGroup:
			for at := len(entry.tools) - 1; at >= 0; at-- {
				tool := &entry.tools[at]
				if tool.streaming && openToolMatches(*tool, id, name) {
					return tool
				}
			}
		}
	}

	return nil
}

// sealStreaming stops every card that is still streaming: the model has stopped
// writing, so a call that never reached tool_start was cancelled, not running.
func (m *Model) sealStreaming() {
	changed := false
	for index := range m.blocks {
		entry := &m.blocks[index]
		tools := []*toolCall{&entry.tool}
		if entry.kind == blockToolGroup {
			tools = tools[:0]
			for at := range entry.tools {
				tools = append(tools, &entry.tools[at])
			}
		}
		for _, tool := range tools {
			if !tool.streaming {
				continue
			}
			tool.streaming = false
			tool.state = toolCancelled
			tool.ended = time.Now()
			changed = true
		}
	}
	if changed {
		m.refresh()
	}
}

// openToolMatches is the identity of a streaming card: the call id, the tool
// name for a provider that streams a call without one, and a nameless card for
// a provider that sends neither, so its fragments grow one card.
func openToolMatches(tool toolCall, id, name string) bool {
	switch {
	case id != "":
		return tool.id == id
	case name != "":
		return tool.name == name
	default:
		return tool.name == ""
	}
}

// updateTool records one streaming progress line of a running call.
func (m *Model) updateTool(id, text string) {
	tool := m.runningTool(id)
	if tool == nil {
		return
	}
	tool.progress = oneLine(progressText(text), previewRunes)
	m.refresh()
}

// finishTool settles a tool card with its result. A todo result that carries a
// plan also feeds the sticky panel: the list the model last committed is what
// the user sees above the composer, and a failed op commits a state too.
func (m *Model) finishTool(id, name, content string, isError bool) {
	if name == "todo" && carriesTodoPlan(content) {
		m.setTodo(content)
	}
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
	tool.streaming = false
	tool.ended = time.Now()
	m.size += len(content)
	m.trim()
	m.refresh()
}

// setTodo re-parses the plan the panel shows and relayouts, because the rows
// the transcript has to share the terminal with changed.
func (m *Model) setTodo(content string) {
	m.todo = parseTodoPhases(content)
	m.layout()
}

// todoDockView is the sticky panel above the composer, or nothing when the user
// hid it, the plan has nothing open to show, or the plan already has its column
// beside the transcript.
func (m Model) todoDockView() []string {
	if m.todoHidden || m.sidebarCols() > 0 {
		return nil
	}

	return todoDockRows(m.todo, skin{styled: true}, m.termWidth, m.termHeight)
}

// sidebarCols is what the plan column costs the transcript: zero when the plan
// is hidden, has nothing open, or the terminal is too narrow to spare a column.
func (m Model) sidebarCols() int {
	if m.todoHidden || m.termWidth < todoSidebarMinTermWidth || !todoPlanOpen(m.todo) {
		return 0
	}

	return todoSidebarWidth(m.termWidth) + todoSidebarEdgeCols
}

// sidebarView is the plan column: the whole plan, cut and padded to the rows the
// transcript has, so the column never pushes the composer out of the terminal.
func (m Model) sidebarView() string {
	cols := m.sidebarCols()
	if cols == 0 {
		return ""
	}
	content := cols - todoSidebarEdgeCols
	rows := todoSidebarRows(m.todo, skin{styled: true}, content, m.viewport.Height)
	if len(rows) == 0 {
		return ""
	}

	s := skin{styled: true}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, " "+s.dim(glyphTrack)+" "+fitLine(row, content))
	}

	return strings.Join(out, "\n")
}

// requestMessages asks the backend for the tail of the conversation: the panel
// hydrates from the last todo result it carries, and the transcript replays it,
// so a session that was opened from a file is on screen and not only in the
// model's context.
func (m *Model) requestMessages() tea.Cmd {
	m.sendMessages(0, historyWindow, pendingMessages)

	return nil
}

// sendMessages asks for one page of the conversation under a pending key, so the
// response is rendered by the command that asked for it.
func (m *Model) sendMessages(offset, limit int, pending string) {
	m.seq++
	id := fmt.Sprintf("%s-%d", protocol.CmdGetMessages, m.seq)
	m.pending[id] = pending
	command := protocol.Command{
		ID:     id,
		Type:   protocol.CmdGetMessages,
		Params: paramsOf(protocol.MessagesParams{Offset: offset, Limit: limit}),
	}
	if err := m.client.Send(command); err != nil {
		delete(m.pending, id)
		m.notice = fmt.Sprintf("sending get_messages: %v", err)
	}
}

// handleHistory renders one page of the conversation. The first window is also a
// probe of the history's size: a session longer than the window answers with its
// head, and then the tail is asked for under its own key, so the page that
// reaches the screen is the one the reader arrived for.
func (m *Model) handleHistory(response protocol.Response, tail bool) {
	var page protocol.MessagesPage
	if !decodeData(response.Data, &page) {
		m.notice = "the conversation did not answer: its history is not on screen"

		return
	}
	if !tail && page.Offset == 0 && page.Total > len(page.Messages) {
		m.sendMessages(max(0, page.Total-historyWindow), historyWindow, pendingHistoryTail)

		return
	}

	m.replayMessages(page)
	m.hydrateTodo(page.Messages)
}

// replayMessages lays the conversation of a session out in the transcript: the
// history the model already has has to be on screen as well, so a resumed
// session reads from where it stopped. What the switch printed stays above it.
func (m *Model) replayMessages(page protocol.MessagesPage) {
	blocks := historyBlocks(page.Messages)
	if page.Offset > 0 {
		note := fmt.Sprintf("%d earlier messages are not shown", page.Offset)
		blocks = append([]block{{kind: blockMeta, text: note}}, blocks...)
	}

	m.blocks = append(m.blocks, blocks...)
	m.size = 0
	for _, entry := range m.blocks {
		m.size += blockSize(entry)
	}
	m.trim()
	// The whole transcript was replaced, so the rows the trim dropped above are
	// not a scroll-back the reader lost: the window goes to the new tail.
	m.droppedRows = 0
	m.following = true
	m.refresh()
}

// hydrateTodo takes the plan from the last todo result the history carries. A
// call the harness never settled (interrupted, aborted) carries no plan, so the
// search passes it by and looks for the last result that states the list.
func (m *Model) hydrateTodo(messages []provider.Message) {
	for index := len(messages) - 1; index >= 0; index-- {
		msg := messages[index]
		if msg.Role != provider.RoleTool || msg.Name != "todo" || !carriesTodoPlan(msg.Content) {
			continue
		}
		m.setTodo(msg.Content)

		return
	}
	m.setTodo("")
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

// historyBlocks turns the stored conversation of a session into transcript
// blocks: the shapes a live run draws, so a replayed session is not a
// different-looking thing. A call the harness never settled keeps the stand-in
// result the session stores for it.
func historyBlocks(messages []provider.Message) []block {
	var blocks []block

	addTool := func(call toolCall) {
		if groupableTool(call.name) {
			// A group is one run of consecutive calls: any other block seals it,
			// exactly as a live run does.
			if last := len(blocks) - 1; last >= 0 && blocks[last].kind == blockToolGroup {
				blocks[last].tools = append(blocks[last].tools, call)

				return
			}
			blocks = append(blocks, block{kind: blockToolGroup, tools: []toolCall{call}})

			return
		}
		blocks = append(blocks, block{kind: blockTool, tool: call})
	}

	for _, msg := range messages {
		switch msg.Role {
		case provider.RoleUser:
			text := imageNote(msg)
			if strings.TrimSpace(text) == "" {
				// A message with neither text nor attachments has nothing to
				// draw: a bare prompt marker is noise in the transcript.
				continue
			}
			if severity, note, ok := advisor.ParseNote(msg.Content); ok {
				// A delivered advisor note is stored as a user message; draw
				// it as an advisor block, not as the reader's prompt.
				blocks = append(blocks, block{kind: blockAdvisor, text: fmt.Sprintf("advisor[%s]: %s", severity, note)})
				continue
			}
			blocks = append(blocks, block{kind: blockUser, text: text})
		case provider.RoleAssistant:
			if strings.TrimSpace(msg.Content) != "" {
				blocks = append(blocks, block{kind: blockText, text: msg.Content})
			}
			for _, call := range msg.ToolCalls {
				addTool(toolCall{id: call.ID, name: call.Name, args: call.Args, state: toolRunning})
			}
		case provider.RoleTool:
			card := findToolCard(blocks, msg.ToolCallID)
			if card == nil {
				addTool(toolCall{id: msg.ToolCallID, name: msg.Name, content: msg.Content, state: toolDone})

				continue
			}
			card.content = msg.Content
			card.state = toolDone
		}
	}
	sealUnanswered(blocks)

	return blocks
}

// imageNote is the text of a replayed message with its attachments marked: the
// terminal draws no picture, so the name and the size of each one stand in for it.
func imageNote(msg provider.Message) string {
	text := msg.Content
	for _, img := range msg.Images {
		name := img.Filename
		if name == "" {
			name = img.MIME
		}
		if name == "" {
			name = "attachment"
		}
		// The payload is base64: three of every four characters carry a byte, and
		// the padding at its end carries none.
		size := len(strings.TrimRight(img.DataB64, "=")) * 3 / 4
		text += fmt.Sprintf("\n[attached %s, %s]", name, humanBytes(size))
	}

	return text
}

// findToolCard is the card of a call in a replayed history, matched by its id:
// the result message follows the call and fills the card that belongs to it.
func findToolCard(blocks []block, id string) *toolCall {
	if id == "" {
		return nil
	}
	for index := len(blocks) - 1; index >= 0; index-- {
		entry := &blocks[index]
		switch entry.kind {
		case blockTool:
			if entry.tool.id == id {
				return &entry.tool
			}
		case blockToolGroup:
			for at := len(entry.tools) - 1; at >= 0; at-- {
				if entry.tools[at].id == id {
					return &entry.tools[at]
				}
			}
		}
	}

	return nil
}

// sealUnanswered marks a call whose result the history does not carry as
// cancelled: a card left running on screen claims work that stopped long ago.
func sealUnanswered(blocks []block) {
	for index := range blocks {
		entry := &blocks[index]
		var tools []*toolCall
		switch entry.kind {
		case blockTool:
			tools = []*toolCall{&entry.tool}
		case blockToolGroup:
			for at := range entry.tools {
				tools = append(tools, &entry.tools[at])
			}
		default:
			continue
		}
		for _, tool := range tools {
			if tool.state == toolRunning {
				tool.state = toolCancelled
			}
		}
	}
}

// blockSize is the footprint of a block on the transcript budget.
func blockSize(entry block) int {
	size := len(entry.text) + len(entry.tool.content) + len(entry.tool.progress) + len(entry.tool.args) + len(entry.tool.partial)
	for _, tool := range entry.tools {
		size += len(tool.content) + len(tool.progress) + len(tool.args) + len(tool.partial)
	}
	return size
}

// trim drops the oldest blocks past the budget: the viewport re-paginates its
// whole content on every update, so an unbounded transcript would cost a full
// copy per streamed token.
func (m *Model) trim() {
	for m.size > maxTranscriptBytes && len(m.blocks) > 1 {
		dropped := m.blocks[0]
		m.size -= blockSize(dropped)
		m.blocks = m.blocks[1:]
		// Rows lost at the top move the transcript under a scrolled-back window:
		// refresh pays them back, so the window keeps showing the same text.
		m.droppedRows += blockRows(dropped, m.viewport.Width) + blockGapRows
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
	m.status.windowUsed, m.status.contextWindow = 0, 0
	m.viewport.SetContent("")
	m.wheel.reset()
	m.followTail()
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

// toggleToolExpand opens the newest tool card whole, or collapses it back: the
// card keeps its full result, so ctrl+x is a lens over the transcript and not a
// second copy of the output.
// ponytail: the newest card only, upgrade when a card picker (an arrow walk over
// the transcript) is wired.
func (m *Model) toggleToolExpand() {
	for index := len(m.blocks) - 1; index >= 0; index-- {
		entry := &m.blocks[index]
		if entry.kind == blockTool {
			entry.tool.expanded = !entry.tool.expanded
			m.refresh()
			return
		}
	}

	m.notice = "no tool card to expand"
}

// expandTool opens the card of one call by its id, so a report the command
// returned is shown whole the moment the card settles.
func (m *Model) expandTool(id string) {
	for index := len(m.blocks) - 1; index >= 0; index-- {
		entry := &m.blocks[index]
		if entry.kind == blockTool && entry.tool.id == id {
			entry.tool.expanded = true
			m.refresh()
			return
		}
	}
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

// progressText is the text a streaming tool update shows: a line of a child
// run prints its event, the output of any other tool prints as it arrived.
func progressText(text string) string {
	if activity, ok := protocol.ParseChildActivity(text); ok {
		return activity.Line()
	}

	return text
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

	// A required program the machine lacks is named once, before the terminal is
	// taken: a session that cannot grep should say why before the first prompt.
	if missing := deps.RequiredMissing(ctx); len(missing) > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "ksh: required programs missing: %s. Run: ksh doctor --fix\n",
			strings.Join(missing, ", "))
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
	// A terminal reports Shift+Enter only under a keyboard protocol that
	// disambiguates keys, so the request goes out before the program takes the
	// screen and is taken back when it leaves. The model carries the same
	// reporter: the external editor runs with the request taken back.
	model := newModel(client, opts.Title, opts.Root, opts.Editor, opts.Stdin)
	model.keyReport = newKeyReporter(opts.Stdout)
	model.keyReport.resume()
	defer model.keyReport.pause()

	program := tea.NewProgram(
		model,
		tea.WithContext(ctx),
		tea.WithInput(terminalInput(opts.Stdin)),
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

	if !isSlashDraft(text) {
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
		modelID, save := modelArgs(args)
		l.setPending(id, pendingSetModel)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdSetModel, Params: paramsOf(protocol.SetModelParams{Model: modelID, Save: save})})
	case "models":
		l.setPending(id, pendingListModels)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdListModels})
	case "new":
		l.setPending(id, pendingNewSession)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdNewSession})
	case "resume":
		l.resume(client, id, args)
	case "fork":
		l.fork(client, id, args)
	case "bash":
		l.printf("\n[bash] $ %s\n", oneLine(args, -1))
		l.setPending(id, pendingBash)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdBash, Params: paramsOf(protocol.BashParams{Command: args})})
	case "rtk":
		l.setPending(id, pendingRTK)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdRTK, Params: paramsOf(protocol.RTKParams{Action: args})})
	case "doctor":
		l.printf("\n[doctor] %s\n", oneLine(args, -1))
		l.setPending(id, pendingDoctor)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdDoctor, Params: paramsOf(protocol.DoctorParams{Action: args})})
	case "research":
		if args == "" {
			l.printf("usage: /research <goal>\n")

			return false
		}
		l.printf("\n[research] %s\n", oneLine(args, -1))
		l.setPending(id, pendingResearch)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdResearch,
			Params: paramsOf(protocol.ResearchParams{Goal: args})})
	case "memory":
		if args == "" {
			args = "inbox"
		}
		l.printf("\n[memory] %s\n", oneLine(args, -1))
		l.setPending(id, pendingMemoryReview)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdMemoryReview,
			Params: paramsOf(protocol.MemoryReviewParams{Action: args})})
	case "skills":
		l.printf("\n[skills] %s\n", oneLine(args, -1))
		l.setPending(id, pendingSkills)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdSkills,
			Params: paramsOf(protocol.SkillsParams{Name: args})})
	case "usage":
		l.setPending(id, pendingUsage)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdUsage})
	case "remember":
		if args == "" {
			l.printf("usage: /remember <type> <key> <title> [--claim ...] [--impact ...]\n")

			return false
		}
		l.setPending(id, pendingRemember)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdRemember,
			Params: paramsOf(protocol.RememberParams{Text: args})})
	case "lang", "effort", "style":
		if args == "" {
			l.printf("\n[%s] current settings\n", name)
			l.setPending(id, pendingSettings)
			l.send(client, protocol.Command{ID: id, Type: protocol.CmdGetSettings})

			return false
		}
		l.printf("\n[%s] %s\n", name, oneLine(args, -1))
		switch name {
		case "lang":
			l.setPending(id, pendingSetLang)
			l.send(client, protocol.Command{ID: id, Type: protocol.CmdSetLang,
				Params: paramsOf(protocol.SetLangParams{Language: args})})
		case "style":
			l.setPending(id, pendingSetStyle)
			l.send(client, protocol.Command{ID: id, Type: protocol.CmdSetStyle,
				Params: paramsOf(protocol.SetStyleParams{Style: args})})
		default:
			l.setPending(id, pendingSetEffort)
			l.send(client, protocol.Command{ID: id, Type: protocol.CmdSetEffort,
				Params: paramsOf(protocol.SetEffortParams{Effort: args})})
		}

		return false
	case "project":
		if args == "" {
			l.printf("\n[project] listing the projects of this machine\n")
			l.setPending(id, pendingListProjects)
			l.send(client, protocol.Command{ID: id, Type: protocol.CmdListProjects})

			return false
		}
		l.printf("\n[project] switching to %s\n", oneLine(args, -1))
		l.setPending(id, pendingSetProject)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdSetProject,
			Params: paramsOf(protocol.ProjectParams{Path: args})})
	case "compact":
		l.printf("\n[compact] folding the live window into a summary\n")
		l.setPending(id, pendingCompact)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdCompact})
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

// fork is /fork in line mode: no argument lists the messages to fork from, a
// number forks from the entry of the list the last /fork printed.
func (l *linePrinter) fork(client *Client, id, args string) {
	if args == "" {
		l.pmu.Lock()
		l.forkTargets = nil
		l.pmu.Unlock()
		l.setPending(id, pendingForkList)
		l.send(client, protocol.Command{ID: id, Type: protocol.CmdGetMessages,
			Params: paramsOf(protocol.MessagesParams{})})
		return
	}
	pos, err := strconv.Atoi(args)
	l.pmu.Lock()
	targets := l.forkTargets
	l.pmu.Unlock()
	if err != nil || pos < 1 || pos > len(targets) {
		l.printf("usage: /fork lists messages, /fork <number> forks from one\n")
		return
	}
	l.setPending(id, pendingForkSession)
	l.send(client, protocol.Command{ID: id, Type: protocol.CmdForkSession,
		Params: paramsOf(protocol.ForkSessionParams{EntryID: targets[pos-1]})})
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
	case protocol.EventToolUpdate:
		// A long run prints its newest output line, so a CI log shows movement.
		var data protocol.ToolUpdateData
		if decodeData(event.Data, &data) {
			l.printf("[progress] %s\n", oneLine(progressText(data.Text), previewRunes))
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
	case protocol.EventProjectChange:
		var data protocol.ProjectChangeData
		if decodeData(event.Data, &data) {
			l.printf("[project] %s (%s)\n", data.Project, data.Root)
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
	case pendingRTK:
		var data rtkResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingDoctor:
		var data doctorResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingCompact:
		var data compactResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingResearch:
		var data researchResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingSkills:
		var data skillsResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingUsage:
		var data usageResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingMemoryReview:
		var data memoryReviewResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingRemember:
		var data rememberResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingSettings:
		var data settingsResponse
		if decodeData(response.Data, &data) {
			l.print(renderSettings(data) + "\n")
		}
	case pendingSetLang, pendingSetEffort, pendingSetStyle:
		var data settingResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
		}
	case pendingListProjects:
		var data projectListResponse
		if decodeData(response.Data, &data) {
			l.print(renderProjects(data))
			l.printf("  /project <path> opens one\n")
		}
	case pendingSetProject:
		var data projectResponse
		if decodeData(response.Data, &data) {
			l.print(data.Text + "\n")
			l.printf("[project] open: %s\n", data.Root)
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
			if data.Saved {
				l.printf("[model] saved as the default: %s\n", data.Config)
			}
			if data.Error != "" {
				l.printf("[model] not saved: %s\n", data.Error)
			}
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
	case pendingForkList:
		var page protocol.MessagesPage
		if decodeData(response.Data, &page) {
			var targets []string
			for _, msg := range page.Messages[:max(0, len(page.Messages)-1)] {
				if msg.EntryID == "" {
					continue
				}
				targets = append(targets, msg.EntryID)
				l.printf("#%d %s: %s\n", len(targets), msg.Role, oneLine(msg.Content, 60))
			}
			l.pmu.Lock()
			l.forkTargets = targets
			l.pmu.Unlock()
			if len(targets) == 0 {
				l.printf("nothing to fork from\n")
			}
		}
	case pendingForkSession:
		var data forkSessionResponse
		if decodeData(response.Data, &data) {
			l.printf("[fork] %d entries deleted\n", data.Removed)
		}
	case pendingDeleteSession:
		var data deleteSessionResponse
		if decodeData(response.Data, &data) {
			l.printf("[deleted session] %s\n", data.Deleted)
		}
	case pendingDeleteSessions:
		var data deleteAllSessionsResponse
		if decodeData(response.Data, &data) {
			l.printf("[deleted sessions] %d\n", data.Removed)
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

// modelArgs splits the arguments of /model: the model id and the --default flag
// that stores it as the default of the global catalog. The flag may sit anywhere
// in the arguments, so a paste with the id last still works.
func modelArgs(args string) (string, bool) {
	fields := strings.Fields(args)
	save := false
	id := ""

	for _, field := range fields {
		switch field {
		case "--default":
			save = true
		case "":
		default:
			id = field
		}
	}

	return id, save
}

// modelNotice is the line that reports a model switch: what the agent runs on,
// and whether the pick was stored as the default of the global catalog.
func modelNotice(data setModelResponse) string {
	switch {
	case data.Error != "":
		return "model set to " + data.Model + ", not saved: " + data.Error
	case data.Saved:
		return "model set to " + data.Model + ", saved as the default in " + data.Config
	default:
		return "model set to " + data.Model
	}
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

// isSlashDraft reports whether a draft is a command: the protocol table, plus the
// one alias this client accepts. A path like "/usr/bin/env" is a prompt.
func isSlashDraft(text string) bool {
	if protocol.IsSlashCommand(text) {
		return true
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(text, "/"), " ")
	return name == "exit"
}
