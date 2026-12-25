package admin

import (
	"errors"
	"fmt"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// errPIIPolicyUnbuildable marks the rejection of a policy that the PII filter
// cannot be built from. It travels with the *piipolicy.Error sent to the
// client.
var errPIIPolicyUnbuildable = errors.New("pii policy cannot be built")

// unbuildablePIIPolicy is the rejection of a term list. together names what the
// list is combined with, empty when it fails on its own.
func unbuildablePIIPolicy(together string) error {
	return fmt.Errorf("%w: %w", errPIIPolicyUnbuildable, &piipolicy.Error{
		Code:  piipolicy.CodeInvalid,
		Field: "always_mask",
		Message: "the term lists" + together + " are too large for the filter; " +
			"use fewer or shorter terms, or remove terms that begin or end other terms",
	})
}

// checkTeamPIIPolicyBuilds builds what the engine builds for requests of a team
// with the policy next, on top of the organization layer org.
func checkTeamPIIPolicyBuilds(g piipolicy.Global, org *piipolicy.Layer, next piipolicy.Policy) error {
	if pii.CheckPolicy(piipolicy.Merge(g, org, &piipolicy.Layer{Policy: next})) != nil {
		return unbuildablePIIPolicy(", together with those of the organization,")
	}
	return nil
}

// checkOrgPIIPolicyBuilds builds what the engine builds for requests of the
// organization with the policy next, and of every team that adds terms to it.
// A team whose policy could not be built before the write does not block it.
func (h *Handler) checkOrgPIIPolicyBuilds(c fiber.Ctx, orgID string, current *db.PIIPolicy, next piipolicy.Policy) error {
	g := h.piiGlobal()
	nextLayer := &piipolicy.Layer{Policy: next}
	if pii.CheckPolicy(piipolicy.Merge(g, nextLayer, nil)) != nil {
		return unbuildablePIIPolicy("")
	}
	// Without organization terms a team is left with its own.
	if len(next.AlwaysMask) == 0 {
		return nil
	}
	stored, err := h.DB.ListOrgPIIPolicies(c.Context(), h.EncryptionKey, orgID)
	if err != nil {
		return err
	}
	for _, team := range stored.Teams {
		layer := layerOf(team)
		if layer == nil || len(layer.Policy.AlwaysMask) == 0 {
			continue
		}
		if pii.CheckPolicy(piipolicy.Merge(g, nextLayer, layer)) != nil &&
			pii.CheckPolicy(piipolicy.Merge(g, layerOf(current), layer)) == nil {
			return unbuildablePIIPolicy(", together with those of a team policy,")
		}
	}
	return nil
}
