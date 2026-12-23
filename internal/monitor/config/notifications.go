package config

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// Notification defaults. They mirror the dispatcher defaults in the notify
// package. The config package deliberately does not import notify: notify
// imports the store, and the store imports this package.
const (
	DefaultNotificationBatchSize       = 20
	DefaultNotificationConcurrency     = 4
	DefaultNotificationPollInterval    = 5 * time.Second
	DefaultNotificationRequestTimeout  = 10 * time.Second
	DefaultNotificationShutdownTimeout = 15 * time.Second
	DefaultNotificationMaxAttempts     = 8
	DefaultNotificationBaseRetryDelay  = 30 * time.Second
	DefaultNotificationMaxRetryDelay   = time.Hour
	DefaultNotificationJitter          = 0.2

	// MaxNotificationChannels bounds the fan-out of one incident and the
	// number of channel IDs passed to one SQL IN clause.
	MaxNotificationChannels = 32
	// MaxNotificationChannelIDLength matches the monitor ID limit.
	MaxNotificationChannelIDLength = 128

	maxNotificationURLBytes         = 4096
	maxNotificationTokenBytes       = 512
	maxNotificationChatIDBytes      = 128
	maxNotificationHeaders          = 32
	maxNotificationHeaderValueBytes = 8 * 1024
	maxNotificationHeaderTotalBytes = 64 * 1024
)

// NotificationChannelType selects one delivery adapter.
type NotificationChannelType string

// Supported notification channel types.
const (
	NotificationChannelWebhook  NotificationChannelType = "webhook"
	NotificationChannelDiscord  NotificationChannelType = "discord"
	NotificationChannelTelegram NotificationChannelType = "telegram"
)

func (t NotificationChannelType) valid() bool {
	switch t {
	case NotificationChannelWebhook, NotificationChannelDiscord, NotificationChannelTelegram:
		return true
	default:
		return false
	}
}

// Secret is a configuration value that must never appear in formatted output.
// Use Reveal only at the point where the value is handed to an adapter.
type Secret string

// String implements fmt.Stringer without exposing the value.
func (s Secret) String() string { return "[REDACTED]" }

// GoString implements fmt.GoStringer without exposing the value.
func (s Secret) GoString() string { return s.String() }

// Reveal returns the underlying value. Callers must not log or format it.
func (s Secret) Reveal() string { return string(s) }

// ChatID is a Telegram chat identifier. It is treated as sensitive because it
// identifies a private destination.
type ChatID string

// String implements fmt.Stringer without exposing the chat ID.
func (c ChatID) String() string { return "[REDACTED]" }

// GoString implements fmt.GoStringer without exposing the chat ID.
func (c ChatID) GoString() string { return c.String() }

// Value returns the normalized-or-raw chat ID for the adapter factory.
func (c ChatID) Value() string { return string(c) }

// NotificationHeader is one generic webhook request header. The value is
// sensitive and redacted from every formatting path.
type NotificationHeader struct {
	Name  string
	Value Secret
}

// String implements fmt.Stringer without exposing the header value.
func (h NotificationHeader) String() string {
	return fmt.Sprintf("%s=[REDACTED]", h.Name)
}

// GoString implements fmt.GoStringer without exposing the header value.
func (h NotificationHeader) GoString() string { return h.String() }

// NotificationChannel is one configured delivery destination. The struct is
// intentionally flat so the YAML remains readable; validation enforces which
// fields belong to which type.
type NotificationChannel struct {
	ID      string
	Type    NotificationChannelType
	Enabled bool

	Timeout              time.Duration
	AllowPrivateNetworks bool
	// AllowPlaintext and InsecureSkipVerify are independent. Enabling one
	// never enables the other.
	AllowPlaintext     bool
	InsecureSkipVerify bool

	// Discord.
	WebhookURL Secret
	Embeds     bool

	// Telegram.
	Token   Secret
	ChatID  ChatID
	APIBase string

	// Generic webhook.
	URL     Secret
	Headers []NotificationHeader
}

// String implements fmt.Stringer without exposing credentials or destinations.
func (c NotificationChannel) String() string {
	return fmt.Sprintf(
		"NotificationChannel(id=%q, type=%q, enabled=%t, timeout=%s, allow_private_networks=%t, allow_plaintext=%t, insecure_skip_verify=%t, embeds=%t, headers=%d, secrets=[REDACTED])",
		c.ID, c.Type, c.Enabled, c.Timeout, c.AllowPrivateNetworks,
		c.AllowPlaintext, c.InsecureSkipVerify, c.Embeds, len(c.Headers),
	)
}

// GoString implements fmt.GoStringer without exposing credentials.
func (c NotificationChannel) GoString() string { return c.String() }

// DispatchSettings controls the delivery loop.
type DispatchSettings struct {
	BatchSize       int
	Concurrency     int
	PollInterval    time.Duration
	RequestTimeout  time.Duration
	ShutdownTimeout time.Duration
	MaxAttempts     int
	BaseRetryDelay  time.Duration
	MaxRetryDelay   time.Duration
	Jitter          float64
}

// String implements fmt.Stringer. Dispatch settings contain no secrets.
func (d DispatchSettings) String() string {
	return fmt.Sprintf(
		"dispatch(batch_size=%d, concurrency=%d, poll_interval=%s, request_timeout=%s, shutdown_timeout=%s, max_attempts=%d, base_retry_delay=%s, max_retry_delay=%s, jitter=%.2f)",
		d.BatchSize, d.Concurrency, d.PollInterval, d.RequestTimeout,
		d.ShutdownTimeout, d.MaxAttempts, d.BaseRetryDelay, d.MaxRetryDelay,
		d.Jitter,
	)
}

// GoString implements fmt.GoStringer.
func (d DispatchSettings) GoString() string { return d.String() }

// Notifications is the optional notification section of the monitor config.
type Notifications struct {
	Dispatch DispatchSettings
	Channels []NotificationChannel
}

// String implements fmt.Stringer without exposing any channel secret.
func (n Notifications) String() string {
	return fmt.Sprintf("Notifications(dispatch=%s, channels=%d, secrets=[REDACTED])", n.Dispatch, len(n.Channels))
}

// GoString implements fmt.GoStringer without exposing any channel secret.
func (n Notifications) GoString() string { return n.String() }

type rawNotifications struct {
	Dispatch *rawDispatchSettings     `yaml:"dispatch"`
	Channels []rawNotificationChannel `yaml:"channels"`
}

type rawDispatchSettings struct {
	BatchSize       *int      `yaml:"batch_size"`
	Concurrency     *int      `yaml:"concurrency"`
	PollInterval    *Duration `yaml:"poll_interval"`
	RequestTimeout  *Duration `yaml:"request_timeout"`
	ShutdownTimeout *Duration `yaml:"shutdown_timeout"`
	MaxAttempts     *int      `yaml:"max_attempts"`
	BaseRetryDelay  *Duration `yaml:"base_retry_delay"`
	MaxRetryDelay   *Duration `yaml:"max_retry_delay"`
	Jitter          *float64  `yaml:"jitter"`
}

type rawNotificationChannel struct {
	ID      *string `yaml:"id"`
	Type    *string `yaml:"type"`
	Enabled *bool   `yaml:"enabled"`

	Timeout              Duration `yaml:"timeout"`
	AllowPrivateNetworks *bool    `yaml:"allow_private_networks"`
	AllowPlaintext       *bool    `yaml:"allow_plaintext"`
	InsecureSkipVerify   *bool    `yaml:"insecure_skip_verify"`

	WebhookURL *string `yaml:"webhook_url"`
	Embeds     *bool   `yaml:"embeds"`

	Token   *string    `yaml:"token"`
	ChatID  *rawChatID `yaml:"chat_id"`
	APIBase *string    `yaml:"api_base"`

	URL     *string             `yaml:"url"`
	Headers notificationHeaders `yaml:"headers"`
}

// rawChatID accepts a YAML string or integer. An "env:NAME" string is resolved
// during conversion so errors can name the channel index.
type rawChatID struct {
	value      string
	fromString bool
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (c *rawChatID) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return errors.New("chat_id must be a string or integer")
	}
	switch node.Tag {
	case "!!str":
		c.value = node.Value
		c.fromString = true
		return nil
	case "!!int":
		c.value = node.Value
		return nil
	default:
		return errors.New("chat_id must be a string or integer")
	}
}

// notificationHeaders decodes the optional generic-webhook header mapping.
// Values may use "env:NAME"; resolved values never appear in errors.
type notificationHeaders struct {
	entries []NotificationHeader
	set     bool
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (h *notificationHeaders) UnmarshalYAML(node *yaml.Node) error {
	h.set = true
	if node.Kind != yaml.MappingNode {
		return errors.New("headers must be a mapping of header names to values")
	}
	if len(node.Content)/2 > maxNotificationHeaders {
		return fmt.Errorf("headers must contain at most %d entries", maxNotificationHeaders)
	}

	seen := make(map[string]struct{}, len(node.Content)/2)
	entries := make([]NotificationHeader, 0, len(node.Content)/2)
	total := 0
	for i := 0; i+1 < len(node.Content); i += 2 {
		nameNode, valueNode := node.Content[i], node.Content[i+1]
		if nameNode.Kind != yaml.ScalarNode || nameNode.Tag != "!!str" {
			return errors.New("header names must be strings")
		}
		name := nameNode.Value
		if err := validateHeaderName(name); err != nil {
			return err
		}
		canonical := strings.ToLower(name)
		if _, ok := seen[canonical]; ok {
			return fmt.Errorf("headers contains duplicate header %q (names are case-insensitive)", name)
		}
		seen[canonical] = struct{}{}

		if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!str" {
			return fmt.Errorf("header %q value must be a string", name)
		}
		value, err := resolveEnvReference("headers."+name, valueNode.Value)
		if err != nil {
			return err
		}
		if err := validateNotificationHeaderValue(name, value); err != nil {
			return err
		}
		total += len(name) + len(value)
		if total > maxNotificationHeaderTotalBytes {
			return fmt.Errorf("headers exceed %d bytes in total", maxNotificationHeaderTotalBytes)
		}
		entries = append(entries, NotificationHeader{Name: name, Value: Secret(value)})
	}

	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	h.entries = entries
	return nil
}

func defaultNotificationDispatch() DispatchSettings {
	return DispatchSettings{
		BatchSize:       DefaultNotificationBatchSize,
		Concurrency:     DefaultNotificationConcurrency,
		PollInterval:    DefaultNotificationPollInterval,
		RequestTimeout:  DefaultNotificationRequestTimeout,
		ShutdownTimeout: DefaultNotificationShutdownTimeout,
		MaxAttempts:     DefaultNotificationMaxAttempts,
		BaseRetryDelay:  DefaultNotificationBaseRetryDelay,
		MaxRetryDelay:   DefaultNotificationMaxRetryDelay,
		Jitter:          DefaultNotificationJitter,
	}
}

func applyNotificationDefaults(raw *rawNotifications) (*Notifications, error) {
	if raw == nil {
		return nil, nil
	}
	if len(raw.Channels) > MaxNotificationChannels {
		return nil, fmt.Errorf("notifications.channels must contain at most %d entries", MaxNotificationChannels)
	}

	notifications := &Notifications{
		Dispatch: defaultNotificationDispatch(),
		Channels: make([]NotificationChannel, 0, len(raw.Channels)),
	}
	if raw.Dispatch != nil {
		d := raw.Dispatch
		if d.BatchSize != nil {
			notifications.Dispatch.BatchSize = *d.BatchSize
		}
		if d.Concurrency != nil {
			notifications.Dispatch.Concurrency = *d.Concurrency
		}
		if d.PollInterval != nil {
			notifications.Dispatch.PollInterval = time.Duration(*d.PollInterval)
		}
		if d.RequestTimeout != nil {
			notifications.Dispatch.RequestTimeout = time.Duration(*d.RequestTimeout)
		}
		if d.ShutdownTimeout != nil {
			notifications.Dispatch.ShutdownTimeout = time.Duration(*d.ShutdownTimeout)
		}
		if d.MaxAttempts != nil {
			notifications.Dispatch.MaxAttempts = *d.MaxAttempts
		}
		if d.BaseRetryDelay != nil {
			notifications.Dispatch.BaseRetryDelay = time.Duration(*d.BaseRetryDelay)
		}
		if d.MaxRetryDelay != nil {
			notifications.Dispatch.MaxRetryDelay = time.Duration(*d.MaxRetryDelay)
		}
		if d.Jitter != nil {
			notifications.Dispatch.Jitter = *d.Jitter
		}
	}

	for i, rawChannel := range raw.Channels {
		channel, err := rawChannel.toChannel()
		if err != nil {
			return nil, fmt.Errorf("notifications.channels[%d]: %w", i, err)
		}
		notifications.Channels = append(notifications.Channels, channel)
	}
	return notifications, nil
}

func (r rawNotificationChannel) toChannel() (NotificationChannel, error) {
	channel := NotificationChannel{Enabled: true}
	if r.ID != nil {
		channel.ID = *r.ID
	}
	if r.Type != nil {
		channel.Type = NotificationChannelType(*r.Type)
	}
	if r.Enabled != nil {
		channel.Enabled = *r.Enabled
	}
	channel.Timeout = time.Duration(r.Timeout)
	if r.AllowPrivateNetworks != nil {
		channel.AllowPrivateNetworks = *r.AllowPrivateNetworks
	}
	if r.AllowPlaintext != nil {
		channel.AllowPlaintext = *r.AllowPlaintext
	}
	if r.InsecureSkipVerify != nil {
		channel.InsecureSkipVerify = *r.InsecureSkipVerify
	}

	if r.WebhookURL != nil {
		value, err := resolveEnvReference("webhook_url", *r.WebhookURL)
		if err != nil {
			return NotificationChannel{}, err
		}
		channel.WebhookURL = Secret(value)
	}
	if r.Embeds != nil {
		channel.Embeds = *r.Embeds
	}

	if r.Token != nil {
		value, err := resolveEnvReference("token", *r.Token)
		if err != nil {
			return NotificationChannel{}, err
		}
		channel.Token = Secret(value)
	}
	if r.ChatID != nil {
		value := r.ChatID.value
		if r.ChatID.fromString {
			resolved, err := resolveEnvReference("chat_id", value)
			if err != nil {
				return NotificationChannel{}, err
			}
			value = resolved
		}
		channel.ChatID = ChatID(value)
	}
	if r.APIBase != nil {
		channel.APIBase = *r.APIBase
	}

	if r.URL != nil {
		value, err := resolveEnvReference("url", *r.URL)
		if err != nil {
			return NotificationChannel{}, err
		}
		channel.URL = Secret(value)
	}
	if r.Headers.set {
		channel.Headers = append([]NotificationHeader(nil), r.Headers.entries...)
	}
	return channel, nil
}

// Validate checks the whole notification section and returns all problems.
func (n *Notifications) Validate() error {
	if n == nil {
		return nil
	}

	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}

	if len(n.Channels) == 0 {
		add("channels must contain at least one entry")
	}
	if len(n.Channels) > MaxNotificationChannels {
		add("channels must contain at most %d entries", MaxNotificationChannels)
	}

	seen := make(map[string]int, len(n.Channels))
	for i, channel := range n.Channels {
		prefix := fmt.Sprintf("channels[%d]", i)
		if err := channel.validate(); err != nil {
			add("%s: %v", prefix, err)
		}
		if channel.ID == "" {
			continue
		}
		if first, ok := seen[channel.ID]; ok {
			add("%s.id %q duplicates channels[%d].id", prefix, channel.ID, first)
		} else {
			seen[channel.ID] = i
		}
	}
	if err := n.Dispatch.validate(); err != nil {
		add("dispatch: %v", err)
	}

	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("invalid notifications: %w", errors.Join(problems...))
}

func (c NotificationChannel) validate() error {
	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}

	switch {
	case strings.TrimSpace(c.ID) == "":
		add("id must not be empty")
	case len(c.ID) > MaxNotificationChannelIDLength:
		add("id must be at most %d characters", MaxNotificationChannelIDLength)
	case c.ID != strings.TrimSpace(c.ID):
		add("id must not have surrounding whitespace")
	case !monitorIDPattern.MatchString(c.ID):
		add("id %q may only contain letters, digits, '.', '_' and '-' and must start with a letter or digit", c.ID)
	}

	if c.Timeout < 0 {
		add("timeout must not be negative")
	}
	if !c.Type.valid() {
		add("type %q is not supported (want webhook, discord, or telegram)", c.Type)
		return errors.Join(problems...)
	}

	switch c.Type {
	case NotificationChannelWebhook:
		if err := validateNotificationValue("url", string(c.URL), maxNotificationURLBytes, true); err != nil {
			add("%v", err)
		}
		if err := validateNotificationHeaders(c.Headers); err != nil {
			add("%v", err)
		}
		if c.WebhookURL != "" {
			add("webhook_url is only valid for discord channels")
		}
		if c.Embeds {
			add("embeds is only valid for discord channels")
		}
		if c.Token != "" {
			add("token is only valid for telegram channels")
		}
		if c.ChatID != "" {
			add("chat_id is only valid for telegram channels")
		}
		if c.APIBase != "" {
			add("api_base is only valid for telegram channels")
		}

	case NotificationChannelDiscord:
		if err := validateNotificationValue("webhook_url", string(c.WebhookURL), maxNotificationURLBytes, true); err != nil {
			add("%v", err)
		}
		if c.URL != "" {
			add("url is only valid for webhook channels")
		}
		if len(c.Headers) > 0 {
			add("headers is only valid for webhook channels")
		}
		if c.Token != "" {
			add("token is only valid for telegram channels")
		}
		if c.ChatID != "" {
			add("chat_id is only valid for telegram channels")
		}
		if c.APIBase != "" {
			add("api_base is only valid for telegram channels")
		}

	case NotificationChannelTelegram:
		if err := validateNotificationValue("token", string(c.Token), maxNotificationTokenBytes, true); err != nil {
			add("%v", err)
		}
		if err := validateNotificationValue("chat_id", string(c.ChatID), maxNotificationChatIDBytes, true); err != nil {
			add("%v", err)
		}
		if c.APIBase != "" {
			if err := validateNotificationValue("api_base", c.APIBase, maxNotificationURLBytes, true); err != nil {
				add("%v", err)
			}
		}
		if c.WebhookURL != "" {
			add("webhook_url is only valid for discord channels")
		}
		if c.Embeds {
			add("embeds is only valid for discord channels")
		}
		if c.URL != "" {
			add("url is only valid for webhook channels")
		}
		if len(c.Headers) > 0 {
			add("headers is only valid for webhook channels")
		}
	}

	if len(problems) == 0 {
		return nil
	}
	return errors.Join(problems...)
}

func (d DispatchSettings) validate() error {
	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}

	if d.BatchSize < 1 {
		add("batch_size must be at least 1")
	}
	if d.Concurrency < 1 {
		add("concurrency must be at least 1")
	}
	if d.PollInterval <= 0 {
		add("poll_interval must be greater than zero")
	}
	if d.RequestTimeout <= 0 {
		add("request_timeout must be greater than zero")
	}
	if d.ShutdownTimeout <= 0 {
		add("shutdown_timeout must be greater than zero")
	}
	if d.MaxAttempts < 1 {
		add("max_attempts must be at least 1")
	}
	if d.BaseRetryDelay <= 0 {
		add("base_retry_delay must be greater than zero")
	}
	if d.MaxRetryDelay <= 0 {
		add("max_retry_delay must be greater than zero")
	}
	if d.MaxRetryDelay < d.BaseRetryDelay {
		add("max_retry_delay must not be shorter than base_retry_delay")
	}
	if math.IsNaN(d.Jitter) || math.IsInf(d.Jitter, 0) {
		add("jitter must be a finite number")
	} else if d.Jitter < 0 || d.Jitter > 1 {
		add("jitter must be between 0 and 1")
	}

	if len(problems) == 0 {
		return nil
	}
	return errors.Join(problems...)
}

func validateNotificationHeaders(headers []NotificationHeader) error {
	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}

	if len(headers) > maxNotificationHeaders {
		add("headers must contain at most %d entries", maxNotificationHeaders)
	}
	seen := make(map[string]struct{}, len(headers))
	total := 0
	for _, header := range headers {
		if err := validateHeaderName(header.Name); err != nil {
			add("%v", err)
			continue
		}
		canonical := strings.ToLower(header.Name)
		if _, ok := seen[canonical]; ok {
			add("duplicate header %q (names are case-insensitive)", header.Name)
		}
		seen[canonical] = struct{}{}
		if err := validateNotificationHeaderValue(header.Name, header.Value.Reveal()); err != nil {
			add("%v", err)
			continue
		}
		total += len(header.Name) + len(header.Value.Reveal())
		if total > maxNotificationHeaderTotalBytes {
			add("headers exceed %d bytes in total", maxNotificationHeaderTotalBytes)
			break
		}
	}

	if len(problems) == 0 {
		return nil
	}
	return errors.Join(problems...)
}

func validateNotificationHeaderValue(name, value string) error {
	if value == "" || strings.TrimSpace(value) == "" {
		return fmt.Errorf("header %q value must not be empty", name)
	}
	if len(value) > maxNotificationHeaderValueBytes {
		return fmt.Errorf("header %q value must be at most %d bytes", name, maxNotificationHeaderValueBytes)
	}
	for i := 0; i < len(value); i++ {
		// HTAB is allowed by HTTP; CR, LF, NUL, and other controls are not.
		if value[i] < 0x20 && value[i] != '\t' || value[i] == 0x7f {
			return fmt.Errorf("header %q value contains a control character", name)
		}
	}
	return nil
}

func validateNotificationValue(field, value string, max int, required bool) error {
	if value == "" {
		if required {
			return fmt.Errorf("%s must not be empty", field)
		}
		return nil
	}
	if value != strings.TrimSpace(value) {
		return fmt.Errorf("%s must not have surrounding whitespace", field)
	}
	if len(value) > max {
		return fmt.Errorf("%s must be at most %d bytes", field, max)
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7f {
			return fmt.Errorf("%s contains a control character", field)
		}
	}
	if strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return fmt.Errorf("%s must not contain whitespace", field)
	}
	return nil
}
