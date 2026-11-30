package planner

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

var sectionOrder = []Section{SectionContainers, SectionUsers, SectionGroups, SectionUPGs, SectionMemberships, SectionRecords}

// warningOrder is the order of the WarningKind constants, for the
// Warnings count line.
var warningOrder = []WarningKind{WarnIgnored, WarnConflict, WarnDuplicate, WarnDuplicateID, WarnIDChanged, WarnPending, WarnInvalid}

var symbols = map[Kind]string{
	CreateContainer: "+", AddEntry: "+", AddMember: "+", AddPlaceholder: "+", AddRecord: "+",
	ModifyEntry: "~", UpdateRecord: "~", RenameMember: ">", ModRDN: ">",
	DeleteEntry: "-", DeleteMember: "-", DeletePlaceholder: "-", DeleteRecord: "-",
}

// Print writes a readable plan: operations grouped by section with their
// reasons, then warnings, the guard, and the summary counts. Each operation
// shows its step number, the order a real run applies them in. Without
// Verbose, only the Containers section and the non-ignored warnings are
// listed, and hints name the hidden counts.
func (p *Plan) Print(w io.Writer) {
	phases := []string{}
	if p.Users {
		phases = append(phases, "users")
	}
	if p.Groups {
		phases = append(phases, "groups")
	}
	c := p.Counts
	fmt.Fprintf(w, "Plan: dolly %s (%s)\n", p.Mode, strings.Join(phases, " and "))
	if p.ADUsersRead {
		fmt.Fprintf(w, "AD: %d users, %d groups in scope; %d out-of-scope objects followed; %d unresolved, %d filtered, and %d non-user members skipped\n",
			c.ADUsers, c.ADGroups, c.Followed, c.UnresolvedMembers, c.FilteredMembers, c.SkippedMembers)
	} else {
		fmt.Fprintf(w, "AD: %d groups in scope; users base not read, %d members fetched by DN; %d unresolved, %d filtered, and %d non-user members skipped\n",
			c.ADGroups, c.Followed, c.UnresolvedMembers, c.FilteredMembers, c.SkippedMembers)
	}
	if p.OnlyGroups > 0 {
		fmt.Fprintf(w, "Groups: only %d listed (--only-groups); nothing else is treated as gone\n", p.OnlyGroups)
	}
	if p.Guard.MembersOnly {
		fmt.Fprintf(w, "Users: only group members (%d found by DN lookup)\n", p.Guard.ADUsers)
	}
	switch p.UPG {
	case "ad":
		fmt.Fprintf(w, "AD: %d user private groups (upg.from: ad)\n", c.ADUPGs)
	case "users":
		fmt.Fprintf(w, "AD: user private groups are made from the synced users (upg.from: users); a run that syncs users syncs them\n")
	}
	users := fmt.Sprintf("%d user entries", c.TargetUsers)
	if !p.TargetUsersRead {
		users = "users_base not read"
	}
	upgs := ""
	if p.UPG != "" {
		upgs = fmt.Sprintf(", %d user private group entries", c.TargetUPGs)
	}
	fmt.Fprintf(w, "Target: %s, %d group entries%s; Dolly owns %d users and %d memberships\n",
		users, c.TargetGroups, upgs, p.Guard.OwnedUsers, p.Guard.OwnedMemberships)

	hidden := 0
	for _, sec := range sectionOrder {
		if !p.Verbose && sec != SectionContainers {
			for _, op := range p.Ops {
				if op.Section == sec {
					hidden++
				}
			}
			continue
		}
		var steps []int
		for i, op := range p.Ops {
			if op.Section == sec {
				steps = append(steps, i)
			}
		}
		if len(steps) == 0 {
			continue
		}
		width := len(fmt.Sprint(len(p.Ops)))
		fmt.Fprintf(w, "\n%s (%d)\n", sec, len(steps))
		for _, i := range steps {
			op := p.Ops[i]
			fmt.Fprintf(w, "  %*d %s %s\n", width, i+1, symbols[op.Kind], describe(op))
			if op.Reason != "" {
				fmt.Fprintf(w, "  %*s     %s\n", width, "", op.Reason)
			}
		}
	}
	if len(p.Ops) == 0 {
		fmt.Fprintf(w, "\nNo changes.\n")
	}
	if hidden > 0 {
		other := "" // the Containers ops above are counted in the Summary too
		if hidden < len(p.Ops) {
			other = " other"
		}
		fmt.Fprintf(w, "\n(use -v to list the%s %d operations)\n", other, hidden)
	}

	switch {
	case len(p.Warnings) == 0:
	case p.Verbose:
		fmt.Fprintf(w, "\nWarnings (%d)\n", len(p.Warnings))
		for _, x := range p.Warnings {
			fmt.Fprintf(w, "  %-12s %s: %s\n", x.Kind, x.Subject, x.Message)
		}
	default:
		// id-changed is listed always: it is applied in this run, so a later -v can't show it.
		n := map[WarningKind]int{}
		var changed []Warning
		for _, x := range p.Warnings {
			if x.Kind == WarnIDChanged {
				changed = append(changed, x)
			} else {
				n[x.Kind]++
			}
		}
		if len(changed) > 0 {
			fmt.Fprintf(w, "\nID changes (%d)\n", len(changed))
			for _, x := range changed {
				fmt.Fprintf(w, "  %-12s %s: %s\n", x.Kind, x.Subject, x.Message)
			}
		}
		var parts []string
		for _, k := range warningOrder {
			if n[k] > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", n[k], k))
				delete(n, k)
			}
		}
		var rest []string // a kind missing from warningOrder still gets counted
		for k := range n {
			rest = append(rest, string(k))
		}
		sort.Strings(rest)
		for _, k := range rest {
			parts = append(parts, fmt.Sprintf("%d %s", n[WarningKind(k)], k))
		}
		if len(parts) > 0 {
			fmt.Fprintf(w, "\nWarnings: %s (use -v to list them)\n", strings.Join(parts, ", "))
		}
	}

	g := p.Guard
	fmt.Fprintf(w, "\nGuard: ")
	switch {
	case p.Mode == "adopt":
		fmt.Fprintf(w, "not applied (adopt removes nothing)\n")
	case g.Tripped && p.Real:
		fmt.Fprintf(w, "TRIPPED (without --force this run stops without writing)\n")
		for _, r := range g.Reasons {
			fmt.Fprintf(w, "  %s\n", r)
		}
	case g.Tripped:
		fmt.Fprintf(w, "TRIPPED, a real run would abort without writing (use --force to override)\n")
		for _, r := range g.Reasons {
			fmt.Fprintf(w, "  %s\n", r)
		}
	default:
		fmt.Fprintf(w, "ok (%d of %d owned memberships and %d of %d owned users removed; limit: more than %d and more than %g%%)\n",
			g.MembershipRemovals, g.OwnedMemberships, g.UserRemovals, g.OwnedUsers, g.MaxDeleteMin, g.MaxDeletePercent)
	}
	if p.Mode != "adopt" && g.LocalRemovals > 0 {
		fmt.Fprintf(w, "  plus %d local memberships removed by prune (not counted by the guard)\n", g.LocalRemovals)
	}

	fmt.Fprintf(w, "\nSummary: %d operations\n", len(p.Ops))
	fmt.Fprintf(w, "  users:       +%d ~%d >%d -%d (disabled %d, re-enabled %d, newly missing %d)\n",
		c.UsersAdded, c.UsersModified, c.UsersRenamed, c.UsersDeleted, c.UsersDisabled, c.UsersReenabled, c.UsersMissing)
	fmt.Fprintf(w, "  groups:      +%d ~%d >%d\n", c.GroupsAdded, c.GroupsModified, c.GroupsRenamed)
	if p.UPG != "" {
		fmt.Fprintf(w, "  upgs:        +%d ~%d >%d\n", c.UPGsAdded, c.UPGsModified, c.UPGsRenamed)
	}
	fmt.Fprintf(w, "  memberships: +%d -%d (%d of them local, removed by a prune; %d values renamed)\n", c.MembersAdded, c.MembersRemoved, p.Guard.LocalRemovals, c.MembersRenamed)
	fmt.Fprintf(w, "  records:     +%d ~%d -%d\n", c.RecordsAdded, c.RecordsUpdated, c.RecordsDeleted)
	if p.Verbose || c.IgnoredEntries > 0 { // the Warnings line has the -v hint
		fmt.Fprintf(w, "  ignored:     %d entries missing required attributes\n", c.IgnoredEntries)
	}
	if p.Users && c.GIDFromUPG > 0 {
		fmt.Fprintf(w, "  gidNumber:   %d users take it from their UPG group (upg.group_name)\n", c.GIDFromUPG)
	}
	// Not a warning: members without a target entry are expected in a
	// groups-only deployment and are picked up once the entry exists.
	if n := len(p.MissingMembers); n > 0 {
		fmt.Fprintf(w, "  members skipped: %d not on the target%s (use --debug to list them)\n", n, noEntryCounts(p.MissingMembers))
	}
}

// noEntryCounts breaks the skipped (group, user) pairs down by what the AD
// user lacks for its own entry, most first: ", 30 of them have no uidNumber
// in AD, 2 have no valid gidNumber in AD".
func noEntryCounts(ms []MissingMember) string {
	n := map[string]int{}
	var labels []string
	for _, m := range ms {
		if m.NoEntry != "" {
			if n[m.NoEntry] == 0 {
				labels = append(labels, m.NoEntry)
			}
			n[m.NoEntry]++
		}
	}
	sort.Slice(labels, func(i, j int) bool {
		a, b := labels[i], labels[j]
		return n[a] > n[b] || n[a] == n[b] && a < b
	})
	var b strings.Builder
	for i, l := range labels {
		of, verb := "", "have"
		if i == 0 {
			of = " of them"
		}
		if n[l] == 1 {
			verb = "has"
		}
		fmt.Fprintf(&b, ", %d%s %s %s in AD", n[l], of, verb, l)
	}
	return b.String()
}

// PrintDebug writes the plan's debug details, one line each: the group
// members skipped because they have no entry on the target.
func (p *Plan) PrintDebug(w io.Writer) {
	for _, m := range p.MissingMembers {
		fmt.Fprintf(w, "debug: skip %s in %s: %s\n", m.UID, m.Group, m.Why)
	}
}

func describe(op Op) string {
	switch op.Kind {
	case CreateContainer:
		return "create " + op.DN
	case AddEntry:
		return "add " + op.DN + attrSummary(op.Attrs)
	case AddRecord:
		return "add record " + op.DN + attrSummary(op.Attrs)
	case ModifyEntry, UpdateRecord:
		var parts []string
		for _, c := range op.Changes {
			parts = append(parts, fmt.Sprintf("%s %s: %s", c.Type, c.Attr, valueList(c.Values)))
		}
		what := "modify "
		if op.Kind == UpdateRecord {
			what = "update record "
		}
		return what + op.DN + " [" + strings.Join(parts, "; ") + "]"
	case ModRDN:
		return "rename " + op.DN + " -> " + op.NewRDN
	case DeleteEntry:
		return "delete " + op.DN
	case DeleteRecord:
		return "delete record " + op.DN
	case AddMember, AddPlaceholder:
		return fmt.Sprintf("%s: add %s %s", op.DN, op.Attr, op.Value)
	case DeleteMember, DeletePlaceholder:
		return fmt.Sprintf("%s: delete %s %s", op.DN, op.Attr, op.Value)
	case RenameMember:
		return fmt.Sprintf("%s: %s %s -> %s", op.DN, op.Attr, op.Old, op.Value)
	}
	return string(op.Kind) + " " + op.DN
}

func attrSummary(attrs []Attribute) string {
	var parts []string
	for _, a := range attrs {
		if len(a.Values) > 3 {
			parts = append(parts, fmt.Sprintf("%s: %d values", a.Name, len(a.Values)))
			continue
		}
		parts = append(parts, a.Name+": "+valueList(a.Values))
	}
	if len(parts) == 0 {
		return ""
	}
	return " [" + strings.Join(parts, "; ") + "]"
}

func valueList(v []string) string {
	if len(v) == 0 {
		return "(none)"
	}
	return strings.Join(v, ", ")
}
