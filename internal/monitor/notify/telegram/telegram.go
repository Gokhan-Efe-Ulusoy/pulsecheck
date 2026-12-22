// Package telegram delivers PulseCheck notification events to a Telegram chat
// through the hardened httpsender transport.
//
// Messages are plain text and never set parse_mode. The bot token is treated as
// a secret: it is embedded in the request URL but never appears in errors or in
// any String/GoString rendering.
package telegram

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/httpsender"
)

const (
	defaultAPIBase = "https://api.telegram.org"
	// maxTextRunes is Telegram's sendMessage text limit.
	maxTextRunes = 4096
)

// Options configures one Telegram chat channel.
type Options struct {
	ID string
	// Token is the bot token. It is sensitive.
	Token string
	// ChatID accepts a numeric chat ID (integer or numeric string) or a channel
	// username in the form @name. It is normalized by NormalizeChatID.
	ChatID any
	// APIBase overrides https://api.telegram.org. It is intended for tests and
	// self-hosted proxies.
	APIBase string
	// AllowPrivateNetworks lifts the default block on internal destinations.
	AllowPrivateNetworks bool
	// AllowPlaintext permits a plaintext http:// API base. It never disables
	// TLS certificate verification, which requires InsecureSkipVerify.
	AllowPlaintext bool
	// InsecureSkipVerify disables TLS certificate verification for https://
	// API bases. It never permits plaintext HTTP. TLS 1.2 remains the minimum.
	InsecureSkipVerify bool
	// Timeout is an optional hard cap. Zero relies on the dispatcher's context.
	Timeout time.Duration
	// RootCAs optionally replaces the system trust store.
	RootCAs *x509.CertPool
	// Sender is injectable for tests. When nil, a hardened sender is created.
	Sender httpsender.Doer
}

// String renders the options without exposing the bot token or chat ID.
func (o Options) String() string {
	return fmt.Sprintf("telegram.Options(id=%q, token=[REDACTED], chat_id=[REDACTED], allow_private_networks=%t, allow_plaintext=%t, insecure_skip_verify=%t, timeout=%s)",
		o.ID, o.AllowPrivateNetworks, o.AllowPlaintext, o.InsecureSkipVerify, o.Timeout)
}

// GoString implements fmt.GoStringer for %#v formatting.
func (o Options) GoString() string { return o.String() }

// Telegram is one Telegram chat channel.
type Telegram struct {
	id     string
	url    string
	chatID string
	sender httpsender.Doer
}

var _ notify.Channel = (*Telegram)(nil)

// New validates the token, chat ID, and API base, then builds the hardened
// transport unless a sender is injected.
func New(opts Options) (*Telegram, error) {
	if opts.ID == "" || opts.ID != strings.TrimSpace(opts.ID) {
		return nil, errors.New("telegram: id must be non-empty and must not have surrounding whitespace")
	}
	if opts.Timeout < 0 {
		return nil, errors.New("telegram: timeout must not be negative")
	}
	token, err := validateToken(opts.Token)
	if err != nil {
		return nil, err
	}
	chatID, err := NormalizeChatID(opts.ChatID)
	if err != nil {
		return nil, err
	}

	base := opts.APIBase
	if base == "" {
		base = defaultAPIBase
	}
	base = strings.TrimRight(base, "/")
	if err := httpsender.ValidateURL(base, opts.AllowPlaintext); err != nil {
		return nil, fmt.Errorf("telegram: invalid API base: %w", err)
	}
	// The API base is a prefix, not an endpoint: a query or fragment would
	// corrupt the constructed sendMessage URL.
	if strings.ContainsAny(base, "?#") {
		return nil, errors.New("telegram: API base must not contain a query or fragment")
	}

	sender := opts.Sender
	if sender == nil {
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

	return &Telegram{
		id:     opts.ID,
		url:    base + "/bot" + token + "/sendMessage",
		chatID: chatID,
		sender: sender,
	}, nil
}

// ID returns the stable channel identifier used by the outbox.
func (t *Telegram) ID() string {
	if t == nil {
		return ""
	}
	return t.id
}

// String renders the channel without exposing the bot token or chat ID.
func (t *Telegram) String() string {
	if t == nil {
		return "telegram(<nil>)"
	}
	return fmt.Sprintf("telegram(id=%q, token=[REDACTED], chat_id=[REDACTED])", t.id)
}

// GoString implements fmt.GoStringer for %#v formatting.
func (t *Telegram) GoString() string { return t.String() }

// Send delivers one notification event as a plain text Telegram message. The
// request never sets parse_mode, and transport and HTTP outcomes map onto the
// dispatcher's retry classification.
func (t *Telegram) Send(ctx context.Context, event notify.Event) error {
	if ctx == nil {
		return notify.Permanent(errors.New("telegram: context is required"))
	}
	if t == nil || t.sender == nil {
		return notify.Permanent(errors.New("telegram: channel is not initialized"))
	}
	if err := event.Validate(); err != nil {
		return notify.Permanent(fmt.Errorf("telegram: invalid event: %w", err))
	}

	body, err := json.Marshal(message{
		ChatID:                t.chatIDValue(),
		Text:                  truncateRunes(plainText(event), maxTextRunes),
		DisableWebPagePreview: true,
	})
	if err != nil {
		return notify.Permanent(fmt.Errorf("telegram: encode message: %w", err))
	}

	resp, err := t.sender.Do(ctx, httpsender.Request{
		Method:          http.MethodPost,
		URL:             t.url,
		Header:          http.Header{"Content-Type": {"application/json"}},
		Body:            body,
		ReadSuccessBody: true,
	})
	if err != nil {
		return classify(err)
	}
	if resp == nil {
		return notify.Transient(errors.New("telegram: transport returned no response"))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return notify.Permanent(fmt.Errorf("telegram: unexpected HTTP status %d", resp.StatusCode))
	}
	if resp.BodyTruncated {
		return notify.Transient(errors.New("telegram: response body is missing or too large"))
	}
	return checkAPIResponse(resp.Body)
}

// telegramResponse is the bounded subset of Telegram's Bot API envelope that
// decides success and retry classification. The free-form description is
// deliberately ignored so untrusted response text can never reach errors or
// logs.
type telegramResponse struct {
	OK         bool `json:"ok"`
	ErrorCode  int  `json:"error_code"`
	Parameters *struct {
		RetryAfter *int64 `json:"retry_after"`
	} `json:"parameters"`
}

// checkAPIResponse treats a 2xx response as success only when Telegram's JSON
// envelope reports ok:true. A missing, oversized, or malformed envelope is
// retryable; an explicit ok:false error is classified from error_code and the
// structured retry_after hint, never from response text.
func checkAPIResponse(body []byte) error {
	if len(body) == 0 || len(body) > httpsender.MaxResponseBodyBytes {
		return notify.Transient(errors.New("telegram: response body is missing or too large"))
	}
	var payload telegramResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return notify.Transient(errors.New("telegram: response is not a valid Telegram API response"))
	}
	if payload.OK {
		return nil
	}
	err := errors.New("telegram: Telegram API rejected the message")
	if payload.ErrorCode > 0 {
		err = fmt.Errorf("telegram: Telegram API error code %d", payload.ErrorCode)
	}
	if apiErrorPermanent(payload.ErrorCode) {
		return notify.Permanent(err)
	}
	if hint := parametersRetryAfter(payload); hint > 0 {
		return notify.WithRetryAfter(err, hint)
	}
	return notify.Transient(err)
}

func apiErrorPermanent(code int) bool {
	switch {
	case code == http.StatusRequestTimeout,
		code == http.StatusTooEarly,
		code == http.StatusTooManyRequests:
		return false
	case code >= 500 && code <= 599 &&
		code != http.StatusNotImplemented &&
		code != http.StatusHTTPVersionNotSupported:
		return false
	case code >= 400 && code <= 499:
		return true
	case code == http.StatusNotImplemented, code == http.StatusHTTPVersionNotSupported:
		return true
	default:
		return false
	}
}

func parametersRetryAfter(payload telegramResponse) time.Duration {
	if payload.Parameters == nil || payload.Parameters.RetryAfter == nil {
		return 0
	}
	seconds := *payload.Parameters.RetryAfter
	if seconds <= 0 {
		return 0
	}
	if maxSeconds := int64(httpsender.MaxRetryAfter / time.Second); seconds > maxSeconds {
		return httpsender.MaxRetryAfter
	}
	return time.Duration(seconds) * time.Second
}

type message struct {
	ChatID                any    `json:"chat_id"`
	Text                  string `json:"text"`
	DisableWebPagePreview bool   `json:"disable_web_page_preview"`
}

// chatIDValue sends numeric IDs as JSON numbers and @usernames as strings, the
// two forms Telegram accepts.
func (t *Telegram) chatIDValue() any {
	if strings.HasPrefix(t.chatID, "@") {
		return t.chatID
	}
	if number, err := parseChatIDNumber(t.chatID); err == nil {
		return number
	}
	return t.chatID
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

func validateToken(token string) (string, error) {
	if token == "" || token != strings.TrimSpace(token) {
		return "", errors.New("telegram: bot token is required and must not have surrounding whitespace")
	}
	if len(token) > 512 {
		return "", errors.New("telegram: bot token is too long")
	}
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == ':',
			r == '_',
			r == '-':
		default:
			return "", errors.New("telegram: bot token contains an invalid character")
		}
	}
	return token, nil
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

// rateLimitHint reads Telegram's bounded error body. Only the structured
// parameters.retry_after value is used; free-form text is ignored.
func rateLimitHint(code int, body []byte) time.Duration {
	if code != http.StatusTooManyRequests || len(body) == 0 {
		return 0
	}
	var payload struct {
		Parameters struct {
			RetryAfter *int64 `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Parameters.RetryAfter == nil {
		return 0
	}
	seconds := *payload.Parameters.RetryAfter
	if seconds <= 0 {
		return 0
	}
	if maxSeconds := int64(httpsender.MaxRetryAfter / time.Second); seconds > maxSeconds {
		return httpsender.MaxRetryAfter
	}
	return time.Duration(seconds) * time.Second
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
