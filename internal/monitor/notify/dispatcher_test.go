package notify

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/store"
)

var fixedNow = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func jitterPtr(value float64) *float64 { return &value }

type claimArgs struct {
	Now      time.Time
	Limit    int
	Lease    time.Duration
	Channels []string
}

type completion struct {
	EventID   int64
	ChannelID string
	Owner     string
	Attempt   int
	At        time.Time
	Next      time.Time
	Reason    string
}

type renewal struct {
	EventID   int64
	ChannelID string
	Owner     string
	Expiry    time.Time
	Now       time.Time
}

type fakeStore struct {
	mu sync.Mutex

	claimFn   func(claimArgs) ([]store.ClaimedDelivery, error)
	renewFn   func(renewal) (bool, error)
	releaseFn func(completion) (bool, error)
	markFn    func(completion) (bool, error)
	resched   func(completion) (bool, error)
	failFn    func(completion) (bool, error)

	claims      []claimArgs
	renewals    []renewal
	released    []completion
	delivered   []completion
	rescheduled []completion
	failed      []completion
}

func (f *fakeStore) ClaimDeliveries(
	_ context.Context,
	now time.Time,
	limit int,
	lease time.Duration,
	channels []string,
) ([]store.ClaimedDelivery, error) {
	args := claimArgs{Now: now, Limit: limit, Lease: lease, Channels: append([]string(nil), channels...)}
	f.mu.Lock()
	f.claims = append(f.claims, args)
	fn := f.claimFn
	f.mu.Unlock()
	if fn != nil {
		return fn(args)
	}
	return nil, nil
}

func (f *fakeStore) RenewLease(
	_ context.Context,
	eventID int64,
	channelID, owner string,
	newExpiry, now time.Time,
) (bool, error) {
	call := renewal{EventID: eventID, ChannelID: channelID, Owner: owner, Expiry: newExpiry, Now: now}
	f.mu.Lock()
	f.renewals = append(f.renewals, call)
	fn := f.renewFn
	f.mu.Unlock()
	if fn != nil {
		return fn(call)
	}
	return true, nil
}

func (f *fakeStore) ReleaseDelivery(
	_ context.Context,
	eventID int64,
	channelID, owner string,
	now time.Time,
) (bool, error) {
	call := completion{EventID: eventID, ChannelID: channelID, Owner: owner, At: now}
	f.mu.Lock()
	f.released = append(f.released, call)
	fn := f.releaseFn
	f.mu.Unlock()
	if fn != nil {
		return fn(call)
	}
	return true, nil
}

func (f *fakeStore) MarkDelivered(
	_ context.Context,
	eventID int64,
	channelID, owner string,
	at time.Time,
) (bool, error) {
	call := completion{EventID: eventID, ChannelID: channelID, Owner: owner, At: at}
	f.mu.Lock()
	f.delivered = append(f.delivered, call)
	fn := f.markFn
	f.mu.Unlock()
	if fn != nil {
		return fn(call)
	}
	return true, nil
}

func (f *fakeStore) RescheduleDelivery(
	_ context.Context,
	eventID int64,
	channelID, owner string,
	attempt int,
	next, now time.Time,
	reason string,
) (bool, error) {
	call := completion{EventID: eventID, ChannelID: channelID, Owner: owner, Attempt: attempt, Next: next, At: now, Reason: reason}
	f.mu.Lock()
	f.rescheduled = append(f.rescheduled, call)
	fn := f.resched
	f.mu.Unlock()
	if fn != nil {
		return fn(call)
	}
	return true, nil
}

func (f *fakeStore) FailDelivery(
	_ context.Context,
	eventID int64,
	channelID, owner string,
	attempt int,
	now time.Time,
	reason string,
) (bool, error) {
	call := completion{EventID: eventID, ChannelID: channelID, Owner: owner, Attempt: attempt, At: now, Reason: reason}
	f.mu.Lock()
	f.failed = append(f.failed, call)
	fn := f.failFn
	f.mu.Unlock()
	if fn != nil {
		return fn(call)
	}
	return true, nil
}

func (f *fakeStore) snapshot() (claims []claimArgs, renewals []renewal, delivered, rescheduled, failed []completion) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]claimArgs(nil), f.claims...),
		append([]renewal(nil), f.renewals...),
		append([]completion(nil), f.delivered...),
		append([]completion(nil), f.rescheduled...),
		append([]completion(nil), f.failed...)
}

func (f *fakeStore) releases() []completion {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]completion(nil), f.released...)
}

type fakeChannel struct {
	id     string
	sendFn func(context.Context, Event) error

	mu    sync.Mutex
	sends []Event
}

func (c *fakeChannel) ID() string { return c.id }

func (c *fakeChannel) Send(ctx context.Context, event Event) error {
	c.mu.Lock()
	c.sends = append(c.sends, event)
	c.mu.Unlock()
	if c.sendFn != nil {
		return c.sendFn(ctx, event)
	}
	return nil
}

func (c *fakeChannel) sent() []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Event(nil), c.sends...)
}

func newTestDispatcher(t *testing.T, st Store, opts Options, channels ...Channel) *Dispatcher {
	t.Helper()
	if opts.Now == nil {
		opts.Now = func() time.Time { return fixedNow }
	}
	opts.EnabledChannels = channels
	d, err := New(st, opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return d
}

func openedPayloadFor(incidentID int64) []byte {
	return []byte(fmt.Sprintf(
		`{"version":1,"event_id":"incident.opened:%d","event":"incident.opened","occurred_at":"%s","monitor":{"id":"api","name":"API Health"},"incident":{"id":%d},"status":{"previous":"UP","current":"DOWN"},"summary":"connection refused"}`,
		incidentID, fixedNow.Format(time.RFC3339Nano), incidentID))
}

func testDelivery(channel string, incidentID int64, attempts int) store.ClaimedDelivery {
	return store.ClaimedDelivery{
		EventID:    7,
		ChannelID:  channel,
		Owner:      "lease-owner",
		Attempts:   attempts,
		EventType:  store.NotificationType(EventIncidentOpened),
		MonitorID:  "api",
		IncidentID: incidentID,
		OccurredAt: fixedNow,
		Payload:    openedPayloadFor(incidentID),
	}
}

func TestNewValidatesOptionsAndChannels(t *testing.T) {
	st := &fakeStore{}
	ch := &fakeChannel{id: "ops"}

	if _, err := New(nil, Options{}); err == nil {
		t.Fatal("nil store accepted")
	}
	if _, err := New(st, Options{EnabledChannels: []Channel{nil}}); err == nil {
		t.Fatal("nil channel accepted")
	}
	if _, err := New(st, Options{EnabledChannels: []Channel{&fakeChannel{id: ""}}}); err == nil {
		t.Fatal("empty channel ID accepted")
	}
	if _, err := New(st, Options{EnabledChannels: []Channel{&fakeChannel{id: " ops"}}}); err == nil {
		t.Fatal("whitespace-padded channel ID accepted")
	}
	if _, err := New(st, Options{EnabledChannels: []Channel{ch, ch}}); err == nil {
		t.Fatal("duplicate channel ID accepted")
	}

	tests := []Options{
		{BatchSize: -1},
		{Concurrency: -1},
		{PollInterval: -time.Second},
		{RequestTimeout: -time.Second},
		{ShutdownTimeout: -time.Second},
		{MaxAttempts: -1},
		{BaseRetryDelay: -time.Second},
		{MaxRetryDelay: -time.Second},
		{BaseRetryDelay: 2 * time.Hour, MaxRetryDelay: time.Hour},
		{Jitter: jitterPtr(-0.1)},
		{Jitter: jitterPtr(1.1)},
		{Jitter: jitterPtr(math.NaN())},
		{Jitter: jitterPtr(math.Inf(1))},
	}
	for _, opts := range tests {
		if _, err := New(st, opts); err == nil {
			t.Errorf("invalid options accepted: %+v", opts)
		}
	}
}

func TestNewAppliesDefaultsAndLeaseFormula(t *testing.T) {
	d := newTestDispatcher(t, &fakeStore{}, Options{}, &fakeChannel{id: "ops"})
	if d.settings.batchSize != DefaultBatchSize ||
		d.settings.concurrency != DefaultConcurrency ||
		d.settings.pollInterval != DefaultPollInterval ||
		d.settings.requestTimeout != DefaultRequestTimeout ||
		d.settings.shutdownTimeout != DefaultShutdownTimeout ||
		d.settings.maxAttempts != DefaultMaxAttempts ||
		d.settings.baseRetryDelay != DefaultBaseRetryDelay ||
		d.settings.maxRetryDelay != DefaultMaxRetryDelay ||
		d.settings.jitter != DefaultJitter {
		t.Fatalf("defaults = %+v", d.settings)
	}
	if want := DefaultRequestTimeout + leaseGrace; d.lease != want {
		t.Fatalf("lease = %s, want %s", d.lease, want)
	}
	if want := renewInterval(DefaultRequestTimeout); d.renewEvery != want {
		t.Fatalf("renew = %s, want %s", d.renewEvery, want)
	}

	if got := leaseDuration(10 * time.Second); got != 40*time.Second {
		t.Errorf("lease duration = %s, want 40s", got)
	}
	if got := renewInterval(10 * time.Second); got != 5*time.Second {
		t.Errorf("renew interval = %s, want 5s", got)
	}
	if got := renewInterval(500 * time.Millisecond); got != time.Second {
		t.Errorf("short renew interval = %s, want 1s", got)
	}
	if got := renewInterval(3 * time.Second); got != 1500*time.Millisecond {
		t.Errorf("renew interval = %s, want 1.5s", got)
	}
}

func TestRunOnceDeliversSuccessfully(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops"}
	d := newTestDispatcher(t, st, Options{RequestTimeout: 2 * time.Second}, ch)

	n, err := d.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if n != 1 {
		t.Errorf("processed = %d, want 1", n)
	}

	claims, _, delivered, rescheduled, failed := st.snapshot()
	if len(claims) != 1 {
		t.Fatalf("claims = %d, want 1", len(claims))
	}
	if claims[0].Limit != DefaultBatchSize {
		t.Errorf("claim limit = %d", claims[0].Limit)
	}
	if claims[0].Lease != 32*time.Second {
		t.Errorf("claim lease = %s, want 32s", claims[0].Lease)
	}
	if len(claims[0].Channels) != 1 || claims[0].Channels[0] != "ops" {
		t.Errorf("claim channels = %v", claims[0].Channels)
	}
	if !claims[0].Now.Equal(fixedNow) {
		t.Errorf("claim now = %s", claims[0].Now)
	}

	sends := ch.sent()
	if len(sends) != 1 {
		t.Fatalf("sends = %d, want 1", len(sends))
	}
	if sends[0].ID != "incident.opened:42" || sends[0].Monitor.ID != "api" {
		t.Errorf("sent event = %+v", sends[0])
	}
	if len(delivered) != 1 || len(rescheduled) != 0 || len(failed) != 0 {
		t.Fatalf("completions delivered=%d rescheduled=%d failed=%d", len(delivered), len(rescheduled), len(failed))
	}
	if delivered[0].Owner != "lease-owner" || !delivered[0].At.Equal(fixedNow) {
		t.Errorf("delivery completion = %+v", delivered[0])
	}
}

func TestRunOnceUsesEveryEnabledChannel(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(args claimArgs) ([]store.ClaimedDelivery, error) {
		if len(args.Channels) != 2 || args.Channels[0] != "ops" || args.Channels[1] != "chat" {
			return nil, fmt.Errorf("unexpected channels %v", args.Channels)
		}
		return nil, nil
	}
	d := newTestDispatcher(t, st, Options{}, &fakeChannel{id: "ops"}, &fakeChannel{id: "chat"})
	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
}

func TestRunOnceWithoutChannelsDoesNotClaim(t *testing.T) {
	st := &fakeStore{}
	d := newTestDispatcher(t, st, Options{})
	n, err := d.RunOnce(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("RunOnce = %d, %v", n, err)
	}
	if claims, _, _, _, _ := st.snapshot(); len(claims) != 0 {
		t.Fatalf("claimed without channels: %v", claims)
	}
}

func TestRunOncePermanentFailureIsTerminal(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
		return Permanent(errors.New("bad request"))
	}}
	d := newTestDispatcher(t, st, Options{}, ch)

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(rescheduled) != 0 {
		t.Fatalf("unexpected completions: delivered=%d rescheduled=%d", len(delivered), len(rescheduled))
	}
	if len(failed) != 1 {
		t.Fatalf("failed = %d, want 1", len(failed))
	}
	if failed[0].Attempt != 1 || failed[0].Reason != "bad request" {
		t.Errorf("failure = %+v", failed[0])
	}
}

func TestRunOnceTransientFailureReschedules(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
		return errors.New("connection refused")
	}}
	d := newTestDispatcher(t, st, Options{
		RequestTimeout: time.Second,
		MaxAttempts:    3,
		BaseRetryDelay: 10 * time.Second,
		MaxRetryDelay:  time.Minute,
		Jitter:         jitterPtr(0),
	}, ch)

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(failed) != 0 {
		t.Fatalf("delivered=%d failed=%d", len(delivered), len(failed))
	}
	if len(rescheduled) != 1 {
		t.Fatalf("rescheduled = %d, want 1", len(rescheduled))
	}
	got := rescheduled[0]
	if got.Attempt != 1 {
		t.Errorf("attempt = %d, want 1", got.Attempt)
	}
	if want := fixedNow.Add(10 * time.Second); !got.Next.Equal(want) {
		t.Errorf("next = %s, want %s", got.Next, want)
	}
}

func TestRunOnceRetryAfterLengthensBackoff(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
		return WithRetryAfter(errors.New("rate limited"), 2*time.Minute)
	}}
	d := newTestDispatcher(t, st, Options{
		RequestTimeout: time.Second,
		MaxAttempts:    3,
		BaseRetryDelay: 10 * time.Second,
		MaxRetryDelay:  5 * time.Minute,
		Jitter:         jitterPtr(0),
	}, ch)

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	_, _, _, rescheduled, _ := st.snapshot()
	if len(rescheduled) != 1 {
		t.Fatalf("rescheduled = %d", len(rescheduled))
	}
	if want := fixedNow.Add(2 * time.Minute); !rescheduled[0].Next.Equal(want) {
		t.Errorf("next = %s, want %s", rescheduled[0].Next, want)
	}
}

func TestRunOnceTerminalAfterMaxAttempts(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 2)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
		return errors.New("still down")
	}}
	d := newTestDispatcher(t, st, Options{
		RequestTimeout: time.Second,
		MaxAttempts:    3,
		BaseRetryDelay: time.Second,
		MaxRetryDelay:  time.Minute,
	}, ch)

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(rescheduled) != 0 {
		t.Fatalf("delivered=%d rescheduled=%d", len(delivered), len(rescheduled))
	}
	if len(failed) != 1 || failed[0].Attempt != 3 {
		t.Fatalf("failed = %+v, want attempt 3", failed)
	}
}

func TestRunOnceAppliesRequestTimeout(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(ctx context.Context, _ Event) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	d := newTestDispatcher(t, st, Options{
		RequestTimeout: 30 * time.Millisecond,
		MaxAttempts:    3,
		BaseRetryDelay: time.Second,
		MaxRetryDelay:  time.Minute,
	}, ch)

	start := time.Now()
	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	_, _, _, rescheduled, failed := st.snapshot()
	if len(failed) != 0 || len(rescheduled) != 1 {
		t.Fatalf("rescheduled=%d failed=%d", len(rescheduled), len(failed))
	}
	if !strings.Contains(rescheduled[0].Reason, "deadline exceeded") {
		t.Errorf("reason = %q", rescheduled[0].Reason)
	}
}

func TestRunOnceSenderCancellationIsRetryable(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
		return context.Canceled
	}}
	d := newTestDispatcher(t, st, Options{
		MaxAttempts:    3,
		BaseRetryDelay: time.Second,
		MaxRetryDelay:  time.Minute,
	}, ch)

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	_, _, _, rescheduled, failed := st.snapshot()
	if len(failed) != 0 || len(rescheduled) != 1 {
		t.Fatalf("rescheduled=%d failed=%d, want retry", len(rescheduled), len(failed))
	}
}

func TestRunGracefulShutdownDoesNotLoseDelivery(t *testing.T) {
	st := &fakeStore{}
	claimed := make(chan struct{}, 1)
	var once sync.Once
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		once.Do(func() { claimed <- struct{}{} })
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(ctx context.Context, _ Event) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	d := newTestDispatcher(t, st, Options{
		PollInterval:   5 * time.Millisecond,
		RequestTimeout: 40 * time.Millisecond,
		MaxAttempts:    3,
		BaseRetryDelay: time.Second,
		MaxRetryDelay:  time.Minute,
	}, ch)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	<-claimed
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}

	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(failed) != 0 {
		t.Fatalf("delivered=%d failed=%d", len(delivered), len(failed))
	}
	if len(rescheduled) != 1 {
		t.Fatalf("rescheduled = %d, want the shutdown-interrupted attempt recorded", len(rescheduled))
	}
}

func TestRunOnceCorruptPayloadFailsTerminally(t *testing.T) {
	tests := []struct {
		name      string
		payload   string
		mutate    func(*store.ClaimedDelivery)
		wantCause string
	}{
		{name: "empty", payload: ""},
		{name: "invalid JSON", payload: `{"version":`},
		{name: "unsupported version", payload: strings.Replace(string(openedPayloadFor(42)), `"version":1`, `"version":2`, 1), wantCause: "version"},
		{name: "unknown event", payload: strings.Replace(string(openedPayloadFor(42)), `incident.opened`, `incident.updated`, 2), wantCause: "event type"},
		{name: "missing monitor name", payload: strings.Replace(string(openedPayloadFor(42)), `"name":"API Health"`, `"name":""`, 1)},
		{name: "mismatched event id", payload: strings.Replace(string(openedPayloadFor(42)), `incident.opened:42`, `incident.opened:99`, 1)},
		{name: "oversized", payload: `{"version":1,"summary":"` + strings.Repeat("x", MaxPayloadBytes) + `"}`},
		{
			name:    "delivery monitor mismatch",
			payload: string(openedPayloadFor(42)),
			mutate: func(d *store.ClaimedDelivery) {
				d.MonitorID = "other"
			},
			wantCause: "monitor",
		},
		{
			name:    "trailing data",
			payload: string(openedPayloadFor(42)) + `{}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &fakeStore{}
			delivery := testDelivery("ops", 42, 0)
			delivery.Payload = []byte(tt.payload)
			if tt.mutate != nil {
				tt.mutate(&delivery)
			}
			st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
				return []store.ClaimedDelivery{delivery}, nil
			}
			ch := &fakeChannel{id: "ops"}
			d := newTestDispatcher(t, st, Options{}, ch)

			if _, err := d.RunOnce(context.Background()); err != nil {
				t.Fatalf("RunOnce: %v", err)
			}
			_, _, delivered, rescheduled, failed := st.snapshot()
			if len(delivered) != 0 || len(rescheduled) != 0 {
				t.Fatalf("delivered=%d rescheduled=%d, want terminal", len(delivered), len(rescheduled))
			}
			if len(failed) != 1 {
				t.Fatalf("failed = %d, want 1", len(failed))
			}
			if !strings.Contains(failed[0].Reason, invalidPayloadReason) {
				t.Errorf("reason = %q", failed[0].Reason)
			}
			if tt.wantCause != "" && !strings.Contains(failed[0].Reason, tt.wantCause) {
				t.Errorf("reason = %q, want %q", failed[0].Reason, tt.wantCause)
			}
			if got := len(ch.sent()); got != 0 {
				t.Errorf("channel received %d corrupt events", got)
			}
		})
	}
}

func TestRunOnceUnknownChannelFailsTerminally(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ghost", 42, 0)}, nil
	}
	d := newTestDispatcher(t, st, Options{}, &fakeChannel{id: "ops"})

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(rescheduled) != 0 || len(failed) != 1 {
		t.Fatalf("delivered=%d rescheduled=%d failed=%d", len(delivered), len(rescheduled), len(failed))
	}
	if failed[0].Reason != unknownChannelReason {
		t.Errorf("reason = %q", failed[0].Reason)
	}
}

func TestRunOnceRenewsLeaseDuringSlowSend(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
		time.Sleep(25 * time.Millisecond)
		return nil
	}}
	d := newTestDispatcher(t, st, Options{
		RequestTimeout: 200 * time.Millisecond,
		MaxAttempts:    3,
		BaseRetryDelay: time.Second,
		MaxRetryDelay:  time.Minute,
	}, ch)
	d.renewEvery = 5 * time.Millisecond

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	_, renewals, delivered, _, failed := st.snapshot()
	if len(renewals) == 0 {
		t.Fatal("lease was not renewed during a slow send")
	}
	if len(delivered) != 1 || len(failed) != 0 {
		t.Fatalf("delivered=%d failed=%d", len(delivered), len(failed))
	}
	if renewals[0].ChannelID != "ops" || renewals[0].Owner != "lease-owner" {
		t.Errorf("renewal = %+v", renewals[0])
	}
	if want := fixedNow.Add(d.lease); !renewals[0].Expiry.Equal(want) {
		t.Errorf("renewal expiry = %s, want %s", renewals[0].Expiry, want)
	}
}

func TestRunOnceLostLeaseCancelsSendWithoutCompletion(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	st.renewFn = func(renewal) (bool, error) { return false, nil }
	started := make(chan struct{}, 1)
	ch := &fakeChannel{id: "ops", sendFn: func(ctx context.Context, _ Event) error {
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}}
	d := newTestDispatcher(t, st, Options{
		RequestTimeout: time.Second,
		MaxAttempts:    3,
		BaseRetryDelay: time.Second,
		MaxRetryDelay:  time.Minute,
	}, ch)
	d.renewEvery = 5 * time.Millisecond

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := d.RunOnce(context.Background()); err != nil {
			t.Errorf("RunOnce: %v", err)
		}
	}()
	<-started

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("lost lease did not cancel the send")
	}
	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(rescheduled) != 0 || len(failed) != 0 {
		t.Fatalf("lost lease still wrote a completion: delivered=%d rescheduled=%d failed=%d",
			len(delivered), len(rescheduled), len(failed))
	}
}

func TestRunOnceStaleCompletionIsIgnored(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	st.markFn = func(completion) (bool, error) { return false, nil }
	d := newTestDispatcher(t, st, Options{}, &fakeChannel{id: "ops"})

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 1 || len(rescheduled) != 0 || len(failed) != 0 {
		t.Fatalf("delivered=%d rescheduled=%d failed=%d", len(delivered), len(rescheduled), len(failed))
	}
}

func TestRunOnceBoundsConcurrentSends(t *testing.T) {
	const deliveries = 5
	channels := make([]Channel, 0, deliveries)
	claimed := make([]store.ClaimedDelivery, 0, deliveries)
	var active, peak atomic.Int32
	sendFn := func(context.Context, Event) error {
		current := active.Add(1)
		for {
			observed := peak.Load()
			if current <= observed || peak.CompareAndSwap(observed, current) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		active.Add(-1)
		return nil
	}
	for i := 0; i < deliveries; i++ {
		id := fmt.Sprintf("channel-%d", i)
		channels = append(channels, &fakeChannel{id: id, sendFn: sendFn})
		claimed = append(claimed, testDelivery(id, 42, 0))
	}

	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) { return claimed, nil }
	d := newTestDispatcher(t, st, Options{Concurrency: 2}, channels...)

	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if got := peak.Load(); got > 2 {
		t.Fatalf("peak concurrency = %d, want at most 2", got)
	}
	if got := active.Load(); got != 0 {
		t.Fatalf("active after batch = %d", got)
	}
	_, _, delivered, _, _ := st.snapshot()
	if len(delivered) != deliveries {
		t.Fatalf("delivered = %d, want %d", len(delivered), deliveries)
	}
}

func TestRunOnceDoesNotHoldClaimDuringSend(t *testing.T) {
	var inClaim atomic.Bool
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		inClaim.Store(true)
		defer inClaim.Store(false)
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
		if inClaim.Load() {
			t.Error("send started while ClaimDeliveries was still active")
		}
		return nil
	}}
	d := newTestDispatcher(t, st, Options{}, ch)
	if _, err := d.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
}

func TestRunOnceClaimError(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return nil, errors.New("database unavailable")
	}
	d := newTestDispatcher(t, st, Options{}, &fakeChannel{id: "ops"})
	if _, err := d.RunOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "database unavailable") {
		t.Fatalf("RunOnce error = %v", err)
	}
}

func TestRunContinuesAfterClaimError(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return nil, errors.New("database unavailable")
	}
	d := newTestDispatcher(t, st, Options{PollInterval: 5 * time.Millisecond}, &fakeChannel{id: "ops"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	time.Sleep(30 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v, want nil after cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
	claims, _, _, _, _ := st.snapshot()
	if len(claims) < 2 {
		t.Fatalf("claim attempts = %d, want at least 2", len(claims))
	}
}

func TestRunWithoutChannelsWaitsForCancellation(t *testing.T) {
	d := newTestDispatcher(t, &fakeStore{}, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestNilContextRejected(t *testing.T) {
	d := newTestDispatcher(t, &fakeStore{}, Options{}, &fakeChannel{id: "ops"})
	if err := d.Run(nil); err == nil {
		t.Fatal("Run(nil) accepted")
	}
	if _, err := d.RunOnce(nil); err == nil {
		t.Fatal("RunOnce(nil) accepted")
	}
}

func TestRetryDelay(t *testing.T) {
	d := newTestDispatcher(t, &fakeStore{}, Options{
		BaseRetryDelay: 10 * time.Second,
		MaxRetryDelay:  time.Minute,
		Jitter:         jitterPtr(0),
	}, &fakeChannel{id: "ops"})

	tests := []struct {
		attempt    int
		retryAfter time.Duration
		want       time.Duration
	}{
		{attempt: 1, want: 10 * time.Second},
		{attempt: 2, want: 20 * time.Second},
		{attempt: 3, want: 40 * time.Second},
		{attempt: 4, want: time.Minute},
		{attempt: 100, want: time.Minute},
		{attempt: 1, retryAfter: 30 * time.Second, want: 30 * time.Second},
		{attempt: 1, retryAfter: 10 * time.Minute, want: time.Minute},
		{attempt: 1, retryAfter: -time.Second, want: 10 * time.Second},
	}
	for _, tt := range tests {
		if got := d.retryDelay(tt.attempt, tt.retryAfter); got != tt.want {
			t.Errorf("retryDelay(%d, %s) = %s, want %s", tt.attempt, tt.retryAfter, got, tt.want)
		}
	}
}

func TestRetryDelayJitterIsBoundedAndInjectable(t *testing.T) {
	sample := 0.0
	d := newTestDispatcher(t, &fakeStore{}, Options{
		BaseRetryDelay: 10 * time.Second,
		MaxRetryDelay:  25 * time.Second,
		Jitter:         jitterPtr(0.2),
		Rand:           func() float64 { return sample },
	}, &fakeChannel{id: "ops"})

	tests := []struct {
		name       string
		attempt    int
		retryAfter time.Duration
		sample     float64
		want       time.Duration
	}{
		{name: "low sample shortens by jitter", attempt: 1, sample: 0, want: 8 * time.Second},
		{name: "half sample is base", attempt: 1, sample: 0.5, want: 10 * time.Second},
		{name: "high sample lengthens by jitter", attempt: 1, sample: 1, want: 12 * time.Second},
		{name: "second attempt jittered", attempt: 2, sample: 0.5, want: 20 * time.Second},
		{name: "cap after positive jitter", attempt: 3, sample: 1, want: 25 * time.Second},
		{name: "retry after still a floor", attempt: 1, retryAfter: 20 * time.Second, sample: 0, want: 20 * time.Second},
		{name: "retry after capped", attempt: 1, retryAfter: time.Hour, sample: 0, want: 25 * time.Second},
		{name: "negative sample clamped", attempt: 1, sample: -1, want: 8 * time.Second},
		{name: "oversized sample clamped", attempt: 1, sample: 2, want: 12 * time.Second},
		{name: "NaN treated as zero", attempt: 1, sample: math.NaN(), want: 8 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sample = tt.sample
			if got := d.retryDelay(tt.attempt, tt.retryAfter); got != tt.want {
				t.Fatalf("retryDelay(%d, %s) = %s, want %s", tt.attempt, tt.retryAfter, got, tt.want)
			}
		})
	}
}

func TestRunOnceJitterDefaultAndExplicitZero(t *testing.T) {
	run := func(t *testing.T, opts Options) time.Time {
		t.Helper()
		st := &fakeStore{}
		st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
			return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
		}
		ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
			return errors.New("connection refused")
		}}
		opts.RequestTimeout = time.Second
		opts.MaxAttempts = 3
		opts.BaseRetryDelay = 10 * time.Second
		opts.MaxRetryDelay = time.Minute
		opts.Rand = func() float64 { return 0 }
		d := newTestDispatcher(t, st, opts, ch)
		if _, err := d.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		_, _, _, rescheduled, _ := st.snapshot()
		if len(rescheduled) != 1 {
			t.Fatalf("rescheduled = %d, want 1", len(rescheduled))
		}
		return rescheduled[0].Next
	}

	if got, want := run(t, Options{}), fixedNow.Add(8*time.Second); !got.Equal(want) {
		t.Errorf("default jitter next = %s, want %s", got, want)
	}
	if got, want := run(t, Options{Jitter: jitterPtr(0)}), fixedNow.Add(10*time.Second); !got.Equal(want) {
		t.Errorf("zero jitter next = %s, want %s", got, want)
	}
}

func TestDispatcherDefaultsMatchConfig(t *testing.T) {
	d := newTestDispatcher(t, &fakeStore{}, Options{}, &fakeChannel{id: "ops"})
	if d.settings.batchSize != config.DefaultNotificationBatchSize ||
		d.settings.concurrency != config.DefaultNotificationConcurrency ||
		d.settings.pollInterval != config.DefaultNotificationPollInterval ||
		d.settings.requestTimeout != config.DefaultNotificationRequestTimeout ||
		d.settings.shutdownTimeout != config.DefaultNotificationShutdownTimeout ||
		d.settings.maxAttempts != config.DefaultNotificationMaxAttempts ||
		d.settings.baseRetryDelay != config.DefaultNotificationBaseRetryDelay ||
		d.settings.maxRetryDelay != config.DefaultNotificationMaxRetryDelay ||
		d.settings.jitter != config.DefaultNotificationJitter {
		t.Fatalf("dispatcher defaults = %+v", d.settings)
	}
}

func TestRunGracefulShutdownWaitsForInFlightDelivery(t *testing.T) {
	st := &fakeStore{}
	started := make(chan struct{})
	release := make(chan struct{})
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(context.Context, Event) error {
		close(started)
		<-release
		return nil
	}}
	d := newTestDispatcher(t, st, Options{
		PollInterval:    5 * time.Millisecond,
		RequestTimeout:  5 * time.Second,
		ShutdownTimeout: 5 * time.Second,
		MaxAttempts:     3,
		BaseRetryDelay:  time.Second,
		MaxRetryDelay:   time.Minute,
		Jitter:          jitterPtr(0),
	}, ch)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	<-started
	cancel()
	close(release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after in-flight delivery completed")
	}
	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 1 || len(rescheduled) != 0 || len(failed) != 0 {
		t.Fatalf("delivered=%d rescheduled=%d failed=%d, want delivered only",
			len(delivered), len(rescheduled), len(failed))
	}
}

func TestRunShutdownTimeoutCancelsInFlightAndPreservesPending(t *testing.T) {
	st := &fakeStore{}
	started := make(chan struct{})
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	ch := &fakeChannel{id: "ops", sendFn: func(ctx context.Context, _ Event) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	d := newTestDispatcher(t, st, Options{
		PollInterval:    5 * time.Millisecond,
		RequestTimeout:  time.Hour,
		ShutdownTimeout: 40 * time.Millisecond,
		MaxAttempts:     3,
		BaseRetryDelay:  time.Second,
		MaxRetryDelay:   time.Minute,
		Jitter:          jitterPtr(0),
	}, ch)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	<-started
	start := time.Now()
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run waited without bound during shutdown")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("shutdown took %s", elapsed)
	}
	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(failed) != 0 {
		t.Fatalf("delivered=%d failed=%d, want no terminal completion", len(delivered), len(failed))
	}
	if len(rescheduled) != 1 {
		t.Fatalf("rescheduled = %d, want pending delivery preserved for retry", len(rescheduled))
	}
	if rescheduled[0].Attempt != 1 {
		t.Errorf("attempt = %d, want 1", rescheduled[0].Attempt)
	}
	if !rescheduled[0].Next.After(fixedNow) {
		t.Errorf("next = %s, want after now", rescheduled[0].Next)
	}
}

func TestRunShutdownCancellationDoesNotStartUnlaunchedDeliveries(t *testing.T) {
	st := &fakeStore{}
	deliveries := []store.ClaimedDelivery{
		testDelivery("a", 42, 0),
		testDelivery("b", 42, 0),
		testDelivery("c", 42, 0),
	}
	for i := range deliveries {
		deliveries[i].EventID = int64(10 + i)
		deliveries[i].Owner = fmt.Sprintf("owner-%d", i)
	}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return deliveries, nil
	}

	started := make(chan struct{})
	var startOnce sync.Once
	aCh := &fakeChannel{id: "a", sendFn: func(ctx context.Context, _ Event) error {
		startOnce.Do(func() { close(started) })
		<-ctx.Done()
		return ctx.Err()
	}}
	bCh := &fakeChannel{id: "b"}
	cCh := &fakeChannel{id: "c"}
	d := newTestDispatcher(t, st, Options{
		BatchSize:       3,
		Concurrency:     1,
		PollInterval:    5 * time.Millisecond,
		RequestTimeout:  time.Hour,
		ShutdownTimeout: 40 * time.Millisecond,
		MaxAttempts:     1,
		BaseRetryDelay:  time.Second,
		MaxRetryDelay:   time.Minute,
		Jitter:          jitterPtr(0),
	}, aCh, bCh, cCh)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	<-started
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after shutdown timeout")
	}

	if got := len(aCh.sent()); got != 1 {
		t.Errorf("started channel sends = %d, want 1", got)
	}
	if got := len(bCh.sent()); got != 0 {
		t.Errorf("unlaunched channel b sends = %d, want 0", got)
	}
	if got := len(cCh.sent()); got != 0 {
		t.Errorf("unlaunched channel c sends = %d, want 0", got)
	}

	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(rescheduled) != 0 {
		t.Fatalf("delivered=%d rescheduled=%d, want only the started attempt recorded", len(delivered), len(rescheduled))
	}
	if len(failed) != 1 || failed[0].ChannelID != "a" || failed[0].Attempt != 1 {
		t.Fatalf("failed = %+v, want only started channel a at attempt 1", failed)
	}
	if !strings.Contains(failed[0].Reason, "context canceled") {
		t.Errorf("failure reason = %q, want context cancellation", failed[0].Reason)
	}

	releases := st.releases()
	if len(releases) != 2 {
		t.Fatalf("released claims = %d, want 2 unstarted deliveries", len(releases))
	}
	for i, release := range releases {
		wantChannel := []string{"b", "c"}[i]
		wantOwner := deliveries[i+1].Owner
		if release.ChannelID != wantChannel || release.Owner != wantOwner {
			t.Errorf("release[%d] = %+v, want channel %q owner %q", i, release, wantChannel, wantOwner)
		}
	}
}

func TestRunOnceCallerCancellationCancelsSendAndReturnsPromptly(t *testing.T) {
	st := &fakeStore{}
	st.claimFn = func(claimArgs) ([]store.ClaimedDelivery, error) {
		return []store.ClaimedDelivery{testDelivery("ops", 42, 0)}, nil
	}
	started := make(chan struct{})
	sendCtxErr := make(chan error, 1)
	ch := &fakeChannel{id: "ops", sendFn: func(ctx context.Context, _ Event) error {
		close(started)
		<-ctx.Done()
		sendCtxErr <- ctx.Err()
		return ctx.Err()
	}}
	d := newTestDispatcher(t, st, Options{
		RequestTimeout:  time.Hour,
		ShutdownTimeout: time.Hour,
		MaxAttempts:     3,
		BaseRetryDelay:  time.Second,
		MaxRetryDelay:   time.Minute,
		Jitter:          jitterPtr(0),
	}, ch)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := d.RunOnce(ctx)
		done <- err
	}()
	<-started
	start := time.Now()
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunOnce did not return promptly after caller cancellation")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("RunOnce cancellation took %s", elapsed)
	}
	select {
	case err := <-sendCtxErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("send context error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("send context was not canceled")
	}

	_, _, delivered, rescheduled, failed := st.snapshot()
	if len(delivered) != 0 || len(failed) != 0 || len(rescheduled) != 1 {
		t.Fatalf("delivered=%d rescheduled=%d failed=%d, want one retryable attempt",
			len(delivered), len(rescheduled), len(failed))
	}
	if rescheduled[0].Attempt != 1 || !strings.Contains(rescheduled[0].Reason, "context canceled") {
		t.Errorf("rescheduled = %+v, want attempt 1 with context cancellation", rescheduled[0])
	}
}

func TestRunHonorsCanceledContext(t *testing.T) {
	st := &fakeStore{}
	d := newTestDispatcher(t, st, Options{}, &fakeChannel{id: "ops"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := d.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Run took %s on an already canceled context", elapsed)
	}
	claims, _, _, _, _ := st.snapshot()
	if len(claims) != 0 {
		t.Fatalf("claims = %d, want 0", len(claims))
	}
}
