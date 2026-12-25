package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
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
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// destEnv is an admin app whose request body decoder runs a hook. The update
// handlers decode the body between reading the row and writing it, so a hook
// that writes to the database stands for a concurrent update.
type destEnv struct {
	app     *fiber.App
	handler *admin.Handler
	db      *db.DB
	token   string
	during  atomic.Pointer[func()]
}

func newDestEnv(t *testing.T) *destEnv {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=private",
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
	registry, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("proxy.NewRegistry: %v", err)
	}
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver:      noLookupResolver{},
		DB:            database,
		HMACSecret:    testHMACSecret,
		EncryptionKey: testEncryptionKey,
		Registry:      registry,
		KeyCache:      keyCache,
		License:       license.NewHolder(license.Verify("", true)),
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	env := &destEnv{db: database, handler: handler}
	env.app = fiber.New(fiber.Config{JSONDecoder: func(data []byte, v any) error {
		if hook := env.during.Swap(nil); hook != nil {
			(*hook)()
		}
		return json.Unmarshal(data, v)
	}})
	admin.RegisterRoutes(env.app, handler, keyCache, testHMACSecret, nil)
	env.token = addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	return env
}

// destRow is the stored state a test case starts from.
type destRow struct {
	provider, baseURL, region, auth, key string
}

// destTarget is a model or a deployment under test.
type destTarget struct {
	name string
	// create stores a row and returns its PATCH URL and a reader for it.
	create func(t *testing.T, env *destEnv, name string, row destRow) (url string, read func() any)
	// write is a concurrent update of the same row.
	write func(t *testing.T, env *destEnv, url string, providerName, baseURL *string, key string)
}

func sealKey(t *testing.T, key string, aad string) *string {
	t.Helper()
	enc, err := crypto.EncryptString(key, testEncryptionKey, []byte(aad))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	return &enc
}

func lastSegment(url string) string { return url[strings.LastIndex(url, "/")+1:] }

var destTargets = []destTarget{
	{
		name: "model",
		create: func(t *testing.T, env *destEnv, name string, row destRow) (string, func() any) {
			t.Helper()
			ctx := context.Background()
			m, err := env.db.CreateModel(ctx, db.CreateModelParams{
				Name: name, Provider: row.provider, BaseURL: row.baseURL, Region: row.region,
				BedrockAuth: row.auth, BedrockModelID: "amazon.nova-lite-v1:0",
				AzureDeployment: "dep-a", GCPProject: "project-a", GCPLocation: "us-central1", Source: "api",
			})
			if err != nil {
				t.Fatalf("CreateModel: %v", err)
			}
			if row.key != "" {
				if _, err := env.db.UpdateModel(ctx, m.ID, db.UpdateModelParams{
					APIKeyEncrypted: sealKey(t, row.key, "model:"+m.ID),
				}); err != nil {
					t.Fatalf("store key: %v", err)
				}
			}
			return modelItemURL(m.ID), func() any {
				got, err := env.db.GetModel(ctx, m.ID)
				if err != nil {
					t.Fatalf("GetModel: %v", err)
				}
				return *got
			}
		},
		write: func(t *testing.T, env *destEnv, url string, providerName, baseURL *string, key string) {
			id := lastSegment(url)
			params := db.UpdateModelParams{Provider: providerName, BaseURL: baseURL}
			if key != "" {
				params.APIKeyEncrypted = sealKey(t, key, "model:"+id)
			}
			if _, err := env.db.UpdateModel(context.Background(), id, params); err != nil {
				t.Errorf("concurrent UpdateModel: %v", err)
			}
		},
	},
	{
		name: "deployment",
		create: func(t *testing.T, env *destEnv, name string, row destRow) (string, func() any) {
			t.Helper()
			ctx := context.Background()
			m, err := env.db.CreateModel(ctx, db.CreateModelParams{Name: name, Strategy: ptr("round-robin"), Source: "api"})
			if err != nil {
				t.Fatalf("CreateModel: %v", err)
			}
			d, err := env.db.CreateDeployment(ctx, db.CreateDeploymentParams{
				ModelID: m.ID, Name: name, Provider: row.provider, BaseURL: row.baseURL, Region: row.region,
				BedrockAuth: row.auth, BedrockModelID: "amazon.nova-lite-v1:0",
				AzureDeployment: "dep-a", GCPProject: "project-a", GCPLocation: "us-central1",
			})
			if err != nil {
				t.Fatalf("CreateDeployment: %v", err)
			}
			if row.key != "" {
				if _, err := env.db.UpdateDeployment(ctx, d.ID, db.UpdateDeploymentParams{
					APIKeyEncrypted: sealKey(t, row.key, "deployment:"+d.ID),
				}); err != nil {
					t.Fatalf("store key: %v", err)
				}
			}
			return deploymentItemURL(m.ID, d.ID), func() any {
				got, err := env.db.GetDeployment(ctx, d.ID)
				if err != nil {
					t.Fatalf("GetDeployment: %v", err)
				}
				return *got
			}
		},
		write: func(t *testing.T, env *destEnv, url string, providerName, baseURL *string, key string) {
			id := lastSegment(url)
			params := db.UpdateDeploymentParams{Provider: providerName, BaseURL: baseURL}
			if key != "" {
				params.APIKeyEncrypted = sealKey(t, key, "deployment:"+id)
			}
			if _, err := env.db.UpdateDeployment(context.Background(), id, params); err != nil {
				t.Errorf("concurrent UpdateDeployment: %v", err)
			}
		},
	},
}

// storedState returns the destination columns and the decrypted key of a row
// read by a destTarget.
func storedState(t *testing.T, row any) destRow {
	t.Helper()
	var out destRow
	var enc *string
	var aad string
	switch r := row.(type) {
	case db.Model:
		out, enc, aad = destRow{provider: r.Provider, baseURL: r.BaseURL, region: r.Region}, r.APIKeyEncrypted, "model:"+r.ID
	case db.Deployment:
		out, enc, aad = destRow{provider: r.Provider, baseURL: r.BaseURL, region: r.Region}, r.APIKeyEncrypted, "deployment:"+r.ID
	default:
		t.Fatalf("unexpected row type %T", row)
	}
	if enc != nil {
		key, err := crypto.DecryptString(*enc, testEncryptionKey, []byte(aad))
		if err != nil {
			t.Fatalf("decrypt: %v", err)
		}
		out.key = key
	}
	return out
}

const (
	outcomeRefused = "refused"
	outcomeKept    = "kept"
	outcomeNewKey  = "new key"
	outcomeRemoved = "removed"
	outcomeNoKey   = "no key"
)

func TestUpdate_UpstreamKeyDestination(t *testing.T) {
	t.Parallel()

	const (
		base   = "https://api.example.com/v1"
		other  = "https://other.example.com/v1"
		region = "eu-central-1"
	)
	openai := destRow{provider: "openai", baseURL: base, key: "old"}
	noKey := destRow{provider: "openai", baseURL: base}
	bedrock := destRow{provider: "bedrock", region: region, auth: "api_key", key: "old"}
	bedrockURL := destRow{provider: "bedrock", baseURL: "https://proxy.example.com", region: region, auth: "api_key", key: "old"}
	bedrockIAM := destRow{provider: "bedrock", region: region, auth: "iam"}
	azure := destRow{provider: "azure", baseURL: "https://res.openai.azure.com", key: "old"}
	vertex := destRow{provider: "vertex", baseURL: "https://us-central1-aiplatform.googleapis.com", key: "old"}

	url := func(u string) map[string]any { return map[string]any{"base_url": u} }

	tests := []struct {
		name  string
		row   destRow
		patch map[string]any
		want  string
	}{
		{"provider", openai, map[string]any{"provider": "vllm"}, outcomeRefused},
		{"scheme", openai, url("http://api.example.com/v1"), outcomeRefused},
		{"host", openai, url(other), outcomeRefused},
		{"port", openai, url("https://api.example.com:8443/v1"), outcomeRefused},
		{"userinfo in front of another host", openai, url("https://api.example.com@other.example.com/v1"), outcomeRefused},
		{"default port", openai, url("https://api.example.com:443/v1"), outcomeKept},
		{"host case", openai, url("https://API.example.COM/v1"), outcomeKept},
		{"path only", openai, url("https://api.example.com/v2"), outcomeRefused},
		{"path with new key", openai, map[string]any{"base_url": base + "/x", "api_key": "new"}, outcomeNewKey},
		{"path with empty key", openai, map[string]any{"base_url": base + "/x", "api_key": ""}, outcomeRemoved},
		{"trailing slash", openai, url(base + "/"), outcomeKept},
		{"same values", openai, map[string]any{"base_url": base, "provider": "openai"}, outcomeKept},
		{"null api_key counts as absent", openai, map[string]any{"base_url": other, "api_key": nil}, outcomeRefused},
		{"new destination with new key", openai, map[string]any{"base_url": other, "api_key": "new"}, outcomeNewKey},
		{"new provider with new key", openai, map[string]any{"provider": "vllm", "api_key": "new"}, outcomeNewKey},
		{"new destination with empty key", openai, map[string]any{"base_url": other, "api_key": ""}, outcomeRemoved},
		{"empty key alone", openai, map[string]any{"api_key": ""}, outcomeRemoved},
		{"key alone", openai, map[string]any{"api_key": "new"}, outcomeNewKey},
		{"no key stored", noKey, url(other), outcomeNoKey},
		{"no key stored, provider", noKey, map[string]any{"provider": "vllm"}, outcomeNoKey},
		{"no key stored, key supplied", noKey, map[string]any{"base_url": other, "api_key": "new"}, outcomeNewKey},

		{"bedrock region", bedrock, map[string]any{"region": "us-east-1"}, outcomeRefused},
		{"bedrock region with new key", bedrock, map[string]any{"region": "us-east-1", "api_key": "new"}, outcomeNewKey},
		{"bedrock base url added", bedrock, url("https://proxy.example.com"), outcomeRefused},
		{"bedrock regional default spelled out", bedrock, url("https://bedrock-runtime.eu-central-1.amazonaws.com"), outcomeKept},
		{"bedrock model id", bedrock, map[string]any{"bedrock_model_id": "amazon.nova-pro-v1:0"}, outcomeKept},
		{"bedrock with base url, region", bedrockURL, map[string]any{"region": "us-east-1"}, outcomeKept},
		{"bedrock base url removed", bedrockURL, url(""), outcomeRefused},
		{"bedrock iam region", bedrockIAM, map[string]any{"region": "us-east-1"}, outcomeNoKey},
		{"bedrock api_key to iam in another region", bedrock,
			map[string]any{"region": "us-east-1", "bedrock_auth": "iam", "api_key": ""}, outcomeRemoved},
		{"bedrock to another provider", bedrock,
			map[string]any{"provider": "openai", "base_url": base}, outcomeRefused},
		{"another provider to bedrock", openai,
			map[string]any{"provider": "bedrock", "base_url": "", "region": region}, outcomeRefused},

		{"azure base url", azure, url("https://other.openai.azure.com"), outcomeRefused},
		{"azure deployment and version", azure,
			map[string]any{"azure_deployment": "dep-b", "azure_api_version": "2025-01-01"}, outcomeKept},
		{"vertex base url", vertex, url("https://europe-west4-aiplatform.googleapis.com"), outcomeRefused},
		{"vertex project and location", vertex,
			map[string]any{"gcp_project": "project-b", "gcp_location": "europe-west4"}, outcomeKept},
		{"gemini host", destRow{provider: "gemini", baseURL: base, key: "old"}, url(other), outcomeRefused},
		{"anthropic host", destRow{provider: "anthropic", baseURL: base, key: "old"}, url(other), outcomeRefused},
		{"ollama port", destRow{provider: "ollama", baseURL: "http://localhost:11434/v1", key: "old"},
			url("http://localhost:11435/v1"), outcomeRefused},
		{"custom host", destRow{provider: "custom", baseURL: base, key: "old"}, url(other), outcomeRefused},
	}

	for _, target := range destTargets {
		t.Run(target.name, func(t *testing.T) {
			t.Parallel()
			env := newDestEnv(t)
			for i, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					itemURL, read := target.create(t, env, "dest-"+string(rune('a'+i%26))+string(rune('a'+i/26)), tc.row)
					before := read()

					patch := map[string]any{}
					for k, v := range tc.patch {
						patch[k] = v
					}
					if tc.want == outcomeRefused {
						// An unrelated field of a refused request must not be written either.
						patch["name"] = "renamed-by-refused-request"
					}
					status, body := doJSONBody(t, env.app, "PATCH", itemURL, env.token, patch)

					if tc.want == outcomeRefused {
						if status != fiber.StatusBadRequest || !strings.Contains(string(body), `"api_key_required"`) {
							t.Fatalf("status = %d, body = %s, want 400 api_key_required", status, body)
						}
						if after := read(); !reflect.DeepEqual(before, after) {
							t.Errorf("row changed by a refused request:\nbefore %+v\nafter  %+v", before, after)
						}
						return
					}
					if status != fiber.StatusOK {
						t.Fatalf("status = %d, want 200; body: %s", status, body)
					}
					got := storedState(t, read())
					wantKey := map[string]string{
						outcomeKept: "old", outcomeNewKey: "new", outcomeRemoved: "", outcomeNoKey: "",
					}[tc.want]
					if got.key != wantKey {
						t.Errorf("stored key = %q, want %q", got.key, wantKey)
					}
				})
			}
		})
	}
}

// TestUpdate_UpstreamKeyDestinationConcurrent applies a second update after the
// handler has read the row and before it writes.
func TestUpdate_UpstreamKeyDestinationConcurrent(t *testing.T) {
	t.Parallel()

	const (
		first  = "https://first.example.com"
		second = "https://second.example.com"
	)
	tests := []struct {
		name string
		key  string // stored before the request
		// the concurrent update
		otherProvider, otherURL *string
		otherKey                string
		patch                   map[string]any
		want                    destRow
	}{
		{
			name:     "path moves while the old url is sent again",
			key:      "old",
			otherURL: ptr(first + "/theirs"), otherKey: "theirs",
			patch: map[string]any{"base_url": first},
			want:  destRow{provider: "openai", baseURL: first + "/theirs", key: "theirs"},
		},
		{
			name:     "two path changes",
			key:      "old",
			otherURL: ptr(first + "/theirs"), otherKey: "theirs",
			patch: map[string]any{"base_url": first + "/mine", "api_key": "mine"},
			want:  destRow{provider: "openai", baseURL: first + "/theirs", key: "theirs"},
		},
		{
			name:     "key stored while the url moves",
			otherKey: "theirs",
			patch:    map[string]any{"base_url": second},
			want:     destRow{provider: "openai", baseURL: first, key: "theirs"},
		},
		{
			name:     "url moves while the key is stored",
			key:      "old",
			otherURL: ptr(second), otherKey: "theirs",
			patch: map[string]any{"api_key": "mine"},
			want:  destRow{provider: "openai", baseURL: second, key: "theirs"},
		},
		{
			name:     "url moves while the old url is sent again",
			key:      "old",
			otherURL: ptr(second), otherKey: "theirs",
			patch: map[string]any{"base_url": first},
			want:  destRow{provider: "openai", baseURL: second, key: "theirs"},
		},
		{
			name:          "provider changes while url and key are stored",
			key:           "old",
			otherProvider: ptr("vllm"), otherKey: "theirs",
			patch: map[string]any{"base_url": second, "api_key": "mine"},
			want:  destRow{provider: "vllm", baseURL: first, key: "theirs"},
		},
	}

	for _, target := range destTargets {
		t.Run(target.name, func(t *testing.T) {
			t.Parallel()
			env := newDestEnv(t)
			for i, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					itemURL, read := target.create(t, env, "race-"+string(rune('a'+i)),
						destRow{provider: "openai", baseURL: first, key: tc.key})
					hook := func() { target.write(t, env, itemURL, tc.otherProvider, tc.otherURL, tc.otherKey) }
					env.during.Store(&hook)

					status, body := doJSONBody(t, env.app, "PATCH", itemURL, env.token, tc.patch)

					if status != fiber.StatusConflict || !strings.Contains(string(body), "server destination changed, retry") {
						t.Errorf("status = %d, body = %s, want 409 server destination changed", status, body)
					}
					if got := storedState(t, read()); got != tc.want {
						t.Errorf("stored = %+v, want %+v", got, tc.want)
					}
				})
			}
		})
	}
}

// TestUpdateModel_UpstreamKeyAcrossModes checks that switching between a single
// endpoint and deployments does not move a stored model key.
func TestUpdateModel_UpstreamKeyAcrossModes(t *testing.T) {
	t.Parallel()

	const base, other = "https://api.example.com", "https://other.example.com"
	env := newDestEnv(t)
	itemURL, read := destTargets[0].create(t, env, "modes", destRow{provider: "openai", baseURL: base, key: "old"})

	steps := []struct {
		name  string
		patch map[string]any
		want  int
	}{
		{"to deployments with another url", map[string]any{"strategy": "round-robin", "base_url": other}, fiber.StatusBadRequest},
		{"to deployments", map[string]any{"strategy": "round-robin"}, fiber.StatusOK},
		{"url while load balanced", map[string]any{"base_url": other}, fiber.StatusBadRequest},
		{"provider cleared while load balanced", map[string]any{"provider": ""}, fiber.StatusBadRequest},
		{"back to single with another url", map[string]any{"strategy": "", "base_url": other}, fiber.StatusBadRequest},
		{"back to single", map[string]any{"strategy": ""}, fiber.StatusOK},
	}
	for _, step := range steps {
		status, body := doJSONBody(t, env.app, "PATCH", itemURL, env.token, step.patch)
		if status != step.want {
			t.Fatalf("%s: status = %d, want %d; body: %s", step.name, status, step.want, body)
		}
		want := destRow{provider: "openai", baseURL: base, key: "old"}
		if got := storedState(t, read()); got != want {
			t.Fatalf("%s: stored = %+v, want %+v", step.name, got, want)
		}
	}
}

func ptr(s string) *string { return &s }
