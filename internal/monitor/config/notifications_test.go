package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const validWebhookChannel = `    - id: hook
      type: webhook
      url: https://example.com/hook
`

func parseBody(t *testing.T, body string) (*Config, error) {
	t.Helper()
	return Parse(strings.NewReader(body))
}

func mustParseBody(t *testing.T, body string) *Config {
	t.Helper()
	cfg, err := parseBody(t, body)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return cfg
}

func channelsYAML(count int) string {
	var b strings.Builder
	b.WriteString("notifications:\n  channels:\n")
	for i := 0; i < count; i++ {
		fmt.Fprintf(&b, "    - id: hook-%02d\n      type: webhook\n      url: https://example.com/%d\n", i, i)
	}
	return b.String()
}

func TestNotificationsAbsentPreservesLegacyConfig(t *testing.T) {
	cfg := mustParseBody(t, minimalMonitor)
	if cfg.Notifications != nil {
		t.Fatalf("Notifications = %+v, want nil", cfg.Notifications)
	}
}

func TestNotificationsDefaultsAndAllChannelTypes(t *testing.T) {
	t.Setenv("PULSECHECK_TEST_WEBHOOK", "https://example.com/hook")
	t.Setenv("PULSECHECK_TEST_HEADER", "Bearer header-secret")
	t.Setenv("PULSECHECK_TEST_DISCORD", "https://discord.com/api/webhooks/1/secret")
	t.Setenv("PULSECHECK_TEST_TOKEN", "123456:ABC-DEF")
	t.Setenv("PULSECHECK_TEST_CHAT", "-1001234567890")

	cfg := mustParseBody(t, minimalMonitor+`notifications:
  channels:
    - id: hook
      type: webhook
      url: env:PULSECHECK_TEST_WEBHOOK
      headers:
        X-B: second
        Authorization: env:PULSECHECK_TEST_HEADER
        X-A: first
    - id: chat
      type: discord
      webhook_url: env:PULSECHECK_TEST_DISCORD
      embeds: true
      allow_plaintext: true
      insecure_skip_verify: true
    - id: tg
      type: telegram
      token: env:PULSECHECK_TEST_TOKEN
      chat_id: env:PULSECHECK_TEST_CHAT
      api_base: https://telegram.example.test
`)

	n := cfg.Notifications
	if n == nil {
		t.Fatal("Notifications is nil")
	}
	if n.Dispatch.BatchSize != DefaultNotificationBatchSize ||
		n.Dispatch.Concurrency != DefaultNotificationConcurrency ||
		n.Dispatch.PollInterval != DefaultNotificationPollInterval ||
		n.Dispatch.RequestTimeout != DefaultNotificationRequestTimeout ||
		n.Dispatch.ShutdownTimeout != DefaultNotificationShutdownTimeout ||
		n.Dispatch.MaxAttempts != DefaultNotificationMaxAttempts ||
		n.Dispatch.BaseRetryDelay != DefaultNotificationBaseRetryDelay ||
		n.Dispatch.MaxRetryDelay != DefaultNotificationMaxRetryDelay ||
		n.Dispatch.Jitter != DefaultNotificationJitter {
		t.Fatalf("Dispatch defaults = %+v", n.Dispatch)
	}

	if len(n.Channels) != 3 {
		t.Fatalf("Channels = %d, want 3", len(n.Channels))
	}

	hook := n.Channels[0]
	if hook.ID != "hook" || hook.Type != NotificationChannelWebhook || !hook.Enabled {
		t.Fatalf("webhook channel = %+v", hook)
	}
	if hook.URL.Reveal() != "https://example.com/hook" {
		t.Fatalf("webhook URL = %q", hook.URL.Reveal())
	}
	if len(hook.Headers) != 3 {
		t.Fatalf("headers = %d, want 3", len(hook.Headers))
	}
	wantHeaders := []string{"Authorization", "X-A", "X-B"}
	for i, want := range wantHeaders {
		if hook.Headers[i].Name != want {
			t.Fatalf("headers[%d] = %q, want %q", i, hook.Headers[i].Name, want)
		}
	}

	discord := n.Channels[1]
	if discord.ID != "chat" || discord.Type != NotificationChannelDiscord {
		t.Fatalf("discord channel = %+v", discord)
	}
	if !discord.Embeds {
		t.Fatal("discord embeds = false, want true")
	}
	if !discord.AllowPlaintext || !discord.InsecureSkipVerify {
		t.Fatalf("discord transport flags = %t/%t, want true/true",
			discord.AllowPlaintext, discord.InsecureSkipVerify)
	}

	telegram := n.Channels[2]
	if telegram.ID != "tg" || telegram.Type != NotificationChannelTelegram {
		t.Fatalf("telegram channel = %+v", telegram)
	}
	if telegram.Token.Reveal() != "123456:ABC-DEF" {
		t.Fatalf("telegram token = %q", telegram.Token.Reveal())
	}
	if telegram.ChatID.Value() != "-1001234567890" {
		t.Fatalf("telegram chat_id = %q", telegram.ChatID.Value())
	}
	if telegram.APIBase != "https://telegram.example.test" {
		t.Fatalf("telegram api_base = %q", telegram.APIBase)
	}
}

func TestNotificationsExplicitDispatch(t *testing.T) {
	cfg := mustParseBody(t, minimalMonitor+`notifications:
  dispatch:
    batch_size: 3
    concurrency: 2
    poll_interval: 2s
    request_timeout: 4s
    shutdown_timeout: 7s
    max_attempts: 5
    base_retry_delay: 10s
    max_retry_delay: 1m
    jitter: 0
  channels:
`+validWebhookChannel)

	d := cfg.Notifications.Dispatch
	if d.BatchSize != 3 || d.Concurrency != 2 || d.MaxAttempts != 5 {
		t.Fatalf("integer settings = %+v", d)
	}
	if d.PollInterval != 2*time.Second || d.RequestTimeout != 4*time.Second ||
		d.ShutdownTimeout != 7*time.Second || d.BaseRetryDelay != 10*time.Second ||
		d.MaxRetryDelay != time.Minute {
		t.Fatalf("duration settings = %+v", d)
	}
	if d.Jitter != 0 {
		t.Fatalf("Jitter = %v, want explicit zero", d.Jitter)
	}
}

func TestNotificationsValidation(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "empty notifications",
			body: "notifications: {}\n",
			want: "channels must contain at least one entry",
		},
		{
			name: "empty channels",
			body: "notifications:\n  channels: []\n",
			want: "channels must contain at least one entry",
		},
		{
			name: "duplicate id",
			body: `notifications:
  channels:
    - id: dup
      type: webhook
      url: https://example.com/one
    - id: dup
      type: webhook
      url: https://example.com/two
`,
			want: "duplicates channels[0].id",
		},
		{
			name: "id with space",
			body: `notifications:
  channels:
    - id: "bad id"
      type: webhook
      url: https://example.com/
`,
			want: "may only contain letters, digits",
		},
		{
			name: "id starts with dot",
			body: `notifications:
  channels:
    - id: .bad
      type: webhook
      url: https://example.com/
`,
			want: "must start with a letter or digit",
		},
		{
			name: "id too long",
			body: `notifications:
  channels:
    - id: ` + strings.Repeat("a", MaxNotificationChannelIDLength+1) + `
      type: webhook
      url: https://example.com/
`,
			want: "at most 128 characters",
		},
		{
			name: "missing type",
			body: `notifications:
  channels:
    - id: hook
      url: https://example.com/
`,
			want: "type \"\" is not supported",
		},
		{
			name: "unknown type",
			body: `notifications:
  channels:
    - id: hook
      type: smtp
      url: https://example.com/
`,
			want: "type \"smtp\" is not supported",
		},
		{
			name: "webhook missing url",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
`,
			want: "url must not be empty",
		},
		{
			name: "discord missing webhook_url",
			body: `notifications:
  channels:
    - id: chat
      type: discord
`,
			want: "webhook_url must not be empty",
		},
		{
			name: "telegram missing token",
			body: `notifications:
  channels:
    - id: tg
      type: telegram
      chat_id: 42
`,
			want: "token must not be empty",
		},
		{
			name: "telegram missing chat_id",
			body: `notifications:
  channels:
    - id: tg
      type: telegram
      token: 123:ABC
`,
			want: "chat_id must not be empty",
		},
		{
			name: "webhook with telegram token",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      token: 123:ABC
`,
			want: "token is only valid for telegram channels",
		},
		{
			name: "discord with headers",
			body: `notifications:
  channels:
    - id: chat
      type: discord
      webhook_url: https://discord.com/api/webhooks/1/x
      headers:
        X-Test: value
`,
			want: "headers is only valid for webhook channels",
		},
		{
			name: "telegram with embeds",
			body: `notifications:
  channels:
    - id: tg
      type: telegram
      token: 123:ABC
      chat_id: 42
      embeds: true
`,
			want: "embeds is only valid for discord channels",
		},
		{
			name: "negative timeout",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      timeout: -1s
`,
			want: "timeout must not be negative",
		},
		{
			name: "batch size zero",
			body: `notifications:
  dispatch:
    batch_size: 0
  channels:
` + validWebhookChannel,
			want: "batch_size must be at least 1",
		},
		{
			name: "concurrency zero",
			body: `notifications:
  dispatch:
    concurrency: 0
  channels:
` + validWebhookChannel,
			want: "concurrency must be at least 1",
		},
		{
			name: "poll interval zero",
			body: `notifications:
  dispatch:
    poll_interval: 0s
  channels:
` + validWebhookChannel,
			want: "poll_interval must be greater than zero",
		},
		{
			name: "request timeout zero",
			body: `notifications:
  dispatch:
    request_timeout: 0s
  channels:
` + validWebhookChannel,
			want: "request_timeout must be greater than zero",
		},
		{
			name: "shutdown timeout zero",
			body: `notifications:
  dispatch:
    shutdown_timeout: 0s
  channels:
` + validWebhookChannel,
			want: "shutdown_timeout must be greater than zero",
		},
		{
			name: "max attempts zero",
			body: `notifications:
  dispatch:
    max_attempts: 0
  channels:
` + validWebhookChannel,
			want: "max_attempts must be at least 1",
		},
		{
			name: "base retry delay zero",
			body: `notifications:
  dispatch:
    base_retry_delay: 0s
  channels:
` + validWebhookChannel,
			want: "base_retry_delay must be greater than zero",
		},
		{
			name: "max retry shorter than base",
			body: `notifications:
  dispatch:
    base_retry_delay: 1m
    max_retry_delay: 1s
  channels:
` + validWebhookChannel,
			want: "max_retry_delay must not be shorter than base_retry_delay",
		},
		{
			name: "negative jitter",
			body: `notifications:
  dispatch:
    jitter: -0.1
  channels:
` + validWebhookChannel,
			want: "jitter must be between 0 and 1",
		},
		{
			name: "jitter above one",
			body: `notifications:
  dispatch:
    jitter: 1.1
  channels:
` + validWebhookChannel,
			want: "jitter must be between 0 and 1",
		},
		{
			name: "not a mapping",
			body: "notifications: []\n",
			want: "cannot unmarshal",
		},
		{
			name: "unknown notification field",
			body: `notifications:
  bogus: true
  channels:
` + validWebhookChannel,
			want: "field bogus not found",
		},
		{
			name: "unknown channel field",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      bogus: true
`,
			want: "field bogus not found",
		},
		{
			name: "duplicate channel key",
			body: `notifications:
  channels:
    - id: hook
      id: hook2
      type: webhook
      url: https://example.com/
`,
			want: "already defined",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseBody(t, minimalMonitor+tt.body)
			if err == nil {
				t.Fatal("Parse succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestNotificationsChannelLimit(t *testing.T) {
	cfg, err := parseBody(t, minimalMonitor+channelsYAML(MaxNotificationChannels))
	if err != nil {
		t.Fatalf("Parse 32 channels: %v", err)
	}
	if got := len(cfg.Notifications.Channels); got != MaxNotificationChannels {
		t.Fatalf("channels = %d, want %d", got, MaxNotificationChannels)
	}

	_, err = parseBody(t, minimalMonitor+channelsYAML(MaxNotificationChannels+1))
	if err == nil {
		t.Fatal("Parse 33 channels succeeded")
	}
	if !strings.Contains(err.Error(), "at most 32 entries") {
		t.Fatalf("error = %v, want channel limit", err)
	}
}

func TestNotificationsAllChannelsDisabled(t *testing.T) {
	cfg := mustParseBody(t, minimalMonitor+`notifications:
  channels:
    - id: hook
      type: webhook
      enabled: false
      url: https://example.com/
`)
	if cfg.Notifications.Channels[0].Enabled {
		t.Fatal("Enabled = true, want false")
	}
}

func TestNotificationsEnvironmentResolution(t *testing.T) {
	t.Setenv("PULSECHECK_TEST_PHASE5_WEBHOOK", "https://example.com/from-env")
	t.Setenv("PULSECHECK_TEST_PHASE5_HEADER", "from-env-header")

	cfg := mustParseBody(t, minimalMonitor+`notifications:
  channels:
    - id: hook
      type: webhook
      url: env:PULSECHECK_TEST_PHASE5_WEBHOOK
      headers:
        X-Test: env:PULSECHECK_TEST_PHASE5_HEADER
`)
	if got := cfg.Notifications.Channels[0].URL.Reveal(); got != "https://example.com/from-env" {
		t.Fatalf("URL = %q", got)
	}
	if got := cfg.Notifications.Channels[0].Headers[0].Value.Reveal(); got != "from-env-header" {
		t.Fatalf("header = %q", got)
	}

	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "missing variable",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: env:PULSECHECK_TEST_PHASE5_MISSING
`,
			want: "PULSECHECK_TEST_PHASE5_MISSING is not set or is empty",
		},
		{
			name: "invalid variable name",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: env:BAD-NAME
`,
			want: "environment variable name \"BAD-NAME\" is invalid",
		},
		{
			name: "missing header variable",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      headers:
        Authorization: env:PULSECHECK_TEST_PHASE5_MISSING_HEADER
`,
			want: "PULSECHECK_TEST_PHASE5_MISSING_HEADER is not set or is empty",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseBody(t, minimalMonitor+tt.body)
			if err == nil {
				t.Fatal("Parse succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestNotificationSecretsAreRedacted(t *testing.T) {
	t.Setenv("PULSECHECK_TEST_PHASE5_WEBHOOK", "https://example.com/hook/SUPER-WEBHOOK-SECRET")
	t.Setenv("PULSECHECK_TEST_PHASE5_DISCORD", "https://discord.com/api/webhooks/1/SUPER-DISCORD-SECRET")
	t.Setenv("PULSECHECK_TEST_PHASE5_TOKEN", "123:SUPER-TELEGRAM-SECRET")
	t.Setenv("PULSECHECK_TEST_PHASE5_CHAT", "-1009876543210")
	t.Setenv("PULSECHECK_TEST_PHASE5_HEADER", "Bearer SUPER-HEADER-SECRET")

	cfg := mustParseBody(t, minimalMonitor+`notifications:
  channels:
    - id: hook
      type: webhook
      url: env:PULSECHECK_TEST_PHASE5_WEBHOOK
      headers:
        Authorization: env:PULSECHECK_TEST_PHASE5_HEADER
    - id: chat
      type: discord
      webhook_url: env:PULSECHECK_TEST_PHASE5_DISCORD
    - id: tg
      type: telegram
      token: env:PULSECHECK_TEST_PHASE5_TOKEN
      chat_id: env:PULSECHECK_TEST_PHASE5_CHAT
`)
	n := cfg.Notifications
	secrets := []string{
		"SUPER-WEBHOOK-SECRET",
		"SUPER-DISCORD-SECRET",
		"SUPER-TELEGRAM-SECRET",
		"1009876543210",
		"SUPER-HEADER-SECRET",
	}

	values := []any{
		*n,
		n.Channels[0],
		n.Channels[1],
		n.Channels[2],
		n.Channels[0].URL,
		n.Channels[0].Headers[0],
		n.Channels[1].WebhookURL,
		n.Channels[2].Token,
		n.Channels[2].ChatID,
		Secret("SUPER-WEBHOOK-SECRET"),
		ChatID("1009876543210"),
		NotificationHeader{Name: "Authorization", Value: Secret("SUPER-HEADER-SECRET")},
	}
	for _, value := range values {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			rendered := fmt.Sprintf(format, value)
			for _, secret := range secrets {
				if strings.Contains(rendered, secret) {
					t.Fatalf("%s (%s) leaked %q: %s", format, typeName(value), secret, rendered)
				}
			}
			if !strings.Contains(rendered, "REDACTED") {
				t.Fatalf("%s (%s) did not mark secrets as redacted: %s", format, typeName(value), rendered)
			}
		}
	}
}

func typeName(value any) string {
	return fmt.Sprintf("%T", value)
}

func TestNotificationsTransportFlagsAreIndependent(t *testing.T) {
	cfg := mustParseBody(t, minimalMonitor+`notifications:
  channels:
    - id: neither
      type: webhook
      url: https://example.com/neither
    - id: plaintext
      type: webhook
      url: https://example.com/plain
      allow_plaintext: true
    - id: skip
      type: webhook
      url: https://example.com/skip
      insecure_skip_verify: true
    - id: both
      type: webhook
      url: https://example.com/both
      allow_plaintext: true
      insecure_skip_verify: true
`)
	want := []struct {
		plaintext bool
		skip      bool
	}{
		{plaintext: false, skip: false},
		{plaintext: true, skip: false},
		{plaintext: false, skip: true},
		{plaintext: true, skip: true},
	}
	for i, channel := range cfg.Notifications.Channels {
		if channel.AllowPlaintext != want[i].plaintext || channel.InsecureSkipVerify != want[i].skip {
			t.Fatalf("channel %q flags = %t/%t, want %t/%t",
				channel.ID, channel.AllowPlaintext, channel.InsecureSkipVerify,
				want[i].plaintext, want[i].skip)
		}
	}
}

func TestNotificationChatIDForms(t *testing.T) {
	t.Setenv("PULSECHECK_TEST_PHASE5_CHAT_ID", "-1001234567890")

	cfg := mustParseBody(t, minimalMonitor+`notifications:
  channels:
    - id: integer
      type: telegram
      token: 123:ABC
      chat_id: 42
    - id: numeric-string
      type: telegram
      token: 123:ABC
      chat_id: "-100123"
    - id: username
      type: telegram
      token: 123:ABC
      chat_id: "@my_channel"
    - id: from-env
      type: telegram
      token: 123:ABC
      chat_id: env:PULSECHECK_TEST_PHASE5_CHAT_ID
`)
	want := []string{"42", "-100123", "@my_channel", "-1001234567890"}
	for i, channel := range cfg.Notifications.Channels {
		if got := channel.ChatID.Value(); got != want[i] {
			t.Fatalf("chat_id[%d] = %q, want %q", i, got, want[i])
		}
	}

	for _, body := range []string{
		`notifications:
  channels:
    - id: tg
      type: telegram
      token: 123:ABC
      chat_id: true
`,
		`notifications:
  channels:
    - id: tg
      type: telegram
      token: 123:ABC
      chat_id:
        nested: value
`,
		`notifications:
  channels:
    - id: tg
      type: telegram
      token: 123:ABC
      chat_id: ""
`,
	} {
		if _, err := parseBody(t, minimalMonitor+body); err == nil {
			t.Fatalf("invalid chat_id accepted:\n%s", body)
		}
	}
}

func TestNotificationHeadersValidation(t *testing.T) {
	cfg := mustParseBody(t, minimalMonitor+`notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      headers:
        X-B: second
        Authorization: Bearer token
        X-A: first
`)
	headers := cfg.Notifications.Channels[0].Headers
	if len(headers) != 3 {
		t.Fatalf("headers = %d, want 3", len(headers))
	}
	if headers[0].Name != "Authorization" || headers[1].Name != "X-A" || headers[2].Name != "X-B" {
		t.Fatalf("headers not sorted: %+v", headers)
	}

	t.Setenv("PULSECHECK_TEST_PHASE5_BAD_HEADER", "bad\nvalue")
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "duplicate case-insensitive",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      headers:
        X-Test: one
        x-test: two
`,
			want: "duplicate header",
		},
		{
			name: "invalid name",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      headers:
        "Bad Header": value
`,
			want: "invalid character",
		},
		{
			name: "empty value",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      headers:
        X-Test: ""
`,
			want: "value must not be empty",
		},
		{
			name: "control character from env",
			body: `notifications:
  channels:
    - id: hook
      type: webhook
      url: https://example.com/
      headers:
        X-Test: env:PULSECHECK_TEST_PHASE5_BAD_HEADER
`,
			want: "contains a control character",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseBody(t, minimalMonitor+tt.body)
			if err == nil {
				t.Fatal("Parse succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestNotificationValidationDoesNotLeakSecrets(t *testing.T) {
	tests := []string{
		`notifications:
  channels:
    - id: hook
      type: webhook
      url: " SUPER-WEBHOOK-SECRET "
`,
		`notifications:
  channels:
    - id: tg
      type: telegram
      token: " SUPER-TELEGRAM-SECRET "
      chat_id: 42
`,
		`notifications:
  channels:
    - id: chat
      type: discord
      webhook_url: "SUPER-DISCORD-SECRET"
      token: "SUPER-OTHER-SECRET"
`,
	}
	for _, body := range tests {
		_, err := parseBody(t, minimalMonitor+body)
		if err == nil {
			t.Fatalf("invalid config accepted:\n%s", body)
		}
		for _, secret := range []string{
			"SUPER-WEBHOOK-SECRET",
			"SUPER-TELEGRAM-SECRET",
			"SUPER-DISCORD-SECRET",
			"SUPER-OTHER-SECRET",
		} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked %q: %v", secret, err)
			}
		}
	}
}

func TestProgrammaticNotificationValidation(t *testing.T) {
	cfg := mustParseBody(t, minimalMonitor)
	cfg.Notifications = &Notifications{
		Dispatch: defaultNotificationDispatch(),
		Channels: []NotificationChannel{{
			ID:      "hook",
			Type:    NotificationChannelWebhook,
			Enabled: true,
			// URL intentionally missing.
		}},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate accepted an invalid notification channel")
	}
	if !strings.Contains(err.Error(), "url must not be empty") {
		t.Fatalf("error = %v, want missing URL", err)
	}
}
