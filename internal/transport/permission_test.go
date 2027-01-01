package transport

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/tools"
)

// fakeTool is a gated tool a test drives: bash, because that is a name the gate
// asks about.
type fakeTool struct {
	name string
	ran  int
}

func (f *fakeTool) Name() string {
	if f.name == "" {
		return "bash"
	}

	return f.name
}
func (f *fakeTool) Description() string     { return "run" }
func (f *fakeTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f *fakeTool) Execute(_ context.Context, _ json.RawMessage, _ func(string)) (tools.Result, error) {
	f.ran++

	return tools.Result{Content: "ok"}, nil
}

// scriptedEmitter is the client of a gate: it answers every request with the
// decision the test scripted, and counts what it was asked and settled.
type scriptedEmitter struct {
	gate     *Permissions
	decision string
	// silent asks without answering, the way a window that was closed does.
	silent bool

	mu        sync.Mutex
	announced int
	requests  []protocol.PermissionRequestData
	settled   []protocol.PermissionSettledData
}

func (e *scriptedEmitter) Announce(ctx context.Context, typ string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}

	e.mu.Lock()
	if typ == protocol.EventPermissionSettled {
		var settled protocol.PermissionSettledData
		if json.Unmarshal(raw, &settled) == nil {
			e.settled = append(e.settled, settled)
		}
	}
	e.mu.Unlock()

	if typ != protocol.EventPermissionRequest {
		return
	}

	var request protocol.PermissionRequestData
	if err := json.Unmarshal(raw, &request); err != nil {
		return
	}

	e.mu.Lock()
	e.announced++
	e.requests = append(e.requests, request)
	e.mu.Unlock()

	if !e.silent && e.decision != "" {
		_ = e.gate.Answer(ctx, request.RequestID, e.decision)
	}
}

func (e *scriptedEmitter) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.announced
}

func (e *scriptedEmitter) lastRequest() string {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.requests) == 0 {
		return ""
	}

	return e.requests[len(e.requests)-1].RequestID
}

// lastSettled is the decision the gate closed its last request with.
func (e *scriptedEmitter) lastSettled() protocol.PermissionSettledData {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.settled) == 0 {
		return protocol.PermissionSettledData{}
	}

	return e.settled[len(e.settled)-1]
}

func TestGateDecisions(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		decision string
		silent   bool
		// wantRuns is how many times the tool ran after two calls.
		wantRuns   int
		wantAsked  int
		wantResult string
	}{
		{name: "an allow_once runs one call and asks again", decision: protocol.DecisionAllowOnce, wantRuns: 2, wantAsked: 2},
		{name: "a reject_once refuses one call and asks again", decision: protocol.DecisionRejectOnce, wantRuns: 0, wantAsked: 2, wantResult: rejectedResult},
		{name: "an allow_always answers without asking again", decision: protocol.DecisionAllowAlways, wantRuns: 2, wantAsked: 1},
		{name: "a reject_always refuses without asking again", decision: protocol.DecisionRejectAlways, wantRuns: 0, wantAsked: 1, wantResult: rejectedResult},
		{name: "an allow_all answers without asking again", decision: protocol.DecisionAllowAll, wantRuns: 2, wantAsked: 1},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			gate := NewPermissions()
			emitter := &scriptedEmitter{gate: gate, decision: test.decision}
			gate.Bind(emitter)

			gated := gate.Decorate(&fakeTool{})
			for i := 0; i < 2; i++ {
				result, err := gated.Execute(context.Background(), json.RawMessage(`{"command":"ls"}`), func(string) {})
				if err != nil {
					t.Fatalf("call %d: Execute() error = %v", i, err)
				}
				if test.wantResult != "" && result.Content != test.wantResult {
					t.Fatalf("call %d: result = %q, want the refusal", i, result.Content)
				}
				if test.wantResult == "" && result.Content != "ok" {
					t.Fatalf("call %d: result = %q, want the tool result", i, result.Content)
				}
			}

			if got := emitter.count(); got != test.wantAsked {
				t.Fatalf("the client was asked %d times, want %d", got, test.wantAsked)
			}
			if got := gated.(*gatedTool).tool.(*fakeTool).ran; got != test.wantRuns {
				t.Fatalf("the tool ran %d times, want %d", got, test.wantRuns)
			}
		})
	}
}
func TestGateDirectoryDecision(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	gate := NewPermissions()
	gate.root = root
	emitter := &scriptedEmitter{gate: gate, decision: protocol.DecisionAllowDirectory}
	gate.Bind(emitter)
	tool := &fakeTool{name: "write"}
	gated := gate.Decorate(tool)
	if _, err := gated.Execute(context.Background(), json.RawMessage(`{"path":"`+outside+`/a.txt"}`), func(string) {}); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if _, err := gated.Execute(context.Background(), json.RawMessage(`{"path":"`+outside+`/b.txt"}`), func(string) {}); err != nil {
		t.Fatalf("second call in the same directory: %v", err)
	}
	if got := emitter.count(); got != 1 {
		t.Fatalf("asked %d times, want one question for the whole directory", got)
	}
	if tool.ran != 2 {
		t.Fatalf("ran %d times, want both calls to run", tool.ran)
	}
	emitter.mu.Lock()
	defer emitter.mu.Unlock()
	if len(emitter.requests) != 1 {
		t.Fatalf("requests = %v, want one", emitter.requests)
	}
	if wantDir, err := filepath.EvalSymlinks(outside); err == nil && emitter.requests[0].Directory != wantDir {
		t.Fatalf("directory = %q, want %q", emitter.requests[0].Directory, wantDir)
	}
	found := false
	for _, option := range emitter.requests[0].Options {
		if option.ID == protocol.DecisionAllowDirectory {
			found = true
		}
	}
	if !found {
		t.Fatalf("options %v do not offer allow_directory", emitter.requests[0].Options)
	}
}

func TestGateWithoutClientRefuses(t *testing.T) {
	t.Parallel()

	gate := NewPermissions()
	tool := &fakeTool{}
	gated := gate.Decorate(tool)

	result, err := gated.Execute(context.Background(), json.RawMessage(`{}`), func(string) {})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "no client is connected") {
		t.Fatalf("result = %q, want the refusal that names the missing client", result.Content)
	}
	if tool.ran != 0 {
		t.Fatalf("the tool ran %d times, want it unrun", tool.ran)
	}
}

func TestGateExpiryAndCancel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		timeout time.Duration
		cancel  bool
		want    string
		// wantSettled is the decision the gate closes the request with in front of
		// every window: a call nobody answered must leave no modal waiting.
		wantSettled string
	}{
		{name: "a deadline nobody answers ends as expired", timeout: 5 * time.Millisecond,
			want: expiredResult, wantSettled: protocol.DecisionExpired},
		{name: "a cancelled turn comes out cancelled", cancel: true,
			want: "context canceled", wantSettled: protocol.DecisionCancelled},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			gate := NewPermissions()
			emitter := &scriptedEmitter{gate: gate, silent: true}
			gate.Bind(emitter)
			gated := gate.Decorate(&fakeTool{})

			// The cancelled turn is a WithCancel, not a deadline of zero: a
			// deadline of zero ends as expired, which is a different outcome.
			var ctx context.Context
			var cancel context.CancelFunc
			if test.cancel {
				ctx, cancel = context.WithCancel(context.Background())
			} else {
				ctx, cancel = context.WithTimeout(context.Background(), test.timeout)
			}
			defer cancel()
			if test.cancel {
				cancel()
			}

			result, err := gated.Execute(ctx, json.RawMessage(`{}`), func(string) {})
			if test.cancel {
				if err == nil {
					t.Fatalf("Execute() error = nil, want the cancelled turn")
				}
			} else {
				if err != nil {
					t.Fatalf("Execute() error = %v", err)
				}
				if !result.IsError || result.Content != test.want {
					t.Fatalf("result = %q, want %q", result.Content, test.want)
				}
			}

			settled := emitter.lastSettled()
			if settled.Decision != test.wantSettled || settled.RequestID == "" {
				t.Fatalf("settled = %+v, want the %q of a request nobody answered",
					settled, test.wantSettled)
			}
		})
	}
}

func TestGateDecorateKeepsTheTool(t *testing.T) {
	t.Parallel()

	gate := NewPermissions()
	plain := &fakeTool{name: "read"}
	if got := gate.Decorate(plain); got != tools.Tool(plain) {
		t.Fatalf("a tool the gate does not ask about came back wrapped")
	}

	gated := gate.Decorate(&fakeTool{})
	if gated.Name() != "bash" || gated.Description() != "run" || string(gated.Schema()) != `{"type":"object"}` {
		t.Fatalf("the wrapper moved the identity of the tool it wraps")
	}
}

func TestGateNeedsAsk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	gate := NewPermissions()
	gate.root = root
	cases := []struct {
		name string
		tool string
		args string
		want bool
	}{
		{name: "write inside the project", tool: "write", args: `{"path":"a.go"}`, want: false},
		{name: "write outside the project", tool: "write", args: `{"path":"/etc/hostname"}`, want: true},
		{name: "bash always asks", tool: "bash", args: `{"command":"ls"}`, want: true},
		{name: "write in the temp dir", tool: "write", args: `{"path":"/tmp/ksh-scratch.txt"}`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := gate.needsAsk(tc.tool, json.RawMessage(tc.args)); got != tc.want {
				t.Fatalf("needsAsk(%s, %s) = %v, want %v", tc.tool, tc.args, got, tc.want)
			}
		})
	}
	gate.askAll = true
	if !gate.needsAsk("write", json.RawMessage(`{"path":"a.go"}`)) {
		t.Fatal("askAll should ask for an inside write too")
	}
}

func TestIsReadOnlyBash(t *testing.T) {
	t.Parallel()
	cases := []struct {
		command string
		want    bool
	}{
		{command: "git status", want: true},
		{command: "git log --oneline", want: true},
		{command: "git diff HEAD", want: false},
		{command: "git diff --no-textconv HEAD", want: true},
		{command: "git show --no-textconv HEAD", want: true},
		{command: "git log -p --no-textconv", want: true},
		{command: "git log -u", want: false},
		{command: "git log --patch-with-stat", want: false},
		{command: "git log -c", want: false},
		{command: "git log --cc", want: false},
		{command: "git log --dd", want: false},
		{command: "git log --remerge-diff", want: false},
		{command: "git log -cp", want: false},
		{command: "git show HEAD", want: false},
		{command: "git log -p", want: false},
		{command: "git branch newname", want: false},
		{command: "git branch -f old", want: false},
		{command: "git branch -a", want: true},
		{command: "git log --ext-diff", want: false},
		{command: "git show --textconv HEAD", want: false},
		{command: "git branch", want: true},
		{command: "git branch -dm old", want: false},
		{command: "git branch --edit-description", want: false},
		{command: "git status && git commit", want: false},
		{command: "git commit -m x", want: false},
		{command: "ls", want: false},
		{command: "git status\nrm -rf /", want: false},
		{command: "git status\r\nrm -rf /", want: false},
		{command: "make lint test", want: true},
		{command: "make test", want: true},
		{command: "make -j4 test", want: true},
		{command: "make dist", want: false},
		{command: "make clean", want: false},
		{command: "make -f other.mk test", want: false},
		{command: "make", want: false},
		{command: "go test ./...", want: true},
		{command: "go test ./internal/...", want: true},
		{command: "go vet ./...", want: true},
		{command: "go build ./...", want: true},
		{command: "go build .", want: false},
		{command: "go build -o bin/ksh ./...", want: false},
		{command: "go test -c ./...", want: false},
		{command: "go test -coverprofile=cover.out ./...", want: false},
		{command: "go list ./...", want: true},
		{command: "go version", want: true},
		{command: "go install ./...", want: false},
		{command: "go build -obin/ksh ./...", want: false},
		{command: "go test -trace x.out ./...", want: false},
		{command: "go test -cpuprofile=cpu.out ./...", want: false},
		{command: "go test -memprofile=mem.out ./...", want: false},
		{command: "go test -outputdir=/tmp/out ./...", want: false},
		{command: "go vet -vettool=prog ./...", want: false},
		{command: "go env -w GOFLAGS=-mod=mod", want: false},
		{command: "go env -u GOFLAGS", want: false},
		{command: "go test -mod=mod ./...", want: false},
		{command: "go test -fuzz=Fuzz ./...", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()
			if got := tools.IsReadOnlyBash(tc.command); got != tc.want {
				t.Fatalf("IsReadOnlyBash(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

func TestAnswerValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		decision string
		want     string
	}{
		{name: "an unknown decision is refused", decision: "maybe", want: "unknown permission decision"},
		{name: "a request already answered is refused", decision: protocol.DecisionAllowOnce, want: "is not pending"},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			gate := NewPermissions()
			emitter := &scriptedEmitter{gate: gate, decision: protocol.DecisionAllowOnce}
			gate.Bind(emitter)

			gated := gate.Decorate(&fakeTool{})
			if _, err := gated.Execute(context.Background(), json.RawMessage(`{}`), func(string) {}); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			err := gate.Answer(context.Background(), emitter.lastRequest(), test.decision)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Answer() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestGateRequestCarriesTheCall(t *testing.T) {
	t.Parallel()

	gate := NewPermissions()
	emitter := &scriptedEmitter{gate: gate, decision: protocol.DecisionAllowOnce}
	gate.Bind(emitter)

	gated := gate.Decorate(&fakeTool{})
	if _, err := gated.Execute(context.Background(), json.RawMessage(`{"command":"go test -c ./..."}`), func(string) {}); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	// The request names the tool, the line a reader scans first, the arguments in
	// full, and the answers the server accepts: the client draws its buttons from
	// the server and does not invent decisions of its own.
	emitter.mu.Lock()
	defer emitter.mu.Unlock()

	if len(emitter.requests) != 1 {
		t.Fatalf("requests = %v, want one", emitter.requests)
	}

	request := emitter.requests[0]
	if request.Tool != "bash" || request.Title != "bash: go test -c ./..." {
		t.Fatalf("request = %+v, want the tool and the line a reader scans", request)
	}
	if string(request.Args) != `{"command":"go test -c ./..."}` {
		t.Fatalf("args = %s, want the arguments of the call", request.Args)
	}
	if len(request.Options) != len(protocol.PermissionOptions()) {
		t.Fatalf("options = %v, want the answers the server accepts", request.Options)
	}
}

// answerStub is the gate a dispatcher test drives.
type answerStub struct {
	id       string
	decision string
	err      error
}

func (s *answerStub) Answer(_ context.Context, id, decision string) error {
	if s.err != nil {
		return s.err
	}
	s.id, s.decision = id, decision

	return nil
}

func TestDispatcherAnswerPermission(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		deps func() *Dispatcher
		cmd  protocol.Command
		code string
		stub *answerStub
		want string
	}{
		{name: "a project that asks no permission refuses", deps: func() *Dispatcher {
			return NewDispatcher(Deps{})
		}, cmd: protocol.Command{Type: protocol.CmdAnswerPermission}, code: "gate_off"},
		{name: "a request with no id is refused", deps: func() *Dispatcher {
			return NewDispatcher(Deps{Permissions: &answerStub{}})
		}, cmd: protocol.Command{Type: protocol.CmdAnswerPermission}, code: "bad_params"},
		{name: "a bad decision is passed through", deps: func() *Dispatcher {
			return NewDispatcher(Deps{Permissions: &answerStub{err: context.Canceled}})
		}, cmd: protocol.Command{Type: protocol.CmdAnswerPermission, Params: json.RawMessage(`{"request_id":"p","decision":"allow_once"}`)},
			code: "answer_failed"},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, code, _ := test.deps().Dispatch(context.Background(), test.cmd, nil)
			if code != test.code {
				t.Fatalf("code = %q, want %q", code, test.code)
			}
		})
	}

	t.Run("a decision reaches the gate", func(t *testing.T) {
		t.Parallel()

		stub := &answerStub{}
		dispatcher := NewDispatcher(Deps{Permissions: stub})
		cmd := protocol.Command{Type: protocol.CmdAnswerPermission,
			Params: json.RawMessage(`{"request_id":"perm-bash-ab","decision":"allow_always"}`)}

		data, code, _ := dispatcher.Dispatch(context.Background(), cmd, nil)
		if code != "" {
			t.Fatalf("code = %q, want the answer to stand", code)
		}
		if stub.id != "perm-bash-ab" || stub.decision != protocol.DecisionAllowAlways {
			t.Fatalf("the gate got %s %s, want the decision the client sent", stub.id, stub.decision)
		}
		if data.(protocol.PermissionSettledData).RequestID != "perm-bash-ab" {
			t.Fatalf("the answer names no request: %v", data)
		}
	})
}

func TestGateAllowAllPersistsForTheProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	gate := NewPermissions()
	gate.root = root
	emitter := &scriptedEmitter{gate: gate, decision: protocol.DecisionAllowAll}
	gate.Bind(emitter)

	tool := &fakeTool{name: "write"}
	args := json.RawMessage(`{"path":"` + filepath.Join(t.TempDir(), "a.txt") + `"}`)
	for i := 0; i < 2; i++ {
		if _, err := gate.Decorate(tool).Execute(context.Background(), args, nil); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if emitter.count() != 1 {
		t.Fatalf("asked %d times, want allow_all to answer without asking again", emitter.count())
	}

	configPath := filepath.Join(root, ".ksh", "config.json")
	allowAll, err := config.LoadPermissionsAllowAll(configPath)
	if err != nil || !allowAll {
		t.Fatalf("stored allowAll = %v, err = %v; want true", allowAll, err)
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("the project config was not written: %v", err)
	}

	reopened := NewPermissionSet().For(root)
	if !reopened.allowAll {
		t.Fatal("a fresh gate for the same project did not load allow_all")
	}
	if _, err := reopened.Decorate(&fakeTool{name: "write"}).Execute(context.Background(), args, nil); err != nil {
		t.Fatalf("reopened gate: %v", err)
	}
}

func TestGateRejectDirectoryDecision(t *testing.T) {
	t.Parallel()

	outside := t.TempDir()
	gate := NewPermissions()
	gate.root = t.TempDir()
	emitter := &scriptedEmitter{gate: gate, decision: protocol.DecisionRejectDirectory}
	gate.Bind(emitter)
	tool := &fakeTool{name: "write"}
	gated := gate.Decorate(tool)

	for i := 0; i < 2; i++ {
		result, err := gated.Execute(context.Background(), json.RawMessage(`{"path":"`+outside+`/f.txt"}`), nil)
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if result.Content != rejectedResult || !result.IsError {
			t.Fatalf("call %d: result = %+v, want a refusal", i, result)
		}
	}
	if emitter.count() != 1 {
		t.Fatalf("asked %d times, want one question for the whole directory", emitter.count())
	}
	if tool.ran != 0 {
		t.Fatalf("tool ran %d times, want the directory rejection to block both", tool.ran)
	}
}

func TestPermissionSetDecoratingForAll(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	set := NewPermissionSet()
	decorate := set.DecoratingForAll(root)
	gate := set.For(root)
	emitter := &scriptedEmitter{gate: gate, decision: protocol.DecisionAllowOnce}
	gate.Bind(emitter)

	tool := &fakeTool{name: "write"}
	gated := decorate(tool)
	args := json.RawMessage(`{"path":"` + filepath.Join(root, "a.txt") + `"}`)
	if _, err := gated.Execute(context.Background(), args, nil); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if emitter.count() != 1 || tool.ran != 1 {
		t.Fatalf("paranoid mode asked %d times and ran %d times, want 1 and 1", emitter.count(), tool.ran)
	}
}
