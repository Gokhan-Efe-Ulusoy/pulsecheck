package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

const minimalMonitor = `monitors:
  - id: api
    url: https://example.com/health
    interval: 30s
    timeout: 5s
`

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pulsecheck.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func loadBody(t *testing.T, body string) *Config {
	t.Helper()
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestLoadAppliesDefaults(t *testing.T) {
	path := writeConfig(t, minimalMonitor)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Workers != DefaultWorkers {
		t.Errorf("Workers = %d, want %d", cfg.Workers, DefaultWorkers)
	}
	if cfg.QueueSize != 1 {
		t.Errorf("QueueSize = %d, want 1 (number of monitors)", cfg.QueueSize)
	}
	if cfg.FailureThreshold != DefaultFailureThreshold {
		t.Errorf("FailureThreshold = %d, want %d", cfg.FailureThreshold, DefaultFailureThreshold)
	}
	if cfg.SuccessThreshold != DefaultSuccessThreshold {
		t.Errorf("SuccessThreshold = %d, want %d", cfg.SuccessThreshold, DefaultSuccessThreshold)
	}
	if cfg.RetentionDays != DefaultRetentionDays {
		t.Errorf("RetentionDays = %d, want %d", cfg.RetentionDays, DefaultRetentionDays)
	}
	wantState := filepath.Join(filepath.Dir(path), DefaultStateFile)
	if cfg.StateFile != wantState {
		t.Errorf("StateFile = %q, want %q", cfg.StateFile, wantState)
	}

	if len(cfg.Monitors) != 1 {
		t.Fatalf("Monitors = %d, want 1", len(cfg.Monitors))
	}
	m := cfg.Monitors[0]
	if m.ID != "api" || m.Name != "api" {
		t.Errorf("ID/Name = %q/%q, want api/api", m.ID, m.Name)
	}
	if m.URL != "https://example.com/health" {
		t.Errorf("URL = %q", m.URL)
	}
	if m.Interval != 30*time.Second {
		t.Errorf("Interval = %v, want 30s", m.Interval)
	}
	if m.Timeout != 5*time.Second {
		t.Errorf("Timeout = %v, want 5s", m.Timeout)
	}
	if m.Retries != DefaultRetries {
		t.Errorf("Retries = %d, want %d", m.Retries, DefaultRetries)
	}
	if !m.Enabled {
		t.Error("Enabled = false, want true")
	}
}

func TestLoadExplicitValues(t *testing.T) {
	path := writeConfig(t, `workers: 3
queue_size: 7
state_file: data/state.db
failure_threshold: 3
success_threshold: 4
retention_days: 7
monitors:
  - id: api-health
    name: API Health
    url: https://api.example.com/health
    interval: 1m
    timeout: 2s
    retries: 0
    enabled: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Workers != 3 || cfg.QueueSize != 7 {
		t.Errorf("Workers/QueueSize = %d/%d, want 3/7", cfg.Workers, cfg.QueueSize)
	}
	if cfg.FailureThreshold != 3 || cfg.SuccessThreshold != 4 {
		t.Errorf("thresholds = %d/%d, want 3/4", cfg.FailureThreshold, cfg.SuccessThreshold)
	}
	if cfg.RetentionDays != 7 {
		t.Errorf("RetentionDays = %d, want 7", cfg.RetentionDays)
	}
	m := cfg.Monitors[0]
	if m.Retries != 0 {
		t.Errorf("Retries = %d, want explicit 0", m.Retries)
	}
	if m.Enabled {
		t.Error("Enabled = true, want false")
	}
	if m.Name != "API Health" {
		t.Errorf("Name = %q, want API Health", m.Name)
	}
	if m.Interval != time.Minute {
		t.Errorf("Interval = %v, want 1m", m.Interval)
	}
	if cfg.StateFile != filepath.Join(filepath.Dir(path), "data", "state.db") {
		t.Errorf("StateFile = %q, want data/state.db resolved against %q", cfg.StateFile, filepath.Dir(path))
	}
}

func TestLoadResolvesStateFileAgainstConfigDirectory(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "nested", "state")
	path := filepath.Join(dir, "pulsecheck.yaml")
	body := "state_file: " + filepath.ToSlash(filepath.Join("nested", "state", "pc.db")) + "\n" + minimalMonitor
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := filepath.Join(stateDir, "pc.db")
	if cfg.StateFile != want {
		t.Errorf("StateFile = %q, want %q", cfg.StateFile, want)
	}
}

func TestLoadKeepsAbsoluteStateFile(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "absolute.db")
	body := "state_file: " + filepath.ToSlash(abs) + "\n" + minimalMonitor
	cfg := loadBody(t, body)

	if cfg.StateFile != abs {
		t.Errorf("StateFile = %q, want absolute %q", cfg.StateFile, abs)
	}
}

func TestLoadRejectsBadDocuments(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "empty file",
			body: "",
			want: "file is empty",
		},
		{
			name: "unknown top-level field",
			body: "version: 1\n" + minimalMonitor,
			want: "field version not found",
		},
		{
			name: "unknown monitor field",
			body: `monitors:
  - id: api
    url: https://example.com/
    interval: 30s
    timeout: 5s
    bogus_field: true
`,
			want: "field bogus_field not found",
		},
		{
			name: "duplicate top-level key",
			body: "workers: 1\nworkers: 2\n" + minimalMonitor,
			want: "already defined",
		},
		{
			name: "duplicate monitor key",
			body: `monitors:
  - id: api
    id: other
    url: https://example.com/
    interval: 30s
    timeout: 5s
`,
			want: "already defined",
		},
		{
			name: "multiple documents",
			body: minimalMonitor + "---\n" + minimalMonitor,
			want: "multiple YAML documents",
		},
		{
			name: "bare number interval",
			body: `monitors:
  - id: api
    url: https://example.com/
    interval: 30
    timeout: 5s
`,
			want: "duration must be a quoted string",
		},
		{
			name: "invalid duration text",
			body: `monitors:
  - id: api
    url: https://example.com/
    interval: soon
    timeout: 5s
`,
			want: "invalid duration",
		},
		{
			name: "null duration",
			body: `monitors:
  - id: api
    url: https://example.com/
    interval:
    timeout: 5s
`,
			want: "interval must be greater than zero",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tt.body))
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
	if err == nil {
		t.Fatal("expected error for missing file")
	}
	if !strings.Contains(err.Error(), "open") {
		t.Fatalf("error = %v, want open error", err)
	}
}

func TestValidateCollectsEveryProblem(t *testing.T) {
	cfg := &Config{
		Workers:          0,
		QueueSize:        0,
		StateFile:        " ",
		FailureThreshold: 0,
		SuccessThreshold: 0,
		RetentionDays:    0,
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected validation error")
	}
	for _, want := range []string{
		"workers must be at least 1",
		"queue_size must be at least 1",
		"state_file must not be empty",
		"failure_threshold must be at least 1",
		"success_threshold must be at least 1",
		"retention_days must be at least 1",
		"monitors must contain at least one entry",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not contain %q", err, want)
		}
	}
}

func TestValidateMonitorFields(t *testing.T) {
	valid := Monitor{
		ID:       "api",
		Name:     "API",
		URL:      "https://example.com/",
		Interval: 30 * time.Second,
		Timeout:  5 * time.Second,
		Retries:  1,
		Enabled:  true,
	}
	base := func(mod func(*Config)) *Config {
		m := valid
		cfg := &Config{
			Workers:          1,
			QueueSize:        1,
			StateFile:        "state.db",
			FailureThreshold: 1,
			SuccessThreshold: 1,
			RetentionDays:    1,
			Monitors:         []Monitor{m},
		}
		mod(cfg)
		return cfg
	}

	tests := []struct {
		name string
		mod  func(*Config)
		want string
	}{
		{"empty id", func(c *Config) { c.Monitors[0].ID = "" }, "id must not be empty"},
		{"long id", func(c *Config) { c.Monitors[0].ID = strings.Repeat("a", 129) }, "at most 128"},
		{"invalid id character", func(c *Config) { c.Monitors[0].ID = "bad id" }, "may only contain"},
		{"duplicate id", func(c *Config) { c.Monitors = append(c.Monitors, c.Monitors[0]) }, "duplicates monitors[0].id"},
		{"unsupported scheme", func(c *Config) { c.Monitors[0].URL = "ftp://example.com/" }, "monitors[0].url"},
		{"missing host", func(c *Config) { c.Monitors[0].URL = "https://" }, "monitors[0].url"},
		{"userinfo credentials", func(c *Config) { c.Monitors[0].URL = "https://user:pass@example.com/" }, "must not contain a username or password"},
		{"zero interval", func(c *Config) { c.Monitors[0].Interval = 0 }, "interval must be greater than zero"},
		{"negative interval", func(c *Config) { c.Monitors[0].Interval = -time.Second }, "interval must be greater than zero"},
		{"zero timeout", func(c *Config) { c.Monitors[0].Timeout = 0 }, "timeout must be greater than zero"},
		{"negative retries", func(c *Config) { c.Monitors[0].Retries = -1 }, "retries must not be negative"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := base(tt.mod).Validate()
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestValidateAcceptsValidConfig(t *testing.T) {
	cfg := loadBody(t, minimalMonitor)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestParseDoesNotTouchWorkingDirectory(t *testing.T) {
	cfg, err := Parse(strings.NewReader(minimalMonitor))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.StateFile != DefaultStateFile {
		t.Errorf("StateFile = %q, want %q", cfg.StateFile, DefaultStateFile)
	}
}

func TestLoadChecks(t *testing.T) {
	cfg := loadBody(t, `monitors:
  - id: api
    url: https://example.com/health
    interval: 30s
    timeout: 5s
    checks:
      expected_status: [200, 201, 2xx, "3xx"]
      body_contains: "healthy"
      headers:
        Content-Type: "application/json"
        Cache-Control: "no-cache"
`)
	m := cfg.Monitors[0]
	wantStatus := []probe.StatusExpectation{
		{Code: 200},
		{Code: 201},
		{Class: 2},
		{Class: 3},
	}
	if len(m.Checks.ExpectedStatus) != len(wantStatus) {
		t.Fatalf("ExpectedStatus = %+v, want %+v", m.Checks.ExpectedStatus, wantStatus)
	}
	for i := range wantStatus {
		if m.Checks.ExpectedStatus[i] != wantStatus[i] {
			t.Errorf("ExpectedStatus[%d] = %+v, want %+v", i, m.Checks.ExpectedStatus[i], wantStatus[i])
		}
	}
	if m.Checks.BodyContains != "healthy" {
		t.Errorf("BodyContains = %q, want healthy", m.Checks.BodyContains)
	}
	wantHeaders := []probe.HeaderExpectation{
		{Name: "Cache-Control", Value: "no-cache"},
		{Name: "Content-Type", Value: "application/json"},
	}
	if len(m.Checks.Headers) != len(wantHeaders) {
		t.Fatalf("Headers = %+v, want %+v", m.Checks.Headers, wantHeaders)
	}
	for i := range wantHeaders {
		if m.Checks.Headers[i] != wantHeaders[i] {
			t.Errorf("Headers[%d] = %+v, want %+v", i, m.Checks.Headers[i], wantHeaders[i])
		}
	}
}

func TestLoadStatusExpectationForms(t *testing.T) {
	allClasses := []probe.StatusExpectation{
		{Class: 1}, {Class: 2}, {Class: 3}, {Class: 4}, {Class: 5},
	}
	tests := []struct {
		name    string
		entries string
		want    []probe.StatusExpectation
	}{
		{"unquoted class", "2xx", []probe.StatusExpectation{{Class: 2}}},
		{"quoted class", `"2xx"`, []probe.StatusExpectation{{Class: 2}}},
		{"all classes unquoted", "1xx, 2xx, 3xx, 4xx, 5xx", allClasses},
		{"all classes quoted", `"1xx", "2xx", "3xx", "4xx", "5xx"`, allClasses},
		{"mixed exact codes and classes", `200, 2xx, "4xx"`, []probe.StatusExpectation{
			{Code: 200}, {Class: 2}, {Class: 4},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := loadBody(t, `monitors:
  - id: api
    url: https://example.com/health
    interval: 30s
    timeout: 5s
    checks:
      expected_status: [`+tt.entries+`]
`)
			got := cfg.Monitors[0].Checks.ExpectedStatus
			if len(got) != len(tt.want) {
				t.Fatalf("ExpectedStatus = %+v, want %+v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("ExpectedStatus[%d] = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestLoadLegacyConfigHasNoChecks(t *testing.T) {
	cfg := loadBody(t, minimalMonitor)
	if !cfg.Monitors[0].Checks.Empty() {
		t.Errorf("Checks = %+v, want the zero value", cfg.Monitors[0].Checks)
	}
}

func TestLoadRejectsBadChecks(t *testing.T) {
	base := `monitors:
  - id: api
    url: https://example.com/health
    interval: 30s
    timeout: 5s
`
	tests := []struct {
		name   string
		checks string
		want   string
	}{
		{"empty expected_status", "    checks:\n      expected_status: []\n", "must not be empty"},
		{"status code too low", "    checks:\n      expected_status: [99]\n", "must be an HTTP status code"},
		{"status code too high", "    checks:\n      expected_status: [600]\n", "must be an HTTP status code"},
		{"invalid quoted class", "    checks:\n      expected_status: [\"6xx\"]\n", "must be one of"},
		{"invalid unquoted class", "    checks:\n      expected_status: [6xx]\n", "must be one of"},
		{"uppercase class", "    checks:\n      expected_status: [2XX]\n", "must be one of"},
		{"short class", "    checks:\n      expected_status: [2x]\n", "must be one of"},
		{"quoted number is not a class", "    checks:\n      expected_status: [\"200\"]\n", "must be one of"},
		{"duplicate exact status", "    checks:\n      expected_status: [200, 200]\n", "duplicate entry"},
		{"duplicate quoted class", "    checks:\n      expected_status: [\"2xx\", \"2xx\"]\n", "duplicate entry"},
		{"duplicate class across quoting", "    checks:\n      expected_status: [2xx, \"2xx\"]\n", "duplicate entry"},
		{"boolean entry", "    checks:\n      expected_status: [true]\n", "must be an integer status code or a status class"},
		{"float entry", "    checks:\n      expected_status: [2.5]\n", "must be an integer status code or a status class"},
		{"expected_status not a list", "    checks:\n      expected_status: 200\n", "must be a list"},
		{"empty body", "    checks:\n      body_contains: \"\"\n", "body_contains must not be empty"},
		{"whitespace body", "    checks:\n      body_contains: \"   \"\n", "body_contains must not be empty"},
		{"non-string body", "    checks:\n      body_contains: 123\n", "body_contains must be a string"},
		{"empty header name", "    checks:\n      headers:\n        \"\": value\n", "header name must not be empty"},
		{"empty header value", "    checks:\n      headers:\n        X-Test: \"\"\n", "value must not be empty"},
		{"whitespace header value", "    checks:\n      headers:\n        X-Test: \"   \"\n", "value must not be empty"},
		{"non-string header value", "    checks:\n      headers:\n        X-Test: 123\n", "value must be a string"},
		{"headers not a mapping", "    checks:\n      headers: [x]\n", "must be a mapping"},
		{"duplicate header ignoring case", "    checks:\n      headers:\n        X-Test: a\n        x-test: b\n", "duplicate header"},
		{"unknown checks field", "    checks:\n      body: healthy\n", "field body not found"},
		{"duplicate checks key", "    checks:\n      body_contains: a\n      body_contains: b\n", "already defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, base+tt.checks))
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestValidateChecksProgrammatic(t *testing.T) {
	base := func() *Config {
		return &Config{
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
				Retries:  1,
				Enabled:  true,
			}},
		}
	}

	valid := base()
	valid.Monitors[0].Checks = probe.Checks{
		ExpectedStatus: []probe.StatusExpectation{{Code: 200}, {Class: 3}},
		BodyContains:   "healthy",
		Headers:        []probe.HeaderExpectation{{Name: "Content-Type", Value: "application/json"}},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid checks rejected: %v", err)
	}

	tests := []struct {
		name   string
		checks probe.Checks
		want   string
	}{
		{"empty status slice", probe.Checks{ExpectedStatus: []probe.StatusExpectation{}}, "expected_status must not be empty"},
		{"invalid code", probe.Checks{ExpectedStatus: []probe.StatusExpectation{{Code: 42}}}, "must be between 100 and 599"},
		{"invalid class", probe.Checks{ExpectedStatus: []probe.StatusExpectation{{Class: 6}}}, "invalid status expectation"},
		{"duplicate status", probe.Checks{ExpectedStatus: []probe.StatusExpectation{{Code: 200}, {Code: 200}}}, "duplicate expected_status"},
		{"whitespace body", probe.Checks{BodyContains: "   "}, "body_contains must not be empty"},
		{"empty header name", probe.Checks{Headers: []probe.HeaderExpectation{{Name: "", Value: "x"}}}, "header name must not be empty"},
		{"empty header value", probe.Checks{Headers: []probe.HeaderExpectation{{Name: "X-Test", Value: " "}}}, "value must not be empty"},
		{"duplicate header", probe.Checks{Headers: []probe.HeaderExpectation{
			{Name: "X-Test", Value: "a"},
			{Name: "x-test", Value: "b"},
		}}, "duplicate header"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base()
			cfg.Monitors[0].Checks = tt.checks
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want substring %q", err, tt.want)
			}
		})
	}
}
