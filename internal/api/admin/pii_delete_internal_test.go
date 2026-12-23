package admin

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/db"
)

// An audited delete without a revision reads the policy first. A write in
// between must not turn it into a conflict: it reads again, and the event gets
// the row that was actually removed.
func TestDeletePIIPolicy_ConcurrentWrite(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name            string
		conflicts, want int
	}{
		{"one concurrent write", 1, fiber.StatusNoContent},
		{"writes keep landing", piiDeleteRetries + 1, fiber.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &Handler{AuditLogger: &audit.Logger{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			version, conflicts, removed := 0, tc.conflicts, 0
			app := fiber.New()
			app.Delete("/", func(c fiber.Ctx) error {
				return h.deletePIIPolicy(c, piiIfMatch{}, "delete", "id",
					func() (*db.PIIPolicy, error) {
						version++
						return &db.PIIPolicy{ID: "p", Version: version}, nil
					},
					func(*db.PIIPolicyRow) error {
						if conflicts > 0 {
							conflicts--
							return db.ErrConflict
						}
						return nil
					},
					func(previous *db.PIIPolicy) { removed = previous.Version })
			})
			resp, err := app.Test(httptest.NewRequest("DELETE", "/", nil))
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close body: %v", err)
			}
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == fiber.StatusNoContent && removed != 2 {
				t.Errorf("audited version = %d, want 2", removed)
			}
		})
	}
}
