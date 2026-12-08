package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// Fake is a scripted provider for tests and offline runs. Turns are consumed
// in order; each turn is streamed as events with a small delay of zero.
type Fake struct {
	mu    sync.Mutex
	turns [][]Event
	calls []Request
}

// NewFake returns a provider that replays the given turns.
func NewFake(turns ...[]Event) *Fake {
	return &Fake{turns: turns}
}

// ID implements Provider.
func (f *Fake) ID() string {
	return "fake"
}

// Calls returns the requests received so far, oldest first.
func (f *Fake) Calls() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Request, len(f.calls))
	copy(out, f.calls)
	return out
}

// Stream implements Provider. It emits the next scripted turn and closes.
func (f *Fake) Stream(ctx context.Context, req Request) (<-chan Event, error) {
	f.mu.Lock()
	var turn []Event
	if len(f.turns) > 0 {
		turn = f.turns[0]
		f.turns = f.turns[1:]
	}
	f.calls = append(f.calls, req)
	f.mu.Unlock()

	if len(turn) == 0 {
		return nil, fmt.Errorf("fake provider: no scripted turns left")
	}

	out := make(chan Event, len(turn)+1)
	go func() {
		defer close(out)
		for _, ev := range turn {
			select {
			case <-ctx.Done():
				out <- Event{Type: EventDone, FinishReason: "aborted"}
				return
			case out <- ev:
			}
		}
		out <- Event{Type: EventDone, FinishReason: "stop"}
	}()
	return out, nil
}

// TextTurn builds a turn that streams the given text chunks and reports usage.
func TextTurn(text string, usage Usage) []Event {
	events := make([]Event, 0, 3)
	for _, chunk := range text {
		events = append(events, Event{Type: EventDelta, Text: string(chunk)})
	}
	events = append(events, Event{Type: EventUsage, Usage: usage})
	return events
}

// ToolTurn builds a turn that streams text and then requests one tool call.
func ToolTurn(text string, call ToolCall, usage Usage) []Event {
	events := []Event{{Type: EventDelta, Text: text}}
	raw, err := json.Marshal(call.Args)
	if err == nil {
		call.Args = raw
	}
	events = append(events, Event{Type: EventToolCall, ToolCall: call})
	events = append(events, Event{Type: EventUsage, Usage: usage})
	return events
}
