package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// MaxBudgetAlertChannelsPerOrg is the number of active alert channels one
// organization may have.
const MaxBudgetAlertChannelsPerOrg = 10

// Budget alert event delivery states.
const (
	// BudgetAlertStatusPending marks an event that is claimed but not yet
	// delivered.
	BudgetAlertStatusPending = "pending"
	// BudgetAlertStatusSent marks a delivered event.
	BudgetAlertStatusSent = "sent"
	// BudgetAlertStatusFailed marks an event whose delivery was given up.
	BudgetAlertStatusFailed = "failed"
)

// budgetAlertChannelColumns is the ordered column list of every
// budget_alert_channels SELECT; it must match scanBudgetAlertChannel.
const budgetAlertChannelColumns = "id, org_id, name, kind, url_enc, signing_secret_enc, " +
	"thresholds, scopes, enabled, created_at, updated_at"

// BudgetAlertChannel is a delivery target for budget alerts of one org.
type BudgetAlertChannel struct {
	// ID is the UUIDv7 primary key.
	ID string
	// OrgID is the owning organization.
	OrgID string
	// Name is the display name.
	Name string
	// Kind is "webhook", "slack" or "teams".
	Kind string
	// URLEnc is the AES-256-GCM ciphertext of the destination URL.
	URLEnc string
	// SigningSecretEnc is the AES-256-GCM ciphertext of the HMAC signing
	// secret; empty for kinds that do not sign.
	SigningSecretEnc string
	// Thresholds are the percentages that trigger an alert, ascending.
	Thresholds []int
	// Scopes restricts the alerts to these scope kinds; empty means all.
	Scopes []string
	// Enabled controls whether the channel receives alerts.
	Enabled bool
	// CreatedAt is the creation time (UTC).
	CreatedAt string
	// UpdatedAt is the last modification time (UTC).
	UpdatedAt string
}

// BudgetAlertChannelParams holds the writable fields of a channel. URLEnc and
// SigningSecretEnc must already be encrypted by the caller.
type BudgetAlertChannelParams struct {
	// ID is the channel ID; only used by CreateBudgetAlertChannel and must
	// match the ID the secrets were encrypted for.
	ID string
	// Name is the display name.
	Name string
	// Kind is "webhook", "slack" or "teams"; ignored on update.
	Kind string
	// URLEnc is the encrypted destination URL.
	URLEnc string
	// SigningSecretEnc is the encrypted signing secret or "".
	SigningSecretEnc string
	// Thresholds are the alert percentages.
	Thresholds []int
	// Scopes are the scope kinds to alert for; empty means all.
	Scopes []string
	// Enabled controls whether the channel receives alerts.
	Enabled bool
}

// BudgetAlertEvent is one fired alert: the dedupe claim and the delivery
// history.
type BudgetAlertEvent struct {
	// ID is the UUIDv7 primary key.
	ID string
	// OrgID is the owning organization.
	OrgID string
	// ChannelID is the channel the alert is delivered to.
	ChannelID string
	// ChannelName is the channel's current name; only set by
	// ListBudgetAlertEvents.
	ChannelName string
	// Scope is "org", "team", "user" or "key".
	Scope string
	// ScopeID is the ID of the budgeted subject.
	ScopeID string
	// ScopeName is the subject's display name when the alert fired.
	ScopeName string
	// Metric is "tokens" or "cost".
	Metric string
	// Window is "daily" or "monthly".
	Window string
	// WindowStart is the start of the budget window the alert belongs to.
	WindowStart time.Time
	// Threshold is the percentage that was reached.
	Threshold int
	// Status is pending, sent or failed.
	Status string
	// Attempts is the number of delivery attempts made.
	Attempts int
	// LastErrorCode is a static error code of the last failed attempt.
	LastErrorCode string
	// CreatedAt is the claim time (UTC).
	CreatedAt string
	// SentAt is the delivery time (UTC); empty until sent.
	SentAt string
}

// scanBudgetAlertChannel scans one row selected with budgetAlertChannelColumns.
func scanBudgetAlertChannel(sc interface{ Scan(dest ...any) error }) (*BudgetAlertChannel, error) {
	var ch BudgetAlertChannel
	var thresholds, scopes string
	var enabled int
	if err := sc.Scan(&ch.ID, &ch.OrgID, &ch.Name, &ch.Kind, &ch.URLEnc, &ch.SigningSecretEnc,
		&thresholds, &scopes, &enabled, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
		return nil, err
	}
	if err := jsonx.Unmarshal([]byte(thresholds), &ch.Thresholds); err != nil {
		return nil, fmt.Errorf("decode thresholds: %w", err)
	}
	if err := jsonx.Unmarshal([]byte(scopes), &ch.Scopes); err != nil {
		return nil, fmt.Errorf("decode scopes: %w", err)
	}
	ch.Enabled = enabled != 0
	return &ch, nil
}

// encodeBudgetAlertLists JSON-encodes the thresholds and scopes of p.
func encodeBudgetAlertLists(p BudgetAlertChannelParams) (thresholds, scopes string, err error) {
	t := p.Thresholds
	if t == nil {
		t = []int{}
	}
	s := p.Scopes
	if s == nil {
		s = []string{}
	}
	tb, err := jsonx.Marshal(t)
	if err != nil {
		return "", "", fmt.Errorf("encode thresholds: %w", err)
	}
	sb, err := jsonx.Marshal(s)
	if err != nil {
		return "", "", fmt.Errorf("encode scopes: %w", err)
	}
	return string(tb), string(sb), nil
}

// CreateBudgetAlertChannel inserts a channel and returns the stored row.
func (d *DB) CreateBudgetAlertChannel(ctx context.Context, orgID string, p BudgetAlertChannelParams) (*BudgetAlertChannel, error) {
	thresholds, scopes, err := encodeBudgetAlertLists(p)
	if err != nil {
		return nil, fmt.Errorf("CreateBudgetAlertChannel: %w", err)
	}
	now := FormatTimestamp(time.Now())
	q := d.newQueryArgs()
	query := "INSERT INTO budget_alert_channels (" + budgetAlertChannelColumns + ") VALUES (" +
		q.bind(p.ID) + ", " + q.bind(orgID) + ", " + q.bind(p.Name) + ", " + q.bind(p.Kind) + ", " +
		q.bind(p.URLEnc) + ", " + q.bind(p.SigningSecretEnc) + ", " + q.bind(thresholds) + ", " +
		q.bind(scopes) + ", " + q.bind(boolToInt(p.Enabled)) + ", " + q.bind(now) + ", " + q.bind(now) + ")"
	if _, err := d.sql.ExecContext(ctx, query, q.args...); err != nil {
		return nil, fmt.Errorf("CreateBudgetAlertChannel: %w", translateError(err))
	}
	return d.GetBudgetAlertChannel(ctx, orgID, p.ID)
}

// GetBudgetAlertChannel returns an active channel of the org, or ErrNotFound.
func (d *DB) GetBudgetAlertChannel(ctx context.Context, orgID, id string) (*BudgetAlertChannel, error) {
	q := d.newQueryArgs()
	query := "SELECT " + budgetAlertChannelColumns + " FROM budget_alert_channels" +
		" WHERE id = " + q.bind(id) + " AND org_id = " + q.bind(orgID) + " AND deleted_at IS NULL"
	ch, err := scanBudgetAlertChannel(d.sql.QueryRowContext(ctx, query, q.args...))
	if err != nil {
		return nil, fmt.Errorf("GetBudgetAlertChannel %s: %w", id, translateError(err))
	}
	return ch, nil
}

// ListBudgetAlertChannels returns the active channels of an org, oldest first.
func (d *DB) ListBudgetAlertChannels(ctx context.Context, orgID string) ([]BudgetAlertChannel, error) {
	q := d.newQueryArgs()
	query := "SELECT " + budgetAlertChannelColumns + " FROM budget_alert_channels" +
		" WHERE org_id = " + q.bind(orgID) + " AND deleted_at IS NULL ORDER BY id ASC"
	return d.queryBudgetAlertChannels(ctx, "ListBudgetAlertChannels", query, q.args)
}

// ListEnabledBudgetAlertChannels returns the enabled, active channels of every
// org, ordered by org then ID. The per-org cap keeps the result small.
func (d *DB) ListEnabledBudgetAlertChannels(ctx context.Context) ([]BudgetAlertChannel, error) {
	query := "SELECT " + budgetAlertChannelColumns + " FROM budget_alert_channels" +
		" WHERE enabled = 1 AND deleted_at IS NULL ORDER BY org_id ASC, id ASC"
	return d.queryBudgetAlertChannels(ctx, "ListEnabledBudgetAlertChannels", query, nil)
}

// queryBudgetAlertChannels runs a channel SELECT and scans every row.
func (d *DB) queryBudgetAlertChannels(ctx context.Context, op, query string, args []any) ([]BudgetAlertChannel, error) {
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s query: %w", op, err)
	}
	defer rows.Close()

	var out []BudgetAlertChannel
	for rows.Next() {
		ch, err := scanBudgetAlertChannel(rows)
		if err != nil {
			return nil, fmt.Errorf("%s scan: %w", op, err)
		}
		out = append(out, *ch)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s rows: %w", op, err)
	}
	return out, nil
}

// CountBudgetAlertChannels returns the number of active channels of an org.
func (d *DB) CountBudgetAlertChannels(ctx context.Context, orgID string) (int, error) {
	q := d.newQueryArgs()
	query := "SELECT COUNT(*) FROM budget_alert_channels WHERE org_id = " + q.bind(orgID) + " AND deleted_at IS NULL"
	var n int
	if err := d.sql.QueryRowContext(ctx, query, q.args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("CountBudgetAlertChannels: %w", err)
	}
	return n, nil
}

// UpdateBudgetAlertChannel overwrites the writable fields of an active channel
// and returns the stored row, or ErrNotFound.
func (d *DB) UpdateBudgetAlertChannel(ctx context.Context, orgID, id string, p BudgetAlertChannelParams) (*BudgetAlertChannel, error) {
	thresholds, scopes, err := encodeBudgetAlertLists(p)
	if err != nil {
		return nil, fmt.Errorf("UpdateBudgetAlertChannel: %w", err)
	}
	q := d.newQueryArgs()
	query := "UPDATE budget_alert_channels SET name = " + q.bind(p.Name) +
		", url_enc = " + q.bind(p.URLEnc) +
		", signing_secret_enc = " + q.bind(p.SigningSecretEnc) +
		", thresholds = " + q.bind(thresholds) +
		", scopes = " + q.bind(scopes) +
		", enabled = " + q.bind(boolToInt(p.Enabled)) +
		", updated_at = " + q.bind(FormatTimestamp(time.Now())) +
		" WHERE id = " + q.bind(id) + " AND org_id = " + q.bind(orgID) + " AND deleted_at IS NULL"
	res, err := d.sql.ExecContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("UpdateBudgetAlertChannel %s: %w", id, translateError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("UpdateBudgetAlertChannel %s rows affected: %w", id, err)
	}
	if n == 0 {
		return nil, fmt.Errorf("UpdateBudgetAlertChannel %s: %w", id, ErrNotFound)
	}
	return d.GetBudgetAlertChannel(ctx, orgID, id)
}

// DeleteBudgetAlertChannel soft-deletes an active channel, or returns
// ErrNotFound.
func (d *DB) DeleteBudgetAlertChannel(ctx context.Context, orgID, id string) error {
	now := FormatTimestamp(time.Now())
	q := d.newQueryArgs()
	query := "UPDATE budget_alert_channels SET deleted_at = " + q.bind(now) + ", enabled = 0, updated_at = " + q.bind(now) +
		" WHERE id = " + q.bind(id) + " AND org_id = " + q.bind(orgID) + " AND deleted_at IS NULL"
	res, err := d.sql.ExecContext(ctx, query, q.args...)
	if err != nil {
		return fmt.Errorf("DeleteBudgetAlertChannel %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("DeleteBudgetAlertChannel %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("DeleteBudgetAlertChannel %s: %w", id, ErrNotFound)
	}
	return nil
}

// ClaimBudgetAlertEvent records e as pending unless an event with the same
// (channel, scope, scope id, metric, window, window start, threshold) exists.
// It reports whether this call inserted the row; only the caller that gets
// true may deliver the alert. e.ID and e.CreatedAt are generated here.
func (d *DB) ClaimBudgetAlertEvent(ctx context.Context, e *BudgetAlertEvent) (bool, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return false, fmt.Errorf("ClaimBudgetAlertEvent: generate id: %w", err)
	}
	e.ID = id.String()
	e.CreatedAt = FormatTimestamp(time.Now())
	e.Status = BudgetAlertStatusPending

	q := d.newQueryArgs()
	query := "INSERT INTO budget_alert_events (id, org_id, channel_id, scope, scope_id, scope_name, metric, " +
		"budget_window, window_start, threshold, status, attempts, last_error_code, created_at) VALUES (" +
		q.bind(e.ID) + ", " + q.bind(e.OrgID) + ", " + q.bind(e.ChannelID) + ", " + q.bind(e.Scope) + ", " +
		q.bind(e.ScopeID) + ", " + q.bind(e.ScopeName) + ", " + q.bind(e.Metric) + ", " + q.bind(e.Window) + ", " +
		q.bind(FormatTimestamp(e.WindowStart)) + ", " + q.bind(e.Threshold) + ", " + q.bind(e.Status) +
		", 0, '', " + q.bind(e.CreatedAt) + ")" +
		" ON CONFLICT (channel_id, scope, scope_id, metric, budget_window, window_start, threshold) DO NOTHING"
	res, err := d.sql.ExecContext(ctx, query, q.args...)
	if err != nil {
		return false, fmt.Errorf("ClaimBudgetAlertEvent: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("ClaimBudgetAlertEvent rows affected: %w", err)
	}
	return n == 1, nil
}

// UpdateBudgetAlertEventDelivery records the delivery outcome of an event.
// sentAt is only stored for BudgetAlertStatusSent.
func (d *DB) UpdateBudgetAlertEventDelivery(ctx context.Context, id, status string, attempts int, errCode string, sentAt time.Time) error {
	q := d.newQueryArgs()
	query := "UPDATE budget_alert_events SET status = " + q.bind(status) +
		", attempts = " + q.bind(attempts) + ", last_error_code = " + q.bind(errCode)
	if status == BudgetAlertStatusSent {
		query += ", sent_at = " + q.bind(FormatTimestamp(sentAt))
	}
	query += " WHERE id = " + q.bind(id)
	if _, err := d.sql.ExecContext(ctx, query, q.args...); err != nil {
		return fmt.Errorf("UpdateBudgetAlertEventDelivery %s: %w", id, err)
	}
	return nil
}

// ListBudgetAlertEvents returns the newest events of an org, newest first,
// with the current channel name. limit must be above zero.
func (d *DB) ListBudgetAlertEvents(ctx context.Context, orgID string, limit int) ([]BudgetAlertEvent, error) {
	q := d.newQueryArgs()
	query := "SELECT e.id, e.org_id, e.channel_id, COALESCE(c.name, ''), e.scope, e.scope_id, e.scope_name, " +
		"e.metric, e.budget_window, e.window_start, e.threshold, e.status, e.attempts, e.last_error_code, " +
		"e.created_at, e.sent_at FROM budget_alert_events e " +
		"LEFT JOIN budget_alert_channels c ON c.id = e.channel_id " +
		"WHERE e.org_id = " + q.bind(orgID) + " ORDER BY e.id DESC LIMIT " + q.bind(limit)
	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("ListBudgetAlertEvents query: %w", err)
	}
	defer rows.Close()

	var out []BudgetAlertEvent
	for rows.Next() {
		var e BudgetAlertEvent
		var windowStart string
		var sentAt sql.NullString
		if err := rows.Scan(&e.ID, &e.OrgID, &e.ChannelID, &e.ChannelName, &e.Scope, &e.ScopeID, &e.ScopeName,
			&e.Metric, &e.Window, &windowStart, &e.Threshold, &e.Status, &e.Attempts, &e.LastErrorCode,
			&e.CreatedAt, &sentAt); err != nil {
			return nil, fmt.Errorf("ListBudgetAlertEvents scan: %w", err)
		}
		if t, perr := ParseStoredTimestamp(windowStart); perr == nil {
			e.WindowStart = t
		}
		e.SentAt = sentAt.String
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListBudgetAlertEvents rows: %w", err)
	}
	return out, nil
}
