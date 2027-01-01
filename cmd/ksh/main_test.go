package main

import (
	"net"
	"testing"
)

// TestRootCommandServesWeb pins the CLI surface: bare `ksh` runs the server and
// no terminal client command is registered.
func TestRootCommandServesWeb(t *testing.T) {
	t.Parallel()

	root := newRootCommand()
	if root.RunE == nil {
		t.Fatal("root command has no RunE, want bare ksh to serve the web client")
	}
	for _, cmd := range root.Commands() {
		if cmd.Name() == "tui" {
			t.Fatal("the tui command is still registered")
		}
	}
}

// TestResolveServeTransports keeps the transport choice of `ksh serve` on its
// own: a bare run must reach the web client, and `serve --stdio` must stay
// stdio-only, or a terminal client would fight over the web port.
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
