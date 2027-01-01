package protocol

import (
	"encoding/json"
	"strings"

	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/skills"
)

// Command names sent by clients.
const (
	CmdPrompt         = "prompt"
	CmdSteer          = "steer"
	CmdAbort          = "abort"
	CmdGetState       = "get_state"
	CmdGetMessages    = "get_messages"
	CmdSetModel       = "set_model"
	CmdListModels     = "list_models"
	CmdAnalyzeRequest = "analyze_request"
	CmdGetCommands    = "get_commands"
	// CmdListFiles lists the project files a client completes @ mentions from.
	CmdListFiles     = "list_files"
	CmdRunCommand    = "run_command"
	CmdNewSession    = "new_session"
	CmdListSessions  = "list_sessions"
	CmdResumeSession = "resume_session"
	// CmdForkSession rewinds the open session to one message: the history
	// after it is deleted, not copied into a new file.
	CmdForkSession = "fork_session"
	// CmdDeleteSession removes one session file of this project.
	CmdDeleteSession = "delete_session"
	// CmdDeleteAllSessions removes every session file of this project except
	// the one the agent writes to.
	CmdDeleteAllSessions = "delete_all_sessions"
	CmdCompact           = "compact"
	CmdBash              = "bash"
	// CmdRTK asks the output optimizer: show, path, verify, stats, reset.
	CmdRTK = "rtk"
	// CmdResearch starts one research run: a child agent on its own context.
	CmdResearch = "research"
	// CmdAdvisor toggles or reports the background reviewer: on, off, status.
	CmdAdvisor = "advisor"
	// CmdListProjects lists the directories a client can pick as the project.
	CmdListProjects = "list_projects"
	// CmdSetProject switches the running agent to another project directory: the
	// configuration, the prompt and the session family of that directory replace
	// the current ones.
	CmdSetProject = "set_project"
	// CmdForgetProject drops one root from the recent-project list of this install.
	// It is a picker command and not a slash command: a client asks for it from a
	// row of the list, the way it deletes a session file.
	CmdForgetProject = "forget_project"
	// CmdGetSettings reports the settings a client offers: the specialization template of
	// the open project, the reasoning effort of the running model, and the
	// vocabulary of both.
	CmdGetSettings = "get_settings"
	// CmdSetLang chooses the built-in specialization template of the system prompt and
	// saves it to the project config.
	CmdSetLang = "set_lang"
	// CmdSetStyle chooses the change style of the system prompt, restrained or
	// creative, and saves it to the project config.
	CmdSetStyle = "set_style"
	// CmdSetEffort sets the reasoning effort of the running model for this session.
	CmdSetEffort = "set_effort"
	// ConfigScopeProject and ConfigScopeGlobal name the config.json file the
	// settings panel reads and writes.
	ConfigScopeProject = "project"
	ConfigScopeGlobal  = "global"

	// CmdGetConfig reports the settings panel: the editable sections of
	// config.json, their effective values, vocabularies and live-apply flags.
	CmdGetConfig = "get_config"
	// CmdSetConfig writes validated keys of the global or project config.json
	// and applies live sections of the open project for the project scope.
	CmdSetConfig = "set_config"
	// CmdDoctor reports the external programs the harness calls on this machine
	// and installs the ones it lacks.
	CmdDoctor = "doctor"
	// CmdRemember writes one record of the project memory straight into the
	// notes, through the same Gate a proposal goes through. It is the human's
	// own write: the origin is the user, not the agent.
	CmdRemember = "remember"
	// CmdMemoryReview is the review of the project memory from a client: the
	// inbox, the actions over one proposal, what a turn carried and the verdict
	// of a user over it. One command with an action, like rtk: the actions are
	// one surface and a client opens one panel.
	CmdMemoryReview = "memory_review"
	// CmdSkills reports the skills of the open project: the catalog, or the
	// text of one skill file when a name is given.
	CmdSkills = "skills"
	// CmdChangedFiles lists the files the working tree differs from HEAD in:
	// staged, unstaged and untracked. It is a picker command, not a slash
	// command: the rail button asks for it and draws the list.
	CmdChangedFiles = "changed_files"
	// CmdChangedFileDiff returns the unified diff of one changed file
	// against HEAD, for the panel the rail button opens.
	CmdChangedFileDiff = "changed_file_diff"
	// model and the per-request rows the session recorded.
	CmdUsage = "usage"
	// CmdAnswerPermission answers one permission request the agent is waiting
	// on. It is a picker command and not a slash command: a client answers from
	// the modal the request opened, the way it answers a row of the file list.
	CmdAnswerPermission = "answer_permission"
)

// Event types emitted by the core.
const (
	EventAgentStart    = "agent_start"
	EventTurnStart     = "turn_start"
	EventTextDelta     = "text_delta"
	EventThinkingDelta = "thinking_delta"
	// EventToolCallDelta reports a tool call the model is still writing: the
	// arguments arrive in fragments, so a client can show the call growing.
	EventToolCallDelta = "toolcall_delta"
	EventMessageEnd    = "message_end"
	EventToolStart     = "tool_start"
	EventToolUpdate    = "tool_update"
	EventToolEnd       = "tool_end"
	EventTurnEnd       = "turn_end"
	EventAgentEnd      = "agent_end"
	EventAgentSettled  = "agent_settled"
	EventRequestReport = "request_report"
	EventCacheReport   = "cache_report"
	// EventSpeedReport carries the prefill and decode rates the endpoint of the
	// model reported for the turn that just finished. A provider type with no
	// speed endpoint sends no event of this kind.
	EventSpeedReport = "speed_report"
	EventQueueUpdate = "queue_update"
	EventModelChange = "model_change"
	// EventProjectChange reports that the agent moved to another project
	// directory: the name, the root and the session file of the project it runs
	// on now.
	EventProjectChange = "project_change"
	// EventMemoryInbox reports that a proposal landed in the memory inbox: a
	// client refreshes its inbox count without waiting for a reload.
	EventMemoryInbox = "memory_inbox"
	// EventPermissionRequest asks the user before a mutating tool runs: the
	// client opens a modal and answers with the answer_permission command.
	EventPermissionRequest = "permission_request"
	// EventPermissionSettled reports the answer a request got, so a second
	// window closes the modal the first one already answered.
	EventPermissionSettled = "permission_settled"
	EventLog               = "log"
	// EventAdvisorNote carries one note the advisor delivered to the main
	// agent: the client draws it as a reviewer card, not as a user message.
	EventAdvisorNote = "advisor_note"
	// EventAdvisorWaiting reports that a task settled turn is held for the
	// advisor review before the status change: the main agent is idle, so a
	// client shows the wait instead of reading it as a finished run.
	EventAdvisorWaiting = "advisor_waiting"
	// EventSessionChange reports that the agent moved to another session of the
	// same project, so a client replaces its transcript before the new turn's
	// output arrives.
	EventSessionChange = "session_change"
)

// ResponseType is the discriminator value of a response record.
const ResponseType = "response"

// Prompt modes.
const (
	ModeSteer    = "steer"
	ModeFollowUp = "follow_up"
)

// Permission decisions. The ids are the ACP option ids, so the answer a web
// client gives and the answer an editor gives name the same thing: only an
// explicit allow runs the call, and every always is remembered for the life of
// the project.
const (
	DecisionAllowOnce    = "allow_once"
	DecisionRejectOnce   = "reject_once"
	DecisionAllowAlways  = "allow_always"
	DecisionAllowAll     = "allow_all"
	DecisionRejectAlways = "reject_always"
	// Directory decisions remember the parent directory of the path, not the
	// exact file: every later write under that directory is settled without a
	// question, for any path tool. They are offered only for calls with a path.
	DecisionAllowDirectory  = "allow_directory"
	DecisionRejectDirectory = "reject_directory"
)

// Decisions no client sends: they close a request nobody answered, so the modal
// of every window watching the project drops a call that is already refused.
const (
	DecisionExpired   = "expired"
	DecisionCancelled = "cancelled"
)

// Command is a request from a client to the core.
type Command struct {
	ID     string          `json:"id"`
	Type   string          `json:"type"`
	Params json.RawMessage `json:"params,omitempty"`
	// Project is the project root the command is addressed to. A server that
	// runs many projects routes by it; an empty root names the project the
	// server opened at start, which is what a single-project client sends.
	Project string `json:"project,omitempty"`
}

// Response is the answer to one Command, correlated by ID.
type Response struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a protocol-level failure description.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Event is an unsolicited record from the core.
type Event struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
	// Project is the root the event came from, stamped by the transport on the
	// way out: a client that reads the events of many projects filters by it. A
	// single-project server leaves it empty.
	Project string `json:"project,omitempty"`
}

// PromptParams is the payload of CmdPrompt.
type PromptParams struct {
	Message string `json:"message"`
	Mode    string `json:"mode,omitempty"`
	// Images attach pixels to the message. The client sends the base64 it read
	// from disk; the harness validates it and ships it to a vision model.
	Images []ImagePayload `json:"images,omitempty"`
}

// ImagePayload is one image attachment of a prompt: a base64 payload with its
// MIME type, the pair the provider wire needs.
type ImagePayload struct {
	MIME     string `json:"mime"`
	DataB64  string `json:"data_b64"`
	Filename string `json:"filename,omitempty"`
}

// MessagesParams is the payload of CmdGetMessages. Both fields are optional: a
// zero pair asks for the whole history.
type MessagesParams struct {
	Offset int `json:"offset,omitempty"`
	Limit  int `json:"limit,omitempty"`
}

// Artifact kinds and the wire alias of the session's replayable visual blocks.
const (
	ArtifactAdvisor  = provider.ArtifactAdvisor
	ArtifactActivity = provider.ArtifactActivity
)

type Artifact = provider.Artifact

// ActivityArtifactData is the payload of ArtifactActivity: the JSONL activity
// lines of one child call, as they streamed through tool_update.
type ActivityArtifactData struct {
	CallID string `json:"call_id"`
	Stream string `json:"stream"`
}

// MessagesPage is the answer to CmdGetMessages. Total is the size of the whole
// history, so a client that paged the tail knows how much sits above it.
// Artifacts carries the replayable blocks anchored to the messages of this page.
type MessagesPage struct {
	Messages  []Message  `json:"messages"`
	Artifacts []Artifact `json:"artifacts,omitempty"`
	Total     int        `json:"total"`
	Offset    int        `json:"offset"`
}

// Message is one entry of a snapshot. The alias keeps the provider type the
// wire type, so a client decodes a history without importing the provider.
type Message = provider.Message

// SetModelParams is the payload of CmdSetModel. Save asks for the model to be
// stored as the default of the global catalog as well, so the next run without
// --model opens on it.
type SetModelParams struct {
	Model string `json:"model"`
	Save  bool   `json:"save,omitempty"`
}

// SetLangParams is the payload of CmdSetLang. An empty language asks for no
// template.
type SetLangParams struct {
	Language string `json:"language"`
}

// SetStyleParams is the payload of CmdSetStyle. An empty style asks for the
// restrained default.
type SetStyleParams struct {
	Style string `json:"style"`
}

// SetEffortParams is the payload of CmdSetEffort. An empty effort lets the
// endpoint decide.
type SetEffortParams struct {
	Effort string `json:"effort"`
}

// GetConfigParams is the payload of CmdGetConfig. An empty scope asks for the
// project scope, which is what clients that predate scopes expect.
type GetConfigParams struct {
	Scope string `json:"scope,omitempty"`
}

// ConfigChange is one key of one section sent to CmdSetConfig. Dotted keys
// name nested objects of config.json, e.g. "truncate.maxChars" in "rtk".
// A null value removes the key from the targeted scope's config.json.
type ConfigChange struct {
	Section string          `json:"section"`
	Key     string          `json:"key"`
	Value   json.RawMessage `json:"value"`
}

// SetConfigParams is the payload of CmdSetConfig. An empty scope targets the
// project config.json.
type SetConfigParams struct {
	Scope   string         `json:"scope,omitempty"`
	Changes []ConfigChange `json:"changes"`
}

// RememberParams is the payload of CmdRemember: the whole argument line, which
// the app parses. The client sends what the user typed and nothing more.
type RememberParams struct {
	Text string `json:"text"`
}

// MemoryReviewParams is the payload of CmdMemoryReview. The action names what
// the client asks for; the rest are the target of that action.
type MemoryReviewParams struct {
	Action   string `json:"action"`
	RecordID string `json:"recordId,omitempty"`
	TurnID   string `json:"turnId,omitempty"`
	Verdict  string `json:"verdict,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// ConfirmWeb answers the question the CLI answers with --confirm-web: a
	// record the web wrote is promoted only on an explicit yes, and a record is
	// deleted only on one, the action being irreversible.
	ConfirmWeb bool `json:"confirmWeb,omitempty"`
	// Query, Type and Status filter the notes browser; StaleOnly keeps the
	// records whose sources no longer match. The detail action reads one record
	// by RecordID, in any tier.
	Query     string `json:"query,omitempty"`
	Type      string `json:"type,omitempty"`
	Status    string `json:"status,omitempty"`
	StaleOnly bool   `json:"staleOnly,omitempty"`
	// Tier names the tier the search browser reads: notes by default, archive
	// for the archived records. Other tiers are refused by the review.
	Tier string `json:"tier,omitempty"`
	// Target names the record that replaces RecordID, for the supersede action.
	Target string `json:"target,omitempty"`
	// Limit and Offset page the list actions (inbox, search): Limit 0 means
	// every match, the way the badge and the supersede picker ask. A positive
	// Limit is capped server-side; Offset counts matches from the start of the
	// same ordering a full list would have.
	Limit  int `json:"limit,omitempty"`
	Offset int `json:"offset,omitempty"`
	// the detail action sent. The update action reads them.
	Edits map[string]string `json:"edits,omitempty"`
}

// MemoryReviewItem is one proposal of the inbox as a client shows it.
type MemoryReviewItem struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Status   string `json:"status"`
	Origin   string `json:"origin,omitempty"`
	Title    string `json:"title"`
	Age      string `json:"age"`
	UpdateOf string `json:"updateOf,omitempty"`
	Diff     string `json:"diff,omitempty"`
	// Reason names why a record is stale, for the stale action of the review.
	Reason string `json:"reason,omitempty"`
	// SuggestionAction, SuggestionTarget and SuggestionReason carry the advice
	// the consolidator left on an inbox record, so a review card shows it
	// before the human decides.
	SuggestionAction string `json:"suggestionAction,omitempty"`
	SuggestionTarget string `json:"suggestionTarget,omitempty"`
	SuggestionReason string `json:"suggestionReason,omitempty"`
	// Applied and ApplyError describe a notes run that applied the suggestion
	// at once: Applied when the change landed, ApplyError when it did not.
	Applied    bool   `json:"applied,omitempty"`
	ApplyError string `json:"applyError,omitempty"`
	// Detail is what a record says, which a list leaves out: the label and the
	// value of each field, in the order a review reads them. The detail action
	// of the review fills it, so a client expands a record without knowing the
	// shape of a record and without reading its file.
	Detail []memory.DetailField `json:"detail,omitempty"`
	// Editable is the part of a record a human may rewrite: the field name a
	// client posts back in edits, its label and its current value. The detail
	// action fills it, so an edit form is built from the server and not from a
	// field list the client invented.
	Editable []memory.DetailField `json:"editable,omitempty"`
}

// MemoryReviewReport is the answer of CmdMemoryReview. Text is rendered by the
// server, so a client prints it without knowing the shape; Items is what a
// review screen draws.
type MemoryReviewReport struct {
	Action string             `json:"action"`
	Text   string             `json:"text"`
	Count  int                `json:"count"`
	Oldest string             `json:"oldest,omitempty"`
	Items  []MemoryReviewItem `json:"items,omitempty"`
	// Total is every match of a paginated list, Count is the page returned;
	// without a Limit both are the whole list, as with list_sessions.
	Total int `json:"total,omitempty"`
	// Stats is the snapshot of the memory, for the state screen.
	Stats *MemoryStats `json:"stats,omitempty"`
}

// MemoryStats is the state of the memory as a screen shows it. The shares are
// rendered here: a client prints them and does not compute them, the way it
// prints Text.
type MemoryStats struct {
	Notes        int            `json:"notes"`
	Inbox        int            `json:"inbox"`
	Archive      int            `json:"archive"`
	ByType       map[string]int `json:"byType"`
	ByStatus     map[string]int `json:"byStatus"`
	Stale        int            `json:"stale"`
	StaleShare   string         `json:"staleShare"`
	CoreBytes    int            `json:"coreBytes"`
	InboxOldest  string         `json:"inboxOldest,omitempty"`
	Proposals    int            `json:"proposals"`
	PromoteShare string         `json:"promoteShare"`
	Recalls      int            `json:"recalls"`
	RecallAvg    string         `json:"recallAvg"`
	InjectedAvg  string         `json:"injectedAvg"`
	Feedback     map[string]int `json:"feedback"`
	Reviews      map[string]int `json:"reviews"`
	Violations   map[string]int `json:"violations"`
}

// AnalyzeParams is the payload of CmdAnalyzeRequest.
type AnalyzeParams struct {
	DryRun bool `json:"dry_run,omitempty"`
}

// RunCommandParams is the payload of CmdRunCommand.
type RunCommandParams struct {
	Name string `json:"name"`
	Args string `json:"args,omitempty"`
}

// ListSessionsParams is the payload of CmdListSessions. Offset and limit page
// the newest-first list: a limit of zero asks for every session, which is what
// callers that walk the whole family use. The server caps limit at
// maxSessionPage, so a page never describes more sessions than the picker
// needs.
type ListSessionsParams struct {
	Offset int `json:"offset,omitempty"`
	Limit  int `json:"limit,omitempty"`
}

// ResumeSessionParams is the payload of CmdResumeSession.
type ResumeSessionParams struct {
	Path string `json:"path"`
}

// ForkSessionParams is the payload of CmdForkSession. EntryID is the entry_id
// of the message to keep: everything after it on the active branch is deleted.
type ForkSessionParams struct {
	EntryID string `json:"entry_id"`
}

// DeleteSessionParams is the payload of CmdDeleteSession.
type DeleteSessionParams struct {
	Path string `json:"path"`
}

// BashParams is the payload of CmdBash.
type BashParams struct {
	Command string `json:"command"`
}

// RTKParams is the payload of CmdRTK. An empty action means "show".
type RTKParams struct {
	Action string `json:"action,omitempty"`
}

// DoctorParams is the payload of CmdDoctor. An empty action means "show"; "fix"
// runs the install commands that need no administrator shell.
type DoctorParams struct {
	Action string `json:"action,omitempty"`
}

// ProjectParams is the payload of the project commands: the directory to open,
// empty for the recents of this install.
type ProjectParams struct {
	Path string `json:"path,omitempty"`
}

// ListFilesParams is the payload of CmdListFiles. An empty Path lists the files
// of the open project; a path lists that one directory, which is how a mention
// reaches above the project (".."), into the home ("~") or anywhere on disk ("/").
type ListFilesParams struct {
	Path string `json:"path,omitempty"`
}

// ChangedFile is one path the working tree differs from HEAD in. Status is the
// two-letter porcelain code: the index state first, the worktree state second
// (" M" unstaged, "A " staged, "??" untracked).
type ChangedFile struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// ChangedFileDiffParams is the payload of CmdChangedFileDiff: the project
// relative path of one changed file.
type ChangedFileDiffParams struct {
	Path string `json:"path"`
}

// ResearchParams is the payload of CmdResearch. Goal is required; scope and
// report shape what the child run investigates and how it answers.
type ResearchParams struct {
	Goal   string `json:"goal"`
	Scope  string `json:"scope,omitempty"`
	Report string `json:"report,omitempty"`
}

// AdvisorParams is the payload of CmdAdvisor. Action is on, off, status,
// toggle or set; Model overrides the configured model for an on action.
// A set action carries the whole advisor choice at once: Enabled, Model and
// ReasoningEffort (empty effort is the endpoint default), plus the tuning
// fields. A nil tuning field keeps the current value, so an old client that
// sends only enabled, model and effort leaves the tuning alone.
type AdvisorParams struct {
	Action            string `json:"action,omitempty"`
	Model             string `json:"model,omitempty"`
	Enabled           bool   `json:"enabled,omitempty"`
	ReasoningEffort   string `json:"reasoningEffort,omitempty"`
	ReviewInterval    *int   `json:"reviewInterval,omitempty"`
	BudgetRequests    *int   `json:"budgetRequests,omitempty"`
	MaxNotesPerUpdate *int   `json:"maxNotesPerUpdate,omitempty"`
	ImmuneTurns       *int   `json:"immuneTurns,omitempty"`
	ContinueSeverity  string `json:"continueSeverity,omitempty"`
	ReviewMode        string `json:"reviewMode,omitempty"`
}

// AdvisorNoteData is the payload of EventAdvisorNote.
type AdvisorNoteData struct {
	Severity  string `json:"severity"`
	Note      string `json:"note"`
	Delivered string `json:"delivered"`
}

// AdvisorWaitingData is the payload of EventAdvisorWaiting.
type AdvisorWaitingData struct {
	Waiting bool `json:"waiting"`
}

// SkillsParams is the payload of CmdSkills. An empty name asks for the catalog;
// a name asks for the text of that one skill file.
type SkillsParams struct {
	Name string `json:"name,omitempty"`
}

// SkillsReport is the answer of CmdSkills: the catalog rendered as the text a
// terminal prints, and the same skills as records a panel draws. Text carries
// what a list leaves out - the roots, and the files discovery skipped.
type SkillsReport struct {
	Text  string         `json:"text"`
	Items []skills.Skill `json:"items,omitempty"`
}

// UsageRow is one per-model total of the token spend the session recorded.
type UsageRow struct {
	Model            string `json:"model"`
	Requests         int    `json:"requests"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// AdvisorUsage is the advisor's own spend and state next to the main
// session totals: the model it runs on, whether it is running, and the
// tokens its own session recorded. Present whenever a project is open.
type AdvisorUsage struct {
	Enabled          bool   `json:"enabled"`
	Model            string `json:"model,omitempty"`
	State            string `json:"state,omitempty"`
	ReasoningEffort  string `json:"reasoning_effort,omitempty"`
	Requests         int    `json:"requests,omitempty"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
	CacheReadTokens  int    `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int    `json:"cache_write_tokens,omitempty"`
}

// UsageReport is the answer of CmdUsage: the token spend of the open session
// rendered as the text a terminal prints, and the same totals as rows a panel
// draws.
type UsageReport struct {
	Text    string        `json:"text"`
	Items   []UsageRow    `json:"items,omitempty"`
	Advisor *AdvisorUsage `json:"advisor,omitempty"`
}

// SlashCommandSpec is one slash command a client offers: the name it completes,
// the arguments it takes, the line its help prints. The table is the single
// source for every client, so a terminal and a web page list the same commands.
type SlashCommandSpec struct {
	Name string `json:"name"`
	Args string `json:"args,omitempty"`
	Help string `json:"help"`
}

// SlashCommands returns the slash commands in menu order.
func SlashCommands() []SlashCommandSpec {
	return []SlashCommandSpec{
		{Name: "inspector", Help: "cached prompt, layers, analytics"},
		{Name: "model", Args: "<id> [--default]", Help: "switch the model; --default saves it to the global catalog"},
		{Name: "models", Help: "list the model catalog"},
		{Name: "effort", Args: "[minimal|low|medium|high|default]", Help: "reasoning effort of the model; default lets the endpoint decide"},
		{Name: "bash", Args: "<command>", Help: "run a shell command"},
		{Name: "rtk", Args: "[show|verify|stats|clear-stats|reset]", Help: "command rewrite and output compaction"},
		{Name: "doctor", Args: "[show|fix]", Help: "external programs the harness calls: check them, install the missing ones"},
		{Name: "remember", Args: "<type> <key> <title> [--claim ...] [--impact ...]", Help: "write one record of the project memory into the notes, through the Gate"},
		{Name: "memory", Help: "review of the project memory: the inbox, the records, what a turn carried"},
		{Name: "research", Args: "<goal>", Help: "investigate on a child agent, read-only"},
		{Name: "skills", Args: "[name]", Help: "skills of the project: the catalog, or one skill file"},
		{Name: "lang", Args: "[go|c|php|android|sysops|frontend|none]", Help: "pick the built-in specialization template of the system prompt, saved to .ksh/config.json"},
		{Name: "style", Args: "[restrained|creative]", Help: "pick the change style of the system prompt, saved to .ksh/config.json"},
		{Name: "project", Args: "[path]", Help: "switch the project: /project picks a directory, /project <path> opens it"},
		{Name: "usage", Help: "token spend of the session: per-model totals; a GLM model adds the live account quota"},
		{Name: "advisor", Args: "[on|off|status]", Help: "background reviewer: /advisor toggles it, saved to the project config"},
		{Name: "compact", Help: "fold the old conversation into a deterministic summary; recall reads it back"},
		{Name: "new", Help: "start a fresh session"},
		{Name: "resume", Args: "<n>", Help: "resume a saved session"},
		{Name: "fork", Args: "[<n>]", Help: "fork the session from a message: /fork picks one, /fork <n> forks from the cached list; history after it is deleted"},
		{Name: "delete", Args: "<n>", Help: "delete a session: /delete picks one, /delete <n> removes it"},
		{Name: "delete-all", Help: "delete every session of this project except the open one"},
		{Name: "abort", Help: "stop the running turn"},
		{Name: "help", Help: "show this list"},
		{Name: "quit", Help: "quit ksh"},
	}
}

// IsSlashCommand reports whether a draft is a command and not a path: only a
// leading word the table knows turns a "/" draft into a command, so a prompt like
// "/usr/local/bin/ksh -n ." reaches the model as text.
func IsSlashCommand(draft string) bool {
	if !strings.HasPrefix(draft, "/") {
		return false
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(draft, "/"), " ")
	for _, spec := range SlashCommands() {
		if spec.Name == name {
			return true
		}
	}
	return false
}

// TextDeltaData is the payload of EventTextDelta.
type TextDeltaData struct {
	Text string `json:"text"`
}

// ThinkingDeltaData is the payload of EventThinkingDelta.
type ThinkingDeltaData struct {
	Thinking string `json:"thinking"`
}

// ToolCallDeltaData is the payload of EventToolCallDelta: how much of a tool
// call the model has written so far, and the arguments as far as they have
// arrived. Args is a partial JSON document carried as text, so a client renders
// the call growing and parses it tolerantly. The counts are of the arguments,
// not of the file a call will produce.
type ToolCallDeltaData struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name"`
	Bytes int    `json:"bytes"`
	Lines int    `json:"lines"`
	Args  string `json:"args,omitempty"`
}

// ToolStartData is the payload of EventToolStart.
type ToolStartData struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

// ToolUpdateData is the payload of EventToolUpdate.
type ToolUpdateData struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// ToolEndData is the payload of EventToolEnd.
type ToolEndData struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
	// Images describes the attachments a result carried, without their bytes: a
	// client shows what was attached, the payload stays in the session.
	Images []ImageRef `json:"images,omitempty"`
}

// ImageRef describes one image attachment: what it is, not the payload. Bytes
// is the size of the base64 payload as it travels, which a client shows without
// decoding the image.
type ImageRef struct {
	Filename string `json:"filename,omitempty"`
	MIME     string `json:"mime"`
	Bytes    int    `json:"bytes"`
}

// TurnEndData is the payload of EventTurnEnd.
type TurnEndData struct {
	StopReason string          `json:"stop_reason,omitempty"`
	Usage      json.RawMessage `json:"usage,omitempty"`
}

// RequestReportData is the payload of EventRequestReport.
type RequestReportData struct {
	Report json.RawMessage `json:"report"`
}

// CacheReportData is the payload of EventCacheReport.
type CacheReportData struct {
	Usage json.RawMessage `json:"usage"`
}

// SpeedReportData is the payload of EventSpeedReport. A rate of zero means the
// endpoint did not report it, and Reason says why.
type SpeedReportData struct {
	Model       string  `json:"model"`
	PrefillTokS float64 `json:"prefill_tok_s"`
	DecodeTokS  float64 `json:"decode_tok_s"`
	Source      string  `json:"source,omitempty"`
	Reason      string  `json:"reason,omitempty"`
}

// QueueUpdateData is the payload of EventQueueUpdate.
type QueueUpdateData struct {
	Steer    int `json:"steer"`
	FollowUp int `json:"follow_up"`
}

// ModelChangeData is the payload of EventModelChange.
type ModelChangeData struct {
	Model string `json:"model"`
	// Effort is the reasoning effort the model now asks the endpoint for. Empty
	// means the endpoint decides.
	Effort string `json:"effort,omitempty"`
}

// LogData is the payload of EventLog.
type LogData struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

// ProjectChangeData is the payload of EventProjectChange: the project the agent
// runs on now, named, rooted and with the session file it writes.
type ProjectChangeData struct {
	Project     string `json:"project"`
	Root        string `json:"root"`
	SessionPath string `json:"session_path"`
}

// SessionChangeData is the payload of EventSessionChange: the handle of the
// session the next turn writes to.
type SessionChangeData struct {
	SessionPath string `json:"session_path"`
}

// MemoryInboxData is the payload of EventMemoryInbox: the proposals that just
// landed in the inbox, so a client can tell what changed without re-reading
// the whole inbox to learn that something did.
type MemoryInboxData struct {
	Records []string `json:"records,omitempty"`
}

// PermissionOption is one answer a client offers for a permission request.
type PermissionOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// PermissionRequestData is the payload of EventPermissionRequest: the call the
// user is asked about, with the answers the server accepts for it.
type PermissionRequestData struct {
	RequestID string          `json:"request_id"`
	Tool      string          `json:"tool"`
	Title     string          `json:"title"`
	Args      json.RawMessage `json:"args,omitempty"`
	// Directory is the parent directory of the path the call writes, set only
	// when the request carries a path: a client shows it so the directory
	// decision names the directory it covers. Empty for a bash call.
	Directory string             `json:"directory,omitempty"`
	Options   []PermissionOption `json:"options"`
}

// PermissionSettledData is the payload of EventPermissionSettled: the decision
// a request got.
type PermissionSettledData struct {
	RequestID string `json:"request_id"`
	Decision  string `json:"decision"`
}

// AnswerPermissionParams is the payload of CmdAnswerPermission.
type AnswerPermissionParams struct {
	RequestID string `json:"request_id"`
	Decision  string `json:"decision"`
}

// PermissionOptions returns the answers a permission request carries. The list
// is the server's vocabulary: a client draws its buttons from it and does not
// invent decision ids of its own.
func PermissionOptions() []PermissionOption {
	return []PermissionOption{
		{ID: DecisionAllowOnce, Name: "Allow once", Kind: "allow_once"},
		{ID: DecisionAllowAlways, Name: "Always allow", Kind: "allow_always"},
		{ID: DecisionAllowAll, Name: "Allow all", Kind: "allow_all"},
		{ID: DecisionRejectOnce, Name: "Reject once", Kind: "reject_once"},
		{ID: DecisionRejectAlways, Name: "Always reject", Kind: "reject_always"},
	}
}

// PermissionOptionsFor returns the answers for one call: the base set, plus
// the directory decisions when dirKey names the directory the call acts in.
// A bash call with no single directory, or a call with no path, gets only
// the base set.
func PermissionOptionsFor(args json.RawMessage, dirKey string) []PermissionOption {
	options := PermissionOptions()
	if dirKey == "" {
		return options
	}
	return append(options,
		PermissionOption{ID: DecisionAllowDirectory, Name: "Allow for directory", Kind: "allow_directory"},
		PermissionOption{ID: DecisionRejectDirectory, Name: "Reject for directory", Kind: "reject_directory"},
	)
}

// NewResponse encodes data into a successful response for cmd.
func NewResponse(cmd Command, data any) (*Response, error) {
	payload, err := marshalData(data)
	if err != nil {
		return nil, err
	}
	return &Response{
		ID:      cmd.ID,
		Type:    ResponseType,
		Command: cmd.Type,
		Success: true,
		Data:    payload,
	}, nil
}

// NewErrorResponse builds a failed response for cmd.
func NewErrorResponse(cmd Command, code, message string) *Response {
	return &Response{
		ID:      cmd.ID,
		Type:    ResponseType,
		Command: cmd.Type,
		Success: false,
		Error:   &Error{Code: code, Message: message},
	}
}

// NewEvent encodes data into an event of the given type.
func NewEvent(typ string, data any) (*Event, error) {
	payload, err := marshalData(data)
	if err != nil {
		return nil, err
	}
	return &Event{Type: typ, Data: payload}, nil
}

func marshalData(data any) (json.RawMessage, error) {
	if data == nil {
		return nil, nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return raw, nil
}
