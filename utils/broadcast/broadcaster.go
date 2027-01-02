/*
Package broadcast implements multi-listener broadcast channels.
See https://github.com/dustin/go-broadcast for original implementation and example.

Package broadcast provides pubsub of messages over channels.
A provider has a Broadcaster into which it Submits messages and into
which subscribers Register to pick up those messages.
*/
package broadcast

import (
	"sync"
	"time"

	"github.com/gofrs/uuid"
)

type BroadcastSource string

const (
	// OperatorSyncChannel is a broadcast channel type for operator status messages.
	OperatorSyncChannel BroadcastSource = "urn:meshery:operator:sync"
)

type BroadcastMessage struct {
	Id     uuid.UUID
	Source BroadcastSource
	Type   string
	Data   interface{}
	Time   time.Time
}

type broadcaster struct {
	input     chan BroadcastMessage
	reg       chan chan<- BroadcastMessage
	unreg     chan chan<- BroadcastMessage
	done      chan struct{}
	closeOnce sync.Once

	outputs map[chan<- BroadcastMessage]bool
}

// The Broadcaster interface describes the main entry points to
// broadcasters.
type Broadcaster interface {
	// Register a new channel to receive broadcasts. Delivery is best effort: a
	// message is dropped for a channel that can't take it right away, so use a
	// channel with enough buffer for the bursts you expect.
	Register(chan<- BroadcastMessage)
	// Unregister a channel so that it no longer receives broadcasts.
	Unregister(chan<- BroadcastMessage)
	// Shut this broadcaster down.
	Close() error
	// Submit a new object to all subscribers. Delivery is best effort: a
	// subscriber whose channel is full, or unbuffered and not being read, misses
	// the message.
	Submit(BroadcastMessage)
}

func (b *broadcaster) broadcast(m BroadcastMessage) {
	for ch := range b.outputs {
		select {
		case ch <- m:
		default:
		}
	}
}

func (b *broadcaster) run() {
	for {
		select {
		case m := <-b.input:
			b.broadcast(m)
		case ch, ok := <-b.reg:
			if ok {
				b.outputs[ch] = true
			} else {
				return
			}
		case ch := <-b.unreg:
			delete(b.outputs, ch)
		case <-b.done:
			return
		}
	}
}

// NewBroadcaster creates a new broadcaster with the given input
// channel buffer length.
func NewBroadcaster(buflen int) Broadcaster {
	b := &broadcaster{
		input:   make(chan BroadcastMessage, buflen),
		reg:     make(chan chan<- BroadcastMessage),
		unreg:   make(chan chan<- BroadcastMessage),
		done:    make(chan struct{}),
		outputs: make(map[chan<- BroadcastMessage]bool),
	}

	go b.run()

	return b
}

func (b *broadcaster) Register(newch chan<- BroadcastMessage) {
	select {
	case b.reg <- newch:
	case <-b.done:
	}
}

func (b *broadcaster) Unregister(newch chan<- BroadcastMessage) {
	select {
	case b.unreg <- newch:
	case <-b.done:
	}
}

func (b *broadcaster) Close() error {
	b.closeOnce.Do(func() {
		close(b.done)
	})
	return nil
}

func (b *broadcaster) Submit(m BroadcastMessage) {
	if b != nil {
		select {
		case b.input <- m:
		case <-b.done:
		}
	}
}
