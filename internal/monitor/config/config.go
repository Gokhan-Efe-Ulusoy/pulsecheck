// Package config loads and validates the continuous-monitoring YAML file.
//
// Decoding is strict: unknown fields, duplicate keys, multiple documents, and
// bare numbers where durations are expected are all rejected. Validation
// collects every problem so one run reports the full list.
package config

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/target"
)

// Defaults applied when a field is omitted.
const (
	DefaultWorkers          = 10
	DefaultFailureThreshold = 2
	DefaultSuccessThreshold = 2
	DefaultRetentionDays    = 30
	DefaultStateFile        = "pulsecheck.db"
	DefaultRetries          = 1
)

var monitorIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Config is a fully defaulted and validated monitor configuration.
type Config struct {
	Workers          int
	QueueSize        int
	StateFile        string
	FailureThreshold int
	SuccessThreshold int
	RetentionDays    int
	Monitors         []Monitor
	// Notifications is nil when the configuration has no notifications
	// section. A nil value preserves the pre-notification behavior.
	Notifications *Notifications
}

// Monitor is one monitored endpoint.
type Monitor struct {
	ID       string
	Name     string
	URL      string
	Interval time.Duration
	Timeout  time.Duration
	Retries  int
	Enabled  bool
	Request  probe.RequestSpec
	Checks   probe.Checks
}

// Duration decodes a YAML duration string such as "30s" or "1m".
// Bare numbers are rejected so units can never be ambiguous.
type Duration time.Duration

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("duration must be a quoted string such as \"30s\"")
	}
	parsed, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", node.Value, err)
	}
	*d = Duration(parsed)
	return nil
}

type rawConfig struct {
	Workers          *int              `yaml:"workers"`
	QueueSize        *int              `yaml:"queue_size"`
	StateFile        *string           `yaml:"state_file"`
	FailureThreshold *int              `yaml:"failure_threshold"`
	SuccessThreshold *int              `yaml:"success_threshold"`
	RetentionDays    *int              `yaml:"retention_days"`
	Monitors         []rawMonitor      `yaml:"monitors"`
	Notifications    *rawNotifications `yaml:"notifications"`
}

type rawMonitor struct {
	ID             *string        `yaml:"id"`
	Name           *string        `yaml:"name"`
	URL            *string        `yaml:"url"`
	Interval       Duration       `yaml:"interval"`
	Timeout        Duration       `yaml:"timeout"`
	Retries        *int           `yaml:"retries"`
	Enabled        *bool          `yaml:"enabled"`
	Method         *string        `yaml:"method"`
	RequestHeaders requestHeaders `yaml:"request_headers"`
	Body           requestBody    `yaml:"body"`
	ContentType    *string        `yaml:"content_type"`
	Auth           *rawAuth       `yaml:"auth"`
	Checks         *rawChecks     `yaml:"checks"`
}

// rawChecks keeps YAML decoding separate from the probe's assertion model.
// Custom unmarshalling is required to distinguish unquoted integers from
// status-class strings, reject empty lists, and detect header-name duplicates
// that differ only by case.
type rawChecks struct {
	ExpectedStatus statusExpectations `yaml:"expected_status"`
	BodyContains   bodyText           `yaml:"body_contains"`
	Headers        headerExpectations `yaml:"headers"`
	JSON           jsonAssertions     `yaml:"json"`
}

func (r *rawChecks) toChecks() probe.Checks {
	var checks probe.Checks
	if r == nil {
		return checks
	}
	if r.ExpectedStatus.set {
		checks.ExpectedStatus = r.ExpectedStatus.entries
	}
	if r.BodyContains.set {
		checks.BodyContains = r.BodyContains.value
	}
	if r.Headers.set {
		checks.Headers = r.Headers.entries
	}
	if r.JSON.set {
		checks.JSON = r.JSON.entries
	}
	return checks
}

type statusExpectations struct {
	entries []probe.StatusExpectation
	set     bool
}

func (s *statusExpectations) UnmarshalYAML(node *yaml.Node) error {
	s.set = true
	if node.Kind != yaml.SequenceNode {
		return errors.New("expected_status must be a list")
	}
	if len(node.Content) == 0 {
		return errors.New("expected_status must not be empty")
	}

	seen := make(map[string]struct{}, len(node.Content))
	entries := make([]probe.StatusExpectation, 0, len(node.Content))
	for _, item := range node.Content {
		var expectation probe.StatusExpectation
		switch item.Tag {
		case "!!int":
			code, err := strconv.Atoi(item.Value)
			if err != nil || code < 100 || code > 599 {
				return fmt.Errorf("expected_status entry %q must be an HTTP status code from 100 to 599", item.Value)
			}
			expectation.Code = code
		case "!!str":
			class, err := parseStatusClass(item.Value)
			if err != nil {
				return err
			}
			expectation.Class = class
		default:
			return fmt.Errorf("expected_status entry %q must be an integer status code or a status class such as 2xx", item.Value)
		}

		key := expectation.String()
		if _, ok := seen[key]; ok {
			return fmt.Errorf("expected_status contains duplicate entry %q", key)
		}
		seen[key] = struct{}{}
		entries = append(entries, expectation)
	}
	s.entries = entries
	return nil
}

func parseStatusClass(value string) (int, error) {
	if len(value) != 3 || value[1] != 'x' || value[2] != 'x' || value[0] < '1' || value[0] > '5' {
		return 0, fmt.Errorf("expected_status class %q must be one of 1xx, 2xx, 3xx, 4xx, or 5xx", value)
	}
	return int(value[0] - '0'), nil
}

type bodyText struct {
	value string
	set   bool
}

func (b *bodyText) UnmarshalYAML(node *yaml.Node) error {
	b.set = true
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return errors.New("body_contains must be a string")
	}
	if strings.TrimSpace(node.Value) == "" {
		return errors.New("body_contains must not be empty")
	}
	b.value = node.Value
	return nil
}

type headerExpectations struct {
	entries []probe.HeaderExpectation
	set     bool
}

func (h *headerExpectations) UnmarshalYAML(node *yaml.Node) error {
	h.set = true
	if node.Kind != yaml.MappingNode {
		return errors.New("headers must be a mapping of header names to exact values")
	}

	seen := make(map[string]struct{}, len(node.Content)/2)
	entries := make([]probe.HeaderExpectation, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		nameNode, valueNode := node.Content[i], node.Content[i+1]
		if nameNode.Kind != yaml.ScalarNode || nameNode.Tag != "!!str" {
			return errors.New("header names must be strings")
		}
		name := nameNode.Value
		if err := validateHeaderName(name); err != nil {
			return err
		}
		canonical := strings.ToLower(name)
		if _, ok := seen[canonical]; ok {
			return fmt.Errorf("headers contains duplicate header %q (names are case-insensitive)", name)
		}
		seen[canonical] = struct{}{}

		if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!str" {
			return fmt.Errorf("header %q value must be a string", name)
		}
		if strings.TrimSpace(valueNode.Value) == "" {
			return fmt.Errorf("header %q value must not be empty", name)
		}
		entries = append(entries, probe.HeaderExpectation{Name: name, Value: valueNode.Value})
	}

	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	h.entries = entries
	return nil
}

func validateHeaderName(name string) error {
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

// Load reads path, applies defaults, validates the result, and resolves
// StateFile relative to the directory containing the config file. Absolute
// state_file values are kept as-is.
func Load(path string) (*Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("config: resolve %s: %w", path, err)
	}
	file, err := os.Open(abs)
	if err != nil {
		return nil, fmt.Errorf("config: open %s: %w", abs, err)
	}
	defer func() { _ = file.Close() }()

	cfg, err := Parse(file)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(cfg.StateFile) {
		cfg.StateFile = filepath.Clean(filepath.Join(filepath.Dir(abs), cfg.StateFile))
	} else {
		cfg.StateFile = filepath.Clean(cfg.StateFile)
	}
	return cfg, nil
}

// Parse decodes, defaults, and validates a configuration from r. The returned
// StateFile is exactly as written in the document.
func Parse(r io.Reader) (*Config, error) {
	decoder := yaml.NewDecoder(r)
	decoder.KnownFields(true)

	var raw rawConfig
	if err := decoder.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("config: file is empty")
		}
		return nil, fmt.Errorf("config: decode: %w", err)
	}

	var extra any
	switch err := decoder.Decode(&extra); {
	case err == nil:
		return nil, errors.New("config: multiple YAML documents are not supported")
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("config: decode second document: %w", err)
	}

	cfg, err := applyDefaults(&raw)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func applyDefaults(raw *rawConfig) (*Config, error) {
	cfg := &Config{
		Workers:          DefaultWorkers,
		QueueSize:        len(raw.Monitors),
		StateFile:        DefaultStateFile,
		FailureThreshold: DefaultFailureThreshold,
		SuccessThreshold: DefaultSuccessThreshold,
		RetentionDays:    DefaultRetentionDays,
	}
	if raw.Workers != nil {
		cfg.Workers = *raw.Workers
	}
	if raw.QueueSize != nil {
		cfg.QueueSize = *raw.QueueSize
	}
	if raw.StateFile != nil {
		cfg.StateFile = *raw.StateFile
	}
	if raw.FailureThreshold != nil {
		cfg.FailureThreshold = *raw.FailureThreshold
	}
	if raw.SuccessThreshold != nil {
		cfg.SuccessThreshold = *raw.SuccessThreshold
	}
	if raw.RetentionDays != nil {
		cfg.RetentionDays = *raw.RetentionDays
	}

	cfg.Monitors = make([]Monitor, 0, len(raw.Monitors))
	var requestProblems []error
	for i, m := range raw.Monitors {
		monitor := Monitor{
			Interval: time.Duration(m.Interval),
			Timeout:  time.Duration(m.Timeout),
			Retries:  DefaultRetries,
			Enabled:  true,
		}
		if m.ID != nil {
			monitor.ID = *m.ID
		}
		if m.Name != nil {
			monitor.Name = *m.Name
		} else {
			monitor.Name = monitor.ID
		}
		if m.URL != nil {
			monitor.URL = *m.URL
		}
		if m.Retries != nil {
			monitor.Retries = *m.Retries
		}
		if m.Enabled != nil {
			monitor.Enabled = *m.Enabled
		}
		if m.Checks != nil {
			monitor.Checks = m.Checks.toChecks()
		}
		request, err := requestSpecFromRaw(m)
		if err != nil {
			requestProblems = append(requestProblems, fmt.Errorf("monitors[%d].request: %w", i, err))
		}
		monitor.Request = request
		cfg.Monitors = append(cfg.Monitors, monitor)
	}
	if len(requestProblems) > 0 {
		return nil, errors.Join(requestProblems...)
	}

	notifications, err := applyNotificationDefaults(raw.Notifications)
	if err != nil {
		return nil, err
	}
	cfg.Notifications = notifications

	return cfg, nil
}

// Validate checks every field and returns all problems joined together.
func (c *Config) Validate() error {
	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}

	if c.Workers < 1 {
		add("workers must be at least 1")
	}
	if c.QueueSize < 1 {
		add("queue_size must be at least 1")
	}
	if strings.TrimSpace(c.StateFile) == "" {
		add("state_file must not be empty")
	}
	if c.FailureThreshold < 1 {
		add("failure_threshold must be at least 1")
	}
	if c.SuccessThreshold < 1 {
		add("success_threshold must be at least 1")
	}
	if c.RetentionDays < 1 {
		add("retention_days must be at least 1")
	}
	if len(c.Monitors) == 0 {
		add("monitors must contain at least one entry")
	}
	if c.Notifications != nil {
		if err := c.Notifications.Validate(); err != nil {
			add("notifications: %v", err)
		}
	}

	seen := make(map[string]int, len(c.Monitors))
	validator := target.NewValidator()
	for i, m := range c.Monitors {
		prefix := fmt.Sprintf("monitors[%d]", i)

		switch {
		case strings.TrimSpace(m.ID) == "":
			add("%s.id must not be empty", prefix)
		case len(m.ID) > 128:
			add("%s.id must be at most 128 characters", prefix)
		case !monitorIDPattern.MatchString(m.ID):
			add("%s.id %q may only contain letters, digits, '.', '_' and '-' and must start with a letter or digit", prefix, m.ID)
		}
		if first, ok := seen[m.ID]; ok && m.ID != "" {
			add("%s.id %q duplicates monitors[%d].id", prefix, m.ID, first)
		} else if m.ID != "" {
			seen[m.ID] = i
		}

		if err := validator.Validate(m.URL); err != nil {
			add("%s.url: %v", prefix, err)
		}
		if m.Interval <= 0 {
			add("%s.interval must be greater than zero", prefix)
		}
		if m.Timeout <= 0 {
			add("%s.timeout must be greater than zero", prefix)
		}
		if m.Retries < 0 {
			add("%s.retries must not be negative", prefix)
		}
		if err := m.Request.Validate(); err != nil {
			add("%s.request: %v", prefix, err)
		}
		if m.Request.MethodOrDefault() == http.MethodHead &&
			(m.Checks.BodyContains != "" || len(m.Checks.JSON) > 0) {
			add("%s.checks: response body assertions are not supported with method HEAD", prefix)
		}
		if err := validateChecks(m.Checks); err != nil {
			add("%s.checks: %v", prefix, err)
		}
	}

	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("config: invalid configuration: %w", errors.Join(problems...))
}

// validateChecks re-validates the assertion model so configurations built
// programmatically (not only decoded from YAML) cannot bypass the rules.
func validateChecks(checks probe.Checks) error {
	var problems []error

	if checks.ExpectedStatus != nil && len(checks.ExpectedStatus) == 0 {
		problems = append(problems, errors.New("expected_status must not be empty when set"))
	}
	seenStatuses := make(map[string]struct{}, len(checks.ExpectedStatus))
	for _, expectation := range checks.ExpectedStatus {
		switch {
		case expectation.Class > 0:
			if expectation.Code != 0 || expectation.Class > 5 {
				problems = append(problems, fmt.Errorf("invalid status expectation %q", expectation.String()))
				continue
			}
		case expectation.Code < 100 || expectation.Code > 599:
			problems = append(problems, fmt.Errorf("status code %d must be between 100 and 599", expectation.Code))
			continue
		}
		key := expectation.String()
		if _, ok := seenStatuses[key]; ok {
			problems = append(problems, fmt.Errorf("duplicate expected_status entry %q", key))
		}
		seenStatuses[key] = struct{}{}
	}

	if checks.BodyContains != "" && strings.TrimSpace(checks.BodyContains) == "" {
		problems = append(problems, errors.New("body_contains must not be empty"))
	}

	seenHeaders := make(map[string]struct{}, len(checks.Headers))
	for _, header := range checks.Headers {
		if err := validateHeaderName(header.Name); err != nil {
			problems = append(problems, err)
			continue
		}
		if strings.TrimSpace(header.Value) == "" {
			problems = append(problems, fmt.Errorf("header %q value must not be empty", header.Name))
		}
		key := strings.ToLower(header.Name)
		if _, ok := seenHeaders[key]; ok {
			problems = append(problems, fmt.Errorf("duplicate header %q (names are case-insensitive)", header.Name))
		}
		seenHeaders[key] = struct{}{}
	}

	if len(checks.JSON) > probe.MaxJSONAssertions {
		problems = append(problems, fmt.Errorf("json must contain at most %d assertions", probe.MaxJSONAssertions))
	}
	for i, assertion := range checks.JSON {
		if err := assertion.Validate(); err != nil {
			problems = append(problems, fmt.Errorf("json[%d]: %w", i, err))
		}
	}

	if len(problems) == 0 {
		return nil
	}
	return errors.Join(problems...)
}
