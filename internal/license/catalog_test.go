// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
)

// stringConstants returns the values of the string constants of file whose
// names start with prefix.
func stringConstants(t *testing.T, file, prefix string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if !strings.HasPrefix(name.Name, prefix) || i >= len(spec.Values) {
				continue
			}
			lit, ok := spec.Values[i].(*ast.BasicLit)
			if !ok {
				continue
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("unquote %s: %v", name.Name, err)
			}
			out = append(out, v)
		}
		return true
	})
	return out
}

func TestCatalog_MatchesFeatureConstants(t *testing.T) {
	t.Parallel()

	features := stringConstants(t, "features.go", "Feature")
	own := stringConstants(t, "catalog.go", "Catalog")

	declared, all := slices.Clone(features), license.AllFeatures()
	slices.Sort(declared)
	slices.Sort(all)
	if !slices.Equal(declared, all) {
		t.Fatalf("AllFeatures() = %v, want the Feature constants %v", all, declared)
	}

	count := map[string]int{}
	for _, e := range license.Catalog() {
		count[e.ID]++
		if e.Name == "" {
			t.Errorf("%s: empty name", e.ID)
		}
		if !slices.Contains([]string{license.PlanCommunity, license.PlanPro, license.PlanEnterprise}, e.Plan) {
			t.Errorf("%s: plan %q", e.ID, e.Plan)
		}
		if (e.Plan == license.PlanCommunity) != (e.Gate == "") {
			t.Errorf("%s: plan %q with gate %q", e.ID, e.Plan, e.Gate)
		}
		if e.Gate != "" && !slices.Contains(features, e.Gate) {
			t.Errorf("%s: gate %q is no Feature constant", e.ID, e.Gate)
		}
		switch {
		case slices.Contains(features, e.ID):
			if e.Gate != e.ID {
				t.Errorf("%s: gate = %q, want the feature itself", e.ID, e.Gate)
			}
		case !slices.Contains(own, e.ID):
			t.Errorf("%s: neither a Feature nor a Catalog constant", e.ID)
		}
	}
	for _, id := range slices.Concat(features, own) {
		if count[id] != 1 {
			t.Errorf("%s is in the catalog %d times, want 1", id, count[id])
		}
	}
}

// TestRetiredCustomRolesClaim verifies that a key with the custom_roles claim
// stays valid and that the claim is reported nowhere. It swaps the embedded
// public key, so it does not run in parallel.
func TestRetiredCustomRolesClaim(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)

	claims := licensetest.NewEnterpriseClaims([]string{"custom_roles", license.FeatureCostReports})
	lic, err := license.ValidateKey(licensetest.SignTestJWT(t, priv, claims))
	if err != nil {
		t.Fatalf("ValidateKey: %v", err)
	}
	want := []string{license.FeatureCostReports}
	if got := lic.Features(); !slices.Equal(got, want) {
		t.Errorf("Features() = %v, want %v", got, want)
	}
	if got := license.EntitledFeatures(lic); !slices.Equal(got, want) {
		t.Errorf("EntitledFeatures() = %v, want %v", got, want)
	}
	if lic.HasFeature("custom_roles") {
		t.Error("HasFeature(custom_roles) = true, want false")
	}
}
