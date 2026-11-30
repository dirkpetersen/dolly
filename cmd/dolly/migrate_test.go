package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/ldapconn"
)

const rootAIA = "http://pki.example.edu/root.crt"

// privateCAServer is an LDAPS listener on 127.0.0.1 whose certificate comes
// from an intermediate CA of a private root; it sends leaf + intermediate,
// not the root, as AD DCs do. The intermediate names the root by AIA.
func privateCAServer(t *testing.T) (url string, leaf, inter, root *x509.Certificate) {
	t.Helper()
	gen := func(tmpl, parent *x509.Certificate, signer *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if signer == nil {
			signer, parent = key, tmpl
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		return c, key
	}
	ca := func(name string, n int64) *x509.Certificate {
		return &x509.Certificate{SerialNumber: big.NewInt(n), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour),
			NotAfter: time.Now().AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	}
	root, rootKey := gen(ca("Corp Root", 1), nil, nil)
	it := ca("Corp Issuing", 2)
	it.IssuingCertificateURL = []string{rootAIA}
	inter, interKey := gen(it, root, rootKey)
	leaf, key := gen(&x509.Certificate{SerialNumber: big.NewInt(3), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 1, 0),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}, inter, interKey)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf.Raw, inter.Raw}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.(*tls.Conn).Handshake()
			c.Close()
		}
	}()
	return "ldaps://" + ln.Addr().String(), leaf, inter, root
}

// pinnedTarget writes a config whose target is url, pinned to pin.
func pinnedTarget(t *testing.T, url, pin string) string {
	t.Helper()
	path := templateCopy(t)
	data, _ := os.ReadFile(path)
	s := strings.Replace(string(data), "  url: ldap://ldap.example.edu:389\n  start_tls: true\n  ca_file: ldap-ca.pem ",
		"  url: "+url+"\n  start_tls: false\n  tls_fingerprint: [\""+pin+"\"]", 1)
	if s == string(data) {
		t.Fatal("template changed: no target url/start_tls/ca_file lines")
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeIssuers(t *testing.T, m map[string]*x509.Certificate) {
	old := issuerFetch
	issuerFetch = func(*config.Config, string, time.Duration) ldapconn.IssuerFetcher {
		return func(_ context.Context, u string) ([]*x509.Certificate, error) {
			if c := m[u]; c != nil {
				return []*x509.Certificate{c}, nil
			}
			return nil, errors.New("no answer")
		}
	}
	t.Cleanup(func() { issuerFetch = old })
}

func pemCerts(t *testing.T, path string) []*x509.Certificate {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []*x509.Certificate
	for b, rest := pem.Decode(data); b != nil; b, rest = pem.Decode(rest) {
		c, _ := x509.ParseCertificate(b.Bytes)
		out = append(out, c)
	}
	return out
}

// migrate runs one real (or dry) run's pin watch: the dial reports that the
// pinned server sent its CA, then Migrate runs.
func migrate(t *testing.T, path, url string, dryRun bool) (*pinWatch, string) {
	t.Helper()
	var log bytes.Buffer
	w, stop := watchPins(path, &log, dryRun)
	defer stop()
	ldapconn.PinnedCASent(url)
	w.Migrate(context.Background())
	w.Migrate(context.Background()) // once per run
	return w, log.String()
}

// A pinned side whose servers sent their intermediate CA switches to a
// ca_file with the intermediate and the root fetched through AIA (the root
// signed it), once; every renewed leaf or intermediate of that root then
// verifies.
func TestMigratePinsToCA(t *testing.T) {
	withNoSystemRoots(t)
	url, leaf, inter, root := privateCAServer(t)
	path := pinnedTarget(t, url, ldapconn.Fingerprint(leaf))
	fakeIssuers(t, map[string]*x509.Certificate{rootAIA: root})

	w, log := migrate(t, path, url, false)
	cfg, err := config.Load(path)
	if err != nil || len(cfg.Target.TLSFingerprint) != 0 || cfg.Target.CAFile != filepath.Join(filepath.Dir(path), "target-ca.pem") {
		t.Fatalf("%v %+v\n%s", err, cfg.Target, log)
	}
	if got := pemCerts(t, cfg.Target.CAFile); len(got) != 2 || !got[0].Equal(inter) || !got[1].Equal(root) {
		t.Errorf("target-ca.pem: %d certificates", len(got))
	}
	if st, _ := os.Stat(cfg.Target.CAFile); st.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", st.Mode())
	}
	want := "dolly: warning: target: switched from tls_fingerprint to ca_file target-ca.pem (CA: Corp Issuing, Corp Root); renewed server certificates from this CA now work without a change\n"
	if log != want || len(w.Switched()) != 1 {
		t.Errorf("log:\n%s", log)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "# with upg.from") {
		t.Error("comments lost")
	}
	// The written ca_file verifies the server, with the hostname check.
	tc, err := ldapconn.TLSConfig("127.0.0.1", cfg.Target.CAFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := tls.Dial("tcp", strings.TrimPrefix(url, "ldaps://"), tc)
	if err != nil {
		t.Fatalf("ca_file doesn't verify the server: %v", err)
	}
	c.Close()
}

func withNoSystemRoots(t *testing.T) {
	old := ldapconn.SystemRoots
	ldapconn.SystemRoots = func() (*x509.CertPool, error) { return x509.NewCertPool(), nil }
	t.Cleanup(func() { ldapconn.SystemRoots = old })
}

// A forged or unreachable root is not used: the intermediate the servers
// sent is the anchor, and the line says so.
func TestMigrateWithoutRoot(t *testing.T) {
	withNoSystemRoots(t)
	url, leaf, inter, _ := privateCAServer(t)
	_, _, _, forged := privateCAServer(t) // another "Corp Root"
	path := pinnedTarget(t, url, ldapconn.Fingerprint(leaf))
	fakeIssuers(t, map[string]*x509.Certificate{rootAIA: forged})
	_, log := migrate(t, path, url, false)
	cfg, err := config.Load(path)
	if err != nil || cfg.Target.CAFile == "" {
		t.Fatalf("%v\n%s", err, log)
	}
	if got := pemCerts(t, cfg.Target.CAFile); len(got) != 1 || !got[0].Equal(inter) {
		t.Errorf("target-ca.pem: %d certificates", len(got))
	}
	if !strings.Contains(log, "The root CA was not found") || !strings.Contains(log, "no self-signed root CA there signed it") {
		t.Errorf("log:\n%s", log)
	}
}

// Nothing is written when a URL's leaf matches no pin or a URL is down,
// when the new config does not validate (both files restored), or in a
// dry run.
func TestMigrateRefuses(t *testing.T) {
	withNoSystemRoots(t)
	url, leaf, _, root := privateCAServer(t)
	fakeIssuers(t, map[string]*x509.Certificate{rootAIA: root})
	other := ldapconn.Fingerprint(&x509.Certificate{Raw: []byte{1}})
	unchanged := func(t *testing.T, path, before, log string, want string) {
		t.Helper()
		if after, _ := os.ReadFile(path); string(after) != before {
			t.Errorf("config changed:\n%s", after)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), "target-ca.pem")); err == nil {
			t.Error("target-ca.pem written")
		}
		if !strings.Contains(log, want) {
			t.Errorf("log:\n%s", log)
		}
	}
	t.Run("pin mismatch", func(t *testing.T) {
		path := pinnedTarget(t, url, other)
		before, _ := os.ReadFile(path)
		_, log := migrate(t, path, url, false)
		unchanged(t, path, string(before), log, "dolly: target: tls_fingerprint kept, the switch to ca_file failed (the next run tries again): "+url+": TLS handshake")
	})
	t.Run("server down", func(t *testing.T) {
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		down := "ldaps://" + ln.Addr().String()
		ln.Close()
		path := pinnedTarget(t, down, ldapconn.Fingerprint(leaf))
		before, _ := os.ReadFile(path)
		_, log := migrate(t, path, down, false)
		unchanged(t, path, string(before), log, "tls_fingerprint kept")
	})
	t.Run("invalid result", func(t *testing.T) {
		old := reloadConfig
		reloadConfig = func(string) (*config.Config, error) { return nil, errors.New("broken") }
		t.Cleanup(func() { reloadConfig = old })
		path := pinnedTarget(t, url, ldapconn.Fingerprint(leaf))
		before, _ := os.ReadFile(path)
		_, log := migrate(t, path, url, false)
		unchanged(t, path, string(before), log, "the original files were restored: broken")
	})
	t.Run("dry run", func(t *testing.T) {
		path := pinnedTarget(t, url, ldapconn.Fingerprint(leaf))
		before, _ := os.ReadFile(path)
		w, log := migrate(t, path, url, true)
		unchanged(t, path, string(before), log, "the next real run or dolly check switches this side from tls_fingerprint to ca_file (--dry-run writes nothing)")
		if len(w.Switched()) != 0 {
			t.Error("dry run switched")
		}
	})
}

// caFileTarget writes a config whose target ca_file is name beside it,
// holding certs.
func caFileTarget(t *testing.T, name string, certs ...*x509.Certificate) (cfgPath, caPath string) {
	t.Helper()
	cfgPath = templateCopy(t)
	data, _ := os.ReadFile(cfgPath)
	s := strings.Replace(string(data), "  ca_file: ldap-ca.pem ", "  ca_file: "+name+" ", 1)
	if s == string(data) {
		t.Fatal("template changed: no target ca_file line")
	}
	if err := os.WriteFile(cfgPath, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	for _, c := range certs {
		pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	caPath = filepath.Join(filepath.Dir(cfgPath), name)
	if err := os.WriteFile(caPath, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return cfgPath, caPath
}

func runMigrate(path string, debug ...bool) (*pinWatch, string) {
	var log bytes.Buffer
	w, stop := watchPins(path, &log, false)
	w.debug = len(debug) > 0
	defer stop()
	w.Migrate(context.Background())
	return w, log.String()
}

// A ca_file that Dolly wrote with only the intermediate gets the root that
// signed it, one time; a ca_file the owner named otherwise is never
// touched; a failed lookup is one line and changes nothing.
func TestCompleteCAFile(t *testing.T) {
	_, _, inter, root := privateCAServer(t)
	t.Run("root added once", func(t *testing.T) {
		fakeIssuers(t, map[string]*x509.Certificate{rootAIA: root})
		path, ca := caFileTarget(t, "target-ca.pem", inter)
		w, log := runMigrate(path)
		if got := pemCerts(t, ca); len(got) != 2 || !got[0].Equal(inter) || !got[1].Equal(root) {
			t.Fatalf("%d certificates\n%s", len(got), log)
		}
		if log != "dolly: warning: target: added the root CA Corp Root to ca_file target-ca.pem (it signed the CA certificate there); a new intermediate CA from this root now works without a change\n" || len(w.Switched()) != 1 {
			t.Errorf("log:\n%s", log)
		}
		fakeIssuers(t, nil) // the next run needs no fetch
		if _, log := runMigrate(path); log != "" {
			t.Errorf("second run:\n%s", log)
		}
	})
	t.Run("owner's file", func(t *testing.T) {
		fakeIssuers(t, map[string]*x509.Certificate{rootAIA: root})
		path, ca := caFileTarget(t, "corp-ca.pem", inter)
		if _, log := runMigrate(path); log != "" || len(pemCerts(t, ca)) != 1 {
			t.Errorf("log:\n%s", log)
		}
	})
	t.Run("AIA fails", func(t *testing.T) {
		fakeIssuers(t, nil)
		path, ca := caFileTarget(t, "target-ca.pem", inter)
		if _, log := runMigrate(path); log != "" {
			t.Errorf("a scheduled run logs the failure every time:\n%s", log)
		}
		w, log := runMigrate(path, true)
		if len(pemCerts(t, ca)) != 1 || len(w.Switched()) != 0 ||
			!strings.HasPrefix(log, "dolly: target: the ca_file has no root CA, and finding it failed (the next run tries again): the issuer of Corp Issuing: ") {
			t.Errorf("log:\n%s", log)
		}
	})
}

type rootSearcher struct{ root *x509.Certificate }

func (r rootSearcher) Search(req *ldap.SearchRequest) (*ldap.SearchResult, error) {
	e := ldap.NewEntry(req.BaseDN, nil)
	e.Attributes = []*ldap.EntryAttribute{{Name: req.Attributes[0], ByteValues: [][]byte{r.root.Raw}}}
	return &ldap.SearchResult{Entries: []*ldap.Entry{e}}, nil
}

// Hostless ldap:/// URLs go to aiaDial for the side; nothing else does, and
// without a config (fetch-cert) they are not read.
func TestIssuerFetchDispatch(t *testing.T) {
	_, _, _, root := privateCAServer(t)
	var dialed []string
	old := aiaDial
	aiaDial = func(_ context.Context, _ *config.Config, section string) (ldapconn.Searcher, func(), error) {
		dialed = append(dialed, section)
		return rootSearcher{root}, func() {}, nil
	}
	t.Cleanup(func() { aiaDial = old })
	cfg := &config.Config{}
	got, err := defaultIssuerFetch(cfg, "source", time.Second)(context.Background(), "LDAP:///CN=Corp%20Root,CN=AIA?cACertificate?base")
	if err != nil || len(got) != 1 || !got[0].Equal(root) || len(dialed) != 1 || dialed[0] != "source" {
		t.Fatalf("%v %v", err, dialed)
	}
	for _, c := range []struct {
		cfg *config.Config
		url string
	}{{nil, "ldap:///CN=x"}, {cfg, "ldap://evil.example.org/CN=x"}, {cfg, "ftp://x/y"}} {
		if _, err := defaultIssuerFetch(c.cfg, "source", time.Second)(context.Background(), c.url); err == nil {
			t.Errorf("%s fetched", c.url)
		}
	}
	if len(dialed) != 1 {
		t.Errorf("dialed %v", dialed)
	}
}

// The AIA bind never goes over a plaintext target connection.
func TestAIADialNeedsTLS(t *testing.T) {
	cfg := &config.Config{}
	cfg.Target.URL, cfg.Target.BindPassword = "ldap://127.0.0.1:1", "secret"
	if _, _, err := defaultAIADial(context.Background(), cfg, "target"); err == nil || !strings.Contains(err.Error(), "no TLS") {
		t.Errorf("%v", err)
	}
}

// A server that sends the pinned leaf (public) and a chain, but does not
// hold the leaf's private key, never completes the handshake: nothing is
// written, whatever CA certificates it sent.
func TestMigrateNeedsLeafKey(t *testing.T) {
	withNoSystemRoots(t)
	_, leaf, inter, root := privateCAServer(t)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf.Raw, inter.Raw}, PrivateKey: other}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.(*tls.Conn).Handshake()
			c.Close()
		}
	}()
	url := "ldaps://" + ln.Addr().String()
	fakeIssuers(t, map[string]*x509.Certificate{rootAIA: root})
	path := pinnedTarget(t, url, ldapconn.Fingerprint(leaf))
	before, _ := os.ReadFile(path)
	_, log := migrate(t, path, url, false)
	if after, _ := os.ReadFile(path); string(after) != string(before) || !strings.Contains(log, "tls_fingerprint kept") {
		t.Errorf("log:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "target-ca.pem")); err == nil {
		t.Error("target-ca.pem written")
	}
}
