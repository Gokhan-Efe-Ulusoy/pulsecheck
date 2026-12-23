package factory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
)

func validNotifications(channels ...config.NotificationChannel) *config.Notifications {
	return &config.Notifications{
		Dispatch: config.DispatchSettings{
			BatchSize:       config.DefaultNotificationBatchSize,
			Concurrency:     config.DefaultNotificationConcurrency,
			PollInterval:    config.DefaultNotificationPollInterval,
			RequestTimeout:  config.DefaultNotificationRequestTimeout,
			ShutdownTimeout: config.DefaultNotificationShutdownTimeout,
			MaxAttempts:     config.DefaultNotificationMaxAttempts,
			BaseRetryDelay:  config.DefaultNotificationBaseRetryDelay,
			MaxRetryDelay:   config.DefaultNotificationMaxRetryDelay,
			Jitter:          config.DefaultNotificationJitter,
		},
		Channels: channels,
	}
}

func openedEvent() notify.Event {
	return notify.Event{
		Version:    notify.PayloadVersion,
		ID:         "incident.opened:42",
		Type:       notify.EventIncidentOpened,
		OccurredAt: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC),
		Monitor:    notify.Monitor{ID: "api", Name: "API Health"},
		Incident:   notify.Incident{ID: 42},
		Status:     notify.Status{Previous: state.Up, Current: state.Down},
		Summary:    "connection refused",
	}
}

func webhookChannel(id, rawURL string) config.NotificationChannel {
	return config.NotificationChannel{
		ID:                   id,
		Type:                 config.NotificationChannelWebhook,
		Enabled:              true,
		URL:                  config.Secret(rawURL),
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	}
}

func TestBuildRejectsNilAndInvalidConfig(t *testing.T) {
	if _, err := Build(nil); err == nil {
		t.Fatal("nil notifications config accepted")
	}

	badDispatch := validNotifications(webhookChannel("ops", "https://example.com/hook"))
	badDispatch.Dispatch.BatchSize = 0
	if _, err := Build(badDispatch); err == nil {
		t.Fatal("invalid dispatch settings accepted")
	}
}

func TestBuildValidatesDisabledChannelsAndRedactsSecrets(t *testing.T) {
	const (
		urlSecret    = "URL-SECRET-sentinel"
		tokenSecret  = "TOKEN-SECRET-sentinel"
		headerSecret = "HEADER-SECRET-sentinel"
	)
	tests := []struct {
		name    string
		channel config.NotificationChannel
		secret  string
	}{
		{
			name: "webhook plaintext requires allow_plaintext",
			channel: config.NotificationChannel{
				ID:      "hook",
				Type:    config.NotificationChannelWebhook,
				Enabled: false,
				URL:     "http://example.com/" + urlSecret,
			},
			secret: urlSecret,
		},
		{
			name: "webhook insecure skip verify does not allow plaintext",
			channel: config.NotificationChannel{
				ID:                 "hook",
				Type:               config.NotificationChannelWebhook,
				Enabled:            false,
				URL:                "http://example.com/" + urlSecret,
				InsecureSkipVerify: true,
			},
			secret: urlSecret,
		},
		{
			name: "webhook credentials rejected",
			channel: config.NotificationChannel{
				ID:      "hook",
				Type:    config.NotificationChannelWebhook,
				Enabled: false,
				URL:     "https://user:" + urlSecret + "@example.com/hook",
			},
			secret: urlSecret,
		},
		{
			name: "webhook unsupported scheme",
			channel: config.NotificationChannel{
				ID:      "hook",
				Type:    config.NotificationChannelWebhook,
				Enabled: false,
				URL:     "ftp://example.com/" + urlSecret,
			},
			secret: urlSecret,
		},
		{
			name: "webhook invalid header value",
			channel: config.NotificationChannel{
				ID:      "hook",
				Type:    config.NotificationChannelWebhook,
				Enabled: false,
				URL:     "https://example.com/hook",
				Headers: []config.NotificationHeader{{Name: "Content-Type", Value: config.Secret("text/plain-" + headerSecret)}},
			},
			secret: headerSecret,
		},
		{
			name: "discord plaintext requires allow_plaintext",
			channel: config.NotificationChannel{
				ID:                 "chat",
				Type:               config.NotificationChannelDiscord,
				Enabled:            false,
				WebhookURL:         config.Secret("http://discord.com/" + urlSecret),
				InsecureSkipVerify: true,
			},
			secret: urlSecret,
		},
		{
			name: "telegram api base plaintext requires allow_plaintext",
			channel: config.NotificationChannel{
				ID:                 "tg",
				Type:               config.NotificationChannelTelegram,
				Enabled:            false,
				Token:              config.Secret("123:" + tokenSecret),
				ChatID:             config.ChatID("42"),
				APIBase:            "http://api.telegram.org/" + urlSecret,
				InsecureSkipVerify: true,
			},
			secret: tokenSecret,
		},
		{
			name: "telegram invalid token characters",
			channel: config.NotificationChannel{
				ID:      "tg",
				Type:    config.NotificationChannelTelegram,
				Enabled: false,
				Token:   config.Secret("123:bad/" + tokenSecret),
				ChatID:  config.ChatID("42"),
			},
			secret: tokenSecret,
		},
		{
			name: "telegram invalid chat id",
			channel: config.NotificationChannel{
				ID:      "tg",
				Type:    config.NotificationChannelTelegram,
				Enabled: false,
				Token:   config.Secret("123:ABC"),
				ChatID:  config.ChatID(tokenSecret),
			},
			secret: tokenSecret,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validNotifications(tt.channel)
			_, err := Build(cfg)
			if err == nil {
				t.Fatal("invalid notification channel accepted")
			}
			if tt.secret != "" && strings.Contains(err.Error(), tt.secret) {
				t.Fatalf("error leaked %q: %v", tt.secret, err)
			}
		})
	}
}

func TestBuildPreservesConfiguredIDsAndOnlyReturnsEnabledChannels(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	cfg := validNotifications(
		webhookChannel("hook", "https://example.com/hook"),
		config.NotificationChannel{
			ID:                   "discord-off",
			Type:                 config.NotificationChannelDiscord,
			Enabled:              false,
			WebhookURL:           config.Secret("https://discord.com/api/webhooks/1/token"),
			Embeds:               true,
			AllowPrivateNetworks: true,
		},
		config.NotificationChannel{
			ID:                   "tg",
			Type:                 config.NotificationChannelTelegram,
			Enabled:              true,
			Token:                config.Secret("123:ABC"),
			ChatID:               config.ChatID("42"),
			APIBase:              server.URL,
			AllowPlaintext:       true,
			AllowPrivateNetworks: true,
		},
		config.NotificationChannel{
			ID:                   "discord-on",
			Type:                 config.NotificationChannelDiscord,
			Enabled:              true,
			WebhookURL:           config.Secret(server.URL + "/discord"),
			AllowPlaintext:       true,
			AllowPrivateNetworks: true,
		},
	)

	cfg.Channels[0].Enabled = false

	result, err := Build(cfg)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wantConfigured := []string{"hook", "discord-off", "tg", "discord-on"}
	if len(result.ConfiguredIDs) != len(wantConfigured) {
		t.Fatalf("ConfiguredIDs = %v, want %v", result.ConfiguredIDs, wantConfigured)
	}
	for i, want := range wantConfigured {
		if result.ConfiguredIDs[i] != want {
			t.Errorf("ConfiguredIDs[%d] = %q, want %q", i, result.ConfiguredIDs[i], want)
		}
	}
	if len(result.Channels) != 2 {
		t.Fatalf("Channels = %d, want 2 enabled", len(result.Channels))
	}
	if result.Channels[0].ID() != "tg" || result.Channels[1].ID() != "discord-on" {
		t.Fatalf("enabled channel IDs = %q, %q; want tg, discord-on", result.Channels[0].ID(), result.Channels[1].ID())
	}
	if hits.Load() != 0 {
		t.Fatalf("Build made %d network requests", hits.Load())
	}
}

func TestBuildAllAdaptersDeliver(t *testing.T) {
	var (
		mu       sync.Mutex
		paths    []string
		headers  []string
		tgBodies [][]byte
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		headers = append(headers, r.Header.Get("Authorization"))
		if strings.HasPrefix(r.URL.Path, "/bot") {
			tgBodies = append(tgBodies, body)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	cfg := validNotifications(
		config.NotificationChannel{
			ID:                   "hook",
			Type:                 config.NotificationChannelWebhook,
			Enabled:              true,
			URL:                  config.Secret(server.URL + "/hook"),
			Headers:              []config.NotificationHeader{{Name: "Authorization", Value: config.Secret("Bearer hook-secret")}},
			AllowPlaintext:       true,
			AllowPrivateNetworks: true,
		},
		config.NotificationChannel{
			ID:                   "discord",
			Type:                 config.NotificationChannelDiscord,
			Enabled:              true,
			WebhookURL:           config.Secret(server.URL + "/discord"),
			AllowPlaintext:       true,
			AllowPrivateNetworks: true,
		},
		config.NotificationChannel{
			ID:                   "tg",
			Type:                 config.NotificationChannelTelegram,
			Enabled:              true,
			Token:                config.Secret("123:ABC"),
			ChatID:               config.ChatID("42"),
			APIBase:              server.URL,
			AllowPlaintext:       true,
			AllowPrivateNetworks: true,
		},
	)
	result, err := Build(cfg)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(result.Channels) != 3 {
		t.Fatalf("Channels = %d, want 3", len(result.Channels))
	}
	for _, channel := range result.Channels {
		if err := channel.Send(context.Background(), openedEvent()); err != nil {
			t.Fatalf("channel %q Send: %v", channel.ID(), err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 3 {
		t.Fatalf("requests = %d, want 3: %v", len(paths), paths)
	}
	wantPaths := map[string]bool{"/hook": false, "/discord": false, "/bot123:ABC/sendMessage": false}
	for _, p := range paths {
		if _, ok := wantPaths[p]; !ok {
			t.Errorf("unexpected request path %q", p)
			continue
		}
		wantPaths[p] = true
	}
	for p, seen := range wantPaths {
		if !seen {
			t.Errorf("no request received for %q", p)
		}
	}
	authSeen := false
	for _, h := range headers {
		if h == "Bearer hook-secret" {
			authSeen = true
		}
	}
	if !authSeen {
		t.Errorf("webhook Authorization header was not delivered: %v", headers)
	}
	if len(tgBodies) != 1 {
		t.Fatalf("telegram bodies = %d, want 1", len(tgBodies))
	}
	var payload struct {
		ChatID json.RawMessage `json:"chat_id"`
		Text   string          `json:"text"`
	}
	if err := json.Unmarshal(tgBodies[0], &payload); err != nil {
		t.Fatalf("telegram payload: %v", err)
	}
	if string(payload.ChatID) != "42" || !strings.Contains(payload.Text, "API Health") {
		t.Errorf("telegram payload = %s", tgBodies[0])
	}
}

func TestBuildWebhookCanonicalizesConfiguredHeadersEndToEnd(t *testing.T) {
	received := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	cfg := validNotifications(config.NotificationChannel{
		ID:                   "hook",
		Type:                 config.NotificationChannelWebhook,
		Enabled:              true,
		URL:                  config.Secret(server.URL + "/hook"),
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
		Headers: []config.NotificationHeader{
			{Name: "content-type", Value: config.Secret("application/json; charset=utf-8")},
			{Name: "User-Agent", Value: config.Secret("PulseCheck-Test-Agent")},
			{Name: "x-api-key", Value: config.Secret("header-secret")},
		},
	})
	result, err := Build(cfg)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(result.Channels) != 1 {
		t.Fatalf("Channels = %d, want 1", len(result.Channels))
	}
	if err := result.Channels[0].Send(context.Background(), openedEvent()); err != nil {
		t.Fatalf("Send: %v", err)
	}

	var headers http.Header
	select {
	case headers = <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("webhook request was not received")
	}
	want := map[string]string{
		"Content-Type": "application/json; charset=utf-8",
		"User-Agent":   "PulseCheck-Test-Agent",
		"X-Api-Key":    "header-secret",
	}
	for name, value := range want {
		if got := headers.Values(name); len(got) != 1 || got[0] != value {
			t.Errorf("header %q = %v, want single value %q", name, got, value)
		}
	}
}

func TestBuildAppliesTransportFlagsPerChannel(t *testing.T) {
	var blockedHits, allowedHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/blocked" {
			blockedHits.Add(1)
		} else {
			allowedHits.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer plain.Close()

	cfg := validNotifications(
		webhookChannel("blocked", plain.URL+"/blocked"),
		webhookChannel("allowed", plain.URL+"/allowed"),
	)
	cfg.Channels[0].AllowPrivateNetworks = false

	result, err := Build(cfg)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(result.Channels) != 2 {
		t.Fatalf("Channels = %d, want 2", len(result.Channels))
	}
	for _, channel := range result.Channels {
		err := channel.Send(context.Background(), openedEvent())
		switch channel.ID() {
		case "blocked":
			if err == nil {
				t.Fatal("channel without allow_private_networks reached a private address")
			}
			var deliveryErr *notify.DeliveryError
			if !errors.As(err, &deliveryErr) || !deliveryErr.IsPermanent() {
				t.Fatalf("blocked channel error = %v, want permanent", err)
			}
		case "allowed":
			if err != nil {
				t.Fatalf("allowed channel Send: %v", err)
			}
		}
	}
	if blockedHits.Load() != 0 {
		t.Fatalf("blocked channel made %d requests", blockedHits.Load())
	}
	if allowedHits.Load() != 1 {
		t.Fatalf("allowed channel made %d requests, want 1", allowedHits.Load())
	}

	// insecure_skip_verify only affects TLS verification; it never permits
	// plaintext HTTP, and allow_plaintext never disables TLS verification.
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer tlsServer.Close()

	cfg = validNotifications(
		config.NotificationChannel{
			ID:                   "plaintext-only-tls",
			Type:                 config.NotificationChannelDiscord,
			Enabled:              true,
			WebhookURL:           config.Secret(tlsServer.URL + "/hook"),
			AllowPlaintext:       true,
			AllowPrivateNetworks: true,
		},
		config.NotificationChannel{
			ID:                   "skip-verify-tls",
			Type:                 config.NotificationChannelDiscord,
			Enabled:              true,
			WebhookURL:           config.Secret(tlsServer.URL + "/hook"),
			InsecureSkipVerify:   true,
			AllowPrivateNetworks: true,
		},
	)
	result, err = Build(cfg)
	if err != nil {
		t.Fatalf("Build TLS: %v", err)
	}
	for _, channel := range result.Channels {
		err := channel.Send(context.Background(), openedEvent())
		switch channel.ID() {
		case "plaintext-only-tls":
			if err == nil {
				t.Fatal("allow_plaintext disabled TLS certificate verification")
			}
		case "skip-verify-tls":
			if err != nil {
				t.Fatalf("insecure_skip_verify channel Send: %v", err)
			}
		}
	}
}
