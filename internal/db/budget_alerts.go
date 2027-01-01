// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package db

import (
	"context"
	"database/sql"
	"errors"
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
	// BudgetAlertStatusCancelled marks an event that was not delivered because
	// its channel was disabled or deleted, or the feature is unlicensed.
	BudgetAlertStatusCancelled = "cancelled"
)

// ErrBudgetAlertChannelLimit is returned by CreateBudgetAlertChannel when the
// org already has MaxBudgetAlertChannelsPerOrg active channels.
var ErrBudgetAlertChannelLimit = errors.New("budget alert channel limit reached")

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

// BudgetAlertChannelUpdate holds the changes to a channel. Nil fields are left
// untouched. Ciphertexts must already be encrypted by the caller.
type BudgetAlertChannelUpdate struct {
	// Name is the new display name.
	Name *string
	// URLEnc is the new encrypted destination URL.
	URLEnc *string
	// SigningSecretEnc is the new encrypted signing secret.
	SigningSecretEnc *string
	// Thresholds are the new alert percentages.
	Thresholds *[]int
	// Scopes is the new scope filter.
	Scopes *[]string
	// Enabled is the new enabled state.
	Enabled *bool
}

// BudgetAlertChannelParams holds the fields of a new channel. URLEnc and
// SigningSecretEnc must already be encrypted by the caller.
type BudgetAlertChannelParams struct {
	// ID is the channel ID; it must match the ID the secrets were encrypted
	// for.
	ID string
	// Name is the display name.
	Name string
	// Kind is "webhook", "slack" or "teams".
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
	// Payload is the metadata-only JSON alert body, without secrets.
	Payload string
	// NextAttemptAt is the earliest time the next delivery attempt may start.
	NextAttemptAt time.Time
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
		return nil, errors.New("decode thresholds: malformed JSON")
	}
	if err := jsonx.Unmarshal([]byte(scopes), &ch.Scopes); err != nil {
		return nil, errors.New("decode scopes: malformed JSON")
	}
	ch.Enabled = enabled != 0
	return &ch, nil
}

// encodeBudgetAlertLists JSON-encodes thresholds and scopes.
func encodeBudgetAlertLists(t []int, sc []string) (thresholds, scopes string, err error) {
	if t == nil {
		t = []int{}
	}
	if sc == nil {
		sc = []string{}
	}
	tb, err := jsonx.Marshal(t)
	if err != nil {
		return "", "", fmt.Errorf("encode thresholds: %w", err)
	}
	sb, err := jsonx.Marshal(sc)
	if err != nil {
		return "", "", fmt.Errorf("encode scopes: %w", err)
	}
	return string(tb), string(sb), nil
}

// CreateBudgetAlertChannel inserts a channel and returns the stored row. The
// org row is locked for the duration of the transaction so concurrent creates
// cannot exceed MaxBudgetAlertChannelsPerOrg; it returns ErrNotFound for an
// unknown org and ErrBudgetAlertChannelLimit at the cap.
func (d *DB) CreateBudgetAlertChannel(ctx context.Context, orgID string, p BudgetAlertChannelParams) (*BudgetAlertChannel, error) {
	thresholds, scopes, err := encodeBudgetAlertLists(p.Thresholds, p.Scopes)
	if err != nil {
		return nil, fmt.Errorf("CreateBudgetAlertChannel: %w", err)
	}
	now := FormatTimestamp(time.Now())
	var stored *BudgetAlertChannel
	err = d.WithTx(ctx, func(tx Querier) error {
		lock := d.newQueryArgs()
		res, err := tx.ExecContext(ctx, "UPDATE organizations SET updated_at = updated_at WHERE id = "+lock.bind(orgID)+" AND deleted_at IS NULL", lock.args...)
		if err != nil {
			return translateError(err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}

		cnt := d.newQueryArgs()
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM budget_alert_channels WHERE org_id = "+cnt.bind(orgID)+" AND deleted_at IS NULL", cnt.args...).Scan(&count); err != nil {
			return err
		}
		if count >= MaxBudgetAlertChannelsPerOrg {
			return ErrBudgetAlertChannelLimit
		}

		q := d.newQueryArgs()
		query := "INSERT INTO budget_alert_channels (" + budgetAlertChannelColumns + ") VALUES (" +
			q.bind(p.ID) + ", " + q.bind(orgID) + ", " + q.bind(p.Name) + ", " + q.bind(p.Kind) + ", " +
			q.bind(p.URLEnc) + ", " + q.bind(p.SigningSecretEnc) + ", " + q.bind(thresholds) + ", " +
			q.bind(scopes) + ", " + q.bind(boolToInt(p.Enabled)) + ", " + q.bind(now) + ", " + q.bind(now) + ")"
		if _, err := tx.ExecContext(ctx, query, q.args...); err != nil {
			return translateError(err)
		}
		// Read before the commit: a deletion of the org can run right after it.
		stored, err = d.getBudgetAlertChannel(ctx, tx, orgID, p.ID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("CreateBudgetAlertChannel: %w", err)
	}
	return stored, nil
}

// GetBudgetAlertChannel returns an active channel of the org, or ErrNotFound.
func (d *DB) GetBudgetAlertChannel(ctx context.Context, orgID, id string) (*BudgetAlertChannel, error) {
	return d.getBudgetAlertChannel(ctx, d.sql, orgID, id)
}

// getBudgetAlertChannel is GetBudgetAlertChannel on a pool or a transaction.
func (d *DB) getBudgetAlertChannel(ctx context.Context, querier Querier, orgID, id string) (*BudgetAlertChannel, error) {
	q := d.newQueryArgs()
	query := "SELECT " + budgetAlertChannelColumns + " FROM budget_alert_channels" +
		" WHERE id = " + q.bind(id) + " AND org_id = " + q.bind(orgID) + " AND deleted_at IS NULL"
	ch, err := scanBudgetAlertChannel(querier.QueryRowContext(ctx, query, q.args...))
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

// GetBudgetAlertChannelForDelivery returns an active channel by ID without
// an org check, for the delivery dispatcher. It returns ErrNotFound for a
// deleted channel.
func (d *DB) GetBudgetAlertChannelForDelivery(ctx context.Context, id string) (*BudgetAlertChannel, error) {
	q := d.newQueryArgs()
	query := "SELECT " + budgetAlertChannelColumns + " FROM budget_alert_channels" +
		" WHERE id = " + q.bind(id) + " AND deleted_at IS NULL"
	ch, err := scanBudgetAlertChannel(d.sql.QueryRowContext(ctx, query, q.args...))
	if err != nil {
		return nil, fmt.Errorf("GetBudgetAlertChannelForDelivery %s: %w", id, translateError(err))
	}
	return ch, nil
}

// UpdateBudgetAlertChannel applies the non-nil fields of u to an active
// channel and returns the stored row, or ErrNotFound. Only the provided
// columns are written, so concurrent updates of different fields do not
// overwrite each other.
func (d *DB) UpdateBudgetAlertChannel(ctx context.Context, orgID, id string, u BudgetAlertChannelUpdate) (*BudgetAlertChannel, error) {
	q := d.newQueryArgs()
	query := "UPDATE budget_alert_channels SET updated_at = " + q.bind(FormatTimestamp(time.Now()))
	if u.Name != nil {
		query += ", name = " + q.bind(*u.Name)
	}
	if u.URLEnc != nil {
		query += ", url_enc = " + q.bind(*u.URLEnc)
	}
	if u.SigningSecretEnc != nil {
		query += ", signing_secret_enc = " + q.bind(*u.SigningSecretEnc)
	}
	if u.Thresholds != nil {
		b, err := jsonx.Marshal(*u.Thresholds)
		if err != nil {
			return nil, fmt.Errorf("UpdateBudgetAlertChannel: encode thresholds: %w", err)
		}
		query += ", thresholds = " + q.bind(string(b))
	}
	if u.Scopes != nil {
		sc := *u.Scopes
		if sc == nil {
			sc = []string{}
		}
		b, err := jsonx.Marshal(sc)
		if err != nil {
			return nil, fmt.Errorf("UpdateBudgetAlertChannel: encode scopes: %w", err)
		}
		query += ", scopes = " + q.bind(string(b))
	}
	if u.Enabled != nil {
		query += ", enabled = " + q.bind(boolToInt(*u.Enabled))
	}
	query += " WHERE id = " + q.bind(id) + " AND org_id = " + q.bind(orgID) + " AND deleted_at IS NULL"
	var stored *BudgetAlertChannel
	err := d.WithTx(ctx, func(tx Querier) error {
		res, err := tx.ExecContext(ctx, query, q.args...)
		if err != nil {
			return translateError(err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		// Read before the commit: a deletion can run right after it.
		stored, err = d.getBudgetAlertChannel(ctx, tx, orgID, id)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("UpdateBudgetAlertChannel %s: %w", id, err)
	}
	return stored, nil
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

// ClaimBudgetAlertEvent records e as pending and due at e.NextAttemptAt unless an event with
// the same (channel, scope, scope id, metric, window, window start, threshold)
// exists. It reports whether this call inserted the row; only then is the
// alert queued for delivery. e.ID is generated when empty; e.CreatedAt and
// e.NextAttemptAt are set here.
func (d *DB) ClaimBudgetAlertEvent(ctx context.Context, e *BudgetAlertEvent) (bool, error) {
	if e.ID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return false, fmt.Errorf("ClaimBudgetAlertEvent: generate id: %w", err)
		}
		e.ID = id.String()
	}
	now := time.Now().UTC()
	e.CreatedAt = FormatTimestamp(now)
	if e.NextAttemptAt.IsZero() {
		e.NextAttemptAt = now
	}
	e.Status = BudgetAlertStatusPending

	q := d.newQueryArgs()
	query := "INSERT INTO budget_alert_events (id, org_id, channel_id, scope, scope_id, scope_name, metric, " +
		"budget_window, window_start, threshold, status, attempts, last_error_code, payload, next_attempt_at, created_at) VALUES (" +
		q.bind(e.ID) + ", " + q.bind(e.OrgID) + ", " + q.bind(e.ChannelID) + ", " + q.bind(e.Scope) + ", " +
		q.bind(e.ScopeID) + ", " + q.bind(e.ScopeName) + ", " + q.bind(e.Metric) + ", " + q.bind(e.Window) + ", " +
		q.bind(FormatTimestamp(e.WindowStart)) + ", " + q.bind(e.Threshold) + ", " + q.bind(e.Status) +
		", 0, '', " + q.bind(e.Payload) + ", " + q.bind(FormatTimestamp(e.NextAttemptAt)) + ", " + q.bind(e.CreatedAt) + ")" +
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

// LeaseDueBudgetAlertEvent leases one pending event whose next attempt is due
// at now and whose lease is free or expired, until now+lease. token must be
// unique to this lease (not just to the instance): every later call about the
// event matches on it, so a holder whose lease expired cannot touch the new
// holder's work. The lease is taken with a conditional UPDATE, so each event is
// leased by exactly one caller even when several instances poll at once. It
// returns nil when nothing is due. If the lease is taken but the event cannot
// be loaded, the lease is released again before the error is returned.
func (d *DB) LeaseDueBudgetAlertEvent(ctx context.Context, token string, now time.Time, lease time.Duration) (*BudgetAlertEvent, error) {
	nowStr := FormatTimestamp(now)
	q := d.newQueryArgs()
	query := "SELECT id FROM budget_alert_events WHERE status = " + q.bind(BudgetAlertStatusPending) +
		" AND next_attempt_at <= " + q.bind(nowStr) +
		" AND (lease_until IS NULL OR lease_until < " + q.bind(nowStr) + ") ORDER BY next_attempt_at ASC, id ASC LIMIT 8"
	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("LeaseDueBudgetAlertEvent query: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("LeaseDueBudgetAlertEvent scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("LeaseDueBudgetAlertEvent rows: %w", err)
	}
	rows.Close()

	leaseUntil := FormatTimestamp(now.Add(lease))
	for _, id := range ids {
		u := d.newQueryArgs()
		upd := "UPDATE budget_alert_events SET lease_until = " + u.bind(leaseUntil) + ", lease_owner = " + u.bind(token) +
			" WHERE id = " + u.bind(id) + " AND status = " + u.bind(BudgetAlertStatusPending) +
			" AND next_attempt_at <= " + u.bind(nowStr) +
			" AND (lease_until IS NULL OR lease_until < " + u.bind(nowStr) + ")"
		res, err := d.sql.ExecContext(ctx, upd, u.args...)
		if err != nil {
			return nil, fmt.Errorf("LeaseDueBudgetAlertEvent lease: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("LeaseDueBudgetAlertEvent rows affected: %w", err)
		}
		if n != 1 {
			continue
		}
		ev, err := d.getBudgetAlertEvent(ctx, id)
		if err != nil {
			// Do not leave the event reserved for a minute for nothing.
			relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if relErr := d.ReleaseBudgetAlertEventLease(relCtx, id, token, -1); relErr != nil {
				err = errors.Join(err, relErr)
			}
			return nil, err
		}
		return ev, nil
	}
	return nil, nil
}

// RenewBudgetAlertEventLease extends the lease of an event to now+lease and
// counts one more delivery attempt, in a single atomic statement. A holder
// calls it immediately before sending, so a crash after this point can never
// lead to more attempts than the maximum, and a holder whose lease was lost
// learns it before sending. ok is false when token no longer holds the event.
func (d *DB) RenewBudgetAlertEventLease(ctx context.Context, id, token string, now time.Time, lease time.Duration) (bool, error) {
	q := d.newQueryArgs()
	query := "UPDATE budget_alert_events SET lease_until = " + q.bind(FormatTimestamp(now.Add(lease))) +
		", attempts = attempts + 1 WHERE id = " + q.bind(id) + " AND lease_owner = " + q.bind(token) +
		" AND status = " + q.bind(BudgetAlertStatusPending)
	res, err := d.sql.ExecContext(ctx, query, q.args...)
	if err != nil {
		return false, fmt.Errorf("RenewBudgetAlertEventLease %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("RenewBudgetAlertEventLease %s rows affected: %w", id, err)
	}
	return n == 1, nil
}

// getBudgetAlertEvent loads one event with its delivery state.
func (d *DB) getBudgetAlertEvent(ctx context.Context, id string) (*BudgetAlertEvent, error) {
	q := d.newQueryArgs()
	query := "SELECT id, org_id, channel_id, scope, scope_id, scope_name, metric, budget_window, window_start, " +
		"threshold, status, attempts, last_error_code, payload, next_attempt_at, created_at FROM budget_alert_events WHERE id = " + q.bind(id)
	var e BudgetAlertEvent
	var windowStart, nextAttempt string
	if err := d.sql.QueryRowContext(ctx, query, q.args...).Scan(&e.ID, &e.OrgID, &e.ChannelID, &e.Scope, &e.ScopeID,
		&e.ScopeName, &e.Metric, &e.Window, &windowStart, &e.Threshold, &e.Status, &e.Attempts, &e.LastErrorCode,
		&e.Payload, &nextAttempt, &e.CreatedAt); err != nil {
		return nil, fmt.Errorf("getBudgetAlertEvent %s: %w", id, translateError(err))
	}
	if t, err := ParseStoredTimestamp(windowStart); err == nil {
		e.WindowStart = t
	}
	if t, err := ParseStoredTimestamp(nextAttempt); err == nil {
		e.NextAttemptAt = t
	}
	return &e, nil
}

// CompleteBudgetAlertEvent records the outcome of a delivery attempt and
// frees the lease. status is sent, failed, cancelled, or pending to schedule a
// retry at nextAttempt. It only applies while owner still holds the event, so
// an instance whose lease expired and was taken over cannot overwrite the new
// holder's result; ok reports whether it applied. owner is the lease token;
// unleased events have the empty one.
func (d *DB) CompleteBudgetAlertEvent(ctx context.Context, id, owner, status string, attempts int, errCode string, nextAttempt, sentAt time.Time) (bool, error) {
	q := d.newQueryArgs()
	query := "UPDATE budget_alert_events SET status = " + q.bind(status) +
		", attempts = " + q.bind(attempts) + ", last_error_code = " + q.bind(errCode) +
		", lease_until = NULL, lease_owner = ''"
	if status == BudgetAlertStatusPending {
		query += ", next_attempt_at = " + q.bind(FormatTimestamp(nextAttempt))
	}
	if status == BudgetAlertStatusSent {
		query += ", sent_at = " + q.bind(FormatTimestamp(sentAt))
	}
	query += " WHERE id = " + q.bind(id) + " AND lease_owner = " + q.bind(owner) + " AND status = " + q.bind(BudgetAlertStatusPending)
	res, err := d.sql.ExecContext(ctx, query, q.args...)
	if err != nil {
		return false, fmt.Errorf("CompleteBudgetAlertEvent %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("CompleteBudgetAlertEvent %s rows affected: %w", id, err)
	}
	return n == 1, nil
}

// ReleaseBudgetAlertEventLease frees the lease of an event the token holder did
// not deliver, so another dispatcher can take it immediately. A non-negative
// attempts also resets the attempt counter to that value (undoing the count of
// an attempt that never reached the destination); negative leaves it as is.
func (d *DB) ReleaseBudgetAlertEventLease(ctx context.Context, id, token string, attempts int) error {
	q := d.newQueryArgs()
	query := "UPDATE budget_alert_events SET lease_until = NULL, lease_owner = ''"
	if attempts >= 0 {
		query += ", attempts = " + q.bind(attempts)
	}
	query += " WHERE id = " + q.bind(id) + " AND lease_owner = " + q.bind(token) + " AND status = " + q.bind(BudgetAlertStatusPending)
	if _, err := d.sql.ExecContext(ctx, query, q.args...); err != nil {
		return fmt.Errorf("ReleaseBudgetAlertEventLease %s: %w", id, err)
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
