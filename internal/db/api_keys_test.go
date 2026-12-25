package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// testHMACSecret is a fixed secret used for computing key hashes in DB-layer tests.
var testHMACSecret = []byte("test-hmac-secret-for-db-layer-tests")

// mustCreateAPIKey inserts an API key and fails the test on error.
func mustCreateAPIKey(t *testing.T, d *DB, params CreateAPIKeyParams) *APIKey {
	t.Helper()
	key, err := d.CreateAPIKey(context.Background(), params)
	if err != nil {
		t.Fatalf("mustCreateAPIKey(%q): %v", params.Name, err)
	}
	return key
}

// testKeyParams builds a minimal CreateAPIKeyParams for a user_key.
// org, user, team, and createdBy must be pre-existing IDs.
func testKeyParams(orgID, userID, teamID, createdBy string) CreateAPIKeyParams {
	plaintext := "vl_uk_deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	return CreateAPIKeyParams{
		KeyHash:   keygen.Hash(plaintext, testHMACSecret),
		KeyHint:   keygen.Hint(plaintext),
		KeyType:   keygen.KeyTypeUser,
		Name:      "test key",
		OrgID:     orgID,
		UserID:    ptr(userID),
		TeamID:    ptr(teamID),
		CreatedBy: createdBy,
	}
}

// ---- CreateAPIKey -----------------------------------------------------------

func TestCreateAPIKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		setup     func(t *testing.T, d *DB) CreateAPIKeyParams
		wantErr   error
		checkFunc func(t *testing.T, got *APIKey, params CreateAPIKeyParams)
	}{
		{
			name: "user_key has correct fields and generated ID",
			setup: func(t *testing.T, d *DB) CreateAPIKeyParams {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-uk-1"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "u@example.com", DisplayName: "U"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-uk-1"})
				return testKeyParams(org.ID, user.ID, team.ID, user.ID)
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, got *APIKey, params CreateAPIKeyParams) {
				t.Helper()
				if got.ID == "" {
					t.Error("ID is empty, want non-empty UUID")
				}
				if got.KeyHash != params.KeyHash {
					t.Errorf("KeyHash = %q, want %q", got.KeyHash, params.KeyHash)
				}
				if got.KeyHint != params.KeyHint {
					t.Errorf("KeyHint = %q, want %q", got.KeyHint, params.KeyHint)
				}
				if got.KeyType != keygen.KeyTypeUser {
					t.Errorf("KeyType = %q, want %q", got.KeyType, keygen.KeyTypeUser)
				}
				if got.Name != params.Name {
					t.Errorf("Name = %q, want %q", got.Name, params.Name)
				}
				if got.OrgID != params.OrgID {
					t.Errorf("OrgID = %q, want %q", got.OrgID, params.OrgID)
				}
				if got.UserID == nil || *got.UserID != *params.UserID {
					t.Errorf("UserID = %v, want %q", got.UserID, *params.UserID)
				}
				if got.TeamID == nil || *got.TeamID != *params.TeamID {
					t.Errorf("TeamID = %v, want %q", got.TeamID, *params.TeamID)
				}
				if got.ServiceAccountID != nil {
					t.Errorf("ServiceAccountID = %v, want nil", got.ServiceAccountID)
				}
				if got.CreatedBy != params.CreatedBy {
					t.Errorf("CreatedBy = %q, want %q", got.CreatedBy, params.CreatedBy)
				}
				if got.CreatedAt == "" {
					t.Error("CreatedAt is empty")
				}
				if got.UpdatedAt == "" {
					t.Error("UpdatedAt is empty")
				}
				if got.DeletedAt != nil {
					t.Errorf("DeletedAt = %v, want nil", got.DeletedAt)
				}
			},
		},
		{
			name: "team_key has team_id set and user_id nil",
			setup: func(t *testing.T, d *DB) CreateAPIKeyParams {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-tk-1"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "u2@example.com", DisplayName: "U2"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-tk-1"})
				plaintext := "vl_tk_deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
				return CreateAPIKeyParams{
					KeyHash:   keygen.Hash(plaintext, testHMACSecret),
					KeyHint:   keygen.Hint(plaintext),
					KeyType:   keygen.KeyTypeTeam,
					Name:      "team key",
					OrgID:     org.ID,
					TeamID:    ptr(team.ID),
					CreatedBy: user.ID,
				}
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, got *APIKey, _ CreateAPIKeyParams) {
				t.Helper()
				if got.UserID != nil {
					t.Errorf("UserID = %v, want nil", got.UserID)
				}
				if got.TeamID == nil {
					t.Error("TeamID is nil, want non-nil")
				}
				if got.ServiceAccountID != nil {
					t.Errorf("ServiceAccountID = %v, want nil", got.ServiceAccountID)
				}
				if got.KeyType != keygen.KeyTypeTeam {
					t.Errorf("KeyType = %q, want %q", got.KeyType, keygen.KeyTypeTeam)
				}
			},
		},
		{
			name: "sa_key has service_account_id set and user_id/team_id nil",
			setup: func(t *testing.T, d *DB) CreateAPIKeyParams {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-sa-1"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "u3@example.com", DisplayName: "U3"})
				sa, err := d.CreateServiceAccount(context.Background(), CreateServiceAccountParams{
					Name:      "Bot",
					OrgID:     org.ID,
					CreatedBy: user.ID,
				})
				if err != nil {
					t.Fatalf("CreateServiceAccount: %v", err)
				}
				plaintext := "vl_sa_deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
				return CreateAPIKeyParams{
					KeyHash:          keygen.Hash(plaintext, testHMACSecret),
					KeyHint:          keygen.Hint(plaintext),
					KeyType:          keygen.KeyTypeSA,
					Name:             "sa key",
					OrgID:            org.ID,
					ServiceAccountID: ptr(sa.ID),
					CreatedBy:        user.ID,
				}
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, got *APIKey, _ CreateAPIKeyParams) {
				t.Helper()
				if got.UserID != nil {
					t.Errorf("UserID = %v, want nil", got.UserID)
				}
				if got.TeamID != nil {
					t.Errorf("TeamID = %v, want nil", got.TeamID)
				}
				if got.ServiceAccountID == nil {
					t.Error("ServiceAccountID is nil, want non-nil")
				}
				if got.KeyType != keygen.KeyTypeSA {
					t.Errorf("KeyType = %q, want %q", got.KeyType, keygen.KeyTypeSA)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openMigratedDB(t)
			params := tc.setup(t, d)

			got, err := d.CreateAPIKey(context.Background(), params)

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("CreateAPIKey() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && tc.checkFunc != nil {
				tc.checkFunc(t, got, params)
			}
		})
	}
}

// ---- GetAPIKey --------------------------------------------------------------

func TestGetAPIKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, d *DB) string // returns ID to look up
		wantErr error
		check   func(t *testing.T, got *APIKey)
	}{
		{
			name: "existing key returns all 19 fields populated",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "o-getkey-1"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "g1@example.com", DisplayName: "G1"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-getkey-1"})
				k := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
				return k.ID
			},
			wantErr: nil,
			check: func(t *testing.T, got *APIKey) {
				t.Helper()
				if got.ID == "" {
					t.Error("ID empty")
				}
				if got.KeyHash == "" {
					t.Error("KeyHash empty")
				}
				if got.KeyHint == "" {
					t.Error("KeyHint empty")
				}
				if got.KeyType == "" {
					t.Error("KeyType empty")
				}
				if got.Name == "" {
					t.Error("Name empty")
				}
				if got.OrgID == "" {
					t.Error("OrgID empty")
				}
				if got.CreatedBy == "" {
					t.Error("CreatedBy empty")
				}
				if got.CreatedAt == "" {
					t.Error("CreatedAt empty")
				}
				if got.UpdatedAt == "" {
					t.Error("UpdatedAt empty")
				}
				if got.DeletedAt != nil {
					t.Errorf("DeletedAt = %v, want nil", got.DeletedAt)
				}
			},
		},
		{
			name: "non-existent ID returns ErrNotFound",
			setup: func(t *testing.T, d *DB) string {
				return "00000000-0000-0000-0000-000000000000"
			},
			wantErr: ErrNotFound,
		},
		{
			name: "soft-deleted key returns ErrNotFound",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "o-getkey-del"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "del@example.com", DisplayName: "Del"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-getkey-del"})
				k := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
				if err := d.DeleteAPIKey(context.Background(), k.ID); err != nil {
					t.Fatalf("DeleteAPIKey: %v", err)
				}
				return k.ID
			},
			wantErr: ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openMigratedDB(t)
			id := tc.setup(t, d)

			got, err := d.GetAPIKey(context.Background(), id)

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("GetAPIKey() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil {
				if got == nil {
					t.Fatal("GetAPIKey() returned nil, want non-nil")
				}
				if got.ID != id {
					t.Errorf("GetAPIKey().ID = %q, want %q", got.ID, id)
				}
				if tc.check != nil {
					tc.check(t, got)
				}
			}
		})
	}
}

// ---- ListAPIKeys ------------------------------------------------------------

func TestListAPIKeys_ByOrgID(t *testing.T) {
	t.Parallel()
	d := openMigratedDB(t)
	ctx := context.Background()

	org1 := mustCreateOrg(t, d, CreateOrgParams{Name: "Org1", Slug: "list-org1"})
	org2 := mustCreateOrg(t, d, CreateOrgParams{Name: "Org2", Slug: "list-org2"})
	user := mustCreateUser(t, d, CreateUserParams{Email: "list@example.com", DisplayName: "L"})
	team1 := mustCreateTeam(t, d, CreateTeamParams{OrgID: org1.ID, Name: "T1", Slug: "t-list-1"})
	team2 := mustCreateTeam(t, d, CreateTeamParams{OrgID: org2.ID, Name: "T2", Slug: "t-list-2"})

	// Two keys in org1, one in org2.
	for i, suffix := range []string{"a", "b"} {
		_ = i
		plain := "vl_uk_listtest" + suffix + strings.Repeat("0", 40-len(suffix))
		mustCreateAPIKey(t, d, CreateAPIKeyParams{
			KeyHash:   keygen.Hash(plain, testHMACSecret),
			KeyHint:   keygen.Hint(plain),
			KeyType:   keygen.KeyTypeUser,
			Name:      "key-" + suffix,
			OrgID:     org1.ID,
			UserID:    ptr(user.ID),
			TeamID:    ptr(team1.ID),
			CreatedBy: user.ID,
		})
	}
	plain3 := "vl_uk_listtestc" + strings.Repeat("0", 38)
	mustCreateAPIKey(t, d, CreateAPIKeyParams{
		KeyHash:   keygen.Hash(plain3, testHMACSecret),
		KeyHint:   keygen.Hint(plain3),
		KeyType:   keygen.KeyTypeUser,
		Name:      "key-c",
		OrgID:     org2.ID,
		UserID:    ptr(user.ID),
		TeamID:    ptr(team2.ID),
		CreatedBy: user.ID,
	})

	keys, err := d.ListAPIKeys(ctx, org1.ID, "", nil, "", 100, false)
	if err != nil {
		t.Fatalf("ListAPIKeys() error = %v", err)
	}
	if len(keys) != 2 {
		t.Errorf("ListAPIKeys() len = %d, want 2", len(keys))
	}
	for _, k := range keys {
		if k.OrgID != org1.ID {
			t.Errorf("key OrgID = %q, want %q", k.OrgID, org1.ID)
		}
	}
}

func TestListAPIKeys_Pagination(t *testing.T) {
	t.Parallel()
	d := openMigratedDB(t)
	ctx := context.Background()

	org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "pag-keys-org"})
	user := mustCreateUser(t, d, CreateUserParams{Email: "pag@example.com", DisplayName: "P"})
	team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-pag-1"})

	for i := range 5 {
		plain := "vl_uk_pagtest" + string(rune('a'+i)) + strings.Repeat("0", 40)
		mustCreateAPIKey(t, d, CreateAPIKeyParams{
			KeyHash:   keygen.Hash(plain, testHMACSecret),
			KeyHint:   keygen.Hint(plain),
			KeyType:   keygen.KeyTypeUser,
			Name:      "pag-key-" + string(rune('a'+i)),
			OrgID:     org.ID,
			UserID:    ptr(user.ID),
			TeamID:    ptr(team.ID),
			CreatedBy: user.ID,
		})
	}

	page1, err := d.ListAPIKeys(ctx, org.ID, "", nil, "", 2, false)
	if err != nil {
		t.Fatalf("page1 error = %v", err)
	}
	if len(page1) != 2 {
		t.Fatalf("page1 len = %d, want 2", len(page1))
	}

	page2, err := d.ListAPIKeys(ctx, org.ID, "", nil, page1[len(page1)-1].ID, 2, false)
	if err != nil {
		t.Fatalf("page2 error = %v", err)
	}
	if len(page2) != 2 {
		t.Fatalf("page2 len = %d, want 2", len(page2))
	}

	page3, err := d.ListAPIKeys(ctx, org.ID, "", nil, page2[len(page2)-1].ID, 2, false)
	if err != nil {
		t.Fatalf("page3 error = %v", err)
	}
	if len(page3) != 1 {
		t.Fatalf("page3 len = %d, want 1", len(page3))
	}

	all := append(append(page1, page2...), page3...)
	for i := 1; i < len(all); i++ {
		if all[i].ID <= all[i-1].ID {
			t.Errorf("IDs not ascending: all[%d].ID=%q <= all[%d].ID=%q", i, all[i].ID, i-1, all[i-1].ID)
		}
	}
}

func TestListAPIKeys_IncludeDeleted(t *testing.T) {
	t.Parallel()
	d := openMigratedDB(t)
	ctx := context.Background()

	org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "inc-del-org"})
	user := mustCreateUser(t, d, CreateUserParams{Email: "incl@example.com", DisplayName: "I"})
	team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-inc-del"})

	plain1 := "vl_uk_live" + strings.Repeat("0", 44)
	plain2 := "vl_uk_gone" + strings.Repeat("0", 44)
	live := mustCreateAPIKey(t, d, CreateAPIKeyParams{
		KeyHash: keygen.Hash(plain1, testHMACSecret), KeyHint: keygen.Hint(plain1),
		KeyType: keygen.KeyTypeUser, Name: "live", OrgID: org.ID,
		UserID: ptr(user.ID), TeamID: ptr(team.ID), CreatedBy: user.ID,
	})
	gone := mustCreateAPIKey(t, d, CreateAPIKeyParams{
		KeyHash: keygen.Hash(plain2, testHMACSecret), KeyHint: keygen.Hint(plain2),
		KeyType: keygen.KeyTypeUser, Name: "gone", OrgID: org.ID,
		UserID: ptr(user.ID), TeamID: ptr(team.ID), CreatedBy: user.ID,
	})
	if err := d.DeleteAPIKey(ctx, gone.ID); err != nil {
		t.Fatalf("DeleteAPIKey: %v", err)
	}

	// Without includeDeleted: only live.
	active, err := d.ListAPIKeys(ctx, org.ID, "", nil, "", 100, false)
	if err != nil {
		t.Fatalf("ListAPIKeys(false) error = %v", err)
	}
	if len(active) != 1 || active[0].ID != live.ID {
		t.Errorf("ListAPIKeys(false) = %d keys, want 1 with ID %q", len(active), live.ID)
	}

	// With includeDeleted: both.
	all, err := d.ListAPIKeys(ctx, org.ID, "", nil, "", 100, true)
	if err != nil {
		t.Fatalf("ListAPIKeys(true) error = %v", err)
	}
	if len(all) != 2 {
		t.Errorf("ListAPIKeys(true) = %d keys, want 2", len(all))
	}
}

// ---- UpdateAPIKey -----------------------------------------------------------

func TestUpdateAPIKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		setup     func(t *testing.T, d *DB) *APIKey
		params    UpdateAPIKeyParams
		wantErr   error
		checkFunc func(t *testing.T, original, got *APIKey)
	}{
		{
			name: "update name only leaves other fields unchanged",
			setup: func(t *testing.T, d *DB) *APIKey {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "upd-name-org"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "upd1@example.com", DisplayName: "U"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-upd-1"})
				return mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
			},
			params:  UpdateAPIKeyParams{Name: ptr("renamed key")},
			wantErr: nil,
			checkFunc: func(t *testing.T, original, got *APIKey) {
				t.Helper()
				if got.Name != "renamed key" {
					t.Errorf("Name = %q, want %q", got.Name, "renamed key")
				}
				if got.KeyType != original.KeyType {
					t.Errorf("KeyType changed: %q != %q", got.KeyType, original.KeyType)
				}
				if got.OrgID != original.OrgID {
					t.Errorf("OrgID changed: %q != %q", got.OrgID, original.OrgID)
				}
			},
		},
		{
			name: "update limits changes daily and monthly token limits",
			setup: func(t *testing.T, d *DB) *APIKey {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "upd-limits-org"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "upd2@example.com", DisplayName: "U"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-upd-2"})
				return mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
			},
			params: UpdateAPIKeyParams{
				DailyTokenLimit:   ptr(int64(5000)),
				MonthlyTokenLimit: ptr(int64(100000)),
				RequestsPerMinute: ptr(30),
				RequestsPerDay:    ptr(500),
			},
			wantErr: nil,
			checkFunc: func(t *testing.T, _, got *APIKey) {
				t.Helper()
				if got.DailyTokenLimit != 5000 {
					t.Errorf("DailyTokenLimit = %d, want 5000", got.DailyTokenLimit)
				}
				if got.MonthlyTokenLimit != 100000 {
					t.Errorf("MonthlyTokenLimit = %d, want 100000", got.MonthlyTokenLimit)
				}
				if got.RequestsPerMinute != 30 {
					t.Errorf("RequestsPerMinute = %d, want 30", got.RequestsPerMinute)
				}
				if got.RequestsPerDay != 500 {
					t.Errorf("RequestsPerDay = %d, want 500", got.RequestsPerDay)
				}
			},
		},
		{
			name: "update expires_at sets expiry",
			setup: func(t *testing.T, d *DB) *APIKey {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "upd-exp-org"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "upd3@example.com", DisplayName: "U"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-upd-3"})
				return mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
			},
			params:  UpdateAPIKeyParams{ExpiresAt: ptr("2030-01-01T00:00:00Z")},
			wantErr: nil,
			checkFunc: func(t *testing.T, _, got *APIKey) {
				t.Helper()
				if got.ExpiresAt == nil {
					t.Fatal("ExpiresAt is nil, want non-nil")
				}
				if *got.ExpiresAt != "2030-01-01T00:00:00Z" {
					t.Errorf("ExpiresAt = %q, want %q", *got.ExpiresAt, "2030-01-01T00:00:00Z")
				}
			},
		},
		{
			name: "all-nil params returns current record unchanged",
			setup: func(t *testing.T, d *DB) *APIKey {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "upd-noop-org"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "upd4@example.com", DisplayName: "U"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-upd-4"})
				return mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
			},
			params:  UpdateAPIKeyParams{},
			wantErr: nil,
			checkFunc: func(t *testing.T, original, got *APIKey) {
				t.Helper()
				if got.Name != original.Name {
					t.Errorf("Name changed: %q != %q", got.Name, original.Name)
				}
				if got.KeyHash != original.KeyHash {
					t.Error("KeyHash changed, expected no-op update")
				}
			},
		},
		{
			name: "non-existent ID returns ErrNotFound",
			setup: func(t *testing.T, d *DB) *APIKey {
				return &APIKey{ID: "00000000-0000-0000-0000-000000000000"}
			},
			params:  UpdateAPIKeyParams{Name: ptr("ghost")},
			wantErr: ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openMigratedDB(t)
			original := tc.setup(t, d)

			got, err := d.UpdateAPIKey(context.Background(), original.ID, tc.params)

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("UpdateAPIKey() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && tc.checkFunc != nil {
				tc.checkFunc(t, original, got)
			}
		})
	}
}

// ---- DeleteAPIKey -----------------------------------------------------------

func TestDeleteAPIKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, d *DB) string
		wantErr error
	}{
		{
			name: "soft-delete makes GetAPIKey return ErrNotFound",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "del-key-org"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "dk@example.com", DisplayName: "DK"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-del-1"})
				k := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
				return k.ID
			},
			wantErr: nil,
		},
		{
			name: "non-existent ID returns ErrNotFound",
			setup: func(t *testing.T, d *DB) string {
				return "00000000-0000-0000-0000-000000000000"
			},
			wantErr: ErrNotFound,
		},
		{
			name: "already-deleted key returns ErrNotFound",
			setup: func(t *testing.T, d *DB) string {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "del-key-twice-org"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "dk2@example.com", DisplayName: "DK2"})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "t-del-2"})
				k := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
				if err := d.DeleteAPIKey(context.Background(), k.ID); err != nil {
					t.Fatalf("first DeleteAPIKey: %v", err)
				}
				return k.ID
			},
			wantErr: ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openMigratedDB(t)
			id := tc.setup(t, d)

			err := d.DeleteAPIKey(context.Background(), id)

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("DeleteAPIKey() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil {
				_, getErr := d.GetAPIKey(context.Background(), id)
				if !errors.Is(getErr, ErrNotFound) {
					t.Errorf("GetAPIKey() after delete error = %v, want ErrNotFound", getErr)
				}
			}
		})
	}
}

// ---- ChangePasswordAndRevokeOtherSessions -----------------------------------

// TestChangePasswordAndRevokeOtherSessions verifies the atomic password-change
// + session-revocation method: the new hash is persisted, other session keys are
// deleted, the excepted session key survives, and an unrelated user is unaffected.
func TestChangePasswordAndRevokeOtherSessions(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "chpwd-revoke-org"})
		user := mustCreateUser(t, d, CreateUserParams{
			Email:        "chpwd-revoke@example.com",
			DisplayName:  "CPR",
			PasswordHash: ptr("$2a$10$initialhashinitialhashinitialhashinitialhashinitialh"),
		})

		makeSessionKey := func(u *User, name string) *APIKey {
			plain := "vl_sk_" + name + strings.Repeat("0", 48-len(name))
			return mustCreateAPIKey(t, d, CreateAPIKeyParams{
				KeyHash:   keygen.Hash(plain, testHMACSecret),
				KeyHint:   keygen.Hint(plain),
				KeyType:   "session_key",
				Name:      name,
				OrgID:     org.ID,
				UserID:    ptr(u.ID),
				CreatedBy: u.ID,
			})
		}

		currentSession := makeSessionKey(user, "current0")
		otherSession := makeSessionKey(user, "other000")

		// Unrelated user — must be completely untouched.
		otherUser := mustCreateUser(t, d, CreateUserParams{Email: "chpwd-other@example.com", DisplayName: "O"})
		otherUserSession := makeSessionKey(otherUser, "otherU00")

		newHash := "$2a$10$newhashnewhashnewhashnewhashnewhashnewhashnewhashne"
		const oldHash = "$2a$10$initialhashinitialhashinitialhashinitialhashinitialh"
		// A hash that is no longer the stored one changes nothing.
		if _, err := d.ChangePasswordAndRevokeOtherSessions(ctx, user.ID, "outdated", newHash, currentSession.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("ChangePasswordAndRevokeOtherSessions() with an outdated hash = %v, want ErrNotFound", err)
		}
		revokedHashes, err := d.ChangePasswordAndRevokeOtherSessions(ctx, user.ID, oldHash, newHash, currentSession.ID)
		if err != nil {
			t.Fatalf("ChangePasswordAndRevokeOtherSessions() error = %v", err)
		}
		if len(revokedHashes) != 1 || revokedHashes[0] != otherSession.KeyHash {
			t.Errorf("revoked hashes = %v, want exactly [%s]", revokedHashes, otherSession.KeyHash)
		}

		// Password hash must be updated in the DB.
		var storedHash *string
		if err := d.SQL().QueryRowContext(ctx,
			"SELECT password_hash FROM users WHERE id = "+d.Dialect().Placeholder(1), user.ID).Scan(&storedHash); err != nil {
			t.Fatalf("read stored hash: %v", err)
		}
		if storedHash == nil || *storedHash != newHash {
			t.Errorf("stored password hash = %v, want %q", storedHash, newHash)
		}

		// Current session must still exist.
		var countCurrent int
		if err := d.SQL().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM api_keys WHERE id = "+d.Dialect().Placeholder(1), currentSession.ID).Scan(&countCurrent); err != nil {
			t.Fatalf("count current session: %v", err)
		}
		if countCurrent != 1 {
			t.Errorf("current session count = %d, want 1 (excepted session must survive)", countCurrent)
		}

		// Other session must be gone (hard-deleted).
		var countOther int
		if err := d.SQL().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM api_keys WHERE id = "+d.Dialect().Placeholder(1), otherSession.ID).Scan(&countOther); err != nil {
			t.Fatalf("count other session: %v", err)
		}
		if countOther != 0 {
			t.Errorf("other session count = %d, want 0 (must be hard-deleted)", countOther)
		}

		// Other user's session must be untouched.
		var countOtherUser int
		if err := d.SQL().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM api_keys WHERE id = "+d.Dialect().Placeholder(1), otherUserSession.ID).Scan(&countOtherUser); err != nil {
			t.Fatalf("count other user session: %v", err)
		}
		if countOtherUser != 1 {
			t.Errorf("other user session count = %d, want 1 (must not be affected)", countOtherUser)
		}
	})
}

// TestChangePasswordAndRevokeOtherSessions_NotFound verifies that calling the
// method for a non-existent user returns ErrNotFound and does not delete any
// session keys (full rollback).
func TestChangePasswordAndRevokeOtherSessions_NotFound(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "chpwd-notfound-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "chpwd-notfound@example.com", DisplayName: "NF"})

		makeSessionKey := func(name string) *APIKey {
			plain := "vl_sk_" + name + strings.Repeat("0", 48-len(name))
			return mustCreateAPIKey(t, d, CreateAPIKeyParams{
				KeyHash:   keygen.Hash(plain, testHMACSecret),
				KeyHint:   keygen.Hint(plain),
				KeyType:   "session_key",
				Name:      name,
				OrgID:     org.ID,
				UserID:    ptr(user.ID),
				CreatedBy: user.ID,
			})
		}

		session1 := makeSessionKey("nf-sess1")
		session2 := makeSessionKey("nf-sess2")

		const nonExistentUserID = "00000000-0000-0000-0000-000000000000"
		_, err := d.ChangePasswordAndRevokeOtherSessions(ctx, nonExistentUserID, "oldhash", "somehash", session1.ID)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("ChangePasswordAndRevokeOtherSessions() error = %v, want ErrNotFound", err)
		}

		// Both sessions must still exist — transaction was rolled back.
		for _, key := range []*APIKey{session1, session2} {
			var count int
			if err := d.SQL().QueryRowContext(ctx,
				"SELECT COUNT(*) FROM api_keys WHERE id = "+d.Dialect().Placeholder(1), key.ID).Scan(&count); err != nil {
				t.Fatalf("count session %s: %v", key.ID, err)
			}
			if count != 1 {
				t.Errorf("session %s count = %d, want 1 (rollback must preserve all sessions)", key.ID, count)
			}
		}
	})
}

// ---- GetUserOrgRole ---------------------------------------------------------

func TestGetUserOrgRole(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		setup    func(t *testing.T, d *DB) (userID, orgID string)
		wantRole string
		wantErr  error
	}{
		{
			name: "returns role from org_membership",
			setup: func(t *testing.T, d *DB) (string, string) {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "role-org-1"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "member@example.com", DisplayName: "M"})
				_, err := d.CreateOrgMembership(context.Background(), CreateOrgMembershipParams{
					OrgID:  org.ID,
					UserID: user.ID,
					Role:   "org_admin",
				})
				if err != nil {
					t.Fatalf("CreateOrgMembership: %v", err)
				}
				return user.ID, org.ID
			},
			wantRole: "org_admin",
			wantErr:  nil,
		},
		{
			name: "system_admin returns system_admin regardless of membership",
			setup: func(t *testing.T, d *DB) (string, string) {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "role-org-2"})
				user := mustCreateUser(t, d, CreateUserParams{
					Email:         "sysadmin@example.com",
					DisplayName:   "SA",
					IsSystemAdmin: true,
				})
				return user.ID, org.ID
			},
			wantRole: "system_admin",
			wantErr:  nil,
		},
		{
			name: "no membership and not system_admin returns ErrNotFound",
			setup: func(t *testing.T, d *DB) (string, string) {
				t.Helper()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "role-org-3"})
				user := mustCreateUser(t, d, CreateUserParams{Email: "nomember@example.com", DisplayName: "N"})
				return user.ID, org.ID
			},
			wantRole: "",
			wantErr:  ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openMigratedDB(t)
			userID, orgID := tc.setup(t, d)

			got, err := d.GetUserOrgRole(context.Background(), userID, orgID)

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("GetUserOrgRole() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && got != tc.wantRole {
				t.Errorf("GetUserOrgRole() = %q, want %q", got, tc.wantRole)
			}
		})
	}
}

// TestCreateSession_EndsExactlyTheOtherSessions verifies that the returned
// hashes match the deleted rows, and that other users' sessions and the same
// user's non-session keys survive.
func TestCreateSession_EndsExactlyTheOtherSessions(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "revoke-exact-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "revoke-exact@example.com", DisplayName: "U"})
		other := mustCreateUser(t, d, CreateUserParams{Email: "revoke-exact-other@example.com", DisplayName: "O"})

		mk := func(u *User, keyType, name string) *APIKey {
			plain := "vl_xx_" + name + strings.Repeat("0", 48-len(name))
			return mustCreateAPIKey(t, d, CreateAPIKeyParams{
				KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
				KeyType: keyType, Name: name, OrgID: org.ID, UserID: ptr(u.ID), CreatedBy: u.ID,
			})
		}
		s1 := mk(user, "session_key", "sess0001")
		s2 := mk(user, "session_key", "sess0002")
		userKey := mk(user, "user_key", "ukey0001")
		otherSession := mk(other, "session_key", "osess001")

		if err := d.SetKeyModelAccess(ctx, s1.ID, []string{"gpt-4o"}); err != nil {
			t.Fatalf("SetKeyModelAccess: %v", err)
		}

		params := func(userID *string, name string) CreateAPIKeyParams {
			plain := "vl_sk_" + name + strings.Repeat("0", 48-len(name))
			return CreateAPIKeyParams{
				KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
				KeyType: "session_key", Name: name, OrgID: org.ID, UserID: userID, CreatedBy: user.ID,
			}
		}
		unknown := "00000000-0000-0000-0000-000000000000"
		if _, _, err := d.CreateSession(ctx, params(&unknown, "unknown0"), ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("CreateSession(unknown user) = %v, want ErrNotFound", err)
		}
		if _, _, err := d.CreateSession(ctx, params(ptr(user.ID), "outdated"), "not-the-hash"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("CreateSession(outdated password) = %v, want ErrNotFound", err)
		}

		_, hashes, err := d.CreateSession(ctx, params(ptr(user.ID), "sess0003"), "")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		got := map[string]bool{}
		for _, h := range hashes {
			got[h] = true
		}
		if len(hashes) != 2 || !got[s1.KeyHash] || !got[s2.KeyHash] {
			t.Errorf("hashes = %v, want exactly the hashes of the two sessions", hashes)
		}

		exists := func(id string) bool {
			var n int
			if err := d.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM api_keys WHERE id = "+d.Dialect().Placeholder(1), id).Scan(&n); err != nil {
				t.Fatalf("count %s: %v", id, err)
			}
			return n == 1
		}
		if exists(s1.ID) || exists(s2.ID) {
			t.Error("revoked sessions still exist")
		}
		if !exists(userKey.ID) {
			t.Error("user key was deleted")
		}
		if !exists(otherSession.ID) {
			t.Error("other user's session was deleted")
		}
	})
}

func TestRevokeTeamKeysOfUser(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-revoke-team-keys"})
		u1 := mustCreateUser(t, d, CreateUserParams{Email: "u1@revoke.example", DisplayName: "U1"})
		u2 := mustCreateUser(t, d, CreateUserParams{Email: "u2@revoke.example", DisplayName: "U2"})
		teamA := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "A", Slug: "revoke-a"})
		teamB := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "B", Slug: "revoke-b"})

		n := 0
		mk := func(keyType, userID string, teamID *string) *APIKey {
			n++
			plain := fmt.Sprintf("vl_uk_revoke%04d", n)
			p := CreateAPIKeyParams{
				KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
				KeyType: keyType, Name: plain, OrgID: org.ID, TeamID: teamID, CreatedBy: u1.ID,
			}
			if userID != "" {
				p.UserID = ptr(userID)
			}
			return mustCreateAPIKey(t, d, p)
		}

		target1 := mk(keygen.KeyTypeUser, u1.ID, &teamA.ID)
		target2 := mk(keygen.KeyTypeUser, u1.ID, &teamA.ID)
		alreadyDeleted := mk(keygen.KeyTypeUser, u1.ID, &teamA.ID)
		if err := d.DeleteAPIKey(ctx, alreadyDeleted.ID); err != nil {
			t.Fatalf("DeleteAPIKey: %v", err)
		}
		keep := []*APIKey{
			mk(keygen.KeyTypeUser, u1.ID, nil),
			mk(keygen.KeyTypeUser, u1.ID, &teamB.ID),
			mk(keygen.KeyTypeUser, u2.ID, &teamA.ID),
			mk(keygen.KeyTypeTeam, "", &teamA.ID),
			mk(keygen.KeyTypeSA, "", &teamA.ID),
		}

		hashes, err := d.RevokeTeamKeysOfUser(ctx, u1.ID, teamA.ID)
		if err != nil {
			t.Fatalf("RevokeTeamKeysOfUser: %v", err)
		}
		got := map[string]bool{}
		for _, h := range hashes {
			got[h] = true
		}
		if len(hashes) != 2 || !got[target1.KeyHash] || !got[target2.KeyHash] {
			t.Errorf("hashes = %v, want exactly the hashes of the two active team-bound keys", hashes)
		}
		all, err := d.ListAPIKeys(ctx, org.ID, "", nil, "", 100, true)
		if err != nil {
			t.Fatalf("ListAPIKeys: %v", err)
		}
		deleted := map[string]bool{}
		for _, k := range all {
			deleted[k.ID] = k.DeletedAt != nil
		}
		for _, k := range []*APIKey{target1, target2} {
			if !deleted[k.ID] {
				t.Errorf("key %s not soft-deleted", k.ID)
			}
		}
		for _, k := range keep {
			if deleted[k.ID] {
				t.Errorf("key %s must stay active", k.ID)
			}
		}

		again, err := d.RevokeTeamKeysOfUser(ctx, u1.ID, teamA.ID)
		if err != nil || len(again) != 0 {
			t.Errorf("second call = %v, %v; want no hashes and no error", again, err)
		}
	})
}

func TestDeleteTeamMembershipAndRevokeKeys(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "org-del-membership-keys"})
		u1 := mustCreateUser(t, d, CreateUserParams{Email: "u1@delmem.example", DisplayName: "U1"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "A", Slug: "delmem-a"})
		other := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "B", Slug: "delmem-b"})
		m, err := d.CreateTeamMembership(ctx, CreateTeamMembershipParams{TeamID: team.ID, UserID: u1.ID, Role: "member"})
		if err != nil {
			t.Fatalf("CreateTeamMembership: %v", err)
		}

		mk := func(plain string, teamID *string) *APIKey {
			return mustCreateAPIKey(t, d, CreateAPIKeyParams{
				KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
				KeyType: keygen.KeyTypeUser, Name: plain, OrgID: org.ID, TeamID: teamID,
				UserID: ptr(u1.ID), CreatedBy: u1.ID,
			})
		}
		bound := mk("vl_uk_delmem0001", &team.ID)
		kept := mk("vl_uk_delmem0002", &other.ID)

		if _, err := d.DeleteTeamMembershipAndRevokeKeys(ctx, "no-such-membership", u1.ID, team.ID, false); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unknown membership err = %v, want ErrNotFound", err)
		}
		if ok, _ := d.IsTeamMember(ctx, u1.ID, team.ID); !ok {
			t.Fatal("membership must be untouched after a failed delete")
		}

		hashes, err := d.DeleteTeamMembershipAndRevokeKeys(ctx, m.ID, u1.ID, team.ID, false)
		if err != nil {
			t.Fatalf("DeleteTeamMembershipAndRevokeKeys: %v", err)
		}
		if len(hashes) != 1 || hashes[0] != bound.KeyHash {
			t.Errorf("hashes = %v, want [%s]", hashes, bound.KeyHash)
		}
		if ok, _ := d.IsTeamMember(ctx, u1.ID, team.ID); ok {
			t.Error("membership still present")
		}
		if _, err := d.GetAPIKey(ctx, bound.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("team-bound key err = %v, want ErrNotFound", err)
		}
		if _, err := d.GetAPIKey(ctx, kept.ID); err != nil {
			t.Errorf("other key: %v", err)
		}
	})
}
