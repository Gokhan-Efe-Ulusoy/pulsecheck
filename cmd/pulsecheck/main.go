package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/gokhan/pulsecheck/internal/app"
	"github.com/gokhan/pulsecheck/internal/config"
)

func main() {
	cfg := config.ParseFlags()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := app.Run(ctx, cfg); err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}
