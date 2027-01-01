package taskmgr

import (
	"fmt"
	"strings"

	"github.com/kryoz/ksh/internal/protocol"
)

// ValidateTransition is the single validator of every task status change. It
// checks the task type, current status, target status, actor and required text
// before the store opens a transaction, and the store repeats it inside the
// transaction against the freshly read row.
func ValidateTransition(t *protocol.Task, to, actor, reason string) error {
	if t == nil {
		return fmt.Errorf("task not found")
	}
	if !validStatus(to) || !validActor(actor) {
		return fmt.Errorf("invalid transition to %q by %q", to, actor)
	}
	if finalStatus(t.Status) {
		return fmt.Errorf("task %s is already in final status %s", t.ID, t.Status)
	}
	if to == t.Status {
		return fmt.Errorf("task %s is already %s", t.ID, t.Status)
	}

	switch to {
	case protocol.TaskStatusInProgress:
		switch t.Status {
		case protocol.TaskStatusNew:
			if actor != protocol.TaskActorManager && actor != protocol.TaskActorUser {
				return fmt.Errorf("only the manager or the user can start a new task")
			}
			return nil
		case protocol.TaskStatusPending:
			if (actor == protocol.TaskActorUser || actor == protocol.TaskActorManager) &&
				t.PreviousStatus == protocol.TaskStatusInProgress {
				return nil
			}
		case protocol.TaskStatusCodeReview:
			if actor == protocol.TaskActorManager && t.Type == protocol.TaskTypeCoding {
				return nil
			}
		}
	case protocol.TaskStatusCodeReview:
		switch t.Status {
		case protocol.TaskStatusInProgress:
			if t.Type == protocol.TaskTypeCoding &&
				(actor == protocol.TaskActorAgent || actor == protocol.TaskActorManager) {
				return nil
			}
		case protocol.TaskStatusPending:
			if (actor == protocol.TaskActorUser || actor == protocol.TaskActorManager) &&
				t.PreviousStatus == protocol.TaskStatusCodeReview && t.Type == protocol.TaskTypeCoding {
				return nil
			}
		}
	case protocol.TaskStatusPending:
		if t.Status != protocol.TaskStatusInProgress && t.Status != protocol.TaskStatusCodeReview {
			return fmt.Errorf("PENDING is only allowed from IN PROGRESS or CODE REVIEW")
		}
		if actor != protocol.TaskActorAgent && actor != protocol.TaskActorUser {
			return fmt.Errorf("only the agent or the user can pause a task")
		}
		if blank(reason) {
			return fmt.Errorf("a pause needs a non-empty question or reason")
		}
		return nil
	case protocol.TaskStatusDone:
		if actor == protocol.TaskActorUser {
			return nil
		}
		if actor == protocol.TaskActorManager {
			if t.Status == protocol.TaskStatusInProgress && t.Type == protocol.TaskTypeCommon {
				return nil
			}
			if t.Status == protocol.TaskStatusCodeReview && t.Type == protocol.TaskTypeCoding {
				return nil
			}
		}
	case protocol.TaskStatusCanceled:
		if actor == protocol.TaskActorAgent && blank(reason) {
			return fmt.Errorf("set_canceled needs a non-empty reason")
		}
		if actor == protocol.TaskActorAgent || actor == protocol.TaskActorUser {
			return nil
		}
	}

	return fmt.Errorf("transition %s -> %s by %s is not allowed for a %s task",
		t.Status, to, actor, t.Type)
}

// UserTransition maps a manual board action to its target status and text rule.
func UserTransition(action string) (string, bool, bool, error) {
	switch action {
	case "start":
		return protocol.TaskStatusInProgress, false, false, nil
	case "answer":
		return "", true, true, nil
	case "pause":
		return protocol.TaskStatusPending, false, true, nil
	case "approve":
		return protocol.TaskStatusDone, false, false, nil
	case "cancel":
		return protocol.TaskStatusCanceled, false, false, nil
	case "resume":
		return "", true, false, nil
	default:
		return "", false, false, fmt.Errorf("unknown transition action %q", action)
	}
}

func validStatus(status string) bool {
	switch status {
	case protocol.TaskStatusNew, protocol.TaskStatusInProgress, protocol.TaskStatusCodeReview,
		protocol.TaskStatusDone, protocol.TaskStatusCanceled, protocol.TaskStatusPending:
		return true
	}
	return false
}

func validActor(actor string) bool {
	switch actor {
	case protocol.TaskActorAgent, protocol.TaskActorUser, protocol.TaskActorManager:
		return true
	}
	return false
}

func finalStatus(status string) bool {
	return status == protocol.TaskStatusDone || status == protocol.TaskStatusCanceled
}

func blank(text string) bool {
	return strings.TrimSpace(text) == ""
}
