package admin_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

type dropParamsEnv struct {
	app *fiber.App
	reg *proxy.Registry
	key string
	t   *testing.T
	db  *db.DB
	// reloads counts ReloadModels invocations.
	reloads *atomic.Int32
	// access is the handler's model access cache.
	access *proxy.ModelAccessCache
	// keys is the key cache the app authenticates against.
	keys *cache.Cache[string, auth.KeyInfo]
}

func newDropParamsEnv(t *testing.T) *dropParamsEnv {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             fmt.Sprintf("file:dropparams_%d?mode=memory&cache=private", time.Now().UnixNano()),
		MaxOpenConns:    1,
		MaxIdleConns:    1,
		ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	reg, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	keyCache := cache.New[string, auth.KeyInfo]()
	h := &admin.Handler{
		Resolver:      noLookupResolver{},
		DB:            database,
		HMACSecret:    testHMACSecret,
		EncryptionKey: testEncryptionKey,
		Registry:      reg,
		KeyCache:      keyCache,
		License:       license.NewHolder(license.Verify("", true)),
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	access := proxy.NewModelAccessCache()
	access.SetPatternResolver(reg.IsPatternEntry)
	h.AccessCache = access
	reloads := &atomic.Int32{}
	h.ReloadModels = func(ctx context.Context) error {
		reloads.Add(1)
		return proxy.LoadDBModels(ctx, database, testEncryptionKey, reg, h.Log, false)
	}
	app := fiber.New()
	admin.RegisterRoutes(app, h, keyCache, testHMACSecret, nil)
	return &dropParamsEnv{app: app, reg: reg, key: addTestKey(t, keyCache, auth.RoleSystemAdmin, ""), t: t, db: database, reloads: reloads, access: access, keys: keyCache}
}

func (e *dropParamsEnv) call(method, url, body string) (int, map[string]any) {
	e.t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.key)
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		e.t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	var got map[string]any
	if resp.StatusCode < 300 {
		decodeBody(e.t, resp.Body, &got)
	}
	return resp.StatusCode, got
}

func dropParamsOf(t *testing.T, resp map[string]any) []string {
	t.Helper()
	raw, ok := resp["drop_params"]
	if !ok {
		t.Fatalf("response missing drop_params: %v", resp)
	}
	arr, ok := raw.([]any)
	if !ok {
		t.Fatalf("drop_params = %#v, want JSON array", raw)
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		out = append(out, v.(string))
	}
	return out
}

func (e *dropParamsEnv) registryDrop(name string) []string {
	e.t.Helper()
	m, err := e.reg.Resolve(name)
	if err != nil {
		e.t.Fatalf("registry resolve %q: %v", name, err)
	}
	return m.DropParams
}

func TestModelDropParams_Create(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		extra      string
		wantStatus int
		want       []string
	}{
		{name: "sorted and deduped", extra: `,"drop_params":["top_p"," Temperature ","temperature","seed"]`, wantStatus: 201, want: []string{"seed", "temperature", "top_p"}},
		{name: "omitted yields empty array", extra: ``, wantStatus: 201, want: []string{}},
		{name: "explicit empty", extra: `,"drop_params":[]`, wantStatus: 201, want: []string{}},
		{name: "null yields empty array", extra: `,"drop_params":null`, wantStatus: 201, want: []string{}},
		{name: "unknown name rejected", extra: `,"drop_params":["temperature","messages"]`, wantStatus: 400},
		{name: "empty name rejected", extra: `,"drop_params":[""]`, wantStatus: 400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newDropParamsEnv(t)
			status, got := e.call("POST", modelURL(), `{"name":"dp","provider":"openai","base_url":"https://api.openai.com/v1"`+tc.extra+`}`)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", status, tc.wantStatus)
			}
			if tc.wantStatus != 201 {
				if _, err := e.reg.Resolve("dp"); err == nil {
					t.Error("rejected model was registered")
				}
				return
			}
			if g := dropParamsOf(t, got); !slices.Equal(g, tc.want) {
				t.Errorf("response drop_params = %v, want %v", g, tc.want)
			}
			if g := e.registryDrop("dp"); !slices.Equal(g, tc.want) && (len(g) != 0 || len(tc.want) != 0) {
				t.Errorf("registry DropParams = %v, want %v", g, tc.want)
			}
			// GET returns the same.
			status, fetched := e.call("GET", modelItemURL(got["id"].(string)), "")
			if status != 200 {
				t.Fatalf("GET status = %d", status)
			}
			if g := dropParamsOf(t, fetched); !slices.Equal(g, tc.want) {
				t.Errorf("GET drop_params = %v, want %v", g, tc.want)
			}
		})
	}
}

func TestModelDropParams_Update(t *testing.T) {
	t.Parallel()

	e := newDropParamsEnv(t)
	status, created := e.call("POST", modelURL(), `{"name":"upd","provider":"openai","base_url":"https://api.openai.com/v1","drop_params":["temperature","top_p"]}`)
	if status != 201 {
		t.Fatalf("create status = %d", status)
	}
	url := modelItemURL(created["id"].(string))

	steps := []struct {
		name       string
		body       string
		wantStatus int
		want       []string
	}{
		{name: "field absent leaves value", body: `{"max_context_tokens":4096}`, wantStatus: 200, want: []string{"temperature", "top_p"}},
		{name: "invalid name rejected and value kept", body: `{"drop_params":["bogus"]}`, wantStatus: 400},
		{name: "replace normalizes", body: `{"drop_params":["TOP_K","seed","seed"]}`, wantStatus: 200, want: []string{"seed", "top_k"}},
		{name: "null leaves value", body: `{"drop_params":null}`, wantStatus: 200, want: []string{"seed", "top_k"}},
		{name: "empty list clears", body: `{"drop_params":[]}`, wantStatus: 200, want: []string{}},
		{name: "absent after clear stays empty", body: `{"max_context_tokens":8192}`, wantStatus: 200, want: []string{}},
	}
	current := []string{"temperature", "top_p"}
	for _, s := range steps {
		status, got := e.call("PATCH", url, s.body)
		if status != s.wantStatus {
			t.Fatalf("%s: status = %d, want %d", s.name, status, s.wantStatus)
		}
		if s.wantStatus == 200 {
			if g := dropParamsOf(t, got); !slices.Equal(g, s.want) {
				t.Errorf("%s: response drop_params = %v, want %v", s.name, g, s.want)
			}
			current = s.want
		}
		if g := e.registryDrop("upd"); !slices.Equal(g, current) && (len(g) != 0 || len(current) != 0) {
			t.Errorf("%s: registry DropParams = %v, want %v", s.name, g, current)
		}
	}
}

// TestModelUpdate_KeepsDeploymentsInRegistry guards the live registry entry
// built after an update: strategy, retries and deployments (with decrypted
// keys) must survive a PATCH of an unrelated field, as they do on startup load.
func TestModelUpdate_KeepsDeploymentsInRegistry(t *testing.T) {
	t.Parallel()

	e := newDropParamsEnv(t)
	status, created := e.call("POST", modelURL(), `{"name":"lb","provider":"openai","base_url":"https://api.openai.com/v1","strategy":"round-robin","max_retries":2}`)
	if status != 201 {
		t.Fatalf("create status = %d", status)
	}
	id := created["id"].(string)
	depURL := modelItemURL(id) + "/deployments"
	for _, name := range []string{"a", "b"} {
		body := fmt.Sprintf(`{"name":%q,"provider":"openai","base_url":"https://%s.example.com/v1","api_key":"dep-key-%s","weight":1}`, name, name, name)
		if status, _ := e.call("POST", depURL, body); status != 201 {
			t.Fatalf("create deployment %s status = %d", name, status)
		}
	}

	check := func(step string) {
		t.Helper()
		m, err := e.reg.Resolve("lb")
		if err != nil {
			t.Fatalf("%s: resolve: %v", step, err)
		}
		if m.Strategy != "round-robin" || m.MaxRetries != 2 {
			t.Errorf("%s: strategy/max_retries = %q/%d, want round-robin/2", step, m.Strategy, m.MaxRetries)
		}
		if len(m.Deployments) != 2 {
			t.Fatalf("%s: deployments = %d, want 2", step, len(m.Deployments))
		}
		for _, d := range m.Deployments {
			if d.APIKey != "dep-key-"+d.Name {
				t.Errorf("%s: deployment %s api key = %q, want decrypted key", step, d.Name, d.APIKey)
			}
		}
	}
	check("after deployments created")

	if status, _ := e.call("PATCH", modelItemURL(id), `{"drop_params":["temperature"]}`); status != 200 {
		t.Fatalf("patch status = %d", status)
	}
	check("after drop_params patch")
	if got := e.registryDrop("lb"); !slices.Equal(got, []string{"temperature"}) {
		t.Errorf("registry DropParams = %v", got)
	}

	if status, _ := e.call("PATCH", modelItemURL(id), `{"timeout":"45s"}`); status != 200 {
		t.Fatalf("patch status = %d", status)
	}
	check("after timeout patch")
}

// breakDeploymentLookup makes ListActiveDeployments fail while the models table
// keeps working, simulating a transient deployment query error.
func (e *dropParamsEnv) breakDeploymentLookup() {
	e.t.Helper()
	if _, err := e.db.SQL().Exec("DROP TABLE model_deployments"); err != nil {
		e.t.Fatalf("drop deployments: %v", err)
	}
}

func (e *dropParamsEnv) lbModelWithDeployment(name string) string {
	e.t.Helper()
	status, created := e.call("POST", modelURL(), fmt.Sprintf(`{"name":%q,"provider":"openai","base_url":"https://api.openai.com/v1","strategy":"round-robin"}`, name))
	if status != 201 {
		e.t.Fatalf("create status = %d", status)
	}
	id := created["id"].(string)
	if status, _ := e.call("POST", modelItemURL(id)+"/deployments", `{"name":"d1","provider":"openai","base_url":"https://d1.example.com/v1","api_key":"k","weight":1}`); status != 201 {
		e.t.Fatalf("create deployment status = %d", status)
	}
	return id
}

func TestModelUpdate_BuildFailureKeepsOldEntryAndReloads(t *testing.T) {
	t.Parallel()

	e := newDropParamsEnv(t)
	id := e.lbModelWithDeployment("keep")
	e.breakDeploymentLookup()
	before := e.reloads.Load()

	if status, _ := e.call("PATCH", modelItemURL(id), `{"timeout":"45s"}`); status != 200 {
		t.Fatalf("patch status = %d, want committed record returned", status)
	}
	m, err := e.reg.Resolve("keep")
	if err != nil {
		t.Fatalf("old entry lost: %v", err)
	}
	if len(m.Deployments) != 1 || m.Strategy != "round-robin" {
		t.Errorf("old entry changed: strategy %q deployments %d", m.Strategy, len(m.Deployments))
	}
	if e.reloads.Load() <= before {
		t.Error("registry reload was not triggered")
	}
}

func TestModelUpdate_RenameBuildFailureKeepsOldName(t *testing.T) {
	t.Parallel()

	e := newDropParamsEnv(t)
	id := e.lbModelWithDeployment("old-name")
	e.breakDeploymentLookup()
	before := e.reloads.Load()

	if status, _ := e.call("PATCH", modelItemURL(id), `{"name":"new-name"}`); status != 200 {
		t.Fatalf("patch status = %d", status)
	}
	if _, err := e.reg.Resolve("old-name"); err != nil {
		t.Errorf("old entry removed before new one was built: %v", err)
	}
	if _, err := e.reg.Resolve("new-name"); err == nil {
		t.Error("new entry exists although it could not be built")
	}
	if e.reloads.Load() <= before {
		t.Error("registry reload was not triggered")
	}
}

func TestModelUpdate_RenameSwapsEntry(t *testing.T) {
	t.Parallel()

	e := newDropParamsEnv(t)
	id := e.lbModelWithDeployment("before")

	if status, _ := e.call("PATCH", modelItemURL(id), `{"name":"after"}`); status != 200 {
		t.Fatalf("patch status = %d", status)
	}
	if _, err := e.reg.Resolve("before"); err == nil {
		t.Error("old name still resolves")
	}
	m, err := e.reg.Resolve("after")
	if err != nil {
		t.Fatalf("new name missing: %v", err)
	}
	if len(m.Deployments) != 1 {
		t.Errorf("deployments = %d, want 1", len(m.Deployments))
	}
}

func TestModelActivate_BuildFailureLeavesModelInactive(t *testing.T) {
	t.Parallel()

	e := newDropParamsEnv(t)
	id := e.lbModelWithDeployment("act")
	if status, _ := e.call("PATCH", modelItemURL(id)+"/deactivate", ""); status != 200 && status != 204 {
		t.Fatalf("deactivate status = %d", status)
	}
	e.breakDeploymentLookup()

	if status, _ := e.call("PATCH", modelItemURL(id)+"/activate", ""); status != 500 {
		t.Fatalf("activate status = %d, want 500", status)
	}
	m, err := e.db.GetModel(context.Background(), id)
	if err != nil {
		t.Fatalf("GetModel: %v", err)
	}
	if m.IsActive {
		t.Error("model was activated although the registry entry could not be built")
	}
}
