// Package budgetstatus computes the usage of token and cost budgets in their
// current UTC windows. It is shared by the budget status endpoint and the
// budget alert evaluator so both report identical numbers.
package budgetstatus

import (
	"context"
	"errors"
	"math"
	"math/bits"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

// Entry is the usage of one budget (scope, metric and window) in its current
// UTC window.
type Entry struct {
	// Scope is "org", "team", "user" or "key".
	Scope string `json:"scope"`
	// ScopeID is the ID of the org, team, user or key.
	ScopeID string `json:"scope_id"`
	// Name is the display name of the scope.
	Name string `json:"name"`
	// Metric is "tokens" or "cost".
	Metric string `json:"metric"`
	// Window is "daily" or "monthly".
	Window string `json:"window"`
	// Limit is the configured limit: a base-10 integer for tokens, a decimal
	// amount such as "25.00" for cost.
	Limit string `json:"limit"`
	// Used is the usage in the current window, formatted like Limit.
	Used string `json:"used"`
	// Percent is used/limit*100 and may exceed 100.
	Percent float64 `json:"percent"`
	// ResetsAt is the end of the current window (UTC, RFC3339).
	ResetsAt string `json:"resets_at"`
	// WindowStart is the start of the current window (UTC). It is not part of
	// the JSON representation.
	WindowStart time.Time `json:"-"`
	// AlertName is the display name used in alerts. Unlike Name it never
	// contains a full email address. Not part of the JSON representation.
	AlertName string `json:"-"`
	// DedupeID identifies the subject across key rotations: the root of a
	// key's rotation lineage, otherwise ScopeID. Not part of the JSON
	// representation.
	DedupeID string `json:"-"`
	// UsedRaw and LimitRaw are the exact usage and limit in the counters'
	// unit (tokens, or nano-units for cost). Not part of the JSON
	// representation.
	UsedRaw, LimitRaw int64 `json:"-"`
}

// Reached reports whether usage is at or above threshold percent of the
// limit, using exact integer math (used*100 >= threshold*limit) rather than
// the rounded Percent.
func (e Entry) Reached(threshold int) bool {
	if e.LimitRaw <= 0 || e.UsedRaw < 0 || threshold < 0 {
		return false
	}
	usedHi, usedLo := bits.Mul64(uint64(e.UsedRaw), 100)
	limHi, limLo := bits.Mul64(uint64(e.LimitRaw), uint64(threshold))
	if usedHi != limHi {
		return usedHi > limHi
	}
	return usedLo >= limLo
}

// Subject is a scope with its configured limits, before usage is attached.
type Subject struct {
	// Scope is "org", "team", "user" or "key".
	Scope string
	// ID is the ID of the org, team, user or key.
	ID string
	// Name is the display name.
	Name string
	// AlertName is the display name for alerts; see Entry.AlertName.
	AlertName string
	// DedupeID is the ID alerts are deduplicated by; see Entry.DedupeID.
	DedupeID string
	// CounterKey is the key of the scope in the budget counter.
	CounterKey string
	// DailyTokens is the daily token limit; zero means unlimited.
	DailyTokens int64
	// MonthlyTokens is the monthly token limit; zero means unlimited.
	MonthlyTokens int64
	// DailyCost is the daily cost limit; zero means unlimited.
	DailyCost money.Micros
	// MonthlyCost is the monthly cost limit; zero means unlimited.
	MonthlyCost money.Micros
}

// Store is the part of the database the subject lookup needs. *db.DB
// implements it.
type Store interface {
	// GetOrg returns an active organization or db.ErrNotFound.
	GetOrg(ctx context.Context, id string) (*db.Org, error)
	// ListTeamsWithBudgets lists the teams with a limit.
	ListTeamsWithBudgets(ctx context.Context, orgID, teamID string, limit int) ([]db.Team, error)
	// ListUserBudgets lists the memberships with a limit.
	ListUserBudgets(ctx context.Context, orgID, userID string, limit int) ([]db.UserBudget, error)
	// ListKeysWithBudgets lists the keys with a limit.
	ListKeysWithBudgets(ctx context.Context, orgID string, f db.KeyBudgetFilter) ([]db.APIKey, error)
}

// Visibility selects which scopes of an org LoadSubjects returns.
type Visibility struct {
	// All returns the org, all its teams, users and keys and ignores TeamIDs
	// and UserID.
	All bool
	// TeamIDs restricts the result to these teams and the team keys of them.
	// Empty means no team scope.
	TeamIDs []string
	// UserID restricts the result to this user and the keys owned by them.
	// Empty means no user scope.
	UserID string
	// Limit caps the rows read per scope kind and the total number of
	// subjects when above zero; zero means no cap.
	Limit int
}

// LoadSubjects loads the scopes of orgID with a non-zero limit that v selects,
// newest first within each kind.
func LoadSubjects(ctx context.Context, store Store, orgID string, v Visibility) ([]Subject, error) {
	var teamIDs []string
	userID := ""
	if !v.All {
		teamIDs = v.TeamIDs
		userID = v.UserID
	}

	var subjects []Subject

	if v.All {
		org, err := store.GetOrg(ctx, orgID)
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			subjects = append(subjects, Subject{
				Scope: "org", ID: org.ID, Name: org.Name, AlertName: org.Name, DedupeID: org.ID, CounterKey: ratelimit.OrgScope(org.ID),
				DailyTokens: org.DailyTokenLimit, MonthlyTokens: org.MonthlyTokenLimit,
				DailyCost: org.DailyCostLimit, MonthlyCost: org.MonthlyCostLimit,
			})
		}
	}

	var teams []db.Team
	if v.All {
		all, err := store.ListTeamsWithBudgets(ctx, orgID, "", v.Limit)
		if err != nil {
			return nil, err
		}
		teams = all
	}
	for _, teamID := range teamIDs {
		got, err := store.ListTeamsWithBudgets(ctx, orgID, teamID, v.Limit)
		if err != nil {
			return nil, err
		}
		teams = append(teams, got...)
	}
	sort.SliceStable(teams, func(i, j int) bool { return teams[i].ID > teams[j].ID })
	for _, t := range teams {
		subjects = append(subjects, Subject{
			Scope: "team", ID: t.ID, Name: t.Name, AlertName: t.Name, DedupeID: t.ID, CounterKey: ratelimit.TeamScope(t.ID),
			DailyTokens: t.DailyTokenLimit, MonthlyTokens: t.MonthlyTokenLimit,
			DailyCost: t.DailyCostLimit, MonthlyCost: t.MonthlyCostLimit,
		})
	}

	// An empty user filter would mean all users, so users are only read for
	// an unrestricted view or a concrete user.
	if v.All || userID != "" {
		users, err := store.ListUserBudgets(ctx, orgID, userID, v.Limit)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			name := u.DisplayName
			if name == "" {
				name = u.Email
			}
			subjects = append(subjects, Subject{
				Scope: "user", ID: u.UserID, Name: name, AlertName: userAlertName(u), DedupeID: u.UserID, CounterKey: ratelimit.UserScope(orgID, u.UserID),
				DailyTokens: u.DailyTokenLimit, MonthlyTokens: u.MonthlyTokenLimit,
				DailyCost: u.DailyCostLimit, MonthlyCost: u.MonthlyCostLimit,
			})
		}
	}

	keys, err := loadBudgetKeys(ctx, store, orgID, v, userID, teamIDs)
	if err != nil {
		return nil, err
	}
	for i := range keys {
		k := &keys[i]
		subjects = append(subjects, Subject{
			Scope: "key", ID: k.ID, Name: k.Name, AlertName: k.Name, DedupeID: budgetKeyID(k),
			CounterKey:  ratelimit.KeyScope(budgetKeyID(k)),
			DailyTokens: k.DailyTokenLimit, MonthlyTokens: k.MonthlyTokenLimit,
			DailyCost: k.DailyCostLimit, MonthlyCost: k.MonthlyCostLimit,
		})
	}
	if v.Limit > 0 && len(subjects) > v.Limit {
		subjects = subjects[:v.Limit]
	}
	return subjects, nil
}

// loadBudgetKeys reads the limited keys v selects: every key for an
// unrestricted view, otherwise the keys of userID plus the team keys of each
// team in teamIDs, newest first without duplicates.
func loadBudgetKeys(ctx context.Context, store Store, orgID string, v Visibility, userID string, teamIDs []string) ([]db.APIKey, error) {
	filters := []db.KeyBudgetFilter{{All: v.All, UserID: userID, Limit: v.Limit}}
	if len(teamIDs) > 0 {
		filters = filters[:0]
		for i, teamID := range teamIDs {
			f := db.KeyBudgetFilter{TeamID: teamID, Limit: v.Limit}
			if i == 0 {
				f.UserID = userID
			}
			filters = append(filters, f)
		}
	}
	var keys []db.APIKey
	seen := make(map[string]bool)
	for _, f := range filters {
		got, err := store.ListKeysWithBudgets(ctx, orgID, f)
		if err != nil {
			return nil, err
		}
		for _, k := range got {
			if seen[k.ID] {
				continue
			}
			seen[k.ID] = true
			keys = append(keys, k)
		}
	}
	sort.SliceStable(keys, func(i, j int) bool { return keys[i].ID > keys[j].ID })
	return keys, nil
}

// userAlertName returns the name of a user in alerts: the display name, else
// the email masked to its first character and domain, else the user ID. A
// display name that equals the email or looks like an email address is masked
// too. The full email address is never used because alerts leave the system.
func userAlertName(u db.UserBudget) string {
	if u.DisplayName != "" {
		if strings.EqualFold(u.DisplayName, u.Email) || looksLikeEmail(u.DisplayName) {
			return maskEmail(u.DisplayName, u.UserID)
		}
		return u.DisplayName
	}
	return maskEmail(u.Email, u.UserID)
}

// looksLikeEmail reports whether s has the shape local@domain.
func looksLikeEmail(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && local != "" && domain != "" && !strings.ContainsAny(s, " \t") && !strings.Contains(domain, "@")
}

// maskEmail keeps the first character of the local part and the domain. It
// returns fallback when s is not an email address.
func maskEmail(s, fallback string) string {
	if !looksLikeEmail(s) {
		return fallback
	}
	local, domain, _ := strings.Cut(s, "@")
	r, _ := utf8.DecodeRuneInString(local)
	return string(r) + "***@" + domain
}

// budgetKeyID returns the ID the key's budget counters are keyed by: the root
// of its rotation lineage, or its own ID when it was never rotated from
// another key.
func budgetKeyID(k *db.APIKey) string {
	if k.BudgetKeyID != nil && *k.BudgetKeyID != "" {
		return *k.BudgetKeyID
	}
	return k.ID
}

// Compute reads the usage of subjects from counter and returns one Entry per
// configured budget, in subject order. The windows derive from one instant
// taken from clock before the snapshot. When the UTC day rolled over while the
// snapshot was read, the usage may belong to either day, so it is read once
// more under the new instant. A nil counter reports zero usage. clock must
// return UTC.
func Compute(ctx context.Context, counter ratelimit.BudgetCounter, subjects []Subject, clock func() time.Time) ([]Entry, error) {
	now := clock().UTC()
	usage, err := snapshot(ctx, counter, subjects)
	if err == nil {
		if after := clock().UTC(); !sameUTCDay(now, after) {
			now = after
			usage, err = snapshot(ctx, counter, subjects)
		}
	}
	if err != nil {
		return nil, err
	}

	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	dayReset := dayStart.AddDate(0, 0, 1)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	monthReset := monthStart.AddDate(0, 1, 0)

	var entries []Entry
	for _, s := range subjects {
		u := usage[s.CounterKey]
		entries = appendTokenEntry(entries, s, "daily", s.DailyTokens, u.Daily.Tokens, dayStart, dayReset)
		entries = appendTokenEntry(entries, s, "monthly", s.MonthlyTokens, u.Monthly.Tokens, monthStart, monthReset)
		entries = appendCostEntry(entries, s, "daily", s.DailyCost, u.Daily.CostNanos, dayStart, dayReset)
		entries = appendCostEntry(entries, s, "monthly", s.MonthlyCost, u.Monthly.CostNanos, monthStart, monthReset)
	}
	return entries, nil
}

// snapshotChunk bounds the number of scope keys read in one Snapshot call.
const snapshotChunk = 500

// snapshot reads the usage of the subjects from the budget counter in chunks.
// It returns an empty result when no counter is configured or there are no
// subjects.
func snapshot(ctx context.Context, counter ratelimit.BudgetCounter, subjects []Subject) (map[string]ratelimit.WindowUsage, error) {
	out := make(map[string]ratelimit.WindowUsage, len(subjects))
	if counter == nil || len(subjects) == 0 {
		return out, nil
	}
	for start := 0; start < len(subjects); start += snapshotChunk {
		end := min(start+snapshotChunk, len(subjects))
		keys := make([]string, 0, end-start)
		for _, s := range subjects[start:end] {
			keys = append(keys, s.CounterKey)
		}
		usage, err := counter.Snapshot(ctx, keys)
		if err != nil {
			return nil, err
		}
		for k, v := range usage {
			out[k] = v
		}
	}
	return out, nil
}

// Percent returns used/limit*100 rounded to two decimals, so the value carries
// no floating-point artifacts. limit must be positive.
func Percent(used, limit int64) float64 {
	return math.Round(float64(used)/float64(limit)*10000) / 100
}

// sameUTCDay reports whether a and b fall on the same UTC calendar day.
func sameUTCDay(a, b time.Time) bool {
	ay, am, ad := a.UTC().Date()
	by, bm, bd := b.UTC().Date()
	return ay == by && am == bm && ad == bd
}

// appendTokenEntry appends the token budget of s in one window when limit is
// set.
func appendTokenEntry(dst []Entry, s Subject, window string, limit, used int64, start, resetsAt time.Time) []Entry {
	if limit <= 0 {
		return dst
	}
	return append(dst, Entry{
		Scope:       s.Scope,
		ScopeID:     s.ID,
		Name:        s.Name,
		Metric:      "tokens",
		Window:      window,
		Limit:       strconv.FormatInt(limit, 10),
		Used:        strconv.FormatInt(used, 10),
		Percent:     Percent(used, limit),
		ResetsAt:    resetsAt.Format(time.RFC3339),
		WindowStart: start,
		AlertName:   s.AlertName,
		DedupeID:    s.DedupeID,
		UsedRaw:     used,
		LimitRaw:    limit,
	})
}

// appendCostEntry appends the cost budget of s in one window when limit is
// set. used is in nano-units, the resolution of the usage counters; it is
// reported in micro-units like the limit.
func appendCostEntry(dst []Entry, s Subject, window string, limit money.Micros, usedNanos int64, start, resetsAt time.Time) []Entry {
	if limit <= 0 {
		return dst
	}
	return append(dst, Entry{
		Scope:       s.Scope,
		ScopeID:     s.ID,
		Name:        s.Name,
		Metric:      "cost",
		Window:      window,
		Limit:       limit.String(),
		Used:        money.NanosToMicros(usedNanos).String(),
		Percent:     Percent(usedNanos, money.MicrosToNanos(limit)),
		ResetsAt:    resetsAt.Format(time.RFC3339),
		WindowStart: start,
		AlertName:   s.AlertName,
		DedupeID:    s.DedupeID,
		UsedRaw:     usedNanos,
		LimitRaw:    money.MicrosToNanos(limit),
	})
}
