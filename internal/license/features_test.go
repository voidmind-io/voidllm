// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
)

// TestMultiInstanceEnabled_LegacyEnterprise verifies that licenses issued
// before multi_instance existed keep Redis when they carry an Enterprise-only
// feature, and that Pro-style licenses do not.
func TestMultiInstanceEnabled_LegacyEnterprise(t *testing.T) {
	tests := []struct {
		name     string
		features []string
		want     bool
	}{
		{"multi_instance", []string{FeatureMultiInstance}, true},
		{"sso_oidc", []string{FeatureSSOOIDC}, true},
		{"audit_logs", []string{FeatureAuditLogs}, true},
		{"pro", []string{FeatureCostReports, FeatureMultiOrg}, false},
		{"none", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lic := &enterpriseLicense{features: map[string]struct{}{}}
			for _, f := range tt.features {
				lic.features[f] = struct{}{}
			}
			if got := MultiInstanceEnabled(lic); got != tt.want {
				t.Errorf("MultiInstanceEnabled = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestNERServiceEnabled verifies that the feature itself and the
// Enterprise-only features entitle a license, and Pro-style licenses do not.
func TestNERServiceEnabled(t *testing.T) {
	tests := []struct {
		name     string
		features []string
		want     bool
	}{
		{"pii_ner_service", []string{FeaturePIINERService}, true},
		{"sso_oidc", []string{FeatureSSOOIDC}, true},
		{"audit_logs", []string{FeatureAuditLogs}, true},
		{"pro", []string{FeatureCostReports, FeatureMultiOrg, FeaturePIIGovernance}, false},
		{"none", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lic := &enterpriseLicense{features: map[string]struct{}{}, featureList: tt.features}
			for _, f := range tt.features {
				lic.features[f] = struct{}{}
			}
			if got := NERServiceEnabled(lic); got != tt.want {
				t.Errorf("NERServiceEnabled = %v, want %v", got, tt.want)
			}
			if got := slices.Contains(EntitledFeatures(lic), FeaturePIINERService); got != tt.want {
				t.Errorf("EntitledFeatures contains pii_ner_service = %v, want %v", got, tt.want)
			}
		})
	}
	if NERServiceEnabled(nil) || NERServiceEnabled(communityLicense{}) {
		t.Error("community or nil license entitled")
	}
	if !NERServiceEnabled(devLicense{}) {
		t.Error("dev license not entitled")
	}
}

// TestAllFeatures_MatchesConstants keeps AllFeatures, and with it the default
// of "license generate" and the dev license, in sync with the Feature*
// constants declared in features.go.
func TestAllFeatures_MatchesConstants(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "features.go", nil, 0)
	if err != nil {
		t.Fatalf("parse features.go: %v", err)
	}
	want := map[string]bool{}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "Feature") {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("%s is not a string literal", name.Name)
				}
				want[strings.Trim(lit.Value, `"`)] = true
			}
		}
	}
	got := map[string]bool{}
	for _, name := range AllFeatures() {
		got[name] = true
	}
	if len(want) == 0 || len(got) != len(AllFeatures()) {
		t.Fatalf("want %d constants, AllFeatures has duplicates or none", len(want))
	}
	for name := range want {
		if !got[name] {
			t.Errorf("AllFeatures is missing %q", name)
		}
	}
	for name := range got {
		if !want[name] {
			t.Errorf("AllFeatures contains %q, which is not a Feature constant", name)
		}
	}
}

// TestEntitledFeatures verifies that the plan-implied multi_instance feature is
// reported, and only for entitled licenses.
func TestEntitledFeatures(t *testing.T) {
	mk := func(features ...string) *enterpriseLicense {
		l := &enterpriseLicense{features: map[string]struct{}{}, featureList: features}
		for _, f := range features {
			l.features[f] = struct{}{}
		}
		return l
	}
	has := func(list []string, name string) bool {
		for _, f := range list {
			if f == name {
				return true
			}
		}
		return false
	}
	if got := EntitledFeatures(mk(FeatureSSOOIDC)); !has(got, FeatureMultiInstance) || !has(got, FeatureSSOOIDC) {
		t.Errorf("sso-only entitled features = %v", got)
	}
	for _, only := range []string{FeatureSSOOIDC, FeatureAuditLogs} {
		if got := EntitledFeatures(mk(only)); !has(got, FeaturePIINERService) {
			t.Errorf("%s-only entitled features = %v, want pii_ner_service", only, got)
		}
	}
	if got := EntitledFeatures(mk(FeatureMultiInstance)); len(got) != 1 {
		t.Errorf("explicit claim duplicated: %v", got)
	}
	if got := EntitledFeatures(mk(FeatureCostReports, FeatureMultiOrg)); has(got, FeatureMultiInstance) {
		t.Errorf("pro-style license entitled: %v", got)
	}
	if got := EntitledFeatures(mk(FeatureCostReports, FeatureMultiOrg, FeaturePIIGovernance)); has(got, FeaturePIINERService) {
		t.Errorf("pro key entitled to pii_ner_service: %v", got)
	}
	if got := EntitledFeatures(nil); len(got) != 0 {
		t.Errorf("nil license entitled: %v", got)
	}
}
