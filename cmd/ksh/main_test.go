package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestClientOptionsResolvesRootAndEditor keeps the two settings the terminal
// owns wired: an unwired root leaves @ completion off, an unwired editor leaves
// ctrl+g without a program, and neither shows up in a unit test of the resolver.
func TestClientOptionsResolvesRootAndEditor(t *testing.T) {
	// t.Setenv forbids t.Parallel: HOME steers the global config directory.
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("EDITOR", "vi")
	t.Setenv("VISUAL", "")

	globalDir := filepath.Join(home, ".ksh")
	projectDir := filepath.Join(root, ".ksh")
	for _, dir := range []string{globalDir, projectDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	writeConfig(t, globalDir, `{"editor":{"command":"nano"}}`)
	writeConfig(t, projectDir, `{"editor":{"command":"vim -u NONE"}}`)

	c := &cli{root: root}
	opts, err := c.clientOptions([]string{"ksh", "serve", "--stdio"})
	if err != nil {
		t.Fatalf("clientOptions() error = %v", err)
	}
	if opts.Editor != "vim -u NONE" {
		t.Fatalf("Editor = %q, want the project value over the global one", opts.Editor)
	}
	if opts.Root != root {
		t.Fatalf("Root = %q, want the absolute project root %q", opts.Root, root)
	}
}

// TestClientOptionsFallsBackToDefault covers a machine where nothing is
// configured: the key must still open an editor and @ must still list files.
func TestClientOptionsFallsBackToDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("EDITOR", "")
	t.Setenv("VISUAL", "")

	root := t.TempDir()
	t.Chdir(root)
	c := &cli{}
	opts, err := c.clientOptions(nil)
	if err != nil {
		t.Fatalf("clientOptions() error = %v", err)
	}
	if opts.Editor != "nano" {
		t.Fatalf("Editor = %q, want the built-in default", opts.Editor)
	}
	if opts.Root != root {
		t.Fatalf("Root = %q, want the working directory made absolute", opts.Root)
	}
}

// TestResolveServeTransports keeps the transport choice of `ksh serve` on its
// own: a bare run must reach the web client, and the TUI's `serve --stdio` must
// stay stdio-only, or every terminal would fight over the web port.
func TestResolveServeTransports(t *testing.T) {
	tcs := []struct {
		name      string
		stdio     bool
		httpAddr  string
		changed   []string
		wantStdio bool
		wantAddr  string
		wantErr   bool
	}{
		{name: "bare serve", stdio: true, wantStdio: false, wantAddr: defaultWebAddr},
		{name: "stdio asked for", stdio: true, changed: []string{"stdio"}, wantStdio: true},
		{name: "http address", stdio: true, httpAddr: "127.0.0.1:9000", changed: []string{"http"}, wantAddr: "127.0.0.1:9000"},
		{name: "both transports", stdio: true, httpAddr: "127.0.0.1:9000", changed: []string{"stdio", "http"}, wantStdio: true, wantAddr: "127.0.0.1:9000"},
		{name: "stdio switched off", changed: []string{"stdio"}, wantErr: true},
		{name: "http cleared", stdio: true, changed: []string{"http"}, wantStdio: true},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			set := map[string]bool{}
			for _, name := range tc.changed {
				set[name] = true
			}
			stdio, addr, err := resolveServeTransports(tc.stdio, tc.httpAddr, func(flag string) bool { return set[flag] })
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveServeTransports() error = nil, want a transport choice")
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveServeTransports() error = %v", err)
			}
			if stdio != tc.wantStdio || addr != tc.wantAddr {
				t.Fatalf("stdio, addr = %t, %q, want %t, %q", stdio, addr, tc.wantStdio, tc.wantAddr)
			}
		})
	}
}

// TestBindHelpers is the split the web transport reads: a loopback bind keeps
// the Host allowlist, every other bind opens the name and prints a link that a
// browser can open.
func TestBindHelpers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		bind         string
		listen       string
		wantLoopback bool
		wantDisplay  string
	}{
		{name: "loopback bind", bind: "127.0.0.1", listen: "127.0.0.1:8787", wantLoopback: true, wantDisplay: "127.0.0.1:8787"},
		{name: "wildcard bind", bind: "0.0.0.0", listen: "0.0.0.0:8787", wantDisplay: "127.0.0.1:8787"},
		{name: "no bind address", bind: "", listen: "[::]:8787", wantDisplay: "127.0.0.1:8787"},
		{name: "host address bind", bind: "192.168.1.5", listen: "192.168.1.5:8787", wantDisplay: "192.168.1.5:8787"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := isLoopbackBind(test.bind); got != test.wantLoopback {
				t.Fatalf("isLoopbackBind(%q) = %t, want %t", test.bind, got, test.wantLoopback)
			}
			addr, err := net.ResolveTCPAddr("tcp", test.listen)
			if err != nil {
				t.Fatalf("ResolveTCPAddr(%q) error = %v", test.listen, err)
			}
			if got := displayAddr(test.bind, addr); got != test.wantDisplay {
				t.Fatalf("displayAddr(%q, %v) = %q, want %q", test.bind, addr, got, test.wantDisplay)
			}
		})
	}
}

func writeConfig(t *testing.T, dir, content string) {
	t.Helper()

	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
