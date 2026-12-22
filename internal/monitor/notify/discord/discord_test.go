package discord

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/httpsender"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
)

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

func resolvedEvent() notify.Event {
	return notify.Event{
		Version:    notify.PayloadVersion,
		ID:         "incident.resolved:42",
		Type:       notify.EventIncidentResolved,
		OccurredAt: time.Date(2026, 12, 15, 10, 5, 0, 0, time.UTC),
		Monitor:    notify.Monitor{ID: "api", Name: "API Health"},
		Incident:   notify.Incident{ID: 42},
		Status:     notify.Status{Previous: state.Down, Current: state.Up},
		Summary:    "recovered",
	}
}

func TestNewValidatesConfiguration(t *testing.T) {
	valid := Options{
		ID:         "ops",
		WebhookURL: "https://discord.com/api/webhooks/123/token",
		Sender:     &fakeSender{},
	}

	tests := []struct {
		name    string
		opts    Options
		wantErr bool
	}{
		{name: "valid", opts: valid},
		{name: "empty id", opts: Options{WebhookURL: valid.WebhookURL, Sender: valid.Sender}, wantErr: true},
		{name: "padded id", opts: Options{ID: " ops ", WebhookURL: valid.WebhookURL, Sender: valid.Sender}, wantErr: true},
		{name: "empty URL", opts: Options{ID: "ops", Sender: valid.Sender}, wantErr: true},
		{name: "plaintext blocked", opts: Options{ID: "ops", WebhookURL: "http://discord.com/hook", Sender: valid.Sender}, wantErr: true},
		{name: "plaintext allowed", opts: Options{ID: "ops", WebhookURL: "http://discord.com/hook", AllowPlaintext: true, Sender: valid.Sender}},
		{name: "insecure skip verify does not allow plaintext", opts: Options{ID: "ops", WebhookURL: "http://discord.com/hook", InsecureSkipVerify: true, Sender: valid.Sender}, wantErr: true},
		{name: "credentials", opts: Options{ID: "ops", WebhookURL: "https://user:super-secret@discord.com/hook", Sender: valid.Sender}, wantErr: true},
		{name: "negative timeout", opts: Options{ID: "ops", WebhookURL: valid.WebhookURL, Timeout: -time.Second, Sender: valid.Sender}, wantErr: true},
		{name: "relative URL", opts: Options{ID: "ops", WebhookURL: "/api/webhooks/1/x", Sender: valid.Sender}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := New(tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("New() = %v, wantErr %t", err, tt.wantErr)
			}
			if err != nil {
				if strings.Contains(err.Error(), "super-secret") {
					t.Fatalf("error leaked credentials: %v", err)
				}
				return
			}
			if d.ID() != tt.opts.ID {
				t.Fatalf("ID() = %q, want %q", d.ID(), tt.opts.ID)
			}
		})
	}
}

func TestNewBuildsHardenedSender(t *testing.T) {
	d, err := New(Options{ID: "ops", WebhookURL: "https://discord.com/api/webhooks/1/token"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, ok := d.sender.(*httpsender.Sender); !ok {
		t.Fatalf("sender type = %T, want *httpsender.Sender", d.sender)
	}
}

func TestSendPlainText(t *testing.T) {
	var (
		mu      sync.Mutex
		method  string
		ct      string
		path    string
		payload map[string]any
	)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		method = r.Method
		ct = r.Header.Get("Content-Type")
		path = r.URL.Path
		_ = json.Unmarshal(body, &payload)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	d, err := New(Options{
		ID:                   "ops",
		WebhookURL:           server.URL + "/api/webhooks/123/secret-token",
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := d.Send(context.Background(), openedEvent()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-done

	if method != http.MethodPost {
		t.Fatalf("method = %q, want POST", method)
	}
	if ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if path != "/api/webhooks/123/secret-token" {
		t.Fatalf("path = %q", path)
	}

	content, _ := payload["content"].(string)
	for _, want := range []string{"Incident opened", "API Health (api)", "UP -> DOWN", "Incident: 42", "connection refused"} {
		if !strings.Contains(content, want) {
			t.Fatalf("content %q missing %q", content, want)
		}
	}
	if _, ok := payload["embeds"]; ok {
		t.Fatal("plain text message unexpectedly contains embeds")
	}
	assertNoMentions(t, payload)
}

func TestSendEmbed(t *testing.T) {
	var (
		mu      sync.Mutex
		payload map[string]any
	)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &payload)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	d, err := New(Options{
		ID:                   "ops",
		WebhookURL:           server.URL + "/hook",
		Embeds:               true,
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	event := resolvedEvent()
	if err := d.Send(context.Background(), event); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-done

	if content, ok := payload["content"].(string); ok && content != "" {
		t.Fatalf("embed mode sent content %q", content)
	}
	embeds, ok := payload["embeds"].([]any)
	if !ok || len(embeds) != 1 {
		t.Fatalf("embeds = %#v, want one", payload["embeds"])
	}
	embed, _ := embeds[0].(map[string]any)
	if embed["title"] != "Incident resolved" {
		t.Fatalf("embed title = %v", embed["title"])
	}
	if embed["description"] != event.Summary {
		t.Fatalf("embed description = %v, want %q", embed["description"], event.Summary)
	}
	if got := int(embed["color"].(float64)); got != resolvedColor {
		t.Fatalf("embed color = %#x, want %#x", got, resolvedColor)
	}
	if embed["timestamp"] != event.OccurredAt.Format(time.RFC3339) {
		t.Fatalf("embed timestamp = %v", embed["timestamp"])
	}
	fields, _ := embed["fields"].([]any)
	if len(fields) != 3 {
		t.Fatalf("embed fields = %d, want 3", len(fields))
	}
	assertNoMentions(t, payload)
}

func TestSendSuppressesMentions(t *testing.T) {
	var (
		mu      sync.Mutex
		payload map[string]any
	)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &payload)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	d, err := New(Options{
		ID:                   "ops",
		WebhookURL:           server.URL + "/hook",
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	event := openedEvent()
	event.Summary = "@everyone @here <@123> ping"
	if err := d.Send(context.Background(), event); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-done
	assertNoMentions(t, payload)
}

func assertNoMentions(t *testing.T, payload map[string]any) {
	t.Helper()
	mentions, ok := payload["allowed_mentions"].(map[string]any)
	if !ok {
		t.Fatalf("allowed_mentions = %#v", payload["allowed_mentions"])
	}
	parse, ok := mentions["parse"].([]any)
	if !ok {
		t.Fatalf("allowed_mentions.parse = %#v, want []", mentions["parse"])
	}
	if len(parse) != 0 {
		t.Fatalf("allowed_mentions.parse = %#v, want []", parse)
	}
}

func TestSendClassifiesHTTPStatus(t *testing.T) {
	tests := []struct {
		name          string
		status        int
		body          string
		header        string
		wantPermanent bool
		wantAfter     time.Duration
	}{
		{name: "204", status: http.StatusNoContent},
		{name: "400", status: http.StatusBadRequest, wantPermanent: true},
		{name: "401", status: http.StatusUnauthorized, wantPermanent: true},
		{name: "403", status: http.StatusForbidden, wantPermanent: true},
		{name: "404", status: http.StatusNotFound, wantPermanent: true},
		{name: "408", status: http.StatusRequestTimeout},
		{name: "429 header", status: http.StatusTooManyRequests, header: "45", wantAfter: 45 * time.Second},
		{name: "429 body", status: http.StatusTooManyRequests, body: `{"retry_after":12.5}`, wantAfter: 12500 * time.Millisecond},
		{name: "429 both", status: http.StatusTooManyRequests, header: "10", body: `{"retry_after":30}`, wantAfter: 30 * time.Second},
		{name: "429 body caps", status: http.StatusTooManyRequests, body: `{"retry_after":999999999}`, wantAfter: httpsender.MaxRetryAfter},
		{name: "429 invalid body", status: http.StatusTooManyRequests, body: `not json`},
		{name: "500", status: http.StatusInternalServerError},
		{name: "501", status: http.StatusNotImplemented, wantPermanent: true},
		{name: "503", status: http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.header != "" {
					w.Header().Set("Retry-After", tt.header)
				}
				w.WriteHeader(tt.status)
				if tt.body != "" {
					_, _ = w.Write([]byte(tt.body))
				}
			}))
			defer server.Close()

			d, err := New(Options{
				ID:                   "ops",
				WebhookURL:           server.URL + "/api/webhooks/123/super-secret-token",
				AllowPlaintext:       true,
				AllowPrivateNetworks: true,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			err = d.Send(context.Background(), openedEvent())
			if tt.status == http.StatusNoContent {
				if err != nil {
					t.Fatalf("204 Send: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("failure status accepted")
			}
			var deliveryErr *notify.DeliveryError
			if !errors.As(err, &deliveryErr) {
				t.Fatalf("error = %v, want *notify.DeliveryError", err)
			}
			if deliveryErr.IsPermanent() != tt.wantPermanent {
				t.Fatalf("permanent = %t, want %t", deliveryErr.IsPermanent(), tt.wantPermanent)
			}
			if deliveryErr.RetryAfterDuration() != tt.wantAfter {
				t.Fatalf("retry after = %s, want %s", deliveryErr.RetryAfterDuration(), tt.wantAfter)
			}
			for _, secret := range []string{"super-secret-token", tt.body} {
				if secret != "" && strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestSendTimeoutIsTransient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	d, err := New(Options{
		ID:                   "ops",
		WebhookURL:           server.URL + "/hook",
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
		Timeout:              30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = d.Send(context.Background(), openedEvent())
	if !errors.Is(err, httpsender.ErrTimeout) {
		t.Fatalf("timeout error = %v, want timeout", err)
	}
	var deliveryErr *notify.DeliveryError
	if !errors.As(err, &deliveryErr) || deliveryErr.IsPermanent() {
		t.Fatalf("classification = %v, want transient", err)
	}
}

func TestSendTLSVerification(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	untrusted, err := New(Options{
		ID:                   "ops",
		WebhookURL:           server.URL + "/hook",
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = untrusted.Send(context.Background(), openedEvent())
	if !errors.Is(err, httpsender.ErrTLSVerification) {
		t.Fatalf("untrusted error = %v, want TLS verification", err)
	}
	var deliveryErr *notify.DeliveryError
	if !errors.As(err, &deliveryErr) || !deliveryErr.IsPermanent() {
		t.Fatalf("classification = %v, want permanent", err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	trusted, err := New(Options{
		ID:                   "ops",
		WebhookURL:           server.URL + "/hook",
		AllowPrivateNetworks: true,
		RootCAs:              pool,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := trusted.Send(context.Background(), openedEvent()); err != nil {
		t.Fatalf("trusted Send: %v", err)
	}
}

func TestSendBlocksInternalAddressByDefault(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	d, err := New(Options{
		ID:             "ops",
		WebhookURL:     server.URL + "/hook",
		AllowPlaintext: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = d.Send(context.Background(), openedEvent())
	if !errors.Is(err, httpsender.ErrBlockedAddress) {
		t.Fatalf("error = %v, want blocked address", err)
	}
	var deliveryErr *notify.DeliveryError
	if !errors.As(err, &deliveryErr) || !deliveryErr.IsPermanent() {
		t.Fatalf("classification = %v, want permanent", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("blocked request reached the server %d times", hits.Load())
	}
}

func TestSendInvalidEventDoesNotCallSender(t *testing.T) {
	fake := &fakeSender{}
	d, err := New(Options{ID: "ops", WebhookURL: "https://discord.com/api/webhooks/1/token", Sender: fake})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	invalid := openedEvent()
	invalid.Version = notify.PayloadVersion + 1
	err = d.Send(context.Background(), invalid)
	if err == nil {
		t.Fatal("invalid event accepted")
	}
	if fake.calls != 0 {
		t.Fatalf("sender called %d times", fake.calls)
	}
	var deliveryErr *notify.DeliveryError
	if !errors.As(err, &deliveryErr) || !deliveryErr.IsPermanent() {
		t.Fatalf("classification = %v, want permanent", err)
	}

	if err := d.Send(context.Background(), notify.Event{}); err == nil {
		t.Fatal("zero event accepted")
	}
}

func TestSendNilContext(t *testing.T) {
	fake := &fakeSender{}
	d, err := New(Options{ID: "ops", WebhookURL: "https://discord.com/api/webhooks/1/token", Sender: fake})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = d.Send(nil, openedEvent())
	if err == nil {
		t.Fatal("nil context accepted")
	}
	if fake.calls != 0 {
		t.Fatalf("sender called %d times", fake.calls)
	}
	var deliveryErr *notify.DeliveryError
	if !errors.As(err, &deliveryErr) || !deliveryErr.IsPermanent() {
		t.Fatalf("classification = %v, want permanent", err)
	}
}

func TestSendTruncatesLongSummary(t *testing.T) {
	var (
		mu      sync.Mutex
		payload map[string]any
	)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &payload)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	d, err := New(Options{
		ID:                   "ops",
		WebhookURL:           server.URL + "/hook",
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	event := openedEvent()
	event.Summary = strings.Repeat("a", notify.MaxSummaryRunes)
	if err := d.Send(context.Background(), event); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-done

	content, _ := payload["content"].(string)
	if got := len([]rune(content)); got > maxContentRunes {
		t.Fatalf("content runes = %d, limit %d", got, maxContentRunes)
	}
}

func TestStringRedactsWebhookURL(t *testing.T) {
	opts := Options{
		ID:         "ops",
		WebhookURL: "https://discord.com/api/webhooks/1/url-secret-token",
		Sender:     &fakeSender{},
	}
	d, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, value := range []any{d, opts} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			text := fmt.Sprintf(format, value)
			if strings.Contains(text, "url-secret-token") {
				t.Fatalf("%s leaked the webhook URL: %s", format, text)
			}
			if !strings.Contains(text, "REDACTED") {
				t.Fatalf("%s did not mark the URL as redacted: %s", format, text)
			}
		}
	}
}

func TestNilReceiver(t *testing.T) {
	var d *Discord
	if d.ID() != "" {
		t.Fatalf("nil ID = %q", d.ID())
	}
	if !strings.Contains(d.String(), "nil") {
		t.Fatalf("nil String = %q", d.String())
	}
	if err := d.Send(context.Background(), openedEvent()); err == nil {
		t.Fatal("nil receiver accepted a send")
	}
}

func TestTruncateRunes(t *testing.T) {
	tests := []struct {
		value string
		max   int
		want  string
	}{
		{value: "abc", max: 3, want: "abc"},
		{value: "abcd", max: 3, want: "abc"},
		{value: "héllo", max: 4, want: "héll"},
		{value: "abc", max: 0, want: ""},
		{value: "", max: 5, want: ""},
	}
	for _, tt := range tests {
		if got := truncateRunes(tt.value, tt.max); got != tt.want {
			t.Fatalf("truncateRunes(%q, %d) = %q, want %q", tt.value, tt.max, got, tt.want)
		}
	}
}

type fakeSender struct {
	mu    sync.Mutex
	calls int
	resp  *httpsender.Response
	err   error
}

func (f *fakeSender) Do(_ context.Context, _ httpsender.Request) (*httpsender.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.resp, f.err
}
