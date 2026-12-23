package config

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

func monitorBody(extra string) string {
	return `monitors:
  - id: api
    url: https://example.com/health
    interval: 30s
    timeout: 5s
` + extra
}

func TestLoadRequestDefaultsToGet(t *testing.T) {
	cfg := loadBody(t, minimalMonitor)
	request := cfg.Monitors[0].Request
	if got := request.MethodOrDefault(); got != http.MethodGet {
		t.Errorf("MethodOrDefault() = %q, want GET", got)
	}
	if request.HasBody || len(request.Headers) != 0 || request.Auth.Kind != probe.AuthNone {
		t.Errorf("Request = %#v, want the zero request behavior", request)
	}
	if !cfg.Monitors[0].Checks.Empty() {
		t.Error("Checks.Empty() = false, want true when nothing is configured")
	}
}

func TestLoadRequestMethods(t *testing.T) {
	tests := []struct {
		name       string
		extra      string
		wantMethod string
		wantErr    string
	}{
		{"upper case post", "    method: POST\n", http.MethodPost, ""},
		{"lower case put is normalised", "    method: put\n", http.MethodPut, ""},
		{"patch", "    method: PATCH\n", http.MethodPatch, ""},
		{"delete", "    method: DELETE\n", http.MethodDelete, ""},
		{"head", "    method: HEAD\n", http.MethodHead, ""},
		{"get", "    method: GET\n", http.MethodGet, ""},
		{"unsupported", "    method: TRACE\n", "", "not supported"},
		{"custom", "    method: FROB\n", "", "not supported"},
		{"empty", "    method: \"\"\n", "", "method must not be empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Parse(strings.NewReader(monitorBody(tt.extra)))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Parse() = %v, want substring %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if got := cfg.Monitors[0].Request.Method; got != tt.wantMethod {
				t.Errorf("Method = %q, want %q", got, tt.wantMethod)
			}
		})
	}
}

func TestLoadRequestHeaders(t *testing.T) {
	t.Setenv("PULSECHECK_TEST_API_KEY", "resolved-key")

	cfg, err := Parse(strings.NewReader(monitorBody(`    request_headers:
      X-Api-Key: env:PULSECHECK_TEST_API_KEY
      X-Client: pulsecheck
`)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	headers := cfg.Monitors[0].Request.Headers
	if len(headers) != 2 {
		t.Fatalf("Headers = %#v, want 2 entries", headers)
	}
	byName := map[string]string{}
	for _, header := range headers {
		byName[header.Name] = header.Value
	}
	if byName["X-Api-Key"] != "resolved-key" {
		t.Errorf("X-Api-Key = %q, want the resolved environment value", byName["X-Api-Key"])
	}
	if byName["X-Client"] != "pulsecheck" {
		t.Errorf("X-Client = %q, want pulsecheck", byName["X-Client"])
	}
}

func TestLoadRequestHeaderErrors(t *testing.T) {
	tests := []struct {
		name  string
		extra string
		want  string
	}{
		{
			"not a mapping",
			"    request_headers: []\n",
			"must be a mapping",
		},
		{
			"empty name",
			`    request_headers:
      "": value
`,
			"header name must not be empty",
		},
		{
			"invalid name",
			`    request_headers:
      "X Bad": value
`,
			"invalid character",
		},
		{
			"non-string value",
			`    request_headers:
      X-Count: 3
`,
			"must be a string",
		},
		{
			"empty value",
			`    request_headers:
      X-Empty: ""
`,
			"must not be empty",
		},
		{
			"control character",
			`    request_headers:
      X-Control: "a\nb"
`,
			"control character",
		},
		{
			"duplicate",
			`    request_headers:
      X-Test: one
      x-test: two
`,
			"duplicate header",
		},
		{
			"reserved host",
			`    request_headers:
      Host: other.example.com
`,
			"Host header is derived",
		},
		{
			"reserved content type",
			`    request_headers:
      Content-Type: text/plain
`,
			"use content_type",
		},
		{
			"reserved authorization",
			`    request_headers:
      Authorization: Bearer token
`,
			"use the auth block",
		},
		{
			"reserved te",
			`    request_headers:
      TE: trailers
`,
			"hop-by-hop headers are not configurable",
		},
		{
			"reserved keep-alive",
			`    request_headers:
      Keep-Alive: timeout=5
`,
			"hop-by-hop headers are not configurable",
		},
		{
			"reserved proxy-connection",
			`    request_headers:
      Proxy-Connection: keep-alive
`,
			"hop-by-hop headers are not configurable",
		},
		{
			"reserved proxy-authenticate",
			`    request_headers:
      Proxy-Authenticate: Basic
`,
			"hop-by-hop headers are not configurable",
		},
		{
			"reserved connection",
			`    request_headers:
      Connection: close
`,
			"hop-by-hop headers are not configurable",
		},
		{
			"reserved transfer-encoding",
			`    request_headers:
      Transfer-Encoding: chunked
`,
			"Transfer-Encoding header is set automatically",
		},
		{
			"reserved trailer",
			`    request_headers:
      Trailer: X-Custom
`,
			"hop-by-hop headers are not configurable",
		},
		{
			"reserved upgrade",
			`    request_headers:
      Upgrade: websocket
`,
			"hop-by-hop headers are not configurable",
		},
		{
			"missing env variable",
			`    request_headers:
      X-Api-Key: env:PULSECHECK_TEST_MISSING_VARIABLE
`,
			"PULSECHECK_TEST_MISSING_VARIABLE is not set",
		},
		{
			"invalid env name",
			`    request_headers:
      X-Api-Key: "env:BAD-NAME"
`,
			"environment variable name",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(monitorBody(tt.extra)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Parse() = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestLoadRequestBody(t *testing.T) {
	cfg, err := Parse(strings.NewReader(monitorBody(`    method: POST
    content_type: application/json
    body: |
      {"status":"ok"}
`)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	request := cfg.Monitors[0].Request
	if !request.HasBody {
		t.Fatal("HasBody = false, want true")
	}
	if got := string(request.Body); got != "{\"status\":\"ok\"}\n" {
		t.Errorf("Body = %q, want the literal block scalar including its newline", got)
	}
	if request.ContentType != "application/json" {
		t.Errorf("ContentType = %q, want application/json", request.ContentType)
	}
}

func TestLoadRequestBodyDefaultsContentType(t *testing.T) {
	cfg, err := Parse(strings.NewReader(monitorBody(`    method: POST
    body: hello
`)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := cfg.Monitors[0].Request.ContentTypeOrDefault(); got != "text/plain; charset=utf-8" {
		t.Errorf("ContentTypeOrDefault() = %q, want the text default", got)
	}
}

func TestLoadRequestBodyEdgeCases(t *testing.T) {
	tests := []struct {
		name  string
		extra string
		want  string
	}{
		{"get body", "    method: GET\n    body: hello\n", "not supported with method GET"},
		{"head body", "    method: HEAD\n    body: hello\n", "not supported with method HEAD"},
		{"default get body", "    body: hello\n", "not supported with method GET"},
		{"content type without body", "    content_type: application/json\n", "requires a request body"},
		{"invalid content type", "    method: POST\n    body: x\n    content_type: \"not a type\"\n", "not a valid media type"},
		{"non-string body", "    method: POST\n    body: 3\n", "body must be a string"},
		{"mapping body", "    method: POST\n    body: {a: b}\n", "body must be a string"},
		{"empty content type", "    method: POST\n    body: x\n    content_type: \"\"\n", "content_type must not be empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(monitorBody(tt.extra)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Parse() = %v, want substring %q", err, tt.want)
			}
		})
	}

	cfg, err := Parse(strings.NewReader(monitorBody("    method: DELETE\n    body: \"\"\n")))
	if err != nil {
		t.Fatalf("Parse empty DELETE body: %v", err)
	}
	if !cfg.Monitors[0].Request.HasBody || len(cfg.Monitors[0].Request.Body) != 0 {
		t.Errorf("Request = %#v, want an explicit empty body", cfg.Monitors[0].Request)
	}
}

func TestLoadRequestBodySizeLimit(t *testing.T) {
	extra := "    method: POST\n    body: " + strings.Repeat("a", probe.MaxRequestBodyBytes+1) + "\n"
	_, err := Parse(strings.NewReader(monitorBody(extra)))
	if err == nil || !strings.Contains(err.Error(), "body must be at most") {
		t.Fatalf("Parse() = %v, want the body size limit", err)
	}
}

func TestLoadRequestAuthBasic(t *testing.T) {
	t.Setenv("PULSECHECK_TEST_PASSWORD", "resolved-password")
	cfg, err := Parse(strings.NewReader(monitorBody(`    auth:
      type: basic
      username: alice
      password: env:PULSECHECK_TEST_PASSWORD
`)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	auth := cfg.Monitors[0].Request.Auth
	if auth.Kind != probe.AuthBasic || auth.Username != "alice" || auth.Password != "resolved-password" {
		t.Errorf("Auth = %#v, want basic with the resolved password", auth)
	}
	if strings.Contains(auth.String(), "resolved-password") || strings.Contains(auth.String(), "alice") {
		t.Errorf("Auth.String() = %q, want no credentials", auth.String())
	}
}

func TestLoadRequestAuthBearer(t *testing.T) {
	cfg, err := Parse(strings.NewReader(monitorBody(`    auth:
      type: bearer
      token: literal-token
`)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	auth := cfg.Monitors[0].Request.Auth
	if auth.Kind != probe.AuthBearer || auth.Token != "literal-token" {
		t.Errorf("Auth = %#v, want bearer with the literal token", auth)
	}
	if strings.Contains(auth.String(), "literal-token") {
		t.Errorf("Auth.String() = %q leaked the token", auth.String())
	}
}

func TestLoadRequestAuthErrors(t *testing.T) {
	tests := []struct {
		name  string
		extra string
		want  string
	}{
		{"missing type", "    auth:\n      token: t\n", "auth.type is required"},
		{"unsupported type", "    auth:\n      type: digest\n      token: t\n", "not supported"},
		{"basic missing password", "    auth:\n      type: basic\n      username: u\n", "auth.password must not be empty"},
		{"basic with token", "    auth:\n      type: basic\n      username: u\n      password: p\n      token: t\n", "auth.token is only valid"},
		{"bearer missing token", "    auth:\n      type: bearer\n      token: \"\"\n", "auth.token must not be empty"},
		{"bearer with password", "    auth:\n      type: bearer\n      token: t\n      password: p\n", "only valid with basic"},
		{"bearer whitespace token", "    auth:\n      type: bearer\n      token: \" token \"\n", "leading or trailing whitespace"},
		{"missing env", "    auth:\n      type: bearer\n      token: env:PULSECHECK_TEST_MISSING_TOKEN\n", "PULSECHECK_TEST_MISSING_TOKEN is not set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(monitorBody(tt.extra)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Parse() = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestLoadRequestErrorsDoNotLeakSecrets(t *testing.T) {
	const secret = "SUPER_SECRET_VALUE"
	_, err := Parse(strings.NewReader(monitorBody(
		"    auth:\n      type: bearer\n      token: " + secret + "\n      password: also-secret\n")))
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "also-secret") {
		t.Errorf("error = %q leaked a credential", err)
	}
}

func TestLoadJSONAssertions(t *testing.T) {
	cfg, err := Parse(strings.NewReader(monitorBody(`    checks:
      json:
        - path: status
          equals: ok
        - path: data.count
          not_equals: 0
        - path: data.items[0].id
          exists: true
        - path: data.enabled
          type: boolean
`)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	assertions := cfg.Monitors[0].Checks.JSON
	if len(assertions) != 4 {
		t.Fatalf("JSON = %#v, want 4 assertions", assertions)
	}
	if assertions[0].Op != probe.JSONEquals || assertions[0].Expected.Kind != probe.JSONString || assertions[0].Expected.String != "ok" {
		t.Errorf("assertion[0] = %#v, want string equality on status", assertions[0])
	}
	if assertions[1].Op != probe.JSONNotEquals || assertions[1].Expected.Kind != probe.JSONNumber || assertions[1].Expected.Number != "0" {
		t.Errorf("assertion[1] = %#v, want number inequality", assertions[1])
	}
	if assertions[2].Op != probe.JSONExists || !assertions[2].Exists {
		t.Errorf("assertion[2] = %#v, want existence", assertions[2])
	}
	if assertions[3].Op != probe.JSONTypeIs || assertions[3].Type != probe.JSONTypeBoolean {
		t.Errorf("assertion[3] = %#v, want a boolean type assertion", assertions[3])
	}
}

func TestLoadJSONExpectedScalarTypes(t *testing.T) {
	cfg, err := Parse(strings.NewReader(monitorBody(`    checks:
      json:
        - path: a
          equals: text
        - path: b
          equals: 12
        - path: c
          equals: 1.25
        - path: d
          equals: true
        - path: e
          equals: null
`)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got := cfg.Monitors[0].Checks.JSON
	wantKinds := []probe.JSONValueKind{
		probe.JSONString, probe.JSONNumber, probe.JSONNumber, probe.JSONBoolean, probe.JSONNull,
	}
	if len(got) != len(wantKinds) {
		t.Fatalf("JSON = %#v, want %d assertions", got, len(wantKinds))
	}
	for i, kind := range wantKinds {
		if got[i].Expected.Kind != kind {
			t.Errorf("assertion[%d].Expected.Kind = %q, want %q", i, got[i].Expected.Kind, kind)
		}
	}
}

func TestLoadJSONAssertionErrors(t *testing.T) {
	tests := []struct {
		name  string
		extra string
		want  string
	}{
		{"not a list", "    checks:\n      json: {}\n", "must be a list"},
		{"empty list", "    checks:\n      json: []\n", "must not be empty"},
		{
			"not a mapping",
			"    checks:\n      json:\n        - status\n",
			"assertion must be a mapping",
		},
		{
			"missing path",
			"    checks:\n      json:\n        - exists: true\n",
			"path is required",
		},
		{
			"missing operation",
			"    checks:\n      json:\n        - path: status\n",
			"one of exists, equals",
		},
		{
			"multiple operations",
			"    checks:\n      json:\n        - path: status\n          exists: true\n          equals: ok\n",
			"only one of",
		},
		{
			"unknown field",
			"    checks:\n      json:\n        - path: status\n          matches: ok\n",
			"unknown assertion field",
		},
		{
			"non-bool exists",
			"    checks:\n      json:\n        - path: status\n          exists: yes\n",
			"exists must be true or false",
		},
		{
			"array expected value",
			"    checks:\n      json:\n        - path: status\n          equals: [a, b]\n",
			"must be a string, number, boolean, or null",
		},
		{
			"invalid path",
			"    checks:\n      json:\n        - path: a..b\n          exists: true\n",
			"path",
		},
		{
			"invalid type",
			"    checks:\n      json:\n        - path: status\n          type: integer\n",
			"not supported",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(monitorBody(tt.extra)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Parse() = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestLoadHeadRejectsResponseBodyAssertions(t *testing.T) {
	tests := []struct {
		name  string
		extra string
	}{
		{
			"body contains",
			`    method: HEAD
    checks:
      body_contains: healthy
`,
		},
		{
			"json",
			`    method: HEAD
    checks:
      json:
        - path: status
          equals: healthy
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(monitorBody(tt.extra)))
			if err == nil || !strings.Contains(err.Error(), "not supported with method HEAD") {
				t.Fatalf("Parse() = %v, want the HEAD assertion error", err)
			}
		})
	}
}

func TestLoadJSONAssertionLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString("    checks:\n      json:\n")
	for i := 0; i <= probe.MaxJSONAssertions; i++ {
		b.WriteString("        - path: status\n          exists: true\n")
	}
	_, err := Parse(strings.NewReader(monitorBody(b.String())))
	if err == nil || !strings.Contains(err.Error(), "at most 64 assertions") {
		t.Fatalf("Parse() = %v, want the assertion limit", err)
	}
}

func findExampleConfig(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		path := filepath.Join(dir, "pulsecheck.example.yaml")
		if _, err := os.Stat(path); err == nil {
			return path
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate pulsecheck.example.yaml")
		}
		dir = parent
	}
}

func TestExampleConfigParses(t *testing.T) {
	t.Setenv("PULSECHECK_API_KEY", "example-key")
	t.Setenv("PULSECHECK_API_TOKEN", "example-token")
	t.Setenv("PULSECHECK_WEBHOOK_URL", "https://example.com/hooks/pulsecheck")
	t.Setenv("PULSECHECK_WEBHOOK_AUTH", "Bearer example-header")
	t.Setenv("PULSECHECK_DISCORD_WEBHOOK", "https://discord.com/api/webhooks/1/example")
	t.Setenv("PULSECHECK_TELEGRAM_TOKEN", "123456:example-token")
	t.Setenv("PULSECHECK_TELEGRAM_CHAT_ID", "-1001234567890")

	cfg, err := Load(findExampleConfig(t))
	if err != nil {
		t.Fatalf("load example config: %v", err)
	}
	var order *Monitor
	for i := range cfg.Monitors {
		if cfg.Monitors[i].ID == "order-api" {
			order = &cfg.Monitors[i]
			break
		}
	}
	if order == nil {
		t.Fatal("example config is missing the order-api monitor")
	}
	if order.Request.Method != http.MethodPost || !order.Request.HasBody {
		t.Errorf("order-api request = %#v, want POST with a body", order.Request)
	}
	if order.Request.Auth.Kind != probe.AuthBearer || order.Request.Auth.Token != "example-token" {
		t.Errorf("order-api auth = %#v, want the environment-backed bearer token", order.Request.Auth)
	}
	if len(order.Checks.JSON) != 3 {
		t.Errorf("order-api JSON assertions = %d, want 3", len(order.Checks.JSON))
	}

	if cfg.Notifications == nil {
		t.Fatal("example config is missing the notifications section")
	}
	if got := len(cfg.Notifications.Channels); got != 3 {
		t.Fatalf("example notification channels = %d, want 3", got)
	}
	wantTypes := []NotificationChannelType{
		NotificationChannelWebhook,
		NotificationChannelDiscord,
		NotificationChannelTelegram,
	}
	for i, want := range wantTypes {
		if got := cfg.Notifications.Channels[i].Type; got != want {
			t.Errorf("notifications.channels[%d].type = %q, want %q", i, got, want)
		}
	}
	if got := cfg.Notifications.Dispatch.Jitter; got != DefaultNotificationJitter {
		t.Errorf("example dispatch.jitter = %v, want %v", got, DefaultNotificationJitter)
	}
}

func TestValidateProgrammaticRequestAndJSON(t *testing.T) {
	cfg := &Config{
		Workers:          1,
		QueueSize:        1,
		StateFile:        "state.db",
		FailureThreshold: 1,
		SuccessThreshold: 1,
		RetentionDays:    1,
		Monitors: []Monitor{{
			ID:       "api",
			URL:      "https://example.com/",
			Interval: time.Second,
			Timeout:  time.Second,
			Request: probe.RequestSpec{
				Method:  "TRACE",
				Headers: []probe.RequestHeader{{Name: "Bad Header", Value: "v"}},
			},
			Checks: probe.Checks{
				JSON: []probe.JSONAssertion{{Path: "a..b", Op: probe.JSONExists}},
			},
		}},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected validation errors")
	}
	for _, want := range []string{"not supported", "invalid character", "path"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
}

func TestConfigStringFormattingDoesNotLeakRequestSecrets(t *testing.T) {
	cfg := loadBody(t, minimalMonitor)
	cfg.Monitors[0].Request = probe.RequestSpec{
		Headers: []probe.RequestHeader{{Name: "X-Api-Key", Value: "header-secret"}},
		Body:    []byte("body-secret"),
		Auth:    probe.Auth{Kind: probe.AuthBearer, Token: "token-secret"},
	}
	rendered := fmt.Sprintf("%+v %#v", cfg.Monitors[0].Request, cfg.Monitors[0].Request)
	for _, secret := range []string{"header-secret", "body-secret", "token-secret"} {
		if strings.Contains(rendered, secret) {
			t.Errorf("formatted request = %q leaked %q", rendered, secret)
		}
	}
}
