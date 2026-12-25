package db

import (
	"context"
	"errors"
	"testing"
)

// A change that keeps meeting a concurrent change of the system admins is given
// up with an error the handlers can tell apart.
func TestRetryAdminChangeGivesUp(t *testing.T) {
	t.Parallel()
	d := openMigratedDB(t)
	runs := 0
	err := d.retryAdminChange(context.Background(), func(Querier) error {
		runs++
		return ErrSystemAdminsChanged
	})
	if !errors.Is(err, ErrSystemAdminsChanged) || runs != adminChangeAttempts {
		t.Errorf("err = %v after %d runs, want ErrSystemAdminsChanged after %d", err, runs, adminChangeAttempts)
	}
}

// ApplyUserUpdate and ChangeOrgMembership report a change of role only when the
// stored value differs.
func TestRoleChangeIsReportedFromStoredValues(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		guardAdmin(t, d, "root@report.example")
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "report"})
		u := mustCreateUser(t, d, CreateUserParams{Email: "u@report.example", DisplayName: "u"})
		m := mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: "member"})

		for _, step := range []struct{ admin, changed bool }{{false, false}, {true, true}, {true, false}, {false, true}} {
			update, err := d.ApplyUserUpdate(ctx, u.ID, UpdateUserParams{IsSystemAdmin: &step.admin}, nil)
			if err != nil || update.SystemAdminChanged != step.changed {
				t.Errorf("flag %v: changed = %v, %v; want %v", step.admin, update.SystemAdminChanged, err, step.changed)
			}
		}
		for _, step := range []struct {
			role    string
			changed bool
		}{{"member", false}, {"org_admin", true}, {"org_admin", false}} {
			_, changed, err := d.ChangeOrgMembership(ctx, m.ID, UpdateOrgMembershipParams{Role: &step.role})
			if err != nil || changed != step.changed {
				t.Errorf("role %s: changed = %v, %v; want %v", step.role, changed, err, step.changed)
			}
		}
		role := "member"
		if _, _, err := d.ChangeOrgMembership(ctx, "00000000-0000-0000-0000-000000000000",
			UpdateOrgMembershipParams{Role: &role}); !errors.Is(err, ErrNotFound) {
			t.Errorf("unknown membership = %v, want ErrNotFound", err)
		}
	})
}
