package planner

import (
	"bytes"
	"strings"
	"testing"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/model"
)

// onlyGroupsWorld: hpc (a, b) is listed; other (c) and the record of a group
// gone from AD (gonegrp) are not. c left other in AD, and d is gone from AD,
// so a full run would change both; a run with --only-groups hpc must not.
func onlyGroupsWorld() world {
	return world{
		ad: []*model.ADObject{
			mkUser(1, "a"), mkUser(2, "b"), mkUser(3, "c"),
			mkGroup(10, "hpc", "CN=a,"+adPeople, "CN=b,"+adPeople),
			mkGroup(20, "other"),
		},
		target: []*model.Entry{
			tUser(1, "a"), uRec(1, "a"), tUser(2, "b"), uRec(2, "b"), tUser(3, "c"), uRec(3, "c"), tUser(4, "d"), uRec(4, "d"),
			tGroup(10, "hpc", "a"), gRec(10, "hpc", "a"),
			tGroup(20, "other", "c", "d"), gRec(20, "other", "c", "d"),
			tGroup(30, "gonegrp", "a"), gRec(30, "gonegrp", "a"),
		},
	}
}

// Rule (--only-groups): only the listed groups and their members get
// operations. Unlisted groups keep their members and records, a group gone
// from AD keeps its record, and users outside the listed groups (also users
// gone from AD) are not treated as gone. The listed group syncs normally.
func TestRuleOnlyGroups(t *testing.T) {
	untouched := map[string]bool{gdn("other"): true, gdn("gonegrp"): true, udn("c"): true, udn("d"): true,
		rec(3): true, rec(4): true, rec(20): true, rec(30): true}
	for _, tc := range []struct {
		name string
		mods []func(*config.Config)
		opt  Options
	}{
		{"users base read", nil, both},
		{"only group members", []func(*config.Config){onlyMembers}, both},
		{"groups only", nil, Options{Groups: true}},
		{"rfc2307", []func(*config.Config){uidOnly}, both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Without the flag, the same world changes other, gonegrp, c, and d.
			full := build(t, cfg(t, tc.mods...), onlyGroupsWorld(), tc.opt)
			if !hasOp(full, "delete-member "+gdn("other")) {
				t.Fatalf("test world: a full run must remove c from other\n%v", opStrs(full))
			}
			opt := tc.opt
			opt.OnlyGroups = []string{"HPC", "hpc"} // case and duplicates don't matter
			p := build(t, cfg(t, tc.mods...), onlyGroupsWorld(), opt)
			for _, s := range opStrs(p) {
				if f := strings.Fields(s); len(f) > 1 && untouched[f[1]] {
					t.Errorf("op outside the listed groups: %s", s)
				}
			}
			if !hasOp(p, "add-member "+gdn("hpc")) {
				t.Errorf("listed group not synced: %v", opStrs(p))
			}
			if p.Counts.UsersMissing != 0 || p.Guard.Tripped || p.OnlyGroups != 1 {
				t.Errorf("UsersMissing = %d, tripped = %v (%v), OnlyGroups = %d", p.Counts.UsersMissing, p.Guard.Tripped, p.Guard.Reasons, p.OnlyGroups)
			}
			var b bytes.Buffer
			p.Print(&b)
			if !strings.Contains(b.String(), "Groups: only 1 listed (--only-groups)") {
				t.Errorf("header line missing:\n%s", b.String())
			}
		})
	}
}

// Rule (--only-groups with gid_from_upg): the u-<uid> group is not listed,
// so it gets no operations, but it still gives the user its gidNumber.
func TestRuleOnlyGroupsGIDFromUPG(t *testing.T) {
	c := cfg(t, onlyMembers, func(c *config.Config) {
		c.Mapping.Users.Required = []string{"uid", "uidNumber"}
		c.Mapping.Users.GIDFromUPG = &config.GIDFromUPG{GroupName: "u-{{ .uid }}", When: config.GIDWhenAlways}
	})
	upg := mkGroup(20, "u-jdoe")
	upg.Attrs["gidNumber"] = []string{"7001"}
	w := world{ad: []*model.ADObject{mkUser(1, "jdoe"), mkGroup(10, "hpc", "CN=jdoe,"+adPeople), upg}}
	p := build(t, c, w, Options{Users: true, Groups: true, OnlyGroups: []string{"hpc"}})
	got := ""
	for _, op := range p.Ops {
		if op.Kind == AddEntry && model.DNEqual(op.DN, udn("jdoe")) {
			for _, a := range op.Attrs {
				if a.Name == "gidNumber" {
					got = strings.Join(a.Values, ",")
				}
			}
		}
		if model.DNEqual(op.DN, gdn("u-jdoe")) {
			t.Errorf("unlisted UPG group planned: %s", opStr(op))
		}
	}
	if got != "7001" || p.Counts.GIDFromUPG != 1 {
		t.Errorf("gidNumber = %q, GIDFromUPG = %d, want 7001 and 1\n%v", got, p.Counts.GIDFromUPG, opStrs(p))
	}
}

// Rule (--only-groups): a name that matches no synced group (unknown, or a
// group ignored for a missing gidNumber) is an error before any plan.
func TestRuleOnlyGroupsUnknown(t *testing.T) {
	noGID := mkGroup(20, "nogid")
	delete(noGID.Attrs, "gidNumber")
	w := world{ad: []*model.ADObject{mkUser(1, "a"), mkGroup(10, "hpc", "CN=a,"+adPeople), noGID}}
	for _, tc := range []struct {
		names []string
		want  string // "" means no error
	}{
		{[]string{"hpc"}, ""},
		{[]string{"hpc", "nosuch"}, "sAMAccountName nosuch ("},
		{[]string{"nogid", "Zed"}, "sAMAccountName nogid, zed ("},
		{[]string{}, "no group names"},
		{[]string{"hpc", ""}, "empty group name"},
	} {
		c := cfg(t)
		snap, tgt, recs := snapshots(t, c, w, both)
		_, err := Build(snap, tgt, recs, c, Options{Users: true, Groups: true, Now: now, OnlyGroups: tc.names})
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%v: %v", tc.names, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%v: error %v, want %q", tc.names, err, tc.want)
		}
	}
}
