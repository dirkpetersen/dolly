package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dirkpetersen/dolly/internal/config"
	"github.com/dirkpetersen/dolly/internal/ldapconn"
)

// caServer is an LDAPS listener on 127.0.0.1 whose certificate (IP SAN
// 127.0.0.1) is issued by a private CA; it sends the CA in the chain.
func caServer(t *testing.T) (url string, ca *x509.Certificate) {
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
	ca, caKey := gen(&x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, nil, nil)
	leaf, key := gen(&x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 1, 0),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}, ca, caKey)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf.Raw, ca.Raw}, PrivateKey: key}}})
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
	return "ldaps://" + ln.Addr().String(), ca
}

// fetch-cert decides per side: a chain the system CAs verify needs nothing
// (ca_file and tls_fingerprint go), and a leaf that verifies against the CA
// the server sent gets that CA as <side>-ca.pem (0644) and ca_file.
func TestFetchCertDecidesTrust(t *testing.T) {
	url, ca := caServer(t)
	t.Run("the CA the server sent", func(t *testing.T) {
		path := pinConfig(t, 0o600)
		code, out, errs := runCLI("fetch-cert", "--source", url, "--target", url, "--config", path, "--yes")
		if code != 0 || !strings.Contains(out, "source TLS: the certificates verify against the CA certificates the servers sent: ca_file source-ca.pem (1 certificates)") {
			t.Fatalf("exit %d\n%s\n%s", code, out, errs)
		}
		cfg, err := config.Load(path)
		if err != nil || len(cfg.Source.TLSFingerprint) != 0 || len(cfg.Target.TLSFingerprint) != 0 ||
			cfg.Source.CAFile != filepath.Join(filepath.Dir(path), "source-ca.pem") || cfg.Target.CAFile != filepath.Join(filepath.Dir(path), "target-ca.pem") {
			t.Fatalf("%v %+v %+v", err, cfg.Source, cfg.Target)
		}
		data, _ := os.ReadFile(cfg.Source.CAFile)
		if b, rest := pem.Decode(data); b == nil || !bytes.Equal(b.Bytes, ca.Raw) || len(bytes.TrimSpace(rest)) != 0 {
			t.Errorf("source-ca.pem:\n%s", data)
		}
		if st, _ := os.Stat(cfg.Target.CAFile); st.Mode().Perm()&^0o644 != 0 || st.Mode().Perm()&0o600 != 0o600 {
			t.Errorf("mode %v", st.Mode())
		}
		// The written ca_file verifies the server, with the hostname check.
		tc, err := ldapconn.TLSConfig("127.0.0.1", cfg.Source.CAFile, nil)
		if err != nil {
			t.Fatal(err)
		}
		c, err := tls.Dial("tcp", strings.TrimPrefix(url, "ldaps://"), tc)
		if err != nil {
			t.Fatalf("ca_file doesn't verify the server: %v", err)
		}
		c.Close()
	})
	t.Run("the system CAs", func(t *testing.T) {
		old := ldapconn.SystemRoots
		ldapconn.SystemRoots = func() (*x509.CertPool, error) { p := x509.NewCertPool(); p.AddCert(ca); return p, nil }
		t.Cleanup(func() { ldapconn.SystemRoots = old })
		path := pinConfig(t, 0o600)
		code, out, errs := runCLI("fetch-cert", "--target", url, "--config", path, "--yes")
		if code != 0 || !strings.Contains(out, "target TLS: the certificates verify against the system CAs: no ca_file and no tls_fingerprint") {
			t.Fatalf("exit %d\n%s\n%s", code, out, errs)
		}
		data, _ := os.ReadFile(path)
		cfg, err := config.Load(path)
		if err != nil || cfg.Target.CAFile != "" || len(cfg.Target.TLSFingerprint) != 0 || cfg.Source.CAFile == "" {
			t.Errorf("%v\n%s", err, data)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), "target-ca.pem")); err == nil {
			t.Error("a CA file was written")
		}
	})
}

// A changed certificate that ldapconn accepted (it verified against the
// system CAs) replaces the pin at the URL's index; the warning is printed
// once per URL and fingerprint, and a failed write is only a warning.
func TestPinWatch(t *testing.T) {
	fp := func(b byte) string { return ldapconn.Fingerprint(&x509.Certificate{Raw: []byte{b}}) }
	path := filepath.Join(t.TempDir(), "dolly.yaml")
	data, _ := os.ReadFile(templateCopy(t))
	s := strings.Replace(string(data), "  ca_file: ad-ca.pem", `  tls_fingerprint: ["`+fp(1)+`", "`+fp(2)+`"]  # one per DC`, 1)
	if s == string(data) {
		t.Fatal("template changed: no source ca_file line")
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	w, stop := watchPins(path, &log, false)
	defer stop()
	ldapconn.PinChanged("ldaps://dc02.example.edu:636", fp(9))
	ldapconn.PinChanged("ldaps://dc02.example.edu:636", fp(9)) // a second dial in the same run
	cfg, err := config.Load(path)
	if err != nil || strings.Join(cfg.Source.TLSFingerprint, ",") != fp(1)+","+fp(9) {
		t.Fatalf("%v %v", err, cfg.Source.TLSFingerprint)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), "# one per DC") {
		t.Errorf("comment lost:\n%s", got)
	}
	want := "dolly: ldaps://dc02.example.edu:636: certificate changed; it verifies against the system CAs, so tls_fingerprint was updated"
	if strings.Count(log.String(), want) != 1 || len(w.URLs()) != 1 {
		t.Errorf("log:\n%s", log.String())
	}

	// A URL without a pin in the config: a warning, nothing written.
	log.Reset()
	ldapconn.PinChanged("ldaps://unknown.example.edu", fp(3))
	if after, _ := os.ReadFile(path); !bytes.Equal(after, got) || !strings.Contains(log.String(), "dolly: warning: ldaps://unknown.example.edu: certificate changed") ||
		!strings.Contains(log.String(), "the config has no tls_fingerprint for this URL") {
		t.Errorf("log:\n%s", log.String())
	}
	stop()
	if ldapconn.PinChanged != nil {
		t.Error("stop left the hook set")
	}
}

// With fewer pins than URLs the index means nothing, so the new pin is added.
func TestRepinConfigLists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dolly.yaml")
	data, _ := os.ReadFile(templateCopy(t))
	one, two := "sha256:"+strings.TrimSuffix(strings.Repeat("AA:", 32), ":"), "sha256:"+strings.TrimSuffix(strings.Repeat("BB:", 32), ":")
	s := strings.Replace(string(data), "  ca_file: ad-ca.pem", `  tls_fingerprint: ["`+one+`"]`, 1)
	s = strings.Replace(s, "  ca_file: ldap-ca.pem", `  tls_fingerprint: ["`+one+`"]`, 1)
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := repinConfig(path, cfg.Source.URLs[1], two); err != nil {
		t.Fatal(err)
	}
	if err := repinConfig(path, cfg.Target.URL, two); err != nil {
		t.Fatal(err)
	}
	if cfg, err = config.Load(path); err != nil || strings.Join(cfg.Source.TLSFingerprint, ",") != one+","+two || strings.Join(cfg.Target.TLSFingerprint, ",") != two {
		t.Errorf("%v %v %v", err, cfg.Source.TLSFingerprint, cfg.Target.TLSFingerprint)
	}
}

// A dry run only warns about a changed certificate: the config stays as it is.
func TestPinWatchDryRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dolly.yaml")
	data, _ := os.ReadFile(templateCopy(t))
	one := ldapconn.Fingerprint(&x509.Certificate{Raw: []byte{1}})
	s := strings.Replace(string(data), "  ca_file: ldap-ca.pem", `  tls_fingerprint: ["`+one+`"]`, 1)
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	w, stop := watchPins(path, &log, true)
	defer stop()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ldapconn.PinChanged(cfg.Target.URL, ldapconn.Fingerprint(&x509.Certificate{Raw: []byte{2}}))
	if after, _ := os.ReadFile(path); string(after) != s || len(w.URLs()) != 0 ||
		!strings.Contains(log.String(), "--dry-run writes nothing, so the next real run or dolly check updates tls_fingerprint") {
		t.Errorf("log:\n%s", log.String())
	}
}
