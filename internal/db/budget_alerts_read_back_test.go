// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"testing"

	"modernc.org/sqlite"

	"github.com/voidmind-io/voidllm/internal/config"
)

// commitHookConnector makes connections that call hook after every committed
// write: after a Commit and after a statement executed outside a transaction.
type commitHookConnector struct {
	driver.Connector
	hook func()
}

func (c commitHookConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &commitHookConn{Conn: conn, hook: c.hook}, nil
}

type commitHookConn struct {
	driver.Conn
	hook func()
	inTx bool
}

func (c *commitHookConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.inTx = true
	return commitHookTx{Tx: tx, conn: c}, nil
}

func (c *commitHookConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	res, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	if err == nil && !c.inTx {
		c.hook()
	}
	return res, err
}

type commitHookTx struct {
	driver.Tx
	conn *commitHookConn
}

func (t commitHookTx) Commit() error {
	t.conn.inTx = false
	if err := t.Tx.Commit(); err != nil {
		return err
	}
	t.conn.hook()
	return nil
}

func (t commitHookTx) Rollback() error {
	t.conn.inTx = false
	return t.Tx.Rollback()
}

// An organization deletion that runs as soon as a write has committed does not
// turn the successful write into ErrNotFound.
func TestBudgetAlertChannelWrites_ReturnRowDeletedRightAfter(t *testing.T) {
	t.Parallel()

	name := "renamed"
	for _, tc := range []struct {
		name     string
		existing bool
		write    func(ctx context.Context, d *DB, orgID string) (*BudgetAlertChannel, error)
		wantName string
	}{
		{"create", false, func(ctx context.Context, d *DB, orgID string) (*BudgetAlertChannel, error) {
			return d.CreateBudgetAlertChannel(ctx, orgID, channelParams("ch"))
		}, "c"},
		{"update", true, func(ctx context.Context, d *DB, orgID string) (*BudgetAlertChannel, error) {
			return d.UpdateBudgetAlertChannel(ctx, orgID, "ch", BudgetAlertChannelUpdate{Name: &name})
		}, name},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "voidllm.db")
			if err := migratedTemplate.Copy(path); err != nil {
				t.Fatalf("copy migrated database: %v", err)
			}
			d, err := Open(ctx, config.DatabaseConfig{Driver: "sqlite", DSN: path})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = d.Close() })
			org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "read-back"})
			if tc.existing {
				if _, err := d.CreateBudgetAlertChannel(ctx, org.ID, channelParams("ch")); err != nil {
					t.Fatalf("CreateBudgetAlertChannel: %v", err)
				}
			}

			// The writer has its own pool; the deletion runs on the one of d.
			connector, err := sqlite.NewConnector(path)
			if err != nil {
				t.Fatalf("NewConnector: %v", err)
			}
			deletions := 0
			var deleteErr error
			hooked := sql.OpenDB(commitHookConnector{Connector: &sqliteConnector{Connector: connector}, hook: func() {
				if deletions == 0 {
					deletions++
					_, deleteErr = d.DeleteOrg(ctx, org.ID)
				}
			}})
			t.Cleanup(func() { _ = hooked.Close() })

			ch, err := tc.write(ctx, &DB{sql: hooked, dialect: SQLiteDialect{}}, org.ID)
			if deletions != 1 || deleteErr != nil {
				t.Fatalf("deletions = %d, err = %v, want 1 and nil", deletions, deleteErr)
			}
			if err != nil {
				t.Fatalf("write: %v", err)
			}
			if ch.ID != "ch" || ch.Name != tc.wantName {
				t.Errorf("channel = %q named %q, want %q named %q", ch.ID, ch.Name, "ch", tc.wantName)
			}
			if _, err := d.GetBudgetAlertChannel(ctx, org.ID, "ch"); !errors.Is(err, ErrNotFound) {
				t.Errorf("after the deletion: err = %v, want ErrNotFound", err)
			}
		})
	}
}
