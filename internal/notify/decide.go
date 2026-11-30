package notify

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dirkpetersen/dolly/internal/planner"
	"github.com/dirkpetersen/dolly/internal/target"
)

// Reason is why a run sends mail. A mail can have several; the first in
// this order names it in the subject.
type Reason string

// Reasons, in subject precedence.
const (
	ReasonFailure        Reason = "failure"         // a failure appeared (or was never mailed)
	ReasonFailureChanged Reason = "failure-changed" // the failure persists but differs from the one last mailed
	ReasonReminder       Reason = "reminder"        // the failure persists and remind_every has passed
	ReasonStaleLock      Reason = "stale-lock"      // this run broke a stale run lock
	ReasonPinUpdated     Reason = "pin-updated"     // the config's TLS trust changed: a new pin, or tls_fingerprint switched to ca_file
	ReasonRecovered      Reason = "recovered"       // a run succeeded after a failure
	ReasonChanges        Reason = "changes"         // on: changes or always, and the run applied changes
	ReasonWarnings       Reason = "warnings"        // the warnings list (ignored entries, conflicts, ...) changed
	ReasonAlways         Reason = "always"          // on: always
)

// Outcome is what the decision needs to know about a run.
type Outcome struct {
	Now time.Time
	// Failure is the run's failure ("" for success). A tripped guard, a
	// read error, per-entry errors, and a stop by signal or run_timeout
	// are failures.
	Failure string
	// Changed: the run applied at least one operation.
	Changed bool
	// BrokeLock: the run broke a stale run lock (a crashed run before it).
	BrokeLock bool
	// PinsUpdated: a pinned server's certificate changed, verified against
	// the system CAs, and its tls_fingerprint was updated; or a pinned side
	// was switched to a ca_file.
	PinsUpdated bool
	// Held: another run held the lock; such a run never sends mail.
	Held bool
	// WarningsKnown: the run got as far as planning, so WarningsHash is
	// meaningful. A run that failed to read has no warnings list and
	// leaves the stored hash alone.
	WarningsKnown bool
	WarningsHash  string // WarningsHash of the plan's warnings; "" for none
	WarningsKey   string // the status note holding the hash (WarningsKey)
}

// Decision is whether and why to send the run's single mail.
type Decision struct {
	Send    bool
	Reasons []Reason
}

// FailureMail reports whether the decision reports the failure itself
// (failure, failure changed, reminder). Only such a mail sets
// failure-notified and so restarts the reminder clock.
func (d Decision) FailureMail() bool {
	return d.Has(ReasonFailure) || d.Has(ReasonFailureChanged) || d.Has(ReasonReminder)
}

// Has reports whether r is among the reasons.
func (d Decision) Has(r Reason) bool {
	for _, x := range d.Reasons {
		if x == r {
			return true
		}
	}
	return false
}

// Decide is the notification decision, a pure function of notify.on,
// notify.remind_every, the cn=status notes from before the run, and the
// run's outcome:
//
//   - Failures are always reported, whatever on says: a mail when a failure
//     first appears (failure-since absent before the run, or no failure
//     mail sent since failure-since, so a failure whose mail failed is
//     retried), a mail right away when the failure changes (its normalized
//     text differs from the failure last mailed), then a reminder at most
//     every remind_every while it persists, and one "recovered" mail when a
//     run succeeds after a failure. The failure clock is failure-notified,
//     which only failure mails set: a changes or warnings mail sent during
//     a failure doesn't postpone the reminder. Breaking a stale lock and
//     an updated certificate pin are always mailed too.
//   - on: changes also mails when the run applied changes; on: always mails
//     every run.
//   - A changed warnings list (hash differs from the stored note) is
//     mailed once, whatever on says; an unchanged list never triggers mail.
//   - A run that found the lock held never mails.
func Decide(on string, remindEvery time.Duration, before []string, o Outcome) Decision {
	var d Decision
	if o.Held {
		return d
	}
	add := func(r Reason) { d.Reasons = append(d.Reasons, r) }
	failSince, prevFailing := parseTime(target.StatusNote(before, target.StatusFailureSince))
	if !prevFailing && target.StatusNote(before, target.StatusFailureSince) != "" {
		prevFailing = true // present but unparsable: still a failure in progress
	}
	failNotified, mailedHash, notified := parseFailureNotified(target.StatusNote(before, target.StatusFailureNotified))
	if !notified {
		// Written by an older Dolly without failure-notified: last-notified
		// is the best guess at the last failure mail.
		failNotified, notified = parseTime(target.StatusNote(before, target.StatusLastNotified))
	}
	if prev := target.StatusNote(before, target.StatusFailure); mailedHash == "" && prev != "" {
		mailedHash = FailureHash(prev) // older notes: compare with the last run's failure
	}
	switch {
	case o.Failure != "":
		switch {
		case !prevFailing, !notified, failNotified.Before(failSince):
			add(ReasonFailure)
		case mailedHash != "" && FailureHash(o.Failure) != mailedHash && o.Now.Sub(failNotified) >= changedMinGap(remindEvery):
			// A flapping failure (two texts alternating) is mailed at most
			// once per changedMinGap; the reminder carries the current text.
			add(ReasonFailureChanged)
		case remindEvery > 0 && o.Now.Sub(failNotified) >= remindEvery:
			add(ReasonReminder)
		}
	case prevFailing:
		add(ReasonRecovered)
	}
	if o.BrokeLock {
		add(ReasonStaleLock)
	}
	if o.PinsUpdated {
		add(ReasonPinUpdated)
	}
	if o.Changed && (on == "changes" || on == "always") {
		add(ReasonChanges)
	}
	if o.WarningsKnown && o.WarningsHash != target.StatusNote(before, o.WarningsKey) {
		add(ReasonWarnings)
	}
	if on == "always" {
		add(ReasonAlways)
	}
	d.Send = len(d.Reasons) > 0
	return d
}

// FailureNotifiedNote returns the failure-notified note for a failure
// mail sent at t that reported failure.
func FailureNotifiedNote(t time.Time, failure string) string {
	return t.UTC().Format(time.RFC3339) + " " + FailureHash(failure)
}

// parseFailureNotified splits a failure-notified note into its time and
// failure hash (either may be missing).
func parseFailureNotified(s string) (time.Time, string, bool) {
	ts, hash, _ := strings.Cut(strings.TrimSpace(s), " ")
	t, ok := parseTime(ts)
	return t, strings.TrimSpace(hash), ok
}

// FailureHash returns a short hash of a failure after NormalizeFailure, so
// two runs failing the same way with different counts or times hash alike.
func FailureHash(failure string) string {
	sum := sha256.Sum256([]byte(NormalizeFailure(failure)))
	return hex.EncodeToString(sum[:])[:16]
}

// NormalizeFailure returns a failure text with its volatile parts
// replaced, for deciding whether a persisting failure changed: whitespace
// is collapsed and the text capped as the failure note stores it, then
// every word that is only a number (a count such as "3 failed" or
// "12 applied", a percentage), a timestamp, or a duration becomes "#".
// Numbers inside a word (dc01, 10.0.0.1:636, ldap://host:389) are kept, so
// a different server or port is a different failure.
func NormalizeFailure(failure string) string {
	words := strings.Fields(target.OneLine(failure))
	for i, w := range words {
		core := strings.TrimLeft(w, "([{\"'")
		core = strings.TrimRight(core, ")]},;:.!?\"'")
		if core != "" && volatileWord(core) {
			words[i] = strings.Replace(w, core, "#", 1)
		}
	}
	return strings.Join(words, " ")
}

var numberRE = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?%?$`)

func volatileWord(w string) bool {
	if numberRE.MatchString(w) {
		return true
	}
	if _, err := time.Parse(time.RFC3339, w); err == nil {
		return true
	}
	if d, err := time.ParseDuration(w); err == nil && d != 0 {
		return true
	}
	return false
}

func parseTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// WarningsKey returns the status note that holds the warnings hash for a
// run scope. Runs of different scopes see different warnings (ignored
// users are listed only by runs that sync users), so each scope has its
// own note, and alternating --users and --groups runs don't flip one hash.
func WarningsKey(mode string, users, groups bool) string {
	switch {
	case mode == "adopt":
		return target.StatusWarningsHash + "-adopt"
	case users && !groups:
		return target.StatusWarningsHash + "-users"
	case groups && !users:
		return target.StatusWarningsHash + "-groups"
	}
	return target.StatusWarningsHash
}

// MailedWarnings returns the warnings whose list is tracked by the hash:
// every standing condition (ignored entries, conflicts, duplicates, pending
// groups, invalid values). A changed uidNumber or gidNumber is an event of
// this run, reported as a change, not a standing condition.
func MailedWarnings(ws []planner.Warning) []planner.Warning {
	var out []planner.Warning
	for _, w := range ws {
		if w.Kind != planner.WarnIDChanged {
			out = append(out, w)
		}
	}
	return out
}

// WarningsHash returns a short, order-independent hash of the warnings
// that MailedWarnings keeps, or "" if there are none.
func WarningsHash(ws []planner.Warning) string {
	ws = MailedWarnings(ws)
	if len(ws) == 0 {
		return ""
	}
	lines := make([]string, len(ws))
	for i, w := range ws {
		lines[i] = string(w.Kind) + "\x00" + w.Subject + "\x00" + w.Message
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

// changedMinGap is the minimum time between "failure changed" mails, so a
// failure that alternates between two texts can't mail every run: one hour,
// or remind_every if that is shorter.
func changedMinGap(remindEvery time.Duration) time.Duration {
	if remindEvery > 0 && remindEvery < time.Hour {
		return remindEvery
	}
	return time.Hour
}
