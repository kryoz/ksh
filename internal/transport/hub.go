package transport

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/kryoz/ksh/internal/protocol"
)

// subscriptionBuffer bounds one subscriber's queue. A subscriber that falls
// behind by this much is a subscriber nobody reads: it loses its oldest events
// rather than parking the agent on a full channel.
const subscriptionBuffer = 256

// Hub fans one agent's event stream out to N subscribers. It is the single
// consumer of the agent channel, so every transport of one process shares it:
// a stdio client and a web page see the same events in the same order.
type Hub struct {
	source <-chan protocol.Event
	done   <-chan struct{}

	mu   sync.Mutex
	subs map[*Subscription]struct{}
}

// Subscription is one reader of the fan-out. Events is closed by nothing: a
// reader stops on Done, which Close signals, so the hub can never send on a
// channel its subscriber has left.
type Subscription struct {
	hub    *Hub
	events chan protocol.Event
	done   chan struct{}

	closeOnce sync.Once
	dropped   atomic.Int64
}

// NewHub returns a Hub that drains source until ctx ends. The drain runs with no
// subscriber at all, which is what keeps the agent off a full event channel when
// every client is gone.
func NewHub(ctx context.Context, source <-chan protocol.Event) *Hub {
	hub := &Hub{
		source: source,
		done:   ctx.Done(),
		subs:   map[*Subscription]struct{}{},
	}
	go hub.pump()

	return hub
}

// Subscribe returns a new reader. Close removes it, and a subscriber that is
// never closed leaks a queue for the life of the process.
func (h *Hub) Subscribe() *Subscription {
	sub := &Subscription{
		hub:    h,
		events: make(chan protocol.Event, subscriptionBuffer),
		done:   make(chan struct{}),
	}

	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()

	return sub
}

// pump broadcasts the source stream. It ends with the hub's context.
func (h *Hub) pump() {
	for {
		select {
		case <-h.done:
			return
		case event, ok := <-h.source:
			if !ok {
				// A closed source leaves every later read answering a zero
				// event: broadcasting those would spin the process.
				return
			}
			h.broadcast(event)
		}
	}
}

func (h *Hub) broadcast(event protocol.Event) {
	h.mu.Lock()
	subs := make([]*Subscription, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
	}
	h.mu.Unlock()

	for _, sub := range subs {
		sub.push(event)
	}
}

func (h *Hub) remove(sub *Subscription) {
	h.mu.Lock()
	delete(h.subs, sub)
	h.mu.Unlock()
}

// Events returns the stream of broadcast events.
func (s *Subscription) Events() <-chan protocol.Event {
	return s.events
}

// Done signals that the subscriber has been closed.
func (s *Subscription) Done() <-chan struct{} {
	return s.done
}

// Dropped counts the events this subscriber lost to its bounded queue. A client
// that lost events must say so: a silent gap reads as a stream that ended.
func (s *Subscription) Dropped() int64 {
	return s.dropped.Load()
}

// Close ends the subscription. It is idempotent.
func (s *Subscription) Close() {
	s.closeOnce.Do(func() {
		s.hub.remove(s)
		close(s.done)
	})
}

// push hands one event to the queue, dropping the oldest when it is full.
func (s *Subscription) push(event protocol.Event) {
	for {
		select {
		case <-s.done:
			return
		case s.events <- event:
			return
		default:
		}

		select {
		case <-s.events:
			s.dropped.Add(1)
		default:
		}
	}
}
