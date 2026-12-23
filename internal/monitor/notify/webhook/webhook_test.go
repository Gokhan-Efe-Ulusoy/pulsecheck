package webhook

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

type fakeSender struct {
	calls int
	req   httpsender.Request
	resp  *httpsender.Response
	err   error
}

func (f *fakeSender) Do(_ context.Context, req httpsender.Request) (*httpsender.Response, error) {
	f.calls++
	f.req = req
	return f.resp, f.err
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

func TestNewValidatesConfiguration(t *testing.T) {
	valid := Options{
		ID:     "ops",
		URL:    "https://example.com/hook",
		Sender: &fakeSender{},
	}

	tests := []struct {
		name    string
		opts    Options
		wantErr bool
	}{
		{name: "valid", opts: valid},
		{name: "empty id", opts: Options{URL: valid.URL, Sender: valid.Sender}, wantErr: true},
		{name: "padded id", opts: Options{ID: " ops ", URL: valid.URL, Sender: valid.Sender}, wantErr: true},
		{name: "empty URL", opts: Options{ID: "ops", Sender: valid.Sender}, wantErr: true},
		{name: "plaintext blocked", opts: Options{ID: "ops", URL: "http://example.com/hook", Sender: valid.Sender}, wantErr: true},
		{name: "plaintext allowed", opts: Options{ID: "ops", URL: "http://example.com/hook", AllowPlaintext: true, Sender: valid.Sender}},
		{name: "insecure skip verify does not allow plaintext", opts: Options{ID: "ops", URL: "http://example.com/hook", InsecureSkipVerify: true, Sender: valid.Sender}, wantErr: true},
		{name: "credentials", opts: Options{ID: "ops", URL: "https://user:super-secret@example.com/hook", Sender: valid.Sender}, wantErr: true},
		{name: "reserved header", opts: Options{ID: "ops", URL: valid.URL, Headers: http.Header{"Host": {"evil"}}, Sender: valid.Sender}, wantErr: true},
		{name: "content type", opts: Options{ID: "ops", URL: valid.URL, Headers: http.Header{"Content-Type": {"text/plain"}}, Sender: valid.Sender}, wantErr: true},
		{name: "content type suffix", opts: Options{ID: "ops", URL: valid.URL, Headers: http.Header{"Content-Type": {"application/jsonx"}}, Sender: valid.Sender}, wantErr: true},
		{name: "content type params", opts: Options{ID: "ops", URL: valid.URL, Headers: http.Header{"Content-Type": {"application/json; charset=utf-8"}}, Sender: valid.Sender}},
		{name: "content type case", opts: Options{ID: "ops", URL: valid.URL, Headers: http.Header{"Content-Type": {"Application/JSON"}}, Sender: valid.Sender}},
		{name: "case-insensitive duplicate header", opts: Options{ID: "ops", URL: valid.URL, Headers: http.Header{"content-type": {"application/json"}, "Content-Type": {"application/json"}}, Sender: valid.Sender}, wantErr: true},
		{name: "case-insensitive duplicate reserved header", opts: Options{ID: "ops", URL: valid.URL, Headers: http.Header{"host": {"evil"}}, Sender: valid.Sender}, wantErr: true},
		{name: "negative timeout", opts: Options{ID: "ops", URL: valid.URL, Timeout: -time.Second, Sender: valid.Sender}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := New(tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("New() = %v, wantErr %t", err, tt.wantErr)
			}
			if err != nil {
				if strings.Contains(err.Error(), "super-secret") {
					t.Fatalf("error leaked credentials: %v", err)
				}
				return
			}
			if w.ID() != tt.opts.ID {
				t.Fatalf("ID() = %q, want %q", w.ID(), tt.opts.ID)
			}
			if got := w.headers.Get("Content-Type"); got != "application/json" && !strings.HasPrefix(got, "application/json;") && !strings.EqualFold(got, "Application/JSON") {
				t.Fatalf("Content-Type = %q", got)
			}
			if w.headers.Get("User-Agent") == "" {
				t.Fatal("User-Agent was not defaulted")
			}
		})
	}
}

func TestNewCanonicalizesHeadersWithoutCaseInsensitiveDuplicates(t *testing.T) {
	tests := []struct {
		name         string
		headers      http.Header
		wantHeaders  map[string]string
		wantMapCount int
	}{
		{
			name:         "lowercase content-type",
			headers:      http.Header{"content-type": {"application/json"}},
			wantHeaders:  map[string]string{"Content-Type": "application/json"},
			wantMapCount: 2,
		},
		{
			name:         "mixed-case content-type",
			headers:      http.Header{"Content-Type": {"application/json; charset=utf-8"}},
			wantHeaders:  map[string]string{"Content-Type": "application/json; charset=utf-8"},
			wantMapCount: 2,
		},
		{
			name:         "lowercase user-agent",
			headers:      http.Header{"user-agent": {"Custom-Agent/1.0"}},
			wantHeaders:  map[string]string{"User-Agent": "Custom-Agent/1.0"},
			wantMapCount: 2,
		},
		{
			name:         "mixed-case user-agent",
			headers:      http.Header{"User-Agent": {"Custom-Agent/1.0"}},
			wantHeaders:  map[string]string{"User-Agent": "Custom-Agent/1.0"},
			wantMapCount: 2,
		},
		{
			name:         "custom lowercase x-api-key",
			headers:      http.Header{"x-api-key": {"header-secret"}},
			wantHeaders:  map[string]string{"X-Api-Key": "header-secret"},
			wantMapCount: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := New(Options{
				ID:      "ops",
				URL:     "https://example.com/hook",
				Headers: tt.headers,
				Sender:  &fakeSender{},
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if len(w.headers) != tt.wantMapCount {
				t.Fatalf("headers map = %v, want %d canonical entries", w.headers, tt.wantMapCount)
			}
			want := map[string]string{
				"Content-Type": "application/json",
				"User-Agent":   "PulseCheck",
			}
			for name, value := range tt.wantHeaders {
				want[name] = value
			}
			for name, value := range want {
				if got := w.headers.Values(name); len(got) != 1 || got[0] != value {
					t.Errorf("header %q = %v, want [%q]", name, got, value)
				}
			}
			for name := range w.headers {
				if canonical := http.CanonicalHeaderKey(name); canonical != name {
					t.Errorf("header key %q is not canonical (%q)", name, canonical)
				}
			}
		})
	}
}

func TestNewBuildsHardenedSender(t *testing.T) {
	w, err := New(Options{ID: "ops", URL: "https://example.com/hook"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if w.sender == nil {
		t.Fatal("sender was not created")
	}
	if _, ok := w.sender.(*httpsender.Sender); !ok {
		t.Fatalf("sender type = %T, want *httpsender.Sender", w.sender)
	}
}

func TestSendDeliversVersionedPayload(t *testing.T) {
	var method, contentType, userAgent, authorization string
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		contentType = r.Header.Get("Content-Type")
		userAgent = r.Header.Get("User-Agent")
		authorization = r.Header.Get("Authorization")
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	w, err := New(Options{
		ID:                   "ops",
		URL:                  server.URL + "/hook",
		Headers:              http.Header{"Authorization": {"Bearer header-secret"}},
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	event := openedEvent()
	if err := w.Send(context.Background(), event); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if method != http.MethodPost {
		t.Fatalf("method = %q, want POST", method)
	}
	if contentType != "application/json" {
		t.Fatalf("Content-Type = %q", contentType)
	}
	if userAgent != "PulseCheck" {
		t.Fatalf("User-Agent = %q", userAgent)
	}
	if authorization != "Bearer header-secret" {
		t.Fatalf("Authorization = %q", authorization)
	}

	decoded, err := notify.DecodeEvent(body)
	if err != nil {
		t.Fatalf("sent payload is not the versioned contract: %v", err)
	}
	if decoded.ID != event.ID || decoded.Type != event.Type {
		t.Fatalf("decoded identity = %+v, want %+v", decoded, event)
	}
	if decoded.Monitor != event.Monitor || decoded.Incident != event.Incident || decoded.Status != event.Status {
		t.Fatalf("decoded metadata = %+v, want %+v", decoded, event)
	}
	if decoded.Summary != event.Summary {
		t.Fatalf("decoded summary = %q, want %q", decoded.Summary, event.Summary)
	}
	if !decoded.OccurredAt.Equal(event.OccurredAt) {
		t.Fatalf("decoded occurred_at = %s, want %s", decoded.OccurredAt, event.OccurredAt)
	}

	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("payload JSON: %v", err)
	}
	if raw["version"] != float64(notify.PayloadVersion) {
		t.Fatalf("payload version = %v", raw["version"])
	}
	if raw["event_id"] != event.ID {
		t.Fatalf("payload event_id = %v", raw["event_id"])
	}
	if strings.Contains(string(body), "header-secret") {
		t.Fatal("payload leaked a header value")
	}
}

func TestSendUsesHardenedTransport(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	blocked, err := New(Options{
		ID:             "ops",
		URL:            server.URL,
		AllowPlaintext: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = blocked.Send(context.Background(), openedEvent())
	if err == nil {
		t.Fatal("loopback delivery was allowed")
	}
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

	allowed, err := New(Options{
		ID:                   "ops",
		URL:                  server.URL,
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := allowed.Send(context.Background(), openedEvent()); err != nil {
		t.Fatalf("allowed Send: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("server hits = %d, want 1", hits.Load())
	}
}

func TestSendClassifiesHTTPStatus(t *testing.T) {
	tests := []struct {
		name           string
		status         int
		retryAfter     string
		redirect       bool
		wantPermanent  bool
		wantRetryAfter time.Duration
	}{
		{name: "204", status: http.StatusNoContent},
		{name: "400", status: http.StatusBadRequest, wantPermanent: true},
		{name: "401", status: http.StatusUnauthorized, wantPermanent: true},
		{name: "403", status: http.StatusForbidden, wantPermanent: true},
		{name: "404", status: http.StatusNotFound, wantPermanent: true},
		{name: "408", status: http.StatusRequestTimeout},
		{name: "429", status: http.StatusTooManyRequests, retryAfter: "120", wantRetryAfter: 2 * time.Minute},
		{name: "500", status: http.StatusInternalServerError},
		{name: "501", status: http.StatusNotImplemented, wantPermanent: true},
		{name: "503", status: http.StatusServiceUnavailable, retryAfter: "30", wantRetryAfter: 30 * time.Second},
		{name: "505", status: http.StatusHTTPVersionNotSupported, wantPermanent: true},
		{name: "302 without location", status: http.StatusFound, wantPermanent: true},
		{name: "302 with location", status: http.StatusFound, redirect: true, wantPermanent: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var targetHits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer target.Close()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				if tt.redirect {
					http.Redirect(w, r, target.URL, http.StatusFound)
					return
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte("response-body-secret"))
			}))
			defer server.Close()

			w, err := New(Options{
				ID:                   "ops",
				URL:                  server.URL + "/hook/super-secret-token",
				Headers:              http.Header{"Authorization": {"Bearer header-secret"}},
				AllowPlaintext:       true,
				AllowPrivateNetworks: true,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			err = w.Send(context.Background(), openedEvent())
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
			if deliveryErr.RetryAfterDuration() != tt.wantRetryAfter {
				t.Fatalf("retry after = %s, want %s", deliveryErr.RetryAfterDuration(), tt.wantRetryAfter)
			}
			if tt.redirect && !errors.Is(err, httpsender.ErrRedirectNotFollowed) {
				t.Fatalf("redirect error = %v, want redirect-not-followed", err)
			}
			if targetHits.Load() != 0 {
				t.Fatalf("redirect target was reached %d times", targetHits.Load())
			}
			for _, secret := range []string{"super-secret-token", "header-secret", "response-body-secret"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestSendRejectsInvalidEventWithoutCallingSender(t *testing.T) {
	fake := &fakeSender{}
	w, err := New(Options{ID: "ops", URL: "https://example.com/hook", Sender: fake})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	invalid := openedEvent()
	invalid.Version = notify.PayloadVersion + 1
	err = w.Send(context.Background(), invalid)
	if err == nil {
		t.Fatal("invalid version accepted")
	}
	if fake.calls != 0 {
		t.Fatalf("sender was called %d times", fake.calls)
	}
	var deliveryErr *notify.DeliveryError
	if !errors.As(err, &deliveryErr) || !deliveryErr.IsPermanent() {
		t.Fatalf("classification = %v, want permanent", err)
	}
	if !errors.Is(err, notify.ErrUnsupportedVersion) {
		t.Fatalf("error = %v, want unsupported version", err)
	}
	if strings.Contains(err.Error(), invalid.Summary) {
		t.Fatalf("error leaked summary: %v", err)
	}

	if err := w.Send(context.Background(), notify.Event{}); err == nil {
		t.Fatal("zero event accepted")
	}
}

func TestSendNilContext(t *testing.T) {
	fake := &fakeSender{}
	w, err := New(Options{ID: "ops", URL: "https://example.com/hook", Sender: fake})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = w.Send(nil, openedEvent())
	if err == nil {
		t.Fatal("nil context accepted")
	}
	if fake.calls != 0 {
		t.Fatalf("sender was called %d times", fake.calls)
	}
	var deliveryErr *notify.DeliveryError
	if !errors.As(err, &deliveryErr) || !deliveryErr.IsPermanent() {
		t.Fatalf("classification = %v, want permanent", err)
	}
}

func TestSendTimeoutIsTransient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	w, err := New(Options{
		ID:                   "ops",
		URL:                  server.URL,
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
		Timeout:              30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = w.Send(context.Background(), openedEvent())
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
		URL:                  server.URL,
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
	if strings.Contains(err.Error(), server.URL) {
		t.Fatalf("error leaked URL: %v", err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	trusted, err := New(Options{
		ID:                   "ops",
		URL:                  server.URL,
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

func TestWebhookStringRedactsSecrets(t *testing.T) {
	opts := Options{
		ID:      "ops",
		URL:     "https://example.com/hook/url-secret",
		Headers: http.Header{"Authorization": {"Bearer header-secret"}},
		Sender:  &fakeSender{},
	}
	w, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, value := range []any{w, opts} {
		for _, format := range []string{"%v", "%+v", "%#v"} {
			text := fmt.Sprintf(format, value)
			for _, secret := range []string{"url-secret", "header-secret"} {
				if strings.Contains(text, secret) {
					t.Fatalf("%s leaked %q: %s", format, secret, text)
				}
			}
			if !strings.Contains(text, "REDACTED") {
				t.Fatalf("%s did not mark the URL as redacted: %s", format, text)
			}
		}
	}
}

func TestWebhookNilReceiver(t *testing.T) {
	var w *Webhook
	if w.ID() != "" {
		t.Fatalf("nil ID = %q", w.ID())
	}
	if !strings.Contains(w.String(), "nil") {
		t.Fatalf("nil String = %q", w.String())
	}
	if err := w.Send(context.Background(), openedEvent()); err == nil {
		t.Fatal("nil receiver accepted a send")
	}
}

func TestSendConcurrent(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	w, err := New(Options{
		ID:                   "ops",
		URL:                  server.URL,
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	const workers = 20
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- w.Send(context.Background(), openedEvent())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Send: %v", err)
		}
	}
	if hits.Load() != workers {
		t.Fatalf("server hits = %d, want %d", hits.Load(), workers)
	}
}
