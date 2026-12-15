package httpsender

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Sentinel errors returned by this package. They deliberately carry no URL,
// header value, request body, response body, or resolved address: callers may
// persist or log Error() safely.
var (
	ErrInvalidRequest      = errors.New("httpsender: invalid request")
	ErrUnsupportedScheme   = errors.New("httpsender: unsupported URL scheme")
	ErrURLNotAllowed       = errors.New("httpsender: URL is not allowed")
	ErrBlockedAddress      = errors.New("httpsender: destination address is not allowed")
	ErrRedirectNotFollowed = errors.New("httpsender: redirects are not followed")
	ErrTimeout             = errors.New("httpsender: request timed out")
	ErrCanceled            = errors.New("httpsender: request canceled")
	ErrDNS                 = errors.New("httpsender: DNS lookup failed")
	ErrDNSNotFound         = errors.New("httpsender: host was not found")
	ErrConnect             = errors.New("httpsender: connection failed")
	ErrTLS                 = errors.New("httpsender: TLS handshake failed")
	ErrTLSVerification     = errors.New("httpsender: TLS certificate verification failed")
	ErrTransport           = errors.New("httpsender: request failed")
)

// StatusError describes a non-2xx HTTP response. Body is a bounded copy of the
// response body intended for an adapter-specific parser; it is untrusted and
// must never be logged. Error, String, and GoString intentionally omit it.
type StatusError struct {
	Code       int
	RetryAfter time.Duration
	Body       []byte
}

// Error implements error without exposing the response body.
func (e *StatusError) Error() string {
	if e == nil {
		return "httpsender: endpoint request failed"
	}
	return fmt.Sprintf("httpsender: endpoint returned HTTP %d", e.Code)
}

// String implements fmt.Stringer. It redacts the response body.
func (e *StatusError) String() string {
	if e == nil {
		return "httpsender.StatusError(<nil>)"
	}
	return fmt.Sprintf("httpsender.StatusError(code=%d, retry_after=%s, body_bytes=%d)",
		e.Code, e.RetryAfter, len(e.Body))
}

// GoString implements fmt.GoStringer for %#v formatting.
func (e *StatusError) GoString() string { return e.String() }

// Retryable reports whether retrying the same request can succeed without a
// configuration change. 501 and 505 mean the endpoint does not implement the
// request and are treated as terminal even though they are 5xx.
func (e *StatusError) Retryable() bool {
	if e == nil {
		return false
	}
	switch {
	case e.Code == http.StatusRequestTimeout,
		e.Code == http.StatusTooEarly,
		e.Code == http.StatusTooManyRequests:
		return true
	case e.Code >= 500 && e.Code <= 599 &&
		e.Code != http.StatusNotImplemented &&
		e.Code != http.StatusHTTPVersionNotSupported:
		return true
	default:
		return false
	}
}

// Permanent reports whether the response is a terminal failure.
func (e *StatusError) Permanent() bool {
	return e != nil && !e.Retryable()
}

// IsPermanent reports whether err is a terminal failure. Unknown errors are
// treated as transient so a network blip is retried.
func IsPermanent(err error) bool {
	if err == nil {
		return false
	}
	var statusErr *StatusError
	if errors.As(err, &statusErr) {
		return statusErr.Permanent()
	}
	switch {
	case errors.Is(err, ErrInvalidRequest),
		errors.Is(err, ErrUnsupportedScheme),
		errors.Is(err, ErrURLNotAllowed),
		errors.Is(err, ErrBlockedAddress),
		errors.Is(err, ErrRedirectNotFollowed),
		errors.Is(err, ErrDNSNotFound),
		errors.Is(err, ErrTLSVerification):
		return true
	default:
		return false
	}
}
