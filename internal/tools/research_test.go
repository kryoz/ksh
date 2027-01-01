package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestResearchTool pins the arguments and the result the parent model reads: the
// goal is required, and the mode, the pinning state, the model and the deadline
// are words in the result.
func TestResearchTool(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		args    string
		source  Runner
		want    string
		wantErr bool
	}{
		{
			name:   "goal with a pinned prefix",
			args:   `{"goal":"how is x built","scope":"internal","report":"short lines"}`,
			source: &stubResearch{report: RunReport{Role: "research", Mode: "fresh", PrefixPinned: true, Requests: 3, Report: "FINDINGS\nx.go:1"}},
			want:   "research mode: fresh\nshared prefix boundary: pinned",
		},
		{
			name:   "goal without a pin says what was paid",
			args:   `{"goal":"how is x built"}`,
			source: &stubResearch{report: RunReport{Role: "research", Mode: "fresh", PrefixReason: "engine has no shared_prefix", Requests: 1, Report: "FINDINGS"}},
			want:   "shared prefix boundary: NOT pinned (engine has no shared_prefix); the prefix was re-read in full",
		},
		{
			name:   "the role model and effort are named",
			args:   `{"goal":"how is x built"}`,
			source: &stubResearch{report: RunReport{Role: "research", Mode: "fresh", Model: "small", Effort: "high", Report: "FINDINGS"}},
			want:   "model: small (effort high)",
		},
		{
			name:   "a deadline marks the report partial",
			args:   `{"goal":"how is x built"}`,
			source: &stubResearch{report: RunReport{Role: "research", Mode: "fresh", PrefixPinned: true, TimedOut: true, Report: "partial"}},
			want:   "time limit reached",
		},
		{
			name:   "a graceful wrap-up says the run reported what it had",
			args:   `{"goal":"how is x built"}`,
			source: &stubResearch{report: RunReport{Role: "research", Mode: "fresh", WrappedUp: true, Report: "partial"}},
			want:   "time limit reached: the run stopped work and reported what it had",
		},
		{
			name:    "goal is required",
			args:    `{"scope":"internal"}`,
			source:  &stubResearch{},
			want:    "missing goal",
			wantErr: true,
		},
		{
			name:    "malformed arguments",
			args:    `{"goal":`,
			source:  &stubResearch{},
			want:    "malformed arguments",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tool := NewResearch(tc.source)
			result, err := tool.Execute(context.Background(), json.RawMessage(tc.args), nil)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if result.IsError != tc.wantErr {
				t.Fatalf("IsError = %v, want %v (%s)", result.IsError, tc.wantErr, result.Content)
			}
			if !strings.Contains(result.Content, tc.want) {
				t.Fatalf("content = %q, want it to contain %q", result.Content, tc.want)
			}
		})
	}
}

// stubResearch returns the report one case describes.
type stubResearch struct {
	report RunReport
}

func (s *stubResearch) Run(ctx context.Context, req RunRequest) (RunReport, error) {
	out := s.report
	if out.Mode == "" {
		out.Mode = "fresh"
	}

	return out, nil
}
