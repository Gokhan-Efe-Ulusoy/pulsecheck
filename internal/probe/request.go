package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"
)

const (
	// MaxRequestBodyBytes bounds a configured request body. The body is kept in
	// memory for the lifetime of the monitor, so an explicit cap keeps memory
	// use predictable and stops accidental huge uploads.
	MaxRequestBodyBytes = 64 * 1024

	// MaxRequestHeaders bounds the number of custom request headers per monitor.
	MaxRequestHeaders = 64

	// defaultUserAgent is the User-Agent applied when no custom header
	// overrides it. It is not treated as sensitive data during redirects.
	defaultUserAgent = "PulseCheck/0.1.0"
)

// AuthKind identifies the configured request authentication mechanism.
type AuthKind string

const (
	// AuthNone disables request authentication.
	AuthNone AuthKind = ""
	// AuthBasic sends HTTP Basic authentication.
	AuthBasic AuthKind = "basic"
	// AuthBearer sends a Bearer token in the Authorization header.
	AuthBearer AuthKind = "bearer"
)

// Auth is a resolved request authentication configuration. Exactly one
// mechanism is active: Kind selects which fields are meaningful.
//
// Secrets are held only in memory. String and GoString redact every credential
// so accidental formatting cannot leak a password or token.
type Auth struct {
	Kind     AuthKind
	Username string
	Password string
	Token    string
}

// String renders the authentication configuration without exposing secrets.
// It exists so accidental formatting of a configuration or job cannot leak a
// password or token into logs or diagnostics.
func (a Auth) String() string {
	switch a.Kind {
	case AuthBasic:
		return "basic(username=[REDACTED], password=[REDACTED])"
	case AuthBearer:
		return "bearer(token=[REDACTED])"
	default:
		return "none"
	}
}

// GoString implements fmt.GoStringer for %#v formatting.
func (a Auth) GoString() string { return a.String() }

// Validate checks that the authentication configuration is complete and only
// uses the fields belonging to the selected mechanism.
func (a Auth) Validate() error {
	switch a.Kind {
	case AuthNone:
		if a.Username != "" || a.Password != "" || a.Token != "" {
			return errors.New("authentication fields are set without auth.type")
		}
		return nil
	case AuthBasic:
		if a.Username == "" {
			return errors.New("auth.username must not be empty for basic authentication")
		}
		if strings.Contains(a.Username, ":") {
			return errors.New("auth.username must not contain ':' for basic authentication")
		}
		if a.Password == "" {
			return errors.New("auth.password must not be empty for basic authentication")
		}
		if a.Token != "" {
			return errors.New("auth.token is only valid with bearer authentication")
		}
		return nil
	case AuthBearer:
		if a.Token == "" {
			return errors.New("auth.token must not be empty for bearer authentication")
		}
		if a.Token != strings.TrimSpace(a.Token) {
			return errors.New("auth.token must not have leading or trailing whitespace")
		}
		for i := 0; i < len(a.Token); i++ {
			if c := a.Token[i]; c < 0x20 || c == 0x7f {
				return errors.New("auth.token contains an invalid control character")
			}
		}
		if a.Username != "" || a.Password != "" {
			return errors.New("auth.username and auth.password are only valid with basic authentication")
		}
		return nil
	default:
		return fmt.Errorf("auth.type %q is not supported (want basic or bearer)", a.Kind)
	}
}

// RequestHeader is one custom request header. Values are treated as sensitive
// and are redacted from diagnostics and formatted output.
type RequestHeader struct {
	Name  string
	Value string
}

// String renders the header without its value.
func (h RequestHeader) String() string { return h.Name + ": [REDACTED]" }

// GoString implements fmt.GoStringer for %#v formatting.
func (h RequestHeader) GoString() string { return h.String() }

// RequestSpec is the shared HTTP request specification used by both the batch
// probe and continuous monitoring. The zero value is a GET request with no
// custom headers, body, or authentication, preserving the original behavior.
type RequestSpec struct {
	Method string
	// Headers are custom request headers. Default headers are applied first and
	// custom headers override them, except for the reserved names rejected by
	// ValidateRequestHeader.
	Headers []RequestHeader
	Body    []byte
	HasBody bool
	// ContentType is sent only when HasBody is true. When HasBody is true and
	// ContentType is empty, "text/plain; charset=utf-8" is used.
	ContentType string
	Auth        Auth
}

// MethodOrDefault returns the configured method, defaulting to GET.
func (r RequestSpec) MethodOrDefault() string {
	if r.Method == "" {
		return http.MethodGet
	}
	return r.Method
}

// ContentTypeOrDefault returns the effective Content-Type for the request.
func (r RequestSpec) ContentTypeOrDefault() string {
	if !r.HasBody {
		return ""
	}
	if r.ContentType != "" {
		return r.ContentType
	}
	return "text/plain; charset=utf-8"
}

// String renders the request configuration without exposing header values,
// authentication secrets, or the body bytes.
func (r RequestSpec) String() string {
	return fmt.Sprintf("request(method=%s, headers=%d, body_bytes=%d, content_type=%q, auth=%s)",
		r.MethodOrDefault(), len(r.Headers), len(r.Body), r.ContentType, r.Auth)
}

// GoString implements fmt.GoStringer for %#v formatting.
func (r RequestSpec) GoString() string { return r.String() }

// Secrets returns the values that must never appear in diagnostics. Request
// header values are treated as sensitive because custom headers are commonly
// used for API keys.
func (r RequestSpec) Secrets() []string {
	secrets := make([]string, 0, 2+len(r.Headers))
	if r.Auth.Password != "" {
		secrets = append(secrets, r.Auth.Password)
	}
	if r.Auth.Token != "" {
		secrets = append(secrets, r.Auth.Token)
	}
	for _, header := range r.Headers {
		if header.Value != "" {
			secrets = append(secrets, header.Value)
		}
	}
	return secrets
}

var supportedMethods = map[string]struct{}{
	http.MethodGet:    {},
	http.MethodPost:   {},
	http.MethodPut:    {},
	http.MethodPatch:  {},
	http.MethodDelete: {},
	http.MethodHead:   {},
}

// ValidateMethod validates an HTTP method. An empty method means GET.
func ValidateMethod(method string) error {
	if method == "" {
		return nil
	}
	if _, ok := supportedMethods[method]; !ok {
		return fmt.Errorf("method %q is not supported (want GET, POST, PUT, PATCH, DELETE, or HEAD)", method)
	}
	return nil
}

// ValidateHeaderName validates an HTTP field name.
func ValidateHeaderName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("header name must not be empty")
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
			return fmt.Errorf("header name %q contains invalid character %q", name, string(c))
		}
	}
	return nil
}

// ValidateHeaderValue validates an HTTP field value, rejecting CR/LF and other
// control characters that would make header construction unsafe. Leading and
// trailing whitespace is rejected rather than silently trimmed by net/http.
func ValidateHeaderValue(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("header %q value must not be empty", name)
	}
	if value != strings.TrimSpace(value) {
		return fmt.Errorf("header %q value must not have leading or trailing whitespace", name)
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '\t' {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("header %q value contains an invalid control character", name)
		}
	}
	return nil
}

// reservedRequestHeaders are names that configuration must not set directly.
// They are either derived by net/http or reserved for a dedicated field.
// Hop-by-hop headers per RFC 7230 Section 6.1 plus Expect (which is also
// hop-by-hop in practice) are rejected because they cannot be meaningfully
// set by the caller and would be stripped or overridden by the transport.
var reservedRequestHeaders = map[string]string{
	"host":                "the Host header is derived from the URL",
	"content-length":      "the Content-Length header is set automatically",
	"transfer-encoding":   "the Transfer-Encoding header is set automatically",
	"connection":          "hop-by-hop headers are not configurable",
	"keep-alive":          "hop-by-hop headers are not configurable",
	"proxy-connection":    "hop-by-hop headers are not configurable",
	"trailer":             "hop-by-hop headers are not configurable",
	"upgrade":             "hop-by-hop headers are not configurable",
	"expect":              "hop-by-hop headers are not configurable",
	"te":                  "hop-by-hop headers are not configurable",
	"proxy-authenticate":  "hop-by-hop headers are not configurable",
	"proxy-authorization": "proxy authentication is not supported",
	"authorization":       "use the auth block instead of a raw Authorization header",
	"content-type":        "use content_type instead of a raw Content-Type header",
}

// ValidateRequestHeader validates a custom request header, including reserved
// names that would bypass the request specification.
func ValidateRequestHeader(name, value string) error {
	if err := ValidateHeaderName(name); err != nil {
		return err
	}
	if reason, reserved := reservedRequestHeaders[strings.ToLower(name)]; reserved {
		return fmt.Errorf("request header %q is not allowed: %s", name, reason)
	}
	return ValidateHeaderValue(name, value)
}

// Validate checks the request specification so programmatic callers cannot
// bypass the rules enforced by configuration parsing.
func (r RequestSpec) Validate() error {
	var problems []error
	method := r.MethodOrDefault()
	if err := ValidateMethod(method); err != nil {
		problems = append(problems, err)
	}

	if len(r.Headers) > MaxRequestHeaders {
		problems = append(problems, fmt.Errorf("at most %d request headers are supported", MaxRequestHeaders))
	}
	seen := make(map[string]struct{}, len(r.Headers))
	for _, header := range r.Headers {
		if err := ValidateRequestHeader(header.Name, header.Value); err != nil {
			problems = append(problems, err)
			continue
		}
		key := strings.ToLower(header.Name)
		if _, ok := seen[key]; ok {
			problems = append(problems, fmt.Errorf("duplicate request header %q (names are case-insensitive)", header.Name))
		}
		seen[key] = struct{}{}
	}

	if r.HasBody {
		switch method {
		case http.MethodGet, http.MethodHead:
			problems = append(problems, fmt.Errorf("request body is not supported with method %s", method))
		}
		if len(r.Body) > MaxRequestBodyBytes {
			problems = append(problems, fmt.Errorf("request body must be at most %d bytes", MaxRequestBodyBytes))
		}
	} else {
		if len(r.Body) > 0 {
			problems = append(problems, errors.New("request body is set but HasBody is false"))
		}
		if r.ContentType != "" {
			problems = append(problems, errors.New("content_type requires a request body"))
		}
	}
	if r.ContentType != "" {
		mediaType, _, err := mime.ParseMediaType(r.ContentType)
		slash := strings.IndexByte(mediaType, '/')
		if err != nil || slash <= 0 || slash == len(mediaType)-1 {
			problems = append(problems, errors.New("content_type is not a valid media type"))
		} else if err := ValidateHeaderValue("Content-Type", r.ContentType); err != nil {
			problems = append(problems, err)
		}
	}

	if err := r.Auth.Validate(); err != nil {
		problems = append(problems, err)
	}

	if len(problems) == 0 {
		return nil
	}
	return errors.Join(problems...)
}

// newRequest builds a fresh request for one attempt. A new body reader is
// created every time so retries replay the exact configured bytes.
func (p *Probe) newRequest(ctx context.Context, target string, spec RequestSpec) (*http.Request, error) {
	method := spec.MethodOrDefault()
	if err := ValidateMethod(method); err != nil {
		return nil, err
	}
	if spec.HasBody && (method == http.MethodGet || method == http.MethodHead) {
		return nil, fmt.Errorf("request body is not supported with method %s", method)
	}

	var body io.Reader
	if spec.HasBody {
		body = bytes.NewReader(spec.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", defaultUserAgent)
	for _, header := range spec.Headers {
		req.Header.Set(header.Name, header.Value)
	}
	if spec.HasBody {
		req.Header.Set("Content-Type", spec.ContentTypeOrDefault())
	}

	switch spec.Auth.Kind {
	case AuthBasic:
		req.SetBasicAuth(spec.Auth.Username, spec.Auth.Password)
	case AuthBearer:
		req.Header.Set("Authorization", "Bearer "+spec.Auth.Token)
	}
	return req, nil
}

// redactSecrets removes every occurrence of a secret from diagnostic text.
// Longer secrets are replaced first so overlapping values cannot leave a
// fragment behind.
func redactSecrets(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}

	seen := make(map[string]struct{}, len(secrets))
	unique := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if _, ok := seen[secret]; ok {
			continue
		}
		seen[secret] = struct{}{}
		unique = append(unique, secret)
	}
	sort.Slice(unique, func(i, j int) bool { return len(unique[i]) > len(unique[j]) })
	for _, secret := range unique {
		text = strings.ReplaceAll(text, secret, "[REDACTED]")
	}
	return text
}
