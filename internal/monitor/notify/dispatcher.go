package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/store"
)

// Dispatcher defaults. They are intentionally conservative: a failed channel
// is retried for roughly an hour before the delivery becomes terminal.
const (
	DefaultBatchSize       = 20
	DefaultConcurrency     = 4
	DefaultPollInterval    = 5 * time.Second
	DefaultRequestTimeout  = 10 * time.Second
	DefaultShutdownTimeout = 15 * time.Second
	DefaultMaxAttempts     = 8
	DefaultBaseRetryDelay  = 30 * time.Second
	DefaultMaxRetryDelay   = time.Hour
	DefaultJitter          = 0.2
	leaseGrace             = 30 * time.Second
	minRenewInterval       = time.Second
	storeWriteTimeout      = 10 * time.Second
	unknownChannelReason   = "channel is not configured"
	invalidPayloadReason   = "invalid notification payload"
	invalidPayloadAttempts = 1
)

// Store is the outbox surface the dispatcher needs. The concrete store
// implements it; tests can provide an in-memory implementation.
type Store interface {
	ClaimDeliveries(ctx context.Context, now time.Time, limit int, lease time.Duration, enabledChannelIDs []string) ([]store.ClaimedDelivery, error)
	RenewLease(ctx context.Context, eventID int64, channelID, owner string, newExpiry, now time.Time) (bool, error)
	MarkDelivered(ctx context.Context, eventID int64, channelID, owner string, at time.Time) (bool, error)
	RescheduleDelivery(ctx context.Context, eventID int64, channelID, owner string, attempt int, next, now time.Time, reason string) (bool, error)
	FailDelivery(ctx context.Context, eventID int64, channelID, owner string, attempt int, now time.Time, reason string) (bool, error)
}

// claimReleaser is the optional store extension used to return an unstarted
// claim to the pending queue immediately. The concrete store implements it; a
// Store that does not leaves the row to recover when its lease expires.
type claimReleaser interface {
	ReleaseDelivery(ctx context.Context, eventID int64, channelID, owner string, now time.Time) (bool, error)
}

// Channel is one configured notification destination. Send must honour ctx and
// must wrap terminal failures with Permanent. Errors are assumed retryable.
// Adapters must redact credentials, endpoint URLs, response bodies, and headers
// from returned errors: the dispatcher stores the reason and writes it to logs.
type Channel interface {
	ID() string
	Send(ctx context.Context, event Event) error
}

// Options configures a Dispatcher. Zero values select the documented
// defaults. EnabledChannels must contain only channels that are enabled in the
// current configuration; disabled channels are omitted so their pending
// deliveries stay preserved in the outbox. Channels are fixed for the lifetime
// of the dispatcher because the monitor configuration has no hot reload.
type Options struct {
	EnabledChannels []Channel
	BatchSize       int
	Concurrency     int
	PollInterval    time.Duration
	RequestTimeout  time.Duration
	// ShutdownTimeout bounds how long Run waits for in-flight deliveries after
	// its context is canceled. Zero selects DefaultShutdownTimeout.
	ShutdownTimeout time.Duration
	MaxAttempts     int
	BaseRetryDelay  time.Duration
	MaxRetryDelay   time.Duration
	// Jitter is the fraction of the exponential retry delay that may be
	// randomized, in [0, 1]. Nil selects DefaultJitter; a pointer to zero
	// disables jitter for deterministic backoff.
	Jitter *float64
	// Rand returns a sample in [0, 1] used for jitter. It defaults to
	// math/rand/v2.Float64 and is injectable for deterministic tests.
	Rand   func() float64
	Logger *slog.Logger
	// Now is injectable for deterministic tests. It defaults to time.Now.
	Now func() time.Time
}

type settings struct {
	batchSize       int
	concurrency     int
	pollInterval    time.Duration
	requestTimeout  time.Duration
	shutdownTimeout time.Duration
	maxAttempts     int
	baseRetryDelay  time.Duration
	maxRetryDelay   time.Duration
	jitter          float64
}

func (o Options) withDefaults() Options {
	if o.BatchSize == 0 {
		o.BatchSize = DefaultBatchSize
	}
	if o.Concurrency == 0 {
		o.Concurrency = DefaultConcurrency
	}
	if o.PollInterval == 0 {
		o.PollInterval = DefaultPollInterval
	}
	if o.RequestTimeout == 0 {
		o.RequestTimeout = DefaultRequestTimeout
	}
	if o.ShutdownTimeout == 0 {
		o.ShutdownTimeout = DefaultShutdownTimeout
	}
	if o.MaxAttempts == 0 {
		o.MaxAttempts = DefaultMaxAttempts
	}
	if o.BaseRetryDelay == 0 {
		o.BaseRetryDelay = DefaultBaseRetryDelay
	}
	if o.MaxRetryDelay == 0 {
		o.MaxRetryDelay = DefaultMaxRetryDelay
	}
	if o.Jitter == nil {
		jitter := DefaultJitter
		o.Jitter = &jitter
	}
	if o.Rand == nil {
		o.Rand = rand.Float64
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

func (o Options) validate() error {
	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}
	if o.BatchSize < 0 {
		add("batch size must not be negative")
	}
	if o.Concurrency < 0 {
		add("concurrency must not be negative")
	}
	if o.PollInterval < 0 {
		add("poll interval must not be negative")
	}
	if o.RequestTimeout < 0 {
		add("request timeout must not be negative")
	}
	if o.ShutdownTimeout < 0 {
		add("shutdown timeout must not be negative")
	}
	if o.MaxAttempts < 0 {
		add("max attempts must not be negative")
	}
	if o.BaseRetryDelay < 0 {
		add("base retry delay must not be negative")
	}
	if o.MaxRetryDelay < 0 {
		add("max retry delay must not be negative")
	}
	if o.MaxRetryDelay < o.BaseRetryDelay {
		add("max retry delay must not be shorter than the base retry delay")
	}
	if o.Jitter != nil {
		j := *o.Jitter
		if math.IsNaN(j) || math.IsInf(j, 0) {
			add("jitter must be a finite number")
		} else if j < 0 || j > 1 {
			add("jitter must be between 0 and 1")
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("notify: invalid dispatcher options: %w", errors.Join(problems...))
}

// Dispatcher claims due deliveries, sends them outside any database
// transaction, and records the result with an ownership check.
type Dispatcher struct {
	store    Store
	settings settings
	rand     func() float64
	logger   *slog.Logger
	now      func() time.Time
	channels map[string]Channel
	enabled  []string
	lease    time.Duration
	// renewEvery is derived from the request timeout. Tests may shorten it.
	renewEvery time.Duration
}

// New validates dependencies and fixed channel configuration.
func New(st Store, opts Options) (*Dispatcher, error) {
	if st == nil {
		return nil, errors.New("notify: store is required")
	}
	opts = opts.withDefaults()
	if err := opts.validate(); err != nil {
		return nil, err
	}

	channels := make(map[string]Channel, len(opts.EnabledChannels))
	enabled := make([]string, 0, len(opts.EnabledChannels))
	for i, channel := range opts.EnabledChannels {
		if channel == nil {
			return nil, fmt.Errorf("notify: channels[%d] is nil", i)
		}
		id := channel.ID()
		if id == "" || id != strings.TrimSpace(id) {
			return nil, fmt.Errorf("notify: channels[%d] has an empty or whitespace-padded ID", i)
		}
		if _, ok := channels[id]; ok {
			return nil, fmt.Errorf("notify: duplicate channel ID %q", id)
		}
		channels[id] = channel
		enabled = append(enabled, id)
	}

	return &Dispatcher{
		store: st,
		settings: settings{
			batchSize:       opts.BatchSize,
			concurrency:     opts.Concurrency,
			pollInterval:    opts.PollInterval,
			requestTimeout:  opts.RequestTimeout,
			shutdownTimeout: opts.ShutdownTimeout,
			maxAttempts:     opts.MaxAttempts,
			baseRetryDelay:  opts.BaseRetryDelay,
			maxRetryDelay:   opts.MaxRetryDelay,
			jitter:          *opts.Jitter,
		},
		rand:       opts.Rand,
		logger:     opts.Logger,
		now:        opts.Now,
		channels:   channels,
		enabled:    enabled,
		lease:      leaseDuration(opts.RequestTimeout),
		renewEvery: renewInterval(opts.RequestTimeout),
	}, nil
}

// Run polls the outbox until ctx is canceled. A failed poll is logged and
// retried; delivery failures never stop the loop. When ctx is canceled, Run
// stops claiming and waits for the current batch for at most ShutdownTimeout;
// if that timeout expires, in-flight sends are canceled and recorded for retry.
// It returns after the current batch has drained or the shutdown timeout has
// elapsed.
func (d *Dispatcher) Run(ctx context.Context) error {
	if ctx == nil {
		return errors.New("notify: context is required")
	}
	if len(d.enabled) == 0 {
		<-ctx.Done()
		return nil
	}

	// Sends are detached from the run context so a graceful shutdown can wait
	// for the current attempt, but a shutdown timeout still cancels them.
	sendParent, cancelSends := context.WithCancel(context.Background())
	defer cancelSends()
	shutdownDone := make(chan struct{})
	defer close(shutdownDone)
	go func() {
		select {
		case <-ctx.Done():
			timer := time.NewTimer(d.settings.shutdownTimeout)
			defer timer.Stop()
			select {
			case <-timer.C:
				cancelSends()
			case <-shutdownDone:
			}
		case <-shutdownDone:
		}
	}()

	for {
		if ctx.Err() != nil {
			return nil
		}
		processed, err := d.runOnce(ctx, sendParent)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			d.logger.Error("notification dispatch failed", "error", err)
		}
		if processed >= d.settings.batchSize {
			// There may be more due rows; do not wait for the poll interval.
			continue
		}
		timer := time.NewTimer(d.settings.pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// RunOnce claims one batch and delivers it. Sends run concurrently up to the
// configured limit, but RunOnce waits for every send and completion before it
// returns. No database transaction or connection is held during a send.
func (d *Dispatcher) RunOnce(ctx context.Context) (int, error) {
	if ctx == nil {
		return 0, errors.New("notify: context is required")
	}
	return d.runOnce(ctx, ctx)
}

func (d *Dispatcher) runOnce(ctx, sendParent context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(d.enabled) == 0 {
		return 0, nil
	}

	claimed, err := d.store.ClaimDeliveries(
		ctx, d.now(), d.settings.batchSize, d.lease, d.enabled,
	)
	if err != nil {
		return 0, fmt.Errorf("notify: claim deliveries: %w", err)
	}
	if len(claimed) == 0 {
		return 0, nil
	}

	d.process(ctx, sendParent, claimed)
	return len(claimed), nil
}

func (d *Dispatcher) process(ctx, sendParent context.Context, claimed []store.ClaimedDelivery) {
	sem := make(chan struct{}, d.settings.concurrency)
	var wg sync.WaitGroup
	stoppedAt := len(claimed)

dispatch:
	for i, claimed := range claimed {
		// Do not start another delivery once sends have been canceled for
		// shutdown (or a RunOnce caller canceled its context). Checking again
		// after acquiring a slot closes the race with a send that just
		// released its slot while cancellation was in progress.
		select {
		case sem <- struct{}{}:
		case <-sendParent.Done():
			stoppedAt = i
			break dispatch
		}
		if sendParent.Err() != nil {
			<-sem
			stoppedAt = i
			break
		}

		wg.Add(1)
		go func(delivery store.ClaimedDelivery) {
			defer wg.Done()
			defer func() { <-sem }()
			d.deliver(ctx, sendParent, delivery)
		}(claimed)
	}

	if stoppedAt < len(claimed) {
		// These deliveries were claimed but never handed to a send. Release
		// their leases so they stay PENDING with unchanged attempts and are
		// immediately claimable by a later dispatcher run.
		d.releaseClaims(ctx, claimed[stoppedAt:])
	}
	wg.Wait()
}

func (d *Dispatcher) releaseClaims(ctx context.Context, deliveries []store.ClaimedDelivery) {
	releaser, ok := d.store.(claimReleaser)
	if !ok {
		d.logger.Warn("notification store cannot release unstarted claims; relying on lease expiry",
			"deliveries", len(deliveries),
		)
		return
	}
	writeCtx, cancel := d.writeContext(ctx)
	defer cancel()

	now := d.now()
	for _, delivery := range deliveries {
		ok, err := releaser.ReleaseDelivery(
			writeCtx, delivery.EventID, delivery.ChannelID, delivery.Owner, now,
		)
		switch {
		case err != nil:
			d.logger.Error("releasing unstarted notification claim failed",
				"channel", delivery.ChannelID,
				"event_id", delivery.EventID,
				"error", err,
			)
		case !ok:
			d.logger.Warn("notification claim release was stale",
				"channel", delivery.ChannelID,
				"event_id", delivery.EventID,
			)
		}
	}
}

func (d *Dispatcher) deliver(ctx, sendParent context.Context, delivery store.ClaimedDelivery) {
	channel, ok := d.channels[delivery.ChannelID]
	if !ok {
		// Claim filtering should make this impossible, but a channel removed
		// between claim and send must not leave the row retrying forever.
		d.fail(ctx, delivery, maxInt(delivery.Attempts+1, invalidPayloadAttempts), unknownChannelReason)
		return
	}

	event, err := DecodeEvent(delivery.Payload)
	if err != nil {
		d.fail(ctx, delivery, maxInt(delivery.Attempts+1, invalidPayloadAttempts),
			invalidPayloadReason+": "+err.Error())
		return
	}
	if err := matchDelivery(event, delivery); err != nil {
		d.fail(ctx, delivery, maxInt(delivery.Attempts+1, invalidPayloadAttempts),
			invalidPayloadReason+": "+err.Error())
		return
	}

	sendErr, leaseLost := d.send(ctx, sendParent, channel, delivery, event)
	if leaseLost {
		return
	}
	if sendErr == nil {
		d.delivered(ctx, delivery)
		return
	}
	d.retryOrFail(ctx, delivery, sendErr)
}

// send applies the per-attempt timeout and keeps the lease alive while the
// channel is working. The send context is derived from sendParent rather than
// the run context so a graceful shutdown waits for the current attempt, while
// Run can still cancel it when the shutdown timeout expires. The process exit
// path relies on lease expiry for crash recovery.
func (d *Dispatcher) send(
	ctx, sendParent context.Context,
	channel Channel,
	delivery store.ClaimedDelivery,
	event Event,
) (error, bool) {
	sendCtx, cancelSend := context.WithTimeout(sendParent, d.settings.requestTimeout)
	defer cancelSend()

	var leaseLost atomic.Bool
	stop := make(chan struct{})
	var renewWG sync.WaitGroup
	renewWG.Add(1)
	go func() {
		defer renewWG.Done()
		d.renewLoop(sendCtx, delivery, stop, &leaseLost, cancelSend)
	}()

	sendErr := channel.Send(sendCtx, event)
	close(stop)
	renewWG.Wait()

	if leaseLost.Load() {
		d.logger.Warn("notification lease lost; dropping completion",
			"channel", delivery.ChannelID,
			"event_id", delivery.EventID,
		)
		return nil, true
	}
	return sendErr, false
}

func (d *Dispatcher) renewLoop(
	ctx context.Context,
	delivery store.ClaimedDelivery,
	stop <-chan struct{},
	leaseLost *atomic.Bool,
	cancelSend context.CancelFunc,
) {
	interval := d.renewEvery
	if interval <= 0 {
		interval = renewInterval(d.settings.requestTimeout)
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-timer.C:
			now := d.now()
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeWriteTimeout)
			ok, err := d.store.RenewLease(
				writeCtx, delivery.EventID, delivery.ChannelID, delivery.Owner,
				now.Add(d.lease), now,
			)
			cancel()
			switch {
			case err != nil:
				// A transient renewal failure is not fatal: the lease still has
				// time and the next tick retries. Completion remains
				// ownership-checked.
				d.logger.Warn("notification lease renewal failed",
					"channel", delivery.ChannelID,
					"event_id", delivery.EventID,
					"error", err,
				)
			case !ok:
				leaseLost.Store(true)
				cancelSend()
				return
			}
			timer.Reset(interval)
		}
	}
}

func (d *Dispatcher) delivered(ctx context.Context, delivery store.ClaimedDelivery) {
	writeCtx, cancel := d.writeContext(ctx)
	defer cancel()

	ok, err := d.store.MarkDelivered(writeCtx, delivery.EventID, delivery.ChannelID, delivery.Owner, d.now())
	if err != nil {
		d.logger.Error("recording notification delivery failed",
			"channel", delivery.ChannelID,
			"event_id", delivery.EventID,
			"error", err,
		)
		return
	}
	if !ok {
		d.logger.Warn("notification delivery completion was stale",
			"channel", delivery.ChannelID,
			"event_id", delivery.EventID,
		)
		return
	}
	d.logger.Debug("notification delivered",
		"channel", delivery.ChannelID,
		"event_id", delivery.EventID,
		"monitor", delivery.MonitorID,
	)
}

func (d *Dispatcher) retryOrFail(ctx context.Context, delivery store.ClaimedDelivery, sendErr error) {
	attempt := maxInt(delivery.Attempts+1, 1)
	permanent, retryAfter := classifyDeliveryError(sendErr)
	terminal := permanent || attempt >= d.settings.maxAttempts

	now := d.now()
	writeCtx, cancel := d.writeContext(ctx)
	defer cancel()

	if terminal {
		ok, err := d.store.FailDelivery(
			writeCtx, delivery.EventID, delivery.ChannelID, delivery.Owner,
			attempt, now, sendErr.Error(),
		)
		d.logCompletion("notification delivery failed terminally", delivery, attempt, ok, err)
		return
	}

	next := now.Add(d.retryDelay(attempt, retryAfter))
	ok, err := d.store.RescheduleDelivery(
		writeCtx, delivery.EventID, delivery.ChannelID, delivery.Owner,
		attempt, next, now, sendErr.Error(),
	)
	d.logCompletion("notification delivery rescheduled", delivery, attempt, ok, err)
}

func (d *Dispatcher) fail(ctx context.Context, delivery store.ClaimedDelivery, attempt int, reason string) {
	writeCtx, cancel := d.writeContext(ctx)
	defer cancel()

	ok, err := d.store.FailDelivery(
		writeCtx, delivery.EventID, delivery.ChannelID, delivery.Owner,
		attempt, d.now(), reason,
	)
	d.logCompletion("notification delivery failed terminally", delivery, attempt, ok, err)
}

func (d *Dispatcher) logCompletion(message string, delivery store.ClaimedDelivery, attempt int, ok bool, err error) {
	switch {
	case err != nil:
		d.logger.Error(message,
			"channel", delivery.ChannelID,
			"event_id", delivery.EventID,
			"attempt", attempt,
			"error", err,
		)
	case !ok:
		d.logger.Warn("notification delivery update was stale",
			"channel", delivery.ChannelID,
			"event_id", delivery.EventID,
			"attempt", attempt,
		)
	default:
		d.logger.Info(message,
			"channel", delivery.ChannelID,
			"event_id", delivery.EventID,
			"monitor", delivery.MonitorID,
			"attempt", attempt,
		)
	}
}

func (d *Dispatcher) writeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), storeWriteTimeout)
}

// retryDelay computes capped exponential backoff with optional jitter. The
// jitter factor is symmetric around the base delay: it ranges from
// (1 - jitter) to (1 + jitter) of the base. A server Retry-After hint can
// lengthen but never shorten the wait, and the result is always capped at
// MaxRetryDelay. Jitter 0 is deterministic.
func (d *Dispatcher) retryDelay(attempt int, retryAfter time.Duration) time.Duration {
	delay := d.settings.baseRetryDelay
	for i := 1; i < attempt; i++ {
		if delay >= d.settings.maxRetryDelay {
			break
		}
		if delay > d.settings.maxRetryDelay/2 {
			delay = d.settings.maxRetryDelay
			break
		}
		delay *= 2
	}
	if delay > d.settings.maxRetryDelay {
		delay = d.settings.maxRetryDelay
	}
	if jitter := d.settings.jitter; jitter > 0 && d.rand != nil && delay > 0 {
		sample := d.rand()
		switch {
		case math.IsNaN(sample) || sample < 0:
			sample = 0
		case sample > 1:
			sample = 1
		}
		factor := 1 - jitter + 2*jitter*sample
		scaled := float64(delay) * factor
		switch {
		case scaled <= 0:
			delay = 0
		case scaled >= float64(d.settings.maxRetryDelay):
			delay = d.settings.maxRetryDelay
		default:
			delay = time.Duration(scaled)
		}
	}
	if retryAfter > delay {
		delay = retryAfter
	}
	if delay > d.settings.maxRetryDelay {
		delay = d.settings.maxRetryDelay
	}
	if delay < 0 {
		delay = 0
	}
	return delay
}

func matchDelivery(event Event, delivery store.ClaimedDelivery) error {
	switch {
	case event.Type != EventType(delivery.EventType):
		return errors.New("event type does not match the delivery")
	case event.Monitor.ID != delivery.MonitorID:
		return errors.New("monitor does not match the delivery")
	case event.Incident.ID != delivery.IncidentID:
		return errors.New("incident does not match the delivery")
	case !event.OccurredAt.Equal(delivery.OccurredAt.UTC()):
		return errors.New("occurred_at does not match the delivery")
	default:
		return nil
	}
}

// leaseDuration is the approved formula: request timeout plus a 30 second
// grace period for delayed completion writes.
func leaseDuration(requestTimeout time.Duration) time.Duration {
	return requestTimeout + leaseGrace
}

// renewInterval renews at half the request timeout, but never more often than
// once per second.
func renewInterval(requestTimeout time.Duration) time.Duration {
	interval := requestTimeout / 2
	if interval < minRenewInterval {
		interval = minRenewInterval
	}
	return interval
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
