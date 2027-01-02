package broadcast

import (
	"sync"
	"testing"
	"time"

	"github.com/gofrs/uuid"
)

func newTestMessage(t *testing.T, msgType string, data interface{}) BroadcastMessage {
	t.Helper()
	id, err := uuid.NewV4()
	if err != nil {
		t.Fatalf("failed to generate uuid: %v", err)
	}
	return BroadcastMessage{
		Id:     id,
		Source: OperatorSyncChannel,
		Type:   msgType,
		Data:   data,
		Time:   time.Now().UTC(),
	}
}

func TestBroadcaster_SingleAndMultipleSubscribers(t *testing.T) {
	b := NewBroadcaster(4)
	defer func() {
		if err := b.Close(); err != nil {
			t.Errorf("unexpected error closing broadcaster: %v", err)
		}
	}()

	sub1 := make(chan BroadcastMessage, 1)
	sub2 := make(chan BroadcastMessage, 1)

	b.Register(sub1)
	b.Register(sub2)

	want := newTestMessage(t, "sync", "payload-1")
	b.Submit(want)

	for i, sub := range []chan BroadcastMessage{sub1, sub2} {
		select {
		case got := <-sub:
			if got.Id != want.Id || got.Source != want.Source || got.Type != want.Type || got.Data != want.Data {
				t.Errorf("subscriber %d got %+v, want %+v", i+1, got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for message on subscriber %d", i+1)
		}
	}
}

func TestBroadcaster_UnregisterStopsDelivery(t *testing.T) {
	b := NewBroadcaster(4)
	defer func() { _ = b.Close() }()

	sub1 := make(chan BroadcastMessage, 2)
	sub2 := make(chan BroadcastMessage, 2)

	b.Register(sub1)
	b.Register(sub2)

	first := newTestMessage(t, "first", 1)
	b.Submit(first)

	// Drain first message on both subscribers before unregistering sub2.
	<-sub1
	<-sub2

	b.Unregister(sub2)

	second := newTestMessage(t, "second", 2)
	b.Submit(second)

	select {
	case got := <-sub1:
		if got.Id != second.Id {
			t.Errorf("sub1 got %v, want %v", got.Id, second.Id)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for second message on sub1")
	}

	select {
	case unexpected := <-sub2:
		t.Errorf("unregistered sub2 unexpectedly received message: %+v", unexpected)
	case <-time.After(50 * time.Millisecond):
		// Expected: no message delivered to unregistered channel.
	}
}

func TestBroadcaster_NilSubmitDoesNotPanic(t *testing.T) {
	var b *broadcaster
	msg := newTestMessage(t, "nil-check", nil)

	// Should safely no-op without panicking.
	b.Submit(msg)
}

func TestBroadcaster_ConcurrentSubmitAndRegister(t *testing.T) {
	const (
		numSubscribers = 5
		numMessages    = 20
	)

	b := NewBroadcaster(numMessages)
	defer func() { _ = b.Close() }()

	subs := make([]chan BroadcastMessage, numSubscribers)
	for i := 0; i < numSubscribers; i++ {
		subs[i] = make(chan BroadcastMessage, numMessages)
		b.Register(subs[i])
	}

	var wg sync.WaitGroup
	for i := 0; i < numMessages; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			b.Submit(newTestMessage(t, "concurrent", idx))
		}(i)
	}
	wg.Wait()

	for subIdx, sub := range subs {
		for msgIdx := 0; msgIdx < numMessages; msgIdx++ {
			select {
			case <-sub:
			case <-time.After(2 * time.Second):
				t.Fatalf("subscriber %d received only %d/%d messages", subIdx, msgIdx, numMessages)
			}
		}
	}
}

func TestBroadcaster_CloseIsIdempotent(t *testing.T) {
	b := NewBroadcaster(4)

	if err := b.Close(); err != nil {
		t.Fatalf("first Close() returned unexpected error: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("second Close() returned unexpected error: %v", err)
	}

	// Concurrent Close() calls must also neither panic nor race. Use a
	// fresh broadcaster so the callers contend over the first shutdown;
	// the broadcaster above is already closed, so this phase would only
	// exercise Close() after closeOnce has fired.
	b2 := NewBroadcaster(4)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := b2.Close(); err != nil {
				t.Errorf("concurrent Close() returned error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
}

func TestBroadcaster_OperationsAfterCloseDoNotBlock(t *testing.T) {
	b := NewBroadcaster(1)
	if err := b.Close(); err != nil {
		t.Fatalf("Close() failed: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		sub := make(chan BroadcastMessage, 1)
		b.Register(sub)
		b.Unregister(sub)
		// Send more messages than buffer size (1) to prove Submit does not block.
		b.Submit(newTestMessage(t, "after-close-1", 1))
		b.Submit(newTestMessage(t, "after-close-2", 2))
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Register/Unregister/Submit blocked after Close()")
	}
}

func TestBroadcaster_StalledSubscriberDoesNotBlockOthers(t *testing.T) {
	b := NewBroadcaster(4)
	defer func() { _ = b.Close() }()

	stalled := make(chan BroadcastMessage)
	healthy := make(chan BroadcastMessage, 1)
	b.Register(stalled)
	b.Register(healthy)

	want := newTestMessage(t, "sync", nil)
	b.Submit(want)

	select {
	case got := <-healthy:
		if got.Id != want.Id {
			t.Errorf("healthy subscriber got %v, want %v", got.Id, want.Id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("healthy subscriber never received the message")
	}

	// Register and Unregister share the goroutine that broadcasts.
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Register(make(chan BroadcastMessage, 1))
		b.Unregister(stalled)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Register/Unregister blocked behind the stalled subscriber")
	}
}

func TestBroadcaster_FullSubscriberMissesMessages(t *testing.T) {
	const numMessages = 3

	b := NewBroadcaster(numMessages)
	defer func() { _ = b.Close() }()

	full := make(chan BroadcastMessage, 1)
	buffered := make(chan BroadcastMessage, numMessages)
	b.Register(full)
	b.Register(buffered)

	for i := 0; i < numMessages; i++ {
		b.Submit(newTestMessage(t, "burst", i))
	}

	for i := 0; i < numMessages; i++ {
		select {
		case got := <-buffered:
			if got.Data != i {
				t.Errorf("buffered subscriber got message %v, want %d", got.Data, i)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("buffered subscriber received only %d/%d messages", i, numMessages)
		}
	}

	// Register returns only once the last broadcast has finished.
	b.Register(make(chan BroadcastMessage, 1))
	if got := <-full; got.Data != 0 {
		t.Errorf("full subscriber got message %v, want 0", got.Data)
	}
	select {
	case got := <-full:
		t.Errorf("full subscriber unexpectedly received message %v", got.Data)
	default:
	}
}
