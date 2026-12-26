package nats

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/meshery/meshkit/broker"
	"github.com/nats-io/nats-server/v2/server"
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
				return
			}
			if !strings.Contains(string(buf), "hello") {
				t.Errorf("Subscribe(%s): expected payload containing %q, got %q", subj, "hello", string(buf))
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

	// No callback may send to msgch after CloseConnection returns.
	select {
	case msg := <-msgch:
		t.Fatalf("unexpected stale delivery after CloseConnection: %+v", msg)
	case <-time.After(50 * time.Millisecond):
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

func TestSubscribeWithChannelUnblocksOnUnsubscribe(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-unsub-unblock"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	defer h.CloseConnection()

	// Unbuffered channel with no reader: callback blocks in select until Unsubscribe cancels it.
	msgch := make(chan *broker.Message)
	if err := h.SubscribeWithChannel("test.unsub.block", "q", msgch); err != nil {
		t.Fatalf("SubscribeWithChannel: %v", err)
	}
	if err := h.Publish("test.unsub.block", &broker.Message{Object: "stale"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush: %v", err)
	}

	time.Sleep(50 * time.Millisecond)

	if err := h.Unsubscribe("test.unsub.block"); err != nil {
		t.Fatalf("Unsubscribe: %v", err)
	}
	if !h.IsConnected() {
		t.Fatal("expected NATS connection to remain connected after Unsubscribe")
	}

	// Read immediately after Unsubscribe to verify no in-flight callback can deliver.
	select {
	case msg := <-msgch:
		t.Fatalf("unexpected stale delivery after Unsubscribe: %+v", msg)
	case <-time.After(50 * time.Millisecond):
	}

	// New subscription on the same subject after Unsubscribe must work normally.
	freshCh := make(chan *broker.Message, 1)
	if err := h.SubscribeWithChannel("test.unsub.block", "q", freshCh); err != nil {
		t.Fatalf("re-SubscribeWithChannel: %v", err)
	}
	if err := h.Publish("test.unsub.block", &broker.Message{Object: "fresh"}); err != nil {
		t.Fatalf("Publish fresh: %v", err)
	}
	select {
	case msg := <-freshCh:
		if msg.Object != "fresh" {
			t.Fatalf("freshCh got %v, want fresh", msg.Object)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fresh delivery after re-subscribe")
	}
}

func TestUnsubscribeSiblingIsolationSameSubject(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-sibling-isolation"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	defer h.CloseConnection()

	blockedCh := make(chan *broker.Message)
	siblingCh := make(chan *broker.Message, 4)
	otherCh := make(chan *broker.Message, 2)

	if err := h.SubscribeWithChannel("test.sibling", "q1", blockedCh); err != nil {
		t.Fatalf("SubscribeWithChannel q1: %v", err)
	}
	if err := h.SubscribeWithChannel("test.sibling", "q2", siblingCh); err != nil {
		t.Fatalf("SubscribeWithChannel q2: %v", err)
	}
	if err := h.SubscribeWithChannel("test.other", "q-other", otherCh); err != nil {
		t.Fatalf("SubscribeWithChannel other: %v", err)
	}

	if err := h.Publish("test.sibling", &broker.Message{Object: "first"}); err != nil {
		t.Fatalf("Publish first: %v", err)
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush: %v", err)
	}

	select {
	case <-siblingCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sibling q2 first delivery")
	}
	time.Sleep(50 * time.Millisecond)

	// Cancel only q1's subscription entry and verify sibling q2 on the same subject stays active.
	n := h.(*Nats)
	n.subs.mu.Lock()
	all := n.subs.items["test.sibling"]
	var remaining []subscription
	var target *subscription
	for i := range all {
		if all[i].sub != nil && all[i].sub.Queue == "q1" && target == nil {
			e := all[i]
			target = &e
			continue
		}
		remaining = append(remaining, all[i])
	}
	n.subs.items["test.sibling"] = remaining
	n.subs.mu.Unlock()
	if target == nil {
		t.Fatal("expected q1 subscription in tracker")
	}
	if err := target.close(); err != nil {
		t.Fatalf("target close: %v", err)
	}

	// q1's blocked callback must not deliver stale data; q2 must still receive new messages.
	select {
	case msg := <-blockedCh:
		t.Fatalf("q1 delivered stale message after cancel: %+v", msg)
	case <-time.After(50 * time.Millisecond):
	}

	if err := h.Publish("test.sibling", &broker.Message{Object: "second"}); err != nil {
		t.Fatalf("Publish second: %v", err)
	}
	select {
	case msg := <-siblingCh:
		if msg.Object != "second" {
			t.Fatalf("siblingCh got %v, want second", msg.Object)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sibling subscription stopped receiving after peer subscription was cancelled")
	}

	// Unsubscribe on test.sibling must not affect test.other.
	if err := h.Unsubscribe("test.sibling"); err != nil {
		t.Fatalf("Unsubscribe test.sibling: %v", err)
	}
	if err := h.Publish("test.other", &broker.Message{Object: "still-alive"}); err != nil {
		t.Fatalf("Publish other: %v", err)
	}
	select {
	case msg := <-otherCh:
		if msg.Object != "still-alive" {
			t.Fatalf("otherCh got %v, want still-alive", msg.Object)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unrelated subject after Unsubscribe")
	}
}

func TestUnsubscribeSubjectWideAcrossQueueGroups(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-subject-wide-unsub"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	defer h.CloseConnection()

	q1Ch := make(chan *broker.Message)
	q2Ch := make(chan *broker.Message)
	otherCh := make(chan *broker.Message, 1)
	if err := h.SubscribeWithChannel("test.subjectwide", "q1", q1Ch); err != nil {
		t.Fatalf("SubscribeWithChannel q1: %v", err)
	}
	if err := h.SubscribeWithChannel("test.subjectwide", "q2", q2Ch); err != nil {
		t.Fatalf("SubscribeWithChannel q2: %v", err)
	}
	if err := h.SubscribeWithChannel("test.subjectwide.other", "q-other", otherCh); err != nil {
		t.Fatalf("SubscribeWithChannel other: %v", err)
	}

	if err := h.Publish("test.subjectwide", &broker.Message{Object: "stale"}); err != nil {
		t.Fatalf("Publish stale: %v", err)
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	if err := h.Unsubscribe("test.subjectwide"); err != nil {
		t.Fatalf("Unsubscribe: %v", err)
	}
	if !h.IsConnected() {
		t.Fatal("expected NATS connection to remain connected after Unsubscribe")
	}

	select {
	case msg := <-q1Ch:
		t.Fatalf("q1 delivered stale message after subject-wide Unsubscribe: %+v", msg)
	case <-time.After(50 * time.Millisecond):
	}
	select {
	case msg := <-q2Ch:
		t.Fatalf("q2 delivered stale message after subject-wide Unsubscribe: %+v", msg)
	case <-time.After(50 * time.Millisecond):
	}

	if err := h.Publish("test.subjectwide", &broker.Message{Object: "after"}); err != nil {
		t.Fatalf("Publish after: %v", err)
	}
	if err := h.Publish("test.subjectwide.other", &broker.Message{Object: "other"}); err != nil {
		t.Fatalf("Publish other: %v", err)
	}
	select {
	case msg := <-otherCh:
		if msg.Object != "other" {
			t.Fatalf("otherCh got %v, want other", msg.Object)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unrelated subject stopped receiving after subject-wide Unsubscribe")
	}
	select {
	case msg := <-q1Ch:
		t.Fatalf("q1 received a post-Unsubscribe message: %+v", msg)
	case msg := <-q2Ch:
		t.Fatalf("q2 received a post-Unsubscribe message: %+v", msg)
	default:
	}
}

func TestUnsubscribeDoesNotResurrectOnReconnect(t *testing.T) {
	srv := runServer(t, false)
	port := srv.Addr().(*net.TCPAddr).Port

	h, err := New(Options{
		URLS:           []string{srv.ClientURL()},
		ConnectionName: "test-unsub-reconnect",
		ReconnectWait:  20 * time.Millisecond,
		MaxReconnect:   -1,
	})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	defer h.CloseConnection()

	msgch := make(chan *broker.Message, 4)
	blockedCh := make(chan *broker.Message)
	if err := h.SubscribeWithChannel("test.reconn", "q", msgch); err != nil {
		t.Fatalf("SubscribeWithChannel: %v", err)
	}
	if err := h.SubscribeWithChannel("test.reconn.stale", "q", blockedCh); err != nil {
		t.Fatalf("SubscribeWithChannel stale: %v", err)
	}

	if err := h.Publish("test.reconn", &broker.Message{Object: "before"}); err != nil {
		t.Fatalf("Publish before: %v", err)
	}
	if err := h.Publish("test.reconn.stale", &broker.Message{Object: "stale"}); err != nil {
		t.Fatalf("Publish stale: %v", err)
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush: %v", err)
	}

	select {
	case <-msgch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pre-unsubscribe message")
	}
	time.Sleep(50 * time.Millisecond)

	if err := h.Unsubscribe("test.reconn"); err != nil {
		t.Fatalf("Unsubscribe test.reconn: %v", err)
	}
	if err := h.Unsubscribe("test.reconn.stale"); err != nil {
		t.Fatalf("Unsubscribe test.reconn.stale: %v", err)
	}

	// Record reconnect count before shutdown so the loop waits for an actual
	// reconnect rather than observing IsConnected() == true on the old socket.
	reconnectsBefore := h.(*Nats).nc.Stats().Reconnects

	// Shut down the first server and restart on the same port to trigger reconnect.
	srv.Shutdown()
	srv2, err := server.NewServer(&server.Options{
		Host:     "127.0.0.1",
		Port:     port,
		StoreDir: t.TempDir(),
		NoLog:    true,
		NoSigs:   true,
	})
	if err != nil {
		t.Fatalf("server.NewServer: %v", err)
	}
	srv2.Start()
	t.Cleanup(srv2.Shutdown)
	if !srv2.ReadyForConnections(5 * time.Second) {
		t.Fatal("restarted nats server not ready")
	}

	deadline := time.Now().Add(5 * time.Second)
	for h.(*Nats).nc.Stats().Reconnects <= reconnectsBefore || !h.IsConnected() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for NATS client reconnect (before=%d, after=%d, connected=%v)",
				reconnectsBefore, h.(*Nats).nc.Stats().Reconnects, h.IsConnected())
		}
		time.Sleep(15 * time.Millisecond)
	}

	if got := h.(*Nats).nc.NumSubscriptions(); got != 0 {
		t.Fatalf("NumSubscriptions after reconnect = %d, want 0", got)
	}

	if err := h.Publish("test.reconn", &broker.Message{Object: "after-reconnect"}); err != nil {
		t.Fatalf("Publish after reconnect: %v", err)
	}
	if err := h.Publish("test.reconn.stale", &broker.Message{Object: "after-reconnect-stale"}); err != nil {
		t.Fatalf("Publish stale after reconnect: %v", err)
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush after reconnect: %v", err)
	}

	select {
	case msg := <-msgch:
		t.Fatalf("resurrected delivery on msgch after reconnect: %+v", msg)
	case msg := <-blockedCh:
		t.Fatalf("stale/resurrected delivery on blockedCh after reconnect: %+v", msg)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestConcurrentUnsubscribeAndCloseConnection(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-concurrent-close"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}

	const subjectCount = 4
	channels := make([]chan *broker.Message, 0, subjectCount)
	for i := 0; i < subjectCount; i++ {
		subject := fmt.Sprintf("test.concurrent.close.%d", i)
		msgch := make(chan *broker.Message)
		channels = append(channels, msgch)
		if err := h.SubscribeWithChannel(subject, "q", msgch); err != nil {
			t.Fatalf("SubscribeWithChannel(%s): %v", subject, err)
		}
		if err := h.Publish(subject, &broker.Message{Object: "stale"}); err != nil {
			t.Fatalf("Publish(%s): %v", subject, err)
		}
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	start := make(chan struct{})
	unsubscribeDone := make(chan error, 1)
	closeDone := make(chan struct{})
	go func() {
		<-start
		var errs []error
		for i := 0; i < subjectCount; i++ {
			if err := h.Unsubscribe(fmt.Sprintf("test.concurrent.close.%d", i)); err != nil {
				errs = append(errs, err)
			}
		}
		unsubscribeDone <- errors.Join(errs...)
	}()
	go func() {
		<-start
		h.CloseConnection()
		close(closeDone)
	}()
	close(start)

	select {
	case err := <-unsubscribeDone:
		if err != nil {
			t.Fatalf("concurrent Unsubscribe: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Unsubscribe blocked behind CloseConnection")
	}
	select {
	case <-closeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("CloseConnection blocked behind Unsubscribe")
	}

	for i, msgch := range channels {
		select {
		case msg := <-msgch:
			t.Fatalf("subject %d delivered stale message after teardown: %+v", i, msg)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestConcurrentUnsubscribeWaitsForTeardown(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-concurrent-unsub"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	defer h.CloseConnection()

	msgch := make(chan *broker.Message)
	if err := h.SubscribeWithChannel("test.concurrent.unsub", "q", msgch); err != nil {
		t.Fatalf("SubscribeWithChannel: %v", err)
	}
	if err := h.Publish("test.concurrent.unsub", &broker.Message{Object: "stale"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := h.(*Nats).nc.Flush(); err != nil {
		t.Fatalf("nc.Flush: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	const callers = 4
	start := make(chan struct{})
	done := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() {
			<-start
			done <- h.Unsubscribe("test.concurrent.unsub")
		}()
	}
	close(start)

	for i := 0; i < callers; i++ {
		if err := <-done; err != nil {
			t.Fatalf("concurrent Unsubscribe error: %v", err)
		}
		select {
		case msg := <-msgch:
			t.Fatalf("unexpected stale delivery after concurrent Unsubscribe return: %+v", msg)
		default:
		}
	}

	select {
	case msg := <-msgch:
		t.Fatalf("unexpected delayed stale delivery after all concurrent Unsubscribe returns: %+v", msg)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSubscribeWithChannelAfterCloseReturnsError(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-sub-after-close"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	h.CloseConnection()

	msgch := make(chan *broker.Message, 1)
	if err := h.SubscribeWithChannel("test.after.close", "q", msgch); err == nil {
		t.Fatal("expected SubscribeWithChannel to fail after CloseConnection")
	}
}

func TestConcurrentSubscribeWithChannelAndCloseConnection(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-concurrent-sub-close"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	n := h.(*Nats)

	const count = 16
	subjects := make([]string, count)
	channels := make([]chan *broker.Message, count)
	start := make(chan struct{})
	var subscribers sync.WaitGroup
	for i := 0; i < count; i++ {
		subjects[i] = fmt.Sprintf("test.concurrent.subscribe.close.%d", i)
		channels[i] = make(chan *broker.Message)
		subscribers.Add(1)
		go func(subject string, msgch chan *broker.Message) {
			defer subscribers.Done()
			<-start
			_ = h.SubscribeWithChannel(subject, "q", msgch)
		}(subjects[i], channels[i])
	}

	publisherDone := make(chan struct{})
	var publisher sync.WaitGroup
	publisher.Add(1)
	go func() {
		defer publisher.Done()
		<-start
		for {
			select {
			case <-publisherDone:
				return
			default:
			}
			for _, subject := range subjects {
				_ = h.Publish(subject, &broker.Message{Object: "stale"})
			}
		}
	}()

	close(start)
	deadline := time.Now().Add(2 * time.Second)
	for n.nc.NumSubscriptions() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	h.CloseConnection()
	close(publisherDone)
	publisher.Wait()
	subscribers.Wait()

	for i, msgch := range channels {
		select {
		case msg := <-msgch:
			t.Fatalf("subject %d delivered stale message after CloseConnection: %+v", i, msg)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
