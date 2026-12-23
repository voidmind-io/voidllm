package admin_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// rotateKeyURL returns the rotate endpoint URL for a given key within an org.
func rotateKeyURL(orgID, keyID string) string {
	return "/api/v1/orgs/" + orgID + "/keys/" + keyID + "/rotate"
}

// mustCreateUserKeyViaAPI creates a user_key by calling the CreateAPIKey handler
// and returns the created key's ID and plaintext value.
func mustCreateUserKeyViaAPI(t *testing.T, app *fiber.App, orgID, userID, teamID, callerKey string) (keyID, plaintext string) {
	t.Helper()
	body := map[string]any{
		"name":     "rotate-test-key",
		"key_type": keygen.KeyTypeUser,
		"user_id":  userID,
		"team_id":  teamID,
	}
	req := httptest.NewRequest("POST", keysURL(orgID), bodyJSON(t, body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("mustCreateUserKeyViaAPI: app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != fiber.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("mustCreateUserKeyViaAPI: status = %d, want 201; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)
	keyID = got["id"].(string)
	plaintext = got["key"].(string)
	return keyID, plaintext
}

// mustCreateSessionKeyInDB inserts a session_key row directly via the DB layer,
// bypassing the CreateAPIKey handler (which rejects session keys).
func mustCreateSessionKeyInDB(t *testing.T, database *db.DB, orgID, userID, createdBy string) *db.APIKey {
	t.Helper()
	plaintext, err := keygen.Generate(keygen.KeyTypeSession)
	if err != nil {
		t.Fatalf("mustCreateSessionKeyInDB: generate: %v", err)
	}
	keyHash := keygen.Hash(plaintext, testHMACSecret)
	keyHint := keygen.Hint(plaintext)

	apiKey, err := database.CreateAPIKey(context.Background(), db.CreateAPIKeyParams{
		KeyHash:   keyHash,
		KeyHint:   keyHint,
		KeyType:   keygen.KeyTypeSession,
		Name:      "session-key-for-rotate-test",
		OrgID:     orgID,
		UserID:    &userID,
		CreatedBy: createdBy,
	})
	if err != nil {
		t.Fatalf("mustCreateSessionKeyInDB: CreateAPIKey: %v", err)
	}
	return apiKey
}

// ---- POST /api/v1/orgs/:org_id/keys/:key_id/rotate --------------------------

func TestRotateAPIKey_MemberRotatesOwnKey(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_MemberOwn?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-member-own-org")
	user := mustCreateUser(t, database, "rotate-member@example.com", "Rotate Member")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-member-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)

	// The member's caller key — used both to create the target key and to rotate it.
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleMember, org.ID, user.ID)

	// Create a user_key owned by this member.
	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, user.ID, team.ID, callerKey)

	// Rotate it.
	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	// new_key must contain a plaintext key and a hint.
	newKey, ok := got["new_key"].(map[string]any)
	if !ok {
		t.Fatalf("response missing 'new_key' object; got: %v", got)
	}
	plaintextNew, ok := newKey["key"].(string)
	if !ok || plaintextNew == "" {
		t.Errorf("new_key.key is absent or empty; got: %v", newKey)
	}
	hint, ok := newKey["hint"].(string)
	if !ok || hint == "" {
		t.Errorf("new_key.hint is absent or empty; got: %v", newKey)
	}

	// old_key must have expires_at set (grace period).
	oldKey, ok := got["old_key"].(map[string]any)
	if !ok {
		t.Fatalf("response missing 'old_key' object; got: %v", got)
	}
	oldExpiresAt, ok := oldKey["expires_at"].(string)
	if !ok || oldExpiresAt == "" {
		t.Errorf("old_key.expires_at is absent or empty; got: %v", oldKey)
	}

	// The new key must start with the user_key prefix.
	if !strings.HasPrefix(plaintextNew, keygen.PrefixUser) {
		t.Errorf("new_key.key = %q, want prefix %q", plaintextNew, keygen.PrefixUser)
	}
}

func TestRotateAPIKey_ResponseFields(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_Fields?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-fields-org")
	user := mustCreateUser(t, database, "rotate-fields@example.com", "Rotate Fields")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-fields-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, user.ID, team.ID, callerKey)

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	// Verify new_key fields.
	newKey, _ := got["new_key"].(map[string]any)
	if newKey == nil {
		t.Fatalf("new_key missing from response")
	}
	for _, field := range []string{"id", "key", "hint"} {
		v, ok := newKey[field].(string)
		if !ok || v == "" {
			t.Errorf("new_key.%s is absent or empty; got: %v", field, newKey)
		}
	}

	// Verify old_key fields.
	oldKey, _ := got["old_key"].(map[string]any)
	if oldKey == nil {
		t.Fatalf("old_key missing from response")
	}
	for _, field := range []string{"id", "hint"} {
		v, ok := oldKey[field].(string)
		if !ok || v == "" {
			t.Errorf("old_key.%s is absent or empty; got: %v", field, oldKey)
		}
	}
	// old_key must NOT expose the plaintext key.
	if _, exists := oldKey["key"]; exists {
		t.Errorf("old_key must not contain plaintext 'key' field")
	}
}

func TestRotateAPIKey_MemberCannotRotateOtherUsersKey(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_CrossUser?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-cross-user-org")
	owner := mustCreateUser(t, database, "rotate-owner@example.com", "Owner")
	attacker := mustCreateUser(t, database, "rotate-attacker@example.com", "Attacker")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-cross-user-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, owner.ID)
	mustCreateUserMemberships(t, database, org.ID, team.ID, attacker.ID)

	// Create a key owned by 'owner', using an org_admin caller key.
	adminKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, owner.ID)
	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, owner.ID, team.ID, adminKey)

	// 'attacker' is a member scoped to their own user ID — cannot rotate owner's key.
	attackerKey := addTestKeyWithUser(t, keyCache, auth.RoleMember, org.ID, attacker.ID)

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+attackerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusNotFound {
		b, _ := io.ReadAll(resp.Body)
		t.Errorf("status = %d, want 404; body: %s", resp.StatusCode, b)
	}
}

func TestRotateAPIKey_DeletedKeyReturns404(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_Deleted?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-deleted-org")
	user := mustCreateUser(t, database, "rotate-deleted@example.com", "Del User")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-deleted-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, user.ID, team.ID, callerKey)

	// Soft-delete the key directly.
	if err := database.DeleteAPIKey(context.Background(), keyID); err != nil {
		t.Fatalf("DeleteAPIKey: %v", err)
	}

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusNotFound {
		b, _ := io.ReadAll(resp.Body)
		t.Errorf("status = %d, want 404; body: %s", resp.StatusCode, b)
	}
}

func TestRotateAPIKey_SessionKeyReturns400(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_Session?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-session-org")
	user := mustCreateUser(t, database, "rotate-session@example.com", "Session User")
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	// Insert a session_key directly — the handler forbids rotating it.
	sessionKey := mustCreateSessionKeyInDB(t, database, org.ID, user.ID, user.ID)

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, sessionKey.ID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusBadRequest {
		b, _ := io.ReadAll(resp.Body)
		t.Errorf("status = %d, want 400; body: %s", resp.StatusCode, b)
	}

	var body map[string]any
	decodeBody(t, resp.Body, &body)
	// Error envelope: {"error": {"code": "...", "message": "..."}}
	errObj, _ := body["error"].(map[string]any)
	msg, _ := errObj["message"].(string)
	if !strings.Contains(msg, "only user, team, and service account keys can be rotated") {
		t.Errorf("error message = %q, want it to mention 'only user, team, and service account keys can be rotated'", msg)
	}
}

func TestRotateAPIKey_GracePeriodIsSet(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_GracePeriod?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-grace-org")
	user := mustCreateUser(t, database, "rotate-grace@example.com", "Grace User")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-grace-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, user.ID, team.ID, callerKey)

	before := time.Now().UTC()

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	after := time.Now().UTC()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	oldKey, _ := got["old_key"].(map[string]any)
	if oldKey == nil {
		t.Fatalf("old_key missing from response")
	}
	expiresAtStr, ok := oldKey["expires_at"].(string)
	if !ok || expiresAtStr == "" {
		t.Fatalf("old_key.expires_at is absent; got: %v", oldKey)
	}

	expiresAt, err := time.Parse(time.RFC3339, expiresAtStr)
	if err != nil {
		t.Fatalf("parse old_key.expires_at %q: %v", expiresAtStr, err)
	}

	// Grace deadline must be approximately now + 24h.
	// Allow 5 seconds of tolerance on each side for test execution time.
	const gracePeriod = 24 * time.Hour
	const tolerance = 5 * time.Second
	lowerBound := before.Add(gracePeriod - tolerance)
	upperBound := after.Add(gracePeriod + tolerance)

	if expiresAt.Before(lowerBound) || expiresAt.After(upperBound) {
		t.Errorf("old_key.expires_at = %v, want approximately now+24h (between %v and %v)",
			expiresAt, lowerBound, upperBound)
	}
}

func TestRotateAPIKey_ExistingShorterExpiryIsPreserved(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_ShorterExpiry?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-short-expiry-org")
	user := mustCreateUser(t, database, "rotate-short@example.com", "Short Expiry User")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-short-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	// Create a key that expires in 1 hour — shorter than the 24h grace period.
	shortExpiry := time.Now().UTC().Add(1 * time.Hour).Format(time.RFC3339)
	body := map[string]any{
		"name":       "short-expiry-key",
		"key_type":   keygen.KeyTypeUser,
		"user_id":    user.ID,
		"team_id":    team.ID,
		"expires_at": shortExpiry,
	}
	createReq := httptest.NewRequest("POST", keysURL(org.ID), bodyJSON(t, body))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("Authorization", "Bearer "+callerKey)

	createResp, err := app.Test(createReq, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var created map[string]any
	decodeBody(t, createResp.Body, &created)
	createResp.Body.Close()
	keyID := created["id"].(string)

	// Rotate the key.
	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	oldKey, _ := got["old_key"].(map[string]any)
	if oldKey == nil {
		t.Fatalf("old_key missing from response")
	}
	expiresAtStr, ok := oldKey["expires_at"].(string)
	if !ok || expiresAtStr == "" {
		t.Fatalf("old_key.expires_at is absent; got: %v", oldKey)
	}

	expiresAt, err := time.Parse(time.RFC3339, expiresAtStr)
	if err != nil {
		t.Fatalf("parse old_key.expires_at %q: %v", expiresAtStr, err)
	}

	// The expiry must be preserved at approximately 1 hour from now, not 24h.
	// Allow 30 seconds of tolerance.
	const tolerance = 30 * time.Second
	upperBound := time.Now().UTC().Add(1*time.Hour + tolerance)

	if expiresAt.After(upperBound) {
		t.Errorf("old_key.expires_at = %v, want it to be <= 1h from now (the original shorter expiry), got > %v",
			expiresAt, upperBound)
	}
}

// TestRotateAPIKey_OffsetExpiresAtIsCanonicalizedForBothKeys verifies that when
// an existing key's stored expires_at is a non-canonical RFC3339 variant (a
// numeric UTC offset instead of "Z") and is shorter than the rotation grace
// period, rotation normalizes it to canonical form for both the retained old
// key and the new key that copies the same expiry.
func TestRotateAPIKey_OffsetExpiresAtIsCanonicalizedForBothKeys(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_OffsetExpiry?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-offset-expiry-org")
	user := mustCreateUser(t, database, "rotate-offset@example.com", "Offset Expiry User")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-offset-expiry-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, user.ID, team.ID, callerKey)

	// Overwrite the stored expires_at directly with a non-canonical RFC3339
	// variant (a numeric +02:00 offset instead of "Z"), representing an
	// instant one hour from now — shorter than the 24h rotation grace
	// period — so the "keep the existing shorter expiry" branch is taken.
	offsetLoc := time.FixedZone("", 2*60*60)
	offsetExpiresAt := time.Now().Add(1 * time.Hour).In(offsetLoc).Format(time.RFC3339)
	if _, err := database.SQL().ExecContext(context.Background(),
		"UPDATE api_keys SET expires_at = ? WHERE id = ?", offsetExpiresAt, keyID); err != nil {
		t.Fatalf("set offset expires_at: %v", err)
	}

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	newKey, _ := got["new_key"].(map[string]any)
	if newKey == nil {
		t.Fatalf("new_key missing from response")
	}
	newKeyID, _ := newKey["id"].(string)
	if newKeyID == "" {
		t.Fatalf("new_key.id missing from response")
	}

	var oldStored, newStored string
	if err := database.SQL().QueryRowContext(context.Background(),
		"SELECT expires_at FROM api_keys WHERE id = ?", keyID,
	).Scan(&oldStored); err != nil {
		t.Fatalf("read old key expires_at: %v", err)
	}
	if err := database.SQL().QueryRowContext(context.Background(),
		"SELECT expires_at FROM api_keys WHERE id = ?", newKeyID,
	).Scan(&newStored); err != nil {
		t.Fatalf("read new key expires_at: %v", err)
	}

	if _, err := time.Parse(db.TimestampLayout, oldStored); err != nil {
		t.Errorf("old key expires_at stored in DB = %q, not canonical db.TimestampLayout shape: %v", oldStored, err)
	}
	if _, err := time.Parse(db.TimestampLayout, newStored); err != nil {
		t.Errorf("new key expires_at stored in DB = %q, not canonical db.TimestampLayout shape: %v", newStored, err)
	}
}

func TestRotateAPIKey_NewKeyHasSameMetadata(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_Metadata?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-metadata-org")
	user := mustCreateUser(t, database, "rotate-meta@example.com", "Meta User")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-meta-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	// Create a key with non-default limits so we can verify they are copied.
	body := map[string]any{
		"name":                "meta-test-key",
		"key_type":            keygen.KeyTypeUser,
		"user_id":             user.ID,
		"team_id":             team.ID,
		"daily_token_limit":   float64(5000),
		"monthly_token_limit": float64(50000),
		"requests_per_minute": float64(10),
		"requests_per_day":    float64(100),
	}
	createReq := httptest.NewRequest("POST", keysURL(org.ID), bodyJSON(t, body))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("Authorization", "Bearer "+callerKey)

	createResp, err := app.Test(createReq, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var created map[string]any
	decodeBody(t, createResp.Body, &created)
	createResp.Body.Close()
	oldKeyID := created["id"].(string)

	// Rotate.
	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, oldKeyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	// Retrieve the new key to verify its metadata.
	newKey, _ := got["new_key"].(map[string]any)
	if newKey == nil {
		t.Fatalf("new_key missing from response")
	}
	newKeyID, _ := newKey["id"].(string)
	if newKeyID == "" {
		t.Fatalf("new_key.id is empty")
	}

	getReq := httptest.NewRequest("GET", keyItemURL(org.ID, newKeyID), nil)
	getReq.Header.Set("Authorization", "Bearer "+callerKey)

	getResp, err := app.Test(getReq, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("get new key: %v", err)
	}
	defer getResp.Body.Close()

	if getResp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(getResp.Body)
		t.Fatalf("GET new key status = %d; body: %s", getResp.StatusCode, b)
	}

	var newKeyDetails map[string]any
	decodeBody(t, getResp.Body, &newKeyDetails)

	if newKeyDetails["key_type"] != keygen.KeyTypeUser {
		t.Errorf("new key key_type = %q, want %q", newKeyDetails["key_type"], keygen.KeyTypeUser)
	}
	if newKeyDetails["org_id"] != org.ID {
		t.Errorf("new key org_id = %q, want %q", newKeyDetails["org_id"], org.ID)
	}
	if newKeyDetails["daily_token_limit"] != float64(5000) {
		t.Errorf("new key daily_token_limit = %v, want 5000", newKeyDetails["daily_token_limit"])
	}
	if newKeyDetails["monthly_token_limit"] != float64(50000) {
		t.Errorf("new key monthly_token_limit = %v, want 50000", newKeyDetails["monthly_token_limit"])
	}
	if newKeyDetails["requests_per_minute"] != float64(10) {
		t.Errorf("new key requests_per_minute = %v, want 10", newKeyDetails["requests_per_minute"])
	}
	if newKeyDetails["requests_per_day"] != float64(100) {
		t.Errorf("new key requests_per_day = %v, want 100", newKeyDetails["requests_per_day"])
	}
}

func TestRotateAPIKey_OrgAdminCanRotateLowerRankedMembersKey(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_OrgAdmin?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-orgadmin-org")
	owner := mustCreateUser(t, database, "rotate-owner2@example.com", "Owner2")
	admin := mustCreateUser(t, database, "rotate-admin@example.com", "Admin")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-orgadmin-team")
	// The key owner is a plain org member so the org_admin outranks it.
	if _, err := database.CreateOrgMembership(context.Background(), db.CreateOrgMembershipParams{
		OrgID: org.ID, UserID: owner.ID, Role: auth.RoleMember,
	}); err != nil {
		t.Fatalf("CreateOrgMembership: %v", err)
	}
	if _, err := database.CreateTeamMembership(context.Background(), db.CreateTeamMembershipParams{
		TeamID: team.ID, UserID: owner.ID, Role: auth.RoleMember,
	}); err != nil {
		t.Fatalf("CreateTeamMembership: %v", err)
	}
	mustCreateUserMemberships(t, database, org.ID, team.ID, admin.ID)

	// Use org_admin key to create a key owned by 'owner'.
	adminKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, admin.ID)
	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, owner.ID, team.ID, adminKey)

	// The org_admin (admin user) rotates a key they don't own — must succeed.
	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+adminKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Errorf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}
}

func TestRotateAPIKey_NotFound(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_NotFound?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "rotate-notfound-org")
	user := mustCreateUser(t, database, "rotate-nf@example.com", "NF User")
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, "00000000-0000-0000-0000-000000000000"), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusNotFound {
		b, _ := io.ReadAll(resp.Body)
		t.Errorf("status = %d, want 404; body: %s", resp.StatusCode, b)
	}
}

func TestRotateAPIKey_CrossOrgKeyReturns404(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_CrossOrg?mode=memory&cache=private")

	orgA := mustCreateOrg(t, database, "Org A", "rotate-cross-org-a")
	orgB := mustCreateOrg(t, database, "Org B", "rotate-cross-org-b")
	userA := mustCreateUser(t, database, "rotate-cross-a@example.com", "User A")
	userB := mustCreateUser(t, database, "rotate-cross-b@example.com", "User B")
	teamA := mustCreateTeam(t, database, orgA.ID, "Dev A", "rotate-cross-team-a")
	teamB := mustCreateTeam(t, database, orgB.ID, "Dev B", "rotate-cross-team-b")
	mustCreateUserMemberships(t, database, orgA.ID, teamA.ID, userA.ID)
	mustCreateUserMemberships(t, database, orgB.ID, teamB.ID, userB.ID)

	// Create a key in orgB.
	adminKeyB := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, orgB.ID, userB.ID)
	keyIDInOrgB, _ := mustCreateUserKeyViaAPI(t, app, orgB.ID, userB.ID, teamB.ID, adminKeyB)

	// Try to rotate orgB's key using orgA's admin.
	adminKeyA := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, orgA.ID, userA.ID)
	req := httptest.NewRequest("POST", rotateKeyURL(orgA.ID, keyIDInOrgB), nil)
	req.Header.Set("Authorization", "Bearer "+adminKeyA)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusNotFound {
		b, _ := io.ReadAll(resp.Body)
		t.Errorf("status = %d, want 404; body: %s", resp.StatusCode, b)
	}
}

func TestRotateAPIKey_NoAuth(t *testing.T) {
	t.Parallel()

	app, database, _ := setupTestApp(t, "file:TestRotateAPIKey_NoAuth?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "rotate-noauth-org")

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, "00000000-0000-0000-0000-000000000000"), nil)
	// No Authorization header.

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}

func TestRotateAPIKey_NewKeyAddedToCache(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_Cache?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-cache-org")
	user := mustCreateUser(t, database, "rotate-cache@example.com", "Cache User")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-cache-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, user.ID, team.ID, callerKey)

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	newKey, _ := got["new_key"].(map[string]any)
	if newKey == nil {
		t.Fatalf("new_key missing from response")
	}
	newPlaintext, _ := newKey["key"].(string)
	if newPlaintext == "" {
		t.Fatalf("new_key.key is empty")
	}

	// The new key must be in the auth cache so it can authenticate immediately.
	newKeyHash := keygen.Hash(newPlaintext, testHMACSecret)
	if _, ok := keyCache.Get(newKeyHash); !ok {
		t.Error("new key not found in auth cache after rotation, want it to be cached")
	}
}

// TestRotateAPIKey_NewKeyCacheHasFullLimitsImmediately verifies that the cache
// entry for a rotated key already carries the org, team, and per-user limit
// hierarchy — populated via db.LoadActiveKey + auth.KeyInfoFromRecord — from
// the moment rotation completes, instead of waiting for the next periodic
// cache reload (up to 30s later).
func TestRotateAPIKey_NewKeyCacheHasFullLimitsImmediately(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_CacheFullLimits?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-cache-limits-org")
	if _, err := database.SQL().ExecContext(context.Background(),
		"UPDATE organizations SET daily_token_limit = 33000 WHERE id = ?", org.ID); err != nil {
		t.Fatalf("set org limits: %v", err)
	}

	user := mustCreateUser(t, database, "rotate-cache-limits@example.com", "Cache Limits User")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-cache-limits-team")
	if _, err := database.SQL().ExecContext(context.Background(),
		"UPDATE teams SET requests_per_minute = 18 WHERE id = ?", team.ID); err != nil {
		t.Fatalf("set team limits: %v", err)
	}
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)

	memberships, err := database.ListOrgMemberships(context.Background(), org.ID, "", 100)
	if err != nil {
		t.Fatalf("ListOrgMemberships: %v", err)
	}
	var membershipID string
	for _, m := range memberships {
		if m.UserID == user.ID {
			membershipID = m.ID
		}
	}
	if membershipID == "" {
		t.Fatal("membership not found")
	}
	userDaily := int64(4_444)
	if _, err := database.UpdateOrgMembership(context.Background(), membershipID, db.UpdateOrgMembershipParams{
		DailyTokenLimit: &userDaily,
	}); err != nil {
		t.Fatalf("UpdateOrgMembership: %v", err)
	}

	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)
	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, user.ID, team.ID, callerKey)

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)
	newKey, _ := got["new_key"].(map[string]any)
	if newKey == nil {
		t.Fatal("new_key missing from response")
	}
	newPlaintext, _ := newKey["key"].(string)
	if newPlaintext == "" {
		t.Fatal("new_key.key is empty")
	}

	ki, ok := keyCache.Get(keygen.Hash(newPlaintext, testHMACSecret))
	if !ok {
		t.Fatal("rotated key not found in cache")
	}
	if ki.OrgDailyTokenLimit != 33_000 {
		t.Errorf("OrgDailyTokenLimit = %d, want 33000 (must be populated immediately)", ki.OrgDailyTokenLimit)
	}
	if ki.TeamRequestsPerMinute != 18 {
		t.Errorf("TeamRequestsPerMinute = %d, want 18 (must be populated immediately)", ki.TeamRequestsPerMinute)
	}
	if ki.UserDailyTokenLimit != 4_444 {
		t.Errorf("UserDailyTokenLimit = %d, want 4444 (per-user membership limit must be populated immediately)", ki.UserDailyTokenLimit)
	}
}

// TestRotateAPIKey_GraceExpiresAtIsCanonical verifies that the old key's
// grace-period expires_at — both as rendered in the JSON response and as
// stored in the database — is in the exact canonical db.TimestampLayout
// shape ("YYYY-MM-DDTHH:MM:SSZ": UTC, second precision, no fractional
// seconds, no numeric offset), not merely some RFC3339-parseable variant.
func TestRotateAPIKey_GraceExpiresAtIsCanonical(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_GraceCanonical?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Acme", "rotate-grace-canonical-org")
	user := mustCreateUser(t, database, "rotate-grace-canonical@example.com", "Grace Canonical User")
	team := mustCreateTeam(t, database, org.ID, "Dev", "rotate-grace-canonical-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	keyID, _ := mustCreateUserKeyViaAPI(t, app, org.ID, user.ID, team.ID, callerKey)

	req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
	req.Header.Set("Authorization", "Bearer "+callerKey)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, b)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	oldKey, _ := got["old_key"].(map[string]any)
	if oldKey == nil {
		t.Fatalf("old_key missing from response")
	}
	oldKeyID, _ := oldKey["id"].(string)
	if oldKeyID == "" {
		t.Fatalf("old_key.id missing from response")
	}
	respExpiresAt, ok := oldKey["expires_at"].(string)
	if !ok || respExpiresAt == "" {
		t.Fatalf("old_key.expires_at is absent or empty; got: %v", oldKey)
	}
	if _, err := time.Parse(db.TimestampLayout, respExpiresAt); err != nil {
		t.Errorf("old_key.expires_at in response = %q, not canonical db.TimestampLayout shape: %v", respExpiresAt, err)
	}

	var storedExpiresAt string
	if err := database.SQL().QueryRowContext(context.Background(),
		"SELECT expires_at FROM api_keys WHERE id = ?", oldKeyID,
	).Scan(&storedExpiresAt); err != nil {
		t.Fatalf("read stored expires_at: %v", err)
	}
	if _, err := time.Parse(db.TimestampLayout, storedExpiresAt); err != nil {
		t.Errorf("old_key expires_at stored in DB = %q, not canonical db.TimestampLayout shape: %v", storedExpiresAt, err)
	}
	if storedExpiresAt != respExpiresAt {
		t.Errorf("stored expires_at %q does not match response expires_at %q", storedExpiresAt, respExpiresAt)
	}
}

// TestRotateAPIKey_KeyTypeVariants verifies that rotation works for all
// routable key types: user_key, team_key, and sa_key.
func TestRotateAPIKey_KeyTypeVariants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setupKey   func(t *testing.T, database *db.DB, org *db.Org, user *db.User, team *db.Team, callerID string) (keyID string)
		wantPrefix string
	}{
		{
			name: "rotate user_key",
			setupKey: func(t *testing.T, database *db.DB, org *db.Org, user *db.User, team *db.Team, callerID string) string {
				t.Helper()
				plaintext, err := keygen.Generate(keygen.KeyTypeUser)
				if err != nil {
					t.Fatalf("generate user key: %v", err)
				}
				apiKey, err := database.CreateAPIKey(context.Background(), db.CreateAPIKeyParams{
					KeyHash:   keygen.Hash(plaintext, testHMACSecret),
					KeyHint:   keygen.Hint(plaintext),
					KeyType:   keygen.KeyTypeUser,
					Name:      "variant-user-key",
					OrgID:     org.ID,
					UserID:    &user.ID,
					TeamID:    &team.ID,
					CreatedBy: callerID,
				})
				if err != nil {
					t.Fatalf("CreateAPIKey user: %v", err)
				}
				return apiKey.ID
			},
			wantPrefix: keygen.PrefixUser,
		},
		{
			name: "rotate team_key",
			setupKey: func(t *testing.T, database *db.DB, org *db.Org, user *db.User, team *db.Team, callerID string) string {
				t.Helper()
				plaintext, err := keygen.Generate(keygen.KeyTypeTeam)
				if err != nil {
					t.Fatalf("generate team key: %v", err)
				}
				apiKey, err := database.CreateAPIKey(context.Background(), db.CreateAPIKeyParams{
					KeyHash:   keygen.Hash(plaintext, testHMACSecret),
					KeyHint:   keygen.Hint(plaintext),
					KeyType:   keygen.KeyTypeTeam,
					Name:      "variant-team-key",
					OrgID:     org.ID,
					TeamID:    &team.ID,
					CreatedBy: callerID,
				})
				if err != nil {
					t.Fatalf("CreateAPIKey team: %v", err)
				}
				return apiKey.ID
			},
			wantPrefix: "vl_tk_",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dsn := fmt.Sprintf("file:TestRotateAPIKey_Variant_%s?mode=memory&cache=private",
				strings.ReplaceAll(tc.name, " ", "_"))
			app, database, keyCache := setupTestApp(t, dsn)

			org := mustCreateOrg(t, database, "O", "rotate-var-org-"+strings.ReplaceAll(tc.name, " ", "-"))
			user := mustCreateUser(t, database, "rotate-var-"+strings.ReplaceAll(tc.name, " ", "")+"@example.com", "V")
			team := mustCreateTeam(t, database, org.ID, "T", "rotate-var-team-"+strings.ReplaceAll(tc.name, " ", "-"))
			mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
			callerKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

			keyID := tc.setupKey(t, database, org, user, team, user.ID)

			req := httptest.NewRequest("POST", rotateKeyURL(org.ID, keyID), nil)
			req.Header.Set("Authorization", "Bearer "+callerKey)

			resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != fiber.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				t.Errorf("status = %d, want 200; body: %s", resp.StatusCode, b)
				return
			}

			var got map[string]any
			decodeBody(t, resp.Body, &got)

			newKey, _ := got["new_key"].(map[string]any)
			if newKey == nil {
				t.Fatalf("new_key missing")
			}
			newPlaintext, _ := newKey["key"].(string)
			if !strings.HasPrefix(newPlaintext, tc.wantPrefix) {
				t.Errorf("new_key.key = %q, want prefix %q", newPlaintext, tc.wantPrefix)
			}
		})
	}
}

// TestRotateAPIKey_TeamBoundKeyOfNonMemberIsRefused verifies that a legacy
// team-bound user key whose owner is not a team member cannot be rotated: the
// request fails with 409, the old key is unchanged and no new key row exists.
// A team-bound key of a member still rotates normally.
func TestRotateAPIKey_TeamBoundKeyOfNonMemberIsRefused(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestRotateAPIKey_NonMemberTeamKey?mode=memory&cache=private")
	ctx := context.Background()

	org := mustCreateOrg(t, database, "O", "rot-nm-org")
	team := mustCreateTeam(t, database, org.ID, "T", "rot-nm-team")
	adminUser := mustCreateUser(t, database, "rot-nm-admin@example.com", "Admin")
	outsider := mustCreateUser(t, database, "rot-nm-out@example.com", "Out")
	member := mustCreateUser(t, database, "rot-nm-member@example.com", "Member")
	adminKey := mustCreateOrgAdminCallerKey(t, database, keyCache, org.ID, adminUser.ID)
	mustCreateMembership(t, database, org.ID, outsider.ID, auth.RoleMember)
	mustCreateMembership(t, database, org.ID, member.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, team.ID, member.ID, auth.RoleMember)

	legacy := mustCreateAPIKeyDirect(t, database, org.ID, &team.ID, &outsider.ID, outsider.ID, 0)
	ok := mustCreateAPIKeyDirect(t, database, org.ID, &team.ID, &member.ID, member.ID, 0)

	count := func() int {
		keys, err := database.ListAPIKeys(ctx, org.ID, "", nil, "", 100, true)
		if err != nil {
			t.Fatalf("ListAPIKeys: %v", err)
		}
		return len(keys)
	}
	before := count()

	status, body := doJSONBody(t, app, "POST", rotateKeyURL(org.ID, legacy.ID), adminKey, nil)
	if status != http.StatusConflict {
		t.Fatalf("rotate legacy key status = %d, want 409; body: %s", status, body)
	}
	if after := count(); after != before {
		t.Errorf("key rows = %d after refused rotate, want %d", after, before)
	}
	stored, err := database.GetAPIKey(ctx, legacy.ID)
	if err != nil {
		t.Fatalf("GetAPIKey: %v", err)
	}
	if stored.ExpiresAt != nil || stored.DeletedAt != nil {
		t.Errorf("old key changed by refused rotate: %+v", stored)
	}

	if status, body := doJSONBody(t, app, "POST", rotateKeyURL(org.ID, ok.ID), adminKey, nil); status != http.StatusOK && status != http.StatusCreated {
		t.Errorf("rotate member key status = %d, want 2xx; body: %s", status, body)
	}

	if _, err := database.DeleteTeam(ctx, team.ID); err != nil {
		t.Fatalf("DeleteTeam: %v", err)
	}
	other := mustCreateAPIKeyDirect(t, database, org.ID, &team.ID, &member.ID, member.ID, 0)
	if status, _ := doJSONBody(t, app, "POST", rotateKeyURL(org.ID, other.ID), adminKey, nil); status != http.StatusConflict {
		t.Errorf("rotate key of deleted team status = %d, want 409", status)
	}
}
