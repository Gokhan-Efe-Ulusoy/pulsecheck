package app

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/gokhan/pulsecheck/internal/config"
	"github.com/gokhan/pulsecheck/internal/probe"
	"github.com/gokhan/pulsecheck/internal/report"
	"github.com/gokhan/pulsecheck/internal/runner"
	"github.com/gokhan/pulsecheck/internal/stats"
	"github.com/gokhan/pulsecheck/internal/target"
)

func Run(ctx context.Context, cfg *config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}

	file, err := os.Open(cfg.InputFile)
	if err != nil {
		return fmt.Errorf("failed to open input file: %w", err)
	}
	defer file.Close()

	loader := target.NewLoader()
	urls, err := loader.LoadFromFile(file)
	if err != nil {
		return fmt.Errorf("failed to load targets: %w", err)
	}

	pool := runner.NewPool(cfg.Workers, cfg.Timeout, cfg.Retries)
	pool.Start()

	for _, url := range urls {
		pool.Submit(url, cfg.Retries)
	}

	pool.Shutdown()

	var results []*probe.Result
	for result := range pool.Results() {
		results = append(results, result)
	}

	summary := stats.CalculateSummary(results)

	var output io.Writer = os.Stdout
	if cfg.OutputFile != "stdout" {
		f, err := os.Create(cfg.OutputFile)
		if err != nil {
			return fmt.Errorf("failed to create output file: %w", err)
		}
		defer f.Close()
		output = f
	}

	switch cfg.Format {
	case "table":
		report.WriteTable(output, summary, results)
	case "json":
		if err := report.WriteJSON(output, summary, results); err != nil {
			return fmt.Errorf("failed to write JSON: %w", err)
		}
	case "csv":
		if err := report.WriteCSV(output, summary, results); err != nil {
			return fmt.Errorf("failed to write CSV: %w", err)
		}
	}

	return nil
}
