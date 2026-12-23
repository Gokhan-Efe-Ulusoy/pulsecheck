package telegram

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

func TestNewValidatesConfiguration(t *testing.T) {
	valid := Options{
		ID:     "ops",
		Token:  "123456:ABC-DEF",
		ChatID: int64(42),
		Sender: &fakeSender{},
	}

	tests := []struct {
		name    string
		opts    Options
		wantErr bool
	}{
		{name: "valid", opts: valid},
		{name: "empty id", opts: Options{Token: valid.Token, ChatID: valid.ChatID, Sender: valid.Sender}, wantErr: true},
		{name: "padded id", opts: Options{ID: " ops ", Token: valid.Token, ChatID: valid.ChatID, Sender: valid.Sender}, wantErr: true},
		{name: "empty token", opts: Options{ID: "ops", ChatID: valid.ChatID, Sender: valid.Sender}, wantErr: true},
		{name: "padded token", opts: Options{ID: "ops", Token: " 123456:ABC ", ChatID: valid.ChatID, Sender: valid.Sender}, wantErr: true},
		{name: "token with slash", opts: Options{ID: "ops", Token: "123/456", ChatID: valid.ChatID, Sender: valid.Sender}, wantErr: true},
		{name: "token with space", opts: Options{ID: "ops", Token: "123 456", ChatID: valid.ChatID, Sender: valid.Sender}, wantErr: true},
		{name: "empty chat id", opts: Options{ID: "ops", Token: valid.Token, Sender: valid.Sender}, wantErr: true},
		{name: "nil chat id", opts: Options{ID: "ops", Token: valid.Token, ChatID: nil, Sender: valid.Sender}, wantErr: true},
		{name: "username chat id", opts: Options{ID: "ops", Token: valid.Token, ChatID: "@channel", Sender: valid.Sender}},
		{name: "numeric string", opts: Options{ID: "ops", Token: valid.Token, ChatID: "-1001234567890", Sender: valid.Sender}},
		{name: "plaintext base blocked", opts: Options{ID: "ops", Token: valid.Token, ChatID: 1, APIBase: "http://api.telegram.org", Sender: valid.Sender}, wantErr: true},
		{name: "plaintext base allowed", opts: Options{ID: "ops", Token: valid.Token, ChatID: 1, APIBase: "http://api.telegram.org", AllowPlaintext: true, Sender: valid.Sender}},
		{name: "insecure skip verify does not allow plaintext base", opts: Options{ID: "ops", Token: valid.Token, ChatID: 1, APIBase: "http://api.telegram.org", InsecureSkipVerify: true, Sender: valid.Sender}, wantErr: true},
		{name: "relative base", opts: Options{ID: "ops", Token: valid.Token, ChatID: 1, APIBase: "/api", Sender: valid.Sender}, wantErr: true},
		{name: "query base", opts: Options{ID: "ops", Token: valid.Token, ChatID: 1, APIBase: "https://api.telegram.org?x=1", Sender: valid.Sender}, wantErr: true},
		{name: "negative timeout", opts: Options{ID: "ops", Token: valid.Token, ChatID: 1, Timeout: -time.Second, Sender: valid.Sender}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tg, err := New(tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("New() = %v, wantErr %t", err, tt.wantErr)
			}
			if err != nil {
				if strings.Contains(err.Error(), "ABC") && strings.Contains(err.Error(), "123") {
					t.Fatalf("error leaked the token: %v", err)
				}
				return
			}
			if tg.ID() != tt.opts.ID {
				t.Fatalf("ID() = %q, want %q", tg.ID(), tt.opts.ID)
			}
		})
	}
}

func TestNewBuildsHardenedSender(t *testing.T) {
	tg, err := New(Options{ID: "ops", Token: "123:ABC", ChatID: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, ok := tg.sender.(*httpsender.Sender); !ok {
		t.Fatalf("sender type = %T, want *httpsender.Sender", tg.sender)
	}
}

func TestSendPlainText(t *testing.T) {
	var (
		mu      sync.Mutex
		method  string
		ct      string
		path    string
		rawBody []byte
		payload struct {
			ChatID                json.RawMessage `json:"chat_id"`
			Text                  string          `json:"text"`
			DisableWebPagePreview bool            `json:"disable_web_page_preview"`
			ParseMode             *string         `json:"parse_mode"`
		}
	)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		method = r.Method
		ct = r.Header.Get("Content-Type")
		path = r.URL.Path
		rawBody = body
		_ = json.Unmarshal(body, &payload)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer server.Close()

	tg, err := New(Options{
		ID:                   "ops",
		Token:                "123456:ABC-DEF",
		ChatID:               int64(-1001234567890),
		APIBase:              server.URL,
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := tg.Send(context.Background(), openedEvent()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-done

	if method != http.MethodPost {
		t.Fatalf("method = %q, want POST", method)
	}
	if ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if path != "/bot123456:ABC-DEF/sendMessage" {
		t.Fatalf("path = %q", path)
	}
	if got := string(payload.ChatID); got != "-1001234567890" {
		t.Fatalf("chat_id raw = %s, want numeric -1001234567890", got)
	}
	for _, want := range []string{"Incident opened", "API Health (api)", "UP -> DOWN", "Incident: 42", "connection refused"} {
		if !strings.Contains(payload.Text, want) {
			t.Fatalf("text %q missing %q", payload.Text, want)
		}
	}
	if payload.ParseMode != nil {
		t.Fatalf("parse_mode was set: %q", *payload.ParseMode)
	}
	if !payload.DisableWebPagePreview {
		t.Fatal("disable_web_page_preview was not set")
	}
	if strings.Contains(string(rawBody), "ABC-DEF") {
		t.Fatal("request body leaked the bot token")
	}
}

func TestSendUsernameChatID(t *testing.T) {
	var (
		mu      sync.Mutex
		payload struct {
			ChatID json.RawMessage `json:"chat_id"`
		}
	)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(body, &payload)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	tg, err := New(Options{
		ID:                   "ops",
		Token:                "123:ABC",
		ChatID:               "@my_channel",
		APIBase:              server.URL,
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := tg.Send(context.Background(), openedEvent()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	<-done
	if got := string(payload.ChatID); got != `"@my_channel"` {
		t.Fatalf("chat_id raw = %s, want quoted username", got)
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
		{name: "200", status: http.StatusOK},
		{name: "400", status: http.StatusBadRequest, wantPermanent: true},
		{name: "401", status: http.StatusUnauthorized, wantPermanent: true},
		{name: "403", status: http.StatusForbidden, wantPermanent: true},
		{name: "404", status: http.StatusNotFound, wantPermanent: true},
		{name: "408", status: http.StatusRequestTimeout},
		{name: "429 header", status: http.StatusTooManyRequests, header: "30", wantAfter: 30 * time.Second},
		{name: "429 parameters", status: http.StatusTooManyRequests, body: `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":25}}`, wantAfter: 25 * time.Second},
		{name: "429 both", status: http.StatusTooManyRequests, header: "10", body: `{"parameters":{"retry_after":45}}`, wantAfter: 45 * time.Second},
		{name: "429 caps", status: http.StatusTooManyRequests, body: `{"parameters":{"retry_after":999999999}}`, wantAfter: httpsender.MaxRetryAfter},
		{name: "429 free-form only", status: http.StatusTooManyRequests, body: `{"description":"retry after 30"}`},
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
				switch {
				case tt.body != "":
					_, _ = w.Write([]byte(tt.body))
				case tt.status == http.StatusOK:
					_, _ = w.Write([]byte(`{"ok":true}`))
				}
			}))
			defer server.Close()

			tg, err := New(Options{
				ID:                   "ops",
				Token:                "123:SUPER-SECRET-token",
				ChatID:               42,
				APIBase:              server.URL,
				AllowPlaintext:       true,
				AllowPrivateNetworks: true,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			err = tg.Send(context.Background(), openedEvent())
			if tt.status == http.StatusOK {
				if err != nil {
					t.Fatalf("200 Send: %v", err)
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
			for _, secret := range []string{"SUPER-SECRET", tt.body} {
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
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	tg, err := New(Options{
		ID:                   "ops",
		Token:                "123:ABC",
		ChatID:               1,
		APIBase:              server.URL,
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
		Timeout:              30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = tg.Send(context.Background(), openedEvent())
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
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	untrusted, err := New(Options{
		ID:                   "ops",
		Token:                "123:ABC",
		ChatID:               1,
		APIBase:              server.URL,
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
		Token:                "123:ABC",
		ChatID:               1,
		APIBase:              server.URL,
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
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	tg, err := New(Options{
		ID:             "ops",
		Token:          "123:ABC",
		ChatID:         1,
		APIBase:        server.URL,
		AllowPlaintext: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = tg.Send(context.Background(), openedEvent())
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
	tg, err := New(Options{ID: "ops", Token: "123:ABC", ChatID: 1, Sender: fake})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	invalid := openedEvent()
	invalid.Version = notify.PayloadVersion + 1
	err = tg.Send(context.Background(), invalid)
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
}

func TestSendNilContext(t *testing.T) {
	fake := &fakeSender{}
	tg, err := New(Options{ID: "ops", Token: "123:ABC", ChatID: 1, Sender: fake})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = tg.Send(nil, openedEvent())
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

func TestStringRedactsTokenAndChatID(t *testing.T) {
	opts := Options{
		ID:     "ops",
		Token:  "123456:SUPER-SECRET-token",
		ChatID: -1001234567890,
		Sender: &fakeSender{},
	}
	tg, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, value := range []any{tg, opts} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			text := fmt.Sprintf(format, value)
			for _, secret := range []string{"SUPER-SECRET", "1001234567890"} {
				if strings.Contains(text, secret) {
					t.Fatalf("%s leaked %q: %s", format, secret, text)
				}
			}
			if !strings.Contains(text, "REDACTED") {
				t.Fatalf("%s did not mark secrets as redacted: %s", format, text)
			}
		}
	}
}

func TestSendTelegramEnvelopeClassification(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		wantOK        bool
		wantPermanent bool
		wantAfter     time.Duration
	}{
		{name: "ok true", body: `{"ok":true,"result":{"message_id":1}}`, wantOK: true},
		{name: "ok false bad request", body: `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`, wantPermanent: true},
		{name: "ok false unauthorized", body: `{"ok":false,"error_code":401,"description":"Unauthorized"}`, wantPermanent: true},
		{name: "ok false request timeout", body: `{"ok":false,"error_code":408}`},
		{name: "ok false too early", body: `{"ok":false,"error_code":425}`},
		{name: "ok false rate limited with hint", body: `{"ok":false,"error_code":429,"parameters":{"retry_after":7}}`, wantAfter: 7 * time.Second},
		{name: "ok false rate limited capped", body: `{"ok":false,"error_code":429,"parameters":{"retry_after":999999999}}`, wantAfter: httpsender.MaxRetryAfter},
		{name: "ok false server error", body: `{"ok":false,"error_code":500}`},
		{name: "ok false not implemented", body: `{"ok":false,"error_code":501}`, wantPermanent: true},
		{name: "ok false version unsupported", body: `{"ok":false,"error_code":505}`, wantPermanent: true},
		{name: "ok false without error code", body: `{"ok":false}`},
		{name: "missing ok", body: `{"result":{}}`},
		{name: "empty body", body: ``},
		{name: "malformed JSON", body: `{"ok":`},
		{name: "trailing data", body: `{"ok":true}{"ok":false}`},
		{name: "redacts description", body: `{"ok":false,"error_code":400,"description":"SUPER-SECRET-description"}`, wantPermanent: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				if tt.body != "" {
					_, _ = w.Write([]byte(tt.body))
				}
			}))
			defer server.Close()

			tg, err := New(Options{
				ID:                   "ops",
				Token:                "123:SUPER-SECRET-token",
				ChatID:               987654321,
				APIBase:              server.URL,
				AllowPlaintext:       true,
				AllowPrivateNetworks: true,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			err = tg.Send(context.Background(), openedEvent())
			if tt.wantOK {
				if err != nil {
					t.Fatalf("Send: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("application failure was accepted")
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
			for _, secret := range []string{"SUPER-SECRET", "987654321", tt.body} {
				if secret != "" && strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestSendReadsSuccessBodyAndRejectsOversizedEnvelope(t *testing.T) {
	fake := &fakeSender{}
	tg, err := New(Options{ID: "ops", Token: "123:ABC", ChatID: 1, Sender: fake})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	fake.resp = &httpsender.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`)}
	if err := tg.Send(context.Background(), openedEvent()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !fake.lastReq.ReadSuccessBody {
		t.Fatal("Telegram did not opt into reading the 2xx response body")
	}

	fake.resp = &httpsender.Response{
		StatusCode: http.StatusOK,
		Body:       []byte(strings.Repeat(" ", httpsender.MaxResponseBodyBytes+1)),
	}
	err = tg.Send(context.Background(), openedEvent())
	var deliveryErr *notify.DeliveryError
	if err == nil || !errors.As(err, &deliveryErr) || deliveryErr.IsPermanent() {
		t.Fatalf("oversized envelope = %v, want transient delivery error", err)
	}

	// A valid envelope followed by data beyond the bound is still oversized:
	// truncation must be detected rather than hidden by a valid JSON prefix.
	fake.resp = &httpsender.Response{StatusCode: http.StatusOK, Body: []byte(`{"ok":true}`), BodyTruncated: true}
	err = tg.Send(context.Background(), openedEvent())
	if err == nil || !errors.As(err, &deliveryErr) || deliveryErr.IsPermanent() {
		t.Fatalf("truncated envelope = %v, want transient delivery error", err)
	}
}

func TestSendRejectsIncompleteSuccessEnvelopeFromRealServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, buf, err := hijacker.Hijack()
		if err != nil {
			return
		}
		// The valid JSON prefix says ok:true, but the body is incomplete:
		// Content-Length promises more bytes than are sent before close.
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\nConnection: close\r\n\r\n{\"ok\":true}")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer server.Close()

	tg, err := New(Options{
		ID:                   "ops",
		Token:                "123:ABC",
		ChatID:               1,
		APIBase:              server.URL,
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = tg.Send(context.Background(), openedEvent())
	if err == nil {
		t.Fatal("incomplete 2xx Telegram response accepted as delivered")
	}
	var deliveryErr *notify.DeliveryError
	if !errors.As(err, &deliveryErr) || deliveryErr.IsPermanent() {
		t.Fatalf("classification = %v, want transient delivery error", err)
	}
	if !errors.Is(err, httpsender.ErrTransport) {
		t.Fatalf("error = %v, want transport read failure", err)
	}
	for _, secret := range []string{"123:ABC", `{"ok":true}`} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked %q: %v", secret, err)
		}
	}
}

func TestSendNilReceiver(t *testing.T) {
	var tg *Telegram
	if tg.ID() != "" {
		t.Fatalf("nil ID = %q", tg.ID())
	}
	if !strings.Contains(tg.String(), "nil") {
		t.Fatalf("nil String = %q", tg.String())
	}
	if err := tg.Send(context.Background(), openedEvent()); err == nil {
		t.Fatal("nil receiver accepted a send")
	}
}

func TestRateLimitHint(t *testing.T) {
	tests := []struct {
		name string
		code int
		body string
		want time.Duration
	}{
		{name: "not 429", code: 500, body: `{"parameters":{"retry_after":30}}`, want: 0},
		{name: "empty", code: 429, body: "", want: 0},
		{name: "invalid JSON", code: 429, body: "not json", want: 0},
		{name: "missing", code: 429, body: `{"ok":false}`, want: 0},
		{name: "zero", code: 429, body: `{"parameters":{"retry_after":0}}`, want: 0},
		{name: "negative", code: 429, body: `{"parameters":{"retry_after":-5}}`, want: 0},
		{name: "seconds", code: 429, body: `{"parameters":{"retry_after":25}}`, want: 25 * time.Second},
		{name: "cap", code: 429, body: `{"parameters":{"retry_after":999999999}}`, want: httpsender.MaxRetryAfter},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rateLimitHint(tt.code, []byte(tt.body)); got != tt.want {
				t.Fatalf("rateLimitHint() = %s, want %s", got, tt.want)
			}
		})
	}
}

type fakeSender struct {
	mu      sync.Mutex
	calls   int
	lastReq httpsender.Request
	resp    *httpsender.Response
	err     error
}

func (f *fakeSender) Do(_ context.Context, req httpsender.Request) (*httpsender.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastReq = req
	return f.resp, f.err
}
