package nats

import (
	"testing"

	"github.com/meshery/meshkit/broker"
	nats "github.com/nats-io/nats.go"
)

// Nats must satisfy the broker.Handler interface, including Unsubscribe.
var _ broker.Handler = (*Nats)(nil)

func TestSubscriptionsAddTake(t *testing.T) {
	s := newSubscriptions()

	// take on an unknown subject returns nothing.
	if got := s.take("missing"); got != nil {
		t.Fatalf("take(missing) = %v, want nil", got)
	}

	// add records multiple subscriptions per subject; take returns and removes them.
	a, b := &nats.Subscription{}, &nats.Subscription{}
	s.add("subj", a, nil, nil)
	s.add("subj", b, nil, nil)
	if got := s.take("subj"); len(got) != 2 {
		t.Fatalf("take(subj) returned %d subscriptions, want 2", len(got))
	}
	// A second take is empty: the first take removed them.
	if got := s.take("subj"); got != nil {
		t.Fatalf("second take(subj) = %v, want nil", got)
	}

	// add is nil-safe for both a nil receiver and a nil subscription.
	var nilTracker *subscriptions
	nilTracker.add("x", a, nil, nil) // must not panic
	s.add("y", nil, nil, nil)
	if got := s.take("y"); len(got) != 0 {
		t.Fatalf("take(y) after adding a nil subscription = %v, want empty", got)
	}
}

func TestNatsUnsubscribeNilConnectionIsNoOp(t *testing.T) {
	// A nil handler and an uninitialized handler hold no subscriptions, so
	// Unsubscribe must be a no-op that returns nil rather than erroring.
	var nilHandler *Nats
	if err := nilHandler.Unsubscribe("subj"); err != nil {
		t.Fatalf("nil handler Unsubscribe = %v, want nil", err)
	}
	if err := (&Nats{}).Unsubscribe("subj"); err != nil {
		t.Fatalf("uninitialized handler Unsubscribe = %v, want nil", err)
	}
}

func TestSubscribeWithChannelNilTrackerReturnsError(t *testing.T) {
	srv := runServer(t, false)
	h, err := New(Options{URLS: []string{srv.ClientURL()}, ConnectionName: "test-nil-subs"})
	if err != nil {
		t.Fatalf("nats.New: %v", err)
	}
	defer h.CloseConnection()

	partial := &Nats{nc: h.(*Nats).nc}
	ch := make(chan *broker.Message, 1)
	if err := partial.SubscribeWithChannel("test.untracked", "q", ch); err == nil {
		t.Fatal("expected error when subscription tracker is nil")
	}
	if got := h.(*Nats).nc.NumSubscriptions(); got != 0 {
		t.Fatalf("NumSubscriptions = %d, want 0", got)
	}
}

func TestSubscriptionsTakeAll(t *testing.T) {
	s := newSubscriptions()
	s.add("a", &nats.Subscription{}, nil, nil)
	s.add("b", &nats.Subscription{}, nil, nil)

	all := s.takeAll()
	if len(all) != 2 {
		t.Fatalf("takeAll() returned %d subscriptions, want 2", len(all))
	}
	if got := s.takeAll(); len(got) != 0 {
		t.Fatalf("second takeAll() returned %d subscriptions, want 0", len(got))
	}
}
