package userauth_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestTokens_RefreshRecovers(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("recovery", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	past := db.FormatTimestamp(time.Now().Add(-time.Minute))
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", past); err != nil {
		t.Fatal(err)
	}
	logs := &recoverytest.Logs{}
	config := userauth.Config{DB: e.db, EncryptionKey: e.key, PublicURL: publicURL, Resolver: publicResolver{}, Log: logs.Logger()}
	config.HTTPClient = &http.Client{Transport: recoverytest.Transport{}}
	e.svc = userauth.NewService(config)

	// The second call finds the refresh lease of the first one released.
	for range 2 {
		if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv)); err == nil {
			t.Fatal("AccessToken: want an error")
		}
	}
	logs.Wait(t, "mcp.oauth_refresh", 2)
}
