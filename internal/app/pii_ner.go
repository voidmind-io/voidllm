package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/api/health"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// nerCacheInfo is the HKDF info string of the NER cache key. It is separate
// from the pseudonym secret, so neither secret can be derived from the other.
const nerCacheInfo = "voidllm-pii-ner-cache-v1"

// nerSocketDir returns the directory for the helper socket: the configured
// one; else a "voidllm-ner" directory in $XDG_RUNTIME_DIR when that is an
// absolute path of a directory owned by the current user with mode 0700; else
// a "ner" directory next to a SQLite database file; else a fresh directory
// with a random name below the system temp directory (never a predictable
// path another user could occupy first). A candidate whose socket path would
// be too long for a Unix socket is skipped, so a long runtime or data path
// never fails the startup.
func nerSocketDir(cfg config.PIINERConfig, db config.DatabaseConfig, getenv func(string) string) (string, error) {
	if cfg.SocketDir != "" {
		return cfg.SocketDir, nil
	}
	if xdg := getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(xdg) && ner.IsPrivateDir(xdg) {
		if dir := filepath.Join(xdg, "voidllm-ner"); ner.SocketDirFits(dir) {
			return dir, nil
		}
	}
	if base, ok := sqliteDir(db); ok {
		if dir := filepath.Join(base, "ner"); ner.SocketDirFits(dir) {
			return dir, nil
		}
	}
	dir, err := os.MkdirTemp("", "voidllm-ner-")
	if err != nil {
		return "", fmt.Errorf("create ner socket directory: %w", err)
	}
	return dir, nil
}

// sqliteDir returns the directory of the SQLite database file, or false when
// the database is not a file based SQLite one.
func sqliteDir(db config.DatabaseConfig) (string, bool) {
	if db.Driver != "sqlite" && db.Driver != "" {
		return "", false
	}
	dsn := strings.TrimPrefix(db.DSN, "file:")
	if i := strings.IndexByte(dsn, '?'); i >= 0 {
		dsn = dsn[:i]
	}
	if dsn == "" || dsn == ":memory:" {
		return "", false
	}
	abs, err := filepath.Abs(dsn)
	if err != nil {
		return "", false
	}
	return filepath.Dir(abs), true
}

// nerModelCacheDirEnv names the environment variable that sets the model
// cache directory when settings.pii.ner.model_cache_dir is empty. The -ner
// image sets it to /data/ner-models so the cache lives in the volume for any
// database.
const nerModelCacheDirEnv = "VOIDLLM_SETTINGS_PII_NER_MODEL_CACHE_DIR"

// nerModelCacheDir returns the directory for downloaded models: the
// configured one; else the one in VOIDLLM_SETTINGS_PII_NER_MODEL_CACHE_DIR;
// else a "ner-models" directory next to the SQLite database file; else a
// "voidllm/ner-models" directory in the user cache directory.
func nerModelCacheDir(cfg config.PIINERConfig, db config.DatabaseConfig) (string, error) {
	if cfg.ModelCacheDir != "" {
		return cfg.ModelCacheDir, nil
	}
	if dir := os.Getenv(nerModelCacheDirEnv); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("%s must be an absolute path", nerModelCacheDirEnv)
		}
		return dir, nil
	}
	if dir, ok := sqliteDir(db); ok {
		return filepath.Join(dir, "ner-models"), nil
	}
	return modelstore.DefaultCacheDir()
}

// piiNameModel identifies the configured name recognition model for the data
// protection report: a catalog model by id and pinned digest, a local model
// directory only as custom, never by its path.
func piiNameModel(cfg config.PIIConfig) admin.PIINameModel {
	if !cfg.NER.Enabled {
		return admin.PIINameModel{}
	}
	runs := admin.PIINameRunsProcessGroup
	if !cfg.NER.Managed() {
		runs = admin.PIINameRunsService
	}
	if cfg.NER.ModelDir != "" || cfg.NER.ModelSHA256 != "" {
		return admin.PIINameModel{Source: admin.PIINameModelCustom, RunsAs: runs}
	}
	m, err := modelstore.LookupModel(cfg.NER.Model)
	if err != nil {
		// Startup refuses an unknown id.
		return admin.PIINameModel{Source: admin.PIINameModelCatalog, RunsAs: runs}
	}
	return admin.PIINameModel{Source: admin.PIINameModelCatalog, ID: m.ID, Digest: m.Digest, RunsAs: runs}
}

// nerSetup holds what model detection needs in every mode.
type nerSetup struct {
	neverMask *pii.NeverMask
	lexicon   *pii.Lexicon
	cache     *ner.Cache
	options   ner.ServiceOptions
}

// newNERSetup builds the word lists, the cache and the options of the
// detection service. The caller owns the cache until a service holds it.
func newNERSetup(encKey []byte, n config.PIINERConfig) (nerSetup, error) {
	neverMask, err := pii.NewNeverMask(n.NeverMask)
	if err != nil {
		return nerSetup{}, err
	}
	lex, err := pii.NewCommonWordLexicon()
	if err != nil {
		return nerSetup{}, fmt.Errorf("load common word lists: %w", err)
	}
	var nerCache *ner.Cache
	if n.Cache.IsEnabled() {
		secret := make([]byte, 32)
		if _, err := io.ReadFull(hkdf.New(sha256.New, encKey, nil, []byte(nerCacheInfo)), secret); err != nil {
			return nerSetup{}, fmt.Errorf("derive ner cache secret: %w", err)
		}
		nerCache = ner.NewCache(secret, ner.CacheOptions{TTL: n.Cache.TTL, MaxEntries: n.Cache.MaxEntries})
		crypto.ZeroKey(secret)
	}
	return nerSetup{
		neverMask: neverMask,
		lexicon:   lex,
		cache:     nerCache,
		options:   ner.ServiceOptions{Timeout: n.Timeout, Cache: nerCache},
	}, nil
}

// attach adds the model detection of svc to engine.
func (s nerSetup) attach(engine *pii.Engine, svc *ner.Service, n config.PIINERConfig) {
	engine.WithModel(svc, pii.ModelOptions{
		Lexicon:            s.lexicon,
		CommonWordMinScore: n.CommonWordMinScore,
		NeverMask:          s.neverMask,
		DisableContextRule: !n.ContextRuleEnabled(),
	})
}

// nerEntitled returns the license check of a sidecar or remote helper. It
// reads the current license on every call, and a license reports no features
// once it expired, so neither an activation nor an expiry waits for a restart
// or a watcher.
func nerEntitled(holder *license.Holder) func() bool {
	return func() bool { return license.NERServiceEnabled(holder.Load()) }
}

// writableByOthers reports whether dir is an existing directory that its group
// or everyone can write to.
func writableByOthers(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir() && info.Mode().Perm()&0o022 != 0
}

// startRemotePIINER connects to a sidecar or remote NER helper and adds model
// detection to engine. It returns the service that stops the probing; the
// caller owns it. A helper that is unreachable, not ready or not licensed, and
// a missing license of VoidLLM, are no startup errors: requests that need
// detection are refused until both are in order. tune adjusts the connection
// options; tests use it to probe faster.
func startRemotePIINER(ctx context.Context, encKey []byte, cfg config.PIIConfig, holder *license.Holder, instanceID string, engine *pii.Engine, log *slog.Logger, tune ...func(*ner.RemoteOptions)) (*ner.Service, error) {
	n := cfg.NER
	modelSHA := n.ModelSHA256
	if modelSHA == "" {
		m, err := modelstore.LookupModel(n.Model)
		if err != nil {
			return nil, err
		}
		if err := m.CheckPublished(); err != nil {
			return nil, err
		}
		modelSHA = m.ModelSHA256
	}
	setup, err := newNERSetup(encKey, n)
	if err != nil {
		return nil, err
	}
	remote := ner.RemoteOptions{
		Socket:      n.Socket,
		URL:         n.URL,
		Token:       n.Token,
		CAFile:      n.CAFile,
		ModelSHA256: modelSHA,
		Labels:      n.Labels,
		MinScore:    n.MinScore,
		InstanceID:  instanceID,
		Entitled:    nerEntitled(holder),
	}
	for _, t := range tune {
		t(&remote)
	}
	svc, err := ner.NewRemoteService(remote, setup.options, log)
	if err != nil {
		if setup.cache != nil {
			setup.cache.Close()
		}
		return nil, err
	}
	setup.attach(engine, svc, n)
	if n.Mode == config.NERModeSidecar && writableByOthers(filepath.Dir(n.Socket)) {
		// No error: a volume shared by the containers of a pod is like this.
		log.LogAttrs(ctx, slog.LevelWarn,
			"pii ner socket directory is writable by other users; whoever listens on the socket receives the texts and the token")
	}
	model := slog.String("model", n.Model)
	if n.Model == "" {
		model = slog.String("model_sha256", modelSHA)
	}
	log.LogAttrs(ctx, slog.LevelInfo, "pii ner detection enabled (beta)",
		slog.String("mode", n.Mode),
		model,
		slog.Int("labels", len(n.Labels)),
		slog.Bool("cache", n.Cache.IsEnabled()),
		slog.Int("never_mask", len(n.NeverMask)),
		slog.Bool("context_rule", n.ContextRuleEnabled()),
	)
	return svc, nil
}

// startPIINER starts the managed NER helper and adds model detection to
// engine. It returns the service that stops the helper; the caller owns it.
// With a local model directory a helper that cannot start is a startup error:
// running without it would silently drop the model detection the operator
// asked for. With a catalog model the download and the helper start run in
// the background; until they are done the service is not ready and requests
// that need detection fail closed. A model without a pinned digest is a
// startup error.
func startPIINER(ctx context.Context, encKey []byte, cfg config.PIIConfig, dbCfg config.DatabaseConfig, engine *pii.Engine, log *slog.Logger) (*ner.Service, error) {
	n := cfg.NER
	socketDir, err := nerSocketDir(n, dbCfg, os.Getenv)
	if err != nil {
		return nil, err
	}
	setup, err := newNERSetup(encKey, n)
	if err != nil {
		return nil, err
	}
	var catalogModel modelstore.Model
	if n.ModelDir == "" {
		catalogModel, err = modelstore.LookupModel(n.Model)
		if err != nil {
			return nil, err
		}
		if err := catalogModel.CheckPublished(); err != nil {
			return nil, err
		}
		if _, err := exec.LookPath(n.Binary); err != nil {
			return nil, fmt.Errorf("find ner helper binary: %w", err)
		}
	}
	sup := ner.NewSupervisor(ner.SupervisorOptions{
		Binary:    n.Binary,
		ModelDir:  n.ModelDir,
		ModelFile: n.ModelFile,
		ModelKind: n.ModelKind,
		ORTDir:    n.ORTDir,
		Workers:   n.Workers,
		Threads:   n.Threads,
		Device:    n.Device,
		GPUID:     n.GPUID,
		SocketDir: socketDir,
		Labels:    n.Labels,
		MinScore:  n.MinScore,
	}, log)
	nerCache := setup.cache
	svcOpts := setup.options
	var svc *ner.Service
	modelKind := n.ModelKind
	if n.ModelDir == "" {
		cacheDir, err := nerModelCacheDir(n, dbCfg)
		if err != nil {
			if nerCache != nil {
				nerCache.Close()
			}
			return nil, err
		}
		modelKind = catalogModel.Kind
		resolve := func(ctx context.Context) (modelstore.ResolvedModel, error) {
			return modelstore.Resolve(ctx, catalogModel, modelstore.FetchOptions{
				CacheDir: cacheDir,
				Registry: n.Registry,
				Log:      log,
			})
		}
		svc = ner.NewDeferredService(sup, resolve, svcOpts, log)
	} else {
		if err := sup.Start(ctx); err != nil {
			if nerCache != nil {
				nerCache.Close()
			}
			return nil, fmt.Errorf("start ner helper: %w", err)
		}
		svc = ner.NewService(sup, svcOpts)
	}
	setup.attach(engine, svc, n)
	log.LogAttrs(ctx, slog.LevelInfo, "pii ner detection enabled (beta)",
		slog.String("model", n.Model),
		slog.String("model_kind", modelKind),
		slog.String("device", n.Device),
		slog.Int("labels", len(n.Labels)),
		slog.Bool("cache", n.Cache.IsEnabled()),
		slog.Int("never_mask", len(n.NeverMask)),
		slog.Bool("context_rule", n.ContextRuleEnabled()),
	)
	return svc, nil
}

// readinessOptions returns the options that make /readyz report the NER
// helper, or none when model detection is off. The outage of a helper of this
// instance (managed or sidecar) makes it not ready; that of a central one
// (mode remote) does not, every instance would leave the load balancer at once.
func (a *Application) readinessOptions() []health.ReadinessOption {
	if a.nerService == nil {
		return nil
	}
	if a.cfg != nil && a.cfg.Settings.PII.NER.Mode == config.NERModeRemote {
		return []health.ReadinessOption{health.WithSharedDetector(a.nerService)}
	}
	return []health.ReadinessOption{health.WithDetector(a.nerService)}
}

// nerStopTimeout bounds the wait for the helper to stop.
const nerStopTimeout = 20 * time.Second

// stopPIINER stops the helper or its probing and drops the cache.
func stopPIINER(svc *ner.Service, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), nerStopTimeout)
	defer cancel()
	if err := svc.Close(ctx); err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "pii ner helper did not stop cleanly",
			slog.String("reason", stopReason(err)))
	}
}

// stopReason maps a stop error to a fixed category. The error text itself is
// never logged: it could carry paths.
func stopReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "failed"
}
