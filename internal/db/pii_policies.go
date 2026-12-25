package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// PII policy scopes stored in pii_policies.scope.
const (
	// PIIScopeOrg marks the org-wide policy of an organization.
	PIIScopeOrg = "org"
	// PIIScopeTeam marks the policy of one team.
	PIIScopeTeam = "team"
)

// piiPolicyColumns is the ordered column list of every pii_policies SELECT; it
// must match scanPIIPolicy.
const piiPolicyColumns = "id, scope, org_id, team_id, policy, terms_encrypted, version, created_at, updated_at, updated_by"

// ErrPIIPolicyUnreadable is returned when a stored PII policy cannot be
// decoded or its term lists cannot be decrypted. A function that reads one
// policy then returns the row too, with Unreadable set and no document, so that
// it can still be replaced or removed.
var ErrPIIPolicyUnreadable = errors.New("unreadable pii policy")

// PIIPolicy is a stored PII policy with its term lists decrypted.
type PIIPolicy struct {
	// ID is the UUIDv7 primary key.
	ID string
	// Scope is PIIScopeOrg or PIIScopeTeam.
	Scope string
	// OrgID is the owning organization.
	OrgID string
	// TeamID is the team of a team-scope policy, empty for an org policy.
	TeamID string
	// Policy is the policy document, term lists included.
	Policy piipolicy.Policy
	// Version is incremented on every write.
	Version int
	// Unreadable is set when the stored document or its term lists cannot be
	// read. Policy is then empty.
	Unreadable bool
	// CreatedAt is the creation time (UTC).
	CreatedAt string
	// UpdatedAt is the last write time (UTC).
	UpdatedAt string
	// UpdatedBy is the user that made the last write, empty when unknown.
	UpdatedBy string
}

// Entry returns the policy as the cache entry the proxy resolves requests
// from.
func (p PIIPolicy) Entry() piipolicy.Entry {
	return piipolicy.Entry{
		ID:         p.ID,
		OrgID:      p.OrgID,
		TeamID:     p.TeamID,
		Layer:      piipolicy.Layer{Policy: p.Policy, Version: p.Version},
		Unreadable: p.Unreadable,
	}
}

// PutPIIPolicyParams holds one policy write.
type PutPIIPolicyParams struct {
	// Scope is PIIScopeOrg or PIIScopeTeam.
	Scope string
	// OrgID is the owning organization.
	OrgID string
	// TeamID is required for PIIScopeTeam and must be empty for PIIScopeOrg.
	TeamID string
	// Policy is the validated policy document, term lists included.
	Policy piipolicy.Policy
	// UpdatedBy is the user making the write; empty stores NULL.
	UpdatedBy string
	// ExpectedVersion is the version of the stored policy the caller validated
	// the write against; 0 means the caller saw none. A write whose
	// expectation no longer holds fails with ErrConflict.
	ExpectedVersion int
	// ExpectedID is the id of the stored policy the caller validated against,
	// empty when it saw none. The write applies only to that exact row: a
	// policy that was deleted and created again has a new id.
	ExpectedID string
	// BuiltWith, when set, lists the policies of the other level that the
	// caller checked the write against: the organization policy for a team
	// write, the policies of the live teams for an organization write. The
	// write fails with ErrConflict unless exactly these rows are live, so two
	// writes that are only too large together cannot both be committed.
	BuiltWith *[]PIIPolicyRow
	// OrgRead, when set on a team write, is filled with the organization
	// policy as the write transaction saw it.
	OrgRead *PIIOrgRead
}

// PIIOrgRead is the organization policy a team policy write saw in its own
// transaction.
type PIIOrgRead struct {
	// Policy is the organization policy, nil when the organization has none.
	Policy *PIIPolicy
	// Err says why the policy could not be read. It does not fail the write.
	Err error
}

// PIIPolicyRow identifies one stored policy row at one version. A conditional
// delete applies only to exactly that row and version.
type PIIPolicyRow struct {
	// ID is the id of the policy row.
	ID string
	// Version is the version of the row.
	Version int
}

// piiTermsAAD is the additional authenticated data of an encrypted term list:
// it binds the ciphertext to its policy row.
func piiTermsAAD(id string) []byte { return []byte("pii_policy:" + id) }

// encodePIITerms encrypts the term lists of p for the row id. It returns nil
// when p has no terms.
func encodePIITerms(p piipolicy.Policy, encKey []byte, id string) (*string, error) {
	terms := p.Terms()
	if len(terms.AlwaysMask) == 0 && len(terms.NeverMask) == 0 {
		return nil, nil
	}
	raw, err := jsonx.Marshal(terms)
	if err != nil {
		return nil, errors.New("encode terms")
	}
	enc, err := crypto.EncryptString(string(raw), encKey, piiTermsAAD(id))
	if err != nil {
		return nil, fmt.Errorf("encrypt terms: %w", err)
	}
	return &enc, nil
}

// scanPIIPolicy scans one row selected with piiPolicyColumns and decrypts the
// term lists. A row whose document or term lists cannot be read is returned
// with Unreadable set, together with ErrPIIPolicyUnreadable.
func scanPIIPolicy(sc interface{ Scan(dest ...any) error }, encKey []byte) (*PIIPolicy, error) {
	var (
		p                PIIPolicy
		teamID, termsEnc sql.NullString
		updatedBy        sql.NullString
		settings         string
		version          string
	)
	if err := sc.Scan(&p.ID, &p.Scope, &p.OrgID, &teamID, &settings, &termsEnc, &version,
		&p.CreatedAt, &p.UpdatedAt, &updatedBy); err != nil {
		return nil, err
	}
	p.TeamID = teamID.String
	p.UpdatedBy = updatedBy.String
	// SQLite stores whatever a manual change puts into the column. A counter
	// that is no number is not guessed: a revision could be used twice.
	n, err := strconv.Atoi(version)
	if err != nil {
		return nil, fmt.Errorf("policy %s: version is not a number", p.ID)
	}
	p.Version = n
	if err := decodePIIDocument(&p, settings, termsEnc, encKey); err != nil {
		p.Policy, p.Unreadable = piipolicy.Policy{}, true
		return &p, err
	}
	return &p, nil
}

// decodePIIDocument fills the policy of p from the stored settings and the
// encrypted term lists, NULL for none. Its errors name the row, never content.
func decodePIIDocument(p *PIIPolicy, settings string, termsEnc sql.NullString, encKey []byte) error {
	if err := jsonx.Unmarshal([]byte(settings), &p.Policy); err != nil {
		return fmt.Errorf("decode policy %s: malformed JSON: %w", p.ID, ErrPIIPolicyUnreadable)
	}
	if !termsEnc.Valid {
		return nil
	}
	plain, err := crypto.DecryptString(termsEnc.String, encKey, piiTermsAAD(p.ID))
	if err != nil {
		return fmt.Errorf("decrypt terms of policy %s: %w: %w", p.ID, ErrPIIPolicyUnreadable, err)
	}
	var terms piipolicy.TermLists
	if err := jsonx.Unmarshal([]byte(plain), &terms); err != nil {
		return fmt.Errorf("decode terms of policy %s: malformed JSON: %w", p.ID, ErrPIIPolicyUnreadable)
	}
	p.Policy = p.Policy.WithTerms(terms)
	return nil
}

// PutPIIPolicy creates the policy of a scope or replaces the live one and
// returns the stored row. A replacement keeps the row, increments its version
// and re-encrypts the term lists. The settings column never holds terms. The
// write is optimistic: it applies only if the stored version is
// params.ExpectedVersion (0 for none), otherwise it returns ErrConflict, as it
// does when a concurrent create wins the unique index. It returns ErrNotFound
// if the organization has been deleted, or for a team policy if the team is not
// a live team of that organization.
// encKey must be a 32-byte AES-256 key.
func (d *DB) PutPIIPolicy(ctx context.Context, encKey []byte, params PutPIIPolicyParams) (*PIIPolicy, error) {
	if err := checkPIIScope(params.Scope, params.TeamID); err != nil {
		return nil, fmt.Errorf("PutPIIPolicy: %w", err)
	}
	raw, err := jsonx.Marshal(params.Policy.Settings())
	if err != nil {
		return nil, errors.New("PutPIIPolicy: encode policy")
	}
	var updatedBy any
	if params.UpdatedBy != "" {
		updatedBy = params.UpdatedBy
	}
	now := FormatTimestamp(time.Now())
	var stored *PIIPolicy
	err = d.WithTx(ctx, func(tx Querier) error {
		if err := d.lockPIIOrg(ctx, tx, params.OrgID, params.Scope == PIIScopeOrg); err != nil {
			return err
		}
		// A deletion of the org either removes this row or has completed.
		// A missing organization is left to the insert to report.
		var orgDeletedAt sql.NullString
		aq := d.newQueryArgs()
		err := tx.QueryRowContext(ctx, "SELECT deleted_at FROM organizations WHERE id = "+aq.bind(params.OrgID), aq.args...).Scan(&orgDeletedAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read organization: %w", translateError(err))
		}
		if orgDeletedAt.Valid {
			return ErrNotFound
		}
		// The same for the team. The organization is locked first.
		if params.Scope == PIIScopeTeam {
			if err := d.lockLiveTeam(ctx, tx, params.OrgID, params.TeamID); err != nil {
				return err
			}
		}
		if params.BuiltWith != nil {
			if err := d.checkPIIBuiltWith(ctx, tx, params); err != nil {
				return err
			}
		}
		if params.OrgRead != nil {
			if err := d.readOrgPIIPolicyTx(ctx, tx, encKey, params.OrgID, params.OrgRead); err != nil {
				return err
			}
		}
		var id string
		var version int
		q := d.newQueryArgs()
		sel := "SELECT id, version FROM pii_policies WHERE " + piiScopeWhere(q, params.Scope, params.OrgID, params.TeamID)
		scanErr := tx.QueryRowContext(ctx, sel, q.args...).Scan(&id, &version)
		switch {
		case scanErr == nil:
			if id != params.ExpectedID || version != params.ExpectedVersion {
				return ErrConflict
			}
			enc, encErr := encodePIITerms(params.Policy, encKey, id)
			if encErr != nil {
				return encErr
			}
			u := d.newQueryArgs()
			query := "UPDATE pii_policies SET policy = " + u.bind(string(raw)) +
				", terms_encrypted = " + u.bind(nullableString(enc)) +
				", version = version + 1, updated_at = " + u.bind(now) +
				", updated_by = " + u.bind(updatedBy) +
				" WHERE id = " + u.bind(id) + " AND version = " + u.bind(params.ExpectedVersion) + " AND deleted_at IS NULL"
			res, execErr := tx.ExecContext(ctx, query, u.args...)
			if execErr != nil {
				return translateError(execErr)
			}
			// A concurrent soft delete between the select and the update
			// leaves nothing to update: report it as a conflict.
			n, rowsErr := res.RowsAffected()
			if rowsErr != nil {
				return fmt.Errorf("rows affected: %w", rowsErr)
			}
			if n == 0 {
				return ErrConflict
			}
			return d.readPIIPolicyTx(ctx, tx, encKey, id, &stored)
		case errors.Is(scanErr, sql.ErrNoRows):
			if params.ExpectedVersion != 0 || params.ExpectedID != "" {
				return ErrConflict
			}
			newID, idErr := uuid.NewV7()
			if idErr != nil {
				return fmt.Errorf("generate id: %w", idErr)
			}
			id = newID.String()
			enc, encErr := encodePIITerms(params.Policy, encKey, id)
			if encErr != nil {
				return encErr
			}
			var teamID any
			if params.TeamID != "" {
				teamID = params.TeamID
			}
			i := d.newQueryArgs()
			query := "INSERT INTO pii_policies (id, scope, org_id, team_id, policy, terms_encrypted, version, created_at, updated_at, updated_by) VALUES (" +
				i.bind(id) + ", " + i.bind(params.Scope) + ", " + i.bind(params.OrgID) + ", " + i.bind(teamID) + ", " +
				i.bind(string(raw)) + ", " + i.bind(nullableString(enc)) + ", 1, " + i.bind(now) + ", " + i.bind(now) + ", " + i.bind(updatedBy) + ")"
			if _, execErr := tx.ExecContext(ctx, query, i.args...); execErr != nil {
				return translateError(execErr)
			}
			return d.readPIIPolicyTx(ctx, tx, encKey, id, &stored)
		default:
			return scanErr
		}
	})
	if err != nil {
		return nil, fmt.Errorf("PutPIIPolicy: %w", err)
	}
	return stored, nil
}

// checkPIIBuiltWith returns ErrConflict unless the live policies of the other
// level are exactly params.BuiltWith. It runs under the organization lock.
func (d *DB) checkPIIBuiltWith(ctx context.Context, tx Querier, params PutPIIPolicyParams) (err error) {
	q := d.newQueryArgs()
	// The other level of the written one.
	where := "scope = 'org'"
	if params.Scope == PIIScopeOrg {
		where = "scope = 'team' AND team_id IN (SELECT id FROM teams WHERE org_id = pii_policies.org_id AND deleted_at IS NULL)"
	}
	rows, err := tx.QueryContext(ctx, "SELECT id, version FROM pii_policies WHERE "+where+
		" AND org_id = "+q.bind(params.OrgID)+" AND deleted_at IS NULL", q.args...)
	if err != nil {
		return translateError(err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	checked := *params.BuiltWith
	live := 0
	for rows.Next() {
		var row PIIPolicyRow
		if err := rows.Scan(&row.ID, &row.Version); err != nil {
			return translateError(err)
		}
		if !slices.Contains(checked, row) {
			return ErrConflict
		}
		live++
	}
	if err := rows.Err(); err != nil {
		return translateError(err)
	}
	if live != len(checked) {
		return ErrConflict
	}
	return nil
}

// lockPIIOrg serializes a write of the organization policy with the team
// policy writes of that organization, which read it: an organization write
// takes the lock exclusively, a team write shared. It locks the organization
// row, so it also holds while no organization policy exists, and it is always
// the first lock of a transaction. SQLite runs one write at a time and needs
// none.
func (d *DB) lockPIIOrg(ctx context.Context, tx Querier, orgID string, exclusive bool) error {
	if _, ok := d.dialect.(PostgresDialect); !ok {
		return nil
	}
	mode := " FOR SHARE"
	if exclusive {
		// Weaker than FOR UPDATE: rows referencing the organization can still
		// be inserted.
		mode = " FOR NO KEY UPDATE"
	}
	q := d.newQueryArgs()
	var id string
	err := tx.QueryRowContext(ctx, "SELECT id FROM organizations WHERE id = "+q.bind(orgID)+mode, q.args...).Scan(&id)
	// A missing organization is left to the write itself to report.
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("lock organization: %w", translateError(err))
	}
	return nil
}

// lockLiveTeam locks the row of a team FOR SHARE on PostgreSQL and returns
// ErrNotFound unless it is a live team of orgID. A deletion of the team either
// completes first or waits for the transaction.
func (d *DB) lockLiveTeam(ctx context.Context, tx Querier, orgID, teamID string) error {
	p := d.dialect.Placeholder
	query := "SELECT 1 FROM teams WHERE id = " + p(1) + " AND org_id = " + p(2) + " AND deleted_at IS NULL"
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " FOR SHARE"
	}
	var one int
	if err := tx.QueryRowContext(ctx, query, teamID, orgID).Scan(&one); err != nil {
		return fmt.Errorf("verify team %s: %w", teamID, translateError(err))
	}
	return nil
}

// readOrgPIIPolicyTx reads the organization policy inside a team policy write.
// A failed read is reported in out and leaves the write intact: the savepoint
// keeps a failed statement from aborting the transaction. Only a transaction
// that can no longer be used is returned as an error.
func (d *DB) readOrgPIIPolicyTx(ctx context.Context, tx Querier, encKey []byte, orgID string, out *PIIOrgRead) error {
	*out = PIIOrgRead{}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT pii_org_read"); err != nil {
		return fmt.Errorf("savepoint: %w", err)
	}
	q := d.newQueryArgs()
	query := "SELECT " + piiPolicyColumns + " FROM pii_policies WHERE " + piiScopeWhere(q, PIIScopeOrg, orgID, "")
	p, err := scanPIIPolicy(tx.QueryRowContext(ctx, query, q.args...), encKey)
	switch {
	case err == nil:
		out.Policy = p
	case !errors.Is(err, sql.ErrNoRows):
		out.Err = fmt.Errorf("organization policy: %w", translateError(err))
		if _, rbErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT pii_org_read"); rbErr != nil {
			return fmt.Errorf("rollback to savepoint: %w", rbErr)
		}
	}
	if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT pii_org_read"); err != nil {
		return fmt.Errorf("release savepoint: %w", err)
	}
	return nil
}

// readPIIPolicyTx reads the live policy id inside the write transaction, so
// the row that is returned is the row that was committed.
func (d *DB) readPIIPolicyTx(ctx context.Context, tx Querier, encKey []byte, id string, out **PIIPolicy) error {
	q := d.newQueryArgs()
	query := "SELECT " + piiPolicyColumns + " FROM pii_policies WHERE id = " + q.bind(id) + " AND deleted_at IS NULL"
	p, err := scanPIIPolicy(tx.QueryRowContext(ctx, query, q.args...), encKey)
	if err != nil {
		return translateError(err)
	}
	*out = p
	return nil
}

// nullableString turns a nil *string into an untyped nil for a NULL column.
func nullableString(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// checkPIIScope validates the scope and team id combination of a write.
func checkPIIScope(scope, teamID string) error {
	switch scope {
	case PIIScopeOrg:
		if teamID != "" {
			return errors.New("an org policy has no team")
		}
	case PIIScopeTeam:
		if teamID == "" {
			return errors.New("a team policy needs a team")
		}
	default:
		return fmt.Errorf("unknown scope %q", scope)
	}
	return nil
}

// piiScopeWhere builds the WHERE clause that selects the live policy of a
// scope.
func piiScopeWhere(q *queryArgs, scope, orgID, teamID string) string {
	if scope == PIIScopeTeam {
		return "scope = 'team' AND team_id = " + q.bind(teamID) + " AND deleted_at IS NULL"
	}
	return "scope = 'org' AND org_id = " + q.bind(orgID) + " AND deleted_at IS NULL"
}

// GetOrgPIIPolicy returns the live org-scope policy of an organization, or
// ErrNotFound when it has none. A row that cannot be read is returned with
// ErrPIIPolicyUnreadable.
func (d *DB) GetOrgPIIPolicy(ctx context.Context, encKey []byte, orgID string) (*PIIPolicy, error) {
	q := d.newQueryArgs()
	query := "SELECT " + piiPolicyColumns + " FROM pii_policies WHERE " + piiScopeWhere(q, PIIScopeOrg, orgID, "")
	p, err := scanPIIPolicy(d.sql.QueryRowContext(ctx, query, q.args...), encKey)
	if err != nil {
		return p, fmt.Errorf("GetOrgPIIPolicy %s: %w", orgID, translateError(err))
	}
	return p, nil
}

// GetTeamPIIPolicy returns the live policy of a team, or ErrNotFound when it
// has none. A row that cannot be read is returned with
// ErrPIIPolicyUnreadable.
func (d *DB) GetTeamPIIPolicy(ctx context.Context, encKey []byte, teamID string) (*PIIPolicy, error) {
	q := d.newQueryArgs()
	query := "SELECT " + piiPolicyColumns + " FROM pii_policies WHERE " + piiScopeWhere(q, PIIScopeTeam, "", teamID)
	p, err := scanPIIPolicy(d.sql.QueryRowContext(ctx, query, q.args...), encKey)
	if err != nil {
		return p, fmt.Errorf("GetTeamPIIPolicy %s: %w", teamID, translateError(err))
	}
	return p, nil
}

// DeleteOrgPIIPolicy soft-deletes the org-scope policy of an organization and
// removes its content, as RemovePIIPolicy does. With a nil expected it deletes
// whatever policy is live and returns ErrNotFound when there is none.
// Otherwise it deletes only the expected row at the expected version and
// returns ErrConflict when that is no longer live.
func (d *DB) DeleteOrgPIIPolicy(ctx context.Context, orgID string, expected *PIIPolicyRow) error {
	err := d.WithTx(ctx, func(tx Querier) error {
		if err := d.lockPIIOrg(ctx, tx, orgID, true); err != nil {
			return err
		}
		return d.deletePIIPolicy(ctx, tx, PIIScopeOrg, orgID, "", expected)
	})
	if err != nil {
		return fmt.Errorf("DeleteOrgPIIPolicy %s: %w", orgID, err)
	}
	return nil
}

// DeleteTeamPIIPolicy is DeleteOrgPIIPolicy for the policy of a team.
func (d *DB) DeleteTeamPIIPolicy(ctx context.Context, teamID string, expected *PIIPolicyRow) error {
	err := d.WithTx(ctx, func(tx Querier) error {
		return d.deletePIIPolicy(ctx, tx, PIIScopeTeam, "", teamID, expected)
	})
	if err != nil {
		return fmt.Errorf("DeleteTeamPIIPolicy %s: %w", teamID, err)
	}
	return nil
}

// piiEmptiedColumns removes what a policy row holds about its content: the
// settings, the encrypted term lists and the author.
const piiEmptiedColumns = "policy = '{}', terms_encrypted = NULL, updated_by = NULL"

// emptyPIIRow removes the content of the deleted row id. The version stays:
// the deletion has raised it already.
func (d *DB) emptyPIIRow(ctx context.Context, tx Querier, id string) error {
	_, err := tx.ExecContext(ctx,
		"UPDATE pii_policies SET "+piiEmptiedColumns+" WHERE id = "+d.dialect.Placeholder(1), id)
	return translateError(err)
}

// EmptyDeletedPIIPolicies removes the content that soft-deleted policy rows
// still hold, as left by versions that kept it on deletion. It leaves the
// versions alone, so the mark of LoadPIIPolicySnapshot does not change.
func (d *DB) EmptyDeletedPIIPolicies(ctx context.Context) error {
	_, err := d.sql.ExecContext(ctx, "UPDATE pii_policies SET "+piiEmptiedColumns+
		" WHERE deleted_at IS NOT NULL AND (terms_encrypted IS NOT NULL OR updated_by IS NOT NULL OR policy <> '{}')")
	if err != nil {
		return fmt.Errorf("EmptyDeletedPIIPolicies: %w", translateError(err))
	}
	return nil
}

// emptyPIIPolicies permanently removes the content of every policy row whose
// column ("org_id" or "team_id") is id, soft-deleted rows included: the
// settings, the encrypted term lists and the author. The empty row stays,
// soft-deleted and at a higher version, so that the high-water mark of
// LoadPIIPolicySnapshot never falls; a cache would reject later snapshots
// otherwise. Migration 0038 does the same for orgs and teams deleted earlier.
func (d *DB) emptyPIIPolicies(ctx context.Context, tx Querier, column, id string) error {
	p := d.dialect.Placeholder
	_, err := tx.ExecContext(ctx,
		"UPDATE pii_policies SET "+piiEmptiedColumns+","+
			" deleted_at = COALESCE(deleted_at, "+p(1)+"), version = version + 1 WHERE "+column+" = "+p(2),
		FormatTimestamp(time.Now()), id)
	return translateError(err)
}

// PIIPolicyRemoval is what RemovePIIPolicy removed.
type PIIPolicyRemoval struct {
	// Previous is the removed policy at the version it had, nil when it cannot
	// be decoded or decrypted. Its UpdatedAt is the time of the removal.
	Previous *PIIPolicy
	// Org is the organization policy a team removal saw in its transaction.
	Org PIIOrgRead
}

// RemovePIIPolicy is DeleteOrgPIIPolicy or DeleteTeamPIIPolicy, by scope, and
// additionally returns the row it removed. The delete itself returns that row,
// so no concurrent write can come between reading and removing it; the content
// is removed right after, in the same transaction. A row that cannot be read is
// removed all the same. orgID is the organization of the
// policy, teamID is empty for PIIScopeOrg.
func (d *DB) RemovePIIPolicy(ctx context.Context, encKey []byte, scope, orgID, teamID string, expected *PIIPolicyRow) (PIIPolicyRemoval, error) {
	if err := checkPIIScope(scope, teamID); err != nil {
		return PIIPolicyRemoval{}, fmt.Errorf("RemovePIIPolicy: %w", err)
	}
	var removed PIIPolicyRemoval
	err := d.WithTx(ctx, func(tx Querier) error {
		if err := d.lockPIIOrg(ctx, tx, orgID, scope == PIIScopeOrg); err != nil {
			return err
		}
		if scope == PIIScopeTeam {
			if err := d.readOrgPIIPolicyTx(ctx, tx, encKey, orgID, &removed.Org); err != nil {
				return err
			}
		}
		q := d.newQueryArgs()
		query := d.deletePIIQuery(q, scope, orgID, teamID, expected) + " RETURNING " + piiPolicyColumns
		previous, err := scanPIIPolicy(tx.QueryRowContext(ctx, query, q.args...), encKey)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return noPIIRowDeleted(expected)
		case errors.Is(err, ErrPIIPolicyUnreadable):
			return d.emptyPIIRow(ctx, tx, previous.ID)
		case err != nil:
			return translateError(err)
		}
		// The returned row already carries the version of the delete.
		previous.Version--
		removed.Previous = previous
		return d.emptyPIIRow(ctx, tx, previous.ID)
	})
	if err != nil {
		return PIIPolicyRemoval{}, fmt.Errorf("RemovePIIPolicy %s %s: %w", scope, orgID, err)
	}
	return removed, nil
}

// deletePIIQuery builds the soft delete of the live policy of a scope. The
// expectation is part of the UPDATE, so the comparison and the delete are one
// statement.
func (d *DB) deletePIIQuery(q *queryArgs, scope, orgID, teamID string, expected *PIIPolicyRow) string {
	now := FormatTimestamp(time.Now())
	query := "UPDATE pii_policies SET deleted_at = " + q.bind(now) + ", updated_at = " + q.bind(now) +
		", version = version + 1 WHERE " + piiScopeWhere(q, scope, orgID, teamID)
	if expected != nil {
		query += " AND id = " + q.bind(expected.ID) + " AND version = " + q.bind(expected.Version)
	}
	return query
}

// noPIIRowDeleted is the error of a delete that matched no row.
func noPIIRowDeleted(expected *PIIPolicyRow) error {
	if expected != nil {
		return ErrConflict
	}
	return ErrNotFound
}

// deletePIIPolicy soft-deletes the live policy of a scope and removes its
// content, without reading it.
func (d *DB) deletePIIPolicy(ctx context.Context, tx Querier, scope, orgID, teamID string, expected *PIIPolicyRow) error {
	q := d.newQueryArgs()
	query := d.deletePIIQuery(q, scope, orgID, teamID, expected) + " RETURNING id"
	var id string
	err := tx.QueryRowContext(ctx, query, q.args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return noPIIRowDeleted(expected)
	}
	if err != nil {
		return translateError(err)
	}
	return d.emptyPIIRow(ctx, tx, id)
}

// LoadPIIPolicySnapshot returns every live policy whose organization (and
// team, for a team policy) is live, with term lists decrypted, together with a
// high-water mark read in the same transaction. It feeds the proxy's policy
// cache. A row that cannot be read is returned as an unreadable entry, so that
// the requests of its scope are refused while every other policy is loaded.
//
// The mark is the sum of the versions of all policy rows, soft-deleted ones
// included. Every create, replace and delete raises it, so a snapshot with a
// higher mark was read after the writes of one with a lower mark. An older
// version that deletes an org or team leaves its policies alone, which lowers
// the number of live entries without raising the sum; that is why the entry
// count breaks ties (see piipolicy.Snapshot).
func (d *DB) LoadPIIPolicySnapshot(ctx context.Context, encKey []byte) (snap piipolicy.Snapshot, err error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if _, ok := d.dialect.(PostgresDialect); ok {
		// Two statements must see one state; SQLite's single connection
		// already does.
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := d.sql.BeginTx(ctx, opts)
	if err != nil {
		return piipolicy.Snapshot{}, fmt.Errorf("LoadPIIPolicySnapshot begin: %w", err)
	}
	defer func() { err = errors.Join(err, rollbackIgnoringDone(tx)) }()

	query := "SELECT p.id, p.scope, p.org_id, p.team_id, p.policy, p.terms_encrypted, p.version, p.created_at, p.updated_at, p.updated_by" +
		" FROM pii_policies p" +
		" JOIN organizations o ON o.id = p.org_id AND o.deleted_at IS NULL" +
		" LEFT JOIN teams t ON t.id = p.team_id" +
		" WHERE p.deleted_at IS NULL AND (p.scope = 'org' OR t.deleted_at IS NULL)" +
		" ORDER BY p.id ASC"
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return piipolicy.Snapshot{}, fmt.Errorf("LoadPIIPolicySnapshot query: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		p, scanErr := scanPIIPolicy(rows, encKey)
		if scanErr != nil && !errors.Is(scanErr, ErrPIIPolicyUnreadable) {
			return piipolicy.Snapshot{}, fmt.Errorf("LoadPIIPolicySnapshot scan: %w", scanErr)
		}
		snap.Entries = append(snap.Entries, p.Entry())
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return piipolicy.Snapshot{}, fmt.Errorf("LoadPIIPolicySnapshot rows: %w", rowsErr)
	}
	// Read after the rows, so that a damaged version is reported with its row.
	// The transaction shows both one state.
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(version), 0) FROM pii_policies").Scan(&snap.Version); err != nil {
		return piipolicy.Snapshot{}, fmt.Errorf("LoadPIIPolicySnapshot mark: %w", err)
	}
	return snap, nil
}

// rollbackIgnoringDone ends a read-only transaction. A transaction that is
// already finished is not an error.
func rollbackIgnoringDone(tx *sql.Tx) error {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return err
	}
	return nil
}
