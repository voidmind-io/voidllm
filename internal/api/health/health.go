// Package health provides HTTP handlers for liveness, readiness, and metrics endpoints.
package health

import (
	"context"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/db"
)

// Version is set at build time via -ldflags "-X 'github.com/voidmind-io/voidllm/internal/api/health.Version=...'".
var Version = "dev"

// ShutdownChecker reports whether the server is draining connections.
// Implementations must be safe for concurrent use.
type ShutdownChecker interface {
	Draining() bool
}

// Liveness returns a Fiber handler that reports the process is alive.
// It captures the server start time at construction and includes it in each
// response so operators can detect unexpected restarts.
func Liveness() fiber.Handler {
	startTime := time.Now()
	return func(c fiber.Ctx) error {
		return c.JSON(fiber.Map{
			"status":         "ok",
			"version":        Version,
			"uptime_seconds": int64(time.Since(startTime).Seconds()),
		})
	}
}

// DetectorChecker reports whether the model based PII detector can serve
// requests. Implementations must be safe for concurrent use.
type DetectorChecker interface {
	// Ready probes the detector now and reports whether it is ready.
	Ready(ctx context.Context) bool
}

// detectorService is implemented by a detector that runs as its own service.
type detectorService interface {
	// Status returns, for one moment, whether the detector is ready,
	// "license_required" or "helper_license_required" when only a license
	// keeps it from being used, and a fixed word for why it is not ready.
	// missingLicense and reason are "" when they do not apply.
	Status() (ready bool, missingLicense, reason string)
}

// ReadinessOption customizes Readiness.
type ReadinessOption func(*readiness)

// readiness holds the optional parts of the readiness check.
type readiness struct {
	detector DetectorChecker
	// shared says that all instances use the same detector.
	shared bool
}

// WithDetector makes readiness depend on the model based PII detector: while
// it is not ready the handler answers 503 with "pii_detector":"down", and for
// a detection service with a fixed "pii_detector_reason". A missing license
// never makes the handler fail, so that it can still be entered in the UI: a
// detection service that lacks only that is answered with 200 and
// "pii_detector":"license_required" (the license of this instance) or
// "helper_license_required" (the license of the service). Requests that need
// detection are refused all the same. A nil checker changes nothing.
//
// It is for a detector of this instance alone, where a load balancer can use
// another instance whose detector works. For a detector that all instances
// share, see WithSharedDetector.
func WithDetector(d DetectorChecker) ReadinessOption {
	return func(r *readiness) { r.detector = d }
}

// WithSharedDetector is WithDetector for a detection service that all instances
// use, such as a central one. While it is not ready the handler still answers
// 200, with "pii_detector":"down" and the reason: taking the instances out of
// the load balancer would help no request, and only those that need detection
// are refused. A nil checker changes nothing.
func WithSharedDetector(d DetectorChecker) ReadinessOption {
	return func(r *readiness) { r.detector, r.shared = d, true }
}

// Readiness returns a Fiber handler that reports whether the server is ready to
// serve traffic. It pings the database on every call; a failed ping causes a 503.
// If checker is non-nil and Draining returns true, the handler immediately returns
// 503 with {"status":"draining"} so that load balancers stop routing new requests
// to this instance during a graceful shutdown. With WithDetector, a detector
// that is not ready also causes a 503, because requests that need
// anonymization would be refused, unless only a license is missing. With
// WithSharedDetector it never does.
func Readiness(database *db.DB, checker ShutdownChecker, opts ...ReadinessOption) fiber.Handler {
	var r readiness
	for _, o := range opts {
		o(&r)
	}
	return func(c fiber.Ctx) error {
		if checker != nil && checker.Draining() {
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{
				"status": "draining",
			})
		}
		if err := database.Ping(c.Context()); err != nil {
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{
				"status":   "not ready",
				"database": "error",
			})
		}
		if r.detector != nil {
			var (
				ready           bool
				missing, reason string
			)
			if service, ok := r.detector.(detectorService); ok {
				ready, missing, reason = service.Status()
			} else {
				ready = r.detector.Ready(c.Context())
			}
			if !ready && missing != "" {
				return c.JSON(fiber.Map{
					"status":       "ok",
					"database":     "ok",
					"pii_detector": missing,
				})
			}
			if !ready {
				body := fiber.Map{
					"status":       "not ready",
					"database":     "ok",
					"pii_detector": "down",
				}
				if reason != "" {
					body["pii_detector_reason"] = reason
				}
				if r.shared {
					body["status"] = "ok"
					return c.JSON(body)
				}
				return c.Status(fiber.StatusServiceUnavailable).JSON(body)
			}
			return c.JSON(fiber.Map{
				"status":       "ok",
				"database":     "ok",
				"pii_detector": "ok",
			})
		}
		return c.JSON(fiber.Map{
			"status":   "ok",
			"database": "ok",
		})
	}
}
