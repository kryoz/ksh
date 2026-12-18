package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/kryoz/ksh/internal/blackhole"
)

// recallSource adapts the compaction feature to the recall tool's source: the
// tool sends a plain query string, the engine parses its tokens.
type recallSource struct {
	feature *blackhole.Feature
}

// Recall implements tools.RecallSource.
func (s recallSource) Recall(query string, page int) (string, error) {
	return s.feature.Recall(blackhole.ParseQuery(query, page))
}

// Compact answers the /compact command: the live window of the session folds
// into a deterministic summary, and the report says what stayed reachable. The
// feature names the operation in its own errors, so the message is not repeated
// here.
func (a *App) Compact(ctx context.Context) (json.RawMessage, error) {
	compactor := a.current().compactor
	if !compactor.Config().Enabled {
		return nil, fmt.Errorf("compaction is switched off: set blackhole.enabled in config.json")
	}
	report, err := compactor.Compact(ctx)
	if err != nil {
		return nil, err
	}

	// The knowledge the compaction folded away gets one chance to land in the
	// inbox, on the model of the session and through the Gate. A capture that
	// fails is a log line and not a failed compaction: the summary is already
	// appended.
	if memory := a.current().memory; memory != nil && (report.Folded != "" || report.Summary != "") {
		capture, captureErr := llmForModel(a.Model())
		if captureErr != nil {
			// The session model is the one the agent answers on, so a model that
			// does not resolve here is a broken catalog entry: the capture falls
			// back to the small model of the project.
			log.Printf("memory: compaction capture model: %v", captureErr)
			capture = nil
		}
		if err := memory.OnCompaction(ctx, report.Folded, report.Summary, capture); err != nil {
			log.Printf("memory: compaction capture: %v", err)
		}
	}

	raw, err := json.Marshal(report)
	if err != nil {
		return nil, fmt.Errorf("encoding compaction report: %w", err)
	}

	return raw, nil
}
