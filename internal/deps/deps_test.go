package deps

import (
	"context"
	"strings"
	"testing"
)

func TestPackagePlan(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		manager Manager
		want    []Command
	}{
		{
			name:    "brew writes to a user-owned prefix",
			manager: ManagerBrew,
			want:    []Command{{Args: []string{"brew", "install", "ripgrep"}}},
		},
		{
			name:    "apt needs an administrator shell",
			manager: ManagerApt,
			want:    []Command{{Args: []string{"apt-get", "install", "-y", "ripgrep"}, Admin: true}},
		},
		{
			name:    "dnf needs an administrator shell",
			manager: ManagerDnf,
			want:    []Command{{Args: []string{"dnf", "install", "-y", "ripgrep"}, Admin: true}},
		},
		{
			name:    "pacman needs an administrator shell",
			manager: ManagerPacman,
			want:    []Command{{Args: []string{"pacman", "-S", "--noconfirm", "ripgrep"}, Admin: true}},
		},
		{name: "no manager offers no command", manager: ManagerNone, want: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := packagePlan("ripgrep")(System{Manager: tc.manager})
			if len(got) != len(tc.want) {
				t.Fatalf("got %d commands, want %d: %v", len(got), len(tc.want), got)
			}
			for i := range got {
				if got[i].Admin != tc.want[i].Admin || strings.Join(got[i].Args, " ") != strings.Join(tc.want[i].Args, " ") {
					t.Errorf("command %d: got %q (admin=%t), want %q (admin=%t)",
						i, got[i], got[i].Admin, tc.want[i], tc.want[i].Admin)
				}
			}
		})
	}
}

func TestNpmPlan(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		sys       System
		wantNil   bool
		wantAdmin bool
	}{
		{name: "no npm offers no command", sys: System{}, wantNil: true},
		{
			name:    "a writable global prefix installs without sudo",
			sys:     System{Npm: true, NpmSafe: true},
			wantNil: false,
		},
		{
			name:      "a system prefix needs an administrator shell",
			sys:       System{Npm: true, NpmSafe: false},
			wantAdmin: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := npmPlan("pyright")(tc.sys)
			if tc.wantNil {
				if len(got) != 0 {
					t.Fatalf("got %v, want no command", got)
				}

				return
			}
			if len(got) != 1 {
				t.Fatalf("got %d commands, want 1: %v", len(got), got)
			}
			if got[0].Admin != tc.wantAdmin {
				t.Errorf("admin = %t, want %t", got[0].Admin, tc.wantAdmin)
			}
			if strings.Join(got[0].Args, " ") != "npm install -g pyright" {
				t.Errorf("args = %q", got[0].Args)
			}
		})
	}
}

func TestServerPlan(t *testing.T) {
	t.Parallel()

	tests := []struct {
		command string
		sys     System
		want    string
	}{
		{command: "gopls", sys: System{Go: true}, want: "go install golang.org/x/tools/gopls@latest"},
		{command: "gopls", sys: System{}, want: ""},
		{command: "pyright-langserver", sys: System{Npm: true, NpmSafe: true}, want: "npm install -g pyright"},
		{command: "typescript-language-server", sys: System{Npm: true, NpmSafe: true}, want: "npm install -g typescript-language-server typescript"},
		{command: "rust-analyzer", sys: System{Rustup: true}, want: "rustup component add rust-analyzer"},
		{command: "rust-analyzer", sys: System{Manager: ManagerBrew}, want: "brew install rust-analyzer"},
		{command: "some-other-server", sys: System{Manager: ManagerBrew}, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.command+" "+string(tc.sys.Manager), func(t *testing.T) {
			t.Parallel()

			commands := serverPlan(tc.command)(tc.sys)
			if tc.want == "" {
				if len(commands) != 0 {
					t.Fatalf("got %v, want no command", commands)
				}

				return
			}
			if len(commands) == 0 {
				t.Fatalf("got no command, want %q", tc.want)
			}
			if commands[0].String() != tc.want {
				t.Errorf("first command = %q, want %q", commands[0], tc.want)
			}
		})
	}
}

func TestServerRequirements(t *testing.T) {
	t.Parallel()

	got := serverRequirements([]Server{
		{Name: "typescript", Command: "typescript-language-server"},
		{Name: "gopls", Command: "gopls"},
		{Name: "javascript", Command: "typescript-language-server"},
		{Name: "broken", Command: "  "},
	})

	want := []string{"gopls", "typescript-language-server"}
	if len(got) != len(want) {
		t.Fatalf("got %d requirements, want %d: %v", len(got), len(want), got)
	}
	for i, req := range got {
		if req.Name != want[i] {
			t.Errorf("requirement %d: got %q, want %q", i, req.Name, want[i])
		}
		if req.Required {
			t.Errorf("requirement %d (%s): required, want optional", i, req.Name)
		}
	}
}

func TestCommandString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		command Command
		want    string
	}{
		{command: Command{Args: []string{"brew", "install", "rtk"}}, want: "brew install rtk"},
		{command: Command{Args: []string{"apt-get", "install", "-y", "rtk"}, Admin: true}, want: "sudo apt-get install -y rtk"},
	}

	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()

			if got := tc.command.String(); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRenderReport(t *testing.T) {
	t.Parallel()

	sys := System{OS: "linux", Arch: "amd64", Manager: ManagerApt}
	statuses := []Status{
		{
			Req:      Requirement{Name: "rg", Consumer: "grep, find", Required: true},
			Detail:   "command \"rg\" is not in PATH",
			Commands: packagePlan("ripgrep")(sys),
		},
		{Req: Requirement{Name: "sh", Consumer: "bash"}, Path: "/bin/sh"},
	}
	report := renderReport(sys, statuses)

	wants := []string{
		"system: linux amd64, package manager: apt",
		"rg  required  grep, find  missing: ",
		"install: sudo apt-get install -y ripgrep",
		"sh  optional  bash        ok: /bin/sh",
		"missing: 1 required, 0 optional of 2 checked",
	}
	for _, want := range wants {
		if !strings.Contains(report, want) {
			t.Errorf("report misses %q:\n%s", want, report)
		}
	}
}

func TestRenderReportAllClear(t *testing.T) {
	t.Parallel()

	report := renderReport(System{OS: "darwin", Arch: "arm64"}, []Status{
		{Req: Requirement{Name: "sh", Consumer: "bash"}, Path: "/bin/sh"},
	})

	if !strings.Contains(report, "all clear") {
		t.Errorf("report misses the all-clear line:\n%s", report)
	}
	if !strings.Contains(report, "package manager: none") {
		t.Errorf("report misses the manager line:\n%s", report)
	}
}

func TestFixOneRefusesAdminCommands(t *testing.T) {
	t.Parallel()

	status := Status{
		Req:      Requirement{Name: "rg", Consumer: "grep, find", Required: true},
		Detail:   "command \"rg\" is not in PATH",
		Commands: []Command{{Args: []string{"apt-get", "install", "-y", "ripgrep"}, Admin: true}},
	}
	lines, sudo, installed, failed := fixOne(context.Background(), status, nil)

	if len(sudo) != 1 || sudo[0] != "sudo apt-get install -y ripgrep" {
		t.Errorf("sudo = %v, want the apt command printed", sudo)
	}
	if installed != 0 || failed != 0 {
		t.Errorf("installed = %d, failed = %d, want nothing run", installed, failed)
	}
	if len(lines) != 0 {
		t.Errorf("lines = %v, want the block to stay empty", lines)
	}
}

func TestFixOneReportsNoCommand(t *testing.T) {
	t.Parallel()

	status := Status{Req: Requirement{Name: "git", Consumer: "memory: the commit baseline", Note: "install git manually"}}
	lines, sudo, installed, failed := fixOne(context.Background(), status, nil)

	if len(lines) != 1 || !strings.Contains(lines[0], "install git manually") {
		t.Errorf("lines = %v, want the note", lines)
	}
	if len(sudo) != 0 || installed != 0 || failed != 0 {
		t.Errorf("sudo = %v, installed = %d, failed = %d, want a quiet no-op", sudo, installed, failed)
	}
}

func TestFixOneRunsSafeCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		req     Requirement
		command Command
		wantRun string
	}{
		{
			name:    "an install that lands on PATH is reported",
			req:     Requirement{Name: "sh"},
			command: Command{Args: []string{"true"}},
			wantRun: "installed",
		},
		{
			name:    "an install that leaves the program off PATH is a failure",
			req:     Requirement{Name: "ksh-doctor-absent-binary"},
			command: Command{Args: []string{"true"}},
			wantRun: "not in PATH",
		},
		{
			name:    "a failing command reports its reason",
			req:     Requirement{Name: "ksh-doctor-absent-binary"},
			command: Command{Args: []string{"false"}},
			wantRun: "failed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			status := Status{Req: tc.req, Commands: []Command{tc.command}}
			lines, _, installed, failed := fixOne(context.Background(), status, nil)
			joined := strings.Join(lines, "\n")

			if !strings.Contains(joined, tc.wantRun) {
				t.Errorf("lines = %q, want a line about %q", joined, tc.wantRun)
			}
			if installed+failed != 1 {
				t.Errorf("installed = %d, failed = %d, want exactly one outcome", installed, failed)
			}
		})
	}
}
