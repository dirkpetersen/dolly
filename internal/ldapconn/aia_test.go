package ldapconn

import (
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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
)

// sub makes an intermediate CA signed by ca, with the given AIA caIssuers URLs.
func (ca testCA) sub(t *testing.T, name string, aia ...string) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, IssuingCertificateURL: aia}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return testCA{c, key}
}

func fetchMap(m map[string][]*x509.Certificate) IssuerFetcher {
	return func(_ context.Context, u string) ([]*x509.Certificate, error) {
		if c, ok := m[u]; ok {
			return c, nil
		}
		return nil, errors.New("unreachable")
	}
}

// A root fetched through AIA is added only if it signed the child; without
// it, the sent CA certificates stay as they are and the error says why.
func TestCompleteChain(t *testing.T) {
	root := newCA(t, "Corp Root")
	forged := newCA(t, "Corp Root") // same subject, another key
	inter := root.sub(t, "Corp Issuing", "http://pki.example.edu/root.crt", "ldap:///CN=Corp%20Root,CN=AIA")
	ctx := context.Background()

	got, err := CompleteChain(ctx, []*x509.Certificate{inter.cert}, fetchMap(map[string][]*x509.Certificate{
		"ldap:///CN=Corp%20Root,CN=AIA": {forged.cert, root.cert}, // AD may hold several; only the signer counts
	}))
	if err != nil || len(got) != 2 || !got[1].Equal(root.cert) {
		t.Fatalf("root: %v %d", err, len(got))
	}
	got, err = CompleteChain(ctx, []*x509.Certificate{inter.cert}, fetchMap(map[string][]*x509.Certificate{
		"http://pki.example.edu/root.crt": {forged.cert},
	}))
	if err == nil || !strings.Contains(err.Error(), "no self-signed root CA there signed it") || len(got) != 1 {
		t.Errorf("forged root: %v %d", err, len(got))
	}
	got, err = CompleteChain(ctx, []*x509.Certificate{inter.cert}, fetchMap(nil))
	if err == nil || !strings.Contains(err.Error(), "unreachable") || len(got) != 1 {
		t.Errorf("AIA down: %v %d", err, len(got))
	}
	// Key reuse: the real root's subject and public key, but issued and
	// signed by an attacker's CA. It "signed" the intermediate, yet only a
	// self-signed root may be fetched.
	evil := newCA(t, "Evil")
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(9), Subject: root.cert.Subject,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, IssuingCertificateURL: []string{"http://evil.example.org/evil.crt"}}, evil.cert, root.cert.PublicKey, evil.key)
	if err != nil {
		t.Fatal(err)
	}
	reused, _ := x509.ParseCertificate(der)
	if inter.cert.CheckSignatureFrom(reused) != nil {
		t.Fatal("test setup: the reused key must verify the intermediate")
	}
	got, err = CompleteChain(ctx, []*x509.Certificate{inter.cert}, fetchMap(map[string][]*x509.Certificate{
		"http://pki.example.edu/root.crt": {reused}, "http://evil.example.org/evil.crt": {evil.cert},
	}))
	if err == nil || len(got) != 1 {
		t.Errorf("key reuse accepted: %v %d", err, len(got))
	}
	// An intermediate is never fetched, even a real one.
	issuing := root.sub(t, "Issuing 2")
	leafCA := issuing.sub(t, "Leaf CA", "http://pki.example.edu/issuing2.crt")
	if got, err := CompleteChain(ctx, []*x509.Certificate{leafCA.cert}, fetchMap(map[string][]*x509.Certificate{
		"http://pki.example.edu/issuing2.crt": {issuing.cert},
	})); err == nil || len(got) != 1 {
		t.Errorf("intermediate fetched: %v %d", err, len(got))
	}
	noAIA := root.sub(t, "No AIA")
	if _, err := CompleteChain(ctx, []*x509.Certificate{noAIA.cert}, fetchMap(nil)); err == nil || !strings.Contains(err.Error(), "no AIA caIssuers URL") {
		t.Errorf("no AIA: %v", err)
	}
	if got, err := CompleteChain(ctx, []*x509.Certificate{inter.cert, root.cert}, nil); err != nil || len(got) != 2 {
		t.Errorf("complete already: %v %d", err, len(got))
	}
}

func TestHTTPIssuers(t *testing.T) {
	root := newCA(t, "Corp Root")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/root.crt":
			w.Write(root.cert.Raw)
		case "/root.pem":
			pem.Encode(w, &pem.Block{Type: "CERTIFICATE", Bytes: root.cert.Raw})
		case "/big":
			w.Write(make([]byte, maxAIASize+1))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	fetch := HTTPIssuers(2 * time.Second)
	for _, p := range []string{"/root.crt", "/root.pem"} {
		if c, err := fetch(context.Background(), srv.URL+p); err != nil || len(c) != 1 || !c[0].Equal(root.cert) {
			t.Errorf("%s: %v", p, err)
		}
	}
	for p, want := range map[string]string{"/big": "larger than", "/none": "404"} {
		if _, err := fetch(context.Background(), srv.URL+p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := fetch(context.Background(), "ldap:///CN=x"); err == nil {
		t.Error("ldap URL fetched over HTTP")
	}
}

type fakeSearcher struct {
	req  *ldap.SearchRequest
	vals [][]byte
}

func (f *fakeSearcher) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	f.req = r
	e := ldap.NewEntry(r.BaseDN, nil)
	e.Attributes = []*ldap.EntryAttribute{{Name: r.Attributes[0], ByteValues: f.vals}}
	return &ldap.SearchResult{Entries: []*ldap.Entry{e}}, nil
}

// AD's hostless ldap:/// caIssuers URL is a base-scope search on the DN.
func TestLDAPIssuers(t *testing.T) {
	root := newCA(t, "Corp Root")
	f := &fakeSearcher{vals: [][]byte{root.cert.Raw}}
	c, err := LDAPIssuers(f)(context.Background(),
		"ldap:///CN=Corp%20Root,CN=AIA,CN=Public%20Key%20Services,CN=Services,CN=Configuration,DC=example,DC=edu?cACertificate?base?objectClass=certificationAuthority")
	if err != nil || len(c) != 1 || !c[0].Equal(root.cert) {
		t.Fatalf("%v", err)
	}
	if f.req.BaseDN != "CN=Corp Root,CN=AIA,CN=Public Key Services,CN=Services,CN=Configuration,DC=example,DC=edu" ||
		f.req.Scope != ldap.ScopeBaseObject || f.req.Attributes[0] != "cACertificate" {
		t.Errorf("%+v", f.req)
	}
	if _, err := LDAPIssuers(f)(context.Background(), "ldap://host/CN=x"); err == nil {
		t.Error("a URL with a host was read")
	}
}

// A pinned leaf whose server sent a CA chain it verifies against, which the
// system roots don't verify, is reported through PinnedCASent.
func TestPinnedCASent(t *testing.T) {
	root := newCA(t, "Corp Root")
	inter := root.sub(t, "Corp Issuing")
	cert, leaf := inter.issue(t, "", nil, net.ParseIP("127.0.0.1"))
	var calls []string
	old := PinnedCASent
	PinnedCASent = func(u string) { calls = append(calls, u) }
	t.Cleanup(func() { PinnedCASent = old })
	dial := func(cert tls.Certificate) string {
		url := "ldaps://" + tlsServer(t, cert, false)
		c, err := Dial(context.Background(), Options{URL: url, Pins: []string{Fingerprint(leaf)}, Timeout: 2 * time.Second, BindDN: "cn=x", Password: "p"})
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		return url
	}
	withRoots(t)
	if url := dial(cert); len(calls) != 1 || calls[0] != url {
		t.Errorf("CA sent: %v", calls)
	}
	calls = nil
	leafOnly := tls.Certificate{Certificate: cert.Certificate[:1], PrivateKey: cert.PrivateKey}
	if dial(leafOnly); len(calls) != 0 {
		t.Errorf("leaf only: %v", calls)
	}
	withRoots(t, root.cert) // publicly trusted: the pins self-heal, nothing to switch
	if dial(cert); len(calls) != 0 {
		t.Errorf("system roots: %v", calls)
	}
}
