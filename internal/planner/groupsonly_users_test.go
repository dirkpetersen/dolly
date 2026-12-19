package planner

import (
	"testing"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/model"
)

// A --groups run never creates or changes a user entry, whatever the config
// says: a member without a target entry is skipped, one with an entry is added.
func TestGroupsRunNeverCreatesUsers(t *testing.T) {
	for _, tc := range []struct {
		name string
		mods []func(*config.Config)
	}{
		{"default config", []func(*config.Config){membersOnly}},
		{"sync_non_members", nil}, // cfg sets it
		{"upg from users", []func(*config.Config){membersOnly, upgCfg(config.UPGFromUsers)}},
		{"rfc2307", []func(*config.Config){membersOnly, uidOnly}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := world{
				ad: []*model.ADObject{
					mkUser(1, "absent"), mkUser(2, "present"), mkUser(3, "lonely"),
					mkGroup(10, "hpc", "CN=absent,"+adPeople, "CN=present,"+adPeople),
				},
				target: []*model.Entry{localUID(udn("present"), "present")},
			}
			p := build(t, cfg(t, tc.mods...), w, Options{Groups: true})
			// The run did real work, so the checks below are not vacuous.
			if !hasOp(p, "add-entry "+gdn("hpc")) {
				t.Fatalf("group not created: %v", opStrs(p))
			}
			if len(p.MissingMembers) != 1 {
				t.Errorf("MissingMembers = %v, want only absent", p.MissingMembers)
			}
			for _, op := range p.Ops {
				if op.Section == SectionUsers {
					t.Errorf("groups-only run plans a user op: %s", opStr(op))
				}
				for _, uid := range []string{"absent", "present", "lonely"} {
					if model.DNEqual(op.DN, udn(uid)) {
						t.Errorf("groups-only run touches a user entry: %s", opStr(op))
					}
				}
			}
		})
	}
}
