package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/ldapconn"
)

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// reloadConfig validates the config after fetch-cert, dolly config, or a
// pin update wrote it; tests replace it.
var reloadConfig = config.Load

// pinEdit is one key fetch-cert sets in a config section.
type pinEdit struct {
	key  string // a key in the section, or a dotted path (users.base)
	node *yaml.Node
	// ifMissing: insert the key when the section lacks it (otherwise only
	// an existing key is changed).
	ifMissing bool
}

// pinSide is what fetch-cert (or dolly config) writes to one section of
// the config.
type pinSide struct {
	section string // "source", "target", ...; created if missing
	edits   []pinEdit
	remove  []string // keys removed first; new keys go where the first one was
	summary []string // what changes, for the confirmation
}

func flowList(vals []string, quoted bool) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
	for _, v := range vals {
		s := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
		if quoted {
			s.Style = yaml.DoubleQuotedStyle
		}
		n.Content = append(n.Content, s)
	}
	return n
}

func scalar(tag, v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: v} }

// trustSide fetches each URL's chain (no credentials), prints it, and
// decides how the side verifies these servers (ldapconn.DecideTrust).
func trustSide(ctx context.Context, urls []string, stdout, stderr io.Writer) (ldapconn.Trust, error) {
	var hosts []string
	var chains [][]*x509.Certificate
	for _, u := range urls {
		chain, err := fetchAndPrint(ctx, u, stdout, stderr)
		if err != nil {
			return ldapconn.Trust{}, err
		}
		fmt.Fprintln(stdout)
		p, _ := url.Parse(u) // fetchAndPrint parsed it
		hosts, chains = append(hosts, p.Hostname()), append(chains, chain)
	}
	t, err := ldapconn.DecideTrust(hosts, chains)
	if err != nil || t.Kind != ldapconn.TrustCA {
		return t, err
	}
	// The root is often not sent; with it in ca_file a new intermediate CA
	// works too. Only a CA that signed a sent CA certificate is added.
	cas, aiaErr := ldapconn.CompleteChain(ctx, t.CAs, issuerFetch(nil, "", fetchTimeout))
	if aiaErr != nil {
		fmt.Fprintf(stdout, "The root CA was not found (%v), so ca_file holds only the CA certificates the servers sent. Each real run (sync, adopt, unlock, check) tries again to add the root, also through AD's ldap:/// URLs with the bind account.\n\n", aiaErr)
	}
	for _, c := range cas[len(t.CAs):] {
		fmt.Fprintf(stdout, "Root CA found through AIA (it signed a CA certificate the server sent):\n  subject: %s\n  sha256:  %s\n\n", c.Subject, ldapconn.Fingerprint(c))
	}
	t.CAs = cas
	return t, nil
}

// applyTrust adds a TLS decision to s: ca_file and tls_fingerprint are
// removed, then set again as the decision needs. For ldapconn.TrustCA it
// returns the CA file's name (<section>-ca.pem, beside the config) and
// its PEM content.
func applyTrust(s *pinSide, t ldapconn.Trust) (string, []byte) {
	s.remove = append(s.remove, "ca_file", "tls_fingerprint")
	switch t.Kind {
	case ldapconn.TrustCA:
		name := s.section + "-ca.pem"
		var b bytes.Buffer
		for _, c := range t.CAs {
			_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}) // a bytes.Buffer write can't fail
		}
		s.edits = append(s.edits, pinEdit{"ca_file", scalar("!!str", name), true})
		return name, b.Bytes()
	case ldapconn.TrustPin:
		s.edits = append(s.edits, pinEdit{"tls_fingerprint", flowList(t.Pins, true), true})
	}
	return "", nil
}

// trustText says what a TLS decision writes, and why.
func trustText(section string, t ldapconn.Trust) string {
	switch t.Kind {
	case ldapconn.TrustSystem:
		return "the certificates verify against the system CAs: no ca_file and no tls_fingerprint (both removed)"
	case ldapconn.TrustCA:
		return fmt.Sprintf("the certificates verify against the CA certificates the servers sent: ca_file %s-ca.pem (%d certificates), tls_fingerprint removed", section, len(t.CAs))
	}
	return "tls_fingerprint [" + strings.Join(t.Pins, ", ") + "], ca_file removed, because " + t.Reason +
		". A new server certificate needs dolly fetch-cert again, unless it verifies against the system CAs"
}

// writePins is dolly fetch-cert with --source/--target: fetch each chain
// (no credentials), decide per side how to verify the servers (system CAs,
// a ca_file with the CA certificates the servers sent, or leaf pins; see
// ldapconn.DecideTrust), and, after confirmation, write the URLs and that
// decision to the config. --source replaces source.urls; --target sets
// target.url and start_tls by the scheme.
func writePins(ctx context.Context, sources []string, targetURL, cfgFlag string, yes bool, stdout, stderr io.Writer) int {
	path, err := config.Find(cfgFlag)
	if err == nil {
		path, err = filepath.EvalSymlinks(path) // write the file itself, not replace a symlink
	}
	if err != nil {
		fmt.Fprintf(stderr, "dolly fetch-cert: %v\n", err)
		return exitError
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(stderr, "dolly fetch-cert: %v\n", err)
		return exitError
	}
	list := func(v []string) string { return "[" + strings.Join(v, ", ") + "]" }
	certs := map[string][]byte{}
	decide := func(s *pinSide, urls []string) bool {
		t, err := trustSide(ctx, urls, stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "dolly fetch-cert: nothing was written\n")
			return false
		}
		if name, data := applyTrust(s, t); name != "" {
			certs[name] = data
		}
		s.summary = append(s.summary, s.section+" TLS: "+trustText(s.section, t))
		return true
	}

	var sides []pinSide
	if len(sources) > 0 {
		var urls []string
		for _, u := range sources {
			urls = appendNew(urls, u)
		}
		s := pinSide{section: "source",
			edits:   []pinEdit{{"urls", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: flowList(urls, false).Content}, true}}, // block style, like the template
			summary: []string{"source.urls: " + list(cfg.Source.URLs) + " -> " + list(urls)}}
		if !decide(&s, urls) {
			return exitError
		}
		sides = append(sides, s)
	}
	if targetURL != "" {
		startTLS := ldapconn.Scheme(targetURL) == "ldap" // the fetch used StartTLS
		s := pinSide{section: "target",
			edits:   []pinEdit{{"url", scalar("!!str", targetURL), true}, {"start_tls", scalar("!!bool", fmt.Sprint(startTLS)), startTLS}},
			summary: []string{"target.url: " + cfg.Target.URL + " -> " + targetURL}}
		if cfg.Target.StartTLS != startTLS {
			s.summary = append(s.summary, fmt.Sprintf("target.start_tls: %v -> %v", cfg.Target.StartTLS, startTLS))
		}
		if !decide(&s, []string{targetURL}) {
			return exitError
		}
		sides = append(sides, s)
	}

	fmt.Fprintf(stdout, "Changes to %s:\n", path)
	for _, s := range sides {
		for _, line := range s.summary {
			fmt.Fprintf(stdout, "  %s\n", line)
		}
	}
	if !yes {
		if !stdinIsTTY() {
			fmt.Fprintf(stderr, "dolly fetch-cert: stdin is not a terminal; refusing to write the config without confirmation (use --yes)\n")
			return exitError
		}
		fmt.Fprintf(stdout, "Write these changes to %s? [y/N] ", path)
		answer, _ := bufio.NewReader(stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			fmt.Fprintln(stdout, "Nothing written.")
			return exitOK
		}
	}

	orig, err := os.ReadFile(path)
	if err == nil {
		var edited []byte
		if edited, err = editConfig(orig, sides); err == nil {
			err = writeConfigSet(path, path, edited, nil, certs)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "dolly fetch-cert: writing %s: %v\n", path, err)
		return exitError
	}
	fmt.Fprintf(stdout, "Wrote %s.\n", path)
	for _, name := range []string{"source-ca.pem", "target-ca.pem"} {
		if certs[name] != nil {
			fmt.Fprintf(stdout, "Wrote %s.\n", filepath.Join(filepath.Dir(path), name))
		}
	}
	return exitOK
}

func appendNew(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// editConfig edits the YAML node tree, so comments, key order, and every
// other value stay as they are: per section, the remove keys go, an
// existing key is changed in place (keeping its comments), and a missing
// one is inserted where the first removed key was, or at the end.
func editConfig(data []byte, sides []pinSide) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the config is not a YAML mapping")
	}
	for _, s := range sides {
		sec := mapValue(doc.Content[0], s.section)
		if sec == nil {
			sec = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			doc.Content[0].Content = append(doc.Content[0].Content, scalar("!!str", s.section), sec)
		}
		if sec.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s is not a section", s.section)
		}
		at := -1 // where the first removed key was
		var kept []*yaml.Node
		for i := 0; i+1 < len(sec.Content); i += 2 {
			if slices.Contains(s.remove, sec.Content[i].Value) {
				if at < 0 {
					at = len(kept)
				}
				continue
			}
			kept = append(kept, sec.Content[i], sec.Content[i+1])
		}
		sec.Content = kept
		for _, e := range s.edits {
			m, key := sec, e.key
			for strings.Contains(key, ".") {
				var parent string
				parent, key, _ = strings.Cut(key, ".")
				next := mapValue(m, parent)
				if next == nil {
					next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
					m.Content = append(m.Content, scalar("!!str", parent), next)
				}
				m = next
			}
			if v := mapValue(m, key); v != nil {
				head, line, foot := v.HeadComment, v.LineComment, v.FootComment
				*v = *e.node
				v.HeadComment, v.LineComment, v.FootComment = head, line, foot
				continue
			}
			if !e.ifMissing {
				continue
			}
			pos := len(m.Content)
			if m == sec && at >= 0 {
				pos, at = at, at+2
			}
			kv := []*yaml.Node{scalar("!!str", key), e.node}
			m.Content = append(m.Content[:pos:pos], append(kv, m.Content[pos:]...)...)
		}
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	return []byte(b.String()), enc.Close()
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// writeConfigFile replaces (or creates) path atomically: a temp file in
// the same directory, mode 0600 (or the original mode if stricter), fsync,
// rename. It also writes the password files of dolly config.
func writeConfigFile(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode &= st.Mode().Perm()
	}
	return writeFileAtomic(path, data, mode)
}

// writeFileAtomic replaces (or creates) path atomically with the given mode.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
