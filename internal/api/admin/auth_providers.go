package admin

import "github.com/gofiber/fiber/v3"

// AuthProviders handles GET /api/v1/auth/providers. It returns which
// authentication methods are available on this instance. This is a public
// endpoint used by the frontend to decide whether to show an SSO button.
//
// @Summary      List available authentication providers
// @Description  Returns which login methods (local password, OIDC SSO) are enabled.
// @Tags         auth
// @Produce      json
// @Success      200  {object}  map[string]bool
// @Router       /auth/providers [get]
func (h *Handler) AuthProviders(c fiber.Ctx) error {
	return c.JSON(fiber.Map{
		"local": true,
		"oidc":  h.SSOProvider != nil,
	})
}
