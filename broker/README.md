# broker

`broker` defines the message-broker abstraction used across the Meshery
ecosystem (Meshery Server, MeshSync, adapters). Producers publish and consumers
subscribe through the `Handler` interface, decoupling callers from the concrete
transport.

Two implementations ship with MeshKit:

- **`broker/nats`** — a NATS-backed handler (`Nats`) used in cluster deployments,
  where MeshSync publishes discovery events to Meshery Broker (NATS) and Meshery
  Server consumes them.
- **`broker/channel`** — an in-process handler (`ChannelBrokerHandler`) backed by
  Go channels, used for embedded/library mode and tests, with no external broker.

## Handler interface

```go
type Handler interface {
	Publish(subject string, message *Message) error
	PublishWithChannel(subject string, msgch chan *Message) error
	Subscribe(subject, queue string, message []byte) error
	SubscribeWithChannel(subject, queue string, msgch chan *Message) error
	Unsubscribe(subject string) error
	Info() string
	DeepCopyObject() Handler
	DeepCopyInto(Handler)
	IsEmpty() bool
	CloseConnection()
	ConnectedEndpoints() []string
	IsConnected() bool
}
```

## Unsubscribe

`Unsubscribe(subject string) error` tears down **every** subscription previously
created for `subject` (across all queue groups) and releases the resources they
hold: for the NATS handler the underlying `nats.Subscription`(s); for the channel
handler the per-queue delivery channels (which ends the goroutines started by
`SubscribeWithChannel`).

For NATS subscriptions created by `SubscribeWithChannel` (not
`SubscribeDurable`), both `Unsubscribe` and `CloseConnection` serialize setup
and teardown, cancel each tracked subscription's callback context, and wait for
callbacks already in flight to finish. A callback blocked sending to `msgch` is
released, and no callback sends to `msgch` after `Unsubscribe` (even across
concurrent callers for the same subject) or `CloseConnection` returns. After
`Unsubscribe`, the NATS connection stays usable so a later
`SubscribeWithChannel` on the same subject starts cleanly.

It is:

- a **no-op** for a subject with no active subscriptions (including a
  nil/uninitialized connection), and
- **safe to call more than once**.

### When to call it

Long-lived, request-scoped subscriptions must be torn down when the request ends,
or the subscription and its delivery goroutine leak for the lifetime of the
process. The canonical case is an interactive session (exec, log stream) keyed by
a unique subject:

```go
subject := fmt.Sprintf("input.%s", sessionID)
if err := handler.SubscribeWithChannel(subject, connName, msgCh); err != nil {
	return err
}
defer handler.Unsubscribe(subject) // release the subscription on session teardown
```

Subscriptions that live for the whole process (a server's long-running consumer)
do not need explicit unsubscription; `CloseConnection` tears everything down,
and for durable consumers it waits for each in-flight handler to finish before
closing the connection.

## Durable delivery (JetStream)

`Publish` on core NATS is fire-and-forget: a message sent while no subscriber is
running is lost. The NATS handler can also deliver through a NATS JetStream
**stream**, which stores messages on disk until they expire by age or size,
whether or not a consumer has read them.

Durable delivery is an **optional capability**, not part of `Handler`. Callers
discover it with a type assertion and fall back to `Publish` or
`SubscribeWithChannel` when it is missing (the channel handler does not
implement it):

```go
type DurablePublisher interface {
	PublishDurable(ctx context.Context, subject string, message *Message, idempotencyKey string) error
}

type DurableSubscriber interface {
	SubscribeDurable(ctx context.Context, subject, durableName string, handler func(*DurableMessage)) (Subscription, error)
}
```

### Setup: create the stream first

A stream must exist before anything is published to its subjects. Messages
published earlier are not stored. Call `EnsureStream` once at startup. It
creates the stream or updates its configuration, so several services can call
it safely. Use the comma-ok type assertion: the channel handler is not a
`*nats.Nats` and a broker without JetStream is a supported setup.

```go
streamReady := false
if natsHandler, ok := handler.(*nats.Nats); ok {
	err := natsHandler.EnsureStream(ctx, nats.JetStreamOptions{
		StreamName: "MESHSYNC_EVENTS",
		Subjects:   []string{"meshery.meshsync.core"},
	})
	switch {
	case err == nil:
		streamReady = true
	case nats.IsJetStreamUnavailable(err):
		// no JetStream on this broker: keep using Publish
	default:
		return err // a real misconfiguration, report it
	}
}
```

Zero-valued options use these defaults: file storage, limits retention,
discard-old, `MaxAge` 24h, `MaxBytes` 256 MiB, `Replicas` 1, `Duplicates` 2m
(capped at `MaxAge`, since the server rejects a dedup window longer than the
retention). An explicit `Duplicates` longer than `MaxAge` is capped too and
`EnsureStream` logs a warning with the requested and applied values.

`EnsureStream` also stores, in the stream metadata, the settings that
`SubscribeDurable` gives the consumers it creates on that stream. Every service
that subscribes reads them from the stream, whether or not it called
`EnsureStream` itself:

| Option | Default | Meaning |
|---|---|---|
| `AckWait` | 30s | How long the server waits for `Ack`, `Nak` or `Term` before it redelivers |
| `MaxDeliver` | 10 | Deliveries per message, the first one included |
| `DLQSubject` | empty (no DLQ) | Subject that receives the messages that failed for good |

A zero or negative `AckWait` or `MaxDeliver` gets the default, so
`MaxDeliver` is always bounded. A stream that `EnsureStream` did not create
gets the defaults. A running subscription keeps the settings it read when it
started, so subscribe again to apply new ones.

### Publishing

```go
publisher, ok := handler.(broker.DurablePublisher)
if !ok || !streamReady {
	return handler.Publish(subject, message) // core NATS fallback
}
key := uid + "|" + resourceVersion + "|" + string(eventType)
err := publisher.PublishDurable(ctx, subject, message, key)
if nats.IsJetStreamUnavailable(err) {
	return handler.Publish(subject, message) // log the fallback once
}
return err
```

- `PublishDurable` returns once the stream has stored the message.
- `idempotencyKey` is sent as `Nats-Msg-Id`. A repeated key within the stream's
  `Duplicates` window is stored once and still returns `nil`. An empty key turns
  this off. The key covers publisher retries only, not consumer redelivery, so
  consumers must still be idempotent.
- Only call it after `EnsureStream` succeeded. Without a stream, a core
  subscriber on the same subject receives the message but never acknowledges
  it and the call times out with `ErrPublishDurable`.

### Consuming

```go
subscriber, ok := handler.(broker.DurableSubscriber)
if !ok {
	return handler.SubscribeWithChannel(subject, queue, messages) // core NATS fallback
}
subscription, err := subscriber.SubscribeDurable(ctx, subject, "meshery-server",
	func(message *broker.DurableMessage) {
		if err := store(message.Message); err != nil {
			_ = message.Nak(5 * time.Second) // transient, try again later
			return
		}
		_ = message.Ack()
	})
if nats.IsJetStreamUnavailable(err) {
	return handler.SubscribeWithChannel(subject, queue, messages) // no JetStream on this broker
}
if err != nil {
	return err
}
defer subscription.Drain()
```

- The consumer is **durable**: the server keeps its position under
  `durableName`. A restart with the same name resumes after the last acked
  message. A **new** name starts with the messages published after it was
  created, not with the whole stream. `durableName` must not be empty.
- Two subscribers that share a `durableName` must use the same subject. A
  different subject returns `ErrSubscribeDurable` instead of moving the
  existing consumer, even when both start at the same time. Subscribing to an
  existing consumer keeps its deliver policy.
- The handler must call exactly one of `Ack`, `Nak(delay)` or `Term(reason)` on
  every message. A message with no call is redelivered after `AckWait`. A
  handler panic is logged with its stack trace and the message is Nak'd unless
  the handler already answered it, so on its last delivery it enters the
  dead-letter path.
  Delivery is at least once, so the handler must be idempotent.
- `Unsubscribe` stops now. `Drain` first handles the messages already fetched.
  Both return once the handler call in progress has finished, so do not call
  them from inside the handler. `CloseConnection` also waits for each durable
  subscription's in-flight handler before closing the connection, so it too
  must not be called from inside a handler callback.
- `ctx` covers setup only. Errors while consuming are logged.
- If the consumer is deleted while subscribed, delivery stops and a warning is
  logged. Call `SubscribeDurable` again to recreate it. The new consumer starts
  with new messages. The full resync covers the gap.
- `handler` must not be nil.

### Dead-letter queue

When `DLQSubject` is set, `EnsureStream` also creates the stream
`<StreamName>_DLQ` on that subject. It keeps messages for 7 days and uses the
same storage and `Replicas` as the main stream. `EnsureStream` rejects a
`DLQSubject` that overlaps one of `Subjects` before it writes anything.
It creates the DLQ stream before the main stream, so the main stream never
advertises a DLQ that does not exist. A message is copied to the DLQ stream
with its original bytes and then terminated when:

- the handler calls `Term`,
- the handler calls `Nak` on the last delivery (`MaxDeliver` reached),
- the payload does not decode into a `broker.Message`.

Termination only happens when the DLQ copy succeeds. If the DLQ publish fails,
the error is returned and the message is left unacked in the primary stream, so
JetStream redelivers it after `AckWait`. That redelivery guarantee holds only
below `MaxDeliver`: JetStream does not redeliver past `MaxDeliver`, so a message
that fails to dead-letter on its last delivery stays preserved (unterminated) in
the primary stream for replay or manual recovery after the DLQ recovers, rather
than being silently terminated or lost.

The DLQ stream caps `Duplicates` at its own 7-day retention. Each copy is
logged. A handler that never answers on its last delivery is not copied: the
server drops it without telling the subscriber. Without `DLQSubject` these
messages are only terminated. Nothing in MeshKit reads the DLQ yet.

### Errors

| Error | Severity | Meaning | Caller action |
|---|---|---|---|
| `ErrJetStreamUnavailable` | None | The server has no JetStream, or no stream captures the subject | Fall back to `Publish` or `SubscribeWithChannel`. Check with `IsJetStreamUnavailable(err)` |
| `ErrEnsureStream` | Alert | JetStream is present but the stream could not be created or updated (for example a conflicting config, or more `Replicas` than servers) | Report it, do not fall back silently |
| `ErrPublishDurable` | Alert | JetStream is present but the publish failed or timed out | Retry with the same key, or report it |
| `ErrSubscribeDurable` | Alert | JetStream is present but the consumer could not be created, for example an empty `durableName` or a `durableName` already used for another subject, or the connection is closed | Fix the name or the consumer configuration, then report it |

## Tier-3 infrastructure discovery messages

For adapter-delegated Tier-3 infrastructure detection (see `meshery/meshsync#577`), `broker` exports:

- `InfraDetected` (`ObjectType = "infra-detected"`) for publishing delegated infrastructure lifecycle events in `Message.ObjectType`, using `Message.EventType` (`Add` for detected, `Delete` for removed) to distinguish state transitions.
- `InfraDiscoveryRequestEntity` (`RequestEntity = "infra-discovery"`) for targeted discovery requests in `RequestObject.Entity`.
- `DetectedInfraPayload` (`name`, `matchedCRDs`, `matchedLabels`, `clusterId`) as the typed JSON payload carried in `Message.Object` or `RequestObject.Payload`. Producers format `matchedLabels` entries as `key=value` and sort/deduplicate both `matchedCRDs` and `matchedLabels`.
