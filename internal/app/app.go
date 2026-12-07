package app

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/report"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/runner"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/stats"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/target"
)

// Run executes one monitoring run.
//
// If ctx is cancelled before the run finishes, Run still writes a report for
// the jobs that completed and then returns the context error so the caller can
// distinguish an interrupted run from a complete one.
func Run(ctx context.Context, cfg *config.Config) (err error) {
	if err := cfg.Validate(); err != nil {
		return err
	}

	file, err := os.Open(cfg.InputFile)
	if err != nil {
		return fmt.Errorf("failed to open input file: %w", err)
	}
	defer func() {
		if cerr := file.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("failed to close input file: %w", cerr)
		}
	}()

	loader := target.NewLoader()
	urls, err := loader.LoadFromFile(file)
	if err != nil {
		return fmt.Errorf("failed to load targets: %w", err)
	}

	pool := runner.NewPool(ctx, cfg.Workers, cfg.Timeout)
	pool.Start()

	for _, url := range urls {
		if serr := pool.Submit(url, cfg.Retries); serr != nil {
			// The context was cancelled (e.g. Ctrl+C) or the pool closed.
			// Stop submitting; Shutdown returns whatever completed.
			break
		}
	}

	results := pool.Shutdown()
	// Capture the cancellation state after shutdown so a report is still
	// produced, but the caller learns that the run was interrupted.
	cancelErr := ctx.Err()

	summary := stats.CalculateSummary(results)

	var output io.Writer = os.Stdout
	if cfg.OutputFile != "stdout" {
		f, ferr := os.Create(cfg.OutputFile)
		if ferr != nil {
			return fmt.Errorf("failed to create output file: %w", ferr)
		}
		defer func() {
			if cerr := f.Close(); cerr != nil && err == nil {
				err = fmt.Errorf("failed to close output file: %w", cerr)
			}
		}()
		output = f
	}

	switch cfg.Format {
	case "table":
		if werr := report.WriteTable(output, summary, results); werr != nil {
			return fmt.Errorf("failed to write table: %w", werr)
		}
	case "json":
		if werr := report.WriteJSON(output, summary, results); werr != nil {
			return fmt.Errorf("failed to write JSON: %w", werr)
		}
	case "csv":
		if werr := report.WriteCSV(output, summary, results); werr != nil {
			return fmt.Errorf("failed to write CSV: %w", werr)
		}
	}

	if cancelErr != nil {
		return cancelErr
	}
	return nil
}
