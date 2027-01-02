package events

import (
	"sync"
)

type EventStreamer struct {
	subscribers []subscriber
	clmx        sync.Mutex
}

type subscriber struct {
	ch chan interface{}
	// done is closed by Unsubscribe to release sends still waiting on ch.
	done chan struct{}
}

func NewEventStreamer() *EventStreamer {
	return &EventStreamer{
		subscribers: make([]subscriber, 0),
	}
}

// Publish sends i to every subscriber without blocking the caller. Sends still
// waiting when their channel is unsubscribed are released, but may still
// deliver if the channel is ready.
func (e *EventStreamer) Publish(i interface{}) {
	e.clmx.Lock()
	defer e.clmx.Unlock()
	for _, s := range e.subscribers {
		go func(s subscriber) {
			select {
			case s.ch <- i:
			case <-s.done:
			}
		}(s)
	}
}

func (e *EventStreamer) Subscribe(ch chan interface{}) {
	e.clmx.Lock()
	defer e.clmx.Unlock()
	e.subscribers = append(e.subscribers, subscriber{ch: ch, done: make(chan struct{})})
}

// Unsubscribe removes every occurrence of ch from the broadcaster's fan-out
// list so subsequent Publish calls do not target it. Subscribe does not
// deduplicate, so a channel that was subscribed N times is fully detached
// after a single Unsubscribe — callers that want "unsubscribe exactly one
// logical subscription" must manage that counting themselves.
//
// Unsubscribe is safe to call multiple times; a channel that is not
// subscribed is a no-op. Sends still waiting from an earlier Publish are
// released, so callers no longer need to drain ch. Unsubscribe does not wait
// for those sender goroutines to exit, and one that finds ch ready may still
// deliver, so callers must NOT close ch immediately after Unsubscribe returns:
// a racing Publish sender would panic with send-on-closed-channel.
func (e *EventStreamer) Unsubscribe(ch chan interface{}) {
	e.clmx.Lock()
	defer e.clmx.Unlock()
	filtered := e.subscribers[:0]
	for _, s := range e.subscribers {
		if s.ch != ch {
			filtered = append(filtered, s)
			continue
		}
		close(s.done)
	}
	// Zero out the tail slots so leftover channel references don't pin.
	for i := len(filtered); i < len(e.subscribers); i++ {
		e.subscribers[i] = subscriber{}
	}
	e.subscribers = filtered
}
