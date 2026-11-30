package ldapconn

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
)

// IssuerFetcher returns the certificates found at an AIA caIssuers URL.
// CompleteChain checks each one, so the fetch itself needs no trust.
type IssuerFetcher func(ctx context.Context, rawURL string) ([]*x509.Certificate, error)

const (
	maxAIAHops = 3
	maxAIASize = 64 << 10
)

// CompleteChain adds the missing roots of cas that it finds through the AIA
// caIssuers URLs, until every certificate's issuer is in the set or is the
// certificate itself, at most maxAIAHops fetches. A fetched certificate is
// used only if it is a self-signed root (its own signature verifies), its
// subject is the child's issuer, and it signed the child.
//
// spec: the child is authenticated, so a signature on it authenticates only
// the signer's public key, not the rest of a fetched certificate (its
// issuer, its AIA). A self-signed root has nothing more to trust; a fetched
// intermediate could carry the real key with an attacker's issuer, so
// intermediates are never fetched. On error the result still holds cas and
// what was found so far, and the error says why no root was reached.
//
// shortcut: PKCS #7 (.p7c) answers are not parsed, only DER and PEM; add it
// if a CA publishes only .p7c.
func CompleteChain(ctx context.Context, cas []*x509.Certificate, fetch IssuerFetcher) ([]*x509.Certificate, error) {
	out := append([]*x509.Certificate(nil), cas...)
	for hop := 0; ; hop++ {
		top := dangling(out)
		if top == nil {
			return out, nil
		}
		if hop == maxAIAHops {
			return out, fmt.Errorf("no self-signed root after %d AIA steps", maxAIAHops)
		}
		p, err := fetchIssuer(ctx, top, fetch)
		if err != nil {
			return out, fmt.Errorf("the issuer of %s: %w", subjectName(top), err)
		}
		out = append(out, p)
	}
}

// dangling returns the first certificate of set that is not self-signed and
// whose issuer is not in set, or nil.
func dangling(set []*x509.Certificate) *x509.Certificate {
	for _, c := range set {
		if bytes.Equal(c.RawIssuer, c.RawSubject) { // a root
			continue
		}
		found := false
		for _, p := range set {
			if p != c && issuedBy(c, p) {
				found = true
				break
			}
		}
		if !found {
			return c
		}
	}
	return nil
}

// issuedBy reports whether parent is a CA that issued and signed child.
func issuedBy(child, parent *x509.Certificate) bool {
	return parent.BasicConstraintsValid && parent.IsCA && bytes.Equal(child.RawIssuer, parent.RawSubject) &&
		child.CheckSignatureFrom(parent) == nil
}

func fetchIssuer(ctx context.Context, child *x509.Certificate, fetch IssuerFetcher) (*x509.Certificate, error) {
	if len(child.IssuingCertificateURL) == 0 {
		return nil, errors.New("the certificate has no AIA caIssuers URL")
	}
	var errs []error
	for _, u := range child.IssuingCertificateURL {
		certs, err := fetch(ctx, u)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", u, err))
			continue
		}
		for _, c := range certs {
			if bytes.Equal(c.RawIssuer, c.RawSubject) && c.CheckSignatureFrom(c) == nil && issuedBy(child, c) {
				return c, nil
			}
		}
		errs = append(errs, fmt.Errorf("%s: no self-signed root CA there signed it", u))
	}
	return nil, errors.Join(errs...)
}

func subjectName(c *x509.Certificate) string {
	if c.Subject.CommonName != "" {
		return c.Subject.CommonName
	}
	return c.Subject.String()
}

// HTTPIssuers fetches http:// and https:// caIssuers URLs (DER or PEM, at
// most 64 KB), each within timeout.
func HTTPIssuers(timeout time.Duration) IssuerFetcher {
	client := &http.Client{Timeout: timeout}
	return func(ctx context.Context, rawURL string) ([]*x509.Certificate, error) {
		if s := strings.ToLower(Scheme(rawURL)); s != "http" && s != "https" {
			return nil, errors.New("not an http:// or https:// URL")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %s", resp.Status)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxAIASize+1))
		if err != nil {
			return nil, err
		}
		if len(data) > maxAIASize {
			return nil, fmt.Errorf("larger than %d bytes", maxAIASize)
		}
		return parseCerts(data)
	}
}

// LDAPIssuers reads hostless ldap:///<DN>?<attribute>... caIssuers URLs (as
// AD Certificate Services writes them) from conn, an authenticated
// connection to a server of the same directory, with a base-scope search.
func LDAPIssuers(conn Searcher) IssuerFetcher {
	return func(_ context.Context, rawURL string) ([]*x509.Certificate, error) {
		if len(rawURL) < 8 || !strings.EqualFold(rawURL[:8], "ldap:///") {
			return nil, errors.New("not an ldap:/// URL")
		}
		escDN, query, _ := strings.Cut(rawURL[8:], "?")
		dn, err := url.PathUnescape(escDN)
		if err != nil {
			return nil, err
		}
		attr, _, _ := strings.Cut(query, "?")
		if attr == "" {
			attr = "cACertificate"
		}
		res, err := conn.Search(ldap.NewSearchRequest(dn, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 0, false,
			"(objectClass=*)", []string{attr}, nil))
		if err != nil {
			return nil, err
		}
		var certs []*x509.Certificate
		for _, e := range res.Entries {
			for _, v := range e.GetRawAttributeValues(attr) {
				if cs, err := parseCerts(v); err == nil {
					certs = append(certs, cs...)
				}
			}
		}
		if len(certs) == 0 {
			return nil, fmt.Errorf("no certificate in %s", attr)
		}
		return certs, nil
	}
}

// parseCerts reads DER (one or more certificates) or PEM.
func parseCerts(data []byte) ([]*x509.Certificate, error) {
	if certs, err := x509.ParseCertificates(data); err == nil && len(certs) > 0 {
		return certs, nil
	}
	var certs []*x509.Certificate
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, err
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, errors.New("no DER or PEM certificate")
	}
	return certs, nil
}
