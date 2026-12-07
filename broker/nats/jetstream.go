package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/meshery/meshkit/broker"
	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	defaultMaxAge     = 24 * time.Hour
	defaultMaxBytes   = 256 << 20
	defaultReplicas   = 1
	defaultDuplicates = 2 * time.Minute
	defaultAckWait    = 30 * time.Second
	defaultMaxDeliver = 10
	defaultDLQMaxAge  = 7 * 24 * time.Hour
	dlqPublishTimeout = 5 * time.Second
)

const (
	metadataAckWait    = "meshkit.ack_wait"
	metadataMaxDeliver = "meshkit.max_deliver"
	metadataDLQSubject = "meshkit.dlq_subject"
)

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
	config.Metadata = options.consumerSettings().withDefaults().metadata()
	return config
}

func (options JetStreamOptions) dlqStreamConfig() jetstream.StreamConfig {
	config := options.streamConfig()
	config.Name = options.StreamName + "_DLQ"
	config.Subjects = []string{options.DLQSubject}
	config.MaxAge = defaultDLQMaxAge
	config.Duplicates = min(config.Duplicates, config.MaxAge)
	config.Metadata = nil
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

func (settings consumerSettings) metadata() map[string]string {
	metadata := map[string]string{
		metadataAckWait:    settings.AckWait.String(),
		metadataMaxDeliver: strconv.Itoa(settings.MaxDeliver),
	}
	if settings.DLQSubject != "" {
		metadata[metadataDLQSubject] = settings.DLQSubject
	}
	return metadata
}

func consumerSettingsFromMetadata(metadata map[string]string) consumerSettings {
	var settings consumerSettings
	if ackWait, err := time.ParseDuration(metadata[metadataAckWait]); err == nil {
		settings.AckWait = ackWait
	}
	if maxDeliver, err := strconv.Atoi(metadata[metadataMaxDeliver]); err == nil {
		settings.MaxDeliver = maxDeliver
	}
	settings.DLQSubject = metadata[metadataDLQSubject]
	return settings.withDefaults()
}

func (options JetStreamOptions) consumerSettings() consumerSettings {
	return consumerSettings{
		AckWait:    options.AckWait,
		MaxDeliver: options.MaxDeliver,
		DLQSubject: options.DLQSubject,
	}
}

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
	if options.DLQSubject != "" {
		for _, subject := range config.Subjects {
			if subjectsCollide(options.DLQSubject, subject) {
				return ErrEnsureStream(fmt.Errorf("DLQSubject %q overlaps subject %q of stream %s", options.DLQSubject, subject, config.Name))
			}
		}
		if err := ensureStreamConfig(ctx, jetStreamClient, options.dlqStreamConfig()); err != nil {
			return err
		}
	}
	return ensureStreamConfig(ctx, jetStreamClient, config)
}

func subjectsCollide(first, second string) bool {
	firstTokens := strings.Split(first, ".")
	secondTokens := strings.Split(second, ".")
	for i := 0; i < len(firstTokens) && i < len(secondTokens); i++ {
		if firstTokens[i] == ">" || secondTokens[i] == ">" {
			return true
		}
		if firstTokens[i] != secondTokens[i] && firstTokens[i] != "*" && secondTokens[i] != "*" {
			return false
		}
	}
	return len(firstTokens) == len(secondTokens)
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

func ensureStreamConfig(ctx context.Context, jetStreamClient jetstream.JetStream, config jetstream.StreamConfig) error {
	if _, err := jetStreamClient.CreateOrUpdateStream(ctx, config); err != nil {
		if jetStreamMissing(err) {
			return ErrJetStreamUnavailable(err)
		}
		return ErrEnsureStream(fmt.Errorf("stream %s: %w", config.Name, err))
	}
	return nil
}

// Call PublishDurable only after EnsureStream succeeded: without a stream, a
// core subscriber on subject gets the message but never acks it, so it times out.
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

func jetStreamMissing(err error) bool {
	return errors.Is(err, nats.ErrNoResponders) ||
		errors.Is(err, jetstream.ErrStreamNotFound) ||
		errors.Is(err, jetstream.ErrNoStreamResponse) ||
		errors.Is(err, jetstream.ErrJetStreamNotEnabled) ||
		errors.Is(err, jetstream.ErrJetStreamNotEnabledForAccount)
}
