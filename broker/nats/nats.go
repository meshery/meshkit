package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/meshery/meshkit/broker"
	"github.com/meshery/meshkit/logger"
	nats "github.com/nats-io/nats.go"
)

var (
	NewEmptyConnection = &Nats{}
)

type Options struct {
	URLS           []string
	ConnectionName string
	Username       string
	Password       string
	// Token authenticates to a NATS server configured with
	// `authorization { token: ... }`. Leave empty for an unauthenticated server.
	Token         string
	ReconnectWait time.Duration
	MaxReconnect  int
	Logger        logger.Handler
	// RetryOnFailedConnect keeps (re)connecting in the background when the
	// initial connection fails, instead of returning an error. Combined with a
	// negative MaxReconnect (infinite), this makes the handler self-healing: it
	// connects as soon as the broker becomes reachable and reconnects if the
	// broker (or a port-forward in front of it) drops — no restart needed.
	RetryOnFailedConnect bool
}

type subscriptionState struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

type subscription struct {
	sub    *nats.Subscription
	cancel context.CancelFunc
	state  *subscriptionState
}

// close marks the subscription closed, cancels its callbacks, unsubscribes the
// NATS handle, and waits for any in-flight callback to finish before returning.
func (s *subscription) close() error {
	if s == nil {
		return nil
	}
	if s.state != nil {
		s.state.mu.Lock()
		s.state.closed = true
		if s.cancel != nil {
			s.cancel()
		}
		s.state.mu.Unlock()
	} else if s.cancel != nil {
		s.cancel()
	}

	var err error
	if s.sub != nil {
		// An already-unsubscribed subscription (e.g. via AutoUnsubscribe on the
		// blocking Subscribe, or a concurrent Unsubscribe) reports
		// ErrBadSubscription; ignore it so teardown stays idempotent.
		if uerr := s.sub.Unsubscribe(); uerr != nil && !errors.Is(uerr, nats.ErrBadSubscription) {
			err = uerr
		}
	}
	if s.state != nil {
		s.state.wg.Wait()
	}
	return err
}

// subscriptions tracks the live NATS subscriptions and their callback state
// per subject so Unsubscribe and CloseConnection can tear them down. It is held
// behind a pointer on Nats so the shallow DeepCopyInto copy shares it (and does
// not copy the mutex by value).
type subscriptions struct {
	mu sync.Mutex
	// teardown serializes Unsubscribe and CloseConnection so concurrent
	// callers wait for any in-flight teardown to finish.
	teardown  sync.Mutex
	items     map[string][]subscription
	durables  []*durableSubscription
	closeDone chan struct{}
}

func newSubscriptions() *subscriptions {
	return &subscriptions{
		items:     make(map[string][]subscription),
		closeDone: make(chan struct{}),
	}
}

// addDurable records an active durable subscription so CloseConnection can stop
// and drain it before closing the underlying NATS connection.
func (s *subscriptions) addDurable(sub *durableSubscription) {
	if s == nil || sub == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.durables = append(s.durables, sub)
}

// removeDurable unregisters a durable subscription after it has stopped and
// its in-flight handlers have returned.
func (s *subscriptions) removeDurable(sub *durableSubscription) {
	if s == nil || sub == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.durables {
		if existing == sub {
			copy(s.durables[i:], s.durables[i+1:])
			s.durables[len(s.durables)-1] = nil
			s.durables = s.durables[:len(s.durables)-1]
			return
		}
	}
}

// snapshotDurables returns a copy of all tracked durable subscriptions without
// removing them, so concurrent CloseConnection calls still join any durable
// whose stopAndWait is already in progress.
func (s *subscriptions) snapshotDurables() []*durableSubscription {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.durables) == 0 {
		return nil
	}
	out := make([]*durableSubscription, len(s.durables))
	copy(out, s.durables)
	return out
}

// add records a subscription for a subject and reports whether it was tracked.
func (s *subscriptions) add(subject string, sub *nats.Subscription, cancel context.CancelFunc, state *subscriptionState) bool {
	if s == nil || sub == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = make(map[string][]subscription)
	}
	s.items[subject] = append(s.items[subject], subscription{sub: sub, cancel: cancel, state: state})
	return true
}

// take removes and returns all subscriptions recorded for a subject.
func (s *subscriptions) take(subject string) []subscription {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	subs := s.items[subject]
	delete(s.items, subject)
	return subs
}

// takeAll removes and returns all tracked subscriptions across every subject.
func (s *subscriptions) takeAll() []subscription {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []subscription
	for _, list := range s.items {
		all = append(all, list...)
	}
	s.items = make(map[string][]subscription)
	return all
}

// Nats will implement Nats subscribe and publish functionality
type Nats struct {
	nc      *nats.Conn
	wg      *sync.WaitGroup
	closeMu *sync.Mutex
	closed  *atomic.Bool
	ctx     context.Context
	cancel  context.CancelFunc
	log     logger.Handler
	subs    *subscriptions
}

// New - constructor
func New(opts Options) (broker.Handler, error) {
	nc, err := nats.Connect(strings.Join(opts.URLS, ","),
		nats.Name(opts.ConnectionName),
		nats.ReconnectWait(opts.ReconnectWait),
		nats.MaxReconnects(opts.MaxReconnect),
		nats.RetryOnFailedConnect(opts.RetryOnFailedConnect),
		nats.UserInfo(opts.Username, opts.Password),
		nats.Token(opts.Token),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if opts.Logger != nil {
				opts.Logger.Error(err)
			} else {
				log.Printf("client disconnected: %v", err)
			}
		}),
		nats.ReconnectHandler(func(_ *nats.Conn) {
			if opts.Logger != nil {
				opts.Logger.Info("client reconnected")
			} else {
				log.Printf("client reconnected")
			}
		}),
		nats.ClosedHandler(func(_ *nats.Conn) {
			if opts.Logger != nil {
				opts.Logger.Info("client closed")
			} else {
				log.Printf("client closed")
			}
		}),
		nats.DiscoveredServersHandler(func(nc *nats.Conn) {
			msg := fmt.Sprintf("Known servers: %v", nc.Servers())
			if opts.Logger != nil {
				opts.Logger.Info(msg)
			} else {
				log.Printf("%s", msg)
			}
			msg2 := fmt.Sprintf("Discovered servers: %v", nc.DiscoveredServers())
			if opts.Logger != nil {
				opts.Logger.Info(msg2)
			} else {
				log.Printf("%s", msg2)
			}
		}),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if opts.Logger != nil {
				opts.Logger.Error(err)
			} else {
				log.Printf("Error: %v", err)
			}
		}),
	)
	if err != nil {
		return nil, ErrConnect(err)
	}
	ctx, cancel := context.WithCancel(context.Background())

	// Use provided logger or create a default one
	lg := opts.Logger
	if lg == nil {
		var lerr error
		lg, lerr = logger.New("nats-handler", logger.Options{
			Format:   logger.TerminalLogFormat,
			LogLevel: 4, // Info
		})
		if lerr != nil {
			// fallback to nil; we'll use std log where necessary
			lg = nil
		}
	}

	return &Nats{
		nc:      nc,
		wg:      &sync.WaitGroup{},
		closeMu: &sync.Mutex{},
		closed:  &atomic.Bool{},
		ctx:     ctx,
		cancel:  cancel,
		log:     lg,
		subs:    newSubscriptions(),
	}, nil
}

func (n *Nats) ConnectedEndpoints() (endpoints []string) {
	if n == nil || n.nc == nil {
		return
	}
	for _, server := range n.nc.Servers() {
		endpoints = append(endpoints, strings.TrimPrefix(server, "nats://"))
	}
	return
}

func (n *Nats) Info() string {
	if n == nil || n.nc == nil {
		return broker.NotConnected
	}
	return n.nc.Opts.Name
}

// IsConnected reports whether the underlying NATS connection is currently live
// (established and not closed/reconnecting). Unlike ConnectedEndpoints (which
// reports the known server pool), this reflects the real-time connection state.
func (n *Nats) IsConnected() bool {
	return n != nil && n.nc != nil && n.nc.IsConnected()
}

func (n *Nats) CloseConnection() {
	if n == nil {
		return
	}
	var first bool
	var ordinary []subscription
	var durables []*durableSubscription
	var closeDone chan struct{}
	if n.subs != nil {
		// Match SubscribeWithChannel's lock order: subs.teardown before closeMu.
		n.subs.teardown.Lock()
		closeDone = n.subs.closeDone
	}
	if n.closeMu != nil && n.closed != nil {
		n.closeMu.Lock()
		if !n.closed.Load() {
			first = true
			n.closed.Store(true)
			if n.subs != nil {
				ordinary = n.subs.takeAll()
				durables = n.subs.snapshotDurables()
			}
		}
		n.closeMu.Unlock()
	}
	for _, entry := range ordinary {
		_ = entry.close()
	}
	if n.subs != nil {
		n.subs.teardown.Unlock()
	}
	// Neither subs.teardown nor closeMu is held while waiting for durable
	// handlers, so an in-flight handler may call SubscribeDurable,
	// SubscribeWithChannel, or PublishWithChannel without deadlocking.
	if n.closeMu != nil && n.closed != nil {
		if !first {
			if closeDone != nil {
				<-closeDone
			}
			return
		}
		// Cancel blocking operations (e.g. Subscribe waiting on n.ctx.Done())
		// before waiting on durable handlers, while keeping n.nc open until
		// handlers and publishers finish so acks and DLQ publishes can complete.
		if n.cancel != nil {
			n.cancel()
		}
		for _, durable := range durables {
			_ = durable.Unsubscribe()
		}
		if n.wg != nil {
			n.wg.Wait()
		}
		if n.nc != nil {
			n.nc.Close()
		}
		if closeDone != nil {
			close(closeDone)
		}
		return
	}
	// Cancel background go routines first
	if n.cancel != nil {
		n.cancel()
	}
	if n.wg != nil {
		n.wg.Wait()
	}
}

// Publish - to publish messages (uses JSON encoding)
func (n *Nats) Publish(subject string, message *broker.Message) error {
	if n == nil || n.nc == nil {
		return ErrPublish(fmt.Errorf("nats connection is not initialized"))
	}

	data, err := json.Marshal(message)
	if err != nil {
		if n.log != nil {
			n.log.Error(err)
		} else {
			log.Printf("failed to marshal message: %v", err)
		}
		return ErrPublish(err)
	}

	if err := n.nc.Publish(subject, data); err != nil {
		if n.log != nil {
			n.log.Error(err)
		} else {
			log.Printf("failed to publish: %v", err)
		}
		return ErrPublish(err)
	}
	return nil
}

// PublishWithChannel - publishes all messages from channel
func (n *Nats) PublishWithChannel(subject string, msgch chan *broker.Message) error {
	if n == nil || n.nc == nil {
		return ErrPublish(fmt.Errorf("nats connection is not initialized"))
	}
	if n.wg == nil {
		return ErrPublish(fmt.Errorf("nats waitgroup is not initialized"))
	}
	var ctxDone <-chan struct{}
	if n.ctx != nil {
		ctxDone = n.ctx.Done()
	}
	if n.closeMu == nil || n.closed == nil {
		return ErrPublish(fmt.Errorf("nats close state is not initialized"))
	}
	n.closeMu.Lock()
	if n.closed.Load() {
		n.closeMu.Unlock()
		return ErrPublish(fmt.Errorf("nats connection is closed"))
	}
	n.wg.Add(1)
	n.closeMu.Unlock()
	go func() {
		defer n.wg.Done()
		for {
			if n.ctx != nil && n.ctx.Err() != nil {
				return
			}
			select {
			case <-ctxDone:
				return
			case msg, ok := <-msgch:
				if !ok {
					return
				}
				if n.ctx != nil && n.ctx.Err() != nil {
					return
				}
				if err := n.Publish(subject, msg); err != nil {
					if n.log != nil {
						n.log.Error(err)
					} else {
						log.Printf("failed to publish message: %v", err)
					}
				}
			}
		}
	}()
	return nil
}

// Subscribe - for subscribing messages (blocking)
func (n *Nats) Subscribe(subject, queue string, message []byte) error {
	if n == nil || n.nc == nil {
		return ErrQueueSubscribe(fmt.Errorf("nats connection is not initialized"))
	}

	done := make(chan struct{})
	var once sync.Once
	var payload []byte
	sub, err := n.nc.QueueSubscribe(subject, queue, func(msg *nats.Msg) {
		once.Do(func() {
			payload = append([]byte(nil), msg.Data...)
			close(done)
		})
	})
	if err != nil {
		if n.log != nil {
			n.log.Error(err)
		} else {
			log.Printf("queue subscribe error: %v", err)
		}
		return ErrQueueSubscribe(err)
	}
	_ = sub.AutoUnsubscribe(1)
	defer func() {
		_ = sub.Unsubscribe()
	}()
	if n.ctx != nil {
		select {
		case <-done:
		case <-n.ctx.Done():
			return ErrQueueSubscribe(n.ctx.Err())
		}
	} else {
		<-done
	}
	copied := copy(message, payload)
	if copied < len(payload) {
		if n.log != nil {
			n.log.Info(fmt.Sprintf("warning: message truncated in Subscribe. buffer size: %d, message size: %d", len(message), len(payload)))
		} else {
			log.Printf("warning: message truncated in Subscribe. buffer size: %d, message size: %d", len(message), len(payload))
		}
	}
	return nil
}

// SubscribeWithChannel - for subscribing and forwarding to channel (decodes JSON)
func (n *Nats) SubscribeWithChannel(subject, queue string, msgch chan *broker.Message) error {
	if n == nil || n.nc == nil {
		return ErrQueueSubscribe(fmt.Errorf("nats connection is not initialized"))
	}
	if n.subs == nil {
		return ErrQueueSubscribe(fmt.Errorf("nats subscription tracker is not initialized"))
	}
	n.subs.teardown.Lock()
	defer n.subs.teardown.Unlock()

	if n.closeMu != nil && n.closed != nil {
		n.closeMu.Lock()
		closed := n.closed.Load()
		n.closeMu.Unlock()
		if closed {
			return ErrQueueSubscribe(fmt.Errorf("nats connection is closed"))
		}
	}
	parentCtx := n.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	subCtx, subCancel := context.WithCancel(parentCtx)
	state := &subscriptionState{}

	sub, err := n.nc.QueueSubscribe(subject, queue, func(msg *nats.Msg) {
		var parsed broker.Message
		if err := json.Unmarshal(msg.Data, &parsed); err != nil {
			if n.log != nil {
				n.log.Error(err)
			} else {
				log.Printf("failed to decode message: %v", err)
			}
			return
		}
		state.mu.Lock()
		if state.closed || subCtx.Err() != nil {
			state.mu.Unlock()
			return
		}
		state.wg.Add(1)
		state.mu.Unlock()
		defer state.wg.Done()

		select {
		case msgch <- &parsed:
		case <-subCtx.Done():
			return
		}
	})
	if err != nil {
		if n.log != nil {
			n.log.Error(err)
		} else {
			log.Printf("queue subscribe error: %v", err)
		}
		subCancel()
		return ErrQueueSubscribe(err)
	}
	entry := subscription{sub: sub, cancel: subCancel, state: state}
	if n.closed != nil && n.closed.Load() {
		_ = entry.close()
		return ErrQueueSubscribe(fmt.Errorf("nats connection is closed"))
	}
	if !n.subs.add(subject, sub, subCancel, state) {
		_ = entry.close()
		return ErrQueueSubscribe(fmt.Errorf("failed to track nats subscription"))
	}
	return nil
}

// Unsubscribe tears down every subscription previously created for the subject
// and removes them from tracking. A nil/uninitialized connection has no
// subscriptions, so it is a no-op; it is also safe to call more than once.
func (n *Nats) Unsubscribe(subject string) error {
	if n == nil || n.nc == nil {
		return nil
	}
	if n.subs != nil {
		n.subs.teardown.Lock()
		defer n.subs.teardown.Unlock()
	}

	subs := n.subs.take(subject)
	var errs []error
	for i := range subs {
		if err := subs[i].close(); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		err := ErrUnsubscribe(errors.Join(errs...))
		if n.log != nil {
			n.log.Error(err)
		} else {
			log.Printf("unsubscribe error: %v", err)
		}
		return err
	}
	return nil
}

func (in *Nats) DeepCopyInto(out broker.Handler) {
	if in == nil || out == nil {
		return
	}
	dst, ok := out.(*Nats)
	if !ok || dst == nil {
		return
	}
	dst.nc = in.nc
	dst.ctx = in.ctx
	dst.cancel = in.cancel
	dst.log = in.log
	dst.subs = in.subs
	dst.wg = in.wg
	dst.closeMu = in.closeMu
	dst.closed = in.closed
}

func (in *Nats) DeepCopy() *Nats {
	if in == nil {
		return nil
	}
	out := new(Nats)
	in.DeepCopyInto(out)
	return out
}

func (in *Nats) DeepCopyObject() broker.Handler {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *Nats) IsEmpty() bool {
	if in == nil {
		return true
	}
	return in.nc == nil && in.wg == nil && in.ctx == nil && in.cancel == nil
}
