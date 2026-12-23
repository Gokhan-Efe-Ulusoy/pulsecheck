// Package discord delivers PulseCheck notification events to a Discord webhook
// through the hardened httpsender transport.
//
// Messages are plain text by default. Mentions are always suppressed with
// allowed_mentions.parse=[], and an optional rich embed can be selected. The
// webhook URL is treated as a secret: it never appears in errors or in any
// String/GoString rendering.
package discord

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/httpsender"
)

// Discord limits. Bodies are truncated to these rune counts so a valid event
// can never be rejected for being oversized.
const (
	maxContentRunes          = 2000
	maxEmbedTitleRunes       = 256
	maxEmbedDescriptionRunes = 4096
	maxEmbedFieldValueRunes  = 1024

	openedColor   = 0xE74C3C
	resolvedColor = 0x2ECC71
)

// Options configures one Discord webhook channel.
type Options struct {
	ID string
	// WebhookURL is the full Discord webhook URL. It is sensitive.
	WebhookURL string
	// Embeds renders a rich embed instead of a plain content message.
	Embeds bool
	// AllowPrivateNetworks lifts the default block on internal destinations.
	AllowPrivateNetworks bool
	// AllowPlaintext permits plaintext http:// webhooks. It never disables
	// TLS certificate verification, which requires InsecureSkipVerify.
	AllowPlaintext bool
	// InsecureSkipVerify disables TLS certificate verification for https://
	// webhooks. It never permits plaintext HTTP. TLS 1.2 remains the minimum.
	InsecureSkipVerify bool
	// Timeout is an optional hard cap. Zero relies on the dispatcher's context.
	Timeout time.Duration
	// RootCAs optionally replaces the system trust store.
	RootCAs *x509.CertPool
	// Sender is injectable for tests. When nil, a hardened sender is created.
	Sender httpsender.Doer
}

// String renders the options without exposing the webhook URL.
func (o Options) String() string {
	return fmt.Sprintf("discord.Options(id=%q, webhook_url=[REDACTED], embeds=%t, allow_private_networks=%t, allow_plaintext=%t, insecure_skip_verify=%t, timeout=%s)",
		o.ID, o.Embeds, o.AllowPrivateNetworks, o.AllowPlaintext, o.InsecureSkipVerify, o.Timeout)
}

// GoString implements fmt.GoStringer for %#v formatting.
func (o Options) GoString() string { return o.String() }

// Discord is one Discord webhook channel.
type Discord struct {
	id     string
	url    string
	embeds bool
	sender httpsender.Doer
}

var _ notify.Channel = (*Discord)(nil)

// New validates the webhook URL and builds the hardened transport unless a
// sender is injected.
func New(opts Options) (*Discord, error) {
	if opts.ID == "" || opts.ID != strings.TrimSpace(opts.ID) {
		return nil, errors.New("discord: id must be non-empty and must not have surrounding whitespace")
	}
	if opts.Timeout < 0 {
		return nil, errors.New("discord: timeout must not be negative")
	}
	if err := httpsender.ValidateURL(opts.WebhookURL, opts.AllowPlaintext); err != nil {
		return nil, fmt.Errorf("discord: invalid webhook URL: %w", err)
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

	return &Discord{
		id:     opts.ID,
		url:    opts.WebhookURL,
		embeds: opts.Embeds,
		sender: sender,
	}, nil
}

// ID returns the stable channel identifier used by the outbox.
func (d *Discord) ID() string {
	if d == nil {
		return ""
	}
	return d.id
}

// String renders the channel without exposing the webhook URL.
func (d *Discord) String() string {
	if d == nil {
		return "discord(<nil>)"
	}
	return fmt.Sprintf("discord(id=%q, webhook_url=[REDACTED], embeds=%t)", d.id, d.embeds)
}

// GoString implements fmt.GoStringer for %#v formatting.
func (d *Discord) GoString() string { return d.String() }

// Send delivers one notification event as a Discord webhook message. Mentions
// are suppressed, and transport and HTTP outcomes map onto the dispatcher's
// retry classification.
func (d *Discord) Send(ctx context.Context, event notify.Event) error {
	if ctx == nil {
		return notify.Permanent(errors.New("discord: context is required"))
	}
	if d == nil || d.sender == nil {
		return notify.Permanent(errors.New("discord: channel is not initialized"))
	}
	if err := event.Validate(); err != nil {
		return notify.Permanent(fmt.Errorf("discord: invalid event: %w", err))
	}

	body, err := d.render(event)
	if err != nil {
		return notify.Permanent(fmt.Errorf("discord: encode message: %w", err))
	}

	resp, err := d.sender.Do(ctx, httpsender.Request{
		Method: http.MethodPost,
		URL:    d.url,
		Header: http.Header{
			"Content-Type": {"application/json"},
			"User-Agent":   {"PulseCheck"},
		},
		Body: body,
	})
	if err != nil {
		return classify(err)
	}
	if resp == nil {
		return notify.Transient(errors.New("discord: transport returned no response"))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return notify.Permanent(fmt.Errorf("discord: unexpected HTTP status %d", resp.StatusCode))
	}
	return nil
}

type message struct {
	Content         string          `json:"content,omitempty"`
	AllowedMentions allowedMentions `json:"allowed_mentions"`
	Embeds          []embed         `json:"embeds,omitempty"`
}

type allowedMentions struct {
	// Parse is always a non-nil empty slice so it marshals as [], suppressing
	// every @mention, @role, and @everyone ping.
	Parse []string `json:"parse"`
}

type embed struct {
	Title       string       `json:"title,omitempty"`
	Description string       `json:"description,omitempty"`
	Color       int          `json:"color,omitempty"`
	Timestamp   string       `json:"timestamp,omitempty"`
	Fields      []embedField `json:"fields,omitempty"`
}

type embedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

func (d *Discord) render(event notify.Event) ([]byte, error) {
	msg := message{AllowedMentions: allowedMentions{Parse: []string{}}}
	if d.embeds {
		msg.Embeds = []embed{embedFor(event)}
	} else {
		msg.Content = truncateRunes(plainText(event), maxContentRunes)
	}
	return json.Marshal(msg)
}

func plainText(event notify.Event) string {
	var b strings.Builder
	b.WriteString(title(event))
	b.WriteString("\n")
	fmt.Fprintf(&b, "Monitor: %s (%s)\n", event.Monitor.Name, event.Monitor.ID)
	fmt.Fprintf(&b, "Status: %s -> %s\n", event.Status.Previous, event.Status.Current)
	fmt.Fprintf(&b, "Incident: %d\n", event.Incident.ID)
	fmt.Fprintf(&b, "Occurred: %s", event.OccurredAt.UTC().Format(time.RFC3339))
	if event.Summary != "" {
		b.WriteString("\n")
		b.WriteString(event.Summary)
	}
	return b.String()
}

func embedFor(event notify.Event) embed {
	return embed{
		Title:       truncateRunes(title(event), maxEmbedTitleRunes),
		Description: truncateRunes(event.Summary, maxEmbedDescriptionRunes),
		Color:       color(event.Type),
		Timestamp:   event.OccurredAt.UTC().Format(time.RFC3339),
		Fields: []embedField{
			{
				Name:   "Monitor",
				Value:  truncateRunes(fmt.Sprintf("%s (%s)", event.Monitor.Name, event.Monitor.ID), maxEmbedFieldValueRunes),
				Inline: true,
			},
			{
				Name:   "Status",
				Value:  fmt.Sprintf("%s -> %s", event.Status.Previous, event.Status.Current),
				Inline: true,
			},
			{
				Name:   "Incident",
				Value:  fmt.Sprintf("%d", event.Incident.ID),
				Inline: true,
			},
		},
	}
}

func title(event notify.Event) string {
	switch event.Type {
	case notify.EventIncidentOpened:
		return "Incident opened"
	case notify.EventIncidentResolved:
		return "Incident resolved"
	default:
		return "Incident update"
	}
}

func color(eventType notify.EventType) int {
	if eventType == notify.EventIncidentResolved {
		return resolvedColor
	}
	return openedColor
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
		after := statusErr.RetryAfter
		if hint := rateLimitHint(statusErr.Code, statusErr.Body); hint > after {
			after = hint
		}
		if after > 0 {
			return notify.WithRetryAfter(err, after)
		}
		return notify.Transient(err)
	}
	if httpsender.IsPermanent(err) {
		return notify.Permanent(err)
	}
	return notify.Transient(err)
}

// rateLimitHint reads Discord's JSON rate-limit body. The body is untrusted and
// is only used to extract a bounded retry delay.
func rateLimitHint(code int, body []byte) time.Duration {
	if code != http.StatusTooManyRequests || len(body) == 0 {
		return 0
	}
	var payload struct {
		RetryAfter *float64 `json:"retry_after"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.RetryAfter == nil {
		return 0
	}
	seconds := *payload.RetryAfter
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return 0
	}
	if seconds >= float64(httpsender.MaxRetryAfter/time.Second) {
		return httpsender.MaxRetryAfter
	}
	return time.Duration(seconds * float64(time.Second))
}

func truncateRunes(value string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) <= max {
		return value
	}
	return string([]rune(value)[:max])
}
