package admin

import (
	"context"
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// piiPublishTimeout bounds the Redis publish of a policy invalidation.
const piiPublishTimeout = 2 * time.Second

// refreshPIIPolicies reloads every stored policy into the proxy's policy
// cache and tells the other instances to do the same. A nil cache is a no-op.
// A failed local reload is logged and does not stop the invalidation: the write
// is committed, so peers must hear about it, and the periodic reload retries
// the local cache.
func (h *Handler) refreshPIIPolicies(c fiber.Ctx) {
	if h.PIIPolicies == nil {
		return
	}
	if h.OnPIIPolicyRefresh != nil {
		h.OnPIIPolicyRefresh()
	}
	err := h.PIIPolicies.Reload(c.Context(), func(ctx context.Context) (piipolicy.Snapshot, error) {
		return h.DB.LoadPIIPolicySnapshot(ctx, h.EncryptionKey)
	})
	if err != nil {
		h.Log.ErrorContext(c.Context(), "refresh pii policy cache", slog.String("error", err.Error()))
	}
	if h.Redis == nil {
		return
	}
	// The publish gets its own context: the write is committed, so peers must
	// hear about it even when the client has gone away.
	pubCtx, cancel := context.WithTimeout(context.Background(), piiPublishTimeout)
	defer cancel()
	if err := h.Redis.PublishInvalidation(pubCtx, voidredis.ChannelPII, "reload"); err != nil {
		h.Log.LogAttrs(pubCtx, slog.LevelWarn, "redis: publish pii invalidation failed",
			slog.String("error", err.Error()),
		)
	}
}
