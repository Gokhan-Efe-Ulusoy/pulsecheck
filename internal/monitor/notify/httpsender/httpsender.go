// Package httpsender provides the hardened HTTP transport used by notification
// channels. It blocks internal destinations by default, checks the resolved IP
// at dial time (closing the DNS-rebinding window), never follows redirects,
// ignores environment proxies, requires TLS 1.2 or newer, bounds request and
// response sizes, and keeps URLs, headers, and bodies out of error text.
package httpsender

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxRequestBodyBytes bounds a notification request body.
	MaxRequestBodyBytes = 64 * 1024
	// MaxRequestHeaders bounds the number of configured headers.
	MaxRequestHeaders = 32
	// MaxHeaderValueBytes bounds one header value.
	MaxHeaderValueBytes = 8 * 1024
	// MaxTotalHeaderBytes bounds all header names and values together.
	MaxTotalHeaderBytes = 64 * 1024
	// MaxURLLength bounds the endpoint URL.
	MaxURLLength = 4096
	// MaxResponseBodyBytes bounds the response body retained for diagnostics.
	MaxResponseBodyBytes = 8 * 1024
	// MaxResponseHeaderBytes bounds response headers.
	MaxResponseHeaderBytes = 64 * 1024
	// MaxRetryAfter caps a server-provided retry hint.
	MaxRetryAfter = 24 * time.Hour

	defaultDialTimeout = 10 * time.Second
	defaultUserAgent   = "PulseCheck"
)

// Options configures the hardened transport.
type Options struct {
	// Timeout bounds each request when positive. Zero relies on the caller's
	// context, which the dispatcher always sets.
	Timeout time.Duration
	// AllowPrivateNetworks lifts the default block on loopback, private,
	// link-local, multicast, unspecified, and transition addresses. It is
	// intended only for explicitly self-hosted endpoints.
	AllowPrivateNetworks bool
	// AllowPlaintext permits http:// endpoints. It has no effect on TLS
	// certificate verification and is independent of InsecureSkipVerify.
	AllowPlaintext bool
	// InsecureSkipVerify disables TLS certificate verification for https://
	// endpoints. TLS 1.2 remains the minimum and http:// still requires
	// AllowPlaintext. It is intended only for explicitly trusted endpoints.
	InsecureSkipVerify bool
	// RootCAs optionally replaces the system trust store for HTTPS.
	RootCAs *x509.CertPool
}

// String renders the options without exposing any secret material.
func (o Options) String() string {
	return fmt.Sprintf("httpsender.Options(timeout=%s, allow_private_networks=%t, allow_plaintext=%t, insecure_skip_verify=%t)",
		o.Timeout, o.AllowPrivateNetworks, o.AllowPlaintext, o.InsecureSkipVerify)
}

// GoString implements fmt.GoStringer for %#v formatting.
func (o Options) GoString() string { return o.String() }

// Doer is the transport surface channel adapters depend on. Tests can provide a
// fake to exercise adapter classification without opening a socket.
type Doer interface {
	Do(ctx context.Context, req Request) (*Response, error)
}

// Request is one outbound notification request. Header values and Body are
// treated as sensitive; String and GoString redact them.
type Request struct {
	// Method defaults to POST and only POST is supported.
	Method string
	URL    string
	Header http.Header
	Body   []byte
	// ReadSuccessBody opts into reading a bounded copy of a 2xx response body
	// for adapters whose endpoints report application failures inside a 2xx
	// JSON envelope. It is off by default so ordinary success responses are
	// not delayed by a slow body.
	ReadSuccessBody bool
}

// MethodOrDefault returns the effective HTTP method.
func (r Request) MethodOrDefault() string {
	if r.Method == "" {
		return http.MethodPost
	}
	return r.Method
}

// String renders the request without exposing the URL, headers, or body.
func (r Request) String() string {
	return fmt.Sprintf("httpsender.Request(method=%s, url=[REDACTED], headers=%d, body_bytes=%d)",
		r.MethodOrDefault(), len(r.Header), len(r.Body))
}

// GoString implements fmt.GoStringer for %#v formatting.
func (r Request) GoString() string { return r.String() }

// Response is the bounded result of one request. Body is populated for non-2xx
// responses and, when Request.ReadSuccessBody is set, for 2xx responses too. It
// is untrusted and must not be logged. BodyTruncated reports that the endpoint
// sent more than MaxResponseBodyBytes, so Body holds only a prefix.
type Response struct {
	StatusCode    int
	RetryAfter    time.Duration
	Body          []byte
	BodyTruncated bool
}

// String renders the response without exposing its body.
func (r *Response) String() string {
	if r == nil {
		return "httpsender.Response(<nil>)"
	}
	return fmt.Sprintf("httpsender.Response(status=%d, retry_after=%s, body_bytes=%d)",
		r.StatusCode, r.RetryAfter, len(r.Body))
}

// GoString implements fmt.GoStringer for %#v formatting.
func (r *Response) GoString() string { return r.String() }

// Sender is a hardened HTTP client. It is safe for concurrent use.
type Sender struct {
	client         *http.Client
	timeout        time.Duration
	allowPlaintext bool
}

var _ Doer = (*Sender)(nil)

// New builds a transport with the requested policy. The transport never uses
// environment proxies and never follows redirects.
func New(opts Options) (*Sender, error) {
	if opts.Timeout < 0 {
		return nil, fmt.Errorf("%w: timeout must not be negative", ErrInvalidRequest)
	}

	policy := addressPolicy{allowPrivate: opts.AllowPrivateNetworks}
	dialTimeout := opts.Timeout
	if dialTimeout <= 0 {
		dialTimeout = defaultDialTimeout
	}

	transport := &http.Transport{
		// Explicitly nil: do not consult HTTP_PROXY, HTTPS_PROXY, or NO_PROXY.
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
			Control:   policy.control,
		}).DialContext,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    opts.RootCAs,
			// Explicit opt-in via insecure_skip_verify. TLS 1.2 is still
			// enforced, and this does not permit plaintext HTTP.
			InsecureSkipVerify: opts.InsecureSkipVerify, //nolint:gosec
		},
		TLSHandshakeTimeout:    opts.Timeout,
		ResponseHeaderTimeout:  opts.Timeout,
		ExpectContinueTimeout:  time.Second,
		MaxIdleConns:           10,
		MaxIdleConnsPerHost:    2,
		IdleConnTimeout:        90 * time.Second,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
		MaxResponseHeaderBytes: MaxResponseHeaderBytes,
	}

	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return ErrRedirectNotFollowed
		},
	}

	return &Sender{
		client:         client,
		timeout:        opts.Timeout,
		allowPlaintext: opts.AllowPlaintext,
	}, nil
}

// CloseIdleConnections releases keep-alive connections. It is safe on a nil
// sender so shutdown paths do not need a guard.
func (s *Sender) CloseIdleConnections() {
	if s != nil && s.client != nil {
		s.client.CloseIdleConnections()
	}
}

// Do sends one POST request. A non-2xx response returns both a Response and a
// *StatusError; the Response body is bounded and intended only for an adapter's
// own error parser.
func (s *Sender) Do(ctx context.Context, req Request) (*Response, error) {
	if s == nil || s.client == nil {
		return nil, fmt.Errorf("%w: sender is not initialized", ErrInvalidRequest)
	}
	if ctx == nil {
		return nil, fmt.Errorf("%w: context is required", ErrInvalidRequest)
	}

	method, parsed, body, err := s.validate(req)
	if err != nil {
		return nil, err
	}

	if s.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, parsed.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%w: malformed request", ErrInvalidRequest)
	}
	httpReq.Header = cloneHeaders(req.Header)
	if httpReq.Header.Get("User-Agent") == "" {
		httpReq.Header.Set("User-Agent", defaultUserAgent)
	}

	resp, err := s.client.Do(httpReq)
	if err != nil {
		return s.failure(resp, err)
	}
	if resp == nil {
		return nil, fmt.Errorf("%w: no response", ErrTransport)
	}
	return s.response(resp, req.ReadSuccessBody)
}

func (s *Sender) validate(req Request) (string, *url.URL, []byte, error) {
	method := req.MethodOrDefault()
	if method != http.MethodPost {
		return "", nil, nil, fmt.Errorf("%w: method %q is not supported", ErrInvalidRequest, method)
	}
	parsed, err := ParseURL(req.URL, s.allowPlaintext)
	if err != nil {
		return "", nil, nil, err
	}
	if err := ValidateHeaders(req.Header); err != nil {
		return "", nil, nil, err
	}
	if len(req.Body) > MaxRequestBodyBytes {
		return "", nil, nil, fmt.Errorf("%w: body is %d bytes, limit is %d",
			ErrInvalidRequest, len(req.Body), MaxRequestBodyBytes)
	}
	return method, parsed, req.Body, nil
}

func (s *Sender) response(resp *http.Response, readSuccessBody bool) (*Response, error) {
	defer func() { _ = resp.Body.Close() }()

	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
	result := &Response{StatusCode: resp.StatusCode, RetryAfter: retryAfter}
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		if readSuccessBody {
			// Opt-in only: a slow body must not turn an ordinary successful
			// delivery into a timeout after the server already accepted it.
			// A read failure still means the response was incomplete and must
			// not be reported as a successful delivery.
			body, truncated, err := readBounded(resp.Body, MaxResponseBodyBytes)
			if err != nil {
				return nil, s.readFailure(err)
			}
			result.Body, result.BodyTruncated = body, truncated
		}
		return result, nil
	}

	body, truncated, err := readBounded(resp.Body, MaxResponseBodyBytes)
	if err != nil {
		return nil, s.readFailure(err)
	}
	result.Body, result.BodyTruncated = body, truncated
	return result, &StatusError{
		Code:       resp.StatusCode,
		RetryAfter: retryAfter,
		Body:       result.Body,
	}
}

// readFailure classifies a response-body read error without exposing the
// underlying error, which may contain a URL, address, or response fragment.
// Cancellation and deadlines keep their existing classification; every other
// read failure is a transient transport failure.
func (s *Sender) readFailure(err error) error {
	_, classified := s.failure(nil, err)
	return classified
}

func (s *Sender) failure(resp *http.Response, err error) (*Response, error) {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if errors.Is(err, ErrRedirectNotFollowed) {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		return &Response{StatusCode: code}, fmt.Errorf("%w: HTTP %d", ErrRedirectNotFollowed, code)
	}

	// Inspect the cause without returning it: *url.Error includes the full URL,
	// which can contain a webhook token, and net errors include addresses.
	cause := err
	for {
		var urlErr *url.Error
		if !errors.As(cause, &urlErr) || urlErr.Err == nil {
			break
		}
		cause = urlErr.Err
	}

	switch {
	case errors.Is(cause, ErrBlockedAddress):
		return nil, ErrBlockedAddress
	case errors.Is(cause, context.Canceled):
		return nil, fmt.Errorf("%w: %w", ErrCanceled, context.Canceled)
	case errors.Is(cause, context.DeadlineExceeded):
		return nil, fmt.Errorf("%w: %w", ErrTimeout, context.DeadlineExceeded)
	}

	var certificateErr *tls.CertificateVerificationError
	if errors.As(cause, &certificateErr) {
		return nil, fmt.Errorf("%w: certificate verification failed", ErrTLSVerification)
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(cause, &unknownAuthority) {
		return nil, fmt.Errorf("%w: certificate authority is not trusted", ErrTLSVerification)
	}
	var hostnameErr x509.HostnameError
	if errors.As(cause, &hostnameErr) {
		return nil, fmt.Errorf("%w: certificate does not match the host", ErrTLSVerification)
	}
	var certificateInvalid x509.CertificateInvalidError
	if errors.As(cause, &certificateInvalid) {
		return nil, fmt.Errorf("%w: certificate is not valid", ErrTLSVerification)
	}
	var recordErr tls.RecordHeaderError
	if errors.As(cause, &recordErr) {
		return nil, fmt.Errorf("%w: endpoint did not speak TLS", ErrTLS)
	}
	var alertErr tls.AlertError
	if errors.As(cause, &alertErr) {
		return nil, fmt.Errorf("%w: TLS alert", ErrTLS)
	}

	var dnsErr *net.DNSError
	if errors.As(cause, &dnsErr) {
		switch {
		case dnsErr.IsNotFound:
			return nil, fmt.Errorf("%w: host was not found", ErrDNSNotFound)
		case dnsErr.IsTimeout:
			return nil, fmt.Errorf("%w: %w", ErrTimeout, context.DeadlineExceeded)
		default:
			return nil, fmt.Errorf("%w: lookup failed", ErrDNS)
		}
	}

	var netErr net.Error
	if errors.As(cause, &netErr) && netErr.Timeout() {
		return nil, fmt.Errorf("%w: %w", ErrTimeout, context.DeadlineExceeded)
	}
	var opErr *net.OpError
	if errors.As(cause, &opErr) {
		return nil, fmt.Errorf("%w: connection failed", ErrConnect)
	}
	return nil, fmt.Errorf("%w: request failed", ErrTransport)
}

// readBounded reads at most limit bytes and reports whether the reader had
// more data, so callers can reject an oversized body without buffering it.
// A read failure is returned to the caller; a normal EOF is not an error.
func readBounded(r io.Reader, limit int) ([]byte, bool, error) {
	if r == nil || limit <= 0 {
		return nil, false, nil
	}
	body, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil && !errors.Is(err, io.EOF) {
		return body, len(body) > limit, err
	}
	if len(body) > limit {
		return body[:limit], true, nil
	}
	return body, false, nil
}

func cloneHeaders(header http.Header) http.Header {
	if header == nil {
		return make(http.Header)
	}
	return header.Clone()
}

func parseRetryAfter(value string) time.Duration {
	return parseRetryAfterAt(value, time.Now())
}

func parseRetryAfterAt(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds > int64(MaxRetryAfter/time.Second) {
			return MaxRetryAfter
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		after := when.Sub(now)
		if after <= 0 {
			return 0
		}
		if after > MaxRetryAfter {
			return MaxRetryAfter
		}
		return after
	}
	return 0
}

// ParseURL validates and parses a notification endpoint. HTTPS is required
// unless allowPlaintext is true; allowPlaintext never affects TLS certificate
// verification. Credentials, fragments, opaque forms, invalid ports, and
// control characters are rejected.
func ParseURL(raw string, allowPlaintext bool) (*url.URL, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > MaxURLLength {
		return nil, fmt.Errorf("%w: URL is empty, padded, or too long", ErrURLNotAllowed)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return nil, fmt.Errorf("%w: URL contains a control character", ErrURLNotAllowed)
		}
	}
	if strings.ContainsRune(raw, '\\') {
		return nil, fmt.Errorf("%w: URL contains a backslash", ErrURLNotAllowed)
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: URL is malformed", ErrURLNotAllowed)
	}
	if parsed.Scheme == "" {
		return nil, fmt.Errorf("%w: URL must be absolute", ErrURLNotAllowed)
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !allowPlaintext {
			return nil, fmt.Errorf("%w: HTTP requires allow_plaintext", ErrUnsupportedScheme)
		}
	default:
		return nil, fmt.Errorf("%w: only HTTPS is supported by default", ErrUnsupportedScheme)
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return nil, fmt.Errorf("%w: URL must have a host", ErrURLNotAllowed)
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("%w: URL must not contain credentials", ErrURLNotAllowed)
	}
	if parsed.Fragment != "" || parsed.RawFragment != "" {
		return nil, fmt.Errorf("%w: URL must not contain a fragment", ErrURLNotAllowed)
	}
	if parsed.Opaque != "" {
		return nil, fmt.Errorf("%w: URL must be absolute", ErrURLNotAllowed)
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, fmt.Errorf("%w: URL port is invalid", ErrURLNotAllowed)
		}
	}
	parsed.Scheme = scheme
	return parsed, nil
}

// ValidateURL reports whether raw is an acceptable notification endpoint.
func ValidateURL(raw string, allowPlaintext bool) error {
	_, err := ParseURL(raw, allowPlaintext)
	return err
}

// ValidateHeaders rejects reserved, malformed, duplicate, and oversized
// headers. Header values are allowed to contain HTTP obs-text and HTAB, but not
// CR, LF, or NUL.
func ValidateHeaders(headers http.Header) error {
	if len(headers) > MaxRequestHeaders {
		return fmt.Errorf("%w: too many headers (%d > %d)",
			ErrInvalidRequest, len(headers), MaxRequestHeaders)
	}

	seen := make(map[string]struct{}, len(headers))
	total := 0
	for name, values := range headers {
		if !validHeaderName(name) {
			return fmt.Errorf("%w: invalid header name", ErrInvalidRequest)
		}
		lower := strings.ToLower(name)
		if _, ok := seen[lower]; ok {
			return fmt.Errorf("%w: duplicate header %q", ErrInvalidRequest, name)
		}
		seen[lower] = struct{}{}
		if reservedHeader(lower) {
			return fmt.Errorf("%w: header %q is managed by the transport", ErrInvalidRequest, name)
		}
		if len(values) == 0 {
			return fmt.Errorf("%w: header %q has no value", ErrInvalidRequest, name)
		}
		total += len(name)
		for _, value := range values {
			if len(value) > MaxHeaderValueBytes {
				return fmt.Errorf("%w: header %q value is too long", ErrInvalidRequest, name)
			}
			if !validHeaderValue(value) {
				return fmt.Errorf("%w: header %q contains an invalid character", ErrInvalidRequest, name)
			}
			total += len(value)
			if total > MaxTotalHeaderBytes {
				return fmt.Errorf("%w: headers are too large", ErrInvalidRequest)
			}
		}
	}
	return nil
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func validHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '\t' {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func reservedHeader(lower string) bool {
	switch lower {
	case "host", "content-length", "transfer-encoding", "connection",
		"proxy-connection", "proxy-authorization", "upgrade", "trailer", "te":
		return true
	default:
		return false
	}
}
