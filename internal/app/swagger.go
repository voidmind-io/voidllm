package app

import (
	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/docs"
)

// swaggerUIHTML is the Swagger UI page served at /api/docs. All assets are
// served from the embedded SPA under /swagger-ui/ (copied from the pinned
// swagger-ui-dist npm package at UI build time); nothing is loaded from a CDN.
// The init script is a static file so the page needs no inline script. The UI
// is pointed at the spec endpoint on the same origin so no hard-coded host is
// required.
const swaggerUIHTML = `<!DOCTYPE html>
<html>
<head>
    <title>VoidLLM API</title>
    <link rel="stylesheet" href="/swagger-ui/swagger-ui.css">
</head>
<body>
    <div id="swagger-ui"></div>
    <script src="/swagger-ui/swagger-ui-bundle.js"></script>
    <script src="/swagger-ui/swagger-init.js"></script>
</body>
</html>`

// swaggerUICSP is the Content-Security-Policy sent with the Swagger UI page.
// Swagger UI injects inline styles, hence style-src 'unsafe-inline'.
const swaggerUICSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self' data:; connect-src 'self'; object-src 'none'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// registerSwaggerHandlers mounts the Swagger JSON spec and the Swagger UI HTML
// page onto fiberApp. The spec is generated at startup from swaggo annotations;
// the UI is a thin HTML page that loads the locally embedded Swagger UI assets
// served by the SPA static handler.
func registerSwaggerHandlers(fiberApp *fiber.App) {
	fiberApp.Get("/api/docs/swagger.json", func(c fiber.Ctx) error {
		c.Set("Content-Type", "application/json")
		return c.SendString(docs.SwaggerInfo.ReadDoc())
	})
	fiberApp.Get("/api/docs", func(c fiber.Ctx) error {
		c.Set("Content-Type", "text/html; charset=utf-8")
		c.Set("Content-Security-Policy", swaggerUICSP)
		c.Set("X-Frame-Options", "DENY")
		return c.SendString(swaggerUIHTML)
	})
}
