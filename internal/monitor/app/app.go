// Package app wires the monitor configuration, SQLite store, scheduler,
// executor, probe adapter, and state machine into one runnable process.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/check"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/executor"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/notify/factory"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/scheduler"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/store"
)

const (
	pruneInterval = 24 * time.Hour
	writeTimeout  = 10 * time.Second
)

// Options carries optional dependencies. Zero values select production
// defaults.
type Options struct {
	Logger *slog.Logger
	Clock  scheduler.Clock
}

// Run opens the database, synchronises configuration, and schedules checks
// until ctx is canceled. It returns only after in-flight checks have been
// drained and their completed results persisted.
func Run(ctx context.Context, cfg *config.Config, opts Options) error {
	if cfg == nil {
		return errors.New("monitor: configuration is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	clock := opts.Clock
	if clock == nil {
		clock = scheduler.SystemClock()
	}

	var notificationChannels []string
	var notificationBuild *factory.Result
	if cfg.Notifications != nil {
		built, err := factory.Build(cfg.Notifications)
		if err != nil {
			return err
		}
		notificationBuild = built
		notificationChannels = make([]string, 0, len(built.Channels))
		for _, channel := range built.Channels {
			notificationChannels = append(notificationChannels, channel.ID())
		}
	}

	st, err := store.Open(ctx, cfg.StateFile)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := st.Close(); cerr != nil && !errors.Is(cerr, context.Canceled) {
			logger.Error("closing database", "error", cerr)
		}
	}()

	if err := st.Migrate(ctx); err != nil {
		return err
	}
	report, err := st.SyncConfig(ctx, cfg.Monitors, clock.Now())
	if err != nil {
		return err
	}
	logger.Info("configuration synchronised",
		"added", report.Added,
		"updated", report.Updated,
		"reset", report.Reset,
		"disabled", report.Disabled,
	)

	if notificationBuild != nil {
		reconcileCtx, cancelReconcile := context.WithTimeout(ctx, writeTimeout)
		reconciled, reconcileErr := st.ReconcileChannels(reconcileCtx, notificationBuild.ConfiguredIDs, clock.Now())
		cancelReconcile()
		if reconcileErr != nil {
			return reconcileErr
		}
		logger.Info("notification channels reconciled",
			"configured", len(notificationBuild.ConfiguredIDs),
			"enabled", len(notificationBuild.Channels),
			"failed", reconciled,
		)
	}

	if results, events, err := pruneOnce(ctx, st, cfg.RetentionDays, clock.Now(), notificationBuild != nil); err != nil {
		// Retention is maintenance, not a prerequisite for monitoring. A
		// failed cleanup is logged and monitoring continues; the DELETE is a
		// single atomic statement, so a failure cannot leave partial deletions.
		logger.Error("startup retention pruning failed", "error", err)
	} else {
		logger.Info("pruned old check results", "deleted", results)
		if notificationBuild != nil {
			logger.Info("pruned old notifications", "deleted", events)
		}
	}

	pruneCtx, stopPrune := context.WithCancel(ctx)
	var pruneWG sync.WaitGroup
	pruneWG.Add(1)
	go func() {
		defer pruneWG.Done()
		pruneLoop(pruneCtx, st, cfg.RetentionDays, clock, logger, notificationBuild != nil)
	}()
	defer func() {
		stopPrune()
		pruneWG.Wait()
	}()

	snapshots, err := loadSnapshots(ctx, st, cfg)
	if err != nil {
		return err
	}

	checker := check.New(clock)
	defer checker.Close()

	runner, err := executor.New(ctx, cfg.Workers, cfg.QueueSize, checker.Check)
	if err != nil {
		return err
	}
	defer runner.Stop()

	handle := func(result exec.Result) error {
		return applyOutcome(ctx, st, cfg, snapshots, result, clock.Now(), logger, notificationChannels)
	}

	logger.Info("monitor starting",
		"monitors", len(snapshots),
		"workers", cfg.Workers,
		"queue_size", cfg.QueueSize,
		"state_file", cfg.StateFile,
	)

	if notificationBuild != nil {
		dispatch := cfg.Notifications.Dispatch
		dispatcher, err := notify.New(st, notify.Options{
			EnabledChannels: notificationBuild.Channels,
			BatchSize:       dispatch.BatchSize,
			Concurrency:     dispatch.Concurrency,
			PollInterval:    dispatch.PollInterval,
			RequestTimeout:  dispatch.RequestTimeout,
			ShutdownTimeout: dispatch.ShutdownTimeout,
			MaxAttempts:     dispatch.MaxAttempts,
			BaseRetryDelay:  dispatch.BaseRetryDelay,
			MaxRetryDelay:   dispatch.MaxRetryDelay,
			Jitter:          &dispatch.Jitter,
			Logger:          logger,
			Now:             clock.Now,
		})
		if err != nil {
			return err
		}
		// Keep the dispatcher running while the scheduler drains its final
		// checks, then stop it before the database is closed.
		dispatchCtx, cancelDispatch := context.WithCancel(context.WithoutCancel(ctx))
		notifyDone := make(chan error, 1)
		go func() { notifyDone <- dispatcher.Run(dispatchCtx) }()
		defer func() {
			cancelDispatch()
			if err := <-notifyDone; err != nil {
				logger.Error("notification dispatcher stopped with error", "error", err)
			}
		}()
	}

	sched := scheduler.New(cfg.Monitors, clock)
	err = sched.Run(ctx, runner, handle)
	if err != nil {
		logger.Error("monitor stopped with error", "error", err)
		return err
	}
	logger.Info("monitor stopped")
	return nil
}

func loadSnapshots(ctx context.Context, st *store.Store, cfg *config.Config) (map[string]state.Snapshot, error) {
	monitors, err := st.LoadMonitors(ctx)
	if err != nil {
		return nil, err
	}

	byID := make(map[string]store.MonitorState, len(monitors))
	for _, m := range monitors {
		byID[m.ID] = m
	}

	snapshots := make(map[string]state.Snapshot, len(cfg.Monitors))
	for _, m := range cfg.Monitors {
		if !m.Enabled {
			continue
		}
		snapshots[m.ID] = byID[m.ID].Snapshot()
	}
	return snapshots, nil
}

func applyOutcome(
	ctx context.Context,
	st *store.Store,
	cfg *config.Config,
	snapshots map[string]state.Snapshot,
	result exec.Result,
	now time.Time,
	logger *slog.Logger,
	notificationChannelIDs []string,
) error {
	if result.Canceled {
		return nil
	}

	current, ok := snapshots[result.MonitorID]
	if !ok {
		return fmt.Errorf("monitor: result for unknown monitor %q", result.MonitorID)
	}

	next, event := state.Apply(current, result.Status.OK(), cfg.FailureThreshold, cfg.SuccessThreshold)
	snapshots[result.MonitorID] = next

	cause := ""
	if event == state.EventIncidentOpened {
		cause = result.Error
		if cause == "" {
			cause = fmt.Sprintf("%s (HTTP %d)", result.Status, result.HTTPStatusCode)
		}
	}

	var notification *store.Notification
	if (event == state.EventIncidentOpened || event == state.EventIncidentResolved) &&
		len(notificationChannelIDs) > 0 {
		previous := current.Status
		notificationType := store.NotificationIncidentOpened
		summary := cause
		if event == state.EventIncidentResolved {
			notificationType = store.NotificationIncidentResolved
			previous = state.Down
			summary = ""
		} else if previous != state.Up {
			// The v1 payload contract models incident.opened as an UP to
			// DOWN transition. A first check that fails immediately moves a
			// monitor from UNKNOWN to DOWN; normalize that transition for
			// the event because the endpoint was not known to be down.
			previous = state.Up
		}
		notification = &store.Notification{
			Type:           notificationType,
			MonitorName:    monitorDisplayName(cfg, result.MonitorID),
			PreviousStatus: previous,
			CurrentStatus:  next.Status,
			Summary:        summary,
			ChannelIDs:     append([]string(nil), notificationChannelIDs...),
		}
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()

	if err := st.ApplyOutcome(writeCtx, store.Outcome{
		Result:       result,
		Snapshot:     next,
		Incident:     event,
		Cause:        cause,
		Now:          now,
		Notification: notification,
	}); err != nil {
		return err
	}

	switch event {
	case state.EventIncidentOpened:
		logger.Warn("incident opened",
			"monitor", result.MonitorID,
			"status", result.Status,
			"cause", cause,
		)
	case state.EventIncidentResolved:
		logger.Info("incident resolved", "monitor", result.MonitorID)
	}
	logger.Debug("check completed",
		"monitor", result.MonitorID,
		"status", result.Status,
		"http_status", result.HTTPStatusCode,
		"attempts", result.Attempts,
		"latency_ms", result.Latency.Milliseconds(),
		"duration_ms", result.Duration.Milliseconds(),
	)
	return nil
}

func monitorDisplayName(cfg *config.Config, monitorID string) string {
	for _, m := range cfg.Monitors {
		if m.ID == monitorID {
			return m.Name
		}
	}
	return monitorID
}

func pruneOnce(ctx context.Context, st *store.Store, retentionDays int, now time.Time, notifications bool) (int64, int64, error) {
	cutoff := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
	results, resultsErr := st.PruneResults(ctx, cutoff)
	var events int64
	var eventsErr error
	if notifications {
		events, eventsErr = st.PruneNotifications(ctx, cutoff)
	}
	if resultsErr != nil || eventsErr != nil {
		return results, events, errors.Join(resultsErr, eventsErr)
	}
	return results, events, nil
}

func pruneLoop(ctx context.Context, st *store.Store, retentionDays int, clock scheduler.Clock, logger *slog.Logger, notifications bool) {
	for {
		timer := clock.NewTimer(pruneInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
			results, events, err := pruneOnce(ctx, st, retentionDays, clock.Now(), notifications)
			if err != nil {
				logger.Error("retention pruning failed", "error", err)
				continue
			}
			logger.Info("pruned old check results", "deleted", results)
			if notifications {
				logger.Info("pruned old notifications", "deleted", events)
			}
		}
	}
}
