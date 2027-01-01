package taskmgr

import (
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
)

func TestValidateTransition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		task   protocol.Task
		to     string
		actor  string
		reason string
		wantOK bool
	}{
		{"manager starts new", protocol.Task{ID: "1", Type: "coding", Status: "NEW"}, "IN PROGRESS", "manager", "", true},
		{"user starts new", protocol.Task{ID: "1", Type: "coding", Status: "NEW"}, "IN PROGRESS", "user", "", true},
		{"agent sets review", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "CODE REVIEW", "agent", "", true},
		{"common cannot set review", protocol.Task{ID: "1", Type: "common", Status: "IN PROGRESS"}, "CODE REVIEW", "agent", "", false},
		{"manager starts review for coding", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "CODE REVIEW", "manager", "", true},
		{"manager cannot review common", protocol.Task{ID: "1", Type: "common", Status: "IN PROGRESS"}, "CODE REVIEW", "manager", "", false},
		{"common settles to done", protocol.Task{ID: "1", Type: "common", Status: "IN PROGRESS"}, "DONE", "manager", "", true},
		{"coding cannot settle without review", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "DONE", "manager", "", false},
		{"agent cannot set done", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "DONE", "agent", "", false},
		{"review settles to done", protocol.Task{ID: "1", Type: "coding", Status: "CODE REVIEW"}, "DONE", "manager", "", true},
		{"review error returns to coding", protocol.Task{ID: "1", Type: "coding", Status: "CODE REVIEW"}, "IN PROGRESS", "manager", "aborted", true},
		{"agent pauses coding", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "PENDING", "agent", "a question", true},
		{"agent pauses review", protocol.Task{ID: "1", Type: "coding", Status: "CODE REVIEW"}, "PENDING", "agent", "a question", true},
		{"pause needs text", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "PENDING", "agent", "  ", false},
		{"manager cannot pause", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "PENDING", "manager", "why", false},
		{"pending from new forbidden", protocol.Task{ID: "1", Type: "coding", Status: "NEW"}, "PENDING", "user", "why", false},
		{"pending to pending forbidden", protocol.Task{ID: "1", Type: "coding", Status: "PENDING", PreviousStatus: "IN PROGRESS"}, "PENDING", "user", "why", false},
		{"answer resumes coding", protocol.Task{ID: "1", Type: "coding", Status: "PENDING", PreviousStatus: "IN PROGRESS"}, "IN PROGRESS", "user", "", true},
		{"answer resumes review", protocol.Task{ID: "1", Type: "coding", Status: "PENDING", PreviousStatus: "CODE REVIEW"}, "CODE REVIEW", "user", "", true},
		{"answer with wrong previous status", protocol.Task{ID: "1", Type: "coding", Status: "PENDING", PreviousStatus: "CODE REVIEW"}, "IN PROGRESS", "user", "", false},
		{"agent cannot resume pending", protocol.Task{ID: "1", Type: "coding", Status: "PENDING", PreviousStatus: "IN PROGRESS"}, "IN PROGRESS", "agent", "", false},
		{"user closes new", protocol.Task{ID: "1", Type: "coding", Status: "NEW"}, "DONE", "user", "", true},
		{"user cancels pending", protocol.Task{ID: "1", Type: "coding", Status: "PENDING"}, "CANCELED", "user", "", true},
		{"agent cancels with reason", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "CANCELED", "agent", "blocked", true},
		{"agent cancels without reason", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "CANCELED", "agent", "", false},
		{"manager cannot cancel", protocol.Task{ID: "1", Type: "coding", Status: "IN PROGRESS"}, "CANCELED", "manager", "", false},
		{"done is final", protocol.Task{ID: "1", Type: "common", Status: "DONE"}, "CANCELED", "user", "", false},
		{"canceled is final", protocol.Task{ID: "1", Type: "common", Status: "CANCELED"}, "DONE", "user", "", false},
		{"unknown target", protocol.Task{ID: "1", Type: "common", Status: "NEW"}, "BOGUS", "manager", "", false},
		{"unknown actor", protocol.Task{ID: "1", Type: "common", Status: "NEW"}, "IN PROGRESS", "bogus", "", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateTransition(&test.task, test.to, test.actor, test.reason)
			if (err == nil) != test.wantOK {
				t.Fatalf("ValidateTransition(%s -> %s by %s) error = %v, wantOK = %v",
					test.task.Status, test.to, test.actor, err, test.wantOK)
			}
		})
	}
}

func TestUserTransitionActions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		action     string
		wantTarget string
		wantAnswer bool
		wantText   bool
		wantErr    bool
	}{
		{"start", "IN PROGRESS", false, false, false},
		{"answer", "", true, true, false},
		{"pause", "PENDING", false, true, false},
		{"approve", "DONE", false, false, false},
		{"cancel", "CANCELED", false, false, false},
		{"resume", "", true, false, false},
		{"unknown", "", false, false, true},
	}
	for _, test := range tests {
		t.Run(test.action, func(t *testing.T) {
			t.Parallel()
			target, answer, text, err := UserTransition(test.action)
			if (err != nil) != test.wantErr {
				t.Fatalf("UserTransition(%q) error = %v", test.action, err)
			}
			if target != test.wantTarget || answer != test.wantAnswer || text != test.wantText {
				t.Fatalf("UserTransition(%q) = (%q, %v, %v)", test.action, target, answer, text)
			}
		})
	}
}
