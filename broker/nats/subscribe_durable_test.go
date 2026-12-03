package nats

import (
	"context"
	"testing"
	"time"

	"github.com/meshery/meshkit/broker"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	testDurableName = "test-consumer"
	receiveTimeout  = 5 * time.Second
)

var testSubject = testStream.Subjects[0]

// namedMessage returns a test message whose Object carries name, so a test can
// tell messages apart after the JSON round trip.
func namedMessage(name string) *broker.Message {
	return &broker.Message{
		ObjectType: broker.MeshSync,
		EventType:  broker.Add,
		Object:     map[string]string{"name": name},
	}
}

// objectName reads back the name set by namedMessage.
func objectName(message *broker.DurableMessage) string {
	object, ok := message.Object.(map[string]interface{})
	if !ok {
		return ""
	}
	name, _ := object["name"].(string)
	return name
}

func ensureTestStream(t *testing.T, natsHandler *Nats, ackWait time.Duration, maxDeliver int) {
	t.Helper()
	options := testStream
	options.AckWait = ackWait
	options.MaxDeliver = maxDeliver
	if err := natsHandler.EnsureStream(context.Background(), options); err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}
}

// subscribeToChannel subscribes with testDurableName. Every delivered message
// is passed to onMessage, which decides its outcome, and then sent on the
// returned channel. The subscription stops when the test ends.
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

func receiveMessage(t *testing.T, received chan *broker.DurableMessage) *broker.DurableMessage {
	t.Helper()
	select {
	case message := <-received:
		return message
	case <-time.After(receiveTimeout):
		t.Fatal("no message received")
		return nil
	}
}

func expectNoMessage(t *testing.T, received chan *broker.DurableMessage, wait time.Duration) {
	t.Helper()
	select {
	case message := <-received:
		t.Fatalf("unexpected delivery of %q", objectName(message))
	case <-time.After(wait):
	}
}

func publishNamed(t *testing.T, natsHandler *Nats, name string) {
	t.Helper()
	if err := natsHandler.PublishDurable(context.Background(), testSubject, namedMessage(name), name); err != nil {
		t.Fatalf("PublishDurable %s: %v", name, err)
	}
}

func testConsumerInfo(t *testing.T, natsHandler *Nats) *jetstream.ConsumerInfo {
	t.Helper()
	jetStreamClient, err := jetstream.New(natsHandler.nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	consumer, err := jetStreamClient.Consumer(context.Background(), testStream.StreamName, testDurableName)
	if err != nil {
		t.Fatalf("get consumer: %v", err)
	}
	consumerInfo, err := consumer.Info(context.Background())
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	return consumerInfo
}

// waitForAcks waits until the server has processed every ack, because Ack
// only sends the ack and does not wait for the server.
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

func TestSubscribeDurableDeliversMessage(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, 0, 0)
	received := subscribeToChannel(t, natsHandler, ack(t))

	publishNamed(t, natsHandler, "pod-a")

	message := receiveMessage(t, received)
	if message.ObjectType != broker.MeshSync || message.EventType != broker.Add {
		t.Errorf("got ObjectType %v EventType %v, want %v %v", message.ObjectType, message.EventType, broker.MeshSync, broker.Add)
	}
	if name := objectName(message); name != "pod-a" {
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

func TestSubscribeDurableUsesSavedConsumerSettings(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, 7*time.Second, 3)
	subscribeToChannel(t, natsHandler, ack(t))

	config := testConsumerInfo(t, natsHandler).Config
	if config.AckPolicy != jetstream.AckExplicitPolicy {
		t.Errorf("AckPolicy = %v, want explicit", config.AckPolicy)
	}
	if config.AckWait != 7*time.Second || config.MaxDeliver != 3 {
		t.Errorf("AckWait %v MaxDeliver %d, want 7s 3", config.AckWait, config.MaxDeliver)
	}
	if config.FilterSubject != testSubject {
		t.Errorf("FilterSubject = %q, want %q", config.FilterSubject, testSubject)
	}
}

func TestSubscribeDurableIgnoresSettingsOfOtherStreams(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, 7*time.Second, 3)
	otherStream := JetStreamOptions{StreamName: "OTHER_EVENTS", Subjects: []string{"other.events"}}
	if err := natsHandler.EnsureStream(context.Background(), otherStream); err != nil {
		t.Fatalf("EnsureStream %s: %v", otherStream.StreamName, err)
	}
	subscribeToChannel(t, natsHandler, ack(t))

	config := testConsumerInfo(t, natsHandler).Config
	if config.AckWait != 7*time.Second || config.MaxDeliver != 3 {
		t.Errorf("AckWait %v MaxDeliver %d, want 7s 3", config.AckWait, config.MaxDeliver)
	}
}

func TestSubscribeDurableNakRedelivers(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, 0, 0)
	deliveries := 0
	received := subscribeToChannel(t, natsHandler, func(message *broker.DurableMessage) {
		deliveries++
		if deliveries == 1 {
			_ = message.Nak(0) // transient failure, redeliver now
			return
		}
		_ = message.Ack()
	})

	publishNamed(t, natsHandler, "pod-a")

	first := receiveMessage(t, received)
	second := receiveMessage(t, received)
	if objectName(first) != "pod-a" || objectName(second) != "pod-a" {
		t.Errorf("got %q then %q, want pod-a twice", objectName(first), objectName(second))
	}
}

func TestSubscribeDurableStopsAfterMaxDeliver(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, 0, 2)
	received := subscribeToChannel(t, natsHandler, func(message *broker.DurableMessage) {
		_ = message.Nak(0) // always fail
	})

	publishNamed(t, natsHandler, "poison")

	receiveMessage(t, received)
	receiveMessage(t, received)
	expectNoMessage(t, received, time.Second)
}

func TestSubscribeDurableTermStopsRedelivery(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, 500*time.Millisecond, 0)
	received := subscribeToChannel(t, natsHandler, func(message *broker.DurableMessage) {
		_ = message.Term("permanent failure")
	})

	publishNamed(t, natsHandler, "pod-a")

	receiveMessage(t, received)
	expectNoMessage(t, received, 1500*time.Millisecond) // three AckWait periods
}

func TestSubscribeDurableResumesWithSameDurableName(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, 0, 0)

	subscription, err := natsHandler.SubscribeDurable(context.Background(), testSubject, testDurableName,
		func(message *broker.DurableMessage) { _ = message.Ack() })
	if err != nil {
		t.Fatalf("SubscribeDurable: %v", err)
	}
	publishNamed(t, natsHandler, "before-restart")
	deadline := time.Now().Add(receiveTimeout)
	for testConsumerInfo(t, natsHandler).AckFloor.Consumer < 1 {
		if time.Now().After(deadline) {
			t.Fatal("first message was not acked")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := subscription.Unsubscribe(); err != nil {
		t.Fatalf("Unsubscribe: %v", err)
	}

	publishNamed(t, natsHandler, "while-stopped")
	received := subscribeToChannel(t, natsHandler, ack(t))

	if name := objectName(receiveMessage(t, received)); name != "while-stopped" {
		t.Fatalf("first message after resubscribe = %q, want while-stopped", name)
	}
	expectNoMessage(t, received, 500*time.Millisecond)
}

func TestSubscribeDurableTermsInvalidPayload(t *testing.T) {
	natsHandler := newTestHandler(t, true)
	ensureTestStream(t, natsHandler, 0, 0)
	received := subscribeToChannel(t, natsHandler, ack(t))

	if err := natsHandler.nc.Publish(testSubject, []byte("not json")); err != nil {
		t.Fatalf("publish invalid payload: %v", err)
	}
	publishNamed(t, natsHandler, "pod-a")

	if name := objectName(receiveMessage(t, received)); name != "pod-a" {
		t.Fatalf("handler got %q, want only the valid message pod-a", name)
	}
	waitForAcks(t, natsHandler)
	if pending := testConsumerInfo(t, natsHandler).NumAckPending; pending != 0 {
		t.Errorf("NumAckPending = %d, want 0 (invalid payload terminated)", pending)
	}
}
