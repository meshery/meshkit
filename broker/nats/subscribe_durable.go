package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/meshery/meshkit/broker"
	"github.com/nats-io/nats.go/jetstream"
)

func (n *Nats) SubscribeDurable(ctx context.Context, subject, durableName string, handler func(*broker.DurableMessage)) (broker.Subscription, error) {
	if n == nil || n.nc == nil {
		return nil, ErrSubscribeDurable(fmt.Errorf("nats connection is not initialized"))
	}
	if durableName == "" {
		return nil, ErrSubscribeDurable(fmt.Errorf("durable name is empty"))
	}
	if handler == nil {
		return nil, ErrSubscribeDurable(fmt.Errorf("handler is nil"))
	}
	if n.isClosed() {
		return nil, ErrSubscribeDurable(fmt.Errorf("nats connection is closed"))
	}
	jetStreamClient, err := jetstream.New(n.nc)
	if err != nil {
		return nil, ErrSubscribeDurable(err)
	}
	streamName, settings, err := streamSettings(ctx, jetStreamClient, subject)
	if err != nil {
		return nil, err
	}
	subscription := &durableSubscription{
		natsHandler:     n,
		jetStreamClient: jetStreamClient,
		streamName:      streamName,
		subject:         subject,
		durableName:     durableName,
		settings:        settings,
		handler:         handler,
	}
	consumer, err := subscription.ensureConsumer(ctx, subscription.consumerConfig())
	if err != nil {
		return nil, err
	}
	return n.attachConsumer(subscription, consumer)
}

// attachConsumer holds closeMu across the closed check, Consume, and
// registration so CloseConnection cannot mark the connection closed or close
// n.nc in between. It intentionally never deletes the durable on failure:
// CreateConsumer in nats.go succeeds without ErrConsumerExists when a matching
// consumer already exists, and another subscriber may share or reuse it.
func (n *Nats) attachConsumer(subscription *durableSubscription, consumer jetstream.Consumer) (broker.Subscription, error) {
	if n.closeMu != nil {
		n.closeMu.Lock()
	}
	if n.closed != nil && n.closed.Load() {
		if n.closeMu != nil {
			n.closeMu.Unlock()
		}
		return nil, ErrSubscribeDurable(fmt.Errorf("nats connection is closed"))
	}
	var err error
	subscription.consumeContext, err = consumer.Consume(subscription.deliver,
		jetstream.ConsumeErrHandler(subscription.onConsumeError))
	if err != nil {
		if n.closeMu != nil {
			n.closeMu.Unlock()
		}
		return nil, ErrSubscribeDurable(err)
	}
	if !n.registerDurable(subscription) {
		if n.closeMu != nil {
			n.closeMu.Unlock()
		}
		_ = subscription.Unsubscribe()
		return nil, ErrSubscribeDurable(fmt.Errorf("nats connection is closed"))
	}
	if n.closeMu != nil {
		n.closeMu.Unlock()
	}
	return subscription, nil
}

func (n *Nats) isClosed() bool {
	if n == nil || n.closed == nil {
		return false
	}
	if n.closeMu != nil {
		n.closeMu.Lock()
		defer n.closeMu.Unlock()
	}
	return n.closed.Load()
}

func (n *Nats) registerDurable(sub *durableSubscription) bool {
	// The caller must hold n.closeMu so Consume and registration are atomic
	// with respect to CloseConnection.
	if n.closed != nil && n.closed.Load() {
		return false
	}
	if n.subs != nil {
		n.subs.addDurable(sub)
	}
	return true
}

func streamSettings(ctx context.Context, jetStreamClient jetstream.JetStream, subject string) (string, consumerSettings, error) {
	streamName, err := jetStreamClient.StreamNameBySubject(ctx, subject)
	if err != nil {
		return "", consumerSettings{}, subscribeError(err)
	}
	stream, err := jetStreamClient.Stream(ctx, streamName)
	if err != nil {
		return "", consumerSettings{}, subscribeError(err)
	}
	return streamName, consumerSettingsFromMetadata(stream.CachedInfo().Config.Metadata), nil
}

func subscribeError(err error) error {
	if jetStreamMissing(err) {
		return ErrJetStreamUnavailable(err)
	}
	return ErrSubscribeDurable(err)
}

type durableSubscription struct {
	natsHandler     *Nats
	jetStreamClient jetstream.JetStream
	streamName      string
	subject         string
	durableName     string
	settings        consumerSettings
	handler         func(*broker.DurableMessage)
	consumeContext  jetstream.ConsumeContext
	stopOnce        sync.Once
	handlers        sync.WaitGroup
}

func (subscription *durableSubscription) consumerConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       subscription.durableName,
		FilterSubject: subscription.subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		// Only applies on creation: an existing durable resumes from its ack floor.
		DeliverPolicy: jetstream.DeliverNewPolicy,
		AckWait:       subscription.settings.AckWait,
		MaxDeliver:    subscription.settings.MaxDeliver,
	}
}

// Not CreateOrUpdateConsumer: it would silently move a consumer to another subject.
func (subscription *durableSubscription) ensureConsumer(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	consumer, err := subscription.jetStreamClient.CreateConsumer(ctx, subscription.streamName, config)
	if errors.Is(err, jetstream.ErrConsumerExists) {
		return subscription.updateConsumer(ctx, config)
	}
	if err != nil {
		return nil, ErrSubscribeDurable(err)
	}
	return consumer, nil
}

// The server refuses to change the deliver policy of an existing consumer.
func (subscription *durableSubscription) updateConsumer(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	existing, err := subscription.jetStreamClient.Consumer(ctx, subscription.streamName, subscription.durableName)
	if err != nil {
		return nil, ErrSubscribeDurable(err)
	}
	current := existing.CachedInfo().Config
	if current.FilterSubject != config.FilterSubject {
		return nil, ErrSubscribeDurable(fmt.Errorf("consumer %s already filters %s, not %s",
			subscription.durableName, current.FilterSubject, config.FilterSubject))
	}
	config.DeliverPolicy = current.DeliverPolicy
	config.OptStartSeq = current.OptStartSeq
	config.OptStartTime = current.OptStartTime
	consumer, err := subscription.jetStreamClient.UpdateConsumer(ctx, subscription.streamName, config)
	if err != nil {
		return nil, ErrSubscribeDurable(err)
	}
	return consumer, nil
}

func (subscription *durableSubscription) onConsumeError(_ jetstream.ConsumeContext, err error) {
	if errors.Is(err, jetstream.ErrConsumerDeleted) {
		subscription.natsHandler.logWarnf("durable consumer %s on %s was deleted, delivery stopped until SubscribeDurable is called again",
			subscription.durableName, subscription.subject)
		// Wait for any in-flight handler and unregister so a naturally stopped
		// subscription does not remain retained in n.subs.durables until close.
		if subscription.natsHandler != nil && subscription.natsHandler.subs != nil {
			go func() {
				subscription.handlers.Wait()
				// Serialize with attachConsumer (which holds closeMu across Consume
				// and registerDurable) so removal cannot run before addDurable.
				if mu := subscription.natsHandler.closeMu; mu != nil {
					mu.Lock()
					defer mu.Unlock()
				}
				subscription.natsHandler.subs.removeDurable(subscription)
			}()
		}
		return
	}
	subscription.natsHandler.logWarnf("durable consumer %s on %s: %v", subscription.durableName, subscription.subject, err)
}

func (subscription *durableSubscription) deliver(msg jetstream.Msg) {
	subscription.handlers.Add(1)
	defer subscription.handlers.Done()
	var message broker.Message
	if err := json.Unmarshal(msg.Data(), &message); err != nil {
		subscription.natsHandler.logWarnf("failed to decode durable message on %s: %v", msg.Subject(), err)
		// If dead-lettering fails, leave the message unacked so JetStream
		// redelivers it after AckWait. That redelivery guarantee only holds
		// below MaxDeliver: JetStream does not redeliver past MaxDeliver, so
		// the message stays preserved (unterminated) in the primary stream for
		// replay/manual recovery after DLQ recovery instead of being lost or
		// silently destroyed.
		if dlErr := subscription.deadLetter(msg, "invalid message payload"); dlErr != nil {
			subscription.natsHandler.logWarnf("leaving invalid message on %s unacked after dead-letter failure: %v", msg.Subject(), dlErr)
		}
		return
	}
	var answered atomic.Bool
	durableMessage := &broker.DurableMessage{
		Message: &message,
		Ack: func() error {
			answered.Store(true)
			return msg.Ack()
		},
		Nak: func(delay time.Duration) error {
			answered.Store(true)
			if isLastDelivery(msg, subscription.settings.MaxDeliver) {
				return subscription.deadLetter(msg, "max deliveries reached")
			}
			return msg.NakWithDelay(delay)
		},
		Term: func(reason string) error {
			answered.Store(true)
			return subscription.deadLetter(msg, reason)
		},
	}
	// nats.go does not recover, so a handler panic would crash the process.
	// The wrapped Nak dead-letters the message on its last delivery.
	defer func() {
		if recovered := recover(); recovered != nil {
			subscription.natsHandler.logWarnf("durable handler panicked on %s: %v\n%s", msg.Subject(), recovered, debug.Stack())
			if !answered.Load() {
				_ = durableMessage.Nak(0)
			}
		}
	}()
	subscription.handler(durableMessage)
}

func isLastDelivery(msg jetstream.Msg, maxDeliver int) bool {
	if maxDeliver <= 0 {
		return false
	}
	metadata, err := msg.Metadata()
	if err != nil {
		return false
	}
	return metadata.NumDelivered >= uint64(maxDeliver)
}

func (subscription *durableSubscription) deadLetter(msg jetstream.Msg, reason string) error {
	dlqSubject := subscription.settings.DLQSubject
	if dlqSubject != "" {
		if err := subscription.publishDeadLetter(msg); err != nil {
			subscription.natsHandler.logWarnf("failed to move message on %s to DLQ %s: %v", msg.Subject(), dlqSubject, err)
			// Do not terminate the message when DLQ publish failed; returning the
			// error leaves it unacked in the primary stream. JetStream does not
			// redeliver past MaxDeliver, so the message stays preserved in the
			// primary stream for replay/manual recovery after DLQ recovery rather
			// than being silently destroyed.
			return fmt.Errorf("failed to move message on %s to DLQ %s: %w", msg.Subject(), dlqSubject, err)
		}
		subscription.natsHandler.logWarnf("moved message on %s to DLQ %s: %s", msg.Subject(), dlqSubject, reason)
	}
	return msg.TermWithReason(reason)
}

func (subscription *durableSubscription) publishDeadLetter(msg jetstream.Msg) error {
	metadata, err := msg.Metadata()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), dlqPublishTimeout)
	defer cancel()
	messageID := fmt.Sprintf("%s-%d", metadata.Stream, metadata.Sequence.Stream)
	_, err = subscription.jetStreamClient.Publish(ctx, subscription.settings.DLQSubject, msg.Data(), jetstream.WithMsgID(messageID))
	return err
}

func (subscription *durableSubscription) Unsubscribe() error {
	return subscription.stopAndWait(subscription.consumeContext.Stop)
}

func (subscription *durableSubscription) Drain() error {
	return subscription.stopAndWait(subscription.consumeContext.Drain)
}

// Closed must be taken before stop: afterwards it can return an already closed
// channel while a handler call is still running. The Once makes a later caller
// wait for the first one instead of calling Closed again. handlers covers the
// case Closed cannot: CloseConnection invalidating the subscription first.
func (subscription *durableSubscription) stopAndWait(stop func()) error {
	subscription.stopOnce.Do(func() {
		closed := subscription.consumeContext.Closed()
		stop()
		<-closed
		subscription.handlers.Wait()
		// Keep the durable tracked until both waits finish so a concurrent
		// CloseConnection joins this stop before closing n.nc.
		if subscription.natsHandler != nil && subscription.natsHandler.subs != nil {
			subscription.natsHandler.subs.removeDurable(subscription)
		}
	})
	return nil
}
