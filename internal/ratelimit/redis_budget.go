// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/metrics"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// Compile-time assertion: RedisBudgetCounter must implement BudgetCounter.
var _ BudgetCounter = (*RedisBudgetCounter)(nil)

const (
	// budgetFlushInterval is how often changed totals are written to Redis.
	budgetFlushInterval = 250 * time.Millisecond
	// budgetResyncInterval is how often every total of the current windows
	// is written again, changed or not, so that Redis heals from lost data
	// without waiting for new usage.
	budgetResyncInterval = 30 * time.Second
	// budgetReadTimeout bounds the Redis round trip of a check or snapshot.
	budgetReadTimeout = 500 * time.Millisecond
	// budgetWriteTimeout bounds one write pipeline.
	budgetWriteTimeout = 2 * time.Second
	// budgetWriteChunk is the largest number of values sent in one
	// transaction.
	budgetWriteChunk = 250
	// budgetProbeInterval is how often a degraded counter lets one operation
	// try Redis again; everything else uses the local counters meanwhile.
	budgetProbeInterval = time.Second
	// budgetDayGrace and budgetMonthGrace are how long daily and monthly
	// counters outlive their window before Redis evicts them. Totals of a
	// finished window are not written any more once its grace has passed.
	budgetDayGrace   = 24 * time.Hour
	budgetMonthGrace = 48 * time.Hour
	// budgetRefreshInterval is how often the usage persisted in the database
	// by all instances is read again.
	budgetRefreshInterval = 60 * time.Second
	// budgetRefreshTimeout bounds one such read.
	budgetRefreshTimeout = 30 * time.Second
	// budgetPersistSlack is added to twice the usage logger's flush interval
	// to get the time after which recorded usage is taken to be persisted.
	budgetPersistSlack = 5 * time.Second
)

// Values of the "op" label of metrics.BudgetBackendErrorsTotal.
const (
	budgetOpCheck    = "check"
	budgetOpSnapshot = "snapshot"
	budgetOpFlush    = "flush"
	budgetOpRefresh  = "refresh"
	budgetOpStart    = "start"
	budgetOpProbe    = "probe"
)

// errBudgetCounterStarted is returned by a second call to Start.
var errBudgetCounterStarted = errors.New("budget counter already started")

// budgetBuckets holds the Redis bucket names and counter expiries of one UTC
// day and the month it belongs to.
type budgetBuckets struct {
	dayStart    int64
	day         string
	month       string
	dayExpire   time.Time
	monthExpire time.Time
}

// bucketsOf returns the bucket names and expiries for the windows w.
func bucketsOf(w budgetWindows) *budgetBuckets {
	return &budgetBuckets{
		dayStart:    w.dayStart.Unix(),
		day:         voidredis.BudgetDayBucket(w.dayStart),
		month:       voidredis.BudgetMonthBucket(w.monthStart),
		dayExpire:   nextUTCMidnight(w.dayStart).Add(budgetDayGrace),
		monthExpire: nextUTCMonth(w.monthStart).Add(budgetMonthGrace),
	}
}

// dirtyKey identifies totals that still have to be written to Redis: one
// scope in the windows of one day. A scope used across midnight has one entry
// per day, so the final totals of the finished day are still written.
type dirtyKey struct {
	scope    string
	dayStart int64
}

// sharedKey names one shared counter of a scope.
type sharedKey struct {
	scope         string
	monthly, cost bool
}

// sharedSum is a sum read from Redis and the start of the window it counts.
type sharedSum struct {
	start, value int64
}

// windowStart returns the start of the daily or monthly window of w.
func windowStart(w budgetWindows, monthly bool) int64 {
	if monthly {
		return w.monthStart.Unix()
	}
	return w.dayStart.Unix()
}

// dirtyEntry holds the windows a dirtyKey refers to and the highest totals
// seen for them. Totals only grow within a window, so the highest is the
// latest.
type dirtyEntry struct {
	at    budgetWindows
	usage WindowUsage
}

// raise lifts the totals of e to those of u where u is higher.
func (e *dirtyEntry) raise(u WindowUsage) {
	e.usage = maxWindowUsage(e.usage, u)
}

// maxWindowUsage returns, value by value, the larger of a and b.
func maxWindowUsage(a, b WindowUsage) WindowUsage {
	return WindowUsage{
		Daily: Usage{
			Tokens:    max(a.Daily.Tokens, b.Daily.Tokens),
			CostNanos: max(a.Daily.CostNanos, b.Daily.CostNanos),
		},
		Monthly: Usage{
			Tokens:    max(a.Monthly.Tokens, b.Monthly.Tokens),
			CostNanos: max(a.Monthly.CostNanos, b.Monthly.CostNanos),
		},
	}
}

// RedisBudgetCounter is a BudgetCounter that shares usage through Redis, so
// that all VoidLLM instances on that Redis enforce one budget together.
//
// Model: every instance reports its own absolute totals, never increments.
// A counter is a hash under
// "<prefix>budget:<tok|cost>:<d:YYYY-MM-DD|m:YYYY-MM>:<scope>" with one field
// per instance (a random ID generated at Start) holding the usage that
// instance recorded itself in that window since it started. The usage of a
// scope is the sum of all fields. Because a write replaces the instance's
// field with its current total, a repeated write changes nothing and a lost
// one is corrected by the next: there is nothing to reconcile after an
// outage. Counters expire 24 hours after their day and 48 hours after their
// month ended.
//
// Add never talks to Redis. It updates two local counters: the shadow counter
// (usage persisted in the database when this instance started, plus its own)
// and the own counter (only what this instance recorded). A background loop
// writes the changed own totals every 250ms in one transaction, and all own
// totals of the current windows every 30s, after Redis recovered, and on
// EvictStale, which restores them if Redis lost data. Stop writes a final
// time.
//
// A counter with a permit (see SetPermit) can lose Redis while Redis works
// fine. So that the usage of other instances does not vanish from its checks
// before the database view holds it, it uses the shared sums it last read,
// until their windows end, while the permit is missing.
//
// Check reads only the counters of budgets that are actually set, summed on
// the server in one round trip, and makes no Redis call for a request without
// budgets. Each budget is evaluated against the largest of the shared sum,
// the shadow value and the refreshed database view (below). When Redis
// fails, the check is decided on the two local values alone: neither
// fail-open nor fail-closed. While degraded, one
// operation per second probes Redis; the transitions to degraded and back are
// each logged once and failures are counted in
// voidllm_budget_backend_errors_total.
//
// What the shared sum does not contain:
//   - Usage an instance recorded in the last flush interval before it crashed
//     is missing from the other instances' sums. It is in the database (after
//     the usage flush) and therefore in the shadow of every instance started
//     later.
//   - The field of a stopped instance stays until its bucket expires. That is
//     intended: its usage still counts. A hash therefore grows by one field
//     per instance start within its window: a monthly counter of a
//     deployment with 5 instances that is rolled out 20 times in a month ends
//     up with about 100 fields.
//   - Usage that is only in the database is not in any field: usage from
//     before shared budgets were first used in the current window, and the
//     usage of stopped instances after Redis lost its data.
//
// The refreshed database view covers that last case. Every 60s the instance
// reads the totals all instances have persisted for the current month and
// day (from the usage events, aggregated by the database) and combines them
// with its own usage that is too recent to be persisted, see refreshedUsage.
// With it, what an instance enforces is behind the true total of all
// instances by at most one refresh interval (60s) plus the time the usage
// logger takes to persist an event (its flush interval), whatever happened to
// Redis. That is the worst case for how late usage recorded on one instance
// becomes visible on another; while Redis works it is one write interval.
// It can be ahead of the true total by the usage the instance itself recorded
// in roughly two flush intervals plus ten seconds before a refresh; that part
// is counted twice until the next refresh. The view only knows what reached
// the usage events: usage the usage logger dropped or failed to write is
// missing from it and remains only in the shadow of the instance that
// recorded it, and events older than the usage event retention are gone from
// it like they are from the startup seed.
//
// A single Redis endpoint is required: a check sums several counters in one
// script call and a write updates several in one transaction, which Redis
// Cluster does not allow across slots. Redis Cluster is not supported.
//
// The zero value is not usable; construct via NewRedisBudgetCounter and call
// Start before use.
type RedisBudgetCounter struct {
	client *voidredis.Client
	seeder UsageSeeder
	log    *slog.Logger
	shadow *MemoryBudgetCounter
	own    *MemoryBudgetCounter
	// persisted is the refreshed view of the usage in the database.
	persisted *refreshedUsage
	now       func() time.Time
	// permit reports whether Redis may be used; nil means always.
	permit func() bool

	flushInterval   time.Duration
	resyncInterval  time.Duration
	refreshInterval time.Duration
	instanceID      string

	mu    sync.Mutex // guards dirty
	dirty map[dirtyKey]dirtyEntry
	// seenMu guards seen, the shared sums last read from Redis. It stays empty
	// without a permit.
	seenMu sync.Mutex
	seen   map[sharedKey]sharedSum
	// flushMu serializes flushes, so that an older total can never be
	// written after a newer one.
	flushMu sync.Mutex

	resync      chan struct{}
	stop        chan struct{}
	done        chan struct{}
	cancel      context.CancelFunc
	startCalled atomic.Bool
	started     atomic.Bool
	stopped     atomic.Bool

	degraded  atomic.Bool
	nextProbe atomic.Int64 // UnixNano; meaningful while degraded
	buckets   atomic.Pointer[budgetBuckets]
}

// NewRedisBudgetCounter returns a RedisBudgetCounter that shares usage
// through client's Redis, seeds its shadow counter from seeder and refreshes
// its database view from it. usageFlushInterval is the flush interval of the
// usage logger that persists the usage this counter is given; it determines
// how long recorded usage is treated as possibly not persisted yet.
func NewRedisBudgetCounter(client *voidredis.Client, seeder UsageSeeder, log *slog.Logger, usageFlushInterval time.Duration) *RedisBudgetCounter {
	r := &RedisBudgetCounter{
		client:          client,
		seeder:          seeder,
		log:             log,
		shadow:          NewMemoryBudgetCounter(),
		own:             NewMemoryBudgetCounter(),
		now:             time.Now,
		flushInterval:   budgetFlushInterval,
		resyncInterval:  budgetResyncInterval,
		refreshInterval: budgetRefreshInterval,
		dirty:           make(map[dirtyKey]dirtyEntry),
		seen:            make(map[sharedKey]sharedSum),
		resync:          make(chan struct{}, 1),
		stop:            make(chan struct{}),
		done:            make(chan struct{}),
	}
	r.persisted = newRefreshedUsage(func() time.Time { return r.now() }, 2*usageFlushInterval+budgetPersistSlack)
	return r
}

// SetPermit makes the counter leave Redis alone while permit returns false:
// checks and snapshots then use the local values, the database view and the
// shared sums last read, and totals are kept and written once permit returns
// true again. permit is asked on the request path, so it must be cheap and
// safe for concurrent use.
// SetPermit must be called before Start.
func (r *RedisBudgetCounter) SetPermit(permit func() bool) {
	r.permit = permit
}

// permitted reports whether Redis may be used at all.
func (r *RedisBudgetCounter) permitted() bool {
	return r.permit == nil || r.permit()
}

// Start gives the instance its ID, seeds the shadow counter from the database
// and launches the loops that write totals to Redis and refresh the database
// view. It fails when the database cannot be read, but not when Redis cannot
// be reached: the counter then starts degraded. It must be called once,
// before the counter is used; a second call returns an error. Stop shuts the
// loops down.
func (r *RedisBudgetCounter) Start(ctx context.Context) error {
	if !r.startCalled.CompareAndSwap(false, true) {
		return errBudgetCounterStarted
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("generate budget instance id: %w", err)
	}
	r.instanceID = id.String()
	if err := r.shadow.Seed(ctx, r.seeder); err != nil {
		return fmt.Errorf("seed shadow budget counter: %w", err)
	}
	// Redis being down is no reason not to start: the counter begins
	// degraded, enforces with its local counters, and picks Redis up when it
	// answers.
	pingCtx, pingCancel := context.WithTimeout(ctx, budgetReadTimeout)
	if err := r.client.Ping(pingCtx); err != nil {
		r.backendError(ctx, budgetOpStart, err)
	}
	pingCancel()
	runCtx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.started.Store(true)
	var loops sync.WaitGroup
	loops.Add(2)
	go func() {
		defer loops.Done()
		r.run(runCtx)
	}()
	go func() {
		defer loops.Done()
		r.refreshLoop(runCtx)
	}()
	go func() {
		loops.Wait()
		close(r.done)
	}()
	return nil
}

// Stop writes the final totals to Redis and stops the loops. It blocks until
// they have exited; when ctx ends first, the write is abandoned. Usage
// recorded after Stop only reaches the local counters, so Stop must be called
// after everything that records usage has stopped and before the Redis client
// is closed.
func (r *RedisBudgetCounter) Stop(ctx context.Context) {
	if !r.started.Load() || !r.stopped.CompareAndSwap(false, true) {
		return
	}
	close(r.stop)
	select {
	case <-r.done:
	case <-ctx.Done():
		r.log.LogAttrs(ctx, slog.LevelWarn, "budget counter final flush deadline exceeded, abandoning it")
		r.cancel()
		<-r.done
	}
	r.cancel()
}

// Check implements BudgetCounter.
func (r *RedisBudgetCounter) Check(ctx context.Context, s Scopes, l ScopeLimits) error {
	var checkBuf [maxBudgetChecks]budgetCheck
	checks := appendBudgetChecks(checkBuf[:0], s, l)
	if len(checks) == 0 {
		return nil
	}
	w := windowsAt(r.now())
	var spentBuf [maxBudgetChecks]int64
	spent := r.shadow.spent(spentBuf[:0], checks, w)
	for i, c := range checks {
		spent[i] = max(spent[i], c.spentOf(r.persisted.usage(c.scope, w)))
	}

	if r.backendAllowed(w.now) {
		b := r.bucketsFor(w)
		keys := make([]string, len(checks))
		for i, c := range checks {
			bucket := b.day
			if c.monthly {
				bucket = b.month
			}
			metric := voidredis.BudgetMetricTokens
			if c.cost {
				metric = voidredis.BudgetMetricCost
			}
			keys[i] = r.client.BudgetKey(metric, bucket, c.scope)
		}
		shared, err := r.sumBudgets(ctx, keys)
		if err != nil {
			r.backendError(ctx, budgetOpCheck, err)
		} else {
			r.backendOK(ctx)
			r.seenMu.Lock()
			for i, v := range shared {
				spent[i] = max(spent[i], v)
				c := checks[i]
				r.rememberShared(sharedKey{c.scope, c.monthly, c.cost}, w, v)
			}
			r.seenMu.Unlock()
		}
	}
	// Asked after the read, so a permit withdrawn in between is not missed.
	if !r.permitted() {
		r.seenMu.Lock()
		for i, c := range checks {
			spent[i] = max(spent[i], r.lastShared(sharedKey{c.scope, c.monthly, c.cost}, w))
		}
		r.seenMu.Unlock()
	}
	return evaluateBudget(checks, spent, w)
}

// Add implements BudgetCounter.
func (r *RedisBudgetCounter) Add(_ context.Context, s Scopes, u Usage) {
	u = u.clamped()
	if u.Tokens == 0 && u.CostNanos == 0 {
		return
	}
	w := windowsAt(r.now())
	r.shadow.addAt(w, s, u)
	r.own.addAt(w, s, u)
	r.persisted.record(w, s, u)
	if r.stopped.Load() {
		return
	}

	dayStart := w.dayStart.Unix()
	r.mu.Lock()
	forEachScope(s, func(scope string) {
		k := dirtyKey{scope: scope, dayStart: dayStart}
		e := r.dirty[k]
		e.at = w
		e.raise(r.own.usage(scope, w))
		r.dirty[k] = e
	})
	r.mu.Unlock()
}

// Snapshot implements BudgetCounter. Like Check it reports the largest of the
// shared sum, the shadow value and the refreshed database view, and falls
// back to the two local values when Redis fails, so it never returns an
// error.
func (r *RedisBudgetCounter) Snapshot(ctx context.Context, scopeKeys []string) (map[string]WindowUsage, error) {
	w := windowsAt(r.now())
	out := r.shadow.snapshotAt(w, scopeKeys)
	for _, scope := range scopeKeys {
		out[scope] = maxWindowUsage(out[scope], r.persisted.usage(scope, w))
	}
	if !r.permitted() {
		r.seenMu.Lock()
		defer r.seenMu.Unlock()
		for _, scope := range scopeKeys {
			out[scope] = maxWindowUsage(out[scope], WindowUsage{
				Daily: Usage{
					Tokens:    r.lastShared(sharedKey{scope: scope}, w),
					CostNanos: r.lastShared(sharedKey{scope: scope, cost: true}, w),
				},
				Monthly: Usage{
					Tokens:    r.lastShared(sharedKey{scope: scope, monthly: true}, w),
					CostNanos: r.lastShared(sharedKey{scope: scope, monthly: true, cost: true}, w),
				},
			})
		}
		return out, nil
	}
	if len(scopeKeys) == 0 || !r.backendAllowed(w.now) {
		return out, nil
	}

	b := r.bucketsFor(w)
	keys := make([]string, 0, 4*len(scopeKeys))
	for _, scope := range scopeKeys {
		keys = append(keys,
			r.client.BudgetKey(voidredis.BudgetMetricTokens, b.day, scope),
			r.client.BudgetKey(voidredis.BudgetMetricTokens, b.month, scope),
			r.client.BudgetKey(voidredis.BudgetMetricCost, b.day, scope),
			r.client.BudgetKey(voidredis.BudgetMetricCost, b.month, scope),
		)
	}
	shared, err := r.sumBudgets(ctx, keys)
	if err != nil {
		r.backendError(ctx, budgetOpSnapshot, err)
		return out, nil
	}
	r.backendOK(ctx)
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	for i, scope := range scopeKeys {
		v := shared[4*i : 4*i+4]
		out[scope] = maxWindowUsage(out[scope], WindowUsage{
			Daily:   Usage{Tokens: v[0], CostNanos: v[2]},
			Monthly: Usage{Tokens: v[1], CostNanos: v[3]},
		})
		r.rememberShared(sharedKey{scope: scope}, w, v[0])
		r.rememberShared(sharedKey{scope: scope, monthly: true}, w, v[1])
		r.rememberShared(sharedKey{scope: scope, cost: true}, w, v[2])
		r.rememberShared(sharedKey{scope: scope, monthly: true, cost: true}, w, v[3])
	}
	return out, nil
}

// EvictStale implements BudgetCounter. It evicts expired windows from the
// local counters (Redis counters expire on their own) and has all totals of
// the current windows written to Redis again.
func (r *RedisBudgetCounter) EvictStale() {
	r.shadow.EvictStale()
	r.own.EvictStale()
	r.persisted.evictStale()
	r.evictSeen(windowsAt(r.now()))
	r.requestResync()
}

// lastShared returns the sum of k last read in the window of w, or zero. The
// caller holds seenMu.
func (r *RedisBudgetCounter) lastShared(k sharedKey, w budgetWindows) int64 {
	if e, ok := r.seen[k]; ok && e.start == windowStart(w, k.monthly) {
		return e.value
	}
	return 0
}

// rememberShared replaces the sum remembered for k with v, read in the windows
// w. Without a permit nothing is remembered. The caller holds seenMu.
func (r *RedisBudgetCounter) rememberShared(k sharedKey, w budgetWindows, v int64) {
	if r.permit == nil {
		return
	}
	start := windowStart(w, k.monthly)
	switch e, ok := r.seen[k]; {
	case ok && e.start > start: // a late read of a window that has ended
	case v == 0:
		delete(r.seen, k)
	default:
		r.seen[k] = sharedSum{start: start, value: v}
	}
}

// evictSeen forgets the sums of windows that have ended.
func (r *RedisBudgetCounter) evictSeen(w budgetWindows) {
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	for k, e := range r.seen {
		if e.start < windowStart(w, k.monthly) {
			delete(r.seen, k)
		}
	}
}

// sumBudgets reads counter sums with the read timeout.
func (r *RedisBudgetCounter) sumBudgets(ctx context.Context, keys []string) ([]int64, error) {
	opCtx, cancel := context.WithTimeout(ctx, budgetReadTimeout)
	defer cancel()
	return r.client.SumBudgets(opCtx, keys)
}

// bucketsFor returns the bucket names and expiries for the windows w. The
// value for the most recently used day is cached, so the request path does
// not format dates.
func (r *RedisBudgetCounter) bucketsFor(w budgetWindows) *budgetBuckets {
	if b := r.buckets.Load(); b != nil && b.dayStart == w.dayStart.Unix() {
		return b
	}
	b := bucketsOf(w)
	r.buckets.Store(b)
	return b
}

// backendAllowed reports whether an operation may go to Redis. While the
// counter is degraded only one caller per budgetProbeInterval gets through,
// and none while Redis is not permitted.
func (r *RedisBudgetCounter) backendAllowed(now time.Time) bool {
	if !r.permitted() {
		return false
	}
	if !r.degraded.Load() {
		return true
	}
	next := r.nextProbe.Load()
	if now.UnixNano() < next {
		return false
	}
	return r.nextProbe.CompareAndSwap(next, now.Add(budgetProbeInterval).UnixNano())
}

// backendError records a failed Redis operation and switches the counter to
// degraded, logging the transition once. A failure caused by ctx itself
// ending (client gone, shutdown) says nothing about Redis and is ignored.
func (r *RedisBudgetCounter) backendError(ctx context.Context, op string, err error) {
	if ctx.Err() != nil {
		return
	}
	metrics.BudgetBackendErrorsTotal.WithLabelValues(op).Inc()
	if r.degraded.CompareAndSwap(false, true) {
		r.nextProbe.Store(r.now().Add(budgetProbeInterval).UnixNano())
		r.log.LogAttrs(ctx, slog.LevelWarn, "budget backend degraded, enforcing budgets with local counters",
			slog.String("op", op),
			slog.String("error", err.Error()),
		)
	}
}

// backendOK records a successful Redis operation. When the counter was
// degraded it logs the recovery once and has all totals written again,
// because Redis missed the writes of the outage and may have come back empty.
func (r *RedisBudgetCounter) backendOK(ctx context.Context) {
	if !r.degraded.Load() || !r.degraded.CompareAndSwap(true, false) {
		return
	}
	r.log.LogAttrs(ctx, slog.LevelWarn, "budget backend recovered, enforcing budgets with shared counters")
	r.requestResync()
}

// requestResync asks the loop to write all totals of the current windows.
// Requests coalesce while one is pending.
func (r *RedisBudgetCounter) requestResync() {
	select {
	case r.resync <- struct{}{}:
	default:
	}
}

// run is the write loop. Every operation derives from ctx, which Stop cancels
// when its own deadline passes.
func (r *RedisBudgetCounter) run(ctx context.Context) {
	flushTicker := time.NewTicker(r.flushInterval)
	defer flushTicker.Stop()
	resyncTicker := time.NewTicker(r.resyncInterval)
	defer resyncTicker.Stop()

	for {
		select {
		case <-flushTicker.C:
			r.flush(ctx, false)
		case <-resyncTicker.C:
			r.markAllDirty()
		case <-r.resync:
			r.markAllDirty()
			r.flush(ctx, false)
		case <-r.stop:
			r.flush(ctx, true)
			return
		}
	}
}

// refreshLoop refreshes the database view until Stop is called. It runs apart
// from the write loop so that a slow database read never delays writes.
func (r *RedisBudgetCounter) refreshLoop(ctx context.Context) {
	ticker := time.NewTicker(r.refreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.refreshPersisted(ctx)
		case <-r.stop:
			return
		}
	}
}

// refreshPersisted reads the usage persisted by all instances into the
// database view. On failure the previous view stays in use.
func (r *RedisBudgetCounter) refreshPersisted(ctx context.Context) {
	opCtx, cancel := context.WithTimeout(ctx, budgetRefreshTimeout)
	defer cancel()
	expired, err := r.persisted.refresh(opCtx, r.seeder)
	if err == nil || ctx.Err() != nil {
		return
	}
	metrics.BudgetBackendErrorsTotal.WithLabelValues(budgetOpRefresh).Inc()
	r.log.LogAttrs(ctx, slog.LevelError, "budget refresh from database failed, keeping the previous view",
		slog.String("error", err.Error()),
	)
	if expired > 0 {
		r.log.LogAttrs(ctx, slog.LevelWarn, "budget refresh has been failing for too long, own usage from before is now taken as persisted",
			slog.Duration("older_than", refreshSliceMaxAge),
			slog.Int("slices", expired),
		)
	}
}

// markAllDirty schedules every own total of the current windows for writing.
func (r *RedisBudgetCounter) markAllDirty() {
	w := windowsAt(r.now())
	dayStart := w.dayStart.Unix()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.own.entries.Range(func(key, _ any) bool {
		scope := key.(string)
		u := r.own.usage(scope, w)
		if u == (WindowUsage{}) {
			return true
		}
		k := dirtyKey{scope: scope, dayStart: dayStart}
		e := r.dirty[k]
		e.at = w
		e.raise(u)
		r.dirty[k] = e
		return true
	})
}

// flush writes the totals scheduled since the last flush to Redis, in
// transactions of at most budgetWriteChunk values (a single one unless many
// scopes changed or a resync is due). Totals that could not be written are
// scheduled again. While the counter is degraded a flush only goes out when
// it is its turn to probe, unless force is set. Nothing is written while Redis
// is not permitted.
func (r *RedisBudgetCounter) flush(ctx context.Context, force bool) {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()

	r.mu.Lock()
	batch := r.dirty
	if len(batch) == 0 {
		r.mu.Unlock()
		r.probeIfDegraded(ctx)
		return
	}
	r.dirty = make(map[dirtyKey]dirtyEntry, len(batch))
	r.mu.Unlock()

	now := r.now()
	if !r.permitted() || (!force && !r.backendAllowed(now)) {
		r.reschedule(batch, now)
		return
	}

	values := make([]voidredis.BudgetValue, 0, 2*len(batch))
	for k, e := range batch {
		// Write the newest totals of the entry's windows that are still
		// live. Without this, the entry of a finished day could write an
		// older monthly total over a newer one of the same month.
		e.raise(r.own.usage(k.scope, e.at))
		batch[k] = e
		values = r.appendValues(values, k.scope, e, now)
	}
	for len(values) > 0 {
		chunk := values[:min(len(values), budgetWriteChunk)]
		values = values[len(chunk):]

		opCtx, cancel := context.WithTimeout(ctx, budgetWriteTimeout)
		err := r.client.SetBudgets(opCtx, r.instanceID, chunk)
		cancel()
		if err != nil {
			r.backendError(ctx, budgetOpFlush, err)
			// Absolute values: writing the whole batch again is harmless.
			r.reschedule(batch, now)
			return
		}
		r.backendOK(ctx)
	}
}

// probeIfDegraded checks whether Redis answers again when the counter is
// degraded and it is its turn to probe. It runs when a flush has nothing to
// write, so that an instance without traffic still notices the recovery and
// writes its totals again, instead of staying degraded until its next
// request.
func (r *RedisBudgetCounter) probeIfDegraded(ctx context.Context) {
	if !r.degraded.Load() || !r.backendAllowed(r.now()) {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, budgetReadTimeout)
	defer cancel()
	if err := r.client.Ping(opCtx); err != nil {
		r.backendError(ctx, budgetOpProbe, err)
		return
	}
	r.backendOK(ctx)
}

// appendValues appends the Redis values for the totals of one scope. Zero
// totals are skipped, and so are the totals of a window whose counter has
// outlived its grace: nobody reads it any more.
func (r *RedisBudgetCounter) appendValues(dst []voidredis.BudgetValue, scope string, e dirtyEntry, now time.Time) []voidredis.BudgetValue {
	b := bucketsOf(e.at)
	add := func(metric, bucket string, value int64, expireAt time.Time) {
		if value == 0 || !now.Before(expireAt) {
			return
		}
		dst = append(dst, voidredis.BudgetValue{
			Key:      r.client.BudgetKey(metric, bucket, scope),
			Value:    value,
			ExpireAt: expireAt,
		})
	}
	add(voidredis.BudgetMetricTokens, b.day, e.usage.Daily.Tokens, b.dayExpire)
	add(voidredis.BudgetMetricTokens, b.month, e.usage.Monthly.Tokens, b.monthExpire)
	add(voidredis.BudgetMetricCost, b.day, e.usage.Daily.CostNanos, b.dayExpire)
	add(voidredis.BudgetMetricCost, b.month, e.usage.Monthly.CostNanos, b.monthExpire)
	return dst
}

// reschedule puts totals that were not written back for the next flush,
// keeping whatever newer totals were scheduled meanwhile. Entries whose
// windows are both past their grace are dropped, which bounds the schedule
// during a long outage.
func (r *RedisBudgetCounter) reschedule(batch map[dirtyKey]dirtyEntry, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, old := range batch {
		if !now.Before(nextUTCMonth(old.at.monthStart).Add(budgetMonthGrace)) {
			continue
		}
		e, ok := r.dirty[k]
		if !ok {
			e.at = old.at
		}
		e.raise(old.usage)
		r.dirty[k] = e
	}
}
