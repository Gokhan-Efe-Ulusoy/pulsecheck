package config

import (
	"flag"
	"time"
)

type Config struct {
	InputFile  string
	Workers    int
	Timeout    time.Duration
	Retries    int
	Format     string
	OutputFile string
}

func ParseFlags() *Config {
	cfg := &Config{}

	flag.StringVar(&cfg.InputFile, "input", "", "Path to file containing URLs to check (required)")
	flag.IntVar(&cfg.Workers, "workers", 10, "Number of concurrent workers")
	flag.DurationVar(&cfg.Timeout, "timeout", 5*time.Second, "HTTP request timeout per attempt")
	flag.IntVar(&cfg.Retries, "retries", 1, "Number of retry attempts on failure")
	flag.StringVar(&cfg.Format, "format", "table", "Output format: table, json, csv")
	flag.StringVar(&cfg.OutputFile, "output", "stdout", "Output file path (stdout for terminal)")

	flag.Parse()

	return cfg
}

func (c *Config) Validate() error {
	if c.InputFile == "" {
		return ErrMissingInputFile
	}
	if c.Workers <= 0 {
		return ErrInvalidWorkers
	}
	if c.Timeout <= 0 {
		return ErrInvalidTimeout
	}
	if c.Retries < 0 {
		return ErrInvalidRetries
	}
	if c.Format != "table" && c.Format != "json" && c.Format != "csv" {
		return ErrInvalidFormat
	}
	return nil
}

var (
	ErrMissingInputFile = &ConfigError{"input file is required"}
	ErrInvalidWorkers   = &ConfigError{"workers must be positive"}
	ErrInvalidTimeout   = &ConfigError{"timeout must be positive"}
	ErrInvalidRetries   = &ConfigError{"retries cannot be negative"}
	ErrInvalidFormat    = &ConfigError{"format must be table, json, or csv"}
)

type ConfigError struct {
	msg string
}

func (e *ConfigError) Error() string {
	return e.msg
}
