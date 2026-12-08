package nats

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/meshery/meshkit/broker"
	"github.com/meshery/meshkit/errors"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
)

// newTestHandler connects a Nats handler to a fresh embedded server.
func newTestHandler(t *testing.T, enableJetStream bool) *Nats {
	t.Helper()
	natsServer := runServer(t, enableJetStream)
	handler, err := New(Options{URLS: []string{natsServer.ClientURL()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(handler.CloseConnection)
	return handler.(*Nats)
}

var testStream = JetStreamOptions{
	StreamName: "TEST_EVENTS",
	Subjects:   []string{"test.events"},
}

func TestEnsureStreamIsIdempotent(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	for call := 1; call <= 2; call++ {
		if err := natsHandler.EnsureStream(context.Background(), testStream); err != nil {
			t.Fatalf("EnsureStream call %d: %v", call, err)
		}
	}
}

func TestEnsureStreamCapsDuplicatesAtMaxAge(t *testing.T) {
	testCases := []struct {
		name       string
		duplicates time.Duration
	}{
		{name: "default window", duplicates: 0},
		{name: "explicit window above MaxAge", duplicates: 2 * time.Minute},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, true)
			options := testStream
			options.MaxAge = 30 * time.Second
			options.Duplicates = testCase.duplicates
			if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
				t.Fatalf("EnsureStream: %v", err)
			}
			jetStreamClient, err := jetstream.New(natsHandler.nc)
			if err != nil {
				t.Fatalf("jetstream.New: %v", err)
			}
			stream, err := jetStreamClient.Stream(context.Background(), options.StreamName)
			if err != nil {
				t.Fatalf("get stream: %v", err)
			}
			if got := stream.CachedInfo().Config.Duplicates; got != 30*time.Second {
				t.Fatalf("Duplicates = %v, want 30s", got)
			}
		})
	}
}

func TestEnsureStreamWarnsWhenDuplicatesIsCapped(t *testing.T) {
	testCases := []struct {
		name       string
		duplicates time.Duration
		wantWarn   bool
	}{
		{name: "window above MaxAge", duplicates: 2 * time.Minute, wantWarn: true},
		{name: "window within MaxAge", duplicates: 10 * time.Second, wantWarn: false},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, true)
			natsHandler.log = nil // route the warning to the standard logger captured below
			var output bytes.Buffer
			log.SetOutput(&output)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			options := testStream
			options.MaxAge = 30 * time.Second
			options.Duplicates = testCase.duplicates
			if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
				t.Fatalf("EnsureStream: %v", err)
			}
			if warned := strings.Contains(output.String(), "Duplicates"); warned != testCase.wantWarn {
				t.Errorf("warned = %v, want %v (log: %q)", warned, testCase.wantWarn, output.String())
			}
		})
	}
}

func TestEnsureStreamWithoutJetStream(t *testing.T) {
	natsHandler := newTestHandler(t, false)
	err := natsHandler.EnsureStream(context.Background(), testStream)
	if !IsJetStreamUnavailable(err) {
		t.Fatalf("err = %v, want JetStream unavailable", err)
	}
}

// Nats must offer durable publishing.
var _ broker.DurablePublisher = (*Nats)(nil)
var _ broker.DurableSubscriber = (*Nats)(nil)
var _ broker.Subscription = (*durableSubscription)(nil)

var testMessage = &broker.Message{
	ObjectType: broker.MeshSync,
	EventType:  broker.Add,
	Object:     map[string]string{"name": "pod-a"},
}

// streamMessageCount returns how many messages the stream currently stores.
func streamMessageCount(t *testing.T, natsHandler *Nats, streamName string) uint64 {
	t.Helper()
	jetStreamClient, err := jetstream.New(natsHandler.nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	stream, err := jetStreamClient.Stream(context.Background(), streamName)
	if err != nil {
		t.Fatalf("get stream: %v", err)
	}
	streamInfo, err := stream.Info(context.Background())
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	return streamInfo.State.Msgs
}

func TestPublishDurableDropsRepeatedKey(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ctx := context.Background()
	if err := natsHandler.EnsureStream(ctx, testStream); err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		if err := natsHandler.PublishDurable(ctx, "test.events", testMessage, "pod-a|v1|ADDED"); err != nil {
			t.Fatalf("PublishDurable attempt %d: %v", attempt, err)
		}
	}

	if count := streamMessageCount(t, natsHandler, testStream.StreamName); count != 1 {
		t.Fatalf("stream has %d messages, want 1", count)
	}
}

func TestPublishDurableKeepsDistinctKeys(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ctx := context.Background()
	if err := natsHandler.EnsureStream(ctx, testStream); err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}

	for _, key := range []string{"pod-a|v1|ADDED", "pod-a|v2|MODIFIED"} {
		if err := natsHandler.PublishDurable(ctx, "test.events", testMessage, key); err != nil {
			t.Fatalf("PublishDurable %s: %v", key, err)
		}
	}

	if count := streamMessageCount(t, natsHandler, testStream.StreamName); count != 2 {
		t.Fatalf("stream has %d messages, want 2", count)
	}
}

func TestPublishDurableWithEmptyKeyKeepsEveryMessage(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ctx := context.Background()
	if err := natsHandler.EnsureStream(ctx, testStream); err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		if err := natsHandler.PublishDurable(ctx, "test.events", testMessage, ""); err != nil {
			t.Fatalf("PublishDurable attempt %d: %v", attempt, err)
		}
	}

	if count := streamMessageCount(t, natsHandler, testStream.StreamName); count != 2 {
		t.Fatalf("stream has %d messages, want 2", count)
	}
}

func TestPublishDurableWithoutStream(t *testing.T) {
	natsHandler := newTestHandler(t, true) // JetStream on, but no EnsureStream
	err := natsHandler.PublishDurable(context.Background(), "test.events", testMessage, "key")
	if !IsJetStreamUnavailable(err) {
		t.Fatalf("err = %v, want JetStream unavailable", err)
	}
}

func TestPublishDurableWithoutJetStream(t *testing.T) {
	natsHandler := newTestHandler(t, false)
	err := natsHandler.PublishDurable(context.Background(), "test.events", testMessage, "key")
	if !IsJetStreamUnavailable(err) {
		t.Fatalf("err = %v, want JetStream unavailable", err)
	}
}

// Without a stream, a core subscriber on the subject receives the publish but
// never replies, so PublishDurable times out with ErrPublishDurable instead of
// returning ErrJetStreamUnavailable. Callers must run EnsureStream first.
func TestPublishDurableWithoutStreamButCoreSubscriber(t *testing.T) {
	natsHandler := newTestHandler(t, true) // JetStream on, no EnsureStream
	received := make(chan *broker.Message, 1)
	if err := natsHandler.SubscribeWithChannel("test.events", "", received); err != nil {
		t.Fatalf("SubscribeWithChannel: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := natsHandler.PublishDurable(ctx, "test.events", testMessage, "key")
	if errors.GetCode(err) != ErrPublishDurableCode {
		t.Fatalf("err = %v, want code %s", err, ErrPublishDurableCode)
	}

	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("core subscriber did not receive the message")
	}
}

func TestConsumerSettingsFromMetadata(t *testing.T) {
	defaults := consumerSettings{AckWait: defaultAckWait, MaxDeliver: defaultMaxDeliver}
	testCases := []struct {
		name     string
		metadata map[string]string
		want     consumerSettings
	}{
		{name: "stream without metadata", metadata: nil, want: defaults},
		{
			name:     "negative values",
			metadata: map[string]string{metadataAckWait: "-5s", metadataMaxDeliver: "-1"},
			want:     defaults,
		},
		{
			name:     "values that do not parse",
			metadata: map[string]string{metadataAckWait: "soon", metadataMaxDeliver: "many"},
			want:     defaults,
		},
		{
			name: "stored values",
			metadata: map[string]string{
				metadataAckWait: "7s", metadataMaxDeliver: "3", metadataDLQSubject: "test.dlq",
				"_nats.req.level": "0", // the server adds its own keys
			},
			want: consumerSettings{AckWait: 7 * time.Second, MaxDeliver: 3, DLQSubject: "test.dlq"},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := consumerSettingsFromMetadata(testCase.metadata); got != testCase.want {
				t.Errorf("consumerSettingsFromMetadata = %+v, want %+v", got, testCase.want)
			}
		})
	}
}

func storedConsumerSettings(t *testing.T, natsHandler *Nats, streamName string) consumerSettings {
	t.Helper()
	config, ok := streamExists(t, natsHandler, streamName)
	if !ok {
		t.Fatalf("stream %s does not exist", streamName)
	}
	return consumerSettingsFromMetadata(config.Metadata)
}

func TestEnsureStreamStoresConsumerSettings(t *testing.T) {
	testCases := []struct {
		name       string
		ackWait    time.Duration
		maxDeliver int
		dlqSubject string
		want       consumerSettings
	}{
		{
			name: "zero values use the defaults",
			want: consumerSettings{AckWait: defaultAckWait, MaxDeliver: defaultMaxDeliver},
		},
		{
			name:       "explicit values are kept",
			ackWait:    10 * time.Second,
			maxDeliver: 3,
			want:       consumerSettings{AckWait: 10 * time.Second, MaxDeliver: 3},
		},
		{
			name:       "DLQ subject is kept",
			dlqSubject: "test.dlq",
			want:       consumerSettings{AckWait: defaultAckWait, MaxDeliver: defaultMaxDeliver, DLQSubject: "test.dlq"},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, true)
			options := testStream
			options.AckWait = testCase.ackWait
			options.MaxDeliver = testCase.maxDeliver
			options.DLQSubject = testCase.dlqSubject
			if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
				t.Fatalf("EnsureStream: %v", err)
			}
			if got := storedConsumerSettings(t, natsHandler, testStream.StreamName); got != testCase.want {
				t.Errorf("stored settings = %+v, want %+v", got, testCase.want)
			}
		})
	}
}

func TestEnsureStreamUpdatesStoredSettings(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	options := testStream
	options.MaxDeliver = 3
	options.DLQSubject = "test.dlq"
	if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
		t.Fatalf("first EnsureStream: %v", err)
	}
	if err := natsHandler.EnsureStream(context.Background(), testStream); err != nil {
		t.Fatalf("second EnsureStream: %v", err)
	}
	want := consumerSettings{AckWait: defaultAckWait, MaxDeliver: defaultMaxDeliver}
	if got := storedConsumerSettings(t, natsHandler, testStream.StreamName); got != want {
		t.Errorf("stored settings = %+v, want %+v", got, want)
	}
}

func TestEnsureStreamCapsDLQDuplicates(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	options := testStream
	options.DLQSubject = "test.dlq"
	options.MaxAge = 30 * 24 * time.Hour
	options.Duplicates = 10 * 24 * time.Hour
	if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}
	config, ok := streamExists(t, natsHandler, testStream.StreamName+"_DLQ")
	if !ok {
		t.Fatal("DLQ stream was not created")
	}
	if config.Duplicates != defaultDLQMaxAge {
		t.Errorf("DLQ Duplicates = %v, want %v", config.Duplicates, defaultDLQMaxAge)
	}
}

func streamExists(t *testing.T, natsHandler *Nats, streamName string) (jetstream.StreamConfig, bool) {
	t.Helper()
	jetStreamClient, err := jetstream.New(natsHandler.nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	stream, err := jetStreamClient.Stream(context.Background(), streamName)
	if err != nil {
		return jetstream.StreamConfig{}, false
	}
	streamInfo, err := stream.Info(context.Background())
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	return streamInfo.Config, true
}

func TestEnsureStreamCreatesDLQStream(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	options := testStream
	options.DLQSubject = "test.events.dlq"
	options.MaxAge = time.Hour
	if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}

	config, ok := streamExists(t, natsHandler, "TEST_EVENTS_DLQ")
	if !ok {
		t.Fatal("DLQ stream TEST_EVENTS_DLQ was not created")
	}
	if len(config.Subjects) != 1 || config.Subjects[0] != "test.events.dlq" {
		t.Errorf("DLQ Subjects = %v, want [test.events.dlq]", config.Subjects)
	}
	if config.MaxAge != defaultDLQMaxAge {
		t.Errorf("DLQ MaxAge = %v, want %v whatever the main stream MaxAge", config.MaxAge, defaultDLQMaxAge)
	}
	if config.Storage != jetstream.FileStorage || config.Replicas != defaultReplicas {
		t.Errorf("DLQ Storage %v Replicas %d, want file and %d", config.Storage, config.Replicas, defaultReplicas)
	}
	mainConfig, _ := streamExists(t, natsHandler, testStream.StreamName)
	if mainConfig.MaxAge != time.Hour {
		t.Errorf("main MaxAge = %v, want 1h", mainConfig.MaxAge)
	}
}

func TestEnsureStreamWithoutDLQSubjectCreatesNoDLQStream(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	if err := natsHandler.EnsureStream(context.Background(), testStream); err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}
	if _, ok := streamExists(t, natsHandler, "TEST_EVENTS_DLQ"); ok {
		t.Error("DLQ stream created although DLQSubject is empty")
	}
}

func TestEnsureStreamReportsFailingDLQStream(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ctx := context.Background()
	if err := natsHandler.EnsureStream(ctx, testStream); err != nil {
		t.Fatalf("EnsureStream without DLQ: %v", err)
	}
	if err := natsHandler.EnsureStream(ctx, JetStreamOptions{StreamName: "OTHER", Subjects: []string{"other.dlq"}}); err != nil {
		t.Fatalf("EnsureStream OTHER: %v", err)
	}
	options := testStream
	options.DLQSubject = "other.dlq" // already captured by another stream
	err := natsHandler.EnsureStream(ctx, options)
	if errors.GetCode(err) != ErrEnsureStreamCode {
		t.Fatalf("err = %v, want ErrEnsureStream", err)
	}
	if !strings.Contains(errors.GetLDescription(err), "TEST_EVENTS_DLQ") {
		t.Errorf("error %q does not name the DLQ stream", err)
	}
	if got := storedConsumerSettings(t, natsHandler, testStream.StreamName).DLQSubject; got != "" {
		t.Errorf("main stream advertises DLQSubject %q although the DLQ stream was not created", got)
	}
}

func TestEnsureStreamRejectsDLQSubjectInsideStreamSubjects(t *testing.T) {
	testCases := []struct {
		name       string
		subjects   []string
		dlqSubject string
	}{
		{name: "same subject", subjects: []string{"test.events"}, dlqSubject: "test.events"},
		{name: "full wildcard", subjects: []string{"test.events.>"}, dlqSubject: "test.events.dlq"},
		{name: "token wildcard", subjects: []string{"test.*.dlq"}, dlqSubject: "test.events.dlq"},
		{name: "wildcard DLQ subject", subjects: []string{"test.events"}, dlqSubject: "test.>"},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, true)
			options := testStream
			options.Subjects = testCase.subjects
			options.DLQSubject = testCase.dlqSubject
			if err := natsHandler.EnsureStream(context.Background(), options); errors.GetCode(err) != ErrEnsureStreamCode {
				t.Fatalf("err = %v, want ErrEnsureStream", err)
			}
			for _, streamName := range []string{testStream.StreamName, testStream.StreamName + "_DLQ"} {
				if _, ok := streamExists(t, natsHandler, streamName); ok {
					t.Errorf("stream %s was created although EnsureStream failed", streamName)
				}
			}
			options.DLQSubject = ""
			if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
				t.Errorf("EnsureStream without DLQ after the failure: %v", err)
			}
		})
	}
}

func TestSubjectsCollideMatchesServer(t *testing.T) {
	testCases := []struct {
		first, second string
		want          bool
	}{
		{"a.b", "a.b", true},
		{"a.b", "a.c", false},
		{"a.>", "a.b.c", true},
		{"a.>", "a", false},
		{"a.*", "a.b", true},
		{"a.*", "a.b.c", false},
		{"*.b", "a.*", true},
		{">", "a.b", true},
		{"a.b", "a.b.c", false},
	}
	for _, testCase := range testCases {
		if got := subjectsCollide(testCase.first, testCase.second); got != testCase.want {
			t.Errorf("subjectsCollide(%q, %q) = %v, want %v", testCase.first, testCase.second, got, testCase.want)
		}
		if server.SubjectsCollide(testCase.first, testCase.second) != testCase.want {
			t.Errorf("table row %q %q disagrees with nats-server", testCase.first, testCase.second)
		}
	}
}
