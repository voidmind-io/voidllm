package proxy

// ConcreteGrants returns the concrete model ids that the org, team and key
// allowlists of a caller grant explicitly and that a pattern entry serves
// (and no exact entry or alias does), sorted by name. Each is paired with the
// pattern entry that serves it. Ids that fail the access check at any level
// are left out. It returns nil when reg or access is nil.
func ConcreteGrants(reg *Registry, access *ModelAccessCache, orgID, teamID, keyID string) []Model {
	if reg == nil || access == nil {
		return nil
	}
	var out []Model
	for _, name := range access.ExplicitNames(orgID, teamID, keyID) {
		if _, configured := reg.ResolveConfigured(name); configured {
			continue
		}
		m, err := reg.Resolve(name)
		if err != nil || !m.IsPattern() {
			continue
		}
		if access.Check(orgID, teamID, keyID, m.ConcreteID(), m.Name) {
			out = append(out, m)
		}
	}
	return out
}
