package tools

import (
	"encoding/json"
	"testing"
)

func TestNeedsAsk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cases := []struct {
		name string
		tool string
		args string
		want bool
	}{
		{name: "read-only git", tool: "bash", args: `{"command":"git status"}`, want: false},
		{name: "mutating bash", tool: "bash", args: `{"command":"go test ./..."}`, want: true},
		{name: "bash chained past git", tool: "bash", args: `{"command":"git status\nrm -rf /"}`, want: true},
		{name: "bash without command", tool: "bash", args: `{}`, want: true},
		{name: "write inside", tool: "write", args: `{"path":"a.go"}`, want: false},
		{name: "write outside", tool: "write", args: `{"path":"/etc/hostname"}`, want: true},
		{name: "write without path", tool: "write", args: `{}`, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := NeedsAsk(tc.tool, json.RawMessage(tc.args), root); got != tc.want {
				t.Fatalf("NeedsAsk(%s, %s) = %v, want %v", tc.tool, tc.args, got, tc.want)
			}
		})
	}
}

func TestPermissionKeyBashByCommand(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ls := PermissionKey("bash", json.RawMessage(`{"command":"ls"}`), root)
	rm := PermissionKey("bash", json.RawMessage(`{"command":"rm -rf /"}`), root)
	if ls == rm {
		t.Fatalf("PermissionKey for different commands = %q, want distinct keys", ls)
	}
	if got := PermissionKey("bash", json.RawMessage(`{"command":"ls"}`), root); got != ls {
		t.Fatalf("PermissionKey for the same command = %q, want %q", got, ls)
	}
	if got := PermissionKey("write", json.RawMessage(`{"path":"a.go"}`), root); got != "write" {
		t.Fatalf("PermissionKey for an inside write = %q, want the bare tool name", got)
	}
}
