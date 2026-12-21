package memory

import (
	"context"
	"sync"
)

// The events a client of the memory subscribes to.
const (
	// EventRecordChanged says a record file changed, inside or outside the
	// harness.
	EventRecordChanged = "record_changed"
	// EventProposalAdded says a proposal waits in the inbox.
	EventProposalAdded = "proposal_added"
	// EventRecallInjected says what one turn carried of the memory.
	EventRecallInjected = "recall_injected"
	// EventStaleDetected says records whose sources no longer match the disk.
	EventStaleDetected = "stale_detected"
	// EventConsolidationDone says the consolidator finished a run and left its
	// advice on the records it names.
	EventConsolidationDone = "consolidation_done"
	// EventResync says a subscriber lost events: it has to read the state again
	// instead of trusting what it saw.
	EventResync = "resync"
)

// Event is one thing that happened in the memory.
type Event struct {
	Kind string `json:"kind"`
	// TurnID names the turn an event belongs to, empty for the rest.
	TurnID string `json:"turn_id,omitempty"`
	// Records are the records the event is about.
	Records []string `json:"records,omitempty"`
}

// eventBuffer is the queue of one subscriber. It is bounded on purpose: a
// subscriber that stops reading must not park the agent.
const eventBuffer = 64

// Bus fans the events of the memory out to its subscribers.
type Bus struct {
	mu          sync.Mutex
	subscribers map[chan Event]struct{}
}

// NewBus returns an empty bus.
func NewBus() *Bus {
	return &Bus{subscribers: map[chan Event]struct{}{}}
}

// Subscribe returns the stream of one subscriber. The stream ends when the
// context is done, and the subscriber is removed then.
func (b *Bus) Subscribe(ctx context.Context) <-chan Event {
	stream := make(chan Event, eventBuffer)

	b.mu.Lock()
	b.subscribers[stream] = struct{}{}
	b.mu.Unlock()

	go func() {
		<-ctx.Done()
		b.mu.Lock()
		delete(b.subscribers, stream)
		b.mu.Unlock()
		close(stream)
	}()

	return stream
}

// publish sends one event to every subscriber. A subscriber that is not reading
// loses its oldest event and is told to read the state again: a silent loss
// would leave a client showing a memory that is not the one on the disk.
func (b *Bus) publish(event Event) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for stream := range b.subscribers {
		select {
		case stream <- event:
		default:
			select {
			case <-stream:
			default:
			}
			select {
			case stream <- Event{Kind: EventResync}:
			default:
			}
		}
	}
}
