package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"

	"github.com/voidmind-io/voidllm/internal/api/health"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// nerCacheInfo is the HKDF info string of the NER cache key. It is separate
// from the pseudonym secret, so neither secret can be derived from the other.
const nerCacheInfo = "voidllm-pii-ner-cache-v1"

// nerSocketDir returns the directory for the helper socket: the configured
// one, a "ner" directory next to a SQLite database file, or a directory below
// the system temp directory.
func nerSocketDir(cfg config.PIINERConfig, db config.DatabaseConfig) string {
	if cfg.SocketDir != "" {
		return cfg.SocketDir
	}
	if db.Driver == "sqlite" || db.Driver == "" {
		dsn := strings.TrimPrefix(db.DSN, "file:")
		if i := strings.IndexByte(dsn, '?'); i >= 0 {
			dsn = dsn[:i]
		}
		if dsn != "" && dsn != ":memory:" {
			if abs, err := filepath.Abs(dsn); err == nil {
				return filepath.Join(filepath.Dir(abs), "ner")
			}
		}
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("voidllm-ner-%d", os.Geteuid()))
}

// startPIINER starts the managed NER helper and adds model detection to
// engine. It returns the service that stops the helper; the caller owns it.
// A helper that cannot start is a startup error: running without it would
// silently drop the model detection the operator asked for.
func startPIINER(ctx context.Context, encKey []byte, cfg config.PIIConfig, dbCfg config.DatabaseConfig, engine *pii.Engine, log *slog.Logger) (*ner.Service, error) {
	n := cfg.NER
	sup := ner.NewSupervisor(ner.SupervisorOptions{
		Binary:    n.Binary,
		ModelDir:  n.ModelDir,
		ModelFile: n.ModelFile,
		ModelKind: n.ModelKind,
		ORTDir:    n.ORTDir,
		Workers:   n.Workers,
		Threads:   n.Threads,
		SocketDir: nerSocketDir(n, dbCfg),
		Labels:    n.Labels,
		MinScore:  n.MinScore,
	}, log)
	lex, err := pii.NewCommonWordLexicon()
	if err != nil {
		return nil, fmt.Errorf("load common word lists: %w", err)
	}
	var nerCache *ner.Cache
	if n.Cache.IsEnabled() {
		secret := make([]byte, 32)
		if _, err := io.ReadFull(hkdf.New(sha256.New, encKey, nil, []byte(nerCacheInfo)), secret); err != nil {
			return nil, fmt.Errorf("derive ner cache secret: %w", err)
		}
		nerCache = ner.NewCache(secret, ner.CacheOptions{TTL: n.Cache.TTL, MaxEntries: n.Cache.MaxEntries})
		crypto.ZeroKey(secret)
	}
	if err := sup.Start(ctx); err != nil {
		if nerCache != nil {
			nerCache.Close()
		}
		return nil, fmt.Errorf("start ner helper: %w", err)
	}
	svc := ner.NewService(sup, ner.ServiceOptions{
		Timeout: n.Timeout,
		Cache:   nerCache,
	})
	engine.WithModel(svc, pii.ModelOptions{Lexicon: lex, CommonWordMinScore: n.CommonWordMinScore})
	log.LogAttrs(ctx, slog.LevelInfo, "pii ner detection enabled (beta)",
		slog.String("model_kind", n.ModelKind),
		slog.Int("labels", len(n.Labels)),
		slog.Bool("cache", n.Cache.IsEnabled()),
	)
	return svc, nil
}

// readinessOptions returns the options that make /readyz depend on the NER
// helper, or none when model detection is off.
func (a *Application) readinessOptions() []health.ReadinessOption {
	if a.nerService == nil {
		return nil
	}
	return []health.ReadinessOption{health.WithDetector(a.nerService)}
}

// nerStopTimeout bounds the wait for the helper to stop.
const nerStopTimeout = 20 * time.Second

// stopPIINER stops the managed helper and drops the cache.
func stopPIINER(svc *ner.Service, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), nerStopTimeout)
	defer cancel()
	if err := svc.Close(ctx); err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "pii ner helper did not stop cleanly")
	}
}
