package nats

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/meshery/meshkit/broker"
)

func TestConcurrentSubscribeNoRaceOrDoubleDone(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-concurrent-sub"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	defer h.CloseConnection()

	const nSubs = 10
	var wg sync.WaitGroup
	for i := 0; i < nSubs; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			subj := fmt.Sprintf("test.sub.%d", idx)
			buf := make([]byte, 64)
			if err := h.Subscribe(subj, "q", buf); err != nil {
				t.Errorf("Subscribe(%s): %v", subj, err)
			}
		}(i)
	}

	deadline := time.Now().Add(3 * time.Second)
	for h.(*Nats).nc.NumSubscriptions() < nSubs {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d subscriptions, got %d", nSubs, h.(*Nats).nc.NumSubscriptions())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush: %v", err)
	}
	for i := 0; i < nSubs; i++ {
		subj := fmt.Sprintf("test.sub.%d", i)
		for j := 0; j < 2; j++ {
			if err := h.Publish(subj, &broker.Message{Object: "hello"}); err != nil {
				t.Fatalf("Publish(%s): %v", subj, err)
			}
		}
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for concurrent Subscribe calls")
	}
}

func TestSubscribeWithChannelUnblocksOnCloseConnection(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-sub-chan-unblock"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}

	// Unbuffered channel with no reader: callback would block forever without ctx.Done().
	msgch := make(chan *broker.Message)
	if err := h.SubscribeWithChannel("test.block", "q", msgch); err != nil {
		t.Fatalf("SubscribeWithChannel: %v", err)
	}
	if err := h.Publish("test.block", &broker.Message{Object: "payload"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush: %v", err)
	}

	time.Sleep(50 * time.Millisecond)

	closed := make(chan struct{})
	go func() {
		h.CloseConnection()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("CloseConnection blocked on unread SubscribeWithChannel callback")
	}

	// A callback still parked on the unread send delivers its message here.
	select {
	case msg := <-msgch:
		t.Fatalf("subscription callback still blocked after CloseConnection: got %v", msg)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestCloseConnectionWaitsForPublishWithChannel(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-pub-chan-drain"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}

	msgch := make(chan *broker.Message)
	if err := h.PublishWithChannel("test.pub", msgch); err != nil {
		t.Fatalf("PublishWithChannel: %v", err)
	}

	closed := make(chan struct{})
	go func() {
		h.CloseConnection()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("CloseConnection did not drain PublishWithChannel")
	}

	if err := h.PublishWithChannel("test.pub", msgch); err == nil {
		t.Fatal("expected PublishWithChannel to fail after CloseConnection")
	}
}

func TestCloseConnectionOnEmptyNatsAndDoubleClose(t *testing.T) {
	var empty Nats
	empty.CloseConnection()

	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-double-close"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	h.CloseConnection()
	h.CloseConnection()
}

func TestDeepCopyPreservesIsEmpty(t *testing.T) {
	if !NewEmptyConnection.DeepCopy().IsEmpty() {
		t.Fatal("expected NewEmptyConnection.DeepCopy().IsEmpty() to be true")
	}
}
