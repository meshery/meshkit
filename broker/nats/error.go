package nats

import (
	"github.com/meshery/meshkit/errors"
)

const (
	ErrConnectCode = "meshkit-11118"
	// Deprecated: the NATS broker no longer uses nats.EncodedConn,
	// so this code is not returned anymore. It is kept for compatibility
	// and meshkit-11119 must not be reused for another error.
	ErrEncodedConnCode          = "meshkit-11119"
	ErrPublishCode              = "meshkit-11120"
	ErrPublishRequestCode       = "meshkit-11121"
	ErrQueueSubscribeCode       = "meshkit-11122"
	ErrUnsubscribeCode          = "meshkit-11359"
	ErrEnsureStreamCode         = "meshkit-11354"
	ErrPublishDurableCode       = "meshkit-11355"
	ErrJetStreamUnavailableCode = "meshkit-11356"
	ErrSubscribeDurableCode     = "meshkit-11357"
)

func ErrConnect(err error) error {
	return errors.New(ErrConnectCode, errors.Alert, []string{"Connection to broker failed"}, []string{err.Error()}, []string{"Endpoint might not be reachable"}, []string{"Make sure the NATS endpoint is reachable"})
}

// ErrEncodedConn is the error when an encoded connection to the broker fails.
//
// Deprecated: the NATS broker no longer uses nats.EncodedConn,
// so nothing returns this error. It is kept for compatibility.
func ErrEncodedConn(err error) error {
	return errors.New(ErrEncodedConnCode, errors.Alert, []string{"Encoding connection failed with broker"}, []string{err.Error()}, []string{"Endpoint might not be reachable"}, []string{"Make sure the NATS endpoint is reachable"})
}
func ErrPublish(err error) error {
	return errors.New(ErrPublishCode, errors.Alert, []string{"Publish failed"}, []string{err.Error()}, []string{"NATS is unhealthy"}, []string{"Make sure NATS is up and running"})
}
func ErrPublishRequest(err error) error {
	return errors.New(ErrPublishRequestCode, errors.Alert, []string{"Publish request failed"}, []string{err.Error()}, []string{"NATS is unhealthy"}, []string{"Make sure NATS is up and running"})
}
func ErrQueueSubscribe(err error) error {
	return errors.New(ErrQueueSubscribeCode, errors.Alert, []string{"Subscription failed"}, []string{err.Error()}, []string{"NATS is unhealthy"}, []string{"Make sure NATS is up and running"})
}
func ErrUnsubscribe(err error) error {
	return errors.New(ErrUnsubscribeCode, errors.Alert, []string{"Unsubscribe failed"}, []string{err.Error()}, []string{"NATS is unhealthy"}, []string{"Make sure NATS is up and running"})
}
func ErrEnsureStream(err error) error {
	return errors.NewV2(ErrEnsureStreamCode, errors.Alert,
		[]string{"Ensure stream failed"},
		[]string{err.Error()},
		[]string{"NATS is unhealthy", "The stream configuration conflicts with an existing stream"},
		[]string{"Make sure NATS is up and running", "Check the existing stream configuration"},
		nil)
}
func ErrPublishDurable(err error) error {
	return errors.NewV2(ErrPublishDurableCode, errors.Alert,
		[]string{"Durable publish failed"},
		[]string{err.Error()},
		[]string{"NATS is unhealthy", "The publish timed out before the stream stored the message"},
		[]string{"Make sure NATS is up and running", "Retry the publish with the same idempotency key. Without a key, a retry can store the message twice"},
		nil)
}

// errors.None because a broker without JetStream is a normal setup, not a fault
// Callers should fall back to Publish and log the fallback once.
func ErrJetStreamUnavailable(err error) error {
	return errors.NewV2(ErrJetStreamUnavailableCode, errors.None,
		[]string{"JetStream is unavailable"},
		[]string{err.Error()},
		[]string{"JetStream is not enabled on the NATS server", "The stream has not been created yet"},
		[]string{"Enable JetStream on the broker", "Create the stream with EnsureStream before publishing or subscribing"},
		nil)
}

func ErrSubscribeDurable(err error) error {
	return errors.NewV2(ErrSubscribeDurableCode, errors.Alert,
		[]string{"Durable subscribe failed"},
		[]string{err.Error()},
		[]string{"NATS is unhealthy", "The consumer configuration conflicts with an existing consumer of the same name"},
		[]string{"Make sure NATS is up and running", "Check the existing consumer configuration or use another durable name"},
		nil)
}

func IsJetStreamUnavailable(err error) bool {
	return errors.GetCode(err) == ErrJetStreamUnavailableCode
}
