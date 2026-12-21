package app

import (
	"context"
	"crypto/sha256"
	"errors"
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
	if db.Driver == "sqlite" || db.Driver == "" {
		dsn := strings.TrimPrefix(db.DSN, "file:")
		if i := strings.IndexByte(dsn, '?'); i >= 0 {
			dsn = dsn[:i]
		}
		if dsn != "" && dsn != ":memory:" {
			if abs, err := filepath.Abs(dsn); err == nil {
				if dir := filepath.Join(filepath.Dir(abs), "ner"); ner.SocketDirFits(dir) {
					return dir, nil
				}
			}
		}
	}
	dir, err := os.MkdirTemp("", "voidllm-ner-")
	if err != nil {
		return "", fmt.Errorf("create ner socket directory: %w", err)
	}
	return dir, nil
}

// startPIINER starts the managed NER helper and adds model detection to
// engine. It returns the service that stops the helper; the caller owns it.
// A helper that cannot start is a startup error: running without it would
// silently drop the model detection the operator asked for.
func startPIINER(ctx context.Context, encKey []byte, cfg config.PIIConfig, dbCfg config.DatabaseConfig, engine *pii.Engine, log *slog.Logger) (*ner.Service, error) {
	n := cfg.NER
	socketDir, err := nerSocketDir(n, dbCfg, os.Getenv)
	if err != nil {
		return nil, err
	}
	neverMask, err := pii.NewNeverMask(n.NeverMask)
	if err != nil {
		return nil, err
	}
	sup := ner.NewSupervisor(ner.SupervisorOptions{
		Binary:    n.Binary,
		ModelDir:  n.ModelDir,
		ModelFile: n.ModelFile,
		ModelKind: n.ModelKind,
		ORTDir:    n.ORTDir,
		Workers:   n.Workers,
		Threads:   n.Threads,
		SocketDir: socketDir,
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
	engine.WithModel(svc, pii.ModelOptions{
		Lexicon:            lex,
		CommonWordMinScore: n.CommonWordMinScore,
		NeverMask:          neverMask,
		DisableContextRule: !n.ContextRuleEnabled(),
	})
	log.LogAttrs(ctx, slog.LevelInfo, "pii ner detection enabled (beta)",
		slog.String("model_kind", n.ModelKind),
		slog.Int("labels", len(n.Labels)),
		slog.Bool("cache", n.Cache.IsEnabled()),
		slog.Int("never_mask", len(n.NeverMask)),
		slog.Bool("context_rule", n.ContextRuleEnabled()),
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
