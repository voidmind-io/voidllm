// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"fmt"
	"slices"
	"testing"
)

func TestSkippedAtStartup(t *testing.T) {
	t.Parallel()

	licensed, unlicensed := Verify("", true), Verify("", false)
	for mask := range 8 {
		cfg := StartupConfig{Audit: mask&1 != 0, OTel: mask&2 != 0, SSO: mask&4 != 0}
		t.Run(fmt.Sprint(mask), func(t *testing.T) {
			t.Parallel()
			var want []string
			if cfg.Audit {
				want = append(want, FeatureAuditLogs)
			}
			if cfg.OTel {
				want = append(want, FeatureOTelTracing)
			}
			if cfg.SSO {
				want = append(want, FeatureSSOOIDC)
			}
			if got := SkippedAtStartup(cfg, unlicensed); !slices.Equal(got, want) {
				t.Errorf("unlicensed: %v, want %v", got, want)
			}
			if got := SkippedAtStartup(cfg, licensed); len(got) != 0 {
				t.Errorf("licensed: %v, want none", got)
			}
		})
	}
}
