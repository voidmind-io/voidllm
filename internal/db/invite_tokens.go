package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// inviteTokenSelectColumns is the ordered column list used in all invite_tokens
// SELECT queries. It must match the scan order in scanInviteToken exactly.
const inviteTokenSelectColumns = "id, token_hash, token_hint, org_id, email, role, " +
	"expires_at, redeemed_at, created_by, created_at"

// InviteToken represents an invite_tokens record in the database.
type InviteToken struct {
	ID         string
	TokenHash  string
	TokenHint  string
	OrgID      string
	Email      string
	Role       string
	ExpiresAt  string
	RedeemedAt *string
	CreatedBy  string
	CreatedAt  string
}

// CreateInviteTokenParams holds the input for creating an invite token.
type CreateInviteTokenParams struct {
	// TokenHash is the HMAC-SHA256 hash of the raw token. Never store the raw token.
	TokenHash string
	TokenHint string
	OrgID     string
	Email     string
	Role      string
	ExpiresAt string
	CreatedBy string
}

// CreateInviteToken inserts a new invite token and returns the persisted record.
// It returns ErrConflict if an active (unredeemed) invite already exists for
// the same org and email address.
func (d *DB) CreateInviteToken(ctx context.Context, params CreateInviteTokenParams) (*InviteToken, error) {
	var token *InviteToken
	err := d.WithTx(ctx, func(q Querier) error {
		var insErr error
		token, insErr = d.insertInviteToken(ctx, q, params)
		return insErr
	})
	if err != nil {
		return nil, fmt.Errorf("create invite token: %w", err)
	}
	return token, nil
}

// ReplaceInviteToken atomically deletes any unredeemed invite tokens for the
// same org and email and inserts the new one in a single transaction. If the
// insert fails, the transaction is rolled back and the previous invite remains
// intact. It returns ErrConflict if a concurrent replacement committed an
// active invite for the same org and email first.
func (d *DB) ReplaceInviteToken(ctx context.Context, params CreateInviteTokenParams) (*InviteToken, error) {
	p := d.dialect.Placeholder
	deleteQuery := "DELETE FROM invite_tokens WHERE org_id = " + p(1) +
		" AND email = " + p(2) + " AND redeemed_at IS NULL"

	var token *InviteToken
	err := d.WithTx(ctx, func(q Querier) error {
		if _, execErr := q.ExecContext(ctx, deleteQuery, params.OrgID, params.Email); execErr != nil {
			return translateError(execErr)
		}
		var insErr error
		token, insErr = d.insertInviteToken(ctx, q, params)
		return insErr
	})
	if err != nil {
		return nil, fmt.Errorf("replace invite token: %w", err)
	}
	return token, nil
}

// insertInviteToken inserts an invite token using q and returns the stored row.
func (d *DB) insertInviteToken(ctx context.Context, q Querier, params CreateInviteTokenParams) (*InviteToken, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("generate id: %w", err)
	}

	// An invite into a deleted organization could never be redeemed.
	if err := d.lockLiveParent(ctx, q, "organizations", params.OrgID); err != nil {
		return nil, err
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO invite_tokens " +
		"(id, token_hash, token_hint, org_id, email, role, expires_at, created_by, created_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " +
		p(5) + ", " + p(6) + ", " + p(7) + ", " + p(8) + ", CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + inviteTokenSelectColumns +
		" FROM invite_tokens WHERE id = " + p(1)

	if _, err := q.ExecContext(ctx, insertQuery,
		id.String(),
		params.TokenHash,
		params.TokenHint,
		params.OrgID,
		params.Email,
		params.Role,
		params.ExpiresAt,
		params.CreatedBy,
	); err != nil {
		return nil, translateError(err)
	}

	return scanInviteToken(q.QueryRowContext(ctx, selectQuery, id.String()))
}

// GetInviteTokenByHash retrieves an invite token by its HMAC hash.
// It returns ErrNotFound if no token with that hash exists.
func (d *DB) GetInviteTokenByHash(ctx context.Context, hash string) (*InviteToken, error) {
	query := "SELECT " + inviteTokenSelectColumns +
		" FROM invite_tokens WHERE token_hash = " + d.dialect.Placeholder(1)

	row := d.sql.QueryRowContext(ctx, query, hash)
	token, err := scanInviteToken(row)
	if err != nil {
		return nil, fmt.Errorf("get invite token by hash: %w", translateError(err))
	}
	return token, nil
}

// ListInviteTokens returns a page of invite tokens for the given org, ordered
// by ID ascending. cursor is an exclusive lower bound on ID for keyset
// pagination; pass "" to start from the beginning. limit controls the maximum
// number of records returned.
func (d *DB) ListInviteTokens(ctx context.Context, orgID string, cursor string, limit int) ([]InviteToken, error) {
	p := d.dialect.Placeholder
	argN := 1
	var conditions []string
	var args []any

	conditions = append(conditions, "org_id = "+p(argN))
	args = append(args, orgID)
	argN++

	if cursor != "" {
		conditions = append(conditions, "id > "+p(argN))
		args = append(args, cursor)
		argN++
	}

	query := "SELECT " + inviteTokenSelectColumns + " FROM invite_tokens" +
		" WHERE " + strings.Join(conditions, " AND ") +
		" ORDER BY id ASC LIMIT " + p(argN)
	args = append(args, limit)

	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list invite tokens query: %w", err)
	}
	defer rows.Close()

	var tokens []InviteToken
	for rows.Next() {
		var t InviteToken
		if err := rows.Scan(
			&t.ID, &t.TokenHash, &t.TokenHint, &t.OrgID, &t.Email, &t.Role,
			&t.ExpiresAt, &t.RedeemedAt, &t.CreatedBy, &t.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("list invite tokens scan: %w", err)
		}
		tokens = append(tokens, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list invite tokens rows: %w", err)
	}

	return tokens, nil
}

// RevokeInviteToken hard-deletes an invite token by its ID, scoped to the
// given organization. It returns ErrNotFound if no matching record exists
// within that organization, preventing cross-org access.
func (d *DB) RevokeInviteToken(ctx context.Context, id string, orgID string) error {
	p := d.dialect.Placeholder
	query := "DELETE FROM invite_tokens WHERE id = " + p(1) + " AND org_id = " + p(2)

	result, err := d.sql.ExecContext(ctx, query, id, orgID)
	if err != nil {
		return fmt.Errorf("revoke invite token %s: %w", id, translateError(err))
	}

	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("revoke invite token %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("revoke invite token %s: %w", id, ErrNotFound)
	}

	return nil
}

// InviteRule reports whether a person whose role is issuerRole may hand out an
// invite with inviteRole. issuerRole is "system_admin", the person's role in the
// organization of the invite, or empty when the person has none there.
type InviteRule func(issuerRole, inviteRole string) bool

// CheckInviteToken returns ErrNotFound unless the invite token can be redeemed:
// it exists and is unredeemed, its organization and the person who issued it
// are not deleted, and mayIssue accepts the role that person has now. Expiry is
// not checked here. Nothing is written.
func (d *DB) CheckInviteToken(ctx context.Context, id string, mayIssue InviteRule) error {
	err := d.WithTx(ctx, func(q Querier) error {
		_, _, err := d.lockValidInvite(ctx, q, id, mayIssue)
		return err
	})
	if err != nil {
		return fmt.Errorf("check invite token %s: %w", id, err)
	}
	return nil
}

// RedeemInviteToken creates the account an invite is for and marks the token as
// used, in one transaction: user holds the account, the organization and role of
// its membership come from the token. The conditions of CheckInviteToken hold in
// the same transaction, so the organization and the issuer cannot change between
// the check and the redemption. When anything fails nothing is written and the
// invite stays usable. It returns ErrNotFound if a condition fails or the token
// was redeemed already, and ErrConflict if the email is taken.
func (d *DB) RedeemInviteToken(ctx context.Context, id string, mayIssue InviteRule, user CreateUserParams) (*User, error) {
	if ContainsTombstoneMarker(user.Email) {
		return nil, fmt.Errorf("redeem invite token %s: %w", id, ErrReservedValue)
	}
	p := d.dialect.Placeholder
	query := "UPDATE invite_tokens SET redeemed_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND redeemed_at IS NULL"

	var created *User
	err := d.WithTx(ctx, func(q Querier) error {
		orgID, role, err := d.lockValidInvite(ctx, q, id, mayIssue)
		if err != nil {
			return err
		}
		result, err := q.ExecContext(ctx, query, id)
		if err != nil {
			return translateError(err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		created, err = d.insertUserWithMembership(ctx, q, user, orgID, role)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("redeem invite token %s: %w", id, err)
	}
	return created, nil
}

// lockValidInvite applies the conditions of CheckInviteToken inside a
// transaction and returns the organization and role of the invite. On
// PostgreSQL it locks the organization, the issuer and the
// issuer's membership FOR SHARE, in the lock order of mcp_user_oauth.go.
func (d *DB) lockValidInvite(ctx context.Context, q Querier, id string, mayIssue InviteRule) (orgID, inviteRole string, err error) {
	p := d.dialect.Placeholder
	var issuerID string
	err = q.QueryRowContext(ctx,
		"SELECT org_id, role, created_by FROM invite_tokens WHERE id = "+p(1)+" AND redeemed_at IS NULL", id,
	).Scan(&orgID, &inviteRole, &issuerID)
	if err != nil {
		return "", "", translateError(err)
	}
	if err := d.lockLiveParent(ctx, q, "organizations", orgID); err != nil {
		return "", "", err
	}
	if err := d.lockSharedUser(ctx, q, issuerID); err != nil {
		return "", "", err
	}
	var systemAdmin int
	err = q.QueryRowContext(ctx, "SELECT is_system_admin FROM users WHERE id = "+p(1), issuerID).Scan(&systemAdmin)
	if err != nil {
		return "", "", translateError(err)
	}
	issuerRole := "system_admin"
	if systemAdmin == 0 {
		issuerRole, err = d.lockLiveMembership(ctx, q, issuerID, orgID)
		if err != nil {
			return "", "", err
		}
	}
	if !mayIssue(issuerRole, inviteRole) {
		return "", "", ErrNotFound
	}
	return orgID, inviteRole, nil
}

// scanInviteToken scans a single invite_tokens row returned by QueryRowContext.
func scanInviteToken(row *sql.Row) (*InviteToken, error) {
	var t InviteToken
	err := row.Scan(
		&t.ID, &t.TokenHash, &t.TokenHint, &t.OrgID, &t.Email, &t.Role,
		&t.ExpiresAt, &t.RedeemedAt, &t.CreatedBy, &t.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &t, nil
}
