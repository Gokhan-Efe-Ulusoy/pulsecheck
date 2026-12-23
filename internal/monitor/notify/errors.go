package notify

import (
	"errors"
	"time"
)

// DeliveryError classifies a channel failure. By default every error is
// transient so an unknown network failure is retried; adapters must opt into a
// terminal result with Permanent. RetryAfter can carry a server rate-limit
// hint without blocking a worker.
type DeliveryError struct {
	err        error
	permanent  bool
	retryAfter time.Duration
}

// Error implements error.
func (e *DeliveryError) Error() string {
	if e == nil || e.err == nil {
		return "notify: delivery failed"
	}
	return e.err.Error()
}

// Unwrap exposes the underlying adapter error.
func (e *DeliveryError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// IsPermanent reports whether the delivery must not be retried.
func (e *DeliveryError) IsPermanent() bool {
	return e != nil && e.permanent
}

// RetryAfterDuration returns the optional server-provided retry hint.
func (e *DeliveryError) RetryAfterDuration() time.Duration {
	if e == nil || e.retryAfter < 0 {
		return 0
	}
	return e.retryAfter
}

// Permanent marks err as a terminal delivery failure. A nil error stays nil.
func Permanent(err error) error {
	return classify(err, true, 0)
}

// Transient marks err as retryable. It is the default, but the explicit form
// makes adapter intent clear. A nil error stays nil.
func Transient(err error) error {
	return classify(err, false, 0)
}

// WithRetryAfter attaches a non-negative retry hint to err. Existing
// classification (permanent or transient) is preserved.
func WithRetryAfter(err error, after time.Duration) error {
	if after < 0 {
		after = 0
	}
	return classify(err, false, after)
}

func classify(err error, permanent bool, after time.Duration) error {
	if err == nil {
		return nil
	}
	existingPermanent, existingAfter := classifyDeliveryError(err)
	if permanent {
		existingPermanent = true
	}
	if after <= 0 {
		after = existingAfter
	}
	if after < 0 {
		after = 0
	}
	return &DeliveryError{err: err, permanent: existingPermanent, retryAfter: after}
}

// classifyDeliveryError returns the terminal flag and retry hint. Plain errors
// are transient by default.
func classifyDeliveryError(err error) (bool, time.Duration) {
	if err == nil {
		return false, 0
	}
	var deliveryErr *DeliveryError
	if errors.As(err, &deliveryErr) {
		return deliveryErr.IsPermanent(), deliveryErr.RetryAfterDuration()
	}
	return false, 0
}
