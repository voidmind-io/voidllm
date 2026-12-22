package usage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

// rollupKey identifies a unique (key, model, hour) aggregation bucket.
type rollupKey struct {
	KeyID      string
	ModelName  string
	BucketHour string
}

// piiRollupKey identifies a unique (org, team, model, type, hour) bucket of
// PII detection counts.
type piiRollupKey struct {
	OrgID      string
	TeamID     string
	ModelName  string
	PIIType    string
	BucketHour string
}

// Logger collects usage events from the proxy hot path and writes them to the
// database in batches. It is safe for concurrent use. The zero value is not
// usable; construct via NewLogger.
type Logger struct {
	events     chan Event
	database   *db.DB
	log        *slog.Logger
	batchSize  int
	interval   time.Duration
	dropOnFull bool
	done       chan struct{}
	stopped    chan struct{}               // closed by run() when it exits
	budget     ratelimit.BudgetCounter     // nil disables budget counting
	tokenRate  ratelimit.TokenRateRecorder // nil disables tokens-per-minute counting
}

// NewLogger constructs a Logger wired to the given database connection.
// cfg controls the channel buffer size, flush interval, and drop-on-full
// behaviour. log is used to report flush errors without propagating them.
// budget, when non-nil, is incremented immediately in Log() before the event
// is enqueued so that budget checks see up-to-date counts without waiting for
// the async DB flush. Pass a nil interface, not a nil pointer of a concrete
// counter type, to disable budget counting.
func NewLogger(database *db.DB, cfg config.UsageConfig, log *slog.Logger, budget ratelimit.BudgetCounter) *Logger {
	bufferSize := cfg.BufferSize
	if bufferSize <= 0 {
		bufferSize = 1000
	}
	interval := cfg.FlushInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}

	return &Logger{
		events:     make(chan Event, bufferSize),
		database:   database,
		log:        log,
		batchSize:  bufferSize,
		interval:   interval,
		dropOnFull: cfg.ShouldDropOnFull(),
		done:       make(chan struct{}),
		stopped:    make(chan struct{}),
		budget:     budget,
	}
}

// SetTokenRateRecorder wires the recorder that counts tokens per minute. It
// must be called before Log is used. A nil recorder disables
// tokens-per-minute counting.
func (l *Logger) SetTokenRateRecorder(r ratelimit.TokenRateRecorder) {
	l.tokenRate = r
}

// Start launches the background flush goroutine. It must be called exactly once
// before Log is used. Stop must be called to shut the goroutine down cleanly.
func (l *Logger) Start() {
	go l.run()
}

// Stop signals the background goroutine to stop, flushes any remaining events,
// and blocks until the goroutine has fully exited. This guarantees all buffered
// events have been flushed to the database before the caller proceeds.
func (l *Logger) Stop() {
	close(l.done)
	<-l.stopped
}

// BufferLen returns the number of events currently pending in the internal
// buffer channel. It is intended for instrumentation and does not block.
func (l *Logger) BufferLen() int {
	return len(l.events)
}

// Log enqueues an event for async persistence. When a BudgetCounter is wired
// it is incremented immediately, with the event's tokens and cost — before the
// channel send — so that in-flight budget checks see the most current totals
// without waiting for the DB flush. When the internal buffer is full and dropOnFull is true, the event is
// silently dropped rather than blocking the caller. This ensures the proxy hot
// path is never delayed by a slow DB.
func (l *Logger) Log(event Event) {
	// Cap attacker-controlled fields at a sane size before they enter
	// the buffer or the in-memory rollups map.
	event.ModelName = truncateForStorage(event.ModelName)
	event.RequestedModelName = truncateForStorage(event.RequestedModelName)
	event.PIIModelName = truncateForStorage(event.PIIModelName)

	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}

	// Increment the budget counter immediately so that subsequent budget
	// checks reflect this request even before it reaches the DB. Cost is
	// counted with the same rounding the counter uses when it is seeded from
	// the stored events; an event without a cost estimate (unpriced model)
	// counts as 0.
	if l.budget != nil && !event.PIIOnly {
		used := ratelimit.Usage{Tokens: int64(event.TotalTokens)}
		if event.CostEstimate != nil {
			used.CostNanos = money.NanosFromCost(*event.CostEstimate)
		}
		if used.Tokens > 0 || used.CostNanos > 0 {
			l.budget.Add(context.Background(), ratelimit.Scopes{
				KeyID:       event.KeyID,
				BudgetKeyID: event.BudgetKeyID,
				UserID:      event.UserID,
				TeamID:      event.TeamID,
				OrgID:       event.OrgID,
			}, used)
		}
	}

	// Count the tokens against the per-minute limits of the scopes that have
	// one. Tokens served from an upstream prompt cache are not counted.
	if l.tokenRate != nil && event.TokenRateScopes != 0 && !event.PIIOnly {
		tokens := int64(event.TotalTokens) - int64(event.CachedReadTokens)
		if tokens > 0 {
			l.tokenRate.AddTokens(ratelimit.Scopes{
				KeyID:       event.KeyID,
				BudgetKeyID: event.BudgetKeyID,
				UserID:      event.UserID,
				TeamID:      event.TeamID,
				OrgID:       event.OrgID,
			}, event.TokenRateScopes, tokens)
		}
	}

	if l.dropOnFull {
		select {
		case l.events <- event:
		default:
			l.log.LogAttrs(context.Background(), slog.LevelWarn,
				"usage logger buffer full, dropping event",
				slog.String("model", event.ModelName),
				slog.String("key_id", event.KeyID),
			)
		}
		return
	}
	l.events <- event
}

// run is the background flush loop. It accumulates events and flushes them
// either when the batch is full or when the ticker fires, whichever comes first.
// When done is closed it drains any remaining events before returning.
func (l *Logger) run() {
	defer close(l.stopped)

	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()

	batch := make([]Event, 0, l.batchSize)

	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := l.flush(batch); err != nil {
			l.log.LogAttrs(context.Background(), slog.LevelError,
				"usage flush failed",
				slog.Int("count", len(batch)),
				slog.String("error", err.Error()),
			)
		}
		batch = batch[:0]
	}

	for {
		select {
		case ev := <-l.events:
			batch = append(batch, ev)
			if len(batch) >= l.batchSize {
				flush()
			}

		case <-ticker.C:
			flush()

		case <-l.done:
			// Drain any events already in the channel before exiting.
			for {
				select {
				case ev := <-l.events:
					batch = append(batch, ev)
				default:
					flush()
					return
				}
			}
		}
	}
}

// maxModelNameLen is the maximum number of bytes stored for model name fields
// in usage_events rows. Values longer than this are truncated before persistence
// to prevent a hostile client from bloating the database via oversized model names.
const maxModelNameLen = 256

// truncateForStorage caps s to maxModelNameLen bytes. It does not split
// multi-byte UTF-8 sequences — the byte-level cap is intentional since the
// DB column is defined as TEXT and the limit is a storage budget, not a display
// limit.
func truncateForStorage(s string) string {
	if len(s) > maxModelNameLen {
		return s[:maxModelNameLen]
	}
	return s
}

// flush writes a batch of events and their hourly rollup increments to the
// database inside a single transaction, so usage_hourly never disagrees with
// usage_events. Each event receives a new UUIDv7 ID. Nullable fields (TeamID,
// UserID, ServiceAccountID, CostEstimate, TTFT_MS, TokensPerSecond) are stored
// as SQL NULL when empty or nil.
//
// Usage events are never sacrificed for a rollup: when the combined
// transaction fails, the events are retried alone in their own transaction.
// Event IDs are generated once per batch and inserted with ON CONFLICT DO
// NOTHING, so a retry after an ambiguous commit cannot duplicate events. A
// rollup that could not be written is logged at error level and counted in
// UsageRollupFailuresTotal; usage_hourly then lacks that batch while
// usage_events is complete. The PII detection counts (pii_usage_hourly) are
// written afterwards in their own transaction (see flushPII), so a failure there
// never costs a usage rollup. Only when the events cannot be stored either is
// the batch dropped and counted in UsageEventsDroppedTotal.
func (l *Logger) flush(events []Event) error {
	ctx := context.Background()
	stored := make([]Event, 0, len(events))
	for _, ev := range events {
		if !ev.PIIOnly {
			stored = append(stored, ev)
		}
	}
	var err error
	if len(stored) > 0 {
		err = l.flushEvents(ctx, stored)
	}
	l.flushPII(ctx, events)
	return err
}

// flushEvents writes events and their hourly rollups in one transaction, with
// the retry described at flush.
func (l *Logger) flushEvents(ctx context.Context, events []Event) error {
	ids := make([]string, len(events))
	for i := range events {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("usage flush: generate id: %w", err)
		}
		ids[i] = id.String()
	}

	// Aggregate the events into hourly rollup buckets. The bucket hour is
	// derived from each event's own CreatedAt (stamped when the event was
	// logged, not when the batch happened to flush), so a request made near an
	// hour boundary is bucketed by when it actually happened rather than by
	// how long it sat in the flush buffer.
	rollups := make(map[rollupKey]*db.HourlyRollup)

	for _, ev := range events {
		bucketHour := db.FormatTimestamp(ev.CreatedAt.Truncate(time.Hour))
		key := rollupKey{KeyID: ev.KeyID, ModelName: ev.ModelName, BucketHour: bucketHour}
		r, exists := rollups[key]
		if !exists {
			r = &db.HourlyRollup{
				OrgID:      ev.OrgID,
				TeamID:     ev.TeamID,
				UserID:     ev.UserID,
				KeyID:      ev.KeyID,
				ModelName:  ev.ModelName,
				BucketHour: bucketHour,
			}
			rollups[key] = r
		}
		r.RequestCount++
		r.PromptTokens += ev.PromptTokens
		r.CompletionTokens += ev.CompletionTokens
		r.TotalTokens += ev.TotalTokens
		r.CachedReadTokens += ev.CachedReadTokens
		r.CacheWriteTokens += ev.CacheWriteTokens
		if ev.CostEstimate != nil {
			r.CostSum += *ev.CostEstimate
		}
		r.DurationSumMS += float64(ev.DurationMS)
		if ev.TTFT_MS != nil {
			r.TTFTSumMS += float64(*ev.TTFT_MS)
			r.TTFTCount++
		}
	}

	// Buckets are written in a stable order so concurrent flushers cannot
	// deadlock on each other's row locks.
	keys := make([]rollupKey, 0, len(rollups))
	for k := range rollups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b rollupKey) int {
		return cmp.Or(
			cmp.Compare(a.BucketHour, b.BucketHour),
			cmp.Compare(a.KeyID, b.KeyID),
			cmp.Compare(a.ModelName, b.ModelName),
		)
	})

	err := l.database.WithTx(ctx, func(q db.Querier) error {
		if err := l.insertEvents(ctx, q, events, ids); err != nil {
			return err
		}
		for _, k := range keys {
			if err := l.database.UpsertUsageHourlyQ(ctx, q, *rollups[k]); err != nil {
				return fmt.Errorf("usage flush: upsert hourly rollup (key %s, model %s, hour %s): %w",
					k.KeyID, k.ModelName, k.BucketHour, err)
			}
		}
		return nil
	})
	if err == nil {
		return nil
	}

	eventsErr := l.database.WithTx(ctx, func(q db.Querier) error {
		return l.insertEvents(ctx, q, events, ids)
	})
	if eventsErr != nil {
		metrics.UsageEventsDroppedTotal.Add(float64(len(events)))
		return errors.Join(err, eventsErr)
	}

	metrics.UsageRollupFailuresTotal.Inc()
	l.log.LogAttrs(ctx, slog.LevelError,
		"usage rollup failed, events stored without their hourly rollup",
		slog.Int("count", len(events)),
		slog.String("error", err.Error()),
	)
	return nil
}

// insertEvents inserts events into usage_events through q under the given IDs.
// An event whose ID already exists is skipped, which makes a retry idempotent.
func (l *Logger) insertEvents(ctx context.Context, q db.Querier, events []Event, ids []string) error {
	p := l.database.Dialect().Placeholder

	query := "INSERT INTO usage_events " +
		"(id, key_id, key_type, org_id, team_id, user_id, service_account_id, " +
		"model_name, prompt_tokens, completion_tokens, total_tokens, " +
		"cached_read_tokens, cache_write_tokens, " +
		"cost_estimate, request_duration_ms, ttft_ms, tokens_per_second, status_code, request_id, " +
		"requested_model_name, created_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " +
		p(5) + ", " + p(6) + ", " + p(7) + ", " + p(8) + ", " +
		p(9) + ", " + p(10) + ", " + p(11) + ", " +
		p(12) + ", " + p(13) + ", " +
		p(14) + ", " + p(15) + ", " + p(16) + ", " + p(17) + ", " + p(18) + ", " + p(19) + ", " +
		p(20) + ", " + p(21) + ") ON CONFLICT (id) DO NOTHING"

	for i, ev := range events {
		teamID := nullableString(ev.TeamID)
		userID := nullableString(ev.UserID)
		saID := nullableString(ev.ServiceAccountID)

		_, err := q.ExecContext(ctx, query,
			ids[i],
			ev.KeyID,
			ev.KeyType,
			ev.OrgID,
			teamID,
			userID,
			saID,
			ev.ModelName,
			ev.PromptTokens,
			ev.CompletionTokens,
			ev.TotalTokens,
			ev.CachedReadTokens,
			ev.CacheWriteTokens,
			ev.CostEstimate,
			ev.DurationMS,
			ev.TTFT_MS,
			ev.TokensPerSecond,
			ev.StatusCode,
			ev.RequestID,
			ev.RequestedModelName,
			db.FormatTimestamp(ev.CreatedAt),
		)
		if err != nil {
			return fmt.Errorf("usage flush: insert event: %w", err)
		}
	}
	return nil
}

// nullableString converts an empty string to nil so it is stored as SQL NULL.
// A non-empty string is returned as-is.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// flushPII adds the PII detection counts of events to pii_usage_hourly in one
// transaction of its own, after the events and their rollups are committed. A
// failure is logged at error level and counted in PIIRollupFailuresTotal; it
// never affects the usage tables. The counts are grouped by the configured
// model name of the entry, never by the requested model id.
func (l *Logger) flushPII(ctx context.Context, events []Event) {
	rollups := make(map[piiRollupKey]*db.PIIUsageRollup)
	for _, ev := range events {
		bucketHour := db.FormatTimestamp(ev.CreatedAt.Truncate(time.Hour))
		for t, n := range ev.PIICounts {
			if n <= 0 {
				continue
			}
			label := pii.Type(t).String()
			k := piiRollupKey{OrgID: ev.OrgID, TeamID: ev.TeamID, ModelName: ev.PIIModelName, PIIType: label, BucketHour: bucketHour}
			r, ok := rollups[k]
			if !ok {
				r = &db.PIIUsageRollup{
					OrgID: ev.OrgID, TeamID: ev.TeamID, ModelName: ev.PIIModelName,
					PIIType: label, BucketHour: bucketHour,
				}
				rollups[k] = r
			}
			r.DetectionCount += n
		}
	}
	if len(rollups) == 0 {
		return
	}
	keys := make([]piiRollupKey, 0, len(rollups))
	for k := range rollups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b piiRollupKey) int {
		return cmp.Or(
			cmp.Compare(a.BucketHour, b.BucketHour),
			cmp.Compare(a.OrgID, b.OrgID),
			cmp.Compare(a.TeamID, b.TeamID),
			cmp.Compare(a.ModelName, b.ModelName),
			cmp.Compare(a.PIIType, b.PIIType),
		)
	})
	err := l.database.WithTx(ctx, func(q db.Querier) error {
		for _, k := range keys {
			if err := l.database.UpsertPIIUsageHourlyQ(ctx, q, *rollups[k]); err != nil {
				return fmt.Errorf("upsert pii rollup (type %s, hour %s): %w", k.PIIType, k.BucketHour, err)
			}
		}
		return nil
	})
	if err != nil {
		metrics.PIIRollupFailuresTotal.Inc()
		l.log.LogAttrs(ctx, slog.LevelError, "pii usage rollup failed",
			slog.Int("buckets", len(keys)),
			slog.String("error", err.Error()),
		)
	}
}
