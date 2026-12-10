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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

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
	Workers          *int         `yaml:"workers"`
	QueueSize        *int         `yaml:"queue_size"`
	StateFile        *string      `yaml:"state_file"`
	FailureThreshold *int         `yaml:"failure_threshold"`
	SuccessThreshold *int         `yaml:"success_threshold"`
	RetentionDays    *int         `yaml:"retention_days"`
	Monitors         []rawMonitor `yaml:"monitors"`
}

type rawMonitor struct {
	ID       *string  `yaml:"id"`
	Name     *string  `yaml:"name"`
	URL      *string  `yaml:"url"`
	Interval Duration `yaml:"interval"`
	Timeout  Duration `yaml:"timeout"`
	Retries  *int     `yaml:"retries"`
	Enabled  *bool    `yaml:"enabled"`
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

	cfg := applyDefaults(&raw)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func applyDefaults(raw *rawConfig) *Config {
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
	for _, m := range raw.Monitors {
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
		cfg.Monitors = append(cfg.Monitors, monitor)
	}
	return cfg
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
	}

	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("config: invalid configuration: %w", errors.Join(problems...))
}
