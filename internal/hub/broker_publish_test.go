package hub

import (
	"runtime"
	"sync"
	"testing"
)

// A frame must never be written to a channel somebody has already closed:
// "send on closed channel" takes the process down instead of dropping a frame.
// Publish used to take its subscriber snapshot under the mutex and deliver
// after unlocking, so a client disconnecting inside that window crashed the
// server. The fan-out now holds the same mutex cancel takes to close, which
// makes the two mutually exclusive; this case drives them at each other.
func TestPublishRacingCancelNeverSendsOnAClosedChannel(t *testing.T) {
	const (
		rounds      = 60
		subscribers = 32
		frames      = 128
	)
	broker := NewBroker()
	for round := 0; round < rounds; round++ {
		start := make(chan struct{})
		cancels := make([]func(), 0, subscribers)
		for i := 0; i < subscribers; i++ {
			_, cancel := broker.Subscribe("task-race", 4)
			cancels = append(cancels, cancel)
		}

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < frames; i++ {
				broker.Publish(Event{TaskID: "task-race", Kind: EventKindStatus})
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			for _, cancel := range cancels {
				cancel()
				// Yield inside the walk so the publisher is caught in the middle
				// of a fan-out rather than only before or after one.
				runtime.Gosched()
			}
		}()
		close(start)
		wg.Wait()

		if n := broker.SubscriberCount("task-race"); n != 0 {
			t.Fatalf("round %d: %d subscribers left after every cancel", round, n)
		}
	}
}
