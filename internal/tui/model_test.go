package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// newTestModel returns a Model wired to a fake backend.
func newTestModel(t *testing.T) (Model, *harness) {
	t.Helper()

	h := newHarness(t)
	return newModel(h.client, "fake-model", t.TempDir(), "", nil), h
}

// transcript returns what the model has rendered so far, without colors.
func transcript(m Model) string {
	return renderBlocks(m.blocks, 0, false, 0)
}

// TestThinkingIsCollapsedByDefault pins the default: reasoning streams into a
// live block whose head is visible, the text appears only after the toggle.
func TestThinkingIsCollapsedByDefault(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.handleEvent(eventOf(t, protocol.EventThinkingDelta, protocol.ThinkingDeltaData{Thinking: "let me think about this"}))
	m.handleEvent(eventOf(t, protocol.EventThinkingDelta, protocol.ThinkingDeltaData{Thinking: " some more"}))
	if got := transcript(m); strings.Contains(got, "let me think") {
		t.Fatalf("transcript = %q, want the reasoning text hidden while it streams", got)
	} else if !strings.Contains(got, "Thinking") {
		t.Fatalf("transcript = %q, want the live thinking head", got)
	}

	m.handleEvent(eventOf(t, protocol.EventToolStart, protocol.ToolStartData{ID: "t1", Name: "read"}))
	got := transcript(m)
	if !strings.Contains(got, "Thought") {
		t.Fatalf("transcript = %q, want the closed thinking head", got)
	}
	if !strings.Contains(got, "ctrl+t to expand") {
		t.Fatalf("transcript = %q, want the expand hint", got)
	}

	m.toggleThinking()
	got = transcript(m)
	if !strings.Contains(got, "let me think about this some more") {
		t.Fatalf("expanded transcript = %q, want the reasoning text", got)
	}

	m.toggleThinking()
	got = transcript(m)
	if strings.Contains(got, "let me think") {
		t.Fatalf("collapsed transcript = %q, want the head only", got)
	}
}

func TestModelStreamsEvents(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		event      protocol.Event
		wantInText string
		check      func(t *testing.T, m Model)
	}{
		{
			name:       "text delta appends to the assistant block",
			event:      eventOf(t, protocol.EventTextDelta, protocol.TextDeltaData{Text: "partial answer"}),
			wantInText: "partial answer",
		},
		{
			// Thinking is collapsed by default: a delta must not reach the
			// transcript, the block appears only when it closes.
			name:       "thinking delta stays collapsed",
			event:      eventOf(t, protocol.EventThinkingDelta, protocol.ThinkingDeltaData{Thinking: "reasoning"}),
			wantInText: "",
		},
		{
			name:  "tool start is one card",
			event: eventOf(t, protocol.EventToolStart, protocol.ToolStartData{ID: "t1", Name: "read", Args: json.RawMessage(`{"path":"internal/tui/model.go"}`)}),
			check: func(t *testing.T, m Model) {
				got := transcript(m)
				if !strings.Contains(got, "read internal/tui/model.go") {
					t.Fatalf("transcript = %q, want a card naming the tool and its file", got)
				}
				if strings.Count(got, "\n") > 1 {
					t.Fatalf("transcript = %q, want a one-line card", got)
				}
			},
		},
		{
			name:  "tool end settles the card and caps the output",
			event: eventOf(t, protocol.EventToolEnd, protocol.ToolEndData{ID: "t1", Name: "read", Content: strings.Repeat("row\n", 19) + "tail", IsError: true}),
			check: func(t *testing.T, m Model) {
				got := transcript(m)
				if !strings.Contains(got, "read") {
					t.Fatalf("transcript = %q, want the tool card", got)
				}
				if !strings.Contains(got, "4 more lines") {
					t.Fatalf("transcript = %q, want the truncation marker", got)
				}
				if strings.Contains(got, "tail") {
					t.Fatalf("transcript = %q, want the preview cut to the budget", got)
				}
			},
		},
		{
			name:  "queue update feeds the status",
			event: eventOf(t, protocol.EventQueueUpdate, protocol.QueueUpdateData{Steer: 3, FollowUp: 1}),
			check: func(t *testing.T, m Model) {
				if m.status.steer != 3 || m.status.followUp != 1 {
					t.Fatalf("queue = %+v, want steer 3 follow_up 1", m.status)
				}
			},
		},
		{
			name:  "model change feeds the status",
			event: eventOf(t, protocol.EventModelChange, protocol.ModelChangeData{Model: "gpt-4o"}),
			check: func(t *testing.T, m Model) {
				if m.status.modelID != "gpt-4o" {
					t.Fatalf("model = %q, want gpt-4o", m.status.modelID)
				}
			},
		},
		{
			name:  "project change names the status bar",
			event: eventOf(t, protocol.EventProjectChange, protocol.ProjectChangeData{Project: "repo", Root: "/home/dev/repo", SessionPath: "/s.jsonl"}),
			check: func(t *testing.T, m Model) {
				if m.status.project != "repo" {
					t.Fatalf("project = %q, want repo", m.status.project)
				}
				status := ansi.Strip(m.statusBar())
				if !strings.Contains(status, "repo") {
					t.Fatalf("status bar = %q, want the project name in it", status)
				}
			},
		},
		{
			name:  "turn end feeds the status bar",
			event: turnEndEvent(t, "stop", provider.Usage{PromptTokens: 120, CompletionTokens: 30, CacheReadTokens: 90}),
			check: func(t *testing.T, m Model) {
				if m.status.usage.PromptTokens != 120 || m.status.usage.CacheReadTokens != 90 {
					t.Fatalf("usage = %+v, want prompt 120 cache read 90", m.status.usage)
				}
				status := m.statusBar()
				if !strings.Contains(status, "in 120 out 30 cache r90") {
					t.Fatalf("status bar = %q, want the usage counts", status)
				}
				if strings.Contains(status, "turn ") {
					t.Fatalf("status bar = %q, want the turn counter gone", status)
				}
				if strings.Contains(status, "/w0") {
					t.Fatalf("status bar = %q, want the cache write count dropped", status)
				}
				if strings.Contains(transcript(m), "in 120") {
					t.Fatalf("transcript = %q, want the turn facts kept out of it", transcript(m))
				}
			},
		},
		{
			name:  "request report feeds the window share",
			event: requestReportEvent(t, 0.9, 128000),
			check: func(t *testing.T, m Model) {
				if m.status.windowUsed != 0.9 || m.status.contextWindow != 128000 {
					t.Fatalf("window = %v/%d, want 0.9 of 128000", m.status.windowUsed, m.status.contextWindow)
				}
				status := m.statusBar()
				if !strings.Contains(status, "ctx 90%") {
					t.Fatalf("status bar = %q, want the window share", status)
				}
			},
		},
		{
			name:  "a model without a window shows no share",
			event: requestReportEvent(t, 0, 0),
			check: func(t *testing.T, m Model) {
				if strings.Contains(m.statusBar(), "ctx ") {
					t.Fatalf("status bar = %q, want no window share without a declared window", m.statusBar())
				}
			},
		},
		{
			name:  "speed report feeds the status bar",
			event: eventOf(t, protocol.EventSpeedReport, protocol.SpeedReportData{Model: "m", PrefillTokS: 1800, DecodeTokS: 41.5, Source: "live"}),
			check: func(t *testing.T, m Model) {
				status := ansi.Strip(m.statusBar())
				if !strings.Contains(status, "p 1.8k d 41.5 tok/s") {
					t.Fatalf("status bar = %q, want the prefill and decode rates", status)
				}
			},
		},
		{
			name:  "a speed report with no numbers clears the rates",
			event: eventOf(t, protocol.EventSpeedReport, protocol.SpeedReportData{Model: "m", Reason: "the model was switched"}),
			check: func(t *testing.T, m Model) {
				m.status.speed = provider.Speed{PrefillTokS: 1800, DecodeTokS: 41.5}
				m.handleEvent(eventOf(t, protocol.EventSpeedReport, protocol.SpeedReportData{Model: "m", Reason: "the model was switched"}))
				if strings.Contains(m.statusBar(), "tok/s") {
					t.Fatalf("status bar = %q, want the rates gone with the reading", m.statusBar())
				}
			},
		},
		{
			name:  "log warnings reach the transcript",
			event: eventOf(t, protocol.EventLog, protocol.LogData{Level: "warn", Message: "run stopped after 25 turns"}),
			check: func(t *testing.T, m Model) {
				if !strings.Contains(transcript(m), "warn: run stopped after 25 turns") {
					t.Fatalf("transcript = %q, want the warning", transcript(m))
				}
			},
		},
		{
			name:  "agent settled ends the run",
			event: protocol.Event{Type: protocol.EventAgentSettled},
			check: func(t *testing.T, m Model) {
				m.status.running = true
				m.handleEvent(protocol.Event{Type: protocol.EventAgentSettled})
				if m.status.running {
					t.Fatal("settled must clear the running state")
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			m, _ := newTestModel(t)
			m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
			m.handleEvent(test.event)

			if test.wantInText != "" {
				if !strings.Contains(transcript(m), test.wantInText) {
					t.Fatalf("transcript = %q, want %q", transcript(m), test.wantInText)
				}
			}
			if test.check != nil {
				test.check(t, m)
			}
		})
	}
}

// requestReportEvent encodes a pre-flight report with the window facts the
// status bar shows.
func requestReportEvent(t *testing.T, used float64, window int) protocol.Event {
	t.Helper()

	report, err := json.Marshal(analysis.Report{
		Totals: analysis.Totals{WindowUsed: used, ContextWindow: window},
	})
	if err != nil {
		t.Fatalf("encoding report: %v", err)
	}
	return eventOf(t, protocol.EventRequestReport, protocol.RequestReportData{Report: report})
}

// TestModelGroupsConsecutiveReads pins the folded form: a run of reads is one
// block of rows, and anything between two reads seals the run.
func TestModelGroupsConsecutiveReads(t *testing.T) {
	t.Parallel()

	readStart := func(t *testing.T, id, path string) protocol.Event {
		t.Helper()
		return eventOf(t, protocol.EventToolStart, protocol.ToolStartData{
			ID: id, Name: "read", Args: json.RawMessage(fmt.Sprintf(`{"path":%q}`, path)),
		})
	}
	readEnd := func(t *testing.T, id, content string) protocol.Event {
		t.Helper()
		return eventOf(t, protocol.EventToolEnd, protocol.ToolEndData{ID: id, Name: "read", Content: content})
	}

	tests := []struct {
		name   string
		events []protocol.Event
		blocks int
		check  func(t *testing.T, m Model)
	}{
		{
			name: "a run of reads is one block",
			events: []protocol.Event{
				readStart(t, "t1", "a.go"), readEnd(t, "t1", "1│package a"),
				readStart(t, "t2", "b.go"), readEnd(t, "t2", "1│package b"),
				readStart(t, "t3", "c.go"),
			},
			blocks: 1,
			check: func(t *testing.T, m Model) {
				got := transcript(m)
				for _, want := range []string{glyphBullet + " read (3)", glyphFork + " a.go", glyphFork + " b.go"} {
					if !strings.Contains(got, want) {
						t.Fatalf("transcript = %q, want %q", got, want)
					}
				}
				if !strings.Contains(got, glyphBranch+" "+glyphRunning+" c.go") {
					t.Fatalf("transcript = %q, want the running row last", got)
				}
				if strings.Contains(got, "package a") {
					t.Fatalf("transcript = %q, want the read output out of the group", got)
				}
			},
		},
		{
			name: "another tool seals the run",
			events: []protocol.Event{
				readStart(t, "t1", "a.go"), readEnd(t, "t1", "1│package a"),
				eventOf(t, protocol.EventToolStart, protocol.ToolStartData{
					ID: "g1", Name: "grep", Args: json.RawMessage(`{"pattern":"anchor"}`),
				}),
				readStart(t, "t2", "b.go"),
			},
			blocks: 3,
			check: func(t *testing.T, m Model) {
				if m.blocks[1].kind != blockTool {
					t.Fatalf("block 1 = %v, want the grep card", m.blocks[1].kind)
				}
				if m.blocks[2].kind != blockToolGroup {
					t.Fatalf("block 2 = %v, want a fresh group", m.blocks[2].kind)
				}
				if !strings.Contains(transcript(m), glyphSuccess+" read a.go") {
					t.Fatalf("transcript = %q, want the single read as a card head", transcript(m))
				}
			},
		},
		{
			name: "answer text seals the run",
			events: []protocol.Event{
				readStart(t, "t1", "a.go"), readEnd(t, "t1", "1│package a"),
				eventOf(t, protocol.EventTextDelta, protocol.TextDeltaData{Text: "here is what I found"}),
				readStart(t, "t2", "b.go"),
			},
			blocks: 3,
			check: func(t *testing.T, m Model) {
				if m.blocks[2].kind != blockToolGroup || len(m.blocks[2].tools) != 1 {
					t.Fatalf("block 2 = %+v, want a group of one read", m.blocks[2])
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			m, _ := newTestModel(t)
			m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
			for _, event := range test.events {
				m.handleEvent(event)
			}

			if len(m.blocks) != test.blocks {
				t.Fatalf("blocks = %d, want %d: %q", len(m.blocks), test.blocks, transcript(m))
			}
			test.check(t, m)
		})
	}
}

func TestModelSubmitSendsPrompt(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.input.SetValue("explain this code")

	m.submit()

	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdPrompt {
		t.Fatalf("command type = %q, want %q", command.Type, protocol.CmdPrompt)
	}
	var params protocol.PromptParams
	if err := json.Unmarshal(command.Params, &params); err != nil {
		t.Fatalf("decoding prompt params: %v", err)
	}
	if params.Message != "explain this code" {
		t.Fatalf("message = %q, want the submitted text", params.Message)
	}
	if !m.status.running {
		t.Fatal("submitting a prompt must mark the run active")
	}
	if !strings.Contains(transcript(m), "explain this code") {
		t.Fatalf("transcript = %q, want the echoed user message", transcript(m))
	}
	if m.input.Value() != "" {
		t.Fatalf("input = %q, want it cleared after submit", m.input.Value())
	}
}

func TestModelSlashCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		input      string
		wantType   string
		wantParams string
	}{
		{name: "inspector", input: "/inspector", wantType: protocol.CmdAnalyzeRequest, wantParams: `{"dry_run":true}`},
		{name: "model", input: "/model gpt-4o", wantType: protocol.CmdSetModel, wantParams: `{"model":"gpt-4o"}`},
		{name: "model with the default flag", input: "/model gpt-4o --default",
			wantType: protocol.CmdSetModel, wantParams: `{"model":"gpt-4o","save":true}`},
		{name: "models", input: "/models", wantType: protocol.CmdListModels},
		{name: "bash", input: "/bash ls -la", wantType: protocol.CmdBash, wantParams: `{"command":"ls -la"}`},
		{name: "new", input: "/new", wantType: protocol.CmdNewSession},
		{name: "resume list", input: "/resume", wantType: protocol.CmdListSessions},
		{name: "research", input: "/research why is x slow", wantType: protocol.CmdResearch, wantParams: `{"goal":"why is x slow"}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			m, h := newTestModel(t)
			m.runSlash(test.input)

			command := h.nextCommandDecoded(t)
			if command.Type != test.wantType {
				t.Fatalf("command type = %q, want %q", command.Type, test.wantType)
			}
			if test.wantParams == "" {
				if len(command.Params) != 0 {
					t.Fatalf("params = %s, want none", command.Params)
				}
				return
			}
			if string(command.Params) != test.wantParams {
				t.Fatalf("params = %s, want %s", command.Params, test.wantParams)
			}
		})
	}
}

// TestModelDeleteSessions pins the removal flow of the terminal: a delete is
// asked for twice, and the first ask only names what it is about to take.
func TestModelDeleteSessions(t *testing.T) {
	t.Parallel()

	t.Run("delete lists the family for the picker", func(t *testing.T) {
		t.Parallel()

		m, h := newTestModel(t)
		m.runSlash("/delete")

		command := h.nextCommandDecoded(t)
		if command.Type != protocol.CmdListSessions {
			t.Fatalf("command = %q, want list_sessions", command.Type)
		}
		if !m.deleteMode {
			t.Fatal("deleteMode = false, want the picker to open in delete mode")
		}
	})

	t.Run("delete-all asks before it goes", func(t *testing.T) {
		t.Parallel()

		m, h := newTestModel(t)
		m.runSlash("/delete-all")
		if m.pendingDelete != deleteAllMark {
			t.Fatalf("pendingDelete = %q, want the family marked", m.pendingDelete)
		}
		if !strings.Contains(m.notice, "again") {
			t.Fatalf("notice = %q, want the second ask named", m.notice)
		}

		m.runSlash("/delete-all")
		command := h.nextCommandDecoded(t)
		if command.Type != protocol.CmdDeleteAllSessions {
			t.Fatalf("command = %q, want delete_all_sessions", command.Type)
		}
	})

	t.Run("delete one is confirmed per row", func(t *testing.T) {
		t.Parallel()

		m, h := newTestModel(t)
		m.sessions = []session.Summary{{Path: "/tmp/one.jsonl"}, {Path: "/tmp/two.jsonl"}}

		m.runSlash("/delete 2")
		if m.pendingDelete != "/tmp/two.jsonl" {
			t.Fatalf("pendingDelete = %q, want the second row marked", m.pendingDelete)
		}

		m.runSlash("/delete 2")
		command := h.nextCommandDecoded(t)
		if command.Type != protocol.CmdDeleteSession {
			t.Fatalf("command = %q, want delete_session", command.Type)
		}
		if !strings.Contains(string(command.Params), "/tmp/two.jsonl") {
			t.Fatalf("params = %s, want the row's path", command.Params)
		}
	})

	t.Run("another command drops the pending ask", func(t *testing.T) {
		t.Parallel()

		m, h := newTestModel(t)
		m.pendingDelete = "/tmp/one.jsonl"
		m.input.SetValue("hello")
		m.submit()

		if m.pendingDelete != "" {
			t.Fatalf("pendingDelete = %q, want the ask dropped", m.pendingDelete)
		}
		if line := h.nextCommand(t); !strings.Contains(line, protocol.CmdPrompt) {
			t.Fatalf("sent %q, want the prompt to go", line)
		}
	})
}

func TestModelSubmitPathIsPrompt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
	}{
		{name: "absolute path", input: "/usr/local/bin/ksh -n ./x.sh"},
		{name: "unknown word", input: "/frobnicate now"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			m, h := newTestModel(t)
			m.input.SetValue(tt.input)
			m.submit()

			if m.notice != "" {
				t.Fatalf("notice = %q, want the draft to go as a prompt", m.notice)
			}
			if line := h.nextCommand(t); !strings.Contains(line, protocol.CmdPrompt) {
				t.Fatalf("sent %q, want the prompt to go", line)
			}
		})
	}
}

func TestModelUnknownSlashCommandNotifies(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.runSlash("/frobnicate")

	if !strings.Contains(m.notice, "frobnicate") {
		t.Fatalf("notice = %q, want it to name the unknown command", m.notice)
	}
	select {
	case line := <-h.commands:
		t.Fatalf("unknown command must not reach the backend, sent %q", line)
	case <-time.After(recvTimeout):
	}
}

func TestModelRendersInspectorReport(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.pending["inspector-1"] = pendingInspector
	m.handleResponse(protocol.Response{
		ID:      "inspector-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdAnalyzeRequest,
		Success: true,
		Data:    analyzeDataOf(t, testReport()),
	})

	got := transcript(m)
	for _, want := range []string{
		"inspector: model fake-model",
		"system_head/global",
		"41.0%",
		"prefix abcdef123456",
		"[warn] K003 tools",
		"fix: drop the unused tools",
		"verdict    warn",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("report is missing %q in:\n%s", want, got)
		}
	}
}

func TestModelNewSessionClearsTranscript(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.appendAssistant("old conversation")
	m.status.usage = provider.Usage{PromptTokens: 10}

	m.pending["new_session-1"] = pendingNewSession
	m.handleResponse(protocol.Response{
		ID:      "new_session-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdNewSession,
		Success: true,
		Data:    json.RawMessage(`{"session_path":"/tmp/proj-2026.jsonl"}`),
	})

	got := transcript(m)
	if strings.Contains(got, "old conversation") {
		t.Fatalf("transcript = %q, want the old conversation cleared", got)
	}
	if !strings.Contains(got, "/tmp/proj-2026.jsonl") {
		t.Fatalf("transcript = %q, want the new session path", got)
	}
	if m.status.usage.PromptTokens != 0 {
		t.Fatalf("usage = %+v, want the counters reset", m.status.usage)
	}
}

// TestModelResumeOpensNumberedSession drives the picker: the list response opens
// it, "/resume 2" turns the number back into the second row's path, and the
// resume response clears the conversation being left and asks for the history of
// the file that was opened.
func TestModelResumeOpensNumberedSession(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.appendAssistant("old conversation")

	m.pending["list_sessions-1"] = pendingListSessions
	m.handleResponse(protocol.Response{
		ID:      "list_sessions-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdListSessions,
		Success: true,
		Data: json.RawMessage(`{"sessions":[` +
			`{"path":"/tmp/proj-a.jsonl","name":"proj-a","modified_at":"2026-12-08T19:00:00Z","messages":3,"first_text":"first session"},` +
			`{"path":"/tmp/proj-b.jsonl","name":"proj-b","modified_at":"2026-12-08T18:00:00Z","messages":7,"first_text":"second session","active":true}]}`),
	})

	picked := renderMenu(m.menu, false)
	for _, want := range []string{"sessions", "first session", "second session", "(active)"} {
		if !strings.Contains(picked, want) {
			t.Fatalf("picker is missing %q in:\n%s", want, picked)
		}
	}

	m.runSlash("/resume 2")
	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdResumeSession {
		t.Fatalf("command type = %q, want %q", command.Type, protocol.CmdResumeSession)
	}
	if !strings.Contains(string(command.Params), "/tmp/proj-b.jsonl") {
		t.Fatalf("params = %s, want the second session path", command.Params)
	}

	m.pending["resume_session-1"] = pendingResumeSession
	m.handleResponse(protocol.Response{
		ID:      "resume_session-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdResumeSession,
		Success: true,
		Data:    json.RawMessage(`{"session_path":"/tmp/proj-b.jsonl"}`),
	})

	got := transcript(m)
	if strings.Contains(got, "old conversation") {
		t.Fatalf("transcript = %q, want the old conversation cleared", got)
	}
	if !strings.Contains(got, "/tmp/proj-b.jsonl") {
		t.Fatalf("transcript = %q, want the resumed session path", got)
	}

	history := h.nextCommandDecoded(t)
	if history.Type != protocol.CmdGetMessages {
		t.Fatalf("command type = %q, want %q", history.Type, protocol.CmdGetMessages)
	}
	if !strings.Contains(string(history.Params), `"limit":80`) {
		t.Fatalf("params = %s, want the tail window of the conversation", history.Params)
	}
}

// TestModelSessionPickerWalksAndOpens drives the picker with keys: the arrows
// move the selection, enter opens the selected session, escape closes the picker,
// and the draft the user typed is never rewritten by a row.
func TestModelSessionPickerWalksAndOpens(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.input.SetValue("a draft the picker must not touch")

	m.pending["list_sessions-1"] = pendingListSessions
	m.handleResponse(protocol.Response{
		ID:      "list_sessions-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdListSessions,
		Success: true,
		Data: json.RawMessage(`{"sessions":[` +
			`{"path":"/tmp/proj-a.jsonl","name":"proj-a","modified_at":"2026-12-08T19:00:00Z","messages":3,"first_text":"first session"},` +
			`{"path":"/tmp/proj-b.jsonl","name":"proj-b","modified_at":"2026-12-08T18:00:00Z","messages":7,"first_text":"second session"}]}`),
	})
	if !m.menu.open() {
		t.Fatal("the list response must open the picker")
	}

	updated, _ := m.Update(keyMsg("down"))
	m = updated.(Model)
	if m.menu.selected().path != "/tmp/proj-b.jsonl" {
		t.Fatalf("selected row = %q, want the second session", m.menu.selected().path)
	}
	if got := m.input.Value(); got != "a draft the picker must not touch" {
		t.Fatalf("draft = %q, want it untouched by the picker", got)
	}

	updated, _ = m.Update(keyMsg("enter"))
	m = updated.(Model)
	if m.menu.open() {
		t.Fatal("enter opens a session, so the picker must close")
	}
	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdResumeSession {
		t.Fatalf("command type = %q, want %q", command.Type, protocol.CmdResumeSession)
	}
	if !strings.Contains(string(command.Params), "/tmp/proj-b.jsonl") {
		t.Fatalf("params = %s, want the selected session path", command.Params)
	}

	updated, _ = m.Update(keyMsg("down"))
	m = updated.(Model)
	updated, _ = m.Update(keyMsg("esc"))
	m = updated.(Model)
	if m.menu.open() {
		t.Fatal("escape must close the picker")
	}
}

// TestModelReplaysSessionHistory pins the replay: the stored conversation of a
// session lands in the transcript as the shapes a live run draws, and a call the
// history carries a result for is drawn settled.
func TestModelReplaysSessionHistory(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.pending["get_messages-1"] = pendingMessages
	m.handleResponse(protocol.Response{
		ID:      "get_messages-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdGetMessages,
		Success: true,
		Data: json.RawMessage(`{"messages":[` +
			`{"role":"user","content":"read the file"},` +
			`{"role":"assistant","content":"","tool_calls":[{"id":"c1","name":"bash","args":{"command":"go build"}}]},` +
			`{"role":"tool","tool_call_id":"c1","name":"bash","content":"build ok"},` +
			`{"role":"assistant","content":"It is a Go file."}]}`),
	})

	got := transcript(m)
	for _, want := range []string{"read the file", "go build", "build ok", "It is a Go file."} {
		if !strings.Contains(got, want) {
			t.Fatalf("transcript is missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "running") {
		t.Fatalf("transcript = %q, want no call left running", got)
	}
}

// TestModelReplaySkipsEmptyMessages pins the shape of a replay: a message with
// neither text, nor attachments, nor calls draws no block, the way a live run
// opens an answer only on its first delta.
func TestModelReplaySkipsEmptyMessages(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.pending["get_messages-1"] = pendingMessages
	m.handleResponse(protocol.Response{
		ID:      "get_messages-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdGetMessages,
		Success: true,
		Data: json.RawMessage(`{"messages":[` +
			`{"role":"user","content":"keep me"},` +
			`{"role":"assistant","content":""},` +
			`{"role":"user","content":""},` +
			`{"role":"assistant","content":"the answer"}]}`),
	})

	if len(m.blocks) != 2 {
		t.Fatalf("blocks = %d, want the two messages that carry text:\n%s", len(m.blocks), transcript(m))
	}
}

// TestModelReplayMarksAttachments pins what a replayed prompt with a picture
// says: the terminal draws no picture, so the name and the size of the file stand
// in for it, and the text of the prompt keeps its place.
func TestModelReplayMarksAttachments(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.pending["get_messages-1"] = pendingMessages
	m.handleResponse(protocol.Response{
		ID:      "get_messages-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdGetMessages,
		Success: true,
		Data: json.RawMessage(`{"messages":[{"role":"user","content":"look at this",` +
			`"images":[{"mime":"image/png","data_b64":"iVBORw0KGgo=","filename":"photo.png"}]}]}`),
	})

	got := transcript(m)
	for _, want := range []string{"look at this", "[attached photo.png, 8 B]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("transcript is missing %q in:\n%s", want, got)
		}
	}
}

// TestHistoryBlocksAdvisorNote pins the replay of a delivered advisor note:
// it is stored as a user message, but replays as an advisor block with the
// envelope stripped, not as the reader's prompt.
func TestHistoryBlocksAdvisorNote(t *testing.T) {
	t.Parallel()
	blocks := historyBlocks([]provider.Message{
		{Role: provider.RoleUser, Content: "fix it"},
		{Role: provider.RoleUser, Content: `<advisory severity="blocker" guidance="weigh, don't blindly obey">
claims done without a check
</advisory>`},
	})
	if len(blocks) != 2 {
		t.Fatalf("blocks = %d, want user prompt and advisor note", len(blocks))
	}
	if blocks[0].kind != blockUser {
		t.Fatalf("first block kind = %v, want blockUser", blocks[0].kind)
	}
	if blocks[1].kind != blockAdvisor {
		t.Fatalf("second block kind = %v, want blockAdvisor", blocks[1].kind)
	}
	if strings.Contains(blocks[1].text, "<advisory") || !strings.Contains(blocks[1].text, "advisor[blocker]: claims done without a check") {
		t.Fatalf("advisor block text = %q, want named note without envelope", blocks[1].text)
	}
}

// TestModelHistoryAsksForTheTail pins the paging: a history longer than the
// window is answered with its head, so the tail is asked for under its own key,
// and the page that reaches the screen says what sits above it.
func TestModelHistoryAsksForTheTail(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.pending["get_messages-1"] = pendingMessages
	m.handleResponse(protocol.Response{
		ID:      "get_messages-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdGetMessages,
		Success: true,
		Data:    json.RawMessage(`{"messages":[{"role":"user","content":"the head"}],"total":200,"offset":0}`),
	})

	tail := h.nextCommandDecoded(t)
	if tail.Type != protocol.CmdGetMessages {
		t.Fatalf("command type = %q, want the tail of the conversation", tail.Type)
	}
	if !strings.Contains(string(tail.Params), `"offset":120`) {
		t.Fatalf("params = %s, want the window that ends at the tail", tail.Params)
	}
	if got := transcript(m); strings.Contains(got, "the head") {
		t.Fatalf("transcript = %q, want the head kept off screen", got)
	}

	m.pending["get_messages-2"] = pendingHistoryTail
	m.handleResponse(protocol.Response{
		ID:      "get_messages-2",
		Type:    protocol.ResponseType,
		Command: protocol.CmdGetMessages,
		Success: true,
		Data:    json.RawMessage(`{"messages":[{"role":"assistant","content":"the tail"}],"total":200,"offset":120}`),
	})

	got := transcript(m)
	if !strings.Contains(got, "the tail") || !strings.Contains(got, "120 earlier messages are not shown") {
		t.Fatalf("transcript = %q, want the tail and the marker of what is above it", got)
	}
}

func TestModelResumeRejectsUnknownNumber(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.runSlash("/resume 3")

	if !strings.Contains(m.notice, "usage: /resume") {
		t.Fatalf("notice = %q, want the usage line", m.notice)
	}
	select {
	case line := <-h.commands:
		t.Fatalf("a number with no list behind it must not reach the backend, sent %q", line)
	case <-time.After(recvTimeout):
	}
}

// TestModelForkNumberedAsksTwice pins /fork <n>: the number resolves against
// the cached picker list, the first run only asks, the second sends.
func TestModelForkNumberedAsksTwice(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.forkTargets = []string{"entry-1", "entry-2"}

	m.runSlash("/fork 2")
	if !strings.Contains(m.notice, "run /fork 2 again") {
		t.Fatalf("notice = %q, want the confirmation ask", m.notice)
	}
	m.runSlash("/fork 2")
	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdForkSession {
		t.Fatalf("command = %q, want fork_session", command.Type)
	}
	if !strings.Contains(string(command.Params), `"entry_id":"entry-2"`) {
		t.Fatalf("params = %s, want entry-2", command.Params)
	}
}

func TestModelFailedResponseNotifies(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.pending["model-1"] = pendingSetModel
	m.handleResponse(protocol.Response{
		ID:      "model-1",
		Type:    protocol.ResponseType,
		Command: protocol.CmdSetModel,
		Success: false,
		Error:   &protocol.Error{Code: "unknown_model", Message: "model is not in the catalog"},
	})

	if !strings.Contains(m.notice, "model is not in the catalog") {
		t.Fatalf("notice = %q, want the protocol error", m.notice)
	}
}

func TestFormatReportSections(t *testing.T) {
	t.Parallel()

	got := renderReportPlain(testReport())
	for _, want := range []string{
		"sections",
		"cacheable",
		"tools           900 tok",
		"history",
		"hit=false",
		"K007",
		"prompt 3000 system 1200 tools 900 history 800 tail 100",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("report is missing %q in:\n%s", want, got)
		}
	}
}

func TestRunRejectsMissingBackendCommand(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	if err := Run(context.Background(), Options{Stdout: &out}); err == nil {
		t.Fatal("Run must fail without a backend command")
	}
}

func TestRunLineModeWithFakeBackend(t *testing.T) {
	t.Parallel()

	// The fake backend answers one prompt: read a command, stream an answer,
	// settle, then keep running so Run has to kill it.
	script := `read -r line
printf '%s\n' '{"type":"agent_start"}'
printf '%s\n' '{"type":"text_delta","data":{"text":"hello from backend"}}'
printf '%s\n' '{"type":"agent_settled"}'
printf '%s\n' '{"id":"line-1","type":"response","command":"prompt","success":true,"data":{"accepted":true}}'
sleep 30`

	var out bytes.Buffer
	if err := Run(context.Background(), Options{
		Command: []string{"sh", "-c", script},
		Stdin:   strings.NewReader("hello\n/quit\n"),
		Stdout:  &out,
	}); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := out.String()
	if !strings.Contains(got, "hello from backend") {
		t.Fatalf("output = %q, want the streamed answer", got)
	}
	if !strings.Contains(got, linePrompt) {
		t.Fatalf("output = %q, want the input marker", got)
	}
}

// eventOf encodes one event for a test case.
func eventOf(t *testing.T, typ string, data any) protocol.Event {
	t.Helper()

	event, err := protocol.NewEvent(typ, data)
	if err != nil {
		t.Fatalf("encoding event: %v", err)
	}
	return *event
}

// turnEndEvent encodes a turn end with usage.
func turnEndEvent(t *testing.T, stopReason string, usage provider.Usage) protocol.Event {
	t.Helper()

	raw, err := json.Marshal(usage)
	if err != nil {
		t.Fatalf("encoding usage: %v", err)
	}
	return eventOf(t, protocol.EventTurnEnd, protocol.TurnEndData{StopReason: stopReason, Usage: raw})
}

// TestModelBashCardStreamsProgress pins the client-side shell path: the command
// opens a running card keyed by the command id, a tool_update of that id moves
// the card's tail, and the response settles the same card.
func TestModelBashCardStreamsProgress(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	if m.runSlash("/bash make test") == nil {
		t.Fatal("a shell run must schedule the repaint clock")
	}

	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdBash {
		t.Fatalf("command = %q, want bash", command.Type)
	}

	if !m.tickingNeeded() {
		t.Fatal("a shell run must keep the repaint clock while it is open")
	}
	if got := transcript(m); !strings.Contains(got, glyphRunning+" bash $ make test") {
		t.Fatalf("transcript = %q, want a running bash card", got)
	}

	m.handleEvent(eventOf(t, protocol.EventToolUpdate, protocol.ToolUpdateData{ID: command.ID, Text: "go build ./internal/tui"}))
	got := transcript(m)
	if !strings.Contains(got, "go build ./internal/tui") {
		t.Fatalf("transcript = %q, want the newest output line", got)
	}

	m.handleResponse(protocol.Response{
		ID: command.ID, Type: protocol.ResponseType, Command: protocol.CmdBash, Success: true,
		Data: json.RawMessage(`{"output":"ok\n"}`),
	})
	if m.tickingNeeded() {
		t.Fatal("a settled card must stop the repaint clock")
	}
	if got := transcript(m); !strings.Contains(got, glyphSuccess+" bash $ make test") {
		t.Fatalf("transcript = %q, want the settled card", got)
	}
}

// TestModelTickStopsWhenNothingRuns bounds the clock: a repaint is scheduled
// only while a card changes with the wall clock.
func TestModelTickStopsWhenNothingRuns(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	if m.ensureTick() != nil {
		t.Fatal("an idle transcript must not schedule a tick")
	}

	m.appendTool("t1", "bash", json.RawMessage(`{"command":"make test"}`))
	if m.ensureTick() == nil {
		t.Fatal("a running card must schedule a tick")
	}
	if m.ensureTick() != nil {
		t.Fatal("one tick in flight must not be stacked")
	}

	m.handleTick()
	m.finishTool("t1", "bash", "done", false)
	if m.handleTick() != nil {
		t.Fatal("a settled card must end the clock")
	}
}

// TestModelStreamingToolCard pins where a tool call is shown: the card appears
// in the transcript with the first fragment of its arguments, grows in place,
// keeps its place when the call starts running and settles with its result.
func TestModelStreamingToolCard(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.handleEvent(eventOf(t, protocol.EventToolCallDelta, protocol.ToolCallDeltaData{
		ID: "t1", Name: "write", Bytes: 10, Lines: 1, Args: `{"path":"a.md","content":"l1\nl2`,
	}))
	got := transcript(m)
	if !strings.Contains(got, glyphRunning+" write a.md") {
		t.Fatalf("transcript = %q, want a card opened by the first fragment", got)
	}
	if !strings.Contains(got, "2│l2") {
		t.Fatalf("transcript = %q, want the payload tail of the call", got)
	}
	if !m.tickingNeeded() {
		t.Fatal("a streaming card must keep the repaint clock")
	}
	if strings.Contains(m.statusBar(), "write") {
		t.Fatalf("status bar = %q, want the call kept out of it", m.statusBar())
	}

	m.handleEvent(eventOf(t, protocol.EventToolStart, protocol.ToolStartData{
		ID: "t1", Name: "write", Args: json.RawMessage(`{"path":"a.md","content":"l1\nl2\nl3"}`),
	}))
	if len(m.blocks) != 1 {
		t.Fatalf("blocks = %d, want the growing card reused", len(m.blocks))
	}
	if got := transcript(m); strings.Contains(got, streamingLabel) {
		t.Fatalf("transcript = %q, want the settled arguments to stop streaming", got)
	}

	m.handleEvent(eventOf(t, protocol.EventToolEnd, protocol.ToolEndData{ID: "t1", Name: "write", Content: "ok"}))
	if got := transcript(m); !strings.Contains(got, glyphSuccess+" write a.md") {
		t.Fatalf("transcript = %q, want the settled card", got)
	}
}

// TestModelAgentEndSealsStreamingCard bounds a call the model wrote and never
// ran: the run ends, and its card stops streaming instead of spinning forever.
func TestModelAgentEndSealsStreamingCard(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.handleEvent(eventOf(t, protocol.EventToolCallDelta, protocol.ToolCallDeltaData{
		ID: "t1", Name: "write", Args: `{"path":"a.md"`,
	}))
	m.handleEvent(protocol.Event{Type: protocol.EventAgentEnd})

	if m.tickingNeeded() {
		t.Fatal("a sealed card must stop the repaint clock")
	}
	if got := transcript(m); strings.Contains(got, streamingLabel) {
		t.Fatalf("transcript = %q, want the card sealed", got)
	}
}

// analyzeDataOf encodes the data of an analyze_request response.
func analyzeDataOf(t *testing.T, report analysis.Report) json.RawMessage {
	t.Helper()

	raw, err := json.Marshal(analyzeResponse{Report: report, Verdict: report.Verdict})
	if err != nil {
		t.Fatalf("encoding report: %v", err)
	}
	return raw
}

// testReport is a fixture report with one section, one signal and a cache plan.
func testReport() analysis.Report {
	return analysis.Report{
		ModelID: "fake-model",
		Sections: []analysis.Section{
			{Slot: "system_head", Scope: "global", Tokens: 1200, Share: 0.41, Cacheable: true, Hash: "abcdef1234567890"},
		},
		Tools:   analysis.ToolsStat{Count: 3, Tokens: 900, Share: 0.30, Top: []analysis.ToolWeight{{Name: "read", Tokens: 500}}},
		History: analysis.HistoryStat{Messages: 4, Tokens: 800, Share: 0.27},
		Cache:   analysis.CacheStat{PrefixHash: "abcdef1234567890", CacheableTokens: 2100},
		Signals: []analysis.Signal{
			{Code: "K003", Severity: analysis.SeverityWarn, Section: "tools", Message: "tool schemas dominate the prompt", Fix: "drop the unused tools", Tokens: 900},
			{Code: "K007", Severity: analysis.SeverityInfo, Section: "history", Message: "recent reads are repeated", Tokens: 120},
		},
		Verdict: analysis.VerdictWarn,
		Totals:  analysis.Totals{PromptTokens: 3000, SystemTokens: 1200, ToolsTokens: 900, HistoryTokens: 800, TailTokens: 100, ContextWindow: 128000},
	}
}

// TestModelReportCommandsPrintServerText pins the commands whose report the
// server renders: the client sends the command and prints the text it gets back.
func TestModelReportCommandsPrintServerText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		input      string
		wantType   string
		wantParams string
		data       string
		wantLine   string
	}{
		{name: "memory", input: "/memory", wantType: protocol.CmdMemoryReview,
			wantParams: `{"action":"inbox"}`, data: `{"text":"inbox: 2 proposals"}`, wantLine: "inbox: 2 proposals"},
		{name: "memory action", input: "/memory stats", wantType: protocol.CmdMemoryReview,
			wantParams: `{"action":"stats"}`, data: `{"text":"records: 14"}`, wantLine: "records: 14"},
		{name: "skills", input: "/skills go-review", wantType: protocol.CmdSkills,
			wantParams: `{"name":"go-review"}`, data: `{"text":"go-review: review Go code"}`, wantLine: "go-review: review Go code"},
		{name: "usage", input: "/usage", wantType: protocol.CmdUsage,
			data: `{"text":"fake-model requests 12"}`, wantLine: "fake-model requests 12"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			m, h := newTestModel(t)
			m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
			m.runSlash(test.input)

			command := h.nextCommandDecoded(t)
			if command.Type != test.wantType {
				t.Fatalf("command type = %q, want %q", command.Type, test.wantType)
			}
			if test.wantParams != "" && string(command.Params) != test.wantParams {
				t.Fatalf("params = %s, want %s", command.Params, test.wantParams)
			}

			m.handleResponse(protocol.Response{
				ID: command.ID, Type: protocol.ResponseType, Command: command.Type, Success: true,
				Data: json.RawMessage(test.data),
			})
			if got := transcript(m); !strings.Contains(got, test.wantLine) {
				t.Fatalf("transcript = %q, want the report as the server rendered it", got)
			}
		})
	}
}

// TestModelResearchCardStreamsActivity: the child run writes one activity line per
// event into the card the command opened, and the card settles with the report the
// child returned, shown whole.
func TestModelResearchCardStreamsActivity(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	if m.runSlash("/research why is x slow") == nil {
		t.Fatal("a child run must schedule the repaint clock")
	}

	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdResearch {
		t.Fatalf("command = %q, want research", command.Type)
	}
	if got := transcript(m); !strings.Contains(got, "research") {
		t.Fatalf("transcript = %q, want a running research card", got)
	}

	m.handleEvent(eventOf(t, protocol.EventToolUpdate, protocol.ToolUpdateData{ID: command.ID, Text: "reading internal/core"}))
	if got := transcript(m); !strings.Contains(got, "reading internal/core") {
		t.Fatalf("transcript = %q, want the newest activity line of the child run", got)
	}

	report := strings.Repeat("finding\n", 20)
	m.handleResponse(protocol.Response{
		ID: command.ID, Type: protocol.ResponseType, Command: protocol.CmdResearch, Success: true,
		Data: json.RawMessage(fmt.Sprintf(`{"text":%q}`, report)),
	})

	got := transcript(m)
	if !strings.Contains(got, "finding") {
		t.Fatalf("transcript = %q, want the report of the child run", got)
	}
	if strings.Contains(got, "more line") {
		t.Fatalf("transcript = %q, want the report shown whole, not capped to a preview", got)
	}
	if m.tickingNeeded() {
		t.Fatal("a settled research card must stop the repaint clock")
	}
}

// TestModelExpandKeyOpensTheLastCard pins ctrl+x: the capped preview of a card
// gives way to the result the call stored, and the cap returns on the second press.
func TestModelExpandKeyOpensTheLastCard(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.appendTool("t1", "bash", json.RawMessage(`{"command":"ls"}`))
	m.finishTool("t1", "bash", strings.Repeat("row\n", 12), false)

	m.toggleToolExpand()
	if got := transcript(m); strings.Contains(got, "more line") {
		t.Fatalf("expanded transcript = %q, want the whole result", got)
	}

	m.toggleToolExpand()
	if got := transcript(m); !strings.Contains(got, "more line") {
		t.Fatalf("collapsed transcript = %q, want the capped preview back", got)
	}
}

// TestModelOpeningFrameSeedsStatus: the first frame asks the two questions the
// status line cannot answer from events, and the answers land in the line.
func TestModelOpeningFrameSeedsStatus(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	updated, _ := m.Update(hydrateTodoMsg{})
	m = updated.(Model)

	report := testReport()
	report.Totals.WindowUsed = 41000
	commands := make([]protocol.Command, 0, 3)
	for range 3 {
		commands = append(commands, h.nextCommandDecoded(t))
	}

	for _, command := range commands {
		switch command.Type {
		case protocol.CmdAnalyzeRequest:
			m.handleResponse(protocol.Response{
				ID: command.ID, Type: protocol.ResponseType, Command: command.Type, Success: true,
				Data: analyzeDataOf(t, report),
			})
		case protocol.CmdGetState:
			m.handleResponse(protocol.Response{
				ID: command.ID, Type: protocol.ResponseType, Command: command.Type, Success: true,
				Data: json.RawMessage(`{"branch":"main"}`),
			})
		}
	}

	if m.status.windowUsed != 41000 || m.status.contextWindow != 128000 {
		t.Fatalf("ctx seed = %v of %d, want the dry-run report", m.status.windowUsed, m.status.contextWindow)
	}
	if m.status.branch != "main" {
		t.Fatalf("branch = %q, want the branch of the project tree", m.status.branch)
	}
	line := ansi.Strip(m.statusBar())
	if !strings.Contains(line, "main") {
		t.Fatalf("status line = %q, want the branch in it", line)
	}
	if strings.Contains(ansi.Strip(transcript(m)), "system_head") {
		t.Fatal("the dry-run report must seed the line, not print an inspector dump")
	}
}

// TestModelResearchRefusalClosesTheCard: a refused child run settles the card it
// opened with the refusal, so no card ticks forever after the command failed.
func TestModelResearchRefusalClosesTheCard(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.runSlash("/research why is x slow")

	command := h.nextCommandDecoded(t)
	m.handleResponse(protocol.Response{
		ID: command.ID, Type: protocol.ResponseType, Command: protocol.CmdResearch, Success: false,
		Error: &protocol.Error{Code: "E_BUSY", Message: "a child run is already active"},
	})

	if got := transcript(m); !strings.Contains(got, "a child run is already active") {
		t.Fatalf("transcript = %q, want the refusal in the card", got)
	}
	if m.tickingNeeded() {
		t.Fatal("a refused research card must stop the repaint clock")
	}
}

// TestModelBranchRefreshTriggers pins the two events a checkout moves on: a
// settled turn and a switched project both ask the backend for the state.
func TestModelBranchRefreshTriggers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		event string
		data  any
	}{
		{name: "settled turn", event: protocol.EventAgentSettled, data: nil},
		{name: "switched project", event: protocol.EventProjectChange, data: protocol.ProjectChangeData{Project: "other"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			m, h := newTestModel(t)
			m.handleEvent(eventOf(t, test.event, test.data))

			command := h.nextCommandDecoded(t)
			if command.Type != protocol.CmdGetState {
				t.Fatalf("command = %q, want get_state", command.Type)
			}
		})
	}
}
