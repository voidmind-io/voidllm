package admin

import (
	"io"
	"net/http/httptest"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
)

// ErrResponseWritten exposes the unexported errResponseWritten sentinel to the
// admin_test package.
var ErrResponseWritten = errResponseWritten

// GuardHelpers bundles the response-writing validation helpers of a Handler so
// the admin_test package can call them directly.
type GuardHelpers struct{ H *Handler }

// ValidateModelNames calls validateModelNames.
func (g GuardHelpers) ValidateModelNames(c fiber.Ctx, models []string) error {
	return g.H.validateModelNames(c, models)
}

// RequireSubsetOfOrgModels calls requireSubsetOfOrgModels.
func (g GuardHelpers) RequireSubsetOfOrgModels(c fiber.Ctx, orgID string, models []string) error {
	return g.H.requireSubsetOfOrgModels(c, orgID, models)
}

// RequireSubsetOfKeyEffectiveModels calls requireSubsetOfKeyEffectiveModels.
func (g GuardHelpers) RequireSubsetOfKeyEffectiveModels(c fiber.Ctx, orgID, keyID string, models []string) error {
	return g.H.requireSubsetOfKeyEffectiveModels(c, orgID, keyID, models)
}

// RequireTeamBelongsToOrg calls requireTeamBelongsToOrg.
func (g GuardHelpers) RequireTeamBelongsToOrg(c fiber.Ctx, teamID, orgID string) error {
	return g.H.requireTeamBelongsToOrg(c, teamID, orgID)
}

// RequireKeyBelongsToOrg calls requireKeyBelongsToOrg.
func (g GuardHelpers) RequireKeyBelongsToOrg(c fiber.Ctx, keyID, orgID string) error {
	return g.H.requireKeyBelongsToOrg(c, keyID, orgID)
}

// ValidateMCPServerIDs calls validateMCPServerIDs.
func (g GuardHelpers) ValidateMCPServerIDs(c fiber.Ctx, ids []string) error {
	return g.H.validateMCPServerIDs(c, ids)
}

// RequireSubsetOfOrgMCPServers calls requireSubsetOfOrgMCPServers.
func (g GuardHelpers) RequireSubsetOfOrgMCPServers(c fiber.Ctx, orgID string, ids []string) error {
	return g.H.requireSubsetOfOrgMCPServers(c, orgID, ids)
}

// RequireSubsetOfKeyEffectiveMCPServers calls requireSubsetOfKeyEffectiveMCPServers.
func (g GuardHelpers) RequireSubsetOfKeyEffectiveMCPServers(c fiber.Ctx, orgID, keyID string, ids []string) error {
	return g.H.requireSubsetOfKeyEffectiveMCPServers(c, orgID, keyID, ids)
}

// CheckMCPServerReadPermission calls checkMCPServerReadPermission.
func (g GuardHelpers) CheckMCPServerReadPermission(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	return g.H.checkMCPServerReadPermission(c, server, ki)
}

// CheckMCPServerScopePermission calls checkMCPServerScopePermission.
func (g GuardHelpers) CheckMCPServerScopePermission(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	return g.H.checkMCPServerScopePermission(c, server, ki)
}

// RunInCtx runs fn inside a Fiber handler and returns the helper's error, the
// response status and the response body.
func RunInCtx(fn func(c fiber.Ctx) error) (status int, body string, helperErr error, runErr error) {
	app := fiber.New()
	app.Get("/", func(c fiber.Ctx) error {
		helperErr = fn(c)
		return nil
	})
	resp, err := app.Test(httptest.NewRequest("GET", "/", nil), fiber.TestConfig{Timeout: 0})
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", nil, err
	}
	return resp.StatusCode, string(b), helperErr, nil
}
