package app

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/redistest"
)

// featureLicense is a License that grants a fixed set of features.
type featureLicense struct {
	edition  license.Edition
	features map[string]bool
}

func (l featureLicense) Edition() license.Edition { return l.edition }
func (l featureLicense) Plan() string             { return string(l.edition) }
func (l featureLicense) Valid() bool              { return true }
func (l featureLicense) ExpiresAt() time.Time     { return time.Time{} }
func (l featureLicense) HasFeature(f string) bool { return l.features[f] }
func (l featureLicense) Features() []string       { return nil }
func (l featureLicense) MaxOrgs() int             { return -1 }
func (l featureLicense) MaxTeams() int            { return -1 }
func (l featureLicense) CustomerID() string       { return "" }

func TestConnectRedis_LicenseGate(t *testing.T) {
	community := featureLicense{edition: license.EditionCommunity}
	multi := map[string]bool{license.FeatureMultiInstance: true}
	enterprise := featureLicense{edition: license.EditionEnterprise, features: multi}
	// A trial is an enterprise license that carries the same feature claim.
	trial := featureLicense{edition: license.EditionEnterprise, features: multi}
	proWithoutRedis := featureLicense{edition: license.EditionEnterprise, features: map[string]bool{license.FeatureCostReports: true}}

	legacyEnterprise := featureLicense{edition: license.EditionEnterprise, features: map[string]bool{license.FeatureSSOOIDC: true}}

	tests := []struct {
		name       string
		lic        license.License
		wantActive bool
		wantWarn   bool
		wantStatus string
	}{
		{"community", community, false, true, admin.RedisStatusUnlicensed},
		{"nil license", nil, false, true, admin.RedisStatusUnlicensed},
		{"license without the feature", proWithoutRedis, false, true, admin.RedisStatusUnlicensed},
		{"enterprise", enterprise, true, false, admin.RedisStatusActive},
		{"trial", trial, true, false, admin.RedisStatusActive},
		{"enterprise license from before multi_instance", legacyEnterprise, true, false, admin.RedisStatusActive},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			rc := config.RedisConfig{Enabled: true, URL: "redis://:s3cretpw@" + mr.Addr() + "/0", KeyPrefix: "t:"}

			conn, client, status := connectRedis(context.Background(), rc, tt.lic, log)
			if conn != nil {
				t.Cleanup(func() { conn.Close() }) //nolint:errcheck // test cleanup
			}

			if (conn != nil) != tt.wantActive || (client != nil) != tt.wantActive {
				t.Fatalf("conn nil=%v client nil=%v, want active=%v", conn == nil, client == nil, tt.wantActive)
			}
			if status != tt.wantStatus {
				t.Errorf("status = %q, want %q", status, tt.wantStatus)
			}
			if !tt.wantActive && mr.TotalConnectionCount() != 0 {
				t.Errorf("redis was dialed %d times, want 0", mr.TotalConnectionCount())
			}
			if tt.wantActive && mr.TotalConnectionCount() == 0 {
				t.Errorf("redis was never dialed")
			}
			out := buf.String()
			if gotWarn := strings.Contains(out, "Redis requires an Enterprise license"); gotWarn != tt.wantWarn {
				t.Errorf("warning logged = %v, want %v; log: %s", gotWarn, tt.wantWarn, out)
			}
			if strings.Contains(out, "s3cretpw") {
				t.Errorf("log leaks the redis password: %s", out)
			}
		})
	}
}

func TestConnectRedis_NotConfigured(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	conn, client, status := connectRedis(context.Background(), config.RedisConfig{}, featureLicense{edition: license.EditionCommunity}, log)
	if conn != nil || client != nil {
		t.Fatalf("got a client without redis configured")
	}
	if status != admin.RedisStatusDisabled {
		t.Errorf("status = %q, want disabled", status)
	}
	if buf.Len() != 0 {
		t.Errorf("unexpected log output: %s", buf.String())
	}
}

func TestConnectRedis_LicensedButUnusable(t *testing.T) {
	ent := featureLicense{edition: license.EditionEnterprise, features: map[string]bool{license.FeatureMultiInstance: true}}
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	mr := redistest.RunT(t)
	mr.Close()
	conn, client, status := connectRedis(context.Background(), config.RedisConfig{Enabled: true, URL: mr.URL()}, ent, log)
	if c := conn; c != nil {
		t.Cleanup(func() { c.Close() }) //nolint:errcheck // test cleanup
	}
	if status != admin.RedisStatusUnreachable || conn == nil || client != nil {
		t.Errorf("unreachable: status=%q conn nil=%v client nil=%v", status, conn == nil, client == nil)
	}

	conn, client, status = connectRedis(context.Background(), config.RedisConfig{Enabled: true, URL: "not a url"}, ent, log)
	if status != admin.RedisStatusConfigError || conn != nil || client != nil {
		t.Errorf("invalid url: status=%q conn nil=%v client nil=%v", status, conn == nil, client == nil)
	}
}

func TestConnectRedis_InvalidURLWithoutLicense(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	conn, client, status := connectRedis(context.Background(), config.RedisConfig{Enabled: true, URL: "redis://:s3cretpw@bad host:x/0"}, featureLicense{edition: license.EditionCommunity}, log)
	if status != admin.RedisStatusConfigError || conn != nil || client != nil {
		t.Errorf("status=%q conn nil=%v client nil=%v, want config_error", status, conn == nil, client == nil)
	}
	if strings.Contains(buf.String(), "s3cretpw") {
		t.Errorf("log leaks the redis password: %s", buf.String())
	}
}
