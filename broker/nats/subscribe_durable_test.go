package nats

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meshery/meshkit/broker"
	"github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/logger"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	testDurableName = "test-consumer"
	testDLQSubject  = "test.dlq"
	receiveTimeout  = 5 * time.Second
)

var (
	testSubject       = testStream.Subjects[0]
	testDLQStreamName = testStream.StreamName + "_DLQ"
)

func namedMessage(name string) *broker.Message {
	return &broker.Message{
		ObjectType: broker.MeshSync,
		EventType:  broker.Add,
		Object:     map[string]string{"name": name},
	}
}

func objectName(message *broker.Message) string {
	object, ok := message.Object.(map[string]interface{})
	if !ok {
		return ""
	}
	name, _ := object["name"].(string)
	return name
}

func streamOptions(ackWait time.Duration, maxDeliver int, dlqSubject string) JetStreamOptions {
	options := testStream
	options.AckWait = ackWait
	options.MaxDeliver = maxDeliver
	options.DLQSubject = dlqSubject
	return options
}

func ensureTestStream(t *testing.T, natsHandler *Nats, options JetStreamOptions) {
	t.Helper()
	if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
		t.Fatalf("EnsureStream %s: %v", options.StreamName, err)
	}
}

func subscribeToChannel(t *testing.T, natsHandler *Nats, onMessage func(*broker.DurableMessage)) chan *broker.DurableMessage {
	t.Helper()
	received := make(chan *broker.DurableMessage, 10)
	subscription, err := natsHandler.SubscribeDurable(context.Background(), testSubject, testDurableName,
		func(message *broker.DurableMessage) {
			onMessage(message)
			select {
			case received <- message:
			default: // the test stopped reading, do not block the delivery goroutine
			}
		})
	if err != nil {
		t.Fatalf("SubscribeDurable: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	return received
}

func receiveName(t *testing.T, received chan *broker.DurableMessage) string {
	t.Helper()
	select {
	case message := <-received:
		return objectName(message.Message)
	case <-time.After(receiveTimeout):
		t.Fatal("no message received")
		return ""
	}
}

func expectNoMessage(t *testing.T, received chan *broker.DurableMessage, wait time.Duration) {
	t.Helper()
	select {
	case message := <-received:
		t.Fatalf("unexpected delivery of %q", objectName(message.Message))
	case <-time.After(wait):
	}
}

func publishNamed(t *testing.T, natsHandler *Nats, name string) {
	t.Helper()
	if err := natsHandler.PublishDurable(context.Background(), testSubject, namedMessage(name), name); err != nil {
		t.Fatalf("PublishDurable %s: %v", name, err)
	}
}

func testJetStream(t *testing.T, natsHandler *Nats) jetstream.JetStream {
	t.Helper()
	jetStreamClient, err := jetstream.New(natsHandler.nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	return jetStreamClient
}

func testConsumerInfo(t *testing.T, natsHandler *Nats) *jetstream.ConsumerInfo {
	t.Helper()
	consumer, err := testJetStream(t, natsHandler).Consumer(context.Background(), testStream.StreamName, testDurableName)
	if err != nil {
		t.Fatalf("get consumer: %v", err)
	}
	consumerInfo, err := consumer.Info(context.Background())
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	return consumerInfo
}

// Ack does not wait for the server, so the test polls until the acks land.
func waitForAcks(t *testing.T, natsHandler *Nats) {
	t.Helper()
	deadline := time.Now().Add(receiveTimeout)
	for testConsumerInfo(t, natsHandler).NumAckPending > 0 {
		if time.Now().After(deadline) {
			t.Fatal("acks were not processed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func ack(t *testing.T) func(*broker.DurableMessage) {
	return func(message *broker.DurableMessage) {
		if err := message.Ack(); err != nil {
			t.Errorf("Ack: %v", err)
		}
	}
}

func waitForDeadLetters(t *testing.T, natsHandler *Nats, want uint64) {
	t.Helper()
	deadline := time.Now().Add(receiveTimeout)
	for streamMessageCount(t, natsHandler, testDLQStreamName) < want {
		if time.Now().After(deadline) {
			t.Fatalf("DLQ holds %d messages, want %d", streamMessageCount(t, natsHandler, testDLQStreamName), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func deadLetterData(t *testing.T, natsHandler *Nats, sequence uint64) []byte {
	t.Helper()
	stream, err := testJetStream(t, natsHandler).Stream(context.Background(), testDLQStreamName)
	if err != nil {
		t.Fatalf("get DLQ stream: %v", err)
	}
	stored, err := stream.GetMsg(context.Background(), sequence)
	if err != nil {
		t.Fatalf("get DLQ message %d: %v", sequence, err)
	}
	return stored.Data
}

func deadLetterName(t *testing.T, natsHandler *Nats, sequence uint64) string {
	t.Helper()
	var message broker.Message
	if err := json.Unmarshal(deadLetterData(t, natsHandler, sequence), &message); err != nil {
		t.Fatalf("decode DLQ message: %v", err)
	}
	return objectName(&message)
}

func connectSecondHandler(t *testing.T, natsHandler *Nats) *Nats {
	t.Helper()
	handler, err := New(Options{URLS: []string{natsHandler.nc.ConnectedUrl()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(handler.CloseConnection)
	return handler.(*Nats)
}

func TestSubscribeDurableDeliversMessage(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, testStream)
	received := subscribeToChannel(t, natsHandler, ack(t))

	publishNamed(t, natsHandler, "pod-a")

	if name := receiveName(t, received); name != "pod-a" {
		t.Errorf("object name = %q, want pod-a", name)
	}
}

func TestSubscribeDurableUnavailable(t *testing.T) {
	testCases := []struct {
		name            string
		enableJetStream bool
	}{
		{name: "server without JetStream", enableJetStream: false},
		{name: "no stream captures the subject", enableJetStream: true},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, testCase.enableJetStream)
			_, err := natsHandler.SubscribeDurable(context.Background(), testSubject, testDurableName,
				func(*broker.DurableMessage) {})
			if !IsJetStreamUnavailable(err) {
				t.Fatalf("err = %v, want ErrJetStreamUnavailable", err)
			}
		})
	}
}

func TestSubscribeDurableRejectsInvalidArguments(t *testing.T) {
	testCases := []struct {
		name        string
		durableName string
		handler     func(*broker.DurableMessage)
	}{
		{name: "empty durable name", durableName: "", handler: func(*broker.DurableMessage) {}},
		{name: "nil handler", durableName: testDurableName, handler: nil},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, true)
			ensureTestStream(t, natsHandler, testStream)

			_, err := natsHandler.SubscribeDurable(context.Background(), testSubject, testCase.durableName, testCase.handler)
			if errors.GetCode(err) != ErrSubscribeDurableCode {
				t.Fatalf("err = %v, want ErrSubscribeDurable", err)
			}
			stream, err := testJetStream(t, natsHandler).Stream(context.Background(), testStream.StreamName)
			if err != nil {
				t.Fatalf("get stream: %v", err)
			}
			if consumers := stream.CachedInfo().State.Consumers; consumers != 0 {
				t.Errorf("stream has %d consumers, want 0", consumers)
			}
		})
	}
}

func TestSubscribeDurableUsesTheStreamSettings(t *testing.T) {
	owner := newTestHandler(t, true)
	ensureTestStream(t, owner, streamOptions(7*time.Second, 3, ""))
	ensureTestStream(t, owner, JetStreamOptions{StreamName: "OTHER_EVENTS", Subjects: []string{"other.events"}})
	subscriber := connectSecondHandler(t, owner) // never calls EnsureStream
	subscribeToChannel(t, subscriber, ack(t))

	config := testConsumerInfo(t, subscriber).Config
	if config.AckWait != 7*time.Second || config.MaxDeliver != 3 {
		t.Errorf("AckWait %v MaxDeliver %d, want 7s 3", config.AckWait, config.MaxDeliver)
	}
	if config.AckPolicy != jetstream.AckExplicitPolicy || config.DeliverPolicy != jetstream.DeliverNewPolicy {
		t.Errorf("AckPolicy %v DeliverPolicy %v, want explicit and DeliverNew", config.AckPolicy, config.DeliverPolicy)
	}
	if config.FilterSubject != testSubject {
		t.Errorf("FilterSubject = %q, want %q", config.FilterSubject, testSubject)
	}
}

func TestSubscribeDurableUpdatesExistingConsumer(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, streamOptions(0, 4, ""))
	_, err := testJetStream(t, natsHandler).CreateConsumer(context.Background(), testStream.StreamName, jetstream.ConsumerConfig{
		Durable:       testDurableName,
		FilterSubject: testSubject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
	})
	if err != nil {
		t.Fatalf("CreateConsumer: %v", err)
	}

	subscribeToChannel(t, natsHandler, ack(t))

	config := testConsumerInfo(t, natsHandler).Config
	if config.MaxDeliver != 4 {
		t.Errorf("MaxDeliver = %d, want 4 from the stream settings", config.MaxDeliver)
	}
	if config.DeliverPolicy != jetstream.DeliverAllPolicy {
		t.Errorf("DeliverPolicy = %v, want the existing DeliverAll", config.DeliverPolicy)
	}
}

func TestSubscribeDurableSharedNameCannotChangeSubject(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	options := testStream
	options.Subjects = []string{testSubject, "test.other"}
	ensureTestStream(t, natsHandler, options)
	replicas := []*Nats{natsHandler, connectSecondHandler(t, natsHandler)}

	for round := 1; round <= 10; round++ {
		durableName := fmt.Sprintf("race-%d", round)
		start := make(chan struct{})
		winners := make(chan string, len(replicas))
		var waitGroup sync.WaitGroup
		for index, replica := range replicas {
			waitGroup.Add(1)
			go func() {
				defer waitGroup.Done()
				<-start
				subject := options.Subjects[index]
				subscription, err := replica.SubscribeDurable(context.Background(), subject, durableName,
					func(message *broker.DurableMessage) { _ = message.Ack() })
				if err != nil {
					if errors.GetCode(err) != ErrSubscribeDurableCode {
						t.Errorf("round %d: err = %v, want ErrSubscribeDurable", round, err)
					}
					return
				}
				t.Cleanup(func() { _ = subscription.Unsubscribe() })
				winners <- subject
			}()
		}
		close(start)
		waitGroup.Wait()
		close(winners)

		if len(winners) != 1 {
			t.Fatalf("round %d: %d subscribers succeeded, want exactly 1", round, len(winners))
		}
		consumer, err := testJetStream(t, natsHandler).Consumer(context.Background(), testStream.StreamName, durableName)
		if err != nil {
			t.Fatalf("round %d: get consumer: %v", round, err)
		}
		if winner := <-winners; consumer.CachedInfo().Config.FilterSubject != winner {
			t.Fatalf("round %d: FilterSubject = %q, want the winner's %q", round, consumer.CachedInfo().Config.FilterSubject, winner)
		}
	}
}

func TestSubscribeDurableStartsNewAndResumes(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, testStream)
	publishNamed(t, natsHandler, "before-first-subscribe")

	subscription, err := natsHandler.SubscribeDurable(context.Background(), testSubject, testDurableName,
		func(message *broker.DurableMessage) { _ = message.Ack() })
	if err != nil {
		t.Fatalf("SubscribeDurable: %v", err)
	}
	publishNamed(t, natsHandler, "before-restart")
	deadline := time.Now().Add(receiveTimeout)
	for testConsumerInfo(t, natsHandler).AckFloor.Stream < 2 {
		if time.Now().After(deadline) {
			t.Fatal("before-restart was not acked")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := subscription.Unsubscribe(); err != nil {
		t.Fatalf("Unsubscribe: %v", err)
	}

	publishNamed(t, natsHandler, "while-stopped")
	received := subscribeToChannel(t, natsHandler, ack(t))

	if name := receiveName(t, received); name != "while-stopped" {
		t.Fatalf("first message after resubscribe = %q, want while-stopped", name)
	}
	expectNoMessage(t, received, 500*time.Millisecond)
}

func TestSubscribeDurableNakRedeliversWithoutDeadLetter(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, streamOptions(0, 3, testDLQSubject))
	deliveries := 0
	received := subscribeToChannel(t, natsHandler, func(message *broker.DurableMessage) {
		deliveries++
		if deliveries == 1 {
			_ = message.Nak(0)
			return
		}
		_ = message.Ack()
	})

	publishNamed(t, natsHandler, "pod-a")

	for delivery := 1; delivery <= 2; delivery++ {
		if name := receiveName(t, received); name != "pod-a" {
			t.Fatalf("delivery %d = %q, want pod-a", delivery, name)
		}
	}
	waitForAcks(t, natsHandler)
	if count := streamMessageCount(t, natsHandler, testDLQStreamName); count != 0 {
		t.Errorf("DLQ holds %d messages, want 0", count)
	}
}

func TestSubscribeDurableLastNakMovesToDLQ(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, streamOptions(0, 2, testDLQSubject))
	received := subscribeToChannel(t, natsHandler, func(message *broker.DurableMessage) {
		_ = message.Nak(0)
	})

	publishNamed(t, natsHandler, "poison")

	receiveName(t, received)
	receiveName(t, received)
	waitForDeadLetters(t, natsHandler, 1)
	expectNoMessage(t, received, time.Second)
	if count := streamMessageCount(t, natsHandler, testDLQStreamName); count != 1 {
		t.Errorf("DLQ holds %d messages, want 1 (only the last Nak is final)", count)
	}
	if name := deadLetterName(t, natsHandler, 1); name != "poison" {
		t.Errorf("DLQ message = %q, want poison", name)
	}
}

func TestSubscribeDurableTermStopsRedelivery(t *testing.T) {
	testCases := []struct {
		name       string
		dlqSubject string
	}{
		{name: "with DLQ", dlqSubject: testDLQSubject},
		{name: "without DLQ", dlqSubject: ""},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, true)
			ensureTestStream(t, natsHandler, streamOptions(500*time.Millisecond, 0, testCase.dlqSubject))
			received := subscribeToChannel(t, natsHandler, func(message *broker.DurableMessage) {
				if err := message.Term("permanent failure"); err != nil {
					t.Errorf("Term: %v", err)
				}
			})

			publishNamed(t, natsHandler, "pod-a")

			receiveName(t, received)
			expectNoMessage(t, received, 1500*time.Millisecond)
			if testCase.dlqSubject == "" {
				return
			}
			waitForDeadLetters(t, natsHandler, 1)
			if name := deadLetterName(t, natsHandler, 1); name != "pod-a" {
				t.Errorf("DLQ message = %q, want pod-a", name)
			}
		})
	}
}

func TestSubscribeDurableInvalidPayloadMovesToDLQ(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, streamOptions(0, 0, testDLQSubject))
	received := subscribeToChannel(t, natsHandler, ack(t))

	if err := natsHandler.nc.Publish(testSubject, []byte("not json")); err != nil {
		t.Fatalf("publish invalid payload: %v", err)
	}
	publishNamed(t, natsHandler, "pod-a")

	if name := receiveName(t, received); name != "pod-a" {
		t.Fatalf("handler got %q, want only the valid message pod-a", name)
	}
	waitForDeadLetters(t, natsHandler, 1)
	if data := deadLetterData(t, natsHandler, 1); string(data) != "not json" {
		t.Errorf("DLQ payload = %q, want the original bytes %q", data, "not json")
	}
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (output *lockedBuffer) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.buffer.Write(data)
}

func (output *lockedBuffer) String() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.buffer.String()
}

func TestSubscribeDurableLogsDeletedConsumer(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	natsHandler.log = nil // route the warning to the standard logger captured below
	output := &lockedBuffer{}
	log.SetOutput(output)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ensureTestStream(t, natsHandler, testStream)
	subscribeToChannel(t, natsHandler, ack(t))
	// The server reports a deletion only to a pull request it already holds. Consume sends its first pull asynchronously.
	deadline := time.Now().Add(receiveTimeout)
	for testConsumerInfo(t, natsHandler).NumWaiting == 0 {
		if time.Now().After(deadline) {
			t.Fatal("consumer never received a pull request")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := testJetStream(t, natsHandler).DeleteConsumer(context.Background(), testStream.StreamName, testDurableName); err != nil {
		t.Fatalf("DeleteConsumer: %v", err)
	}

	deadline = time.Now().Add(receiveTimeout)
	for !strings.Contains(output.String(), "durable consumer "+testDurableName+" on "+testSubject+" was deleted") {
		if time.Now().After(deadline) {
			t.Fatalf("deletion not logged, log: %q", output.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSubscriptionStopWaitsForHandler(t *testing.T) {
	testCases := []struct {
		name             string
		closesConnection bool
		stop             func(*Nats, broker.Subscription) error
	}{
		{name: "Drain", stop: func(_ *Nats, subscription broker.Subscription) error { return subscription.Drain() }},
		{name: "Unsubscribe", stop: func(_ *Nats, subscription broker.Subscription) error { return subscription.Unsubscribe() }},
		{name: "a second caller after shutdown started", stop: func(_ *Nats, subscription broker.Subscription) error {
			results := make(chan error, 2)
			go func() { results <- subscription.Unsubscribe() }()
			time.Sleep(100 * time.Millisecond)
			go func() { results <- subscription.Drain() }()
			return <-results
		}},
		{name: "Unsubscribe after CloseConnection", closesConnection: true, stop: func(natsHandler *Nats, subscription broker.Subscription) error {
			natsHandler.CloseConnection()
			return subscription.Unsubscribe()
		}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, true)
			ensureTestStream(t, natsHandler, testStream)
			started := make(chan struct{})
			release := make(chan struct{})
			subscription, err := natsHandler.SubscribeDurable(context.Background(), testSubject, testDurableName,
				func(message *broker.DurableMessage) {
					close(started)
					<-release
					_ = message.Ack()
				})
			if err != nil {
				t.Fatalf("SubscribeDurable: %v", err)
			}
			publishNamed(t, natsHandler, "pod-a")
			select {
			case <-started:
			case <-time.After(receiveTimeout):
				t.Fatal("handler did not start")
			}

			stopped := make(chan error, 1)
			go func() { stopped <- testCase.stop(natsHandler, subscription) }()
			select {
			case <-stopped:
				t.Fatalf("%s returned while the handler was still running", testCase.name)
			case <-time.After(300 * time.Millisecond):
			}

			close(release)
			select {
			case err := <-stopped:
				if err != nil {
					t.Fatalf("%s: %v", testCase.name, err)
				}
			case <-time.After(receiveTimeout):
				t.Fatalf("%s did not return after the handler finished", testCase.name)
			}
			if !testCase.closesConnection {
				waitForAcks(t, natsHandler)
			}
		})
	}
}

func TestSubscribeDurableRecoversHandlerPanic(t *testing.T) {
	testCases := []struct {
		name            string
		maxDeliver      int
		ackBeforePanic  bool
		wantDeliveries  int
		wantDeadLetters uint64
	}{
		{name: "panic before answering is Nak'd, then dead-lettered", maxDeliver: 2, ackBeforePanic: false, wantDeliveries: 2, wantDeadLetters: 1},
		{name: "panic after Ack on the last delivery keeps the Ack", maxDeliver: 1, ackBeforePanic: true, wantDeliveries: 1, wantDeadLetters: 0},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			natsHandler := newTestHandler(t, true)
			ensureTestStream(t, natsHandler, streamOptions(0, testCase.maxDeliver, testDLQSubject))
			deliveries := make(chan struct{}, 10)
			subscription, err := natsHandler.SubscribeDurable(context.Background(), testSubject, testDurableName,
				func(message *broker.DurableMessage) {
					deliveries <- struct{}{}
					if testCase.ackBeforePanic {
						_ = message.Ack()
					}
					panic("handler bug")
				})
			if err != nil {
				t.Fatalf("SubscribeDurable: %v", err)
			}
			t.Cleanup(func() { _ = subscription.Unsubscribe() })

			publishNamed(t, natsHandler, "pod-a")

			for delivery := 1; delivery <= testCase.wantDeliveries; delivery++ {
				select {
				case <-deliveries:
				case <-time.After(receiveTimeout):
					t.Fatalf("delivery %d did not happen", delivery)
				}
			}
			select {
			case <-deliveries:
				t.Fatal("unexpected extra delivery")
			case <-time.After(time.Second):
			}
			if testCase.wantDeadLetters > 0 {
				waitForDeadLetters(t, natsHandler, testCase.wantDeadLetters)
			}
			if count := streamMessageCount(t, natsHandler, testDLQStreamName); count != testCase.wantDeadLetters {
				t.Errorf("DLQ holds %d messages, want %d", count, testCase.wantDeadLetters)
			}
		})
	}
}

func TestSubscribeDurableDLQPublishFailureDoesNotTerminate(t *testing.T) {
	t.Run("Nak on MaxDeliver returns error without terminating", func(t *testing.T) {
		h := newTestHandler(t, true)
		opts := streamOptions(300*time.Millisecond, 1, testDLQSubject)
		ensureTestStream(t, h, opts)

		js, err := jetstream.New(h.nc)
		if err != nil {
			t.Fatalf("jetstream.New: %v", err)
		}
		if err := js.DeleteStream(context.Background(), testDLQStreamName); err != nil {
			t.Fatalf("DeleteStream DLQ: %v", err)
		}

		firstErr := make(chan error, 1)
		sub, err := h.SubscribeDurable(context.Background(), testSubject, testDurableName, func(m *broker.DurableMessage) {
			firstErr <- m.Nak(0)
		})
		if err != nil {
			t.Fatalf("SubscribeDurable: %v", err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })

		publishNamed(t, h, "nak-dlq-fail")

		select {
		case err := <-firstErr:
			if err == nil {
				t.Fatal("expected DLQ publish error on MaxDeliver Nak, got nil")
			}
		case <-time.After(receiveTimeout):
			t.Fatal("timed out waiting for first delivery")
		}

		if count := streamMessageCount(t, h, testStream.StreamName); count != 1 {
			t.Fatalf("primary stream count = %d after failed DLQ publish, want 1", count)
		}

		// MaxDeliver is exhausted, so JetStream does not redeliver the message
		// after the DLQ is restored. Restore the DLQ and check the documented
		// outcome: the AckFloor must stay before the delivered message (it is
		// not acked/terminated) and, over a short bounded window, the message
		// stays preserved in the primary stream and is not moved to the DLQ
		// rather than being silently terminated or lost.
		ensureTestStream(t, h, opts)
		info := testConsumerInfo(t, h)
		if info.AckFloor.Stream >= info.Delivered.Stream {
			t.Fatalf("consumer AckFloor stream sequence = %d, delivered = %d right after DLQ recovery with MaxDeliver=1, want AckFloor before the delivered message (message must remain unacked, not terminated)", info.AckFloor.Stream, info.Delivered.Stream)
		}

		deadline := time.Now().Add(500 * time.Millisecond)
		for {
			if count := streamMessageCount(t, h, testStream.StreamName); count != 1 {
				t.Fatalf("primary stream count = %d after DLQ recovery with MaxDeliver=1, want 1 (message must be preserved, not terminated)", count)
			}
			if count := streamMessageCount(t, h, testDLQStreamName); count != 0 {
				t.Fatalf("DLQ count = %d after DLQ recovery with MaxDeliver=1, want 0 (message must not be moved to DLQ)", count)
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	t.Run("explicit Term redelivers and lands in DLQ after recovery", func(t *testing.T) {
		h := newTestHandler(t, true)
		opts := streamOptions(300*time.Millisecond, 2, testDLQSubject)
		ensureTestStream(t, h, opts)

		js, err := jetstream.New(h.nc)
		if err != nil {
			t.Fatalf("jetstream.New: %v", err)
		}
		if err := js.DeleteStream(context.Background(), testDLQStreamName); err != nil {
			t.Fatalf("DeleteStream DLQ: %v", err)
		}

		firstErr := make(chan error, 1)
		var once sync.Once
		dlqRestored := make(chan struct{})

		sub, err := h.SubscribeDurable(context.Background(), testSubject, testDurableName, func(m *broker.DurableMessage) {
			select {
			case <-dlqRestored:
				if err := m.Term("permanent failure"); err != nil {
					t.Errorf("second attempt Term failed after DLQ recovery: %v", err)
				}
			default:
				err := m.Term("permanent failure")
				once.Do(func() { firstErr <- err })
			}
		})
		if err != nil {
			t.Fatalf("SubscribeDurable: %v", err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })

		publishNamed(t, h, "term-dlq-fail")

		select {
		case err := <-firstErr:
			if err == nil {
				t.Fatal("expected DLQ publish error on first Term, got nil")
			}
		case <-time.After(receiveTimeout):
			t.Fatal("timed out waiting for first delivery")
		}

		if count := streamMessageCount(t, h, testStream.StreamName); count != 1 {
			t.Fatalf("primary stream count = %d after failed DLQ publish, want 1", count)
		}

		ensureTestStream(t, h, opts)
		close(dlqRestored)
		waitForDeadLetters(t, h, 1)
	})
}

func TestSubscribeDurableInvalidJSONDLQFailureRedelivers(t *testing.T) {
	h := newTestHandler(t, true)
	opts := streamOptions(300*time.Millisecond, 2, testDLQSubject)
	ensureTestStream(t, h, opts)

	js, err := jetstream.New(h.nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	if err := js.DeleteStream(context.Background(), testDLQStreamName); err != nil {
		t.Fatalf("DeleteStream DLQ: %v", err)
	}

	// Signal as soon as deadLetter logs the failed DLQ publish so we only
	// restore the DLQ stream after the failure path has actually executed.
	dlqFailed := make(chan struct{})
	var dlqFailedOnce sync.Once
	h.log = &signalWarnLogger{
		Handler: h.log,
		match:   "failed to move message on " + testSubject + " to DLQ " + testDLQSubject,
		onMatch: func() {
			dlqFailedOnce.Do(func() { close(dlqFailed) })
		},
	}

	sub, err := h.SubscribeDurable(context.Background(), testSubject, testDurableName, func(m *broker.DurableMessage) {
		t.Errorf("handler should not be called for invalid JSON")
	})
	if err != nil {
		t.Fatalf("SubscribeDurable: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })

	if err := h.nc.Publish(testSubject, []byte("{not-json")); err != nil {
		t.Fatalf("raw publish: %v", err)
	}
	if err := h.nc.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	select {
	case <-dlqFailed:
	case <-time.After(receiveTimeout):
		t.Fatal("timed out waiting for DLQ publish failure log for invalid JSON")
	}
	if count := streamMessageCount(t, h, testStream.StreamName); count != 1 {
		t.Fatalf("primary stream count = %d after invalid JSON with downed DLQ, want 1", count)
	}

	// Recreate DLQ and wait for redelivery to land the invalid message in DLQ.
	ensureTestStream(t, h, opts)
	waitForDeadLetters(t, h, 1)
}

type signalWarnLogger struct {
	logger.Handler
	match   string
	onMatch func()
}

func (l *signalWarnLogger) Warnf(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	if strings.Contains(msg, l.match) && l.onMatch != nil {
		l.onMatch()
	}
	if l.Handler != nil {
		l.Handler.Warnf(format, args...)
	}
}

func TestCloseConnectionDoesNotDeadlockWhenDurableHandlerCallsSubscribeDurable(t *testing.T) {
	h := newTestHandler(t, true)
	ensureTestStream(t, h, streamOptions(0, 3, testDLQSubject))

	started := make(chan struct{})
	release := make(chan struct{})
	var subErr atomic.Value
	var ackErr atomic.Value

	_, err := h.SubscribeDurable(context.Background(), testSubject, testDurableName, func(m *broker.DurableMessage) {
		close(started)
		<-release
		if _, err := h.SubscribeDurable(context.Background(), testSubject, "other-durable", func(*broker.DurableMessage) {}); err != nil {
			subErr.Store(err)
		}
		if err := m.Ack(); err != nil {
			ackErr.Store(err)
		}
	})
	if err != nil {
		t.Fatalf("SubscribeDurable: %v", err)
	}

	publishNamed(t, h, "reentrant-close")

	select {
	case <-started:
	case <-time.After(receiveTimeout):
		t.Fatal("timed out waiting for durable handler to start")
	}

	closeDone := make(chan struct{})
	go func() {
		h.CloseConnection()
		close(closeDone)
	}()

	// Let CloseConnection enter its wait on durable.Unsubscribe().
	select {
	case <-closeDone:
		t.Fatal("CloseConnection returned before in-flight durable handler finished")
	case <-time.After(150 * time.Millisecond):
	}

	close(release)
	select {
	case <-closeDone:
	case <-time.After(receiveTimeout):
		t.Fatal("CloseConnection deadlocked while durable handler called SubscribeDurable")
	}

	if subErr.Load() == nil {
		t.Fatal("expected SubscribeDurable inside handler during CloseConnection to return an error")
	}
	if v := ackErr.Load(); v != nil {
		t.Fatalf("in-flight Ack failed because connection closed early: %v", v)
	}
}

func TestCloseConnectionStopsAndWaitsForDurableHandler(t *testing.T) {
	h := newTestHandler(t, true)
	ensureTestStream(t, h, streamOptions(0, 3, testDLQSubject))

	started := make(chan struct{})
	release := make(chan struct{})
	var ackErr atomic.Value

	_, err := h.SubscribeDurable(context.Background(), testSubject, testDurableName, func(m *broker.DurableMessage) {
		close(started)
		<-release
		if err := m.Ack(); err != nil {
			ackErr.Store(err)
		}
	})
	if err != nil {
		t.Fatalf("SubscribeDurable: %v", err)
	}

	publishNamed(t, h, "inflight")

	select {
	case <-started:
	case <-time.After(receiveTimeout):
		t.Fatal("timed out waiting for durable handler to start")
	}

	closeDone := make(chan struct{})
	go func() {
		h.CloseConnection()
		close(closeDone)
	}()

	select {
	case <-closeDone:
		t.Fatal("CloseConnection returned before in-flight durable handler finished")
	case <-time.After(150 * time.Millisecond):
	}

	close(release)
	select {
	case <-closeDone:
	case <-time.After(receiveTimeout):
		t.Fatal("CloseConnection did not return after durable handler completed")
	}

	if v := ackErr.Load(); v != nil {
		t.Fatalf("in-flight Ack failed because connection closed early: %v", v)
	}
}

func TestSubscribeDurableAfterCloseConnectionReturnsError(t *testing.T) {
	h := newTestHandler(t, true)
	ensureTestStream(t, h, streamOptions(0, 3, testDLQSubject))

	h.CloseConnection()

	if _, err := h.SubscribeDurable(context.Background(), testSubject, testDurableName, func(*broker.DurableMessage) {}); err == nil {
		t.Fatal("expected error from SubscribeDurable after CloseConnection, got nil")
	}
}

func TestSubscribeDurablePreservesExistingConsumerOnLateClose(t *testing.T) {
	h := newTestHandler(t, true)
	ensureTestStream(t, h, streamOptions(0, 3, testDLQSubject))

	acked := make(chan struct{}, 1)
	sub, err := h.SubscribeDurable(context.Background(), testSubject, testDurableName, func(m *broker.DurableMessage) {
		if err := m.Ack(); err != nil {
			t.Errorf("Ack: %v", err)
			return
		}
		select {
		case acked <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("SubscribeDurable: %v", err)
	}
	publishNamed(t, h, "before-late-close")
	select {
	case <-acked:
	case <-time.After(receiveTimeout):
		t.Fatal("timed out waiting for first message ack")
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("Unsubscribe: %v", err)
	}
	waitForAcks(t, h)
	before := testConsumerInfo(t, h)
	if before.AckFloor.Stream == 0 {
		t.Fatalf("expected non-zero ack floor before late-close subscribe, got %d", before.AckFloor.Stream)
	}

	// Simulate CloseConnection latching closed after ensureConsumer runs while
	// n.nc is still open: CreateConsumer succeeds with the matching existing
	// config, and the late-close error path must preserve the durable.
	js, err := jetstream.New(h.nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	streamName, settings, err := streamSettings(context.Background(), js, testSubject)
	if err != nil {
		t.Fatalf("streamSettings: %v", err)
	}
	attempt := &durableSubscription{
		natsHandler:     h,
		jetStreamClient: js,
		streamName:      streamName,
		subject:         testSubject,
		durableName:     testDurableName,
		settings:        settings,
	}
	consumer, err := attempt.ensureConsumer(context.Background(), attempt.consumerConfig())
	if err != nil {
		t.Fatalf("ensureConsumer: %v", err)
	}
	h.closed.Store(true)
	_, attachErr := h.attachConsumer(attempt, consumer)
	// Restore before t.Cleanup calls CloseConnection so it does not wait on closeDone forever.
	h.closed.Store(false)
	if attachErr == nil {
		t.Fatal("expected error from attachConsumer when connection is closed")
	}

	after := testConsumerInfo(t, h)
	if after.AckFloor.Stream != before.AckFloor.Stream {
		t.Fatalf("durable ack floor changed after late-close error: got %d, want %d", after.AckFloor.Stream, before.AckFloor.Stream)
	}
}
