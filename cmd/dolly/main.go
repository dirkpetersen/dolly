// Command dolly replicates users and groups one way from Active Directory to
// OpenLDAP. See README.md for the full spec.
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/fixture"
	"github.com/dirkpetersen/dolly/internal/model"
	"github.com/dirkpetersen/dolly/internal/notify"
	"github.com/dirkpetersen/dolly/internal/planner"
	"github.com/dirkpetersen/dolly/internal/source"
	"github.com/dirkpetersen/dolly/internal/target"
)

// Set by GoReleaser via -ldflags "-X main.version=... -X main.commit=... -X main.date=...".
var version, commit, date string

// Exit codes.
const (
	exitOK    = 0 // success, or the lock is held by another host
	exitError = 1 // any error
	exitGuard = 2 // the mass-deletion guard stopped the run
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `Dolly replicates users and groups one way from Active Directory to OpenLDAP.

Usage:
  dolly <command> [flags]

Commands:
  sync       Read AD and the target, then apply the differences
             [--users|--groups] [--dry-run] [--force] [--debug] [-v]
             [--sync-non-members] [--upg-prefix PREFIX] [--only-groups NAME,...]
  adopt      One-time takeover of an existing tree [--dry-run] [--debug] [-v]
  unlock     Show and remove the run lock after a crash [--yes]
  check      Test connectivity, binds, search scopes, size limits, and SMTP
             [--groups] [--send-test-mail]
  install    Install the binary, config, and systemd --user units
             [--users|--groups] [--config FILE]
  config     Create or edit the config interactively (servers, pins, binds, bases, schema)
             [--config FILE]
  uninstall  Remove the units and binary, keep the config
  fetch-cert Print a server's TLS certificate chain and fingerprint, or write URLs and pins to the config
             URL [--out FILE]
             --source URL... [--target URL] [--config FILE] [--yes]
  skill      Install the dolly-ldap Claude Code skill (~/.claude/skills/)
  version    Print the version

Every command that reads the config accepts --config FILE. Without it Dolly
uses ./dolly.yaml, then $XDG_CONFIG_HOME/dolly/dolly.yaml (~/.config/dolly/).
Every command that plans (sync, adopt) accepts --debug, which prints debug
details to stderr, such as each group member skipped for having no entry on
the target, and --verbose (-v), which lists every planned operation and every
ignored entry; without it the plan shows counts (and base creation) only.

Exit codes: 0 success (or the lock is held elsewhere), 1 error, 2 guard tripped.
Run "dolly <command> -h" for a command's flags.
`

type command struct {
	name string
	help string
	run  func(args []string, stdout, stderr io.Writer) int
}

func commands() []command {
	return []command{
		{"sync", "Read all in-scope AD users and groups and apply the differences to the target.", runSync},
		{"adopt", "Create ownership records for an existing tree, such as one written by ad2openldap. Run once before the first sync.", runAdopt},
		{"unlock", "Show the run lock and remove it after confirmation.", runUnlock},
		{"check", "Test connectivity, binds, search scopes, the target's containers and size limit, and SMTP.", runCheck},
		{"install", "Install the binary to ~/.local/bin, create the config from the template if missing, and write the systemd --user units.", runInstall},
		{"config", "Create or edit the config interactively: servers and their certificates, binds, bases, and the group schema.", runConfigWizard},
		{"uninstall", "Remove the systemd --user units and the binary. The config is kept.", runUninstall},
		{"fetch-cert", "Print an LDAP server's TLS certificate chain and the tls_fingerprint line for its leaf, or write URLs and pins to the config (--source, --target).", runFetchCert},
		{"skill", skillHelp, runSkill},
		{"version", "Print the version.", runVersion},
	}
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitError
	}
	switch args[0] {
	case "-h", "--help", "-help", "help":
		fmt.Fprint(stdout, usage)
		return exitOK
	case "--version", "-version":
		return runVersion(nil, stdout, stderr)
	}
	for _, c := range commands() {
		if c.name == args[0] {
			return c.run(args[1:], stdout, stderr)
		}
	}
	fmt.Fprintf(stderr, "dolly: unknown command %q\n\n%s", args[0], usage)
	return exitError
}

// newFlags returns a FlagSet whose -h output shows the command's help.
func newFlags(name, help string, stderr io.Writer, extra string) *flag.FlagSet {
	fs := flag.NewFlagSet("dolly "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: dolly %s [flags]\n\n%s\n\nFlags:\n", name, help)
		fs.VisitAll(func(f *flag.Flag) {
			if f.Name == "fixture" || f.Usage == "" {
				return // documented in extra, or a removed flag kept for its error
			}
			fmt.Fprintf(stderr, "  --%-10s %s\n", f.Name, f.Usage)
		})
		fmt.Fprint(stderr, extra)
	}
	return fs
}

// parse parses flags and maps -h to exit 0 and bad flags to exit 1.
func parse(fs *flag.FlagSet, args []string) (int, bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, false
		}
		return exitError, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "%s: unexpected argument %q\n", fs.Name(), fs.Arg(0))
		return exitError, false
	}
	return 0, true
}

const fixtureHelp = `
Development only:
  --fixture FILE  Plan from a YAML or JSON snapshot file instead of reading AD
                  and the target. Only valid with --dry-run. See
                  internal/fixture for the format.
`

func runSync(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("sync", "Read all in-scope AD users and groups and apply the differences to the target.\nWithout --users or --groups (or with both), both are synced.", stderr, fixtureHelp)
	cfgPath := fs.String("config", "", "config file")
	users := fs.Bool("users", false, "sync users only")
	groups := fs.Bool("groups", false, "sync groups only")
	dryRun := fs.Bool("dry-run", false, "print the plan without writing or taking the lock")
	force := fs.Bool("force", false, "apply even if the mass-deletion guard trips")
	var ov overrides
	fs.BoolVar(&ov.syncNonMembers, "sync-non-members", false, "read source.users_base and give every user found there an entry, not only the members of the synced groups (source.sync_non_members: true)")
	fs.BoolFunc("only-group-members", "", func(string) error { return errOnlyGroupMembers })
	fs.Func("upg-prefix", "take each user's gidNumber from the AD group named PREFIX<uid> (upg.group_name 'PREFIX{{ .uid }}' with when: always); PREFIX is plain text, not empty, without {{", func(v string) error {
		if v == "" {
			return errors.New("must not be empty")
		}
		if strings.Contains(v, "{{") {
			return errors.New("must not contain {{ (it is plain text, not a template)")
		}
		ov.upgPrefix = &v
		return nil
	})
	var onlyGroups []string
	fs.Func("only-groups", "test run: plan only these AD groups (comma-separated sAMAccountNames) and their members; nothing else is treated as gone, and no cn=status or mail is written", func(v string) error {
		names, err := parseOnlyGroups(v)
		onlyGroups = append(onlyGroups, names...)
		return err
	})
	show := showFlags(fs)
	fix := fs.String("fixture", "", "plan from a snapshot file (development only)")
	// The flag package's own message for a missing value is unclear.
	if n := len(args); n > 0 && (args[n-1] == "--only-groups" || args[n-1] == "-only-groups") {
		fmt.Fprintf(stderr, "dolly sync: %s\n", errOnlyGroups)
		return exitError
	}
	if code, ok := parse(fs, args); !ok {
		return code
	}
	// --users and --groups select phases; both together, like neither, mean both.
	opt := planner.Options{Users: *users || !*groups, Groups: *groups || !*users, OnlyGroups: onlyGroups}
	return plan("sync", *cfgPath, *fix, *dryRun, *force, *show, ov, opt, stdout, stderr)
}

func runAdopt(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("adopt", "Create ownership records for an existing tree, such as one written by ad2openldap.\nRun it once before the first sync, and check --dry-run first.", stderr, fixtureHelp)
	cfgPath := fs.String("config", "", "config file")
	dryRun := fs.Bool("dry-run", false, "print the records adopt would create without writing")
	show := showFlags(fs)
	fix := fs.String("fixture", "", "plan from a snapshot file (development only)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	return plan("adopt", *cfgPath, *fix, *dryRun, false, *show, overrides{}, planner.Options{Adopt: true}, stdout, stderr)
}

var errOnlyGroupMembers = errors.New("--only-group-members was removed: it is now the default; use --sync-non-members to sync every user in source.users_base")

var errOnlyGroups = errors.New("--only-groups needs a comma-separated list of group sAMAccountNames, such as --only-groups hpc,staff")

// parseOnlyGroups splits a --only-groups value. An empty value or element is
// an error, and so is one that starts with "-": that is the next flag, taken
// as the value because the list was left out.
func parseOnlyGroups(v string) ([]string, error) {
	var out []string
	for _, n := range strings.Split(v, ",") {
		n = strings.TrimSpace(n)
		if n == "" || strings.HasPrefix(n, "-") {
			return nil, errOnlyGroups
		}
		out = append(out, n)
	}
	return out, nil
}

// overrides are the sync flags that change the config for one run.
type overrides struct {
	syncNonMembers bool    // --sync-non-members
	upgPrefix      *string // --upg-prefix, nil if not given
}

// apply changes cfg for this run and returns a line for the plan output,
// or "". cfg must be validated again afterwards.
//
// spec: --upg-prefix P is the upg.group_name setting of the docs with when:
// always: group_name 'P{{ .uid }}', and gidNumber's source left out of
// mapping.users.required, since the group gives it.
func (o overrides) apply(cfg *config.Config) string {
	if o.syncNonMembers {
		cfg.Source.SyncNonMembers = true
	}
	if o.upgPrefix == nil {
		return ""
	}
	u := &cfg.Mapping.Users
	note := fmt.Sprintf("--upg-prefix %s: gidNumber from the AD group named %s<uid> (upg.group_name, when: always)", *o.upgPrefix, *o.upgPrefix)
	if cfg.GIDFromUPG() {
		note += "; replaces upg.group_name of the config for this run"
	}
	cfg.UPG.GroupName, cfg.UPG.When = *o.upgPrefix+"{{ .uid }}", config.GIDWhenAlways
	for name, src := range u.Attributes {
		if !strings.EqualFold(name, "gidNumber") {
			continue
		}
		if v, err := config.CompileValue(name, src); err == nil && v.Attr != "" {
			var req []string
			for _, r := range u.Required {
				if !strings.EqualFold(r, v.Attr) {
					req = append(req, r)
				}
			}
			u.Required = req
		}
	}
	return note
}

// show holds the printing flags every command that plans accepts.
type show struct {
	debug   bool   // --debug: debug details to stderr
	verbose bool   // --verbose, -v: every operation and ignored entry in the plan
	note    string // printed before the plan (from overrides.apply)
}

func showFlags(fs *flag.FlagSet) *show {
	s := &show{}
	fs.BoolVar(&s.debug, "debug", false, "print debug details to stderr, such as each group member skipped for having no entry on the target")
	fs.BoolVar(&s.verbose, "verbose", false, "list every planned operation and every ignored entry (default: the counts only)")
	fs.BoolVar(&s.verbose, "v", false, "same as --verbose")
	return s
}

// plan loads the config, then either prints the plan (--dry-run) or runs
// for real (see realRun). With sh.debug, debug details go to stderr; sh.verbose lists every operation.
func plan(cmd, cfgPath, fix string, dryRun, force bool, sh show, ov overrides, opt planner.Options, stdout, stderr io.Writer) int {
	path, err := config.Find(cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "dolly %s: %v\n", cmd, err)
		return exitError
	}
	cfg, err := config.Load(path)
	if err == nil {
		if sh.note = ov.apply(cfg); ov != (overrides{}) {
			err = cfg.Validate()
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "dolly %s: %v\n", cmd, err)
		return exitError
	}
	if fix != "" && !dryRun {
		fmt.Fprintf(stderr, "dolly %s: --fixture is only valid with --dry-run\n", cmd)
		return exitError
	}
	if !dryRun {
		return realRun(cmd, cfg, force, sh, opt, stdout, stderr)
	}
	var snaps *fixture.Snapshots
	if fix != "" {
		snaps, err = fixture.Load(fix, cfg, opt.ReadADUsers(cfg))
	} else {
		ctx, cleanup := runContext(cfg)
		_, stopPins := watchPins(cfg.Path, stderr, true)
		snaps, err = readLive(ctx, cfg, opt, stderr, stderr)
		stopPins()
		cleanup()
	}
	if err != nil {
		fmt.Fprintf(stderr, "dolly %s: %v\n", cmd, err)
		return exitError
	}
	opt.Now = snaps.Now
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	p, err := planner.Build(snaps.AD, snaps.Target, snaps.Records, cfg, opt)
	if err != nil {
		fmt.Fprintf(stderr, "dolly %s: %v\n", cmd, err)
		return exitError
	}
	if sh.debug {
		p.PrintDebug(stderr)
	}
	p.Verbose = sh.verbose
	printNote(stdout, sh.note)
	p.Print(stdout)
	if p.Guard.Tripped {
		if force {
			fmt.Fprintf(stdout, "\n--force: a real run would apply this plan despite the guard.\n")
			return exitOK
		}
		// spec: a dry run exits 2 when a real run would have been stopped by
		// the guard, so scripts can detect it before running for real.
		fmt.Fprintf(stderr, "dolly %s: mass-deletion guard tripped; a real run would change nothing (use --force to override)\n", cmd)
		return exitGuard
	}
	return exitOK
}

// runContext returns the run's context: cancelled on SIGTERM or SIGINT and
// after run_timeout. A cancelled run stops between operations and still
// releases its lock (with a fresh context).
func runContext(cfg *config.Config) (context.Context, func()) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithTimeout(ctx, cfg.Sync.RunTimeout.Duration)
	return ctx, func() { cancel(); stop() }
}

// realRun is a real sync or adopt: create state_base if missing, take the
// run lock, create the other bases if missing, read AD and the target,
// plan, check the guard, apply, write cn=status, and release the lock.
//
// spec: the lock is taken before reading, so the plan is made from data no
// other Dolly run changes meanwhile. If another run holds the lock, exit 0
// quietly (one line on stderr, no status, no mail). Every outcome after the
// lock (success, read error, guard, per-entry errors, a stop by signal or
// run_timeout) is recorded in cn=status, and so is a lock Dolly refuses to
// judge because of clock skew (exit 1).
func realRun(cmd string, cfg *config.Config, force bool, sh show, opt planner.Options, stdout, stderr io.Writer) int {
	ctx, cleanup := runContext(cfg)
	defer cleanup()
	start := time.Now()
	// The run's output (stdout and stderr, as written) becomes the body of
	// the run's single notification.
	capture := &lockedBuffer{}
	rawErr := stderr // progress lines go here only: they stay out of cn=status and the mail
	stdout, stderr = io.MultiWriter(stdout, capture), io.MultiWriter(stderr, capture)
	// A renewed certificate of a pinned server that verifies against the
	// system CAs is accepted and its pin updated; the warning is captured,
	// so it is in cn=status and the mail.
	pins, stopPins := watchPins(cfg.Path, stderr, false)
	pins.debug = sh.debug
	defer stopPins()
	sb := cfg.Target.StateBase
	conn, err := dialWriter(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "dolly %s: %v\n", cmd, err)
		return exitError
	}
	defer conn.Close()
	// state_base first (and a base it lies inside): without it there is no
	// lock and nowhere to record a failure. The other bases come after the
	// lock, so their failures are recorded and mailed.
	created, err := target.EnsureStateBranch(ctx, conn, cfg.Target)
	for _, c := range created {
		fmt.Fprintf(stderr, "dolly: created %s\n", c)
	}
	if err != nil {
		fmt.Fprintf(stderr, "dolly %s: target %s: %v\n", cmd, cfg.Target.URL, err)
		return exitError
	}
	// The run context may be cancelled by now (signal, run_timeout), so the
	// release and the status write use fresh short-timeout contexts.
	fresh := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), cfg.Sync.NetworkTimeout.Duration)
	}

	// status records the outcome in cn=status and, through the Notes hook,
	// sends the run's single notification (decided from the notes before
	// this run). A broken stale lock and a tripped guard are mailed as
	// failures are. A mail failure is logged and recorded as notify-error;
	// it never changes the exit code.
	var lock *target.Lock
	var p *planner.Plan
	var res *target.Result
	status := func(failure, result string) {
		if opt.OnlyGroups != nil {
			// spec: an --only-groups run is a test run. Its outcome must not
			// clear a failure or the warnings hash of the full runs, so it
			// writes no cn=status and sends no mail.
			fmt.Fprintf(stderr, "dolly %s: --only-groups: cn=status not written, no notification sent\n", cmd)
			return
		}
		// A pinned side whose servers sent their CA switches to ca_file
		// now, so the line is in the captured output and the mail. Only
		// after a successful run: a failed or stopped run writes no config,
		// and the time is bounded (one fetch per URL plus the AIA lookups).
		if failure == "" && ctx.Err() == nil {
			mctx, mcancel := context.WithTimeout(context.Background(), time.Duration(len(cfg.Source.URLs)+4)*cfg.Sync.NetworkTimeout.Duration)
			pins.Migrate(mctx)
			mcancel()
		}
		sctx, cancel := fresh()
		defer cancel()
		end := time.Now()
		notes := func(before []string) map[string]string {
			r := notify.Report{
				Command: cmd, ConfigPath: cfg.Path, Start: start, End: end, Failure: failure,
				Changed: res != nil && res.Applied > 0, Plan: p, Output: capture.String(), PinsUpdated: pins.URLs(), TrustSwitched: pins.Switched(),
			}
			if lock != nil {
				r.BrokeLock = lock.Broke
			}
			mctx, mcancel := context.WithTimeout(context.Background(), 2*cfg.Sync.NetworkTimeout.Duration)
			defer mcancel()
			o := notifyOptions
			o.Timeout = cfg.Sync.NetworkTimeout.Duration
			return notify.Notes(mctx, cfg.Notify, o, before, r, stderr)
		}
		if _, _, err := target.WriteStatus(sctx, conn, sb, target.RunStatus{End: end, Failure: failure, Result: result, Notes: notes}); err != nil {
			fmt.Fprintf(stderr, "dolly %s: warning: %v\n", cmd, err)
		}
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "dolly %s: %v\n", cmd, err)
		status(err.Error(), "")
		return exitError
	}

	lock, held, err := target.AcquireLock(ctx, conn, target.LockOptions{StateBase: sb, TTL: cfg.Sync.LockTTL.Duration, Command: cmd, Log: stderr})
	if err != nil {
		var skew *target.ClockSkewError
		if errors.As(err, &skew) {
			// spec: a lock Dolly refuses to judge (clock skew) would stop
			// every run until someone acts, so it is recorded in cn=status
			// as a failure and mailed like one, although this run holds no
			// lock.
			return fail(fmt.Errorf("target %s: %w", cfg.Target.URL, err))
		}
		fmt.Fprintf(stderr, "dolly %s: target %s: %v\n", cmd, cfg.Target.URL, err)
		return exitError
	}
	if held != nil {
		fmt.Fprintf(stderr, "dolly %s: another run holds the lock (%s, created %s, %s ago); exiting\n",
			cmd, held.HolderString(), held.Created.UTC().Format(time.RFC3339), held.Age(time.Now()))
		return exitOK
	}
	defer func() {
		rctx, cancel := fresh()
		defer cancel()
		if err := lock.Release(rctx); err != nil {
			fmt.Fprintf(stderr, "dolly %s: warning: %v\n", cmd, err)
		}
	}()

	created, err = target.EnsureBases(ctx, conn, cfg.Target)
	for _, c := range created {
		fmt.Fprintf(stderr, "dolly: created %s\n", c)
	}
	if err != nil {
		return fail(fmt.Errorf("target %s: %w", cfg.Target.URL, err))
	}

	opt.Now = time.Now()
	snaps, err := readSnapshots(ctx, cfg, opt, stderr, rawErr)
	if err == nil {
		err = checkBasesRead(cfg, snaps.Target)
	}
	if err != nil {
		return fail(err)
	}
	p, err = planWithContext(ctx, snaps, cfg, opt)
	if err != nil {
		p = nil
		return fail(err)
	}
	if sh.debug {
		p.PrintDebug(stderr)
	}
	p.Real, p.Verbose = true, sh.verbose
	printNote(stdout, sh.note)
	p.Print(stdout)
	if p.Guard.Tripped {
		if !force {
			msg := "mass-deletion guard tripped, nothing was changed (use --force to override): " + strings.Join(p.Guard.Reasons, "; ")
			fmt.Fprintf(stderr, "dolly %s: %s\n", cmd, msg)
			status(msg, "")
			return exitGuard
		}
		fmt.Fprintf(stdout, "\n--force: applying the plan despite the guard.\n")
	}
	res = applyWithProgress(ctx, conn, p, stderr, rawErr, sh.debug)
	res.Print(stdout)
	summary := fmt.Sprintf("%d operations: %d applied, %d already in place, %d skipped, %d failed, %d not run",
		len(p.Ops), res.Applied, res.AlreadyDone, res.Skipped, res.Failed, res.NotRun)
	if !res.OK() {
		status("run incomplete: "+summary, summary)
		return exitError
	}
	status("", summary)
	return exitOK
}

// checkBasesRead fails a real run whose read found a base missing, although
// the run created the missing bases after taking the lock.
//
// spec: a base the bind DN can't see reads as empty (OpenLDAP answers
// noSuchObject), and planning from that would claim every AD member of
// every group as Dolly-owned, so local members would later be removed.
// Only a dry run plans from a missing base.
func checkBasesRead(cfg *config.Config, t *model.TargetSnapshot) error {
	for _, b := range []struct {
		name, dn string
		missing  bool
	}{{"users_base", cfg.Target.UsersBase, t.MissingUsersBase}, {"groups_base", cfg.Target.GroupsBase, t.MissingGroupsBase}, {"upg_base", cfg.Target.UPGBase, t.MissingUPGBase}} {
		if b.missing {
			return fmt.Errorf("target %s: base %s %s is missing or not readable by target.bind_dn (%s); nothing was changed", cfg.Target.URL, b.name, b.dn, cfg.Target.BindDN)
		}
	}
	return nil
}

func printNote(w io.Writer, note string) {
	if note != "" {
		fmt.Fprintln(w, note)
	}
}

// notifyOptions are the notification options other than the config
// (Timeout is set from network_timeout); tests set RootCAs.
var notifyOptions notify.Options

// lockedBuffer is a bytes.Buffer safe for concurrent writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// writerConn is the target connection of a real run.
type writerConn interface {
	target.Conn
	Close() error
}

// Progress intervals: the first line of a phase after progressFirst (or,
// while nothing is counted yet, at the next progressRetry with a count),
// then gaps that grow by progressStep after each line up to progressEvery
// (lines at about 10s, 30s, 60s, 100s, ...); tests shorten them.
var (
	progressFirst = 10 * time.Second
	progressRetry = 1 * time.Second
	progressStep  = 10 * time.Second
	progressEvery = 60 * time.Second
)

// progressGap is the wait after the n-th progress line.
func progressGap(n int) time.Duration {
	return min(progressStep*time.Duration(n+1), progressEvery)
}

// ticker prints "dolly: <line(elapsed)>" to w after progressFirst, once
// active reports a count above zero, and then after each progressGap until
// the returned stop is called; stop waits for it, and a phase that ends before
// its first line prints nothing.
func ticker(w io.Writer, active func() bool, line func(elapsed time.Duration) string) (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		t := time.NewTimer(progressFirst)
		defer t.Stop()
		printed := 0
		for {
			select {
			case <-quit:
				return
			case <-t.C:
			}
			select {
			case <-quit: // the phase finished as the timer fired
				return
			default:
			}
			if printed == 0 && !active() {
				t.Reset(progressRetry)
				continue
			}
			printed++
			fmt.Fprintf(w, "dolly: %s\n", line(time.Since(start).Round(time.Second)))
			t.Reset(progressGap(printed))
		}
	}()
	return func() { close(quit); <-done }
}

// applyWithProgress applies the plan, printing a plain progress line to
// progress on the ticker schedule while it runs.
func applyWithProgress(ctx context.Context, conn target.Conn, p *planner.Plan, log, progress io.Writer, debug bool) *target.Result {
	var prog target.Progress
	next := fmt.Sprintf("; next update in %gs", progressGap(1).Seconds())
	stop := ticker(progress, func() bool { return prog.Done.Load()+prog.Failed.Load()+prog.Skipped.Load() > 0 }, func(elapsed time.Duration) string {
		n, total := prog.Done.Load(), len(p.Ops)
		s := fmt.Sprintf("done %d of %d operations (%d%%), %d failed, %d skipped, %s elapsed%s",
			n, total, n*100/int64(max(total, 1)), prog.Failed.Load(), prog.Skipped.Load(), elapsed, next)
		next = ""
		return s
	})
	defer stop()
	return target.ApplyProgress(ctx, conn, p, log, debug, &prog)
}

// planBuild is the planner; tests replace it with a slow one.
var planBuild = planner.Build

// planWithContext plans in a goroutine, so a signal or run_timeout stops the
// run while it plans: the planner is pure and doesn't watch the context. A
// stopped planner goroutine ends with the process.
func planWithContext(ctx context.Context, s *fixture.Snapshots, cfg *config.Config, opt planner.Options) (*planner.Plan, error) {
	type result struct {
		p   *planner.Plan
		err error
	}
	done, build := make(chan result, 1), planBuild
	go func() {
		p, err := build(s.AD, s.Target, s.Records, cfg, opt)
		done <- result{p, err}
	}()
	select {
	case r := <-done:
		return r.p, r.err
	case <-ctx.Done():
		return nil, fmt.Errorf("run stopped while planning (%v); nothing was changed", ctx.Err())
	}
}

// readSnapshots reads AD and the target for a real run; tests replace it.
var readSnapshots = readLive

// dialWriter opens the writer connection; tests replace it.
var dialWriter = func(cfg *config.Config) (writerConn, error) { return target.DialWriter(cfg) }

// dialAD and dialTarget open readLive's connections; tests replace them.
var (
	dialAD     = source.DialAD
	dialTarget = target.Dial
)

// readLive reads AD and the target for a plan, printing the summary lines
// to stderr and, during a read phase longer than progressFirst, progress
// lines to progress (uncaptured in a real run). It is read-only: it takes no lock and writes nothing (a real run
// takes the lock before calling it).
//
// spec: a run that syncs users (and adopt) reads the AD users base and the
// target's users_base in full. A groups-only run reads neither: AD members
// are fetched by DN, and the target is asked only about the uids those
// members need (batched lookups), so a huge or size-limited users_base
// never has to be read. Without sync_non_members, a run that syncs users
// fetches its AD users by DN like a groups-only run, but still reads the
// target's users_base in full.
func readLive(ctx context.Context, cfg *config.Config, opt planner.Options, stderr, progress io.Writer) (*fixture.Snapshots, error) {
	start := time.Now()
	step := time.Now()
	summary := func(format string, a ...any) {
		now := time.Now()
		fmt.Fprintf(stderr, "dolly: "+format+" (%s)\n", append(a, now.Sub(step).Round(time.Millisecond))...)
		step = now
	}
	readUsers := opt.Users || opt.Adopt // the target's users_base
	adUsers := opt.ReadADUsers(cfg)

	ad, err := dialAD(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer ad.Close()
	summary("connected to AD %s as %s", ad.URL, cfg.Source.BindDN)
	p := &ad.Progress
	stop := ticker(progress, func() bool {
		return p.Users.Load()+p.Groups.Load()+p.UPGs.Load()+p.Members.Load() > 0
	}, func(elapsed time.Duration) string {
		var parts []string
		if adUsers {
			parts = append(parts, fmt.Sprintf("%d users", p.Users.Load()))
		}
		parts = append(parts, fmt.Sprintf("%d groups", p.Groups.Load()))
		if cfg.UPGFrom() == config.UPGFromAD {
			parts = append(parts, fmt.Sprintf("%d user private groups", p.UPGs.Load()))
		}
		if !adUsers {
			parts = append(parts, fmt.Sprintf("%d members fetched by DN", p.Members.Load()))
		}
		return fmt.Sprintf("reading AD: %s so far, %s elapsed", strings.Join(parts, ", "), elapsed)
	})
	snap, err := source.Read(ctx, ad, adUsers)
	stop()
	if err != nil {
		return nil, err
	}
	fetched := 0
	for _, o := range snap.Objects {
		if !o.InScope {
			fetched++
		}
	}
	if adUsers {
		summary("read AD: %d users and %d groups in scope, %d objects fetched by DN, %d unresolved, %d filtered",
			snap.Count(model.KindUser), snap.Count(model.KindGroup), fetched, len(snap.Unresolved), len(snap.Filtered))
	} else {
		summary("read AD: %d groups in scope (users base not read), %d members fetched by DN, %d unresolved, %d filtered",
			snap.Count(model.KindGroup), fetched, len(snap.Unresolved), len(snap.Filtered))
	}

	tr, err := dialTarget(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	summary("connected to target %s as %s", tr.URL, cfg.Target.BindDN)
	stop = ticker(progress, func() bool { return tr.Progress.Entries.Load() > 0 }, func(elapsed time.Duration) string {
		return fmt.Sprintf("reading target: %d entries so far, %s elapsed", tr.Progress.Entries.Load(), elapsed)
	})
	tgt, recs, err := tr.Read(ctx, readUsers)
	stop()
	if err != nil {
		return nil, err
	}
	users := fmt.Sprint(len(tgt.Users), " user entries")
	if !readUsers {
		users = "users_base not read"
	}
	summary("read target: %d group entries, %s, %d user and %d group ownership records",
		len(tgt.Groups), users, len(recs.Users), len(recs.Groups))

	// spec: a member is added only if its entry exists on the target, so a
	// groups-only run always looks up the candidates (by uid only: no
	// uidNumber is needed on either side).
	if opt.Groups && !opt.Adopt && !readUsers {
		cands, err := planner.MemberCandidates(snap, tgt, recs, cfg)
		if err != nil {
			return nil, err
		}
		uids := make([]string, len(cands))
		for i, c := range cands {
			uids[i] = c.UID
		}
		// The total counts: "0 of M" already says the lookup is under way.
		stop = ticker(progress, func() bool { return tr.Progress.UIDsTotal.Load() > 0 }, func(elapsed time.Duration) string {
			return fmt.Sprintf("looking up member uids: %d of %d, %s elapsed", tr.Progress.UIDsDone.Load(), tr.Progress.UIDsTotal.Load(), elapsed)
		})
		set, err := tr.LookupUsers(ctx, uids)
		stop()
		if err != nil {
			return nil, err
		}
		tgt.ExistingUsers = set
		summary("looked up %d member uids under %s: %d found", len(uids), cfg.Target.UsersBase, len(set.UIDs))
	}
	fmt.Fprintf(stderr, "dolly: read complete in %s\n", time.Since(start).Round(time.Millisecond))
	return &fixture.Snapshots{AD: snap, Target: tgt, Records: recs}, nil
}

// stdin and stdinIsTTY are the confirmation input of dolly unlock; tests
// replace them.
var (
	stdin      io.Reader = os.Stdin
	stdinIsTTY           = func() bool { return isTerminal(os.Stdin.Fd()) }
)

func runUnlock(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("unlock", "Show the run lock (holder and age by the server's createTimestamp) and remove it after confirmation.\nUse it after a crash, when no dolly run is active. Without --yes, stdin must be a terminal.", stderr, "")
	cfgPath := fs.String("config", "", "config file")
	yes := fs.Bool("yes", false, "remove the lock without asking")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	path, err := config.Find(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "dolly unlock: %v\n", err)
		return exitError
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(stderr, "dolly unlock: %v\n", err)
		return exitError
	}
	pins, stopPins := watchPins(cfg.Path, stderr, false)
	pins.debug = true // interactive: show why a ca_file has no root
	defer stopPins()
	defer pins.Migrate(context.Background())
	conn, err := dialWriter(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "dolly unlock: %v\n", err)
		return exitError
	}
	defer conn.Close()
	dn := target.LockDN(cfg.Target.StateBase)
	info, err := target.ReadLock(conn, dn)
	if err != nil {
		fmt.Fprintf(stderr, "dolly unlock: %v\n", err)
		return exitError
	}
	if info == nil {
		fmt.Fprintf(stdout, "No run lock is held (%s does not exist).\n", dn)
		return exitOK
	}
	now := time.Now()
	fmt.Fprintf(stdout, "Run lock %s\n  holder:  %s\n  created: %s (%s ago, by the server's createTimestamp)\n",
		info.DN, info.HolderString(), info.Created.UTC().Format(time.RFC3339), info.Age(now))
	if started, ok := info.Started(); ok {
		fmt.Fprintf(stdout, "  started: %s (by the holder's clock)\n", started.UTC().Format(time.RFC3339))
	}
	ttl := cfg.Sync.LockTTL.Duration
	if stale, err := info.Stale(now, ttl); err != nil {
		// A lock with a timestamp in the future is never judged stale:
		// every run fails with this error until the lock is removed.
		fmt.Fprintf(stdout, "  CLOCK SKEW: %v\n", err)
	} else if stale {
		fmt.Fprintf(stdout, "  stale?:  createTimestamp and started= are older than lock_ttl (%s); the next run breaks it\n", ttl)
	} else if now.Sub(info.Created) >= ttl {
		fmt.Fprintf(stdout, "  stale?:  createTimestamp is older than lock_ttl (%s), but the holder's started= time isn't yet; the next run breaks it once both are\n", ttl)
	}
	if !*yes {
		if !stdinIsTTY() {
			fmt.Fprintf(stderr, "dolly unlock: stdin is not a terminal; refusing to remove the lock without confirmation (use --yes)\n")
			return exitError
		}
		fmt.Fprint(stdout, "Remove it? Only do this if no dolly run is active. [y/N] ")
		answer, _ := bufio.NewReader(stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			fmt.Fprintln(stdout, "Lock left in place.")
			return exitOK
		}
	}
	if err := target.RemoveLock(conn, dn); err != nil {
		fmt.Fprintf(stderr, "dolly unlock: %v\n", err)
		return exitError
	}
	fmt.Fprintf(stdout, "Removed %s.\n", dn)
	return exitOK
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("version", "Print the version.", stderr, "")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	fmt.Fprintln(stdout, versionString())
	return exitOK
}

func versionString() string {
	v, c, d := version, commit, date
	if v == "" {
		v = "dev"
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version // go install ...@version
		}
	}
	var parts []string
	if c != "" {
		parts = append(parts, "commit "+c)
		if d != "" {
			parts = append(parts, "built "+d)
		}
	}
	// The Go toolchain the binary was built with (its stdlib, crypto/tls
	// included).
	parts = append(parts, runtime.Version())
	return "dolly " + v + " (" + strings.Join(parts, ", ") + ")"
}
