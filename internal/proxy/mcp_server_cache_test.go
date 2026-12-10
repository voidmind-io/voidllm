package proxy

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/db"
)

func cacheSrv(id, alias string, org, team, owner string) db.MCPServer {
	s := db.MCPServer{ID: id, Alias: alias, IsActive: true}
	if org != "" {
		s.OrgID = &org
	}
	if team != "" {
		s.TeamID = &team
	}
	if owner != "" {
		s.OwnerUserID = &owner
	}
	return s
}

func TestMCPServerCache_PriorityAndPersonalIsolation(t *testing.T) {
	t.Parallel()

	c := NewMCPServerCache()
	c.LoadAll([]db.MCPServer{
		cacheSrv("global", "dup", "", "", ""),
		cacheSrv("org", "dup", "o1", "", ""),
		cacheSrv("team", "dup", "o1", "t1", ""),
		cacheSrv("mine", "dup", "o1", "", "u1"),
		cacheSrv("theirs", "dup", "o1", "", "u2"),
		cacheSrv("solo", "solo", "o1", "", "u1"),
	})

	cases := []struct {
		name                 string
		alias, org, team, us string
		want                 string
	}{
		{"owner beats team org global", "dup", "o1", "t1", "u1", "mine"},
		{"other user gets team", "dup", "o1", "t1", "u3", "team"},
		{"other user no team gets org", "dup", "o1", "", "u3", "org"},
		{"second owner gets own", "dup", "o1", "", "u2", "theirs"},
		{"no user gets org", "dup", "o1", "", "", "org"},
		{"other org gets global", "dup", "o2", "", "u1", "global"},
		{"owner in other org gets no personal", "solo", "o2", "", "u1", ""},
		{"personal alias unknown to others", "solo", "o1", "", "u2", ""},
		{"personal alias unknown without user", "solo", "o1", "", "", ""},
		{"owner resolves solo", "solo", "o1", "", "u1", "solo"},
	}
	for _, tc := range cases {
		got, ok := c.Get(tc.alias, tc.org, tc.team, tc.us)
		switch {
		case tc.want == "" && ok:
			t.Errorf("%s: got %q, want no server", tc.name, got.ID)
		case tc.want != "" && (!ok || got.ID != tc.want):
			t.Errorf("%s: got ok=%v, want %q", tc.name, ok, tc.want)
		}
	}
}
