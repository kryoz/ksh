package transport_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/transport"
)

// TestHubFansOutToEverySubscriber drives the property the web client needs: two
// readers of one agent see the same events in the same order.
func TestHubFansOutToEverySubscriber(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	source := make(chan protocol.Event)
	hub := transport.NewHub(ctx, source)
	first := hub.Subscribe()
	defer first.Close()
	second := hub.Subscribe()
	defer second.Close()

	for i := range 3 {
		source <- protocol.Event{Type: fmt.Sprintf("e%d", i)}
	}
	source <- protocol.Event{Type: "sentinel"}

	for _, sub := range []*transport.Subscription{first, second} {
		want := []string{"e0", "e1", "e2", "sentinel"}
		for _, name := range want {
			select {
			case event := <-sub.Events():
				if event.Type != name {
					t.Fatalf("event = %s, want %s", event.Type, name)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("the fan-out parked a subscriber")
			}
		}
	}
}

// TestHubDropsTheOldestForASlowSubscriber bounds one queue: a reader that falls
// behind loses its oldest events and counts the loss, never parks the agent.
func TestHubDropsTheOldestForASlowSubscriber(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	source := make(chan protocol.Event)
	hub := transport.NewHub(ctx, source)
	sub := hub.Subscribe()
	defer sub.Close()

	const slow = 5
	for i := range 256 + slow - 1 {
		source <- protocol.Event{Type: fmt.Sprintf("e%03d", i)}
	}
	source <- protocol.Event{Type: "sentinel"}

	var first string
	for event := range sub.Events() {
		if first == "" {
			first = event.Type
		}
		if event.Type == "sentinel" {
			break
		}
	}

	// The queue kept the newest events: the first one a reader meets is the one
	// that survived the overflow, so it is numbered by the loss.
	dropped := sub.Dropped()
	if dropped < 1 {
		t.Fatalf("dropped = %d, want the overflow counted", dropped)
	}
	if want := fmt.Sprintf("e%03d", dropped); first != want {
		t.Fatalf("first event = %s, want %s", first, want)
	}
}

// TestHubEndsWithContext keeps the drain of a dead process from outliving it:
// after the pump has left, an event sent to the source is never delivered.
func TestHubEndsWithContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	source := make(chan protocol.Event)
	hub := transport.NewHub(ctx, source)
	sub := hub.Subscribe()
	defer sub.Close()

	cancel()
	// One event may race with the cancellation and be drained: the pump leaves
	// on its next turn, so the event after it is the one nobody reads.
	select {
	case source <- protocol.Event{Type: "racing"}:
	case <-time.After(100 * time.Millisecond):
	}

	select {
	case source <- protocol.Event{Type: "late"}:
		t.Fatal("the hub drained an event after its context ended")
	case <-time.After(100 * time.Millisecond):
	}

	// The queue may hold the event that raced with the cancellation. It must
	// never hold the one sent after the pump left.
	deadline := time.After(200 * time.Millisecond)
	for {
		select {
		case event := <-sub.Events():
			if event.Type == "late" {
				t.Fatal("the subscriber got an event sent after the context ended")
			}
		case <-deadline:
			return
		}
	}
}

// TestSubscriptionCloseIsIdempotent and stops the reader.
func TestSubscriptionCloseIsIdempotent(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	hub := transport.NewHub(ctx, make(chan protocol.Event))
	sub := hub.Subscribe()
	sub.Close()
	sub.Close()

	select {
	case <-sub.Done():
	default:
		t.Fatal("Close did not end the subscription")
	}
}
