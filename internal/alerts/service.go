package alerts

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/voidmind-io/voidllm/internal/budgetstatus"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

const (
	// defaultWorkers is the number of concurrent deliveries.
	defaultWorkers = 4
	// defaultQueueSize is the number of deliveries that may wait for a worker.
	defaultQueueSize = 256
	// maxAttempts is the number of delivery attempts per alert.
	maxAttempts = 3
	// evalTimeout bounds one evaluation pass.
	evalTimeout = 50 * time.Second
	// dbWriteTimeout bounds the bookkeeping writes of the delivery workers.
	dbWriteTimeout = 5 * time.Second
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
	// UpdateBudgetAlertEventDelivery records the outcome of a delivery.
	UpdateBudgetAlertEventDelivery(ctx context.Context, id, status string, attempts int, errCode string, sentAt time.Time) error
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
	// Currency is the ISO 4217 code of cost values.
	Currency string
	// Log is the logger; nil means slog.Default.
	Log *slog.Logger
	// Clock returns the current time; nil means time.Now. It must match the
	// clock of Counter.
	Clock func() time.Time
	// Workers is the number of delivery workers; zero means 4.
	Workers int
	// QueueSize is the delivery queue capacity; zero means 256.
	QueueSize int
	// Backoff are the waits between attempts; nil means 1s then 5s.
	Backoff []time.Duration
}

// job is one alert waiting for delivery.
type job struct {
	eventID string
	channel db.BudgetAlertChannel
	body    []byte
}

// Service evaluates budgets against the enabled alert channels and delivers
// the alerts that crossed a threshold. Evaluation is serialized by the caller's
// ticker; delivery runs on a bounded worker pool.
type Service struct {
	cfg Config
	log *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	queue    chan job
	workerWG sync.WaitGroup

	mu      sync.Mutex
	stopped bool
	tickWG  sync.WaitGroup

	seenMu sync.Mutex
	// seen remembers claims made by this process, with the end of their
	// budget window, so a threshold that stays crossed is not claimed again on
	// every pass.
	seen map[string]time.Time
}

// New returns a Service. Call Start to launch the delivery workers.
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
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueueSize
	}
	if cfg.Backoff == nil {
		cfg.Backoff = defaultBackoff
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		cfg:    cfg,
		log:    cfg.Log.With(slog.String("component", "budget_alerts")),
		ctx:    ctx,
		cancel: cancel,
		queue:  make(chan job, cfg.QueueSize),
		seen:   make(map[string]time.Time),
	}
}

// Start launches the delivery workers. It must be called once.
func (s *Service) Start() {
	for i := 0; i < s.cfg.Workers; i++ {
		s.workerWG.Add(1)
		go s.worker()
	}
}

// Stop cancels running work, waits for the workers and evaluation to return
// and marks undelivered alerts as failed. It is safe to call more than once.
func (s *Service) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.mu.Unlock()

	s.cancel()
	s.tickWG.Wait()
	s.workerWG.Wait()
	for {
		select {
		case j := <-s.queue:
			s.finish(j.eventID, db.BudgetAlertStatusFailed, 0, CodeShutdown)
		default:
			return
		}
	}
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

	ctx, cancel := context.WithTimeout(s.ctx, evalTimeout)
	defer cancel()
	s.Evaluate(ctx)
}

// Evaluate checks the budgets of every org with an enabled channel and queues
// an alert for each channel, threshold and budget that is newly crossed. It
// does nothing without the cost_reports license feature.
func (s *Service) Evaluate(ctx context.Context) {
	if s.cfg.License == nil || !license.CostBudgetsEnabled(s.cfg.License.Load()) {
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
	for _, orgID := range orgOrder {
		if ctx.Err() != nil {
			return
		}
		s.evaluateOrg(ctx, orgID, byOrg[orgID])
	}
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
				if e.Percent < float64(threshold) {
					continue
				}
				s.claim(ctx, org, ch, e, threshold)
			}
		}
	}
}

// claim records the alert for one channel and threshold and queues it when
// this process won the claim.
func (s *Service) claim(ctx context.Context, org *db.Org, ch db.BudgetAlertChannel, e budgetstatus.Entry, threshold int) {
	key := ch.ID + "|" + e.Scope + "|" + e.ScopeID + "|" + e.Metric + "|" + e.Window + "|" +
		db.FormatTimestamp(e.WindowStart) + "|" + strconv.Itoa(threshold)
	resetsAt, _ := time.Parse(time.RFC3339, e.ResetsAt)

	s.seenMu.Lock()
	_, done := s.seen[key]
	s.seenMu.Unlock()
	if done {
		return
	}

	ev := &db.BudgetAlertEvent{
		OrgID: org.ID, ChannelID: ch.ID, Scope: e.Scope, ScopeID: e.ScopeID, ScopeName: e.Name,
		Metric: e.Metric, Window: e.Window, WindowStart: e.WindowStart, Threshold: threshold,
	}
	won, err := s.cfg.Store.ClaimBudgetAlertEvent(ctx, ev)
	if err != nil {
		s.logError(ctx, "claim event", err)
		return
	}
	s.seenMu.Lock()
	s.seen[key] = resetsAt
	s.seenMu.Unlock()
	if !won {
		return
	}

	p := Payload{
		Event: EventThresholdReached,
		Org:   OrgRef{ID: org.ID, Name: org.Name},
		Scope: e.Scope, ScopeID: e.ScopeID, ScopeName: e.Name,
		Metric: e.Metric, Window: e.Window, Threshold: threshold, Percent: e.Percent,
		Used: e.Used, Limit: e.Limit, ResetsAt: e.ResetsAt,
		SentAt: s.cfg.Clock().UTC().Format(time.RFC3339),
	}
	if e.Metric == "cost" {
		p.Currency = s.cfg.Currency
	}
	body, err := BuildBody(ch.Kind, p)
	if err != nil {
		s.logError(ctx, "build payload", err)
		s.finish(ev.ID, db.BudgetAlertStatusFailed, 0, CodeInvalidURL)
		return
	}
	select {
	case s.queue <- job{eventID: ev.ID, channel: ch, body: body}:
	default:
		s.log.LogAttrs(ctx, slog.LevelWarn, "budget alert dropped, delivery queue full",
			slog.String("org_id", org.ID), slog.String("channel_id", ch.ID))
		s.finish(ev.ID, db.BudgetAlertStatusFailed, 0, CodeQueueFull)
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

// worker delivers queued alerts until the service is stopped.
func (s *Service) worker() {
	defer s.workerWG.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case j := <-s.queue:
			s.deliver(j)
		}
	}
}

// deliver sends one alert with retries and records the outcome.
func (s *Service) deliver(j job) {
	url, err := crypto.DecryptString(j.channel.URLEnc, s.cfg.EncryptionKey, URLAAD(j.channel.OrgID, j.channel.ID))
	if err != nil {
		s.log.LogAttrs(s.ctx, slog.LevelError, "budget alert: decrypt destination",
			slog.String("channel_id", j.channel.ID))
		s.finish(j.eventID, db.BudgetAlertStatusFailed, 0, CodeDecrypt)
		return
	}
	secret := ""
	if j.channel.SigningSecretEnc != "" {
		secret, err = crypto.DecryptString(j.channel.SigningSecretEnc, s.cfg.EncryptionKey, SecretAAD(j.channel.OrgID, j.channel.ID))
		if err != nil {
			s.log.LogAttrs(s.ctx, slog.LevelError, "budget alert: decrypt signing secret",
				slog.String("channel_id", j.channel.ID))
			s.finish(j.eventID, db.BudgetAlertStatusFailed, 0, CodeDecrypt)
			return
		}
	}

	var res Result
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res = s.cfg.Sender.Send(s.ctx, j.channel.Kind, url, secret, j.body)
		if res.OK {
			s.finish(j.eventID, db.BudgetAlertStatusSent, attempt, "")
			return
		}
		if s.ctx.Err() != nil {
			s.finish(j.eventID, db.BudgetAlertStatusFailed, attempt, CodeShutdown)
			return
		}
		if !res.Retryable || attempt == maxAttempts {
			s.log.LogAttrs(s.ctx, slog.LevelWarn, "budget alert delivery failed",
				slog.String("channel_id", j.channel.ID),
				slog.String("code", res.ErrorCode),
				slog.Int("attempts", attempt))
			s.finish(j.eventID, db.BudgetAlertStatusFailed, attempt, res.ErrorCode)
			return
		}
		s.finish(j.eventID, db.BudgetAlertStatusPending, attempt, res.ErrorCode)
		wait := s.backoff(attempt)
		select {
		case <-time.After(wait):
		case <-s.ctx.Done():
			s.finish(j.eventID, db.BudgetAlertStatusFailed, attempt, CodeShutdown)
			return
		}
	}
}

// backoff returns the wait after the given failed attempt (1-based).
func (s *Service) backoff(attempt int) time.Duration {
	if len(s.cfg.Backoff) == 0 {
		return 0
	}
	if attempt-1 < len(s.cfg.Backoff) {
		return s.cfg.Backoff[attempt-1]
	}
	return s.cfg.Backoff[len(s.cfg.Backoff)-1]
}

// finish records a delivery state on a context that outlives shutdown.
func (s *Service) finish(eventID, status string, attempts int, code string) {
	ctx, cancel := context.WithTimeout(context.Background(), dbWriteTimeout)
	defer cancel()
	if err := s.cfg.Store.UpdateBudgetAlertEventDelivery(ctx, eventID, status, attempts, code, s.cfg.Clock().UTC()); err != nil {
		s.logError(ctx, "update event", err)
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
