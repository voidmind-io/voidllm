package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// DestinationGuard makes an update of a model or deployment conditional on the
// row still having the values the caller validated against. It keeps two
// concurrent updates from combining an API key with a destination it was not
// entered for. When the row has moved on, the update is rejected with
// ErrDestinationChanged and nothing is written.
type DestinationGuard struct {
	// Provider is the provider the caller read.
	Provider string
	// BaseURL is the stored base URL the caller read.
	BaseURL string
	// Region is the stored AWS region the caller read.
	Region string
	// NoAPIKey additionally requires that no API key is stored. It is set for
	// an update that moves the destination without supplying a key.
	NoAPIKey bool
}

// condition returns the SQL to append to the WHERE clause of an update and its
// arguments. argN is the number of the next placeholder.
func (g *DestinationGuard) condition(p func(int) string, argN int) (string, []any) {
	cond := " AND provider = " + p(argN) + " AND base_url = " + p(argN+1) + " AND region = " + p(argN+2)
	if g.NoAPIKey {
		cond += " AND api_key_encrypted IS NULL"
	}
	return cond, []any{g.Provider, g.BaseURL, g.Region}
}

// guardMissError explains why a guarded update matched no row: ErrNotFound when
// the row is gone, ErrDestinationChanged when it exists but has moved on.
// existsQuery selects the id of the live row.
func guardMissError(ctx context.Context, q Querier, existsQuery, id string) error {
	var found string
	err := q.QueryRowContext(ctx, existsQuery, id).Scan(&found)
	switch {
	case err == nil:
		return ErrDestinationChanged
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	default:
		return fmt.Errorf("check row: %w", err)
	}
}
