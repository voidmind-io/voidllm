package db

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/voidmind-io/voidllm/internal/provider"
)

// writeWithoutYAMLKey applies a voidllm.yaml entry that has no api_key to the
// live row id of table, which is "models" or "model_deployments". A stored key
// belongs to the destination it was entered for, so update is told to remove it
// when next differs from the stored destination. One transaction holds the row
// while it is read, compared and written, so writers on other instances wait
// for it. removed reports whether the committed write removed a stored key
// because the destination changed. It returns ErrNotFound, and writes nothing,
// when there is no such row.
func (d *DB) writeWithoutYAMLKey(
	ctx context.Context,
	table, id string,
	next provider.Destination,
	update func(moved bool) (query string, args []any),
) (removed bool, err error) {
	p := d.dialect.Placeholder
	query := "SELECT provider, base_url, region, api_key_encrypted IS NOT NULL FROM " + table +
		" WHERE id = " + p(1) + " AND deleted_at IS NULL"
	_, isPostgres := d.dialect.(PostgresDialect)
	if isPostgres {
		// The lock an UPDATE takes: rows referencing this one can still be
		// inserted.
		query += " FOR NO KEY UPDATE"
	}

	err = d.WithTx(ctx, func(q Querier) error {
		if !isPostgres {
			// SQLite has no row locks. A write as the first statement takes
			// the database write lock before the row is read.
			if _, err := q.ExecContext(ctx,
				"UPDATE "+table+" SET updated_at = updated_at WHERE id = "+p(1), id); err != nil {
				return fmt.Errorf("lock row: %w", translateError(err))
			}
		}
		var providerName, baseURL, region string
		var hasKey bool
		if err := q.QueryRowContext(ctx, query, id).Scan(&providerName, &baseURL, &region, &hasKey); err != nil {
			return fmt.Errorf("read stored destination: %w", translateError(err))
		}
		if d.yamlWindowHook != nil {
			d.yamlWindowHook()
		}
		moved := provider.NewDestination(providerName, baseURL, region) != next
		removed = moved && hasKey
		updateQuery, args := update(moved)
		result, err := q.ExecContext(ctx, updateQuery, args...)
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
		return nil
	})
	if err != nil {
		return false, err
	}
	return removed, nil
}

// warnKeyRemoved reports that the YAML sync removed a stored upstream API key.
// needsKey says whether the entry needs a new one, which a Bedrock entry in IAM
// mode does not. attrs name the affected entry.
func warnKeyRemoved(ctx context.Context, log *slog.Logger, needsKey bool, attrs ...slog.Attr) {
	msg := "removed the stored upstream API key because voidllm.yaml points to another provider or address"
	if needsKey {
		msg += "; a new API key is needed"
	}
	log.LogAttrs(ctx, slog.LevelWarn, msg, attrs...)
}
