package probe

import (
	"context"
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

func TestProbe_CheckRequest_Methods(t *testing.T) {
	methods := []struct {
		method    string
		withBody  bool
		wantBody  string
		allowBody bool
	}{
		{http.MethodGet, false, "", false},
		{http.MethodPost, true, `{"ok":true}`, true},
		{http.MethodPut, true, `{"ok":true}`, true},
		{http.MethodPatch, true, `{"ok":true}`, true},
		{http.MethodDelete, true, `{"ok":true}`, true},
		{http.MethodHead, false, "", false},
	}

	for _, tt := range methods {
		t.Run(tt.method, func(t *testing.T) {
			var (
				seenMethod string
				seenBody   string
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seenMethod = r.Method
				data, _ := io.ReadAll(r.Body)
				seenBody = string(data)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("ignored for HEAD"))
			}))
			defer server.Close()

			spec := RequestSpec{Method: tt.method}
			if tt.withBody {
				spec.HasBody = true
				spec.Body = []byte(tt.wantBody)
				spec.ContentType = "application/json"
			}

			result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL, 0, spec, Checks{})
			if result.Status != StatusUp {
				t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
			}
			if seenMethod != tt.method {
				t.Errorf("server saw method %q, want %q", seenMethod, tt.method)
			}
			if tt.allowBody && seenBody != tt.wantBody {
				t.Errorf("server saw body %q, want %q", seenBody, tt.wantBody)
			}
			if !tt.allowBody && seenBody != "" {
				t.Errorf("server saw body %q, want empty", seenBody)
			}
		})
	}
}

func TestProbe_CheckRequest_DefaultIsGet(t *testing.T) {
	var seen string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Method
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL, 0, RequestSpec{}, Checks{})
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP", result.Status)
	}
	if seen != http.MethodGet {
		t.Errorf("method = %q, want GET", seen)
	}
}

func TestProbe_CheckRequest_CustomHeadersAndContentType(t *testing.T) {
	var (
		seenHeader      string
		seenUserAgent   string
		seenContentType string
		seenBody        string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeader = r.Header.Get("X-Api-Key")
		seenUserAgent = r.Header.Get("User-Agent")
		seenContentType = r.Header.Get("Content-Type")
		data, _ := io.ReadAll(r.Body)
		seenBody = string(data)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	spec := RequestSpec{
		Method:      http.MethodPost,
		Headers:     []RequestHeader{{Name: "X-Api-Key", Value: "key-123"}, {Name: "User-Agent", Value: "CustomAgent/1.0"}},
		Body:        []byte(`{"status":"ok"}`),
		HasBody:     true,
		ContentType: "application/json",
	}
	result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL, 0, spec, Checks{})
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
	}
	if seenHeader != "key-123" {
		t.Errorf("X-Api-Key = %q, want key-123", seenHeader)
	}
	if seenUserAgent != "CustomAgent/1.0" {
		t.Errorf("User-Agent = %q, want the custom value", seenUserAgent)
	}
	if seenContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", seenContentType)
	}
	if seenBody != `{"status":"ok"}` {
		t.Errorf("body = %q, want the literal configured body", seenBody)
	}
}

func TestProbe_CheckRequest_DefaultContentType(t *testing.T) {
	var seen string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	spec := RequestSpec{Method: http.MethodPost, Body: []byte("hello"), HasBody: true}
	result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL, 0, spec, Checks{})
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP", result.Status)
	}
	if seen != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/plain; charset=utf-8", seen)
	}
}

func TestProbe_CheckRequest_BodyIsReproducibleAcrossRetries(t *testing.T) {
	const body = `{"attempt":"same"}`
	var (
		hits   int32
		bodies []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(data))
		if atomic.AddInt32(&hits, 1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	spec := RequestSpec{Method: http.MethodPost, Body: []byte(body), HasBody: true, ContentType: "application/json"}
	result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL, 1, spec, Checks{})
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
	}
	if len(bodies) != 2 {
		t.Fatalf("server saw %d bodies, want 2", len(bodies))
	}
	if bodies[0] != body || bodies[1] != body {
		t.Errorf("bodies = %q, want %q on both attempts", bodies, body)
	}
}

func TestProbe_CheckRequest_BasicAuth(t *testing.T) {
	var user, pass string
	var ok bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok = r.BasicAuth()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	spec := RequestSpec{Auth: Auth{Kind: AuthBasic, Username: "alice", Password: "s3cret"}}
	result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL, 0, spec, Checks{})
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
	}
	if !ok || user != "alice" || pass != "s3cret" {
		t.Errorf("BasicAuth = (%q, %q, %v), want alice/s3cret/true", user, pass, ok)
	}
}

func TestProbe_CheckRequest_BearerAuth(t *testing.T) {
	const token = "bearer-token-value"
	var seen string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	spec := RequestSpec{Auth: Auth{Kind: AuthBearer, Token: token}}
	result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL, 0, spec, Checks{})
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
	}
	if seen != "Bearer "+token {
		t.Errorf("Authorization = %q, want Bearer token", seen)
	}
}

func TestProbe_CheckRequest_Redirects(t *testing.T) {
	t.Run("same host keeps credentials", func(t *testing.T) {
		var seenAuth string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/final", http.StatusFound)
				return
			}
			seenAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		spec := RequestSpec{Auth: Auth{Kind: AuthBearer, Token: "token-value"}}
		result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL+"/", 0, spec, Checks{})
		if result.Status != StatusUp {
			t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
		}
		if seenAuth != "Bearer token-value" {
			t.Errorf("Authorization on redirect = %q, want the bearer token", seenAuth)
		}
	})

	t.Run("cross host with credentials is refused", func(t *testing.T) {
		var targetHits int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			atomic.AddInt32(&targetHits, 1)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
		}))
		defer origin.Close()

		const token = "SECRET_REDIRECT_TOKEN"
		spec := RequestSpec{Auth: Auth{Kind: AuthBearer, Token: token}}
		result := NewProbe(5*time.Second).CheckRequest(context.Background(), origin.URL, 0, spec, Checks{})
		if result.Status != StatusUnreachable {
			t.Fatalf("Status = %q, want UNREACHABLE (%+v)", result.Status, result)
		}
		if !strings.Contains(result.Error, "refusing to follow cross-host redirect") {
			t.Errorf("Error = %q, want a cross-host refusal", result.Error)
		}
		if strings.Contains(result.Error, token) {
			t.Errorf("Error = %q leaked the token", result.Error)
		}
		if got := atomic.LoadInt32(&targetHits); got != 0 {
			t.Errorf("target hits = %d, want 0", got)
		}
	})

	t.Run("cross host without credentials is followed", func(t *testing.T) {
		var targetHits int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			atomic.AddInt32(&targetHits, 1)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/final", http.StatusFound)
		}))
		defer origin.Close()

		result := NewProbe(5*time.Second).CheckRequest(context.Background(), origin.URL, 0, RequestSpec{}, Checks{})
		if result.Status != StatusUp {
			t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
		}
		if got := atomic.LoadInt32(&targetHits); got != 1 {
			t.Errorf("target hits = %d, want 1", got)
		}
	})

	t.Run("https to http downgrade with credentials is refused", func(t *testing.T) {
		var targetHits int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			atomic.AddInt32(&targetHits, 1)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/downgrade", http.StatusFound)
		}))
		defer origin.Close()

		probe := NewProbe(5 * time.Second)
		probe.client.Transport = origin.Client().Transport

		const token = "DOWNGRADE_SECRET"
		spec := RequestSpec{Auth: Auth{Kind: AuthBearer, Token: token}}
		result := probe.CheckRequest(context.Background(), origin.URL, 0, spec, Checks{})
		if result.Status != StatusUnreachable {
			t.Fatalf("Status = %q, want UNREACHABLE (%+v)", result.Status, result)
		}
		if !strings.Contains(result.Error, "HTTPS-to-HTTP") {
			t.Errorf("Error = %q, want a downgrade refusal", result.Error)
		}
		if strings.Contains(result.Error, token) {
			t.Errorf("Error = %q leaked the token", result.Error)
		}
		if got := atomic.LoadInt32(&targetHits); got != 0 {
			t.Errorf("target hits = %d, want 0", got)
		}
	})

	t.Run("custom user-agent on cross-host redirect is refused", func(t *testing.T) {
		var targetHits int32
		var targetUA string
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&targetHits, 1)
			targetUA = r.Header.Get("User-Agent")
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
		}))
		defer origin.Close()

		const secretUA = "SECRET_USER_AGENT_VALUE"
		spec := RequestSpec{Headers: []RequestHeader{{Name: "User-Agent", Value: secretUA}}}
		result := NewProbe(5*time.Second).CheckRequest(context.Background(), origin.URL, 0, spec, Checks{})
		if result.Status != StatusUnreachable {
			t.Fatalf("Status = %q, want UNREACHABLE (%+v)", result.Status, result)
		}
		if !strings.Contains(result.Error, "refusing to follow cross-host redirect") {
			t.Errorf("Error = %q, want a cross-host refusal", result.Error)
		}
		if targetUA == secretUA {
			t.Errorf("target received custom User-Agent %q, should have been blocked", secretUA)
		}
		if got := atomic.LoadInt32(&targetHits); got != 0 {
			t.Errorf("target hits = %d, want 0", got)
		}
	})

	t.Run("referer is stripped on cross-host redirect without credentials", func(t *testing.T) {
		var targetHits int32
		var targetReferer string
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&targetHits, 1)
			targetReferer = r.Header.Get("Referer")
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/final", http.StatusFound)
		}))
		defer origin.Close()

		// No auth, no custom headers, no body - cross-host redirect should be followed
		// but Referer must not leak the original URL with query parameters
		result := NewProbe(5*time.Second).CheckRequest(context.Background(), origin.URL+"?token=SECRET_QUERY", 0, RequestSpec{}, Checks{})
		if result.Status != StatusUp {
			t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
		}
		if got := atomic.LoadInt32(&targetHits); got != 1 {
			t.Errorf("target hits = %d, want 1", got)
		}
		if targetReferer != "" {
			t.Errorf("target received Referer %q, want empty (Referer must be stripped on cross-host redirect)", targetReferer)
		}
		if strings.Contains(targetReferer, "SECRET_QUERY") {
			t.Errorf("target Referer leaked query parameter")
		}
	})
}

func TestProbe_CheckRequest_RedactsSecretsFromErrors(t *testing.T) {
	const (
		token       = "SECRET_BEARER_TOKEN_123"
		headerValue = "SECRET_HEADER_VALUE_456"
		password    = "SECRET_PASSWORD_789"
	)
	probe := NewProbe(5 * time.Second)
	probe.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("transport failed for " + token + " and " + headerValue + " and " + password)
	})

	spec := RequestSpec{
		Headers: []RequestHeader{
			{Name: "X-Api-Key", Value: headerValue},
			{Name: "X-Other-Secret", Value: token},
		},
		Auth: Auth{Kind: AuthBasic, Username: "alice", Password: password},
	}
	result := probe.CheckRequest(context.Background(), "https://example.com/health", 0, spec, Checks{})
	if result.Status != StatusUnreachable {
		t.Fatalf("Status = %q, want UNREACHABLE", result.Status)
	}
	for _, secret := range []string{token, headerValue, password} {
		if strings.Contains(result.Error, secret) {
			t.Errorf("Error = %q leaked %q", result.Error, secret)
		}
	}
	if !strings.Contains(result.Error, "[REDACTED]") {
		t.Errorf("Error = %q, want a redaction marker", result.Error)
	}
}

func TestProbe_CheckRequest_HeadHasNoResponseBody(t *testing.T) {
	var seen string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Method
		w.Header().Set("X-Health", "ok")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	result := probe.CheckRequest(context.Background(), server.URL, 0, RequestSpec{Method: http.MethodHead},
		Checks{Headers: []HeaderExpectation{{Name: "X-Health", Value: "ok"}}})
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
	}
	if seen != http.MethodHead {
		t.Errorf("server saw method %q, want HEAD", seen)
	}

	// HEAD responses have no body, so a body assertion must fail rather than
	// silently pass or attempt to inspect an absent payload.
	result = probe.CheckRequest(context.Background(), server.URL, 0, RequestSpec{Method: http.MethodHead},
		Checks{BodyContains: "ok"})
	if result.Status != StatusCheckFailed {
		t.Fatalf("body assertion Status = %q, want CHECK_FAILED (%+v)", result.Status, result)
	}
}

func TestProbe_CheckRequest_RejectsInvalidSpec(t *testing.T) {
	t.Run("invalid method", func(t *testing.T) {
		result := NewProbe(time.Second).CheckRequest(context.Background(), "https://example.com/", 0,
			RequestSpec{Method: "TRACE"}, Checks{})
		if result.Status != StatusUnreachable {
			t.Fatalf("Status = %q, want UNREACHABLE", result.Status)
		}
		if !strings.Contains(result.Error, "invalid request configuration") {
			t.Errorf("Error = %q, want a configuration diagnostic", result.Error)
		}
	})

	t.Run("body on GET", func(t *testing.T) {
		result := NewProbe(time.Second).CheckRequest(context.Background(), "https://example.com/", 0,
			RequestSpec{Method: http.MethodGet, Body: []byte("x"), HasBody: true}, Checks{})
		if result.Status != StatusUnreachable {
			t.Fatalf("Status = %q, want UNREACHABLE", result.Status)
		}
		if !strings.Contains(result.Error, "request body is not supported") {
			t.Errorf("Error = %q, want a body diagnostic", result.Error)
		}
	})
}

func TestRequestSpec_Validate(t *testing.T) {
	tooManyHeaders := make([]RequestHeader, MaxRequestHeaders+1)
	for i := range tooManyHeaders {
		tooManyHeaders[i] = RequestHeader{Name: fmt.Sprintf("X-Test-%d", i), Value: "v"}
	}

	tests := []struct {
		name string
		spec RequestSpec
		want string
	}{
		{"valid zero value", RequestSpec{}, ""},
		{"valid post body", RequestSpec{Method: http.MethodPost, Body: []byte("x"), HasBody: true}, ""},
		{"invalid method", RequestSpec{Method: "trace"}, "not supported"},
		{"too many headers", RequestSpec{Headers: tooManyHeaders}, "at most 64 request headers"},
		{"duplicate header", RequestSpec{Headers: []RequestHeader{
			{Name: "X-Test", Value: "a"}, {Name: "x-test", Value: "b"},
		}}, "duplicate request header"},
		{"reserved host", RequestSpec{Headers: []RequestHeader{{Name: "Host", Value: "other"}}}, "not allowed"},
		{"reserved authorization", RequestSpec{Headers: []RequestHeader{{Name: "Authorization", Value: "x"}}}, "use the auth block"},
		{"reserved content type", RequestSpec{Headers: []RequestHeader{{Name: "Content-Type", Value: "text/plain"}}}, "use content_type"},
		{"control character", RequestSpec{Headers: []RequestHeader{{Name: "X-Test", Value: "a\nb"}}}, "control character"},
		{"leading whitespace", RequestSpec{Headers: []RequestHeader{{Name: "X-Test", Value: " value"}}}, "leading or trailing whitespace"},
		{"empty header value", RequestSpec{Headers: []RequestHeader{{Name: "X-Test", Value: " "}}}, "must not be empty"},
		{"invalid content type", RequestSpec{Method: http.MethodPost, Body: []byte("x"), HasBody: true, ContentType: "bad type"}, "not a valid media type"},
		{"content type without slash", RequestSpec{Method: http.MethodPost, Body: []byte("x"), HasBody: true, ContentType: "nonsense"}, "not a valid media type"},
		{"body on get", RequestSpec{Method: http.MethodGet, Body: []byte("x"), HasBody: true}, "not supported with method GET"},
		{"body on head", RequestSpec{Method: http.MethodHead, Body: []byte("x"), HasBody: true}, "not supported with method HEAD"},
		{"body too large", RequestSpec{Method: http.MethodPost, Body: make([]byte, MaxRequestBodyBytes+1), HasBody: true}, "at most 65536 bytes"},
		{"body without flag", RequestSpec{Body: []byte("x")}, "HasBody is false"},
		{"content type without body", RequestSpec{ContentType: "application/json"}, "requires a request body"},
		{"basic missing username", RequestSpec{Auth: Auth{Kind: AuthBasic, Password: "p"}}, "auth.username must not be empty"},
		{"basic missing password", RequestSpec{Auth: Auth{Kind: AuthBasic, Username: "u"}}, "auth.password must not be empty"},
		{"basic username colon", RequestSpec{Auth: Auth{Kind: AuthBasic, Username: "u:v", Password: "p"}}, "must not contain ':'"},
		{"basic with token", RequestSpec{Auth: Auth{Kind: AuthBasic, Username: "u", Password: "p", Token: "t"}}, "auth.token is only valid"},
		{"bearer missing token", RequestSpec{Auth: Auth{Kind: AuthBearer}}, "auth.token must not be empty"},
		{"bearer token control character", RequestSpec{Auth: Auth{Kind: AuthBearer, Token: "a\nb"}}, "control character"},
		{"bearer token padding", RequestSpec{Auth: Auth{Kind: AuthBearer, Token: " t "}}, "leading or trailing whitespace"},
		{"bearer with password", RequestSpec{Auth: Auth{Kind: AuthBearer, Token: "t", Password: "p"}}, "only valid with basic"},
		{"fields without kind", RequestSpec{Auth: Auth{Token: "t"}}, "without auth.type"},
		{"unsupported auth", RequestSpec{Auth: Auth{Kind: "digest", Token: "t"}}, "not supported"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.spec.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate() = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestRequestSpec_Defaults(t *testing.T) {
	spec := RequestSpec{}
	if got := spec.MethodOrDefault(); got != http.MethodGet {
		t.Errorf("MethodOrDefault() = %q, want GET", got)
	}
	if got := spec.ContentTypeOrDefault(); got != "" {
		t.Errorf("ContentTypeOrDefault() = %q, want empty without a body", got)
	}
	spec.HasBody = true
	if got := spec.ContentTypeOrDefault(); got != "text/plain; charset=utf-8" {
		t.Errorf("ContentTypeOrDefault() = %q, want the text default", got)
	}
	spec.ContentType = "application/json"
	if got := spec.ContentTypeOrDefault(); got != "application/json" {
		t.Errorf("ContentTypeOrDefault() = %q, want application/json", got)
	}
}

func TestRedactSecrets(t *testing.T) {
	text := "error with ABC123 and LONG_SECRET_VALUE and ABC123"
	got := redactSecrets(text, []string{"ABC123", "LONG_SECRET_VALUE", "ABC123"})
	if strings.Contains(got, "ABC123") || strings.Contains(got, "LONG_SECRET_VALUE") {
		t.Errorf("redactSecrets() = %q, want all secrets removed", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Errorf("redactSecrets() = %q, want a marker", got)
	}
	if got := redactSecrets("plain", nil); got != "plain" {
		t.Errorf("redactSecrets() = %q, want unchanged", got)
	}
}

func TestProbe_CheckRequest_RejectsHopByHopHeaders(t *testing.T) {
	hopByHopHeaders := []string{
		"TE",
		"Keep-Alive",
		"Proxy-Connection",
		"Proxy-Authenticate",
		"Connection",
		"Transfer-Encoding",
		"Trailer",
		"Upgrade",
	}
	for _, h := range hopByHopHeaders {
		t.Run(h, func(t *testing.T) {
			spec := RequestSpec{
				Method:  http.MethodGet,
				Headers: []RequestHeader{{Name: h, Value: "test-value"}},
			}
			err := spec.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want error for hop-by-hop header %q", h)
			}
			if !strings.Contains(err.Error(), "hop-by-hop headers are not configurable") && !strings.Contains(err.Error(), "not allowed") {
				t.Errorf("Error = %q, want hop-by-hop rejection message", err.Error())
			}
		})
	}
}

func TestProbe_CheckRequest_JSONAssertionLimit(t *testing.T) {
	// 64 assertions should be accepted
	assertions64 := make([]JSONAssertion, MaxJSONAssertions)
	for i := range assertions64 {
		assertions64[i] = mustJSONAssertion(t, fmt.Sprintf("k%d", i), JSONExists, true, JSONValue{}, "")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	result := NewProbe(5*time.Second).CheckRequest(context.Background(), server.URL, 0, RequestSpec{}, Checks{JSON: assertions64})
	if result.Status != StatusUp && result.Status != StatusCheckFailed {
		// StatusUp if assertions pass, StatusCheckFailed if they fail - but NOT StatusUnreachable from limit
		t.Fatalf("Status = %q, want UP or CHECK_FAILED (not UNREACHABLE)", result.Status)
	}

	// 65 assertions should be rejected at probe level (before network call)
	assertions65 := make([]JSONAssertion, MaxJSONAssertions+1)
	for i := range assertions65 {
		assertions65[i] = mustJSONAssertion(t, fmt.Sprintf("k%d", i), JSONExists, true, JSONValue{}, "")
	}

	// Use a server that would fail if called, to verify the probe doesn't reach it
	var hits int32
	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server2.Close()

	result = NewProbe(5*time.Second).CheckRequest(context.Background(), server2.URL, 0, RequestSpec{}, Checks{JSON: assertions65})
	if result.Status != StatusUnreachable {
		t.Fatalf("Status = %q, want UNREACHABLE for too many assertions", result.Status)
	}
	if !strings.Contains(result.Error, "too many JSON assertions") {
		t.Errorf("Error = %q, want assertion limit error", result.Error)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Errorf("server hits = %d, want 0 (request should not reach network)", got)
	}
}
