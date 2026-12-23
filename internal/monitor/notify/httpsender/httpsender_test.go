package httpsender

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newSender(t *testing.T, opts Options) *Sender {
	t.Helper()
	sender, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(sender.CloseIdleConnections)
	return sender
}

func do(t *testing.T, sender *Sender, rawURL string, headers http.Header, body []byte) (*Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return sender.Do(ctx, Request{URL: rawURL, Header: headers, Body: body})
}

func TestNewValidatesOptions(t *testing.T) {
	if _, err := New(Options{Timeout: -time.Second}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("negative timeout error = %v, want invalid request", err)
	}

	sender, err := New(Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sender.CloseIdleConnections()

	var nilSender *Sender
	nilSender.CloseIdleConnections()
	if _, err := nilSender.Do(context.Background(), Request{URL: "https://example.com"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil sender error = %v, want invalid request", err)
	}

	transport, ok := sender.client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("sender does not use *http.Transport")
	}
	if transport.TLSClientConfig == nil || transport.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("TLS minimum = %v, want TLS 1.2", transport.TLSClientConfig)
	}
	if transport.Proxy != nil {
		t.Fatal("transport must not use an environment proxy")
	}
}

func TestDoRejectsInvalidRequests(t *testing.T) {
	const localURL = "https://127.0.0.1:1/hook"
	secretBody := "super-secret-body-value"
	secretHeader := "super-secret-header-value"

	sender := newSender(t, Options{Timeout: time.Second})
	httpSender := newSender(t, Options{Timeout: time.Second})

	headers := make(http.Header)
	for i := 0; i < MaxRequestHeaders+1; i++ {
		headers.Set(fmt.Sprintf("X-Test-%d", i), "value")
	}
	largeHeaders := make(http.Header)
	for i := 0; i < 9; i++ {
		largeHeaders.Set(fmt.Sprintf("X-Large-%d", i), strings.Repeat("a", MaxHeaderValueBytes))
	}

	tests := []struct {
		name    string
		ctx     context.Context
		sender  *Sender
		req     Request
		want    error
		secrets []string
	}{
		{
			name:   "nil context",
			ctx:    nil,
			sender: sender,
			req:    Request{URL: localURL, Body: []byte(`{}`)},
			want:   ErrInvalidRequest,
		},
		{
			name:   "unsupported method",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{Method: http.MethodGet, URL: localURL},
			want:   ErrInvalidRequest,
		},
		{
			name:   "empty URL",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: ""},
			want:   ErrURLNotAllowed,
		},
		{
			name:   "relative URL",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: "/hook"},
			want:   ErrURLNotAllowed,
		},
		{
			name:   "missing host",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: "https://"},
			want:   ErrURLNotAllowed,
		},
		{
			name:   "javascript scheme",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: "javascript:alert(1)"},
			want:   ErrUnsupportedScheme,
		},
		{
			name:   "plaintext blocked",
			ctx:    context.Background(),
			sender: httpSender,
			req:    Request{URL: "http://127.0.0.1:1/hook"},
			want:   ErrUnsupportedScheme,
		},
		{
			name:    "credentials rejected",
			ctx:     context.Background(),
			sender:  sender,
			req:     Request{URL: "https://user:super-secret-password@example.com/hook"},
			want:    ErrURLNotAllowed,
			secrets: []string{"super-secret-password"},
		},
		{
			name:   "fragment rejected",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: "https://example.com/hook#fragment"},
			want:   ErrURLNotAllowed,
		},
		{
			name:   "backslash rejected",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: `https://example.com\@evil.example/hook`},
			want:   ErrURLNotAllowed,
		},
		{
			name:   "control character rejected",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: "https://example.com/hook\n"},
			want:   ErrURLNotAllowed,
		},
		{
			name:   "invalid port rejected",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: "https://example.com:70000/hook"},
			want:   ErrURLNotAllowed,
		},
		{
			name:   "URL too long",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: "https://example.com/" + strings.Repeat("a", MaxURLLength)},
			want:   ErrURLNotAllowed,
		},
		{
			name:    "body too large",
			ctx:     context.Background(),
			sender:  sender,
			req:     Request{URL: localURL, Body: append([]byte(secretBody), bytes.Repeat([]byte("a"), MaxRequestBodyBytes)...)},
			want:    ErrInvalidRequest,
			secrets: []string{secretBody},
		},
		{
			name:   "too many headers",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: localURL, Header: headers},
			want:   ErrInvalidRequest,
		},
		{
			name:   "invalid header name",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: localURL, Header: http.Header{"Bad Header": {"value"}}},
			want:   ErrInvalidRequest,
		},
		{
			name:   "reserved host header",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: localURL, Header: http.Header{"Host": {"evil.example"}}},
			want:   ErrInvalidRequest,
		},
		{
			name:    "header value newline",
			ctx:     context.Background(),
			sender:  sender,
			req:     Request{URL: localURL, Header: http.Header{"X-Test": {secretHeader + "\r\nInjected: 1"}}},
			want:    ErrInvalidRequest,
			secrets: []string{secretHeader},
		},
		{
			name:   "duplicate header case",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: localURL, Header: http.Header{"X-Test": {"a"}, "x-test": {"b"}}},
			want:   ErrInvalidRequest,
		},
		{
			name:   "header value too long",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: localURL, Header: http.Header{"X-Test": {strings.Repeat("a", MaxHeaderValueBytes+1)}}},
			want:   ErrInvalidRequest,
		},
		{
			name:   "headers too large",
			ctx:    context.Background(),
			sender: sender,
			req:    Request{URL: localURL, Header: largeHeaders},
			want:   ErrInvalidRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.sender.Do(tt.ctx, tt.req)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if !IsPermanent(err) {
				t.Fatalf("error is not permanent: %v", err)
			}
			for _, secret := range tt.secrets {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestDoBlocksInternalAddressesByDefault(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	blocked := newSender(t, Options{AllowPlaintext: true})
	_, blockedErr := do(t, blocked, server.URL, nil, []byte(`{}`))
	if !errors.Is(blockedErr, ErrBlockedAddress) {
		t.Fatalf("loopback error = %v, want blocked address", blockedErr)
	}
	if !IsPermanent(blockedErr) {
		t.Fatalf("blocked address marked transient: %v", blockedErr)
	}
	if hits.Load() != 0 {
		t.Fatalf("blocked request reached the server %d times", hits.Load())
	}

	// localhost resolves through DNS to loopback/::1. The dial-time check must
	// reject the resolved address rather than trusting the hostname.
	localhostURL := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	if _, err := do(t, blocked, localhostURL, nil, []byte(`{}`)); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("localhost error = %v, want blocked address", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("localhost request reached the server %d times", hits.Load())
	}

	allowed := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	resp, err := do(t, allowed, server.URL, nil, []byte(`{}`))
	if err != nil {
		t.Fatalf("allow_private_networks request: %v", err)
	}
	if resp == nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("response = %+v, want 204", resp)
	}
	if hits.Load() != 1 {
		t.Fatalf("server hits = %d, want 1", hits.Load())
	}
}

func TestDoRequiresHTTPSByDefault(t *testing.T) {
	sender := newSender(t, Options{Timeout: time.Second})
	_, err := do(t, sender, "http://127.0.0.1:1/hook", nil, nil)
	if !errors.Is(err, ErrUnsupportedScheme) {
		t.Fatalf("plaintext error = %v, want unsupported scheme", err)
	}
	if !IsPermanent(err) {
		t.Fatalf("plaintext error is not permanent: %v", err)
	}

	insecure := newSender(t, Options{AllowPlaintext: true, Timeout: time.Second})
	_, err = do(t, insecure, "http://127.0.0.1:1/hook", nil, nil)
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("insecure private error = %v, want blocked address", err)
	}
}

func TestDoHTTPSVerifiesCertificatesAndUsesTLS12(t *testing.T) {
	var version uint16
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		version = r.TLS.Version
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())

	trusted := newSender(t, Options{AllowPrivateNetworks: true, RootCAs: pool})
	resp, err := do(t, trusted, server.URL, nil, []byte(`{}`))
	if err != nil {
		t.Fatalf("trusted TLS request: %v", err)
	}
	if resp == nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("response = %+v, want 204", resp)
	}
	if version < tls.VersionTLS12 {
		t.Fatalf("negotiated TLS version = %#x, want at least TLS 1.2", version)
	}

	untrusted := newSender(t, Options{AllowPrivateNetworks: true})
	_, err = do(t, untrusted, server.URL, nil, []byte(`{}`))
	if !errors.Is(err, ErrTLSVerification) {
		t.Fatalf("untrusted certificate error = %v, want TLS verification", err)
	}
	if !IsPermanent(err) {
		t.Fatalf("untrusted certificate error is not permanent: %v", err)
	}
}

func TestDoTransportFlagsAreIndependent(t *testing.T) {
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer tlsServer.Close()
	plainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer plainServer.Close()

	// allow_plaintext never disables TLS certificate verification.
	plaintextOnly := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	if _, err := do(t, plaintextOnly, tlsServer.URL, nil, []byte(`{}`)); !errors.Is(err, ErrTLSVerification) {
		t.Fatalf("allow_plaintext untrusted TLS error = %v, want TLS verification", err)
	}
	if resp, err := do(t, plaintextOnly, plainServer.URL, nil, []byte(`{}`)); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("allow_plaintext HTTP request = %+v, %v", resp, err)
	}

	// insecure_skip_verify never permits plaintext HTTP.
	skipVerifyOnly := newSender(t, Options{InsecureSkipVerify: true, AllowPrivateNetworks: true})
	if _, err := do(t, skipVerifyOnly, plainServer.URL, nil, []byte(`{}`)); !errors.Is(err, ErrUnsupportedScheme) {
		t.Fatalf("insecure_skip_verify HTTP error = %v, want unsupported scheme", err)
	}
	if resp, err := do(t, skipVerifyOnly, tlsServer.URL, nil, []byte(`{}`)); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("insecure_skip_verify TLS request = %+v, %v", resp, err)
	}
}

func TestDoSuccessBodyIsOptInAndBounded(t *testing.T) {
	small := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer small.Close()

	sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := sender.Do(ctx, Request{URL: small.URL, Body: []byte(`{}`)})
	if err != nil {
		t.Fatalf("Do without ReadSuccessBody: %v", err)
	}
	if len(resp.Body) != 0 {
		t.Fatalf("success body = %q, want empty when not opted in", resp.Body)
	}

	resp, err = sender.Do(ctx, Request{URL: small.URL, Body: []byte(`{}`), ReadSuccessBody: true})
	if err != nil {
		t.Fatalf("Do with ReadSuccessBody: %v", err)
	}
	if string(resp.Body) != `{"ok":true}` {
		t.Fatalf("success body = %q, want the JSON envelope", resp.Body)
	}

	large := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(append(bytes.Repeat([]byte("a"), MaxResponseBodyBytes*2), []byte("secret-tail")...))
	}))
	defer large.Close()

	resp, err = sender.Do(ctx, Request{URL: large.URL, Body: []byte(`{}`), ReadSuccessBody: true})
	if err != nil {
		t.Fatalf("Do large success body: %v", err)
	}
	if len(resp.Body) != MaxResponseBodyBytes {
		t.Fatalf("success body length = %d, want %d", len(resp.Body), MaxResponseBodyBytes)
	}
	if !resp.BodyTruncated {
		t.Fatal("oversized success body was not marked truncated")
	}
	if strings.Contains(string(resp.Body), "secret-tail") {
		t.Fatal("success body was not bounded")
	}
	if resp, err = sender.Do(ctx, Request{URL: small.URL, Body: []byte(`{}`), ReadSuccessBody: true}); err != nil || resp.BodyTruncated {
		t.Fatalf("small success body truncated = %t, err = %v", resp != nil && resp.BodyTruncated, err)
	}
}

func TestDoRejectsRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()

	sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	_, err := do(t, sender, redirect.URL, nil, []byte(`{}`))
	if !errors.Is(err, ErrRedirectNotFollowed) {
		t.Fatalf("redirect error = %v, want redirect-not-followed", err)
	}
	if !IsPermanent(err) {
		t.Fatalf("redirect error is not permanent: %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target was reached %d times", targetHits.Load())
	}

	// A 3xx without Location is a normal response and must still be terminal.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusFound)
	}))
	defer plain.Close()
	resp, err := do(t, sender, plain.URL, nil, []byte(`{}`))
	if err == nil {
		t.Fatal("3xx without Location accepted")
	}
	var statusErr *StatusError
	if !errors.As(err, &statusErr) || statusErr.Code != http.StatusFound {
		t.Fatalf("3xx error = %v, want status 302", err)
	}
	if !IsPermanent(err) {
		t.Fatalf("3xx error is not permanent: %v", err)
	}
	if resp == nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("response = %+v, want 302", resp)
	}
}

func TestDoTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	sender := newSender(t, Options{
		AllowPlaintext:       true,
		AllowPrivateNetworks: true,
		Timeout:              30 * time.Millisecond,
	})
	start := time.Now()
	_, err := do(t, sender, server.URL, nil, []byte(`{}`))
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("timeout error = %v, want timeout", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout does not wrap context deadline: %v", err)
	}
	if IsPermanent(err) {
		t.Fatalf("timeout marked permanent: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestDoContextCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		close(done)
	}))
	defer server.Close()

	sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := sender.Do(ctx, Request{URL: server.URL, Body: []byte(`{}`)})
		result <- err
	}()

	<-started
	cancel()
	err := <-result
	if !errors.Is(err, ErrCanceled) {
		t.Fatalf("cancellation error = %v, want canceled", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation does not wrap context.Canceled: %v", err)
	}
	if IsPermanent(err) {
		t.Fatalf("cancellation marked permanent: %v", err)
	}

	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not finish")
	}
}

func TestDoClassifiesHTTPStatus(t *testing.T) {
	tests := []struct {
		name           string
		status         int
		retryAfter     string
		wantRetryable  bool
		wantRetryAfter time.Duration
	}{
		{name: "200", status: http.StatusOK},
		{name: "204", status: http.StatusNoContent},
		{name: "299", status: 299},
		{name: "400", status: http.StatusBadRequest},
		{name: "401", status: http.StatusUnauthorized},
		{name: "403", status: http.StatusForbidden},
		{name: "404", status: http.StatusNotFound},
		{name: "408", status: http.StatusRequestTimeout, wantRetryable: true},
		{name: "409", status: http.StatusConflict},
		{name: "422", status: http.StatusUnprocessableEntity},
		{name: "425", status: http.StatusTooEarly, wantRetryable: true},
		{name: "429", status: http.StatusTooManyRequests, retryAfter: "120", wantRetryable: true, wantRetryAfter: 2 * time.Minute},
		{name: "500", status: http.StatusInternalServerError, wantRetryable: true},
		{name: "501", status: http.StatusNotImplemented},
		{name: "502", status: http.StatusBadGateway, wantRetryable: true},
		{name: "503", status: http.StatusServiceUnavailable, retryAfter: "30", wantRetryable: true, wantRetryAfter: 30 * time.Second},
		{name: "505", status: http.StatusHTTPVersionNotSupported},
		{name: "599", status: 599, wantRetryable: true},
		{name: "600", status: 600},
		{name: "302 without location", status: http.StatusFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte("response-body-secret"))
			}))
			defer server.Close()

			sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
			resp, err := do(t, sender, server.URL+"/hook/super-secret-token", nil, []byte(`{}`))
			if tt.status >= 200 && tt.status <= 299 {
				if err != nil {
					t.Fatalf("successful status error = %v", err)
				}
				if resp == nil || resp.StatusCode != tt.status {
					t.Fatalf("response = %+v, want status %d", resp, tt.status)
				}
				return
			}
			if err == nil {
				t.Fatal("non-2xx status accepted")
			}
			var statusErr *StatusError
			if !errors.As(err, &statusErr) {
				t.Fatalf("error = %v, want *StatusError", err)
			}
			if statusErr.Code != tt.status {
				t.Fatalf("status code = %d, want %d", statusErr.Code, tt.status)
			}
			if statusErr.Retryable() != tt.wantRetryable {
				t.Fatalf("retryable = %t, want %t", statusErr.Retryable(), tt.wantRetryable)
			}
			if got, want := IsPermanent(err), !tt.wantRetryable; got != want {
				t.Fatalf("permanent = %t, want %t", got, want)
			}
			if statusErr.RetryAfter != tt.wantRetryAfter {
				t.Fatalf("retry after = %s, want %s", statusErr.RetryAfter, tt.wantRetryAfter)
			}
			if resp == nil || resp.StatusCode != tt.status {
				t.Fatalf("response = %+v, want status %d", resp, tt.status)
			}
			if !strings.Contains(string(resp.Body), "response-body-secret") {
				t.Fatalf("bounded response body = %q", resp.Body)
			}
			for _, secret := range []string{"response-body-secret", "super-secret-token"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestDoReadFailureIsTransientAndRedacted(t *testing.T) {
	tests := []struct {
		name      string
		readErr   error
		wantErr   error
		wantCause error
	}{
		{
			name:      "canceled",
			readErr:   fmt.Errorf("read https://secret.example/hook/token: %w", context.Canceled),
			wantErr:   ErrCanceled,
			wantCause: context.Canceled,
		},
		{
			name:      "deadline",
			readErr:   fmt.Errorf("read https://secret.example/hook/token: %w", context.DeadlineExceeded),
			wantErr:   ErrTimeout,
			wantCause: context.DeadlineExceeded,
		},
		{
			name:    "generic read failure",
			readErr: errors.New("read https://secret.example/hook/token: response-body-secret"),
			wantErr: ErrTransport,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
			sender.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body: &partialErrorBody{
						prefix: []byte(`{"ok":true}`),
						err:    tt.readErr,
					},
				}, nil
			})

			resp, err := sender.Do(context.Background(), Request{
				URL:             "https://example.com/hook/super-secret-token",
				Body:            []byte(`{}`),
				ReadSuccessBody: true,
			})
			if err == nil {
				t.Fatalf("incomplete success body accepted: %+v", resp)
			}
			if resp != nil {
				t.Fatalf("response = %+v, want nil on read failure", resp)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantCause != nil && !errors.Is(err, tt.wantCause) {
				t.Fatalf("error = %v, want cause %v", err, tt.wantCause)
			}
			if IsPermanent(err) {
				t.Fatalf("read failure marked permanent: %v", err)
			}
			for _, secret := range []string{"secret.example", "super-secret-token", "response-body-secret", `{"ok":true}`} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestDoRejectsIncompleteSuccessBodyFromRealServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, buf, err := hijacker.Hijack()
		if err != nil {
			return
		}
		// Declare a longer body than is sent, then close mid-body. The HTTP
		// client reports unexpected EOF when the response body is read.
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\nConnection: close\r\n\r\n{\"ok\":true}")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	defer server.Close()

	sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	resp, err := sender.Do(context.Background(), Request{
		URL:             server.URL + "/hook",
		Body:            []byte(`{}`),
		ReadSuccessBody: true,
	})
	if err == nil {
		t.Fatalf("incomplete 2xx response accepted: %+v", resp)
	}
	if resp != nil {
		t.Fatalf("response = %+v, want nil on incomplete body", resp)
	}
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("error = %v, want transport classification", err)
	}
	if IsPermanent(err) {
		t.Fatalf("incomplete body marked permanent: %v", err)
	}
	for _, secret := range []string{`{"ok":true}`, server.URL} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked %q: %v", secret, err)
		}
	}
}

func TestReadBoundedDistinguishesEOFAndFailure(t *testing.T) {
	body, truncated, err := readBounded(strings.NewReader("short"), 10)
	if err != nil || truncated || string(body) != "short" {
		t.Fatalf("normal EOF read = %q, %t, %v", body, truncated, err)
	}

	body, truncated, err = readBounded(strings.NewReader("0123456789"), 3)
	if err != nil || !truncated || string(body) != "012" {
		t.Fatalf("bounded read = %q, %t, %v", body, truncated, err)
	}

	readErr := errors.New("mid-read failure")
	body, truncated, err = readBounded(io.MultiReader(strings.NewReader("par"), errorReader{err: readErr}), 10)
	if !errors.Is(err, readErr) || truncated || string(body) != "par" {
		t.Fatalf("failing read = %q, %t, %v; want partial data and error", body, truncated, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type partialErrorBody struct {
	prefix []byte
	err    error
	sent   bool
}

func (b *partialErrorBody) Read(p []byte) (int, error) {
	if !b.sent && len(b.prefix) > 0 {
		b.sent = true
		n := copy(p, b.prefix)
		b.prefix = b.prefix[n:]
		return n, nil
	}
	return 0, b.err
}

func (b *partialErrorBody) Close() error { return nil }

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

func TestDoBoundsResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		body := append(bytes.Repeat([]byte("a"), MaxResponseBodyBytes*2), []byte("secret-tail")...)
		_, _ = w.Write(body)
	}))
	defer server.Close()

	sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	resp, err := do(t, sender, server.URL, nil, []byte(`{}`))
	if err == nil {
		t.Fatal("500 accepted")
	}
	if resp == nil {
		t.Fatal("missing response")
	}
	if len(resp.Body) != MaxResponseBodyBytes {
		t.Fatalf("response body length = %d, want %d", len(resp.Body), MaxResponseBodyBytes)
	}
	if strings.Contains(string(resp.Body), "secret-tail") {
		t.Fatal("response body was not bounded")
	}
	if strings.Contains(err.Error(), "secret-tail") {
		t.Fatalf("error leaked response tail: %v", err)
	}
}

func TestStatusErrorAndResponseRedactBody(t *testing.T) {
	secret := "response-body-secret"
	statusErr := &StatusError{Code: 500, RetryAfter: time.Second, Body: []byte(secret)}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if text := fmt.Sprintf(format, statusErr); strings.Contains(text, secret) {
			t.Fatalf("%s leaked body: %s", format, text)
		}
	}

	resp := &Response{StatusCode: 500, RetryAfter: time.Second, Body: []byte(secret)}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if text := fmt.Sprintf(format, resp); strings.Contains(text, secret) {
			t.Fatalf("%s leaked body: %s", format, text)
		}
	}

	req := Request{
		URL:    "https://example.com/hook/url-secret",
		Header: http.Header{"Authorization": {"Bearer header-secret"}},
		Body:   []byte("request-body-secret"),
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		text := fmt.Sprintf(format, req)
		for _, value := range []string{"url-secret", "header-secret", "request-body-secret"} {
			if strings.Contains(text, value) {
				t.Fatalf("%s leaked %q: %s", format, value, text)
			}
		}
	}
}

func TestRetryAfterParsing(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "empty", value: "", want: 0},
		{name: "seconds", value: "120", want: 2 * time.Minute},
		{name: "zero", value: "0", want: 0},
		{name: "negative", value: "-5", want: 0},
		{name: "invalid", value: "soon", want: 0},
		{name: "fraction", value: "1.5", want: 0},
		{name: "overflow", value: "999999999999999999999", want: 0},
		{name: "cap", value: "86401", want: MaxRetryAfter},
		{name: "max", value: "86400", want: MaxRetryAfter},
		{name: "date", value: now.Add(30 * time.Minute).Format(http.TimeFormat), want: 30 * time.Minute},
		{name: "past date", value: now.Add(-time.Hour).Format(http.TimeFormat), want: 0},
		{name: "far future", value: now.Add(48 * time.Hour).Format(http.TimeFormat), want: MaxRetryAfter},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseRetryAfterAt(tt.value, now); got != tt.want {
				t.Fatalf("parseRetryAfterAt(%q) = %s, want %s", tt.value, got, tt.want)
			}
		})
	}
}

func TestDoIgnoresEnvironmentProxy(t *testing.T) {
	var targetHits, proxyHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()

	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")

	sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	resp, err := do(t, sender, target.URL, nil, []byte(`{}`))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if resp == nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("response = %+v, want 204", resp)
	}
	if targetHits.Load() != 1 {
		t.Fatalf("target hits = %d, want 1", targetHits.Load())
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("proxy hits = %d, want 0", proxyHits.Load())
	}
}

func TestDoConnectionRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	url := server.URL
	server.Close()

	sender := newSender(t, Options{AllowPlaintext: true, AllowPrivateNetworks: true})
	_, err := do(t, sender, url, nil, []byte(`{}`))
	if !errors.Is(err, ErrConnect) {
		t.Fatalf("connection refused error = %v, want connection error", err)
	}
	if IsPermanent(err) {
		t.Fatalf("connection refused marked permanent: %v", err)
	}
}

func TestDoDNSFailureDoesNotLeakHost(t *testing.T) {
	const host = "pulsecheck-does-not-exist.invalid"
	const token = "super-secret-token"
	sender := newSender(t, Options{AllowPrivateNetworks: true, Timeout: 5 * time.Second})
	_, err := do(t, sender, "https://"+host+"/hook?token="+token, nil, []byte(`{}`))
	if err == nil {
		t.Fatal("DNS failure accepted")
	}
	for _, value := range []string{host, token} {
		if strings.Contains(err.Error(), value) {
			t.Fatalf("error leaked %q: %v", value, err)
		}
	}
}

func TestValidateURL(t *testing.T) {
	tests := []struct {
		name          string
		raw           string
		allowInsecure bool
		want          error
	}{
		{name: "https", raw: "https://example.com/hook"},
		{name: "https port", raw: "https://example.com:8443/hook?x=1"},
		{name: "uppercase scheme", raw: "HTTPS://EXAMPLE.COM/hook"},
		{name: "http allowed", raw: "http://example.com/hook", allowInsecure: true},
		{name: "http blocked", raw: "http://example.com/hook", want: ErrUnsupportedScheme},
		{name: "empty", raw: "", want: ErrURLNotAllowed},
		{name: "relative", raw: "/hook", want: ErrURLNotAllowed},
		{name: "missing host", raw: "https://", want: ErrURLNotAllowed},
		{name: "ftp", raw: "ftp://example.com/hook", want: ErrUnsupportedScheme},
		{name: "javascript", raw: "javascript:alert(1)", want: ErrUnsupportedScheme},
		{name: "credentials", raw: "https://user:super-secret@example.com/hook", want: ErrURLNotAllowed},
		{name: "fragment", raw: "https://example.com/hook#frag", want: ErrURLNotAllowed},
		{name: "backslash", raw: `https://example.com\@evil.example/hook`, want: ErrURLNotAllowed},
		{name: "control", raw: "https://example.com/hook\n", want: ErrURLNotAllowed},
		{name: "bad port", raw: "https://example.com:70000/hook", want: ErrURLNotAllowed},
		{name: "padded", raw: " https://example.com/hook", want: ErrURLNotAllowed},
		{name: "too long", raw: "https://example.com/" + strings.Repeat("a", MaxURLLength), want: ErrURLNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateURL(tt.raw, tt.allowInsecure)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("ValidateURL(%q) = %v", tt.raw, err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("ValidateURL(%q) = %v, want %v", tt.raw, err, tt.want)
			}
			if strings.Contains(err.Error(), "super-secret") {
				t.Fatalf("error leaked credentials: %v", err)
			}
		})
	}
}

func TestValidateHeaders(t *testing.T) {
	tooMany := make(http.Header)
	for i := 0; i < MaxRequestHeaders+1; i++ {
		tooMany.Set(fmt.Sprintf("X-Test-%d", i), "value")
	}
	tooLarge := make(http.Header)
	for i := 0; i < 9; i++ {
		tooLarge.Set(fmt.Sprintf("X-Large-%d", i), strings.Repeat("a", MaxHeaderValueBytes))
	}

	tests := []struct {
		name    string
		headers http.Header
		wantErr bool
	}{
		{name: "nil", headers: nil},
		{name: "authorization and content type", headers: http.Header{"Authorization": {"Bearer token"}, "Content-Type": {"application/json"}}},
		{name: "cookie allowed", headers: http.Header{"Cookie": {"a=b"}}},
		{name: "user agent allowed", headers: http.Header{"User-Agent": {"PulseCheck"}}},
		{name: "tab allowed", headers: http.Header{"X-Test": {"a\tb"}}},
		{name: "empty value allowed", headers: http.Header{"X-Test": {""}}},
		{name: "host reserved", headers: http.Header{"Host": {"evil"}}, wantErr: true},
		{name: "content length reserved", headers: http.Header{"Content-Length": {"10"}}, wantErr: true},
		{name: "transfer encoding reserved", headers: http.Header{"Transfer-Encoding": {"chunked"}}, wantErr: true},
		{name: "connection reserved", headers: http.Header{"Connection": {"close"}}, wantErr: true},
		{name: "proxy authorization reserved", headers: http.Header{"Proxy-Authorization": {"Basic x"}}, wantErr: true},
		{name: "upgrade reserved", headers: http.Header{"Upgrade": {"h2c"}}, wantErr: true},
		{name: "trailer reserved", headers: http.Header{"Trailer": {"X-Test"}}, wantErr: true},
		{name: "te reserved", headers: http.Header{"TE": {"trailers"}}, wantErr: true},
		{name: "invalid name space", headers: http.Header{"Bad Header": {"value"}}, wantErr: true},
		{name: "empty name", headers: http.Header{"": {"value"}}, wantErr: true},
		{name: "newline value", headers: http.Header{"X-Test": {"a\r\nb"}}, wantErr: true},
		{name: "nul value", headers: http.Header{"X-Test": {"a\x00b"}}, wantErr: true},
		{name: "missing value", headers: http.Header{"X-Test": {}}, wantErr: true},
		{name: "too many", headers: tooMany, wantErr: true},
		{name: "value too long", headers: http.Header{"X-Test": {strings.Repeat("a", MaxHeaderValueBytes+1)}}, wantErr: true},
		{name: "total too large", headers: tooLarge, wantErr: true},
		{name: "duplicate case", headers: http.Header{"X-Test": {"a"}, "x-test": {"b"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateHeaders(tt.headers)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateHeaders() = %v, wantErr %t", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("error = %v, want invalid request", err)
			}
		})
	}
}

func FuzzValidateURL(f *testing.F) {
	seeds := []string{
		"https://example.com/hook",
		"http://example.com/hook",
		"https://user:pass@example.com/hook",
		"https://[::1]:443/hook",
		"",
		"/relative",
		"javascript:alert(1)",
		"https://example.com:99999",
		"https://example.com\\@evil.example",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		_ = ValidateURL(raw, false)
		_ = ValidateURL(raw, true)
	})
}
