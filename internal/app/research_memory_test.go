package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/child"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/provider"
)

const researchCaptureAnswer = `{"proposals":[{"type":"pointer","key":"cache-layer",` +
	`"title":"Слой кеша","claim":"Кеш хранится в отдельном пакете проекта.",` +
	`"why":"Там задан срок жизни записей.","impact":"Агент ищет настройки срока жизни в этом пакете.",` +
	`"sources":["AGENTS.md"]}]}`

// TestResearchCapturesIntoTheMemoryInbox pins the whole path from both research
// doors to the inbox: the command and the tool capture one proposal from the
// report, while a capture failure or a silent child never fails the run.
func TestResearchCapturesIntoTheMemoryInbox(t *testing.T) {
	tests := []struct {
		name           string
		via            string
		memoryEnabled  bool
		report         string
		captureAnswer  string
		captureErr     error
		wantInbox      int
		wantCapture    int
		wantReportText string
	}{
		{
			name:           "the research command captures one proposal",
			via:            "command",
			memoryEnabled:  true,
			report:         "FINDINGS\n  The cache lives in its own package.",
			captureAnswer:  researchCaptureAnswer,
			wantInbox:      1,
			wantCapture:    1,
			wantReportText: "The cache lives in its own package.",
		},
		{
			name:           "the research tool captures one proposal",
			via:            "tool",
			memoryEnabled:  true,
			report:         "FINDINGS\n  The cache lives in its own package.",
			captureAnswer:  researchCaptureAnswer,
			wantInbox:      1,
			wantCapture:    1,
			wantReportText: "The cache lives in its own package.",
		},
		{
			name:           "a capture failure leaves the report intact",
			via:            "command",
			memoryEnabled:  true,
			report:         "FINDINGS\n  The cache lives in its own package.",
			captureErr:     errors.New("модель недоступна"),
			wantReportText: "The cache lives in its own package.",
		},
		{
			name:           "a silent child produces no proposal",
			via:            "command",
			memoryEnabled:  true,
			report:         "",
			captureAnswer:  researchCaptureAnswer,
			wantReportText: "produced no report",
		},
		{
			name:           "a project without memory captures nothing",
			via:            "command",
			report:         "FINDINGS\n  The cache lives in its own package.",
			captureAnswer:  researchCaptureAnswer,
			wantReportText: "The cache lives in its own package.",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			dir := filepath.Join(root, ".ksh")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatalf("MkdirAll() error = %v", err)
			}
			files := map[string]string{
				"models.json":    `{"default":"demo","models":[{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64}]}`,
				"SYSTEM.md":      "Be terse.\n",
				"SYSTEM_HEAD.md": "Head for {{ cwd }}.\n",
				"config.json":    `{"research":{"enabled":true,"timeoutMs":1000}}`,
			}
			if tc.memoryEnabled {
				files["config.json"] = `{"memory":{"enabled":true},"research":{"enabled":true,"timeoutMs":1000}}`
			}
			for name, body := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatalf("writing %s: %v", name, err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# project rules\nUse the tools.\n"), 0o600); err != nil {
				t.Fatalf("writing AGENTS.md: %v", err)
			}

			application, err := New(Options{Root: root})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			defer func() { _ = application.Close() }()

			proj := application.current()
			model := proj.researchModel
			if model.ID == "" {
				model = proj.model
			}
			fake := provider.NewFake(provider.TextTurn(tc.report, provider.Usage{}))
			proj.researchModel = model
			proj.researchBackend = fake
			proj.setResearchRunner(child.New(application.Agent, child.ResearchRole(), proj.researchConfig,
				proj.childOptions(application.Agent, nil, model, fake), nil))

			var stub *captureStub
			if tc.memoryEnabled {
				stub = &captureStub{answer: tc.captureAnswer}
				if tc.captureErr != nil {
					stub.answer = ""
				}
				proj.memory.llm = captureErrStub{err: tc.captureErr, fallback: stub}
			}

			var reportText string
			switch tc.via {
			case "command":
				raw, err := application.Research(context.Background(), "where is the cache?", "", "", nil)
				if err != nil {
					t.Fatalf("Research() error = %v", err)
				}
				var payload struct {
					Text string `json:"text"`
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Fatalf("Research() payload = %s: %v", raw, err)
				}
				reportText = payload.Text
			case "tool":
				tool, ok := application.Agent.Tools().Get("research")
				if !ok {
					t.Fatal("the research tool is not registered")
				}
				res, err := tool.Execute(context.Background(),
					json.RawMessage(`{"goal":"where is the cache?"}`), nil)
				if err != nil || res.IsError {
					t.Fatalf("research tool Execute() = %+v, %v, want a report", res, err)
				}
				reportText = res.Content
			}
			if !strings.Contains(reportText, tc.wantReportText) {
				t.Fatalf("report = %q, want it to contain %q", reportText, tc.wantReportText)
			}

			calls := 0
			if stub != nil {
				calls = stub.calls
			}
			if calls != tc.wantCapture {
				t.Fatalf("capture calls = %d, want %d", calls, tc.wantCapture)
			}

			var inbox []string
			if tc.memoryEnabled {
				items, err := proj.memory.svc.Inbox(context.Background())
				if err != nil {
					t.Fatalf("Inbox() error = %v", err)
				}
				for _, item := range items {
					inbox = append(inbox, item.Record.ID)
				}
			} else if _, err := os.Stat(filepath.Join(root, ".ksh", "memory", "inbox")); err == nil {
				t.Fatal("the memory inbox exists in a project without memory")
			}
			if len(inbox) != tc.wantInbox {
				t.Fatalf("Inbox() = %v, want %d record(s)", inbox, tc.wantInbox)
			}
			if tc.wantInbox > 0 && inbox[0] != "pointer-cache-layer" {
				t.Fatalf("Inbox()[0] = %q, want pointer-cache-layer", inbox[0])
			}
		})
	}
}

// captureErrStub fails the capture when err is set and delegates otherwise.
type captureErrStub struct {
	err      error
	fallback *captureStub
}

func (s captureErrStub) Complete(ctx context.Context, system, user string) (memory.Completion, error) {
	if s.err != nil {
		return memory.Completion{}, s.err
	}

	return s.fallback.Complete(ctx, system, user)
}
