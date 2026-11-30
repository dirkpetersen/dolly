package planner

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/model"
)

// Options select what the planner plans.
type Options struct {
	// Users and Groups select the phases of a sync. Neither assumes the
	// other runs: a groups-only plan uses the target's current user DNs,
	// and a users-only plan changes group values only to keep them pointing
	// at renamed or pruned users.
	Users, Groups bool
	// Adopt plans `dolly adopt`: ownership records for existing entries
	// only. Users and Groups are ignored.
	Adopt bool
	// Now is the run's start time (for missing-since and pruning).
	Now time.Time
	// OnlyGroups (sync --only-groups) are the sAMAccountNames of the only AD
	// groups to plan; nil plans all. AD is read as usual, but only these
	// groups and their (flattened) members get operations, and nothing is
	// treated as gone. A name that matches no synced group is an error.
	OnlyGroups []string
}

// ReadADUsers reports whether the run must read the AD users base: in runs
// that sync users and in adopt, except with source.users.only_group_members,
// where a sync finds its users by DN through the groups (adopt still reads
// the users base).
func (o Options) ReadADUsers(cfg *config.Config) bool {
	return o.Adopt || o.Users && !cfg.Source.Users.OnlyGroupMembers
}

// onlyGroupMembers reports whether the users plan holds only members of the
// shared groups (source.users.only_group_members, in a sync of users).
func (p *planner) onlyGroupMembers() bool {
	return p.opt.Users && !p.opt.Adopt && p.cfg.Source.Users.OnlyGroupMembers
}

// Build computes the plan. It does no I/O. The snapshots are not modified.
func Build(ad *model.ADSnapshot, tgt *model.TargetSnapshot, recs *model.Records, cfg *config.Config, opt Options) (*Plan, error) {
	p, err := newPlanner(ad, tgt, recs, cfg, opt)
	if err != nil {
		return nil, err
	}
	if opt.Groups && !opt.Adopt && !tgt.UsersRead && tgt.ExistingUsers == nil {
		return nil, fmt.Errorf("planning groups needs the target's users: read users_base or look up the member uids (TargetSnapshot.ExistingUsers)")
	}
	if err := p.prepare(ad); err != nil {
		return nil, err
	}
	if err := p.containers(tgt); err != nil {
		return nil, err
	}
	switch {
	case opt.Adopt:
		p.plan.Mode = "adopt"
		p.planAdopt(ad)
	default:
		p.plan.Mode = "sync"
		if opt.Users {
			p.checkUserIDs()
			p.planUsers()
		}
		// spec: UPGs made from users are planned in runs that sync users
		// (they need the AD users); a --groups run leaves them alone.
		userUPGs := opt.Users && p.cfg.UPGFrom() == config.UPGFromUsers
		if opt.Groups || userUPGs {
			p.checkGroupIDs(userUPGs)
		}
		if opt.Groups {
			p.planGroups()
		}
		if userUPGs {
			p.planUserUPGs()
		}
	}
	p.finish()
	return p.plan, nil
}

// adUser is an AD user with a mapped uid, mapped to its target form.
type adUser struct {
	obj      *model.ADObject
	attrs    map[string][]string // mapped target attributes
	uid      string
	dn       string // DN the entry should have
	disabled bool
	// gidFromUPG: the gidNumber in attrs came from the user's UPG group.
	gidFromUPG bool
}

// adGroup is a synced group, mapped to its target form: an AD group of the
// shared set or the UPG set, or a UPG made from a user (source.upg.from:
// users; obj is then the user, and its GUID keys the group's record).
type adGroup struct {
	obj   *model.ADObject
	attrs map[string][]string
	cn    string
	dn    string
	kind  model.RecordKind // GroupRecord (shared set) or UPGRecord (UPG set)
	// names are the attributes Dolly manages on the entry: the group
	// mapping's, or for a UPG made from a user only its RDN and gidNumber.
	names []string
}

// base is the target container of a group set.
func (p *planner) base(k model.RecordKind) string {
	if k == model.UPGRecord {
		return p.cfg.Target.UPGBase
	}
	return p.cfg.Target.GroupsBase
}

// section is where a group set's entry operations print.
func section(k model.RecordKind) Section {
	if k == model.UPGRecord {
		return SectionUPGs
	}
	return SectionGroups
}

// member is a desired group member.
type member struct{ dn, uid string }

type planner struct {
	cfg  *config.Config
	opt  Options
	plan *Plan

	userVals, groupVals   map[string]config.Value
	userAttrs, groupAttrs []string // sorted mapped attribute names
	memberMode, uidMode   bool
	placeholder           string
	// gid_from_upg: AD groups by lowercased name (DN order), and the names
	// whose duplicates were already reported.
	upgByName map[string][]upgGroup
	upgWarned map[string]bool
	upgName   config.Value

	// AD side
	byDN         map[string]*model.ADObject // DNKey -> object
	memberUsers  map[string]*adUser         // GUID -> users with a mapped uid (before dedup)
	validUsers   map[string]*adUser         // GUID -> users with all required attrs (before dedup)
	members      map[string]*adUser         // GUID -> users that can be group members (dedup winners)
	users        map[string]*adUser         // GUID -> managed user entries (dedup winners with all required attrs)
	groups       map[string]*adGroup        // GUID -> synced in-scope AD groups of both sets (dedup winners)
	userUPGs     map[string]*adGroup        // user GUID -> UPG made from the user (source.upg.from: users)
	groupMembers map[string][]*model.ADObject
	listed       map[string]bool   // GUIDs of the groups --only-groups names; nil plans all
	ignoredWhy   map[string]string // GUID -> why an object is not managed
	noEntry      map[string]string // GUID -> member user that gets no entry: "no uidNumber", "no valid gidNumber"
	unresolved   map[string]bool
	filtered     map[string]bool // DNKey -> in AD, but matching neither search filter
	filteredSeen map[string]bool // filtered members referenced by a synced group
	skipped      map[string]bool
	reported     map[string]bool // GUIDs already listed as ignored

	// working copy of the target, updated as operations are planned
	userEntries, groupEntries   map[string]*model.Entry  // DNKey -> entry
	userRecs, groupRecs         map[string]*model.Record // GUID -> record
	userRecBySee, groupRecBySee map[string]string        // DNKey(seeAlso) -> GUID
	existing                    *model.UserSet           // users found by targeted lookups (groups-only runs)
	entryUIDs                   map[string]bool          // lowercased uids of userEntries, built on first use

	removedPairs, addedPairs map[string]bool
	localRemovedPairs        map[string]bool    // local memberships removed by a prune
	byUserDN                 map[string]*adUser // built on first use in the groups phase

	// Indexes of the membership values and roleOccupants, built on first use
	// (see vals.go). They hold the current values once built.
	attrIdx map[valsKey]*vals
	occIdx  map[*model.Record]*vals

	scopes []scope // active dependency scopes, see deps.go
}

func newPlanner(ad *model.ADSnapshot, tgt *model.TargetSnapshot, recs *model.Records, cfg *config.Config, opt Options) (*planner, error) {
	p := &planner{
		cfg:          cfg,
		opt:          opt,
		plan:         &Plan{Users: opt.Users || opt.Adopt, Groups: opt.Groups || opt.Adopt, UPG: cfg.UPGFrom()},
		userVals:     map[string]config.Value{},
		groupVals:    map[string]config.Value{},
		memberMode:   cfg.Mapping.Groups.HasMember(),
		uidMode:      cfg.Mapping.Groups.HasMemberUID(),
		placeholder:  cfg.Target.EmptyGroupMember,
		byDN:         map[string]*model.ADObject{},
		memberUsers:  map[string]*adUser{},
		validUsers:   map[string]*adUser{},
		members:      map[string]*adUser{},
		users:        map[string]*adUser{},
		groups:       map[string]*adGroup{},
		userUPGs:     map[string]*adGroup{},
		groupMembers: map[string][]*model.ADObject{},
		ignoredWhy:   map[string]string{},
		noEntry:      map[string]string{},
		unresolved:   map[string]bool{},
		filtered:     map[string]bool{},
		filteredSeen: map[string]bool{},
		skipped:      map[string]bool{},
		reported:     map[string]bool{},
		userEntries:  map[string]*model.Entry{},
		groupEntries: map[string]*model.Entry{},
		userRecs:     map[string]*model.Record{},
		groupRecs:    map[string]*model.Record{},
		userRecBySee: map[string]string{}, groupRecBySee: map[string]string{},
		removedPairs: map[string]bool{}, addedPairs: map[string]bool{},
		localRemovedPairs: map[string]bool{},
		attrIdx:           map[valsKey]*vals{},
		occIdx:            map[*model.Record]*vals{},
		existing:          tgt.ExistingUsers,
	}
	for name, src := range cfg.Mapping.Users.Attributes {
		v, err := config.CompileValue(name, src)
		if err != nil {
			return nil, fmt.Errorf("mapping.users.attributes.%s: %w", name, err)
		}
		p.userVals[name] = v
	}
	for name, src := range cfg.Mapping.Groups.Attributes {
		v, err := config.CompileValue(name, src)
		if err != nil {
			return nil, fmt.Errorf("mapping.groups.attributes.%s: %w", name, err)
		}
		p.groupVals[name] = v
	}
	if g := cfg.Mapping.Users.GIDFromUPG; g != nil {
		v, err := config.CompileValue("group_name", g.GroupName)
		if err != nil || v.Tmpl == nil {
			return nil, fmt.Errorf("mapping.users.gid_from_upg.group_name: must be a Go template (%v)", err)
		}
		p.upgName = v
	}
	p.userAttrs = model.SortedKeys(p.userVals)
	p.groupAttrs = model.SortedKeys(p.groupVals)

	// Clone target entries so planning never mutates the caller's snapshot.
	// Config validation rejects users_base == groups_base; should an entry
	// still appear in both lists, one clone keeps both indexes consistent.
	clones := map[*model.Entry]*model.Entry{}
	clone := func(e *model.Entry) *model.Entry {
		if c, ok := clones[e]; ok {
			return c
		}
		c := e.Clone()
		clones[e] = c
		return c
	}
	for _, e := range tgt.Users {
		p.userEntries[model.MustDNKey(e.DN)] = clone(e)
	}
	for _, e := range tgt.Groups {
		p.groupEntries[model.MustDNKey(e.DN)] = clone(e)
	}
	for _, r := range recs.Users {
		if _, dup := p.userRecs[r.GUID]; dup {
			return nil, fmt.Errorf("two user ownership records for %s", r.GUID)
		}
		p.userRecs[r.GUID] = r.Clone()
		p.userRecBySee[model.MustDNKey(r.SeeAlso)] = r.GUID
		p.plan.Guard.OwnedUsers++
	}
	for _, r := range recs.Groups {
		if _, dup := p.groupRecs[r.GUID]; dup {
			return nil, fmt.Errorf("two group ownership records for %s", r.GUID)
		}
		p.groupRecs[r.GUID] = r.Clone()
		p.groupRecBySee[model.MustDNKey(r.SeeAlso)] = r.GUID
		p.plan.Guard.OwnedMemberships += len(r.Occupants)
	}
	p.plan.Counts.TargetUsers = len(tgt.Users)
	p.plan.Counts.TargetGroups = len(tgt.Groups) - tgt.UPGs
	p.plan.Counts.TargetUPGs = tgt.UPGs
	p.plan.TargetUsersRead = tgt.UsersRead
	p.plan.ADUsersRead = ad.UsersRead
	return p, nil
}

// prepare maps and validates AD objects, deduplicates names, flattens
// groups, and decides which users are managed.
func (p *planner) prepare(ad *model.ADSnapshot) error {
	objs := append([]*model.ADObject(nil), ad.Objects...)
	sort.Slice(objs, func(i, j int) bool { return model.MustDNKey(objs[i].DN) < model.MustDNKey(objs[j].DN) })
	for _, o := range objs {
		p.byDN[model.MustDNKey(o.DN)] = o
		if !o.InScope {
			p.plan.Counts.Followed++
		}
	}
	for _, dn := range ad.Unresolved {
		p.unresolved[model.MustDNKey(dn)] = true
	}
	for _, dn := range ad.Filtered {
		p.filtered[model.MustDNKey(dn)] = true
	}
	p.plan.Counts.ADUsers = ad.Count(model.KindUser)
	p.plan.Counts.ADGroups = ad.Count(model.KindGroup)
	for _, o := range objs {
		if o.UPG {
			p.plan.Counts.ADGroups--
			p.plan.Counts.ADUPGs++
		}
	}

	if p.cfg.Mapping.Users.GIDFromUPG != nil {
		p.indexUPGs(objs)
	}
	// spec: every user with a mapped uid can be a group member; only users
	// that also have every required attribute (uidNumber, gidNumber, ...)
	// get a user entry. A groups-only deployment therefore works with AD
	// users that have no Unix numbers at all.
	for _, o := range objs {
		if o.Kind != model.KindUser {
			continue
		}
		miss := o.Missing(p.cfg.Mapping.Users.Required)
		u, err := p.mapUser(o)
		switch {
		case errors.Is(err, errNoUID):
			why := "has no uid"
			if len(miss) > 0 {
				why = "missing required attribute " + strings.Join(miss, ", ")
			}
			p.ignoredWhy[o.GUID] = why
			if o.InScope {
				p.ignore(o, why)
			}
			continue
		case err != nil:
			p.ignoredWhy[o.GUID] = err.Error()
			p.reported[o.GUID] = true
			p.warn(WarnInvalid, o.DN, err.Error())
			continue
		}
		p.memberUsers[o.GUID] = u
		why := p.gidFromUPG(u)
		if why == "" {
			why = badIDs(u.attrs, "uidNumber", "gidNumber")
		}
		if l := noEntryLabel(miss, u.attrs, why); l != "" {
			p.noEntry[o.GUID] = l
		}
		if len(miss) > 0 {
			why = "missing required attribute " + strings.Join(miss, ", ")
		}
		if why != "" {
			p.ignoredWhy[o.GUID] = why
			if o.InScope {
				p.ignoreEntry(o)
			}
			continue
		}
		p.validUsers[o.GUID] = u
		if u.gidFromUPG && o.InScope && !p.onlyGroupMembers() && p.opt.OnlyGroups == nil { // else counted below for the managed users
			p.plan.Counts.GIDFromUPG++
		}
	}

	// Valid in-scope groups, deduplicated by cn.
	var cands []*adGroup
	for _, o := range objs {
		if o.Kind != model.KindGroup || !o.InScope {
			continue
		}
		if miss := o.Missing(p.cfg.Mapping.Groups.Required); len(miss) > 0 {
			p.ignoredWhy[o.GUID] = "missing required attribute " + strings.Join(miss, ", ")
			p.ignore(o, p.ignoredWhy[o.GUID])
			continue
		}
		kind := model.GroupRecord
		if o.UPG {
			kind = model.UPGRecord
		}
		g, err := p.mapGroup(o, kind)
		if err != nil {
			p.ignoredWhy[o.GUID] = err.Error()
			p.warn(WarnInvalid, o.DN, err.Error())
			continue
		}
		if why := badIDs(g.attrs, "gidNumber"); why != "" {
			p.ignoredWhy[o.GUID] = why
			p.ignore(o, why)
			continue
		}
		cands = append(cands, g)
	}
	// cn is unique per set: each set has its own target container.
	for _, g := range dedup(cands, func(g *adGroup) (string, string, string, int) {
		return string(g.kind) + "\x00" + g.cn, g.obj.GUID, g.dn, p.rank(p.groupRecs, p.groupRecBySee, g.obj.GUID, g.dn, true)
	}, func(loser, winner *adGroup) {
		p.ignoredWhy[loser.obj.GUID] = "duplicate cn " + loser.cn
		p.warn(WarnDuplicate, loser.obj.DN, fmt.Sprintf("cn %q is also used by %s, which wins", loser.cn, winner.obj.DN))
	}) {
		p.groups[g.obj.GUID] = g
	}
	if err := p.listGroups(); err != nil {
		return err
	}

	// Flatten every synced group. Users reached this way are members, and
	// the valid ones are managed, also when they are outside the users
	// search base. Duplicate uids are resolved once over both sets, so a
	// name means the same AD user as a member and as an entry.
	//
	// spec: with only_group_members, only the valid members of the shared
	// set get user entries: in-scope users are not managed for being in the
	// users base, and a member of a UPG only stays without an entry.
	only := p.onlyGroupMembers()
	byGUID := map[string]*adUser{}
	for guid, u := range p.validUsers {
		if u.obj.InScope && !only {
			byGUID[guid] = u
		}
	}
	shared := map[string]bool{} // GUIDs of members of the shared set
	inList := map[string]bool{} // GUIDs of members of the --only-groups groups
	for _, guid := range model.SortedKeys(p.groups) {
		ms := p.flatten(p.groups[guid].obj, false)
		p.groupMembers[guid] = ms
		for _, m := range ms {
			byGUID[m.GUID] = p.memberUsers[m.GUID]
			if p.groups[guid].kind == model.GroupRecord {
				shared[m.GUID] = true
			}
			if p.listed[guid] {
				inList[m.GUID] = true
			}
		}
	}
	var ucands []*adUser
	for _, guid := range model.SortedKeys(byGUID) {
		ucands = append(ucands, byGUID[guid])
	}
	for _, u := range dedup(ucands, func(u *adUser) (string, string, string, int) {
		return u.uid, u.obj.GUID, u.dn, p.rank(p.userRecs, p.userRecBySee, u.obj.GUID, u.dn, u.obj.InScope)
	}, func(loser, winner *adUser) {
		p.ignoredWhy[loser.obj.GUID] = "duplicate uid " + loser.uid
		p.warn(WarnDuplicate, loser.obj.DN, fmt.Sprintf("uid %q is also used by %s, which wins", loser.uid, winner.obj.DN))
	}) {
		p.members[u.obj.GUID] = u
		// spec: with --only-groups, only the members of the listed groups
		// are managed users in this run.
		if p.validUsers[u.obj.GUID] != nil && (!only || shared[u.obj.GUID]) && (p.listed == nil || inList[u.obj.GUID]) {
			p.users[u.obj.GUID] = u
			if (only || p.listed != nil) && u.gidFromUPG {
				p.plan.Counts.GIDFromUPG++
			}
		}
	}
	// Only runs that plan user UPGs make them, so a --groups run never
	// lists their warnings.
	if p.cfg.UPGFrom() == config.UPGFromUsers && (p.opt.Users || p.opt.Adopt) {
		p.makeUserUPGs()
	}
	p.plan.Counts.UnresolvedMembers = len(p.unresolved)
	p.plan.Counts.FilteredMembers = len(p.filteredSeen)
	p.plan.Counts.SkippedMembers = len(p.skipped)
	return nil
}

// listGroups resolves Options.OnlyGroups to the synced groups (either set)
// whose sAMAccountName matches, ignoring case. A name without a match is an
// error: the group is not in scope, is filtered out, or is ignored.
func (p *planner) listGroups() error {
	if p.opt.OnlyGroups == nil {
		return nil
	}
	want := map[string]bool{}
	for _, n := range p.opt.OnlyGroups {
		if n == "" {
			return errors.New("--only-groups: empty group name")
		}
		want[strings.ToLower(n)] = true
	}
	if len(want) == 0 {
		return errors.New("--only-groups: no group names")
	}
	p.listed = map[string]bool{}
	found := map[string]bool{}
	for guid, g := range p.groups {
		if n := strings.ToLower(first(g.obj.Get("sAMAccountName"))); want[n] {
			p.listed[guid], found[n] = true, true
		}
	}
	var unknown []string
	for _, n := range model.SortedKeys(want) {
		if !found[n] {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("--only-groups: no synced AD group has the sAMAccountName %s (not in scope, filtered out, or ignored for a missing or invalid attribute; use --dry-run -v to see the ignored entries)", strings.Join(unknown, ", "))
	}
	p.plan.OnlyGroups = len(p.listed)
	return nil
}

// rank orders duplicate candidates: the one that already owns the target
// entry wins, then any with a record, then in-scope objects.
//
// spec: "the first one wins" for duplicate uids, but AD returns objects in
// no stable order. Dolly prefers the current owner so a duplicate never
// takes over an existing entry, then falls back to the lowest DN.
func (p *planner) rank(recs map[string]*model.Record, bySee map[string]string, guid, dn string, inScope bool) int {
	r := 0
	if rec := recs[guid]; rec != nil {
		r += 2
		if bySee[model.MustDNKey(dn)] == guid {
			r += 4
		}
	}
	if inScope {
		r++
	}
	return r
}

// dedup keeps one candidate per case-insensitive name: highest rank, then
// lowest DN. Losers are reported through lost.
func dedup[T any](cands []T, key func(T) (name, guid, dn string, rank int), lost func(loser, winner T)) []T {
	byName := map[string][]T{}
	for _, c := range cands {
		n, _, _, _ := key(c)
		byName[strings.ToLower(n)] = append(byName[strings.ToLower(n)], c)
	}
	var out []T
	for _, n := range model.SortedKeys(byName) {
		list := byName[n]
		sort.SliceStable(list, func(i, j int) bool {
			_, _, di, ri := key(list[i])
			_, _, dj, rj := key(list[j])
			if ri != rj {
				return ri > rj
			}
			return model.MustDNKey(di) < model.MustDNKey(dj)
		})
		out = append(out, list[0])
		for _, l := range list[1:] {
			lost(l, list[0])
		}
	}
	return out
}

// flatten returns the users that are members of g, directly or through
// nested groups (if flatten_nested). A visited set guards against cycles.
// In strict mode only valid users and valid groups count, and invalid
// ones are reported as ignored. In loose mode (adopt) every user with a uid
// and every group is followed, mirroring what ad2openldap wrote.
func (p *planner) flatten(g *model.ADObject, loose bool) []*model.ADObject {
	visited := map[string]bool{model.MustDNKey(g.DN): true}
	seen := map[string]bool{}
	var out []*model.ADObject
	var walk func(*model.ADObject)
	walk = func(grp *model.ADObject) {
		for _, m := range grp.Members {
			k, err := model.DNKey(m)
			if err != nil {
				if !loose {
					p.unresolved["\x00"+m] = true
				}
				continue
			}
			o := p.byDN[k]
			switch {
			case o == nil && p.filtered[k]:
				if !loose {
					p.filteredSeen[k] = true
				}
			case o == nil:
				if !loose {
					p.unresolved[k] = true
				}
			case o.Kind == model.KindUser:
				ok := p.memberUsers[o.GUID] != nil
				if loose {
					ok = p.looseUID(o) != ""
				} else if !ok && p.ignoredWhy[o.GUID] != "" {
					p.ignore(o, p.ignoredWhy[o.GUID])
				} else if ok && p.validUsers[o.GUID] == nil {
					p.ignoreEntry(o)
				}
				if ok && !seen[o.GUID] {
					seen[o.GUID] = true
					out = append(out, o)
				}
			case o.Kind == model.KindGroup && o.UPG && !g.UPG:
				// spec: an AD UPG is never flattened into a shared group;
				// it counts as a skipped non-user member.
				if !loose {
					p.skipped[k] = true
				}
			case o.Kind == model.KindGroup:
				if !p.cfg.Mapping.Groups.FlattenNested || visited[k] {
					continue
				}
				if !loose {
					if why := p.groupProblem(o); why != "" {
						p.ignore(o, why+"; not flattened into "+g.DN)
						continue
					}
				}
				visited[k] = true
				walk(o)
			default:
				if !loose {
					p.skipped[k] = true
				}
			}
		}
	}
	walk(g)
	sort.Slice(out, func(i, j int) bool { return out[i].GUID < out[j].GUID })
	return out
}

// groupProblem returns why a group can't be used (a missing required
// attribute or an invalid gidNumber), or "".
func (p *planner) groupProblem(o *model.ADObject) string {
	if miss := o.Missing(p.cfg.Mapping.Groups.Required); len(miss) > 0 {
		return "missing required attribute " + strings.Join(miss, ", ")
	}
	if attrs, err := p.mapAttrs(o, p.groupVals, p.groupAttrs); err == nil {
		return badIDs(attrs, "gidNumber")
	}
	return ""
}

// maxID is the largest valid uid or gid: Linux uid_t and gid_t are
// unsigned 32-bit, and 4294967295 is reserved ((uid_t)-1).
const maxID = 4294967294

// badIDs checks mapped ID attributes Dolly would write. It returns why one
// is invalid (not a single integer from 0 to maxID), or "". A missing
// attribute is the required list's business, not this check's.
//
// spec: an entry with an invalid uidNumber or gidNumber is ignored and
// listed once, like one missing a required attribute (AD may hold values
// such as 11-digit university IDs that no Unix system can use).
func badIDs(attrs map[string][]string, names ...string) string {
	for _, n := range names {
		var vs []string
		for k, v := range attrs {
			if strings.EqualFold(k, n) {
				vs = v
			}
		}
		switch {
		case len(vs) == 0:
			continue
		case len(vs) > 1:
			return fmt.Sprintf("%s has %d values, want one", n, len(vs))
		}
		if v, err := strconv.ParseUint(vs[0], 10, 64); err != nil || v > maxID {
			return fmt.Sprintf("%s %q is not a valid ID (an integer from 0 to %d)", n, vs[0], uint64(maxID))
		}
	}
	return ""
}

// noEntryLabel names what a member user lacks for its own entry, for the
// members-skipped summary: the missing AD attributes, else the invalid ID
// (why is the badIDs or gid_from_upg result). "" when nothing lacks.
func noEntryLabel(miss []string, attrs map[string][]string, why string) string {
	switch {
	case len(miss) > 0:
		return "no " + strings.Join(miss, " and ")
	case why == "":
		return ""
	case badIDs(attrs, "uidNumber") != "":
		return "no valid uidNumber"
	}
	return "no valid gidNumber" // a bad gidNumber, or none from gid_from_upg
}

// upgGroup is an AD group that can give a user its gidNumber.
type upgGroup struct {
	obj *model.ADObject
	gid string // the group's mapped gidNumber
}

// indexUPGs indexes the in-scope AD groups that pass the group mapping
// (required attributes, a gidNumber) by lowercased name, in DN order: the
// UPG set with source.upg.from: ad, otherwise the shared set.
func (p *planner) indexUPGs(objs []*model.ADObject) {
	p.upgByName, p.upgWarned = map[string][]upgGroup{}, map[string]bool{}
	fromAD := p.cfg.UPGFrom() == config.UPGFromAD
	for _, o := range objs {
		if o.Kind != model.KindGroup || !o.InScope || o.UPG != fromAD || len(o.Missing(p.cfg.Mapping.Groups.Required)) > 0 {
			continue
		}
		name := first(o.Get("name"))
		g, err := p.mapGroup(o, model.GroupRecord)
		if name == "" || err != nil {
			continue
		}
		gid := first(attrFold(g.attrs, "gidNumber"))
		if gid == "" {
			continue
		}
		k := strings.ToLower(name)
		p.upgByName[k] = append(p.upgByName[k], upgGroup{o, gid})
	}
}

// gidFromUPG applies mapping.users.gid_from_upg to u: it sets u's gidNumber
// from the AD group named by group_name when the user has no valid one
// (when: missing) or whenever the group exists (when: always). It returns
// why the user has no usable gidNumber, or "".
func (p *planner) gidFromUPG(u *adUser) string {
	g := p.cfg.Mapping.Users.GIDFromUPG
	if g == nil {
		return ""
	}
	key := "gidNumber"
	for _, a := range p.userAttrs {
		if strings.EqualFold(a, key) {
			key = a
		}
	}
	own := u.attrs[key]
	ownOK := len(own) > 0 && badIDs(map[string][]string{key: own}, key) == ""
	if ownOK && g.When == config.GIDWhenMissing {
		return ""
	}
	data := map[string]string{}
	for k, v := range u.obj.Attrs {
		if len(v) > 0 {
			data[k] = v[0]
		}
	}
	data["uid"] = u.uid
	var b bytes.Buffer
	if err := p.upgName.Tmpl.Execute(&b, data); err != nil {
		return "gid_from_upg.group_name: " + err.Error()
	}
	name := strings.TrimSpace(b.String())
	cands := p.upgByName[strings.ToLower(name)]
	switch {
	case len(cands) == 0 && ownOK:
		return "" // when: always, but no group: the user's own value stays
	case len(cands) == 0 && len(own) == 0:
		return fmt.Sprintf("has no gidNumber, and no AD group is named %q (gid_from_upg)", name)
	case len(cands) == 0:
		return fmt.Sprintf("%s, and no AD group is named %q (gid_from_upg)", badIDs(map[string][]string{key: own}, key), name)
	}
	if len(cands) > 1 && !p.upgWarned[strings.ToLower(name)] {
		p.upgWarned[strings.ToLower(name)] = true
		for _, c := range cands[1:] {
			p.warn(WarnDuplicate, c.obj.DN, fmt.Sprintf("another AD group is also named %q; gid_from_upg uses the first by DN, %s", name, cands[0].obj.DN))
		}
	}
	c := cands[0]
	if why := badIDs(map[string][]string{key: {c.gid}}, key); why != "" {
		return fmt.Sprintf("gets its gidNumber from AD group %s, but %s", c.obj.DN, why)
	}
	u.attrs[key] = []string{c.gid}
	u.gidFromUPG = true
	return ""
}

func attrFold(attrs map[string][]string, name string) []string {
	for k, v := range attrs {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return nil
}

// looseUID returns the uid an AD user would have on the target, ignoring
// the required-attribute rule (for adopt).
func (p *planner) looseUID(o *model.ADObject) string {
	if u := p.memberUsers[o.GUID]; u != nil {
		return u.uid
	}
	attrs, err := p.mapAttrs(o, p.userVals, p.userAttrs)
	if err != nil {
		return ""
	}
	return first(attrs[p.cfg.Mapping.Users.RDN])
}

// errNoUID means the mapped uid (or RDN) is empty: the AD user lacks the
// attribute uid is mapped from and can't be a member or an entry.
var errNoUID = errors.New("mapped uid is empty")

func (p *planner) mapUser(o *model.ADObject) (*adUser, error) {
	attrs, err := p.mapAttrs(o, p.userVals, p.userAttrs)
	if err != nil {
		return nil, err
	}
	rdn := first(attrs[p.cfg.Mapping.Users.RDN])
	if rdn == "" || first(attrs["uid"]) == "" {
		return nil, errNoUID
	}
	return &adUser{obj: o, attrs: attrs, uid: rdn, dn: model.BuildDN(p.cfg.Mapping.Users.RDN, rdn, p.cfg.Target.UsersBase), disabled: o.Disabled()}, nil
}

func (p *planner) mapGroup(o *model.ADObject, kind model.RecordKind) (*adGroup, error) {
	attrs, err := p.mapAttrs(o, p.groupVals, p.groupAttrs)
	if err != nil {
		return nil, err
	}
	cn := first(attrs[p.cfg.Mapping.Groups.RDN])
	if cn == "" {
		return nil, fmt.Errorf("mapped %s is empty", p.cfg.Mapping.Groups.RDN)
	}
	return &adGroup{obj: o, attrs: attrs, cn: cn, dn: model.BuildDN(p.cfg.Mapping.Groups.RDN, cn, p.base(kind)), kind: kind, names: p.groupAttrs}, nil
}

// makeUserUPGs makes the UPG of every managed user (source.upg.from:
// users): cn (the group RDN) = the uid, gidNumber = the user's gidNumber
// (after gid_from_upg), and the user as its only member. The group is keyed
// by the user's objectGUID, so a uid rename renames the group.
func (p *planner) makeUserUPGs() {
	rdn, from := p.cfg.Mapping.Groups.RDN, p.cfg.Source.UPG.GIDAttr()
	for _, guid := range model.SortedKeys(p.users) {
		u := p.users[guid]
		gid := attrFold(u.attrs, from)
		if why := badIDs(map[string][]string{from: gid}, from); why != "" || len(gid) == 0 {
			if why == "" {
				why = from + " is missing"
			}
			p.warn(WarnInvalid, u.obj.DN, "no user private group: "+why)
			continue
		}
		obj := &model.ADObject{GUID: guid, DN: u.obj.DN, Kind: model.KindGroup, InScope: true}
		p.userUPGs[guid] = &adGroup{obj: obj, cn: u.uid, dn: model.BuildDN(rdn, u.uid, p.cfg.Target.UPGBase), kind: model.UPGRecord,
			attrs: map[string][]string{rdn: {u.uid}, "gidNumber": gid}, names: []string{rdn, "gidNumber"}}
		p.groupMembers[guid] = []*model.ADObject{u.obj}
	}
}

// mapAttrs applies the attribute mapping. Plain names copy all values;
// templates get the first value of each AD attribute and yield one value
// (none if empty). IA5 attributes are transliterated to ASCII.
func (p *planner) mapAttrs(o *model.ADObject, vals map[string]config.Value, names []string) (map[string][]string, error) {
	data := make(map[string]string, len(o.Attrs))
	for k, v := range o.Attrs {
		if len(v) > 0 {
			data[k] = v[0]
		}
	}
	out := map[string][]string{}
	for _, name := range names {
		v := vals[name]
		var vs []string
		if v.Tmpl != nil {
			var b bytes.Buffer
			if err := v.Tmpl.Execute(&b, data); err != nil {
				return nil, fmt.Errorf("mapping %s: %v", name, err)
			}
			if s := b.String(); strings.TrimSpace(s) != "" {
				vs = []string{s}
			}
		} else {
			for _, x := range o.Get(v.Attr) {
				if x != "" {
					vs = append(vs, x)
				}
			}
		}
		if model.IsIA5(name) {
			for i := range vs {
				vs[i] = model.ToASCII(vs[i])
			}
		}
		if len(vs) > 0 {
			out[name] = vs
		}
	}
	return out, nil
}

// containers plans the missing bases (parents first) and state_base's
// record containers. A real run creates the bases before reading
// (target.EnsureBases), so only a dry run plans them here.
func (p *planner) containers(t *model.TargetSnapshot) error {
	add := func(name, dn string, allowCN bool, reason string) error {
		attr, val, _ := model.RDN(dn)
		class, err := model.ContainerClass(name, dn, allowCN)
		if err != nil {
			return err
		}
		p.emit(Op{Kind: CreateContainer, Section: SectionContainers, DN: dn,
			Attrs:  []Attribute{{"objectClass", []string{class}}, {attr, []string{val}}},
			Reason: reason})
		return nil
	}
	tb := p.cfg.Target
	type base struct {
		name, dn string
		missing  bool
	}
	bases := []base{{"users_base", tb.UsersBase, t.MissingUsersBase}, {"groups_base", tb.GroupsBase, t.MissingGroupsBase}, {"state_base", tb.StateBase, !t.HasStateBase}}
	if tb.UPGBase != "" {
		bases = append(bases, base{"upg_base", tb.UPGBase, t.MissingUPGBase})
	}
	sort.SliceStable(bases, func(i, j int) bool { return model.DNDepth(bases[i].dn) < model.DNDepth(bases[j].dn) })
	for _, b := range bases {
		if !b.missing {
			continue
		}
		reason := b.name + " is missing"
		if b.name == "state_base" {
			reason = "Dolly's state container is missing"
		}
		if err := add(b.name, b.dn, b.name == "state_base", reason); err != nil {
			return err
		}
	}
	sb := tb.StateBase
	if !t.HasUserRecords {
		add("record container", model.RecordsBase(sb, model.UserRecord), false, "Dolly's state container is missing")
	}
	if !t.HasGroupRecords {
		add("record container", model.RecordsBase(sb, model.GroupRecord), false, "Dolly's state container is missing")
	}
	if tb.UPGBase != "" && !t.HasUPGRecords {
		add("record container", model.RecordsBase(sb, model.UPGRecord), false, "Dolly's state container is missing")
	}
	return nil
}

func (p *planner) finish() {
	g := &p.plan.Guard
	g.ADUsers, g.ADGroups = p.plan.Counts.ADUsers, p.plan.Counts.ADGroups
	g.ADUPGs, g.UPGFromAD = p.plan.Counts.ADUPGs, p.cfg.UPGFrom() == config.UPGFromAD
	g.MembershipRemovals = len(p.removedPairs)
	g.LocalRemovals = len(p.localRemovedPairs)
	g.MaxDeleteMin = p.cfg.Sync.MaxDeleteMin
	g.MaxDeletePercent = p.cfg.Sync.MaxDeletePercent
	g.UsersRead = p.plan.ADUsersRead
	if p.onlyGroupMembers() {
		// The zero-users check counts the users found through the groups.
		g.OnlyGroupMembers, g.UsersRead, g.ADUsers = true, true, len(p.users)
	}
	if !p.opt.Adopt {
		g.evaluate()
	}
	order := map[WarningKind]int{WarnConflict: 0, WarnIDChanged: 1, WarnDuplicateID: 2, WarnDuplicate: 3, WarnInvalid: 4, WarnIgnored: 5, WarnPending: 6}
	sort.SliceStable(p.plan.Warnings, func(i, j int) bool {
		a, b := p.plan.Warnings[i], p.plan.Warnings[j]
		if order[a.Kind] != order[b.Kind] {
			return order[a.Kind] < order[b.Kind]
		}
		return strings.ToLower(a.Subject) < strings.ToLower(b.Subject)
	})
	sort.SliceStable(p.plan.MissingMembers, func(i, j int) bool {
		a, b := p.plan.MissingMembers[i], p.plan.MissingMembers[j]
		if ka, kb := model.MustDNKey(a.Group), model.MustDNKey(b.Group); ka != kb {
			return ka < kb
		}
		if la, lb := strings.ToLower(a.UID), strings.ToLower(b.UID); la != lb {
			return la < lb
		}
		return a.DN < b.DN
	})
	for _, w := range p.plan.Warnings {
		if w.Kind == WarnIgnored {
			p.plan.Counts.IgnoredEntries++
		}
	}
}

// evaluate applies the mass-deletion guard: a removal count trips it when
// it exceeds both max_delete_min and max_delete_percent of what Dolly owns.
// AD returning no users or no groups trips it too (no users only when the
// users base was read; a groups-only run doesn't read it; with
// only_group_members, no users means no group member gets a user entry). Local memberships
// removed by a prune (LocalRemovals) are reported but don't count: Dolly
// doesn't own them, so they are no part of the percentage's denominator.
func (g *Guard) evaluate() {
	check := func(what string, n, owned int) {
		if n > g.MaxDeleteMin && float64(n)*100 > g.MaxDeletePercent*float64(owned) {
			g.Reasons = append(g.Reasons, fmt.Sprintf("%d %s removals exceed max_delete_min (%d) and max_delete_percent (%g%% of %d owned)",
				n, what, g.MaxDeleteMin, g.MaxDeletePercent, owned))
		}
	}
	check("membership", g.MembershipRemovals, g.OwnedMemberships)
	check("user", g.UserRemovals, g.OwnedUsers)
	switch {
	case g.UsersRead && g.ADUsers == 0 && g.OnlyGroupMembers:
		g.Reasons = append(g.Reasons, "no member of the synced groups can get a user entry (only_group_members)")
	case g.UsersRead && g.ADUsers == 0:
		g.Reasons = append(g.Reasons, "AD returned no users")
	}
	if g.ADGroups == 0 {
		g.Reasons = append(g.Reasons, "AD returned no groups")
	}
	if g.UPGFromAD && g.ADUPGs == 0 {
		g.Reasons = append(g.Reasons, "AD returned no user private groups")
	}
	g.Tripped = len(g.Reasons) > 0
}

// --- warnings ---

func (p *planner) warn(k WarningKind, subject, msg string) {
	p.plan.Warnings = append(p.plan.Warnings, Warning{Kind: k, Subject: subject, Message: msg})
}

func (p *planner) ignore(o *model.ADObject, why string) {
	if p.reported[o.GUID] {
		return
	}
	p.reported[o.GUID] = true
	p.warn(WarnIgnored, o.DN, fmt.Sprintf("%s %s", o.Kind, why))
}

func (p *planner) conflict(dn, msg string) { p.warn(WarnConflict, dn, msg) }

// ignoreEntry lists, in runs that manage user entries, a user that can be a
// group member but lacks a required attribute for its own entry.
func (p *planner) ignoreEntry(o *model.ADObject) {
	if p.plan.Users {
		p.ignore(o, p.ignoredWhy[o.GUID]+"; no user entry is managed for it (it can still be a group member)")
	}
}

// --- ID checks ---

// checkUserIDs reports duplicate uidNumbers among managed users and
// against local target entries. Duplicates never block the run.
func (p *planner) checkUserIDs() {
	nums := map[string][]string{}
	own := map[string]bool{}
	for _, u := range p.sortedUsers() {
		n := first(u.attrs["uidNumber"])
		if n != "" {
			nums[n] = append(nums[n], u.uid)
		}
		own[model.MustDNKey(u.dn)] = true
	}
	for k := range p.userRecBySee {
		own[k] = true
	}
	for _, k := range model.SortedKeys(p.userEntries) {
		e := p.userEntries[k]
		if n := e.First("uidNumber"); !own[k] && nums[n] != nil {
			nums[n] = append(nums[n], "local "+e.DN)
		}
	}
	for _, n := range model.SortedKeys(nums) {
		if len(nums[n]) > 1 {
			p.warn(WarnDuplicateID, "uidNumber "+n, "used by "+strings.Join(nums[n], ", "))
		}
	}
}

// checkGroupIDs is checkUserIDs for group gidNumbers, across both sets;
// with userUPGs it includes the UPGs made from users.
func (p *planner) checkGroupIDs(userUPGs bool) {
	nums := map[string][]string{}
	own := map[string]bool{}
	groups := p.sortedGroups()
	if userUPGs {
		for _, guid := range model.SortedKeys(p.userUPGs) {
			groups = append(groups, p.userUPGs[guid])
		}
	}
	for _, g := range groups {
		name := g.cn
		if g.kind == model.UPGRecord {
			name = "user private group " + g.cn
		}
		if n := first(g.attrs["gidNumber"]); n != "" {
			nums[n] = append(nums[n], name)
		}
		own[model.MustDNKey(g.dn)] = true
	}
	for k := range p.groupRecBySee {
		own[k] = true
	}
	for _, k := range model.SortedKeys(p.groupEntries) {
		e := p.groupEntries[k]
		if n := e.First("gidNumber"); !own[k] && nums[n] != nil {
			nums[n] = append(nums[n], "local "+e.DN)
		}
	}
	for _, n := range model.SortedKeys(nums) {
		if len(nums[n]) > 1 {
			p.warn(WarnDuplicateID, "gidNumber "+n, "used by "+strings.Join(nums[n], ", "))
		}
	}
}

// --- helpers ---

func (p *planner) sortedUsers() []*adUser {
	out := make([]*adUser, 0, len(p.users))
	for _, u := range p.users {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].uid), strings.ToLower(out[j].uid)
		if a != b {
			return a < b
		}
		return out[i].obj.GUID < out[j].obj.GUID
	})
	return out
}

func (p *planner) sortedGroups() []*adGroup {
	out := make([]*adGroup, 0, len(p.groups))
	for _, g := range p.groups {
		out = append(out, g)
	}
	sortGroups(out)
	return out
}

// sortGroups orders groups by set (shared first), cn, then GUID.
func sortGroups(out []*adGroup) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].kind != out[j].kind {
			return out[i].kind == model.GroupRecord
		}
		a, b := strings.ToLower(out[i].cn), strings.ToLower(out[j].cn)
		if a != b {
			return a < b
		}
		return out[i].obj.GUID < out[j].obj.GUID
	})
}

// entryIndex returns the working entries and seeAlso index for a record kind.
func (p *planner) entryIndex(k model.RecordKind) (map[string]*model.Entry, map[string]string) {
	if k != model.UserRecord {
		return p.groupEntries, p.groupRecBySee
	}
	return p.userEntries, p.userRecBySee
}

// findManaged returns the target entry a record points to: at its seeAlso,
// or, after an interrupted rename, at a renaming-from DN. A renaming-from DN
// is accepted only when nothing exists at seeAlso and no other record
// claims that DN, so a stale note never makes a local entry (or another
// record's entry) look managed.
func (p *planner) findManaged(rec *model.Record) *model.Entry {
	entries, bySee := p.entryIndex(rec.Kind)
	if e := entries[model.MustDNKey(rec.SeeAlso)]; e != nil {
		return e
	}
	for _, from := range rec.NoteValues(model.NoteRenamingFrom) {
		k := model.MustDNKey(from)
		if owner := bySee[k]; owner != "" && owner != rec.GUID {
			continue
		}
		if e := entries[k]; e != nil {
			return e
		}
	}
	return nil
}

// oldDNs lists the DNs other entries may still use for a managed entry
// that should now be at dn: renaming-from notes, the record's seeAlso, and
// the entry's current DN. An old DN where a target entry exists that isn't
// the managed entry cur, or that another record claims, is dropped and
// reported as a conflict: after a stale renaming-from note (a crash before
// the note was cleared), the name may since have been reused by a local
// entry, whose memberships must never be renamed.
func (p *planner) oldDNs(rec *model.Record, cur *model.Entry, dn string) []string {
	entries, bySee := p.entryIndex(rec.Kind)
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		if s == "" || model.DNExact(s, dn) || seen[s] {
			return
		}
		seen[s] = true
		k := model.MustDNKey(s)
		if e := entries[k]; e != nil && e != cur {
			p.conflict(s, fmt.Sprintf("record %s still lists this DN as renaming-from, but the entry here isn't the one Dolly manages for it; its values are left alone and the note is dropped", rec.GUID))
			return
		}
		if owner := bySee[k]; owner != "" && owner != rec.GUID {
			p.conflict(s, fmt.Sprintf("record %s still lists this DN as renaming-from, but it belongs to record %s; its values are left alone and the note is dropped", rec.GUID, owner))
			return
		}
		out = append(out, s)
	}
	for _, from := range rec.NoteValues(model.NoteRenamingFrom) {
		add(from)
	}
	add(rec.SeeAlso)
	if cur != nil {
		add(cur.DN)
	}
	return out
}

func first(v []string) string {
	if len(v) > 0 {
		return v[0]
	}
	return ""
}

func sameValues(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// findDN returns the stored value of a membership attribute equal to dn
// (DN matching), or "".
func (p *planner) findDN(e *model.Entry, attr, dn string) string {
	return p.attrVals(e, attr).lookupDN(dn)
}

// findExact returns value if a membership attribute holds it exactly
// (memberUid uses caseExactIA5Match), or "".
func (p *planner) findExact(e *model.Entry, attr, value string) string {
	return p.attrVals(e, attr).first(value)
}

func pairKey(group, userDN string) string {
	return model.MustDNKey(group) + "|" + model.MustDNKey(userDN)
}
