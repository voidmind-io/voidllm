package admin

import (
	"fmt"
	"slices"
	"testing"

	"github.com/voidmind-io/voidllm/internal/license"
)

func TestRestartRequiredFor(t *testing.T) {
	t.Parallel()

	wired := []string{license.FeatureAuditLogs, license.FeatureOTelTracing, license.FeatureSSOOIDC}
	licensed, unlicensed := license.Verify("", true), license.Verify("", false)
	for mask := range 8 {
		var skipped []string
		for i, f := range wired {
			if mask&(1<<i) != 0 {
				skipped = append(skipped, f)
			}
		}
		for _, redis := range []string{"", RedisStatusDisabled, RedisStatusActive, RedisStatusUnlicensed, RedisStatusUnreachable, RedisStatusConfigError} {
			t.Run(fmt.Sprintf("%d %s", mask, redis), func(t *testing.T) {
				t.Parallel()
				h := &Handler{SkippedAtStartup: skipped, RedisStatus: redis}
				want := append([]string{}, skipped...)
				if redis == RedisStatusUnlicensed {
					want = append(want, license.FeatureMultiInstance)
				}
				got := h.restartRequiredFor(licensed)
				if got == nil || !slices.Equal(got, want) {
					t.Errorf("licensed: %v, want %v", got, want)
				}
				if got := h.restartRequiredFor(unlicensed); got == nil || len(got) != 0 {
					t.Errorf("unlicensed: %v, want an empty list", got)
				}
			})
		}
	}
}
