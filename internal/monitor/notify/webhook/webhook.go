// Package webhook delivers versioned PulseCheck notification payloads to a
// generic HTTP endpoint through the hardened httpsender transport.
package webhook

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/httpsender"
)

// Options configures one generic webhook channel.
//
// AllowPrivateNetworks, AllowPlaintext, and InsecureSkipVerify are independent
// opt-ins. Plaintext HTTP requires AllowPlaintext; skipping TLS certificate
// verification requires InsecureSkipVerify and never permits plaintext. None
// of them changes the TLS 1.2 minimum.
type Options struct {
	ID      string
	URL     string
	Headers http.Header
	// AllowPrivateNetworks maps to allow_private_networks.
	AllowPrivateNetworks bool
	// AllowPlaintext maps to allow_plaintext and permits http:// endpoints.
	AllowPlaintext bool
	// InsecureSkipVerify maps to insecure_skip_verify and disables TLS
	// certificate verification for https:// endpoints.
	InsecureSkipVerify bool
	// Timeout is an optional hard cap. Zero relies on the dispatcher's context.
	Timeout time.Duration
	// RootCAs optionally replaces the system trust store.
	RootCAs *x509.CertPool
	// Sender is injectable for tests. When nil, a hardened sender is created.
	Sender httpsender.Doer
}

// String renders the options without exposing the endpoint URL or header
// values.
func (o Options) String() string {
	return fmt.Sprintf("webhook.Options(id=%q, url=[REDACTED], headers=%d, allow_private_networks=%t, allow_plaintext=%t, insecure_skip_verify=%t, timeout=%s)",
		o.ID, len(o.Headers), o.AllowPrivateNetworks, o.AllowPlaintext, o.InsecureSkipVerify, o.Timeout)
}

// GoString implements fmt.GoStringer for %#v formatting.
func (o Options) GoString() string { return o.String() }

// Webhook is one generic JSON webhook channel.
type Webhook struct {
	id      string
	url     string
	headers http.Header
	sender  httpsender.Doer
}

var _ notify.Channel = (*Webhook)(nil)

// New validates the endpoint and fixed headers and builds the hardened
// transport unless a sender is injected.
func New(opts Options) (*Webhook, error) {
	if opts.ID == "" || opts.ID != strings.TrimSpace(opts.ID) {
		return nil, errors.New("webhook: id must be non-empty and must not have surrounding whitespace")
	}
	if opts.Timeout < 0 {
		return nil, errors.New("webhook: timeout must not be negative")
	}
	if err := httpsender.ValidateURL(opts.URL, opts.AllowPlaintext); err != nil {
		return nil, fmt.Errorf("webhook: invalid URL: %w", err)
	}
	// Validate the caller's map first so malformed, reserved, oversized, or
	// case-insensitively duplicated keys are still rejected rather than merged.
	// Then build a canonical map: every existing key is unique by that check, so
	// canonicalization cannot silently overwrite a conflicting user value.
	if err := httpsender.ValidateHeaders(opts.Headers); err != nil {
		return nil, fmt.Errorf("webhook: invalid headers: %w", err)
	}

	headers := make(http.Header, len(opts.Headers)+2)
	for name, values := range opts.Headers {
		canonical := http.CanonicalHeaderKey(name)
		if canonical == "" {
			return nil, fmt.Errorf("webhook: invalid headers: %w", httpsender.ErrInvalidRequest)
		}
		headers[canonical] = append(headers[canonical], values...)
	}
	if _, ok := headers["Content-Type"]; !ok {
		headers.Set("Content-Type", "application/json")
	} else {
		mediaType, _, err := mime.ParseMediaType(headers.Get("Content-Type"))
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			return nil, errors.New("webhook: Content-Type must be application/json")
		}
	}
	if _, ok := headers["User-Agent"]; !ok {
		headers.Set("User-Agent", "PulseCheck")
	}

	sender := opts.Sender
	if sender == nil {
		var err error
		sender, err = httpsender.New(httpsender.Options{
			Timeout:              opts.Timeout,
			AllowPrivateNetworks: opts.AllowPrivateNetworks,
			AllowPlaintext:       opts.AllowPlaintext,
			InsecureSkipVerify:   opts.InsecureSkipVerify,
			RootCAs:              opts.RootCAs,
		})
		if err != nil {
			return nil, err
		}
	}

	return &Webhook{
		id:      opts.ID,
		url:     opts.URL,
		headers: headers,
		sender:  sender,
	}, nil
}

// ID returns the stable channel identifier used by the outbox.
func (w *Webhook) ID() string {
	if w == nil {
		return ""
	}
	return w.id
}

// String renders the webhook without exposing the URL or header values.
func (w *Webhook) String() string {
	if w == nil {
		return "webhook(<nil>)"
	}
	return fmt.Sprintf("webhook(id=%q, url=[REDACTED], headers=%d)", w.id, len(w.headers))
}

// GoString implements fmt.GoStringer for %#v formatting.
func (w *Webhook) GoString() string { return w.String() }

// Send delivers the versioned notification payload. It honours ctx and maps
// transport and HTTP outcomes onto the dispatcher's retry classification.
func (w *Webhook) Send(ctx context.Context, event notify.Event) error {
	if ctx == nil {
		return notify.Permanent(errors.New("webhook: context is required"))
	}
	if w == nil || w.sender == nil {
		return notify.Permanent(errors.New("webhook: channel is not initialized"))
	}

	payload, err := event.Payload()
	if err != nil {
		return notify.Permanent(fmt.Errorf("webhook: encode notification: %w", err))
	}

	resp, err := w.sender.Do(ctx, httpsender.Request{
		Method: http.MethodPost,
		URL:    w.url,
		Header: w.headers,
		Body:   payload,
	})
	if err != nil {
		return classify(err)
	}
	if resp == nil {
		return notify.Transient(errors.New("webhook: transport returned no response"))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return notify.Permanent(fmt.Errorf("webhook: unexpected HTTP status %d", resp.StatusCode))
	}
	return nil
}

func classify(err error) error {
	if err == nil {
		return nil
	}
	var statusErr *httpsender.StatusError
	if errors.As(err, &statusErr) {
		if statusErr.Permanent() {
			return notify.Permanent(err)
		}
		if statusErr.RetryAfter > 0 {
			return notify.WithRetryAfter(err, statusErr.RetryAfter)
		}
		return notify.Transient(err)
	}
	if httpsender.IsPermanent(err) {
		return notify.Permanent(err)
	}
	return notify.Transient(err)
}
