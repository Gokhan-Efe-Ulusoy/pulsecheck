package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	monitorapp "github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/app"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/factory"
)

// runMonitor implements the continuous monitoring subcommand. It is isolated
// from the batch flag set so existing CLI behavior is unchanged.
func runMonitor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("monitor", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", "pulsecheck.yaml", "path to the monitor YAML configuration")
	logLevel := fs.String("log-level", "info", "log level: debug, info, warn, error")
	validate := fs.Bool("validate", false, "validate the configuration and exit without scheduling")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: pulsecheck monitor [flags]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Continuously check the endpoints in a YAML configuration and")
		fmt.Fprintln(stderr, "persist results, state, and incidents in SQLite.")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Flags:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "pulsecheck monitor: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	level, err := parseLogLevel(*logLevel)
	if err != nil {
		fmt.Fprintf(stderr, "pulsecheck monitor: %v\n", err)
		return 2
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "pulsecheck monitor: %v\n", err)
		return 1
	}

	if *validate {
		enabled := 0
		for _, m := range cfg.Monitors {
			if m.Enabled {
				enabled++
			}
		}
		var notificationSummary string
		if cfg.Notifications != nil {
			built, err := factory.Build(cfg.Notifications)
			if err != nil {
				fmt.Fprintf(stderr, "pulsecheck monitor: %v\n", err)
				return 1
			}
			notificationSummary = fmt.Sprintf("notifications valid: %d channel(s), %d enabled\n",
				len(built.ConfiguredIDs), len(built.Channels))
		}
		fmt.Fprintf(stdout, "configuration valid: %d monitor(s), %d enabled, state file %s\n",
			len(cfg.Monitors), enabled, cfg.StateFile)
		fmt.Fprint(stdout, notificationSummary)
		return 0
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	done := make(chan struct{})
	defer close(done)
	go watchSignals(sigCh, cancel, os.Exit, done)

	if err := monitorapp.Run(ctx, cfg, monitorapp.Options{Logger: logger}); err != nil {
		if errors.Is(err, context.Canceled) {
			return 0
		}
		fmt.Fprintf(stderr, "pulsecheck monitor: %v\n", err)
		return 1
	}
	return 0
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("invalid log level %q (want debug, info, warn, or error)", raw)
	}
}
