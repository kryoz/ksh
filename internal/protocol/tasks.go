package protocol

// Task commands and the board event.
const (
	CmdTaskCreate     = "task_create"
	CmdTaskEdit       = "task_edit"
	CmdTaskDelete     = "task_delete"
	CmdTaskList       = "task_list"
	CmdTaskGet        = "task_get"
	CmdTaskTransition = "task_transition"
	CmdTasks          = "tasks"
	CmdTaskReorder    = "task_reorder"
)

// EventTaskUpdate carries a full task snapshot plus its project.
const EventTaskUpdate = "task_update"

// EventTaskDelete carries the id of a removed task so boards drop its card.
const EventTaskDelete = "task_delete"

// Task types, statuses and transition actors.
const (
	TaskTypeCommon = "common"
	TaskTypeCoding = "coding"

	TaskStatusNew        = "NEW"
	TaskStatusInProgress = "IN PROGRESS"
	TaskStatusCodeReview = "CODE REVIEW"
	TaskStatusDone       = "DONE"
	TaskStatusCanceled   = "CANCELED"
	TaskStatusPending    = "PENDING"

	TaskActorAgent   = "agent"
	TaskActorUser    = "user"
	TaskActorManager = "manager"
)

// Attachment types are the metadata carried in task snapshots and the file
// payloads accepted by task_create and task_edit. The bytes stay in tasks.db
// and are fetched on demand; only metadata rides task_update events.
type TaskAttachment struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MIME      string `json:"mime"`
	Size      int64  `json:"size"`
	CreatedAt int64  `json:"createdAt"`
}

// TaskAttachmentInput is one file of a task_create or task_edit request.
// On edit, an item with an id and no data_b64 keeps the stored file.
type TaskAttachmentInput struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	MIME    string `json:"mime,omitempty"`
	DataB64 string `json:"data_b64,omitempty"`
}

// TaskAttachmentData is one stored file with its bytes, for download and for
// materializing attachments into the task's prompt workspace.
type TaskAttachmentData struct {
	ID        string
	Name      string
	MIME      string
	CreatedAt int64
	Data      []byte
}

// Task is the state of one queued task, shared by the store, the manager and
// the clients. Empty strings and zero mean "unset"; times are Unix-ms UTC.
type Task struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Description string `json:"description"`
	Type        string `json:"type"`
	// Lang and Style are the creation-time prompt template (empty means none) and
	// change style (restrained or creative) of the task; Advisor enables the
	// background reviewer for the task's project. Model and ReasoningEffort
	// override the project's model and effort for the task's runs; empty
	// means the project default.
	Lang                  string           `json:"lang"`
	Style                 string           `json:"style"`
	CommitOnDone          bool             `json:"commitOnDone"`
	Advisor               bool             `json:"advisor"`
	Model                 string           `json:"model"`
	ReasoningEffort       string           `json:"reasoningEffort"`
	Status                string           `json:"status"`
	PreviousStatus        string           `json:"previousStatus"`
	PendingText           string           `json:"pendingText"`
	SessionPath           string           `json:"sessionPath"`
	ReviewSessionPath     string           `json:"reviewSessionPath"`
	PauseReservationUntil int64            `json:"pauseReservationUntil"`
	CreatedAt             int64            `json:"createdAt"`
	QueueRank             int64            `json:"queueRank"`
	UpdatedAt             int64            `json:"updatedAt"`
	Attachments           []TaskAttachment `json:"attachments,omitempty"`
}

// TaskEvent is one append-only audit row of a task status transition.
type TaskEvent struct {
	TaskID     string `json:"taskId"`
	FromStatus string `json:"fromStatus"`
	ToStatus   string `json:"toStatus"`
	Actor      string `json:"actor"`
	Reason     string `json:"reason"`
	At         int64  `json:"at"`
}

// TaskCreateParams is the payload of CmdTaskCreate. Transform adopts the
// project's current session instead of opening a new one: the task starts in
// IN PROGRESS, an empty description is derived from the session and the
// manager watches the session for the settled turn.
type TaskCreateParams struct {
	Project         string                `json:"project"`
	Description     string                `json:"description"`
	Type            string                `json:"type,omitempty"`
	Lang            string                `json:"lang,omitempty"`
	Style           string                `json:"style,omitempty"`
	CommitOnDone    *bool                 `json:"commitOnDone,omitempty"`
	Advisor         *bool                 `json:"advisor,omitempty"`
	Model           string                `json:"model,omitempty"`
	ReasoningEffort string                `json:"reasoningEffort,omitempty"`
	Attachments     []TaskAttachmentInput `json:"attachments,omitempty"`
	Transform       bool                  `json:"transform,omitempty"`
}

// TaskEditParams is the payload of CmdTaskEdit. Empty lang and style inherit
// the prompt attributes of the target project, as in TaskCreateParams. A nil
// model or reasoningEffort keeps the stored override; a pointer to "" clears it.
type TaskEditParams struct {
	ID              string                `json:"id"`
	Project         string                `json:"project"`
	Description     string                `json:"description"`
	Type            string                `json:"type,omitempty"`
	Lang            string                `json:"lang,omitempty"`
	Style           string                `json:"style,omitempty"`
	CommitOnDone    *bool                 `json:"commitOnDone,omitempty"`
	Advisor         *bool                 `json:"advisor,omitempty"`
	Model           *string               `json:"model,omitempty"`
	ReasoningEffort *string               `json:"reasoningEffort,omitempty"`
	Attachments     []TaskAttachmentInput `json:"attachments,omitempty"`
}

// TaskDeleteParams is the payload of CmdTaskDelete.
type TaskDeleteParams struct {
	ID string `json:"id"`
}

// TaskDeleteData is the payload of EventTaskDelete.
type TaskDeleteData struct {
	ID      string `json:"id"`
	Project string `json:"project,omitempty"`
}

// TaskListParams is the payload of CmdTaskList. Offset pages the same order
// as Cursor; Cursor takes precedence when both are set.
type TaskListParams struct {
	Status  string `json:"status,omitempty"`
	Project string `json:"project,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Offset  int    `json:"offset,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
}

// TaskListPage is one page of tasks in board order (queue_rank, created_at,
// id descending) with the total count across all pages and the next cursor.
type TaskListPage struct {
	Tasks      []Task `json:"tasks"`
	Total      int    `json:"total"`
	NextCursor string `json:"nextCursor,omitempty"`
}

// TaskGetParams is the payload of CmdTaskGet.
type TaskGetParams struct {
	ID string `json:"id"`
}

// TaskGetReport is a task with its transition history.
type TaskGetReport struct {
	Task   Task        `json:"task"`
	Events []TaskEvent `json:"events"`
}

// TaskTransitionParams is the payload of CmdTaskTransition.
type TaskTransitionParams struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	Text   string `json:"text,omitempty"`
}

// TaskReorderParams is the payload of CmdTaskReorder. IDs lists NEW tasks in
// the desired board order, from the top of the queue to the bottom; the first
// id is the next one the scheduler picks. A partial list keeps the relative
// position of the remaining NEW tasks.
type TaskReorderParams struct {
	IDs []string `json:"ids"`
}

// TasksParams is the payload of CmdTasks.
type TasksParams struct {
	Action     string `json:"action"`
	MaxWorkers *int   `json:"maxWorkers,omitempty"`
}

// TasksStatus is the answer of CmdTasks: state of the pool and project locks.
type TasksStatus struct {
	Enabled      bool     `json:"enabled"`
	MaxWorkers   int      `json:"maxWorkers"`
	BusySlots    int      `json:"busySlots"`
	Reservations int      `json:"reservations"`
	Locks        []string `json:"locks"`
}
