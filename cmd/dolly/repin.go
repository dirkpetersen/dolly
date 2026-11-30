package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-ldap/ldap/v3"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/ldapconn"
)

// pinWatch writes the certificate changes that ldapconn accepts for a
// pinned server (see ldapconn.PinChanged) to the config, so the next
// renewal again needs no manual step.
type pinWatch struct {
	mu       sync.Mutex
	path     string
	log      io.Writer
	seen     map[string]bool // url + fingerprint, so the dials of one run report it once
	changed  []string        // the URLs whose pin changed
	dryRun   bool            // only warn: a dry run writes nothing, the config included
	caSent   map[string]bool // pinned URLs that sent a CA chain their leaf verifies against
	migrated bool            // Migrate ran
	switched []string        // the sides Migrate switched to ca_file, one line each
	// debug: also log why a Dolly-written ca_file still has no root. A
	// scheduled run would repeat that line every time, so only sync/adopt
	// --debug, check, and unlock show it.
	debug bool
}

// watchPins sets ldapconn.PinChanged and ldapconn.PinnedCASent for the
// config at path until stop is called. Warnings go to log. With dryRun it
// only warns.
func watchPins(path string, log io.Writer, dryRun bool) (w *pinWatch, stop func()) {
	w = &pinWatch{path: path, log: log, seen: map[string]bool{}, dryRun: dryRun, caSent: map[string]bool{}}
	ldapconn.PinChanged = w.pinChanged
	ldapconn.PinnedCASent = w.pinnedCASent
	return w, func() { ldapconn.PinChanged, ldapconn.PinnedCASent = nil, nil }
}

// pinnedCASent runs inside the TLS handshake, so it only takes note; Migrate
// does the work after the run.
func (w *pinWatch) pinnedCASent(rawURL string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dryRun && len(w.caSent) == 0 {
		fmt.Fprintf(w.log, "dolly: %s: the server sent the CA certificates its certificate verifies against; the next real run or dolly check switches this side from tls_fingerprint to ca_file (--dry-run writes nothing)\n", rawURL)
	}
	w.caSent[rawURL] = true
}

// pinChanged runs inside the TLS handshake's VerifyConnection, under the
// connection-setup deadline (network_timeout), so it only does a quick file edit.
func (w *pinWatch) pinChanged(rawURL, fp string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen[rawURL+" "+fp] {
		return
	}
	w.seen[rawURL+" "+fp] = true
	if w.dryRun {
		fmt.Fprintf(w.log, "dolly: warning: %s: certificate changed; it verifies against the system CAs (new %s). --dry-run writes nothing, so the next real run or dolly check updates tls_fingerprint\n", rawURL, fp)
		return
	}
	// spec: a config write failure is only a warning; the connection was
	// verified against the system CAs, so the run goes on.
	if err := repinConfig(w.path, rawURL, fp); err != nil {
		fmt.Fprintf(w.log, "dolly: warning: %s: certificate changed; it verifies against the system CAs, so the run goes on, but updating tls_fingerprint in %s failed: %v\n", rawURL, w.path, err)
		return
	}
	w.changed = append(w.changed, rawURL) // only a written pin is mailed: a failing write would mail every run
	fmt.Fprintf(w.log, "dolly: %s: certificate changed; it verifies against the system CAs, so tls_fingerprint was updated (new %s)\n", rawURL, fp)
}

// Switched returns one line per side that Migrate switched to ca_file.
func (w *pinWatch) Switched() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.switched)
}

// URLs returns the URLs whose pin this run updated in the config.
func (w *pinWatch) URLs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.changed)
}

// repinConfig puts fp into the tls_fingerprint list of the side whose URL
// is rawURL: for the source the entry at the URL's index in source.urls
// (when the two lists have the same length; else fp is added), for the
// target the single pin. It edits the YAML node tree (comments kept),
// writes atomically, keeps the mode, and restores the original if the
// result doesn't validate.
func repinConfig(path, rawURL, fp string) error {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	var sides []pinSide
	if i := slices.Index(cfg.Source.URLs, rawURL); i >= 0 && len(cfg.Source.TLSFingerprint) > 0 {
		pins := slices.Clone(cfg.Source.TLSFingerprint)
		if len(pins) == len(cfg.Source.URLs) {
			pins[i] = fp
		} else {
			pins = appendNew(pins, fp)
		}
		sides = append(sides, pinSide{section: "source", edits: []pinEdit{{"tls_fingerprint", flowList(pins, true), true}}})
	}
	if cfg.Target.URL == rawURL && len(cfg.Target.TLSFingerprint) > 0 {
		sides = append(sides, pinSide{section: "target", edits: []pinEdit{{"tls_fingerprint", flowList([]string{fp}, true), true}}})
	}
	if len(sides) == 0 {
		return errors.New("the config has no tls_fingerprint for this URL")
	}
	orig, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	edited, err := editConfig(orig, sides)
	if err != nil {
		return err
	}
	if err := writeConfigFile(path, edited); err != nil {
		return err
	}
	if _, err := reloadConfig(path); err != nil {
		if rerr := writeConfigFile(path, orig); rerr != nil {
			return fmt.Errorf("the new config is invalid (%v), and restoring the original failed: %v", err, rerr)
		}
		return fmt.Errorf("the new config is invalid, so the original was restored: %v", err)
	}
	return nil
}

// Variables for the migration's network access; tests replace them.
var (
	migrateFetchChain = ldapconn.FetchPinnedChain
	aiaDial           = defaultAIADial
	issuerFetch       = defaultIssuerFetch
)

// defaultAIADial opens an authenticated connection for hostless ldap:///
// caIssuers URLs (AD writes them so).
//
// spec: it binds with the side's password, so it dials only the side's
// configured URLs (never a host named in a certificate), through
// ldapconn.Dial with the side's own trust settings, and always with TLS
// (ldaps:// or StartTLS); a plaintext target is refused.
func defaultAIADial(ctx context.Context, cfg *config.Config, section string) (ldapconn.Searcher, func(), error) {
	o := ldapconn.Options{Timeout: cfg.Sync.NetworkTimeout.Duration}
	var urls []string
	if section == "source" {
		urls, o.Pins, o.CAFile, o.BindDN = cfg.Source.URLs, cfg.Source.TLSFingerprint, cfg.Source.CAFile, cfg.Source.BindDN
	} else {
		if ldapconn.Scheme(cfg.Target.URL) != "ldaps" && !cfg.Target.StartTLS {
			return nil, nil, errors.New("the target uses no TLS, so Dolly does not send its password for an AIA lookup")
		}
		urls, o.StartTLS, o.Pins, o.CAFile, o.BindDN = []string{cfg.Target.URL}, cfg.Target.StartTLS, cfg.Target.TLSFingerprint, cfg.Target.CAFile, cfg.Target.BindDN
	}
	var err error
	if section == "source" {
		o.Password, err = cfg.Source.Password()
	} else {
		o.Password, err = cfg.Target.Password()
	}
	if err != nil {
		return nil, nil, err
	}
	var errs []error
	for _, u := range urls {
		o.URL = u
		if section == "source" {
			o.StartTLS = ldapconn.Scheme(u) == "ldap" // the source always uses TLS
		}
		c, err := ldapconn.Dial(ctx, o)
		if err == nil {
			return c, func() { c.Close() }, nil
		}
		errs = append(errs, err)
		if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
			break // never risk an AD lockout
		}
	}
	return nil, nil, errors.Join(errs...)
}

// defaultIssuerFetch returns the AIA fetcher: http(s) always; hostless
// ldap:/// only with a config, through aiaDial on that side.
func defaultIssuerFetch(cfg *config.Config, section string, timeout time.Duration) ldapconn.IssuerFetcher {
	web := ldapconn.HTTPIssuers(timeout)
	return func(ctx context.Context, u string) ([]*x509.Certificate, error) {
		if cfg == nil || !strings.HasPrefix(strings.ToLower(u), "ldap:///") {
			return web(ctx, u)
		}
		conn, closeConn, err := aiaDial(ctx, cfg, section)
		if err != nil {
			return nil, err
		}
		defer closeConn()
		return ldapconn.LDAPIssuers(conn)(ctx, u)
	}
}

// Migrate switches each side whose pinned servers sent a CA chain (see
// ldapconn.PinnedCASent) from tls_fingerprint to a ca_file, so renewed
// server and intermediate certificates from that CA need no change. It runs
// once, after the connections; a dry run never migrates. A failure is one
// info line, and the next run tries again; it never fails the run.
//
// spec: only authenticated certificates are trusted. Every URL of the side
// must answer with a leaf that matches a pin, the CA certificates come from
// those servers, a root fetched through AIA must have signed them
// (ldapconn.CompleteChain), and every leaf must verify, with its hostname,
// against the result before anything is written.
func (w *pinWatch) Migrate(ctx context.Context) {
	w.mu.Lock()
	if w.migrated || w.dryRun {
		w.migrated = true
		w.mu.Unlock()
		return
	}
	w.migrated = true
	sent := maps.Clone(w.caSent)
	w.mu.Unlock()
	for _, section := range []string{"source", "target"} {
		line, err := migrateSide(ctx, w.path, section, sent)
		if err != nil {
			fmt.Fprintf(w.log, "dolly: %s: tls_fingerprint kept, the switch to ca_file failed (the next run tries again): %v\n", section, err)
			continue
		}
		if line == "" {
			// No switch this run: complete a ca_file Dolly wrote earlier
			// without its root (fetch-cert, dolly config).
			if line, err = completeCAFile(ctx, w.path, section); err != nil {
				if w.debug {
					fmt.Fprintf(w.log, "dolly: %s: the ca_file has no root CA, and finding it failed (the next run tries again): %v\n", section, err)
				}
				continue
			}
		}
		if line != "" {
			fmt.Fprintf(w.log, "dolly: warning: %s\n", line)
			w.mu.Lock()
			w.switched = append(w.switched, line)
			w.mu.Unlock()
		}
	}
}

// completeCAFile adds the root CA to <section>-ca.pem beside the config
// (a file Dolly wrote; a ca_file with another name is the owner's and is
// never touched) when its CA certificates do not end in a self-signed
// root. The root is found through AIA with ldapconn.CompleteChain, so it is
// used only if it signed a certificate already in the file. It returns the
// line to log and mail, or "" if there is nothing to do.
func completeCAFile(ctx context.Context, path, section string) (string, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return "", err
	}
	caFile := cfg.Source.CAFile
	if section == "target" {
		caFile = cfg.Target.CAFile
	}
	name := section + "-ca.pem"
	if caFile == "" || caFile != filepath.Join(filepath.Dir(cfg.Path), name) {
		return "", nil
	}
	orig, err := os.ReadFile(caFile)
	if err != nil {
		return "", err
	}
	var certs []*x509.Certificate
	for b, rest := pem.Decode(orig); b != nil; b, rest = pem.Decode(rest) {
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return "", fmt.Errorf("%s: no PEM certificates", name)
	}
	// With a self-signed root for every certificate this returns at once,
	// without a fetch, so later runs do nothing.
	out, aiaErr := ldapconn.CompleteChain(ctx, certs, issuerFetch(cfg, section, cfg.Sync.NetworkTimeout.Duration))
	if len(out) == len(certs) {
		return "", aiaErr
	}
	data := slices.Clone(orig)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	var names []string
	for _, c := range out[len(certs):] {
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
		names = append(names, certName(c))
	}
	if err := writeFileAtomic(caFile, data, 0o644); err != nil {
		return "", err
	}
	line := fmt.Sprintf("%s: added the root CA %s to ca_file %s (it signed the CA certificate there); a new intermediate CA from this root now works without a change", section, strings.Join(names, ", "), name)
	if aiaErr != nil {
		line += fmt.Sprintf(". The chain still does not end in a self-signed root: %v", aiaErr)
	}
	return line, nil
}

// migrateSide switches one config side to ca_file if one of its URLs is in
// sent. It returns the line to log and mail, or "" if the side has nothing to do.
func migrateSide(ctx context.Context, path, section string, sent map[string]bool) (string, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return "", err
	}
	urls, pins := cfg.Source.URLs, cfg.Source.TLSFingerprint
	if section == "target" {
		urls, pins = []string{cfg.Target.URL}, cfg.Target.TLSFingerprint
	}
	if len(pins) == 0 || !slices.ContainsFunc(urls, func(u string) bool { return sent[u] }) {
		return "", nil
	}
	want := map[string]bool{}
	for _, p := range pins {
		if fp, err := ldapconn.ParseFingerprint(p); err == nil {
			want[fp] = true
		}
	}
	timeout := cfg.Sync.NetworkTimeout.Duration
	var hosts []string
	var chains [][]*x509.Certificate
	for _, u := range urls {
		// spec: a completed pinned handshake, so the server proved it holds
		// the pinned leaf's key; the PinnedCASent note was only a hint.
		chain, err := migrateFetchChain(ctx, u, pins, timeout)
		if err != nil {
			return "", fmt.Errorf("%s: %w", u, err)
		}
		if len(chain) == 0 || !want[ldapconn.Fingerprint(chain[0])] {
			return "", fmt.Errorf("%s: the certificate matches no tls_fingerprint", u)
		}
		p, _ := url.Parse(u) // FetchChain parsed it
		hosts, chains = append(hosts, p.Hostname()), append(chains, chain)
	}
	t, err := ldapconn.DecideTrust(hosts, chains)
	if err != nil {
		return "", err
	}
	if t.Kind != ldapconn.TrustCA {
		return "", fmt.Errorf("the servers' certificates do not all verify against the CA certificates they sent (%s)", t.Kind)
	}
	cas, aiaErr := ldapconn.CompleteChain(ctx, t.CAs, issuerFetch(cfg, section, timeout))
	for i := range chains {
		if err := ldapconn.VerifyChain(hosts[i], chains[i], cas); err != nil {
			return "", fmt.Errorf("%s: %w", hosts[i], err)
		}
	}
	t.CAs = cas
	s := pinSide{section: section}
	name, data := applyTrust(&s, t)
	orig, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	edited, err := editConfig(orig, []pinSide{s})
	if err != nil {
		return "", err
	}
	if err := writeConfigSet(path, path, edited, nil, map[string][]byte{name: data}); err != nil {
		return "", err
	}
	var names []string
	for _, c := range cas {
		names = append(names, certName(c))
	}
	line := fmt.Sprintf("%s: switched from tls_fingerprint to ca_file %s (CA: %s); renewed server certificates from this CA now work without a change", section, name, strings.Join(names, ", "))
	if aiaErr != nil {
		line += fmt.Sprintf(". The root CA was not found (%v), so %s holds only the CA certificates the servers sent; the next runs try again to add the root", aiaErr, name)
	}
	return line, nil
}

func certName(c *x509.Certificate) string {
	if c.Subject.CommonName != "" {
		return c.Subject.CommonName
	}
	return c.Subject.String()
}
