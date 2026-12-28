// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license_test

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
)

// TestCatalog_GatesMatchEnforcement compares what the catalog reports as
// included with the functions that enforce it. It swaps the embedded public
// key, so it does not run in parallel.
func TestCatalog_GatesMatchEnforcement(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)

	signed := func(maxOrgs int, features ...string) license.License {
		claims := licensetest.NewEnterpriseClaims(features)
		claims.MaxOrgs = maxOrgs
		lic, err := license.ValidateKey(licensetest.SignTestJWT(t, priv, claims))
		if err != nil {
			t.Fatalf("ValidateKey: %v", err)
		}
		return lic
	}

	licenses := map[string]license.License{
		"community":             license.Verify("", false),
		"dev":                   license.Verify("", true),
		"no features":           signed(-1),
		"one organization":      signed(1, license.FeatureMultiOrg),
		"several without claim": signed(5),
	}
	for _, f := range license.AllFeatures() {
		licenses["only "+f] = signed(1, f)
	}

	severalOrgs := func(l license.License) bool { return l.MaxOrgs() < 0 || l.MaxOrgs() > license.CommunityMaxOrgs }
	enforced := map[string]func(license.License) bool{
		license.CatalogCostBudgets:   license.CostBudgetsEnabled,
		license.CatalogBudgetAlerts:  license.CostBudgetsEnabled,
		license.CatalogMCPUserOAuth:  license.MCPUserOAuthEnabled,
		license.FeatureMultiInstance: license.MultiInstanceEnabled,
		license.FeaturePIINERService: license.NERServiceEnabled,
		license.FeatureMultiOrg:      severalOrgs,
		license.CatalogUsageAllOrgs:  severalOrgs,
	}
	for name, lic := range licenses {
		entitled := license.EntitledFeatures(lic)
		for _, e := range license.Catalog() {
			grants, ok := enforced[e.ID]
			if !ok {
				continue
			}
			if got, want := e.IncludedIn(lic, entitled), grants(lic); got != want {
				t.Errorf("%s: %s included = %v, enforcement = %v", name, e.ID, got, want)
			}
		}
	}
}
