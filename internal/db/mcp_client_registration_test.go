package db

import (
	"context"
	"testing"
)

func TestMCPServer_ClientRegistrationPreference(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		def := mustCreateMCPServer(t, d, defaultMCPParams("pref-default"))
		if def.OAuthClientRegistration != OAuthClientRegistrationAuto {
			t.Errorf("default preference = %q, want auto", def.OAuthClientRegistration)
		}
		params := defaultMCPParams("pref-dcr")
		params.OAuthClientRegistration = OAuthClientRegistrationDCR
		s := mustCreateMCPServer(t, d, params)
		if s.OAuthClientRegistration != OAuthClientRegistrationDCR {
			t.Errorf("created preference = %q, want dcr", s.OAuthClientRegistration)
		}
		cimd := OAuthClientRegistrationCIMD
		updated, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{OAuthClientRegistration: &cimd})
		if err != nil {
			t.Fatalf("UpdateMCPServer: %v", err)
		}
		if updated.OAuthClientRegistration != OAuthClientRegistrationCIMD {
			t.Errorf("updated preference = %q, want cimd", updated.OAuthClientRegistration)
		}
		got, err := d.GetMCPServer(ctx, s.ID)
		if err != nil || got.OAuthClientRegistration != OAuthClientRegistrationCIMD {
			t.Errorf("stored preference = %v, %v", got, err)
		}
	})
}

func TestMigration0034_DownThenUp(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		s := mustCreateMCPServer(t, d, defaultMCPParams("m0034"))
		if !columnExists(t, d, "mcp_servers", "oauth_client_registration") {
			t.Fatal("column missing after the up migration")
		}
		execInTx(t, d, readMigration0020(t, "0034_mcp_oauth_client_registration.down.sql"))
		if columnExists(t, d, "mcp_servers", "oauth_client_registration") {
			t.Fatal("column still exists after the down migration")
		}
		execInTx(t, d, readMigration0020(t, "0034_mcp_oauth_client_registration.up.sql"))
		got, err := d.GetMCPServer(context.Background(), s.ID)
		if err != nil {
			t.Fatalf("GetMCPServer after down and up: %v", err)
		}
		if got.OAuthClientRegistration != OAuthClientRegistrationAuto {
			t.Errorf("preference after down+up = %q, want auto", got.OAuthClientRegistration)
		}
	})
}
