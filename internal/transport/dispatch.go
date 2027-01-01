package transport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// bashTimeout bounds one direct bash command from the client.
const bashTimeout = 60 * time.Second

// maxPromptImageBytes bounds one attachment of a prompt: the record limit is
// 32 MB, and a client that sends more than this is sending a file, not a
// picture.
const maxPromptImageBytes = 8 << 20

// SessionRotator manages the session files of a running agent: it starts a
// fresh session in place, lists the sessions of the project, switches to an
// existing one, and removes them. It is the app's method set, injected so the
// transport does not import the app.
type SessionRotator interface {
	NewSession() (string, error)
	ListSessions() ([]session.Summary, error)
	ListSessionsPage(offset, limit int) ([]session.Summary, int, error)
	ResumeSession(path string) (string, error)
	DeleteSession(path string) (string, error)
	ForkSession(entryID string) (int, error)
	DeleteSessions() (int, error)
}

// DoctorReporter answers the /doctor command: the external programs the harness
// calls, and the install of the ones the machine lacks. It is the app's method,
// injected so the transport does not import the app.
type DoctorReporter interface {
	Doctor(ctx context.Context, action string) (json.RawMessage, error)
}

// RTKReporter answers the /rtk command of the output optimizer. It is the
// app's method, injected so the transport does not import the app.
type RTKReporter interface {
	RTK(ctx context.Context, action string) (json.RawMessage, error)
}

// UsageReporter answers the /usage command: the token spend of the open
// session, plus the live account quota for a GLM model. It is the app's
// method, injected so the transport does not import the app.
type UsageReporter interface {
	Usage(ctx context.Context) (json.RawMessage, error)
}

// Researcher answers the /research command: one child run on the parent's
// prefix. It is the app's method, injected so the transport does not import the
// app.
type Researcher interface {
	Research(ctx context.Context, goal, scope, report string, emit func(string)) (json.RawMessage, error)
}

// AdvisorControl answers the /advisor command: on, off, toggle and status.
// It is the app's method, injected so the transport does not import the app.
type AdvisorControl interface {
	Advisor(action, model string) (json.RawMessage, error)
	SetAdvisor(params protocol.AdvisorParams) (json.RawMessage, error)
}

// SkillReporter answers the /skills command: the skills of the open project.
// It is the app's method, injected so the transport does not import the app.
type SkillReporter interface {
	Skills(ctx context.Context, name string) (json.RawMessage, error)
}

// Compactor answers the /compact command: fold the live window of the session
// into a deterministic summary. It is the app's method, injected so the
// transport does not import the app.
type Compactor interface {
	Compact(ctx context.Context) (json.RawMessage, error)
}

// ModelCatalog answers the model commands of the open project. It is a
// point-of-use interface because a project switch replaces the catalog the
// models come from: the dispatcher reads the current one through the app.
type ModelCatalog interface {
	Get(id string) (provider.Model, bool)
	List() []provider.Model
}

// ProjectSwitcher answers the project commands: the directories a client can pick
// as the project, and the switch to one of them. It is the app's method set,
// injected so the transport does not import the app.
type ProjectSwitcher interface {
	ListProjects(path string) (json.RawMessage, error)
	SetProject(path string) (json.RawMessage, error)
	// ForgetProject drops one root from the recent-project list of the install.
	ForgetProject(path string) (json.RawMessage, error)
}

// Settings answers the settings commands: the specialization template of the open
// project, the reasoning effort of the running model, and the changes a client can
// make. It is the app's method set, injected so the transport does not import the
// app.
type Settings interface {
	Lang() (string, []string)
	SetLang(language string) (json.RawMessage, error)
	Style() (string, []string)
	SetStyle(style string) (json.RawMessage, error)
	SetEffort(effort string) (json.RawMessage, error)
	// SwitchModel switches the running model, keeping the project reasoning
	// effort that a fresh start would apply over the new model's catalog value.
	SwitchModel(id string) error
	// SetDefaultModel stores a model as the default of the global catalog.
	SetDefaultModel(id string) (json.RawMessage, error)
}

// ConfigPanel answers the get_config and set_config commands: the editable
// sections of config.json with their effective values, and validated writes.
// It is the app's method set, injected so the transport does not import the app.
type ConfigPanel interface {
	ConfigPanelFor(scope string) (json.RawMessage, error)
	SetConfigPanel(params protocol.SetConfigParams) (json.RawMessage, error)
}

// FileLister answers the list_files command: the project files a client
// completes @ mentions from. It is the app's method, injected so the transport
// does not import the app.
type FileLister interface {
	ListFiles(ctx context.Context, path string) ([]string, error)
}

// Deps is what a dispatcher needs: one agent, its model catalog, and the app
// methods the extra commands call. Sessions, rtk, doctor, researcher,
// compaction, files and projects may be nil, which leaves their commands
// unsupported.
type Deps struct {
	Agent    *core.Agent
	Catalog  ModelCatalog
	Sessions SessionRotator
	RTK      RTKReporter
	Doctor   DoctorReporter
	Research Researcher
	Advisor  AdvisorControl
	Compact  Compactor
	Files    FileLister
	Project  ProjectSwitcher
	Settings Settings
	// Memory answers the /remember command: the project memory of the open
	// project. It is nil for a project that never turned the memory on.
	Memory MemoryWriter
	// Skills answers the /skills command: the skills of the open project.
	Skills SkillReporter
	// Usage answers the /usage command: the token spend of the open session,
	// plus the live account quota for a GLM model.
	Usage UsageReporter
	// Git answers the branch of the open project's working tree, which the
	// state a client polls carries beside the project name. It is nil for a
	// project with no git wiring, and the answer carries an empty branch.
	Git BranchReader
	// Permissions answers the answer_permission command: the gate that put the
	// request to the clients. It is nil for a project that asks no permission,
	// and the command is refused.
	Permissions PermissionAnswerer
	// ConfigPanel answers the settings panel commands: read and update the
	// editable sections of the project config.json.
	ConfigPanel ConfigPanel
	// Tasks answers the queue commands and holds project locks.
	Tasks TaskManager
}

// BranchReader reads the branch of the project working tree. It is the app's
// method, injected so the transport does not shell out on its own.
type BranchReader interface {
	Branch(ctx context.Context) string
	// ChangedFiles lists the working tree's differences from HEAD for the
	// changed_files command.
	ChangedFiles(ctx context.Context) ([]protocol.ChangedFile, error)
	// FileDiff returns the unified diff of one changed file against HEAD.
	FileDiff(ctx context.Context, path string) (string, bool, error)
}

// PermissionAnswerer settles one permission request a client answered. It is
// the gate of the project, injected so the dispatcher owns no pending map.
type PermissionAnswerer interface {
	Answer(ctx context.Context, requestID, decision string) error
}

// TaskManager answers the queue commands and guards a locked project's
// working tree against manual prompt and steer. It is process-wide: one
// manager serves every project of the server.
type TaskManager interface {
	Create(ctx context.Context, params protocol.TaskCreateParams) (*protocol.Task, error)
	Delete(ctx context.Context, params protocol.TaskDeleteParams) error
	Edit(ctx context.Context, params protocol.TaskEditParams) (*protocol.Task, error)
	Reorder(ctx context.Context, params protocol.TaskReorderParams) ([]protocol.Task, error)
	List(ctx context.Context, params protocol.TaskListParams) (protocol.TaskListPage, error)
	Get(ctx context.Context, id string) (protocol.TaskGetReport, error)
	Transition(ctx context.Context, params protocol.TaskTransitionParams) (*protocol.Task, error)
	Command(ctx context.Context, params protocol.TasksParams) (protocol.TasksStatus, error)
	ForceStopProject(ctx context.Context, root string) (bool, error)
	IsProjectLocked(root string) bool
}

// MemoryWriter answers the /remember command. It is the app's method, injected
// so the transport does not import the app.
type MemoryWriter interface {
	Remember(ctx context.Context, text string) (json.RawMessage, error)
	// Review is the review of the memory from a client: the inbox, the actions
	// over one proposal, what a turn carried and the verdict of a user.
	Review(ctx context.Context, params protocol.MemoryReviewParams) (json.RawMessage, error)
}

// EventSink receives an event a command produces outside the agent stream, so
// the transport that owns the command can put it on the wire.
type EventSink func(protocol.Event)

// Dispatcher answers protocol commands for one agent. It is transport
// agnostic: the stdio server and the HTTP server both drive it, and both get
// the same answer to the same command.
type Dispatcher struct {
	deps Deps
}

// NewDispatcher returns a dispatcher for the given dependencies.
func NewDispatcher(deps Deps) *Dispatcher {
	return &Dispatcher{deps: deps}
}

// Dispatch answers one command. sink may be nil; a command that streams (bash)
// reports through it. The return is the data of a successful response, or the
// code and message of a failed one.
func (d *Dispatcher) Dispatch(ctx context.Context, cmd protocol.Command, sink EventSink) (any, string, string) {
	switch cmd.Type {
	case protocol.CmdPrompt:
		return d.prompt(ctx, cmd)
	case protocol.CmdSteer:
		return d.steer(cmd)
	case protocol.CmdAbort:
		return d.abort(ctx)
	case protocol.CmdGetState:
		return d.state(ctx), "", ""
	case protocol.CmdGetMessages:
		return d.messages(cmd)
	case protocol.CmdSetModel:
		return d.setModel(cmd)
	case protocol.CmdListModels:
		return d.deps.Catalog.List(), "", ""
	case protocol.CmdAnalyzeRequest:
		return d.analyze()
	case protocol.CmdGetCommands:
		return d.commands(), "", ""
	case protocol.CmdListFiles:
		return d.listFiles(ctx, cmd)
	case protocol.CmdChangedFiles:
		return d.changedFiles(ctx)
	case protocol.CmdChangedFileDiff:
		return d.changedFileDiff(ctx, cmd)
	case protocol.CmdListProjects:
		return d.listProjects(cmd)
	case protocol.CmdSetProject:
		return d.setProject(cmd)
	case protocol.CmdForgetProject:
		return d.forgetProject(cmd)
	case protocol.CmdGetSettings:
		return d.settings()
	case protocol.CmdSetLang:
		return d.setLang(cmd)
	case protocol.CmdSetStyle:
		return d.setStyle(cmd)
	case protocol.CmdSetEffort:
		return d.setEffort(cmd)
	case protocol.CmdGetConfig:
		return d.getConfig(cmd)
	case protocol.CmdSetConfig:
		return d.setConfig(cmd)
	case protocol.CmdBash:
		return d.bash(ctx, cmd, sink)
	case protocol.CmdRTK:
		return d.rtk(ctx, cmd)
	case protocol.CmdDoctor:
		return d.doctor(ctx, cmd)
	case protocol.CmdResearch:
		return d.runResearch(ctx, cmd, sink)
	case protocol.CmdAdvisor:
		return d.advisor(ctx, cmd)
	case protocol.CmdSkills:
		return d.skills(ctx, cmd)
	case protocol.CmdUsage:
		return d.usage(ctx)
	case protocol.CmdRemember:
		return d.remember(ctx, cmd)
	case protocol.CmdMemoryReview:
		return d.memoryReview(ctx, cmd)
	case protocol.CmdCompact:
		return d.runCompact(ctx)
	case protocol.CmdNewSession:
		return d.newSession()
	case protocol.CmdListSessions:
		return d.listSessions(cmd)
	case protocol.CmdResumeSession:
		return d.resumeSession(cmd)
	case protocol.CmdForkSession:
		return d.forkSession(cmd)
	case protocol.CmdDeleteSession:
		return d.deleteSession(cmd)
	case protocol.CmdDeleteAllSessions:
		return d.deleteAllSessions()
	case protocol.CmdAnswerPermission:
		return d.answerPermission(ctx, cmd)
	case protocol.CmdTaskCreate:
		return d.taskCreate(ctx, cmd)
	case protocol.CmdTaskDelete:
		return d.taskDelete(ctx, cmd)
	case protocol.CmdTaskEdit:
		return d.taskEdit(ctx, cmd)
	case protocol.CmdTaskReorder:
		return d.taskReorder(ctx, cmd)
	case protocol.CmdTaskList:
		return d.taskList(ctx, cmd)
	case protocol.CmdTaskGet:
		return d.taskGet(ctx, cmd)
	case protocol.CmdTaskTransition:
		return d.taskTransition(ctx, cmd)
	case protocol.CmdTasks:
		return d.tasksCommand(ctx, cmd)
	default:
		return nil, "unknown_command", fmt.Sprintf("command %q is not supported", cmd.Type)
	}
}

// answerPermission settles the permission request a client answered from its
// modal. The gate answers a request once, so a second window that clicked the
// same request learns the answer of the first stands.
func (d *Dispatcher) answerPermission(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.Permissions == nil {
		return nil, "gate_off", "this project asks no permission: start the server with --paranoid"
	}

	var params protocol.AnswerPermissionParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", fmt.Sprintf("decoding answer_permission: %v", err)
	}
	if strings.TrimSpace(params.RequestID) == "" {
		return nil, "bad_params", "answer_permission needs a request_id"
	}

	if err := d.deps.Permissions.Answer(ctx, params.RequestID, params.Decision); err != nil {
		return nil, "answer_failed", err.Error()
	}

	return protocol.PermissionSettledData(params), "", ""
}

// state is the agent snapshot with the branch of the project working tree added.
// The branch is a fact of the directory and not of the agent, so it rides the
// answer where the root is known; the field is always present, empty when the
// tree is no checkout.
func (d *Dispatcher) state(ctx context.Context) any {
	snapshot := d.deps.Agent.State()
	var branch string
	if d.deps.Git != nil {
		branch = d.deps.Git.Branch(ctx)
	}

	return struct {
		*core.State
		Branch string `json:"branch"`
	}{State: &snapshot, Branch: branch}
}

func (d *Dispatcher) prompt(ctx context.Context, cmd protocol.Command) (any, string, string) {
	var params protocol.PromptParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	images, code, message := wireImages(params.Images)
	if code != "" {
		return nil, code, message
	}
	// An image may be the whole message: the core starts a run on pixels alone.
	if params.Message == "" && len(images) == 0 {
		return nil, "bad_params", "message is required"
	}
	if code, message := d.checkProjectLock(); code != "" {
		return nil, code, message
	}
	if params.Mode == protocol.ModeSteer {
		d.deps.Agent.SteerImages(params.Message, images)
		return nil, "", ""
	}
	// A follow-up has a queue to join only while a run is in progress: the core
	// drains that queue at the end of the run. The agent answers the join
	// atomically, so a run that settles in this moment cannot leave the message
	// in a queue nobody drains, and it goes straight into a run of its own.
	if params.Mode == protocol.ModeFollowUp && d.deps.Agent.FollowUpImages(params.Message, images) {
		return nil, "", ""
	}
	if err := d.deps.Agent.PromptImages(ctx, params.Message, images); err != nil {
		return nil, "prompt_failed", err.Error()
	}
	return map[string]any{"accepted": true}, "", ""
}

// wireImages validates prompt attachments and turns them into provider images.
// A payload that is not base64, not an image, or too large is refused here, at
// the trust boundary: it must not reach the session file, where every later
// turn of the conversation would carry the broken bytes.
func wireImages(items []protocol.ImagePayload) ([]provider.Image, string, string) {
	if len(items) == 0 {
		return nil, "", ""
	}

	images := make([]provider.Image, 0, len(items))
	for _, item := range items {
		raw, err := base64.StdEncoding.DecodeString(item.DataB64)
		if err != nil {
			return nil, "bad_params", fmt.Sprintf("image %s is not base64: %v", item.Filename, err)
		}
		if len(raw) > maxPromptImageBytes {
			return nil, "bad_params", fmt.Sprintf("image %s is %d bytes, over the %d byte limit",
				item.Filename, len(raw), maxPromptImageBytes)
		}
		mime := anchor.ImageMIME(raw)
		if mime == "" {
			return nil, "bad_params", fmt.Sprintf("image %s is not a recognized image format", item.Filename)
		}
		// The sniffed type is the one shipped: a client that names a payload
		// wrongly would hand the endpoint bytes it does not decode.
		images = append(images, provider.Image{
			MIME:     mime,
			DataB64:  item.DataB64,
			Filename: item.Filename,
		})
	}

	return images, "", ""
}

func (d *Dispatcher) steer(cmd protocol.Command) (any, string, string) {
	var params protocol.PromptParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	images, code, message := wireImages(params.Images)
	if code != "" {
		return nil, code, message
	}
	if code, message := d.checkProjectLock(); code != "" {
		return nil, code, message
	}
	d.deps.Agent.SteerImages(params.Message, images)
	return nil, "", ""
}

// messages answers get_messages. The history is paged because a session with
// image attachments is a snapshot of megabytes, and a client that only wants
// the tail must not pay for the whole conversation.
func (d *Dispatcher) messages(cmd protocol.Command) (any, string, string) {
	var params protocol.MessagesParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	if params.Offset < 0 || params.Limit < 0 {
		return nil, "bad_params", "offset and limit must not be negative"
	}

	all := d.deps.Agent.Messages()
	page := protocol.MessagesPage{Total: len(all), Offset: params.Offset}

	start := params.Offset
	if start > len(all) {
		start = len(all)
	}
	end := len(all)
	// The limit is compared, never added to the offset: a client that sends a
	// limit near the integer ceiling would overflow the sum into a negative end
	// and the slice below would panic the whole server.
	if params.Limit > 0 && params.Limit < end-start {
		end = start + params.Limit
	}
	page.Messages = all[start:end]
	page.Artifacts = pageArtifacts(d.deps.Agent.Session(), all, start, end)

	return page, "", ""
}

// pageArtifacts returns the artifacts anchored to the messages of this page.
// An artifact whose anchor was compacted away or belongs to another branch has
// no message in all and stays out of the snapshot.
func pageArtifacts(sess *session.Session, all []provider.Message, start, end int) []protocol.Artifact {
	if sess == nil {
		return nil
	}
	stored := sess.Artifacts()
	if len(stored) == 0 {
		return nil
	}
	index := make(map[string]int, len(all))
	for i, msg := range all {
		if msg.EntryID != "" {
			index[msg.EntryID] = i
		}
	}
	var out []protocol.Artifact
	for _, art := range stored {
		if art.After == "" {
			if start == 0 {
				out = append(out, art)
			}
			continue
		}
		if at, ok := index[art.After]; ok && at >= start && at < end {
			out = append(out, art)
		}
	}

	return out
}

// setModel switches the running model and, when the payload asks for it, stores
// it as the default of the global catalog. The switch happens first: a client
// that asked for the save still gets the model it picked, and a refusal to write
// the file is reported on top of it.
func (d *Dispatcher) setModel(cmd protocol.Command) (any, string, string) {
	var params protocol.SetModelParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	model, ok := d.deps.Catalog.Get(params.Model)
	if !ok {
		return nil, "unknown_model", fmt.Sprintf("model %q is not in the catalog", params.Model)
	}
	if d.deps.Settings != nil {
		if err := d.deps.Settings.SwitchModel(params.Model); err != nil {
			return nil, "set_model_failed", err.Error()
		}
	} else {
		d.deps.Agent.SetModel(model)
	}

	data := map[string]any{"model": model.ID}
	if !params.Save {
		return data, "", ""
	}
	if d.deps.Settings == nil {
		return nil, "unsupported", "the default model cannot be saved in this server"
	}
	report, err := d.deps.Settings.SetDefaultModel(model.ID)
	if err != nil {
		data["saved"] = false
		data["error"] = err.Error()

		return data, "", ""
	}
	var saved struct {
		Config string `json:"config"`
	}
	if json.Unmarshal(report, &saved) == nil && saved.Config != "" {
		data["config"] = saved.Config
	}
	data["saved"] = true

	return data, "", ""
}

func (d *Dispatcher) analyze() (any, string, string) {
	report, verdict, err := d.deps.Agent.Preview()
	if err != nil {
		return nil, "analyze_failed", err.Error()
	}
	return map[string]any{"report": json.RawMessage(report), "verdict": verdict}, "", ""
}

func (d *Dispatcher) commands() any {
	var toolNames []string
	if d.deps.Agent != nil {
		toolNames = d.deps.Agent.Tools().Names()
	}
	var models []provider.Model
	if d.deps.Catalog != nil {
		models = d.deps.Catalog.List()
	}
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return map[string]any{
		"commands": []string{
			protocol.CmdPrompt, protocol.CmdSteer, protocol.CmdAbort,
			protocol.CmdGetState, protocol.CmdGetMessages, protocol.CmdSetModel,
			protocol.CmdListModels, protocol.CmdAnalyzeRequest, protocol.CmdGetCommands,
			protocol.CmdListFiles, protocol.CmdBash, protocol.CmdRTK, protocol.CmdDoctor, protocol.CmdResearch, protocol.CmdChangedFiles, protocol.CmdChangedFileDiff,
			protocol.CmdListProjects, protocol.CmdSetProject, protocol.CmdForgetProject,
			protocol.CmdGetSettings, protocol.CmdSetLang, protocol.CmdSetStyle, protocol.CmdSetEffort,
			protocol.CmdGetConfig, protocol.CmdSetConfig, protocol.CmdRemember,
			protocol.CmdMemoryReview,
			protocol.CmdSkills, protocol.CmdUsage, protocol.CmdAnswerPermission,
			protocol.CmdCompact, protocol.CmdNewSession, protocol.CmdListSessions,
			protocol.CmdAdvisor,
			protocol.CmdResumeSession, protocol.CmdForkSession, protocol.CmdDeleteSession, protocol.CmdDeleteAllSessions,
			protocol.CmdTaskCreate, protocol.CmdTaskDelete, protocol.CmdTaskEdit, protocol.CmdTaskReorder, protocol.CmdTaskList, protocol.CmdTaskGet,
			protocol.CmdTaskTransition, protocol.CmdTasks,
		},
		"slash":  protocol.SlashCommands(),
		"tools":  toolNames,
		"models": ids,
	}
}

// listFiles answers the list_files command: the project files a client completes
// @ mentions from, as project-relative slash paths. A path in the payload lists
// that one directory instead, which is how a mention reaches "~", "/" and "..".
func (d *Dispatcher) listFiles(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.Files == nil {
		return nil, "unsupported", "list_files is not available in this server"
	}

	var params protocol.ListFilesParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}

	paths, err := d.deps.Files.ListFiles(ctx, params.Path)
	if err != nil {
		return nil, "list_files_failed", err.Error()
	}

	return map[string]any{"files": paths, "count": len(paths)}, "", ""
}

// changedFiles answers the changed_files command: the working tree's
// differences from HEAD, with the count the rail button's bubble shows.
func (d *Dispatcher) changedFiles(ctx context.Context) (any, string, string) {
	if d.deps.Git == nil {
		return nil, "unsupported", "changed_files is not available in this server"
	}
	changed, err := d.deps.Git.ChangedFiles(ctx)
	if err != nil {
		return nil, "changed_files_failed", err.Error()
	}
	return map[string]any{"files": changed, "count": len(changed)}, "", ""
}

// changedFileDiff answers the changed_file_diff command: the unified diff of
// one changed file, which the panel draws side by side.
func (d *Dispatcher) changedFileDiff(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.Git == nil {
		return nil, "unsupported", "changed_file_diff is not available in this server"
	}
	var params protocol.ChangedFileDiffParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	if params.Path == "" {
		return nil, "bad_params", "path is required"
	}
	diff, truncated, err := d.deps.Git.FileDiff(ctx, params.Path)
	if err != nil {
		return nil, "changed_file_diff_failed", err.Error()
	}
	return map[string]any{"path": params.Path, "diff": diff, "truncated": truncated}, "", ""
}

// projectParams reads the payload of the project commands. An empty payload is
// allowed: the list opens on the siblings of the open project.
func projectParams(cmd protocol.Command) (protocol.ProjectParams, string, string) {
	var params protocol.ProjectParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return params, "bad_params", err.Error()
		}
	}

	return params, "", ""
}

// listProjects answers the project picker: the directories a client can pick as
// the project, with the recents of this install.
func (d *Dispatcher) listProjects(cmd protocol.Command) (any, string, string) {
	if d.deps.Project == nil {
		return nil, "unsupported", "project selection is not available in this server"
	}
	params, code, message := projectParams(cmd)
	if code != "" {
		return nil, code, message
	}

	report, err := d.deps.Project.ListProjects(params.Path)
	if err != nil {
		return nil, "list_projects_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// setProject switches the client to another project directory. Whether a running
// turn is in the way is the switcher's call: a server that opens the directory
// beside the running projects touches nothing the turn owns, while an in-place
// switch of the process owner refuses it in the app, atomically with the swap.
func (d *Dispatcher) setProject(cmd protocol.Command) (any, string, string) {
	if d.deps.Project == nil {
		return nil, "unsupported", "project selection is not available in this server"
	}
	params, code, message := projectParams(cmd)
	if code != "" {
		return nil, code, message
	}
	if params.Path == "" {
		return nil, "bad_params", "path is required"
	}

	report, err := d.deps.Project.SetProject(params.Path)
	if err != nil {
		return nil, "set_project_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// forgetProject answers the picker's remove: one root leaves the recent-project
// list of this install. The directory on disk is not touched, so no running turn
// is in the way and the command is never busy.
func (d *Dispatcher) forgetProject(cmd protocol.Command) (any, string, string) {
	if d.deps.Project == nil {
		return nil, "unsupported", "project selection is not available in this server"
	}
	params, code, message := projectParams(cmd)
	if code != "" {
		return nil, code, message
	}
	if params.Path == "" {
		return nil, "bad_params", "path is required"
	}

	report, err := d.deps.Project.ForgetProject(params.Path)
	if err != nil {
		return nil, "forget_project_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// settings answers the settings command: what the open project runs on and the
// vocabulary a picker offers, in one answer, so a client builds its menu from a
// single read.
func (d *Dispatcher) settings() (any, string, string) {
	if d.deps.Settings == nil {
		return nil, "unsupported", "settings are not available in this server"
	}
	language, languages := d.deps.Settings.Lang()
	style, styles := d.deps.Settings.Style()
	advisorState := map[string]any{"enabled": false, "model": "", "reasoningEffort": "", "state": "disabled", "reviewInterval": 5, "maxNotesPerUpdate": 4, "immuneTurns": 3, "continueSeverity": "blocker", "reviewMode": "turn"}
	if advisorStateProvider, ok := d.deps.Settings.(interface {
		AdvisorState() (bool, string, string, string, int, int, int, string, string)
	}); ok {
		enabled, model, effort, state, reviewInterval, maxNotesPerUpdate, immuneTurns, continueSeverity, reviewMode := advisorStateProvider.AdvisorState()
		advisorState = map[string]any{"enabled": enabled, "model": model, "reasoningEffort": effort, "state": state, "reviewInterval": reviewInterval, "maxNotesPerUpdate": maxNotesPerUpdate, "immuneTurns": immuneTurns, "continueSeverity": continueSeverity, "reviewMode": reviewMode}
	}
	return map[string]any{
		"language":  language,
		"languages": languages,
		"style":     style,
		"styles":    styles,
		"effort":    d.deps.Agent.Model().ReasoningEffort,
		"efforts":   provider.Efforts(),
		"advisor":   advisorState,
	}, "", ""
}

// getConfig reports the settings panel: editable sections, effective values,
// vocabularies and whether each section applies without a restart.
func (d *Dispatcher) getConfig(cmd protocol.Command) (any, string, string) {
	if d.deps.ConfigPanel == nil {
		return nil, "unsupported", "settings panel is not available in this server"
	}
	var params protocol.GetConfigParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	data, err := d.deps.ConfigPanel.ConfigPanelFor(params.Scope)
	if err != nil {
		return nil, "config_failed", err.Error()
	}

	return json.RawMessage(data), "", ""
}

// setConfig writes validated keys of the global or project config.json. A live
// change to permissions.allowAll also updates the gate of the open project.
func (d *Dispatcher) setConfig(cmd protocol.Command) (any, string, string) {
	if d.deps.ConfigPanel == nil {
		return nil, "unsupported", "settings panel is not available in this server"
	}
	var params protocol.SetConfigParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	data, err := d.deps.ConfigPanel.SetConfigPanel(params)
	if err != nil {
		return nil, "set_config_failed", err.Error()
	}
	d.applyLivePanel(data)

	return json.RawMessage(data), "", ""
}

// applyLivePanel mirrors the live effective values of a fresh panel snapshot
// into the transport gate: the panel schema stays the one source of truth.
func (d *Dispatcher) applyLivePanel(data json.RawMessage) {
	setter, ok := d.deps.Permissions.(interface{ SetAllowAll(bool) })
	if !ok {
		return
	}
	var panel struct {
		Scope    string `json:"scope"`
		Sections []struct {
			Key    string `json:"key"`
			Live   bool   `json:"live"`
			Fields []struct {
				Key   string          `json:"key"`
				Value json.RawMessage `json:"value"`
			} `json:"fields"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(data, &panel); err != nil {
		return
	}
	// A global-scope write is a default for future sessions, never a live gate.
	if panel.Scope == protocol.ConfigScopeGlobal {
		return
	}
	for _, section := range panel.Sections {
		if section.Key != "permissions" || !section.Live {
			continue
		}
		for _, field := range section.Fields {
			if field.Key != "allowAll" {
				continue
			}
			var allow bool
			if err := json.Unmarshal(field.Value, &allow); err == nil {
				setter.SetAllowAll(allow)
			}
		}
	}
}

// setLang picks the built-in specialization template of the system prompt and rebuilds
// the prompt of the running session. An empty language asks for no template. A
// turn in flight keeps the prompt it started with: the swap lands when the run
// ends.
func (d *Dispatcher) setLang(cmd protocol.Command) (any, string, string) {
	if d.deps.Settings == nil {
		return nil, "unsupported", "settings are not available in this server"
	}
	var params protocol.SetLangParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	report, err := d.deps.Settings.SetLang(strings.TrimSpace(params.Language))
	if err != nil {
		return nil, "set_lang_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// setStyle picks the change style of the system prompt and rebuilds the prompt
// of the running session. An empty style asks for the restrained default. A
// turn in flight keeps the prompt it started with: the swap lands when the run
// ends.
func (d *Dispatcher) setStyle(cmd protocol.Command) (any, string, string) {
	if d.deps.Settings == nil {
		return nil, "unsupported", "settings are not available in this server"
	}
	var params protocol.SetStyleParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	report, err := d.deps.Settings.SetStyle(strings.TrimSpace(params.Style))
	if err != nil {
		return nil, "set_style_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// setEffort sets the reasoning effort of the running model. The words "default",
// "none" and "off" are the effort switched off: the endpoint decides again.
func (d *Dispatcher) setEffort(cmd protocol.Command) (any, string, string) {
	if d.deps.Settings == nil {
		return nil, "unsupported", "settings are not available in this server"
	}
	var params protocol.SetEffortParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	effort := strings.TrimSpace(params.Effort)
	if effort == "default" || effort == "none" || effort == "off" {
		effort = ""
	}
	report, err := d.deps.Settings.SetEffort(effort)
	if err != nil {
		return nil, "set_effort_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// remember writes one record of the project memory into the notes. The whole
// argument line goes to the app: the shape of a record is the memory's business,
// and a client sends what the user typed.
func (d *Dispatcher) remember(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.Memory == nil {
		return nil, "unsupported", "the project has no memory"
	}

	var params protocol.RememberParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}

	report, err := d.deps.Memory.Remember(ctx, params.Text)
	if err != nil {
		return nil, "remember_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// skills answers the skills command: the catalog of the open project, or the
// text of one skill file. The report is pre-rendered text, so a client shows it
// without knowing how a skill is stored.
func (d *Dispatcher) skills(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.Skills == nil {
		return nil, "unsupported", "the skills feature is not active in this server"
	}

	var params protocol.SkillsParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}

	report, err := d.deps.Skills.Skills(ctx, params.Name)
	if err != nil {
		return nil, "skills_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// usage answers the usage command: the token spend of the open session, and
// for a GLM model the live quota of the account. Like skills, the report is
// pre-rendered text with the same totals as rows.
func (d *Dispatcher) usage(ctx context.Context) (any, string, string) {
	if d.deps.Usage == nil {
		return nil, "unsupported", "usage reporting is not available in this server"
	}

	report, err := d.deps.Usage.Usage(ctx)
	if err != nil {
		return nil, "usage_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// memoryReview answers the review of the project memory: the inbox, the actions
// over one proposal, what a turn carried and the verdict of a user. The action
// is validated by the app, which owns the memory.
func (d *Dispatcher) memoryReview(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.Memory == nil {
		return nil, "unsupported", "the project has no memory"
	}

	var params protocol.MemoryReviewParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}

	report, err := d.deps.Memory.Review(ctx, params)
	if err != nil {
		return nil, "memory_review_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

func (d *Dispatcher) bash(ctx context.Context, cmd protocol.Command, sink EventSink) (any, string, string) {
	var params protocol.BashParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	tool, ok := d.deps.Agent.Tools().Get("bash")
	if !ok {
		return nil, "no_bash", "the bash tool is not active"
	}

	args, err := json.Marshal(map[string]string{"command": params.Command})
	if err != nil {
		return nil, "encode_error", err.Error()
	}

	// The run streams its newest output line as tool_update keyed by the command
	// id, so a client shows a moving tail while a long command writes.
	emit := func(chunk string) {
		if sink == nil {
			return
		}
		event, err := protocol.NewEvent(protocol.EventToolUpdate, protocol.ToolUpdateData{ID: cmd.ID, Text: chunk})
		if err != nil {
			return
		}
		sink(*event)
	}

	runCtx, cancel := context.WithTimeout(ctx, bashTimeout)
	defer cancel()
	result, err := tool.Execute(runCtx, args, emit)
	if err != nil {
		return nil, "bash_failed", err.Error()
	}
	return map[string]any{"output": result.Content, "is_error": result.IsError}, "", ""
}

// rtk answers the optimizer command. The report is text the server renders,
// so a client shows it without knowing the feature's configuration.
func (d *Dispatcher) rtk(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.RTK == nil {
		return nil, "unsupported", "the rtk optimizer is not active in this server"
	}

	var params protocol.RTKParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}

	report, err := d.deps.RTK.RTK(ctx, params.Action)
	if err != nil {
		return nil, "rtk_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// doctor answers the doctor command. Like rtk, the report is text the server
// renders: a client shows the machine it runs on without probing it itself.
func (d *Dispatcher) doctor(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.Doctor == nil {
		return nil, "unsupported", "the doctor is not active in this server"
	}

	var params protocol.DoctorParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}

	report, err := d.deps.Doctor.Doctor(ctx, params.Action)
	if err != nil {
		return nil, "doctor_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// runResearch answers the research command: one child run, one report. The run
// is synchronous: the caller waits for the report, and cancelling the command
// context kills the child.
// advisor answers the /advisor command: on, off, toggle or status. An empty
// action toggles, so a bare /advisor from a client flips the reviewer.
func (d *Dispatcher) advisor(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if d.deps.Advisor == nil {
		return nil, "unsupported", "advisor is not available in this server"
	}
	var params protocol.AdvisorParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	if params.Action == "set" {
		report, err := d.deps.Advisor.SetAdvisor(params)
		if err != nil {
			return nil, "advisor_failed", err.Error()
		}
		return json.RawMessage(report), "", ""
	}
	report, err := d.deps.Advisor.Advisor(params.Action, params.Model)
	if err != nil {
		return nil, "advisor_failed", err.Error()
	}
	return json.RawMessage(report), "", ""
}
func (d *Dispatcher) runResearch(ctx context.Context, cmd protocol.Command, sink EventSink) (any, string, string) {
	if d.deps.Research == nil {
		return nil, "unsupported", "the research mode is not active in this server"
	}

	var params protocol.ResearchParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	if strings.TrimSpace(params.Goal) == "" {
		return nil, "bad_params", "goal is required"
	}

	// The run streams its activity as tool_update keyed by the command id, the
	// same shape a long bash command uses, so a client shows the child working.
	emit := func(chunk string) {
		if sink == nil {
			return
		}
		event, err := protocol.NewEvent(protocol.EventToolUpdate, protocol.ToolUpdateData{ID: cmd.ID, Text: chunk})
		if err != nil {
			return
		}
		sink(*event)
	}

	report, err := d.deps.Research.Research(ctx, params.Goal, params.Scope, params.Report, emit)
	if err != nil {
		return nil, "research_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// runCompact answers the compact command. A running turn is refused: the summary
// would stand in for messages the run has not written yet, and the model of that
// turn would read a history that moved under it.
func (d *Dispatcher) runCompact(ctx context.Context) (any, string, string) {
	if d.deps.Compact == nil {
		return nil, "unsupported", "session compaction is not active in this server"
	}
	if d.deps.Agent.State().Running {
		return nil, "busy", "a turn is running: abort it before compacting the session"
	}

	report, err := d.deps.Compact.Compact(ctx)
	if err != nil {
		return nil, "compact_failed", err.Error()
	}
	// The next turn would refresh the context metrics anyway; publishing the
	// report here keeps the status bar honest from the moment the summary lands.
	d.deps.Agent.PublishReport()

	return json.RawMessage(report), "", ""
}

// newSession starts a fresh session in place, so a running client gets a clean
// conversation without a restart. A running turn is refused: its messages would
// be split across two session files, which is not a history anyone can read.
func (d *Dispatcher) newSession() (any, string, string) {
	if d.deps.Sessions == nil {
		return nil, "unsupported", "new_session is not available in this server"
	}
	if d.deps.Agent.State().Running {
		return nil, "busy", "a turn is running: abort it before starting a new session"
	}

	path, err := d.deps.Sessions.NewSession()
	if err != nil {
		return nil, "new_session_failed", err.Error()
	}

	return map[string]any{"session_path": path}, "", ""
}

// maxSessionPage caps one list_sessions page: a picker that asked for more
// would describe the whole family anyway, which is the cost this bound keeps
// out of one request.
const maxSessionPage = 100

// listSessions describes one page of the session files of this project. It
// backs the list_sessions command: the client shows the page and hands one
// path to resume_session, asking for the next page while more remain.
func (d *Dispatcher) listSessions(cmd protocol.Command) (any, string, string) {
	if d.deps.Sessions == nil {
		return nil, "unsupported", "list_sessions is not available in this server"
	}
	var params protocol.ListSessionsParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	if params.Offset < 0 || params.Limit < 0 {
		return nil, "bad_params", "offset and limit must not be negative"
	}
	if params.Limit > maxSessionPage {
		params.Limit = maxSessionPage
	}
	summaries, total, err := d.deps.Sessions.ListSessionsPage(params.Offset, params.Limit)
	if err != nil {
		return nil, "list_sessions_failed", err.Error()
	}
	if summaries == nil {
		summaries = []session.Summary{}
	}
	return map[string]any{"sessions": summaries, "total": total, "offset": params.Offset}, "", ""
}

// resumeSession switches the running agent to an existing session file of this
// project. A running turn is refused: its messages would be appended to the
// resumed history, which is not a conversation anyone can read back.
func (d *Dispatcher) resumeSession(cmd protocol.Command) (any, string, string) {
	if d.deps.Sessions == nil {
		return nil, "unsupported", "resume_session is not available in this server"
	}
	if d.deps.Agent.State().Running {
		return nil, "busy", "a turn is running: abort it before resuming a session"
	}
	var params protocol.ResumeSessionParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	if params.Path == "" {
		return nil, "bad_params", "path is required"
	}

	path, err := d.deps.Sessions.ResumeSession(params.Path)
	if err != nil {
		return nil, "resume_session_failed", err.Error()
	}

	return map[string]any{"session_path": path}, "", ""
}

// forkSession rewinds the open session to one message and deletes the history
// after it. A running turn is refused: its messages would be appended to a
// history already cut.
func (d *Dispatcher) forkSession(cmd protocol.Command) (any, string, string) {
	if d.deps.Sessions == nil {
		return nil, "unsupported", "fork_session is not available in this server"
	}
	if d.deps.Agent.State().Running {
		return nil, "busy", "a turn is running: abort it before forking the session"
	}
	var params protocol.ForkSessionParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	if params.EntryID == "" {
		return nil, "bad_params", "entry_id is required"
	}
	removed, err := d.deps.Sessions.ForkSession(params.EntryID)
	if err != nil {
		return nil, "fork_session_failed", err.Error()
	}
	d.deps.Agent.PublishReport()
	return map[string]any{"entry_id": params.EntryID, "removed": removed}, "", ""
}

// deleteSession removes one session file of this project. The file the agent
// writes to is refused by the app, so a running turn needs no guard here: the
// history a client is reading cannot go out from under it.
func (d *Dispatcher) deleteSession(cmd protocol.Command) (any, string, string) {
	if d.deps.Sessions == nil {
		return nil, "unsupported", "delete_session is not available in this server"
	}
	var params protocol.DeleteSessionParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	if params.Path == "" {
		return nil, "bad_params", "path is required"
	}

	path, err := d.deps.Sessions.DeleteSession(params.Path)
	if err != nil {
		return nil, "delete_session_failed", err.Error()
	}

	return map[string]any{"deleted": path}, "", ""
}

// deleteAllSessions removes every session file of this project except the open
// one, and reports how many went.
func (d *Dispatcher) deleteAllSessions() (any, string, string) {
	if d.deps.Sessions == nil {
		return nil, "unsupported", "delete_all_sessions is not available in this server"
	}
	removed, err := d.deps.Sessions.DeleteSessions()
	if err != nil {
		return nil, "delete_sessions_failed", err.Error()
	}

	return map[string]any{"removed": removed}, "", ""
}

func (d *Dispatcher) requireTasks() (TaskManager, string, string) {
	if d.deps.Tasks == nil {
		return nil, "unsupported", "task queue is not available in this server"
	}
	return d.deps.Tasks, "", ""
}

func decodeTaskParams(cmd protocol.Command, dst any) (string, string) {
	if len(cmd.Params) == 0 {
		return "", ""
	}
	if err := json.Unmarshal(cmd.Params, dst); err != nil {
		return "bad_params", err.Error()
	}
	return "", ""
}

func (d *Dispatcher) taskCreate(ctx context.Context, cmd protocol.Command) (any, string, string) {
	mgr, code, message := d.requireTasks()
	if code != "" {
		return nil, code, message
	}
	var params protocol.TaskCreateParams
	if code, message := decodeTaskParams(cmd, &params); code != "" {
		return nil, code, message
	}
	task, err := mgr.Create(ctx, params)
	if err != nil {
		return nil, "task_create_failed", err.Error()
	}
	return task, "", ""
}

func (d *Dispatcher) taskDelete(ctx context.Context, cmd protocol.Command) (any, string, string) {
	mgr, code, message := d.requireTasks()
	if code != "" {
		return nil, code, message
	}
	var params protocol.TaskDeleteParams
	if code, message := decodeTaskParams(cmd, &params); code != "" {
		return nil, code, message
	}
	if params.ID == "" {
		return nil, "bad_params", "id is required"
	}
	if err := mgr.Delete(ctx, params); err != nil {
		return nil, "task_delete_failed", err.Error()
	}
	return map[string]any{"id": params.ID, "deleted": true}, "", ""
}

func (d *Dispatcher) taskEdit(ctx context.Context, cmd protocol.Command) (any, string, string) {
	mgr, code, message := d.requireTasks()
	if code != "" {
		return nil, code, message
	}
	var params protocol.TaskEditParams
	if code, message := decodeTaskParams(cmd, &params); code != "" {
		return nil, code, message
	}
	if params.ID == "" {
		return nil, "bad_params", "id is required"
	}
	task, err := mgr.Edit(ctx, params)
	if err != nil {
		return nil, "task_edit_failed", err.Error()
	}
	return task, "", ""
}

func (d *Dispatcher) taskReorder(ctx context.Context, cmd protocol.Command) (any, string, string) {
	mgr, code, message := d.requireTasks()
	if code != "" {
		return nil, code, message
	}
	var params protocol.TaskReorderParams
	if code, message := decodeTaskParams(cmd, &params); code != "" {
		return nil, code, message
	}
	if len(params.IDs) == 0 {
		return nil, "bad_params", "ids is required"
	}
	tasks, err := mgr.Reorder(ctx, params)
	if err != nil {
		return nil, "task_reorder_failed", err.Error()
	}
	return map[string]any{"tasks": tasks}, "", ""
}

func (d *Dispatcher) taskList(ctx context.Context, cmd protocol.Command) (any, string, string) {
	mgr, code, message := d.requireTasks()
	if code != "" {
		return nil, code, message
	}
	var params protocol.TaskListParams
	if code, message := decodeTaskParams(cmd, &params); code != "" {
		return nil, code, message
	}
	page, err := mgr.List(ctx, params)
	if err != nil {
		return nil, "task_list_failed", err.Error()
	}
	return page, "", ""
}

func (d *Dispatcher) taskGet(ctx context.Context, cmd protocol.Command) (any, string, string) {
	mgr, code, message := d.requireTasks()
	if code != "" {
		return nil, code, message
	}
	var params protocol.TaskGetParams
	if code, message := decodeTaskParams(cmd, &params); code != "" {
		return nil, code, message
	}
	if params.ID == "" {
		return nil, "bad_params", "id is required"
	}
	report, err := mgr.Get(ctx, params.ID)
	if err != nil {
		return nil, "task_get_failed", err.Error()
	}
	return report, "", ""
}

func (d *Dispatcher) taskTransition(ctx context.Context, cmd protocol.Command) (any, string, string) {
	mgr, code, message := d.requireTasks()
	if code != "" {
		return nil, code, message
	}
	var params protocol.TaskTransitionParams
	if code, message := decodeTaskParams(cmd, &params); code != "" {
		return nil, code, message
	}
	if params.ID == "" || params.Action == "" {
		return nil, "bad_params", "id and action are required"
	}
	task, err := mgr.Transition(ctx, params)
	if err != nil {
		return nil, "task_transition_failed", err.Error()
	}
	return task, "", ""
}

func (d *Dispatcher) tasksCommand(ctx context.Context, cmd protocol.Command) (any, string, string) {
	mgr, code, message := d.requireTasks()
	if code != "" {
		return nil, code, message
	}
	var params protocol.TasksParams
	if code, message := decodeTaskParams(cmd, &params); code != "" {
		return nil, code, message
	}
	status, err := mgr.Command(ctx, params)
	if err != nil {
		return nil, "tasks_failed", err.Error()
	}
	return status, "", ""
}

func (d *Dispatcher) checkProjectLock() (string, string) {
	if d.deps.Tasks == nil {
		return "", ""
	}
	root := d.deps.Agent.Root()
	if d.deps.Tasks.IsProjectLocked(root) {
		return "busy", fmt.Sprintf("project %s is locked by a queued task: use the tasks board to answer or cancel it", root)
	}
	return "", ""
}

// abort stops the running turn. When the manager is running a task in this
// project, force off instead so the stop button leaves the task in its status
// and keeps its lock instead of advancing or finishing it.
func (d *Dispatcher) abort(ctx context.Context) (any, string, string) {
	if d.deps.Tasks != nil {
		forced, err := d.deps.Tasks.ForceStopProject(ctx, d.deps.Agent.Root())
		if err != nil {
			return nil, "tasks_failed", err.Error()
		}
		if forced {
			return nil, "", ""
		}
	}
	d.deps.Agent.Abort()
	return nil, "", ""
}
