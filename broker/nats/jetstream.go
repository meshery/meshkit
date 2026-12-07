package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/meshery/meshkit/broker"
	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	defaultMaxAge     = 24 * time.Hour
	defaultMaxBytes   = 256 << 20 // 256 MiB
	defaultReplicas   = 1
	defaultDuplicates = 2 * time.Minute
	defaultAckWait    = 30 * time.Second
	defaultMaxDeliver = 10
	defaultDLQMaxAge  = 7 * 24 * time.Hour
	dlqPublishTimeout = 5 * time.Second
)

// JetStreamOptions configures the stream that EnsureStream creates and the
// consumers that SubscribeDurable creates on it. Zero values use the defaults above.
type JetStreamOptions struct {
	StreamName string
	Subjects   []string
	DLQSubject string // empty disables the DLQ
	MaxAge     time.Duration
	MaxBytes   int64
	Replicas   int
	Duplicates time.Duration
	AckWait    time.Duration
	MaxDeliver int
}

type consumerSettings struct {
	AckWait    time.Duration
	MaxDeliver int
	DLQSubject string
}

// consumerStore guards the consumer settings of each stream, keyed by stream
// name. Nats holds it by pointer so that DeepCopyInto copies the pointer and
// never the lock.
type consumerStore struct {
	mu       sync.RWMutex
	settings map[string]consumerSettings
}

func (options JetStreamOptions) streamConfig() jetstream.StreamConfig {
	config := jetstream.StreamConfig{
		Name:       options.StreamName,
		Subjects:   options.Subjects,
		Storage:    jetstream.FileStorage,
		Retention:  jetstream.LimitsPolicy,
		Discard:    jetstream.DiscardOld,
		MaxAge:     options.MaxAge,
		MaxBytes:   options.MaxBytes,
		Replicas:   options.Replicas,
		Duplicates: options.Duplicates,
	}
	if config.MaxAge == 0 {
		config.MaxAge = defaultMaxAge
	}
	if config.MaxBytes == 0 {
		config.MaxBytes = defaultMaxBytes
	}
	if config.Replicas == 0 {
		config.Replicas = defaultReplicas
	}
	if config.Duplicates == 0 {
		config.Duplicates = defaultDuplicates
	}
	if config.Duplicates > config.MaxAge {
		config.Duplicates = config.MaxAge
	}
	return config
}

func (options JetStreamOptions) dlqStreamConfig() jetstream.StreamConfig {
	config := options.streamConfig()
	config.Name = options.StreamName + "_DLQ"
	config.Subjects = []string{options.DLQSubject}
	config.MaxAge = defaultDLQMaxAge
	return config
}

func (settings consumerSettings) withDefaults() consumerSettings {
	if settings.AckWait == 0 {
		settings.AckWait = defaultAckWait
	}
	if settings.MaxDeliver == 0 {
		settings.MaxDeliver = defaultMaxDeliver
	}
	return settings
}

func (n *Nats) saveConsumerDefaults(streamName string, settings consumerSettings) {
	if n.consumer == nil {
		return
	}
	n.consumer.mu.Lock()
	defer n.consumer.mu.Unlock()
	if n.consumer.settings == nil {
		n.consumer.settings = make(map[string]consumerSettings)
	}
	n.consumer.settings[streamName] = settings
}

func (n *Nats) loadConsumerDefaults(streamName string) consumerSettings {
	if n.consumer == nil {
		return consumerSettings{}.withDefaults()
	}
	n.consumer.mu.RLock()
	defer n.consumer.mu.RUnlock()
	return n.consumer.settings[streamName].withDefaults()
}

func (options JetStreamOptions) consumerSettings() consumerSettings {
	return consumerSettings{
		AckWait:    options.AckWait,
		MaxDeliver: options.MaxDeliver,
		DLQSubject: options.DLQSubject,
	}
}

// EnsureStream creates or updates the stream, and the DLQ stream when
// DLQSubject is set. Safe to call from several services at startup.
func (n *Nats) EnsureStream(ctx context.Context, options JetStreamOptions) error {
	if n == nil || n.nc == nil {
		return ErrEnsureStream(fmt.Errorf("nats connection is not initialized"))
	}
	jetStreamClient, err := jetstream.New(n.nc)
	if err != nil {
		return ErrEnsureStream(err)
	}
	config := options.streamConfig()
	n.warnIfDuplicatesCapped(options, config)
	if err := ensureStreamConfig(ctx, jetStreamClient, config); err != nil {
		return err
	}
	if options.DLQSubject != "" {
		if err := ensureStreamConfig(ctx, jetStreamClient, options.dlqStreamConfig()); err != nil {
			return err
		}
	}
	n.saveConsumerDefaults(config.Name, options.consumerSettings())
	return nil
}

func (n *Nats) logWarnf(format string, args ...interface{}) {
	if n.log != nil {
		n.log.Warnf(format, args...)
		return
	}
	log.Printf(format, args...)
}

func (n *Nats) warnIfDuplicatesCapped(options JetStreamOptions, config jetstream.StreamConfig) {
	if options.Duplicates <= config.Duplicates {
		return
	}
	n.logWarnf("JetStream stream %s: Duplicates %v is longer than MaxAge %v, using %v",
		config.Name, options.Duplicates, config.MaxAge, config.Duplicates)
}

// The error names the stream so a failing DLQ stream is told apart from the main one.
func ensureStreamConfig(ctx context.Context, jetStreamClient jetstream.JetStream, config jetstream.StreamConfig) error {
	if _, err := jetStreamClient.CreateOrUpdateStream(ctx, config); err != nil {
		if jetStreamMissing(err) {
			return ErrJetStreamUnavailable(err)
		}
		return ErrEnsureStream(fmt.Errorf("stream %s: %w", config.Name, err))
	}
	return nil
}

// PublishDurable publishes message to the stream that captures subject and
// returns once the stream has stored it. A repeated idempotencyKey within the
// stream's Duplicates window is stored once. An empty key disables this.
// Call it only after EnsureStream succeeded: without a stream, a core
// subscriber on subject receives the message but never acks it, and the call
// times out with ErrPublishDurable.
func (n *Nats) PublishDurable(ctx context.Context, subject string, message *broker.Message, idempotencyKey string) error {
	if n == nil || n.nc == nil {
		return ErrPublishDurable(fmt.Errorf("nats connection is not initialized"))
	}
	data, err := json.Marshal(message)
	if err != nil {
		return ErrPublishDurable(err)
	}
	jetStreamClient, err := jetstream.New(n.nc)
	if err != nil {
		return ErrPublishDurable(err)
	}
	var publishOptions []jetstream.PublishOpt
	if idempotencyKey != "" {
		publishOptions = append(publishOptions, jetstream.WithMsgID(idempotencyKey))
	}
	_, err = jetStreamClient.Publish(ctx, subject, data, publishOptions...)
	if err != nil {
		if jetStreamMissing(err) {
			return ErrJetStreamUnavailable(err)
		}
		return ErrPublishDurable(err)
	}
	return nil
}

// SubscribeDurable delivers the messages of subject to handler through the
// durable consumer durableName, which must not be empty. Reusing durableName
// resumes after the last acked message. handler must call exactly one of Ack,
// Nak or Term on every message and must not panic.
func (n *Nats) SubscribeDurable(ctx context.Context, subject, durableName string, handler func(*broker.DurableMessage)) (broker.Subscription, error) {
	if n == nil || n.nc == nil {
		return nil, ErrSubscribeDurable(fmt.Errorf("nats connection is not initialized"))
	}
	if durableName == "" {
		return nil, ErrSubscribeDurable(fmt.Errorf("durable name is empty"))
	}
	consumer, settings, err := n.ensureDurableConsumer(ctx, subject, durableName)
	if err != nil {
		return nil, err
	}
	consumeContext, err := consumer.Consume(
		func(msg jetstream.Msg) {
			n.deliverDurable(msg, settings, handler)
		},
		// Without a handler nats.go drops these errors, for example a deleted consumer.
		jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
			n.logWarnf("durable consumer %s on %s: %v", durableName, subject, err)
		}),
	)
	if err != nil {
		return nil, ErrSubscribeDurable(err)
	}
	return &durableSubscription{consumeContext: consumeContext}, nil
}

func (n *Nats) ensureDurableConsumer(ctx context.Context, subject, durableName string) (jetstream.Consumer, consumerSettings, error) {
	jetStreamClient, err := jetstream.New(n.nc)
	if err != nil {
		return nil, consumerSettings{}, ErrSubscribeDurable(err)
	}
	streamName, err := jetStreamClient.StreamNameBySubject(ctx, subject)
	if err != nil {
		if jetStreamMissing(err) {
			return nil, consumerSettings{}, ErrJetStreamUnavailable(err)
		}
		return nil, consumerSettings{}, ErrSubscribeDurable(err)
	}
	settings := n.loadConsumerDefaults(streamName)
	consumer, err := jetStreamClient.CreateOrUpdateConsumer(ctx, streamName, settings.consumerConfig(subject, durableName))
	if err != nil {
		return nil, consumerSettings{}, ErrSubscribeDurable(err)
	}
	return consumer, settings, nil
}

func (settings consumerSettings) consumerConfig(subject, durableName string) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       durableName,
		FilterSubject: subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		// Applies only when the consumer is created: an existing durable resumes
		// from its ack floor. Older messages are covered by the full resync.
		DeliverPolicy: jetstream.DeliverNewPolicy,
		AckWait:       settings.AckWait,
		MaxDeliver:    settings.MaxDeliver,
	}
}

// A payload that does not decode goes to the DLQ on its first delivery: a
// redelivery would fail the same way.
func (n *Nats) deliverDurable(msg jetstream.Msg, settings consumerSettings, handler func(*broker.DurableMessage)) {
	var message broker.Message
	if err := json.Unmarshal(msg.Data(), &message); err != nil {
		n.logWarnf("failed to decode durable message on %s: %v", msg.Subject(), err)
		_ = n.deadLetter(msg, settings, "invalid message payload")
		return
	}
	handler(&broker.DurableMessage{
		Message: &message,
		Ack:     msg.Ack,
		Nak: func(delay time.Duration) error {
			if isLastDelivery(msg, settings.MaxDeliver) {
				return n.deadLetter(msg, settings, "max deliveries reached")
			}
			return msg.NakWithDelay(delay)
		},
		Term: func(reason string) error {
			return n.deadLetter(msg, settings, reason)
		},
	})
}

// A Nak on the last delivery is final: the server will not redeliver it.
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

func (n *Nats) deadLetter(msg jetstream.Msg, settings consumerSettings, reason string) error {
	if settings.DLQSubject != "" {
		if err := n.publishDeadLetter(msg, settings.DLQSubject); err != nil {
			n.logWarnf("failed to move message on %s to DLQ %s: %v", msg.Subject(), settings.DLQSubject, err)
		} else {
			n.logWarnf("moved message on %s to DLQ %s: %s", msg.Subject(), settings.DLQSubject, reason)
		}
	}
	return msg.TermWithReason(reason)
}

func (n *Nats) publishDeadLetter(msg jetstream.Msg, dlqSubject string) error {
	metadata, err := msg.Metadata()
	if err != nil {
		return err
	}
	jetStreamClient, err := jetstream.New(n.nc)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), dlqPublishTimeout)
	defer cancel()
	messageID := fmt.Sprintf("%s-%d", metadata.Stream, metadata.Sequence.Stream)
	_, err = jetStreamClient.Publish(ctx, dlqSubject, msg.Data(), jetstream.WithMsgID(messageID))
	return err
}

type durableSubscription struct {
	consumeContext jetstream.ConsumeContext
}

func (subscription *durableSubscription) Unsubscribe() error {
	subscription.consumeContext.Stop()
	return nil
}

func (subscription *durableSubscription) Drain() error {
	subscription.consumeContext.Drain()
	return nil
}

func jetStreamMissing(err error) bool {
	return errors.Is(err, nats.ErrNoResponders) ||
		errors.Is(err, jetstream.ErrStreamNotFound) ||
		errors.Is(err, jetstream.ErrNoStreamResponse) ||
		errors.Is(err, jetstream.ErrJetStreamNotEnabled) ||
		errors.Is(err, jetstream.ErrJetStreamNotEnabledForAccount)
}
