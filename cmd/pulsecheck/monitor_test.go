package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeMonitorFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pulsecheck.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func monitorYAML(stateFile string) string {
	return fmt.Sprintf(`workers: 2
queue_size: 4
state_file: %s
failure_threshold: 2
success_threshold: 2
retention_days: 30
monitors:
  - id: api
    name: API
    url: https://example.com/health
    interval: 30s
    timeout: 5s
`, filepath.ToSlash(stateFile))
}

func TestRunMonitorValidate(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.db")
	path := writeMonitorFile(t, monitorYAML(stateFile))

	var stdout, stderr bytes.Buffer
	code := runMonitor([]string{"-config", path, "-validate"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "configuration valid: 1 monitor(s), 1 enabled") {
		t.Errorf("stdout = %q", out)
	}
	if !strings.Contains(out, stateFile) {
		t.Errorf("stdout does not mention the state file: %q", out)
	}
	if _, err := os.Stat(stateFile); !os.IsNotExist(err) {
		t.Errorf("validate created the database (err = %v)", err)
	}
}

func TestRunMonitorValidateDoesNotPrintSecrets(t *testing.T) {
	const (
		headerVal = "CLI_HEADER_SENTINEL_42"
		password  = "CLI_PASSWORD_SENTINEL_42"
		stateFile = "validate-secret.db"
	)
	body := fmt.Sprintf(`state_file: %s
monitors:
  - id: api
    url: https://example.com/health
    interval: 30s
    timeout: 5s
    request_headers:
      X-Api-Key: %s
    auth:
      type: basic
      username: alice
      password: %s
`, stateFile, headerVal, password)
	path := writeMonitorFile(t, body)

	var stdout, stderr bytes.Buffer
	code := runMonitor([]string{"-config", path, "-validate"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	for _, secret := range []string{headerVal, password} {
		if strings.Contains(stdout.String(), secret) || strings.Contains(stderr.String(), secret) {
			t.Errorf("validate output leaked %q: stdout=%q stderr=%q", secret, stdout.String(), stderr.String())
		}
	}
}

func TestRunMonitorValidateCountsDisabled(t *testing.T) {
	path := writeMonitorFile(t, `state_file: state.db
monitors:
  - id: api
    url: https://example.com/
    interval: 30s
    timeout: 5s
    enabled: false
`)
	var stdout, stderr bytes.Buffer
	code := runMonitor([]string{"-config", path, "-validate"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "1 monitor(s), 0 enabled") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestRunMonitorInvalidConfig(t *testing.T) {
	path := writeMonitorFile(t, "monitors: []\n")
	var stdout, stderr bytes.Buffer
	code := runMonitor([]string{"-config", path, "-validate"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "pulsecheck monitor:") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunMonitorMissingFile(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runMonitor([]string{"-config", filepath.Join(t.TempDir(), "missing.yaml"), "-validate"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "pulsecheck monitor:") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunMonitorUsageErrors(t *testing.T) {
	path := writeMonitorFile(t, monitorYAML(filepath.Join(t.TempDir(), "state.db")))

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"-config", path, "-nope"}, "flag provided but not defined"},
		{"positional argument", []string{"-config", path, "extra"}, "unexpected argument"},
		{"invalid log level", []string{"-config", path, "-log-level", "loud"}, "invalid log level"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runMonitor(tt.args, &stdout, &stderr)
			if code != 2 {
				t.Fatalf("exit = %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tt.want)
			}
		})
	}
}

func TestRunMonitorHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runMonitor([]string{"-h"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(stderr.String(), "Usage: pulsecheck monitor") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestParseLogLevel(t *testing.T) {
	tests := map[string]bool{
		"debug": true,
		"info":  true,
		"WARN":  true,
		"error": true,
		"trace": false,
		"":      false,
	}
	for raw, ok := range tests {
		_, err := parseLogLevel(raw)
		if ok && err != nil {
			t.Errorf("parseLogLevel(%q) = %v, want success", raw, err)
		}
		if !ok && err == nil {
			t.Errorf("parseLogLevel(%q) succeeded, want error", raw)
		}
	}
}
