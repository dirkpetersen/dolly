package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/ldapconn"
)

// pinWatch writes the certificate changes that ldapconn accepts for a
// pinned server (see ldapconn.PinChanged) to the config, so the next
// renewal again needs no manual step.
type pinWatch struct {
	mu      sync.Mutex
	path    string
	log     io.Writer
	seen    map[string]bool // url + fingerprint, so the dials of one run report it once
	changed []string        // the URLs whose pin changed
	dryRun  bool            // only warn: a dry run writes nothing, the config included
}

// watchPins sets ldapconn.PinChanged for the config at path until stop is
// called. Warnings go to log. With dryRun it only warns.
func watchPins(path string, log io.Writer, dryRun bool) (w *pinWatch, stop func()) {
	w = &pinWatch{path: path, log: log, seen: map[string]bool{}, dryRun: dryRun}
	ldapconn.PinChanged = w.pinChanged
	return w, func() { ldapconn.PinChanged = nil }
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
