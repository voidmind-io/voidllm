// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package redis

import (
	"context"
	"fmt"
	"strconv"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// tokenRateTTLSeconds is how long a per-minute token counter lives. It spans
// the minute it counts plus a margin, so counters expire on their own.
const tokenRateTTLSeconds = 120

// tokenRateAddScript adds ARGV[1] to every counter in KEYS and refreshes its
// expiry to ARGV[2] seconds, in one round trip.
//
// KEYS - the per-minute token counter keys
// ARGV[1] - the number of tokens to add
// ARGV[2] - the TTL in seconds
var tokenRateAddScript = goredis.NewScript(`
for _, key in ipairs(KEYS) do
    redis.call('INCRBY', key, ARGV[1])
    redis.call('EXPIRE', key, ARGV[2])
end
return 1
`)

// TokenRateScope names one tokens-per-minute counter: a scope kind ("key",
// "user", "team" or "org") and the ID within it.
type TokenRateScope struct {
	// Scope is the scope kind.
	Scope string
	// ID identifies the entity within the scope kind.
	ID string
}

// tokenRateKey returns the counter key of scope for the minute containing now,
// "<prefix>rate:tpm:<scope>:<id>:<unix/60>".
func (c *Client) tokenRateKey(sc TokenRateScope, now time.Time) string {
	return c.key("rate", "tpm", sc.Scope, sc.ID, strconv.FormatInt(now.Unix()/60, 10))
}

// TokenRateUsage returns the tokens counted in the minute containing now for
// each scope, in order; a scope without a counter yields 0. It is a single
// MGET round trip. An unreadable value is reported as an error.
func (c *Client) TokenRateUsage(ctx context.Context, now time.Time, scopes []TokenRateScope) ([]int64, error) {
	keys := make([]string, len(scopes))
	for i, sc := range scopes {
		keys[i] = c.tokenRateKey(sc, now)
	}
	vals, err := c.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, fmt.Errorf("redis token rate usage: %w", err)
	}
	used := make([]int64, len(vals))
	for i, v := range vals {
		if v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("redis token rate usage: unexpected value type %T", v)
		}
		n, parseErr := strconv.ParseInt(s, 10, 64)
		if parseErr != nil {
			return nil, fmt.Errorf("redis token rate usage: parse counter: %w", parseErr)
		}
		used[i] = n
	}
	return used, nil
}

// AddTokenRate adds tokens to the counters of scopes for the minute containing
// now, in one round trip.
func (c *Client) AddTokenRate(ctx context.Context, now time.Time, scopes []TokenRateScope, tokens int64) error {
	if len(scopes) == 0 || tokens <= 0 {
		return nil
	}
	keys := make([]string, len(scopes))
	for i, sc := range scopes {
		keys[i] = c.tokenRateKey(sc, now)
	}
	if err := tokenRateAddScript.Run(ctx, c.rdb, keys, tokens, tokenRateTTLSeconds).Err(); err != nil {
		return fmt.Errorf("redis token rate add: %w", err)
	}
	return nil
}
