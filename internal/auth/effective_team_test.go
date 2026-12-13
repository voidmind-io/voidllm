package auth_test

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func TestEffectiveTeamID(t *testing.T) {
	t.Parallel()
	team, saTeam, empty := "team-1", "sa-team", ""
	tests := []struct {
		name     string
		keyType  string
		keyTeam  *string
		saTeam   *string
		saActive bool
		want     string
	}{
		{"user key uses own team", keygen.KeyTypeUser, &team, nil, false, "team-1"},
		{"user key ignores service account team", keygen.KeyTypeUser, nil, &saTeam, true, ""},
		{"sa key takes active service account team", keygen.KeyTypeSA, nil, &saTeam, true, "sa-team"},
		{"sa key service account team wins over row team", keygen.KeyTypeSA, &team, &saTeam, true, "sa-team"},
		{"sa key inactive service account keeps row team", keygen.KeyTypeSA, &team, &saTeam, false, "team-1"},
		{"org-scoped sa key without team", keygen.KeyTypeSA, nil, nil, true, ""},
		{"empty service account team does not override", keygen.KeyTypeSA, &team, &empty, true, "team-1"},
		{"team key", keygen.KeyTypeTeam, &team, nil, false, "team-1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := auth.EffectiveTeamID(tc.keyType, tc.keyTeam, tc.saTeam, tc.saActive); got != tc.want {
				t.Errorf("EffectiveTeamID = %q, want %q", got, tc.want)
			}
			rec := db.KeyRecord{KeyType: tc.keyType, TeamID: tc.keyTeam, ServiceAccountTeamID: tc.saTeam, ServiceAccountActive: tc.saActive}
			if ki, _ := auth.KeyInfoFromRecord(rec); ki.TeamID != tc.want {
				t.Errorf("KeyInfoFromRecord TeamID = %q, want %q", ki.TeamID, tc.want)
			}
		})
	}
}
