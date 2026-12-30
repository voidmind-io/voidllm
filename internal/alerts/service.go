// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package alerts

import (
	"context"
	"errors"
	"log/slog"
	neturl "net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/budgetstatus"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/internal/recovery"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

const (
	// defaultWorkers is the number of concurrent deliveries.
	defaultWorkers = 4
	// maxAttempts is the number of delivery attempts per alert.
	maxAttempts = 3
	// evalTimeout bounds one evaluation pass.
	evalTimeout = 50 * time.Second
	// dbWriteTimeout bounds the bookkeeping writes of the dispatcher.
	dbWriteTimeout = 5 * time.Second
	// defaultPollInterval is how often the dispatcher looks for due alerts
	// when it is not woken by a new claim.
	defaultPollInterval = 5 * time.Second
	// defaultLease is how long a leased alert is reserved for its holder. It
	// exceeds the longest single delivery attempt, so a live holder never
	// loses its lease, while a crashed one is replaced within a minute.
	defaultLease = 60 * time.Second
	// defaultShutdownGrace is how long Stop lets in-flight deliveries finish.
	defaultShutdownGrace = 5 * time.Second
	// codeInvalidPayload is recorded when the stored payload cannot be read.
	codeInvalidPayload = "invalid_payload"
	// codeAttemptsExhausted is recorded when an alert used all attempts without
	// an outcome being recorded, for example because the process died.
	codeAttemptsExhausted = "attempts_exhausted"
	// codeChannelLoad is recorded when the channel could not be loaded.
	codeChannelLoad = "channel_load"
	// codeDeliveryFailed is recorded when the delivery itself failed.
	codeDeliveryFailed = "delivery_failed"
)

// defaultBackoff are the waits before the second and third attempt.
var defaultBackoff = []time.Duration{time.Second, 5 * time.Second}

// Store is the database access the Service needs. *db.DB implements it.
type Store interface {
	budgetstatus.Store
	// ListEnabledBudgetAlertChannels returns the enabled channels of all orgs.
	ListEnabledBudgetAlertChannels(ctx context.Context) ([]db.BudgetAlertChannel, error)
	// ClaimBudgetAlertEvent records an alert and reports whether the caller
	// inserted it first.
	ClaimBudgetAlertEvent(ctx context.Context, e *db.BudgetAlertEvent) (bool, error)
	// LeaseDueBudgetAlertEvent leases one due pending alert for token.
	LeaseDueBudgetAlertEvent(ctx context.Context, token string, now time.Time, lease time.Duration) (*db.BudgetAlertEvent, error)
	// RenewBudgetAlertEventLease extends the lease and counts an attempt.
	RenewBudgetAlertEventLease(ctx context.Context, id, token string, now time.Time, lease time.Duration) (bool, error)
	// CompleteBudgetAlertEvent records the outcome of an attempt.
	CompleteBudgetAlertEvent(ctx context.Context, id, owner, status string, attempts int, errCode string, nextAttempt, sentAt time.Time) (bool, error)
	// ReleaseBudgetAlertEventLease frees the lease of an undelivered alert.
	ReleaseBudgetAlertEventLease(ctx context.Context, id, token string, attempts int) error
	// GetBudgetAlertChannelForDelivery returns the current active channel.
	GetBudgetAlertChannelForDelivery(ctx context.Context, id string) (*db.BudgetAlertChannel, error)
}

// Config holds the dependencies of a Service.
type Config struct {
	// Store is the database. Required.
	Store Store
	// Counter provides the budget usage. Nil reports zero usage.
	Counter ratelimit.BudgetCounter
	// License gates the feature. Required.
	License *license.Holder
	// EncryptionKey decrypts channel URLs and signing secrets.
	EncryptionKey []byte
	// Sender delivers the alerts. Required.
	Sender *Sender
	// Log is the logger; nil means slog.Default.
	Log *slog.Logger
	// Clock returns the current time; nil means time.Now. It must match the
	// clock of Counter.
	Clock func() time.Time
	// Workers is the number of concurrent deliveries; zero means 4.
	Workers int
	// Backoff are the waits between attempts; nil means 1s then 5s.
	Backoff []time.Duration
	// PollInterval is how often due alerts are looked up; zero means 5s.
	PollInterval time.Duration
	// Lease is how long a leased alert is reserved; zero means 60s.
	Lease time.Duration
	// ShutdownGrace is how long Stop lets in-flight deliveries finish; zero
	// means 5s.
	ShutdownGrace time.Duration
	// AllowPrivateDestinations permits plain http destinations. It is
	// checked again when sending, so turning the setting off stops delivery
	// to channels that were saved while it was on.
	AllowPrivateDestinations bool
}

// Service evaluates budgets against the enabled alert channels and delivers
// the alerts that crossed a threshold. Evaluation only records ("claims")
// alerts in the database; a dispatcher leases due alerts from there and hands
// them to a bounded set of workers. Because the database is the queue, a crash
// or restart loses nothing and any instance can deliver what another left.
type Service struct {
	cfg      Config
	log      *slog.Logger
	instance string

	// pickCtx stops evaluation and the picking of new alerts; sendCtx also
	// aborts deliveries that are still running after the shutdown grace.
	pickCtx    context.Context
	pickCancel context.CancelFunc
	sendCtx    context.Context
	sendCancel context.CancelFunc

	wake     chan struct{}
	workerWG sync.WaitGroup

	mu      sync.Mutex
	stopped bool
	tickWG  sync.WaitGroup
	// resume is the index in the org order the next evaluation starts at, so
	// a slow org cannot starve the orgs behind it.
	resume int

	seenMu sync.Mutex
	// seen remembers claims made by this process, with the end of their
	// budget window, so a threshold that stays crossed is not claimed again on
	// every pass. The database stays authoritative.
	seen map[string]time.Time
}

// New returns a Service. Call Start to launch it.
func New(cfg Config) *Service {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Workers <= 0 {
		cfg.Workers = defaultWorkers
	}
	if cfg.Backoff == nil {
		cfg.Backoff = defaultBackoff
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultPollInterval
	}
	if cfg.Lease <= 0 {
		cfg.Lease = defaultLease
	}
	if cfg.ShutdownGrace <= 0 {
		cfg.ShutdownGrace = defaultShutdownGrace
	}
	pickCtx, pickCancel := context.WithCancel(context.Background())
	sendCtx, sendCancel := context.WithCancel(context.Background())
	return &Service{
		cfg:        cfg,
		log:        cfg.Log.With(slog.String("component", "budget_alerts")),
		instance:   uuid.NewString(),
		pickCtx:    pickCtx,
		pickCancel: pickCancel,
		sendCtx:    sendCtx,
		sendCancel: sendCancel,
		wake:       make(chan struct{}, cfg.Workers),
		seen:       make(map[string]time.Time),
	}
}

// Start launches the delivery workers and runs one
// evaluation right away, so a restart does not wait a full interval. It must
// be called once.
func (s *Service) Start() {
	for i := 0; i < s.cfg.Workers; i++ {
		s.workerWG.Add(1)
		go s.worker()
	}
	go s.Tick()
}

// Stop stops evaluating and picking alerts, lets in-flight deliveries finish
// for the shutdown grace, then aborts them. Alerts that were leased but not
// delivered are released for another dispatcher, without counting an attempt.
// It is safe to call more than once.
func (s *Service) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.mu.Unlock()

	s.pickCancel()
	s.tickWG.Wait()

	done := make(chan struct{})
	go func() {
		s.workerWG.Wait()
		close(done)
	}()
	timer := time.NewTimer(s.cfg.ShutdownGrace)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		s.sendCancel()
		<-done
	}
	s.sendCancel()
}

// Tick runs one evaluation pass with a timeout. It does nothing after Stop.
// It is meant to be called from a ticker.
func (s *Service) Tick() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.tickWG.Add(1)
	s.mu.Unlock()
	defer s.tickWG.Done()

	ctx, cancel := context.WithTimeout(s.pickCtx, evalTimeout)
	defer cancel()
	s.Evaluate(ctx)
}

// Evaluate checks the budgets of every org with an enabled channel and records
// an alert for each channel, threshold and budget that is newly crossed. It
// does nothing without the cost_reports license feature. Orgs are visited
// starting where the previous pass stopped.
func (s *Service) Evaluate(ctx context.Context) {
	if !s.licensed() {
		return
	}
	channels, err := s.cfg.Store.ListEnabledBudgetAlertChannels(ctx)
	if err != nil {
		s.logError(ctx, "list channels", err)
		return
	}
	if len(channels) == 0 {
		return
	}
	s.pruneSeen()

	byOrg := make(map[string][]db.BudgetAlertChannel)
	var orgOrder []string
	for _, ch := range channels {
		if _, ok := byOrg[ch.OrgID]; !ok {
			orgOrder = append(orgOrder, ch.OrgID)
		}
		byOrg[ch.OrgID] = append(byOrg[ch.OrgID], ch)
	}
	n := len(orgOrder)
	s.mu.Lock()
	start := s.resume % n
	s.mu.Unlock()
	for i := 0; i < n; i++ {
		idx := (start + i) % n
		if ctx.Err() != nil {
			s.setResume(idx)
			return
		}
		s.evaluateOrg(ctx, orgOrder[idx], byOrg[orgOrder[idx]])
	}
	s.setResume(start + 1)
}

// setResume records where the next evaluation pass starts.
func (s *Service) setResume(i int) {
	s.mu.Lock()
	s.resume = i
	s.mu.Unlock()
}

// licensed reports whether the license covers budget alerts.
func (s *Service) licensed() bool {
	return s.cfg.License != nil && license.CostBudgetsEnabled(s.cfg.License.Load())
}

// evaluateOrg computes the budgets of one org and claims the alerts that are
// due for its channels.
func (s *Service) evaluateOrg(ctx context.Context, orgID string, channels []db.BudgetAlertChannel) {
	org, err := s.cfg.Store.GetOrg(ctx, orgID)
	if err != nil {
		s.logError(ctx, "load org", err)
		return
	}
	subjects, err := budgetstatus.LoadSubjects(ctx, s.cfg.Store, orgID, budgetstatus.Visibility{All: true})
	if err != nil {
		s.logError(ctx, "load budgets", err)
		return
	}
	entries, err := budgetstatus.Compute(ctx, s.cfg.Counter, subjects, s.cfg.Clock)
	if err != nil {
		s.logError(ctx, "compute usage", err)
		return
	}

	for _, e := range entries {
		for _, ch := range channels {
			if len(ch.Scopes) > 0 && !slices.Contains(ch.Scopes, e.Scope) {
				continue
			}
			for _, threshold := range ch.Thresholds {
				if !e.Reached(threshold) {
					continue
				}
				s.claim(ctx, org, ch, e, threshold)
			}
		}
	}
}

// claim records the alert for one channel and threshold. Recording it is what
// queues it: the dispatcher delivers pending rows.
func (s *Service) claim(ctx context.Context, org *db.Org, ch db.BudgetAlertChannel, e budgetstatus.Entry, threshold int) {
	key := ch.ID + "|" + e.Scope + "|" + e.DedupeID + "|" + e.Metric + "|" + e.Window + "|" +
		db.FormatTimestamp(e.WindowStart) + "|" + strconv.Itoa(threshold)
	resetsAt, _ := time.Parse(time.RFC3339, e.ResetsAt)

	s.seenMu.Lock()
	_, done := s.seen[key]
	s.seenMu.Unlock()
	if done {
		return
	}

	id, err := uuid.NewV7()
	if err != nil {
		s.logError(ctx, "generate event id", err)
		return
	}
	// Names are capped in the stored snapshot itself, so what is kept and
	// what is sent are bounded alike.
	scopeName := truncate(e.AlertName, maxNameRunes)
	p := Payload{
		ID: id.String(), Event: EventThresholdReached,
		Org:   OrgRef{ID: org.ID, Name: truncate(org.Name, maxNameRunes)},
		Scope: e.Scope, ScopeID: e.ScopeID, ScopeName: scopeName,
		Metric: e.Metric, Window: e.Window, Threshold: threshold, Percent: e.Percent,
		Used: e.Used, Limit: e.Limit, ResetsAt: e.ResetsAt,
		SentAt: s.cfg.Clock().UTC().Format(time.RFC3339),
	}
	if e.Metric == "cost" {
		p.Currency = money.Currency
	}
	raw, err := jsonx.Marshal(p)
	if err != nil {
		s.logError(ctx, "encode payload", err)
		return
	}
	ev := &db.BudgetAlertEvent{
		ID: id.String(), OrgID: org.ID, ChannelID: ch.ID, Scope: e.Scope, ScopeID: e.DedupeID, ScopeName: scopeName,
		Metric: e.Metric, Window: e.Window, WindowStart: e.WindowStart, Threshold: threshold, Payload: string(raw),
		NextAttemptAt: s.cfg.Clock().UTC(),
	}
	won, err := s.cfg.Store.ClaimBudgetAlertEvent(ctx, ev)
	if err != nil {
		s.logError(ctx, "claim event", err)
		return
	}
	s.seenMu.Lock()
	s.seen[key] = resetsAt
	s.seenMu.Unlock()
	if won {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// pruneSeen forgets claims whose budget window has ended.
func (s *Service) pruneSeen() {
	now := s.cfg.Clock()
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	for k, resetsAt := range s.seen {
		if !resetsAt.After(now) {
			delete(s.seen, k)
		}
	}
}

// worker leases one due alert at a time, only when it is ready to process it,
// until the service is stopped. Leasing never runs ahead of the workers, so a
// lease cannot expire while its alert waits in a queue.
func (s *Service) worker() {
	defer s.workerWG.Done()
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	for {
		for s.pickCtx.Err() == nil {
			token := s.instance + ":" + uuid.NewString()
			ev, err := s.cfg.Store.LeaseDueBudgetAlertEvent(s.pickCtx, token, s.cfg.Clock(), s.cfg.Lease)
			if err != nil {
				s.logError(s.pickCtx, "lease event", err)
			}
			if ev == nil {
				break
			}
			// More may be due: let an idle worker look too.
			select {
			case s.wake <- struct{}{}:
			default:
			}
			// A delivery that fails this way counts as an attempt, also when it
			// failed before the request, so it cannot repeat without end. The
			// count never passes the maximum, and an outcome that was recorded
			// already stays as it is.
			if !recovery.Run(s.log, "alerts.delivery", func() { s.deliver(ev, token) }) {
				recovery.Run(s.log, "alerts.delivery", func() {
					s.failAttempt(ev, token, min(ev.Attempts+1, maxAttempts), codeDeliveryFailed)
				})
			}
		}
		select {
		case <-s.pickCtx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
	}
}

// deliver sends one leased alert using the channel as it is now, and records
// the outcome: sent, failed, cancelled, or rescheduled with a backoff. The
// attempt is counted in the database before the request is made.
func (s *Service) deliver(ev *db.BudgetAlertEvent, token string) {
	ctx := s.sendCtx
	prior := ev.Attempts
	attempts := prior + 1
	if prior >= maxAttempts {
		// A holder died after counting its last attempt: never send again.
		s.complete(ev, token, db.BudgetAlertStatusFailed, prior, codeAttemptsExhausted, time.Time{})
		return
	}

	ch, err := s.cfg.Store.GetBudgetAlertChannelForDelivery(ctx, ev.ChannelID)
	switch {
	case errors.Is(err, db.ErrNotFound):
		s.complete(ev, token, db.BudgetAlertStatusCancelled, prior, CodeChannelUnavailable, time.Time{})
		return
	case err != nil:
		if ctx.Err() != nil {
			s.release(ev, token, prior)
			return
		}
		// A channel that cannot be loaded counts as an attempt, so a
		// persistent failure ends instead of cycling forever.
		s.logError(ctx, "load channel", err)
		s.failAttempt(ev, token, attempts, codeChannelLoad)
		return
	case !ch.Enabled:
		s.complete(ev, token, db.BudgetAlertStatusCancelled, prior, CodeChannelUnavailable, time.Time{})
		return
	}
	if _, err := s.cfg.Store.GetOrg(ctx, ev.OrgID); errors.Is(err, db.ErrNotFound) {
		s.complete(ev, token, db.BudgetAlertStatusCancelled, prior, CodeChannelUnavailable, time.Time{})
		return
	} else if err != nil {
		if ctx.Err() != nil {
			s.release(ev, token, prior)
			return
		}
		s.logError(ctx, "load org", err)
		s.failAttempt(ev, token, attempts, codeChannelLoad)
		return
	}
	if !s.licensed() {
		s.complete(ev, token, db.BudgetAlertStatusCancelled, prior, CodeUnlicensed, time.Time{})
		return
	}

	url, err := crypto.DecryptString(ch.URLEnc, s.cfg.EncryptionKey, URLAAD(ch.OrgID, ch.ID))
	if err != nil {
		s.log.LogAttrs(ctx, slog.LevelError, "budget alert: decrypt destination", slog.String("channel_id", ch.ID))
		s.complete(ev, token, db.BudgetAlertStatusFailed, prior, CodeDecrypt, time.Time{})
		return
	}
	if !s.schemeAllowed(url) {
		s.complete(ev, token, db.BudgetAlertStatusFailed, prior, CodeBlocked, time.Time{})
		return
	}
	secret := ""
	if ch.SigningSecretEnc != "" {
		secret, err = crypto.DecryptString(ch.SigningSecretEnc, s.cfg.EncryptionKey, SecretAAD(ch.OrgID, ch.ID))
		if err != nil {
			s.log.LogAttrs(ctx, slog.LevelError, "budget alert: decrypt signing secret", slog.String("channel_id", ch.ID))
			s.complete(ev, token, db.BudgetAlertStatusFailed, prior, CodeDecrypt, time.Time{})
			return
		}
	}
	var p Payload
	if err := jsonx.Unmarshal([]byte(ev.Payload), &p); err != nil {
		s.complete(ev, token, db.BudgetAlertStatusFailed, prior, codeInvalidPayload, time.Time{})
		return
	}
	// An alert queued by an earlier version may name another currency.
	if p.Currency != "" {
		p.Currency = money.Currency
	}
	body, err := BuildBody(ch.Kind, p)
	if err != nil {
		s.complete(ev, token, db.BudgetAlertStatusFailed, prior, codeInvalidPayload, time.Time{})
		return
	}

	if ctx.Err() != nil || s.pickCtx.Err() != nil {
		s.release(ev, token, prior)
		return
	}
	// Renew the lease and count the attempt right before the request. If the
	// lease was lost meanwhile (expired and taken over), do not send at all.
	ok, err := s.cfg.Store.RenewBudgetAlertEventLease(ctx, ev.ID, token, s.cfg.Clock(), s.cfg.Lease)
	if err != nil {
		s.logError(ctx, "renew lease", err)
		s.release(ev, token, prior)
		return
	}
	if !ok {
		return
	}

	res := s.cfg.Sender.Send(ctx, Request{Kind: ch.Kind, URL: url, Secret: secret, EventID: ev.ID, Body: body})
	if res.OK {
		s.complete(ev, token, db.BudgetAlertStatusSent, attempts, "", time.Time{})
		return
	}
	if ctx.Err() != nil {
		// Aborted by shutdown: the attempt did not really happen.
		s.release(ev, token, prior)
		return
	}
	if !res.Retryable || attempts >= maxAttempts {
		s.log.LogAttrs(ctx, slog.LevelWarn, "budget alert delivery failed",
			slog.String("channel_id", ch.ID), slog.String("code", res.ErrorCode), slog.Int("attempts", attempts))
		s.complete(ev, token, db.BudgetAlertStatusFailed, attempts, res.ErrorCode, time.Time{})
		return
	}
	s.complete(ev, token, db.BudgetAlertStatusPending, attempts, res.ErrorCode, s.cfg.Clock().Add(max(s.backoff(attempts), res.RetryAfter)))
}

// failAttempt records a failed attempt that did not reach the destination:
// it ends as failed after the last attempt, otherwise it is retried later.
func (s *Service) failAttempt(ev *db.BudgetAlertEvent, token string, attempts int, code string) {
	if attempts >= maxAttempts {
		s.complete(ev, token, db.BudgetAlertStatusFailed, attempts, code, time.Time{})
		return
	}
	s.complete(ev, token, db.BudgetAlertStatusPending, attempts, code, s.cfg.Clock().Add(s.backoff(attempts)))
}

// schemeAllowed reports whether rawURL may be requested: https always, plain
// http only when private destinations are allowed.
func (s *Service) schemeAllowed(rawURL string) bool {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && s.cfg.AllowPrivateDestinations)
}

// backoff returns the wait after the given failed attempt (1-based).
func (s *Service) backoff(attempt int) time.Duration {
	if len(s.cfg.Backoff) == 0 {
		return 0
	}
	return s.cfg.Backoff[min(attempt-1, len(s.cfg.Backoff)-1)]
}

// complete records an outcome on a context that outlives shutdown. It only
// applies while this lease token still holds the event.
func (s *Service) complete(ev *db.BudgetAlertEvent, token, status string, attempts int, code string, next time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), dbWriteTimeout)
	defer cancel()
	if _, err := s.cfg.Store.CompleteBudgetAlertEvent(ctx, ev.ID, token, status, attempts, code, next, s.cfg.Clock().UTC()); err != nil {
		s.logError(ctx, "complete event", err)
	}
}

// release frees the lease of an alert this instance did not deliver and
// resets its attempt counter to attempts.
func (s *Service) release(ev *db.BudgetAlertEvent, token string, attempts int) {
	ctx, cancel := context.WithTimeout(context.Background(), dbWriteTimeout)
	defer cancel()
	if err := s.cfg.Store.ReleaseBudgetAlertEventLease(ctx, ev.ID, token, attempts); err != nil {
		s.logError(ctx, "release lease", err)
	}
}

// logError logs an internal failure. Errors from the database layer carry no
// destination URLs or payloads.
func (s *Service) logError(ctx context.Context, msg string, err error) {
	if ctx.Err() != nil {
		return
	}
	s.log.LogAttrs(ctx, slog.LevelError, "budget alerts: "+msg, slog.String("error", err.Error()))
}
