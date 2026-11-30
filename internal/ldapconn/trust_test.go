package ldapconn

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

type testCA struct {
	cert *x509.Certificate
	key  crypto.Signer
}

func newCA(t *testing.T, name string) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return testCA{c, key}
}

// issue makes a server certificate signed by ca. An empty cn leaves the
// subject empty, as the real AD DCs send it; then only the SANs name the
// server.
func (ca testCA) issue(t *testing.T, cn string, dns []string, ips ...net.IP) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 1, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: dns, IPAddresses: ips}
	if cn != "" {
		tmpl.Subject = pkix.Name{CommonName: cn}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key}, leaf
}

// withRoots makes certs the "system" roots for the test (a publicly
// trusted CA, simulated).
func withRoots(t *testing.T, certs ...*x509.Certificate) {
	t.Helper()
	old := SystemRoots
	SystemRoots = func() (*x509.CertPool, error) {
		p := x509.NewCertPool()
		for _, c := range certs {
			p.AddCert(c)
		}
		return p, nil
	}
	t.Cleanup(func() { SystemRoots = old })
}

func TestDecideTrust(t *testing.T) {
	ca, ca2 := newCA(t, "Corp Root"), newCA(t, "Other Root")
	_, leaf := ca.issue(t, "", []string{"dc01.example.edu"}) // empty subject, SAN only
	_, leaf2 := ca.issue(t, "dc02.example.edu", []string{"dc02.example.edu"})
	_, other := ca2.issue(t, "", []string{"dc03.example.edu"})
	_, noSAN := ca.issue(t, "dc04.example.edu", nil)
	_, self := expiredCert(t)
	chain := func(c *x509.Certificate, cas ...testCA) []*x509.Certificate {
		out := []*x509.Certificate{c}
		for _, a := range cas {
			out = append(out, a.cert)
		}
		return out
	}

	t.Run("system CAs", func(t *testing.T) {
		withRoots(t, ca.cert)
		for _, ch := range [][]*x509.Certificate{chain(leaf, ca), chain(leaf)} {
			if got, _ := DecideTrust([]string{"dc01.example.edu"}, [][]*x509.Certificate{ch}); got.Kind != TrustSystem || got.CAs != nil {
				t.Errorf("%+v", got)
			}
		}
	})
	withRoots(t)
	t.Run("the CA the servers sent, merged without duplicates", func(t *testing.T) {
		got, _ := DecideTrust([]string{"dc01.example.edu", "dc02.example.edu", "dc03.example.edu"},
			[][]*x509.Certificate{chain(leaf, ca), chain(leaf2, ca), chain(other, ca2)})
		if got.Kind != TrustCA || len(got.CAs) != 2 || got.CAs[0] != ca.cert || got.CAs[1] != ca2.cert || len(got.Pins) != 3 {
			t.Errorf("%+v", got)
		}
	})
	for _, c := range []struct {
		name, host string
		chain      []*x509.Certificate
		reason     string
	}{
		{"self-signed", "ldap.example.org", []*x509.Certificate{self}, "is self-signed"},
		{"no CA sent", "dc01.example.edu", chain(leaf), "sent only its own certificate"},
		{"another name", "ldap.example.edu", chain(leaf, ca), "not ldap.example.edu"},
		{"no SAN", "dc04.example.edu", chain(noSAN, ca), "dc04.example.edu"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _ := DecideTrust([]string{c.host}, [][]*x509.Certificate{c.chain})
			if got.Kind != TrustPin || got.CAs != nil || len(got.Pins) != 1 || got.Pins[0] != Fingerprint(c.chain[0]) || !strings.Contains(got.Reason, c.reason) {
				t.Errorf("%+v", got)
			}
		})
	}
	t.Run("no certificate", func(t *testing.T) {
		if _, err := DecideTrust([]string{"dc01.example.edu"}, [][]*x509.Certificate{nil}); err == nil {
			t.Error("an empty chain must be an error")
		}
	})
	t.Run("one DC that can't verify pins them all", func(t *testing.T) {
		got, _ := DecideTrust([]string{"dc01.example.edu", "ldap.example.org"}, [][]*x509.Certificate{chain(leaf, ca), {self}})
		if got.Kind != TrustPin || len(got.Pins) != 2 || got.Pins[0] != Fingerprint(leaf) {
			t.Errorf("%+v", got)
		}
	})
}

// A pinned server whose certificate changed is accepted only if the new
// chain verifies against the system roots with the hostname; then
// PinChanged gets the URL and the new fingerprint.
func TestPinnedCertificateChanged(t *testing.T) {
	ca := newCA(t, "Public Root")
	good, leaf := ca.issue(t, "", nil, net.ParseIP("127.0.0.1"))
	wrongName, _ := ca.issue(t, "", []string{"elsewhere.example.org"})
	oldPin := "sha256:" + strings.TrimSuffix(strings.Repeat("00:", 32), ":")
	var calls []string
	old := PinChanged
	PinChanged = func(u, fp string) { calls = append(calls, u+" "+fp) }
	t.Cleanup(func() { PinChanged = old })
	dial := func(cert tls.Certificate) (string, error) {
		url := "ldaps://" + tlsServer(t, cert, false)
		c, err := Dial(context.Background(), Options{URL: url, Pins: []string{oldPin}, Timeout: 2 * time.Second, BindDN: "cn=x", Password: "p"})
		if err == nil {
			c.Close()
		}
		return url, err
	}

	withRoots(t, ca.cert)
	url, err := dial(good)
	if err != nil || len(calls) != 1 || calls[0] != url+" "+Fingerprint(leaf) {
		t.Fatalf("verified change: %v %v", err, calls)
	}
	calls = nil
	if _, err := dial(wrongName); err == nil || !strings.Contains(err.Error(), "matches no tls_fingerprint") || len(calls) != 0 {
		t.Errorf("another name: %v %v", err, calls)
	}
	withRoots(t) // the CA is not trusted
	if _, err := dial(good); err == nil || !strings.Contains(err.Error(), "does not verify against the system CAs") ||
		!strings.Contains(err.Error(), "dolly fetch-cert") || len(calls) != 0 {
		t.Errorf("untrusted change: %v %v", err, calls)
	}
}
