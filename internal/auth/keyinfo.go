package auth

import (
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// KeyInfoFromRecord maps a db.KeyRecord — the row shape produced by
// db.LoadAllActiveKeys and db.LoadActiveKey — to a cache-ready KeyInfo. It
// copies the key's own limits plus the org, team, and per-user (org
// membership) limits resolved via JOIN, and resolves the effective RBAC role:
//
//   - user_key and session_key: system_admin if the owning user has the
//     is_system_admin flag set, otherwise the org membership role.
//   - team_key: always team_admin.
//   - sa_key: the role and team are derived from the owning service account,
//     not from k.team_id — api_keys.team_id is never populated on sa_key rows,
//     so the service account's own team_id (resolved via
//     r.ServiceAccountTeamID and r.ServiceAccountActive) is the only source of
//     truth for whether the key is team-bound or org-level. team_admin if the
//     service account is team-bound, org_admin if it is org-scoped. For a
//     team-bound, active service account KeyInfo.TeamID is set to the service
//     account's team, so model access, team limits, aliases and MCP access
//     treat the key as acting for that team. An org-scoped or inactive
//     service account leaves TeamID empty.
//
// The returned bool is false when the role could not be resolved with
// confidence — a user/session key with no org membership row, a sa_key whose
// service account row is missing or soft-deleted, or an unrecognized key
// type — in which case Role is defaulted to RoleMember and the caller should
// log a warning. It is true in every other case.
//
// For a cached key, the "no org membership row" default branch of the
// user_key / session_key case (RoleMember, ok=false) is unreachable in
// practice: Cacheable already refuses to cache any user_key or session_key
// with neither a membership row nor the is_system_admin flag set (see
// Cacheable), so a KeyRecord that reaches this function via a cache-write
// call site always has one or the other when it is a user_key or
// session_key — and whichever it has is resolved by one of the two cases
// above it, never by the default. The branch is kept here anyway as a
// defensive least-privilege default for any caller that invokes
// KeyInfoFromRecord directly on an uncached or stale record.
func KeyInfoFromRecord(r db.KeyRecord) (KeyInfo, bool) {
	ki := KeyInfo{
		ID:                    r.ID,
		BudgetKeyID:           r.BudgetKeyID,
		KeyType:               r.KeyType,
		Name:                  r.Name,
		OrgID:                 r.OrgID,
		DailyTokenLimit:       r.DailyTokenLimit,
		MonthlyTokenLimit:     r.MonthlyTokenLimit,
		RequestsPerMinute:     r.RequestsPerMinute,
		RequestsPerDay:        r.RequestsPerDay,
		DailyCostLimit:        r.DailyCostLimit,
		MonthlyCostLimit:      r.MonthlyCostLimit,
		TokensPerMinute:       r.TokensPerMinute,
		OrgDailyTokenLimit:    r.OrgDailyTokenLimit,
		OrgMonthlyTokenLimit:  r.OrgMonthlyTokenLimit,
		OrgRequestsPerMinute:  r.OrgRequestsPerMinute,
		OrgRequestsPerDay:     r.OrgRequestsPerDay,
		OrgDailyCostLimit:     r.OrgDailyCostLimit,
		OrgMonthlyCostLimit:   r.OrgMonthlyCostLimit,
		OrgTokensPerMinute:    r.OrgTokensPerMinute,
		TeamDailyTokenLimit:   r.TeamDailyTokenLimit,
		TeamMonthlyTokenLimit: r.TeamMonthlyTokenLimit,
		TeamRequestsPerMinute: r.TeamRequestsPerMinute,
		TeamRequestsPerDay:    r.TeamRequestsPerDay,
		TeamDailyCostLimit:    r.TeamDailyCostLimit,
		TeamMonthlyCostLimit:  r.TeamMonthlyCostLimit,
		TeamTokensPerMinute:   r.TeamTokensPerMinute,
		UserDailyTokenLimit:   r.UserDailyTokenLimit,
		UserMonthlyTokenLimit: r.UserMonthlyTokenLimit,
		UserRequestsPerMinute: r.UserRequestsPerMinute,
		UserRequestsPerDay:    r.UserRequestsPerDay,
		UserDailyCostLimit:    r.UserDailyCostLimit,
		UserMonthlyCostLimit:  r.UserMonthlyCostLimit,
		UserTokensPerMinute:   r.UserTokensPerMinute,
		ExpiresAt:             r.ExpiresAt,
	}

	if ki.BudgetKeyID == "" {
		ki.BudgetKeyID = r.ID
	}
	ki.TeamID = EffectiveTeamID(r.KeyType, r.TeamID, r.ServiceAccountTeamID, r.ServiceAccountActive)
	if r.UserID != nil {
		ki.UserID = *r.UserID
	}
	if r.ServiceAccountID != nil {
		ki.ServiceAccountID = *r.ServiceAccountID
	}

	ok := true

	// Resolve role inline from JOIN columns — no secondary DB query needed.
	switch r.KeyType {
	case keygen.KeyTypeUser, keygen.KeyTypeSession:
		switch {
		case r.IsSystemAdmin == 1:
			ki.Role = RoleSystemAdmin
		case r.MembershipRole != "":
			ki.Role = r.MembershipRole
		default:
			ki.Role = RoleMember
			ok = false
		}
	case keygen.KeyTypeTeam:
		ki.Role = RoleTeamAdmin
	case keygen.KeyTypeSA:
		switch {
		case !r.ServiceAccountActive:
			ki.Role = RoleMember
			ok = false
		case r.ServiceAccountTeamID != nil && *r.ServiceAccountTeamID != "":
			ki.Role = RoleTeamAdmin
		default:
			ki.Role = RoleOrgAdmin
		}
	default:
		ki.Role = RoleMember
		ok = false
	}

	return ki, ok
}

// Cacheable reports whether r may be written into the in-memory key cache at
// all. This is a different question from the "ok" return value of
// KeyInfoFromRecord: "ok" says whether the resolved role could be pinned down
// with confidence, whereas Cacheable says whether the key may authenticate at
// all — caching it under any role, including the RoleMember least-privilege
// default, would still let it authenticate.
//
// sa_key records: the key's entire scope — its role, and via
// ServiceAccountTeamID whether it is team- or org-bound — is derived from the
// owning service account, not from the key row itself. A sa_key whose service
// account has been soft-deleted or no longer exists (r.ServiceAccountActive
// == false) must never authenticate again once that happens; caching it under
// any role would mean deleting a service account does not revoke the keys
// minted under it.
//
// user_key and session_key records: the key's owning user must still exist
// and not be soft-deleted (r.UserActive) — a soft-deleted user's key must
// never authenticate again, regardless of what its role would otherwise
// resolve to. Beyond that, ordinary (non-system-admin) users belong to
// exactly one organization, so their key must also still have a surviving
// org_memberships row for the key's org (r.MembershipExists); a user removed
// from an org must not keep authenticating as RoleMember with no per-user
// limits just because KeyInfoFromRecord's "no membership" branch defaults to
// a cacheable RoleMember rather than refusing the key outright. System
// admins are the one exception: their privilege comes from
// users.is_system_admin, a global flag independent of any org membership,
// and legacy deployments may have system-admin users with no membership row
// at all — such a key is still cacheable as long as its owning user is
// active. r.IsSystemAdmin is sourced from COALESCE(u.is_system_admin, 0) in
// keySelectFromJoin, which is already 0 whenever the user is soft-deleted
// (the users LEFT JOIN itself filters u.deleted_at IS NULL, so a deleted
// user's row never matches and the COALESCE falls back to 0) — so a
// soft-deleted system admin's key is still correctly refused by the
// r.UserActive check above, never let back in via the IsSystemAdmin
// exception.
//
// team_key records are cacheable only while their team exists and is not
// soft-deleted (r.TeamActive). A sa_key bound to a team is likewise refused
// once that team is soft-deleted; an org-scoped sa_key has no team to check.
// A user_key or session_key that carries a team_id is team-bound: it is
// cacheable only while that team is active and its owner is still a member of
// it (r.TeamActive, r.TeamMemberExists), so the loader never lets such a key
// act for a team its owner has left or that no longer exists, whether or not
// the removal went through the admin handlers. This applies to system admins
// too. Keys without a team_id are unaffected.
//
// Every call site that writes a KeyInfo derived from a db.KeyRecord into the
// key cache — LoadKeysIntoCache and every key-creation, rotation, or update
// path that calls db.LoadActiveKey followed by KeyInfoFromRecord — must check
// Cacheable first and skip the cache write (logging a warning with the key
// ID, never the raw key) when it returns false. A cache write path that finds
// an existing cache entry for a key that is no longer Cacheable must evict
// that entry rather than leave it in place.
func Cacheable(r db.KeyRecord) bool {
	switch r.KeyType {
	case keygen.KeyTypeSA:
		teamBound := r.ServiceAccountTeamID != nil && *r.ServiceAccountTeamID != ""
		return r.ServiceAccountActive && (!teamBound || r.TeamActive)
	case keygen.KeyTypeTeam:
		return r.TeamActive
	case keygen.KeyTypeUser, keygen.KeyTypeSession:
		if !r.UserActive || !(r.MembershipExists || r.IsSystemAdmin == 1) {
			return false
		}
		if r.TeamID != nil && *r.TeamID != "" {
			return r.TeamActive && r.TeamMemberExists
		}
		return true
	default:
		return true
	}
}

// derefStr returns the string value pointed to by s, or "" if s is nil.
func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// EffectiveTeamID returns the team a key acts for, exactly as authentication
// resolves it: the key row's own team_id, except that an sa_key whose active
// service account is team-bound takes the service account's team. An empty
// result means the key is not team-scoped. Everything that needs to know a
// key's team, such as allowlist validation, must use this function so it can
// never disagree with what the key authenticates as.
func EffectiveTeamID(keyType string, keyTeamID, serviceAccountTeamID *string, serviceAccountActive bool) string {
	if keyType == keygen.KeyTypeSA && serviceAccountActive &&
		serviceAccountTeamID != nil && *serviceAccountTeamID != "" {
		return *serviceAccountTeamID
	}
	if keyTeamID != nil {
		return *keyTeamID
	}
	return ""
}
