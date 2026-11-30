package ldapconn

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
)

// startTLSOID is the StartTLS extended operation (RFC 4511).
const startTLSOID = "1.3.6.1.4.1.1466.20037"

// secure upgrades raw: StartTLS then a TLS handshake for ldap:// with
// startTLS, the implicit TLS handshake for ldaps://, nothing for plain
// ldap://. StartTLS is sent by hand rather than through go-ldap, whose
// StartTLS flattens the handshake error and so loses the server's
// certificates (needed for the fingerprint hint).
func secure(ctx context.Context, raw net.Conn, addr, scheme string, startTLS bool, cfg *tls.Config) (net.Conn, error) {
	if scheme == "ldap" {
		if !startTLS {
			return raw, nil
		}
		if err := sendStartTLS(raw); err != nil {
			return nil, fmt.Errorf("StartTLS with %s: %w", addr, err)
		}
	}
	tc := tls.Client(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("TLS handshake with %s: %w", addr, err)
	}
	return tc, nil
}

// sendStartTLS sends the StartTLS request and reads its answer.
func sendStartTLS(c net.Conn) error {
	p := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "LDAP Request")
	p.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, int64(1), "MessageID"))
	r := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationExtendedRequest, nil, "Start TLS")
	r.AppendChild(ber.NewString(ber.ClassContext, ber.TypePrimitive, 0, startTLSOID, "TLS Extended Command"))
	p.AppendChild(r)
	if _, err := c.Write(p.Bytes()); err != nil {
		return err
	}
	resp, err := ber.ReadPacket(c)
	if err != nil {
		return err
	}
	if len(resp.Children) < 2 || resp.Children[1].Tag != ldap.ApplicationExtendedResponse {
		return errors.New("unexpected answer to the StartTLS request")
	}
	return ldap.GetLDAPError(resp)
}

// Fingerprint returns the SHA-256 fingerprint of a certificate's DER bytes
// as sha256:AA:BB:... (the form tls_fingerprint accepts and Dolly prints).
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return formatFingerprint(sum[:])
}

func formatFingerprint(sum []byte) string {
	h := strings.ToUpper(hex.EncodeToString(sum))
	var b strings.Builder
	b.WriteString("sha256:")
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}

// ParseFingerprint normalizes a SHA-256 fingerprint given as sha256:AA:BB:...
// or plain hex, with or without colons, in any case, to Fingerprint's form.
func ParseFingerprint(s string) (string, error) {
	h := strings.TrimSpace(s)
	if len(h) >= 7 && strings.EqualFold(h[:7], "sha256:") {
		h = h[7:]
	}
	h = strings.ReplaceAll(h, ":", "")
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != sha256.Size {
		return "", fmt.Errorf("%q is not a SHA-256 fingerprint (64 hex digits, optionally sha256: and colons)", s)
	}
	return formatFingerprint(b), nil
}

var errPinMismatch = errors.New("matches no tls_fingerprint")

// SystemRoots returns the CA certificates Dolly trusts without ca_file: the
// system roots. Tests replace it.
var SystemRoots = x509.SystemCertPool

// PinChanged, if set, is called when a pinned server's leaf certificate
// matches no pin, but its chain verifies against the system roots with the
// hostname check, so the connection is accepted anyway (see pinnedConfig).
// rawURL is the URL dialed. The command layer updates the config; this
// package writes no config. It is read once per Dial.
var PinChanged func(rawURL, fingerprint string)

// PinnedCASent, if set, is called when a pinned server's leaf matches a pin
// and the server also sent CA certificates that the leaf verifies against
// (with the hostname), while the system roots don't verify it: that side
// can use a ca_file instead of the pins. rawURL is the URL dialed. The
// command layer decides; this package writes no config. Read once per Dial.
var PinnedCASent func(rawURL string)

// VerifyChain verifies chain (leaf first, as the server sent it) for host:
// a full x509 verification with the hostname, the chain's other
// certificates as intermediates, and as roots the system roots plus cas.
func VerifyChain(host string, chain, cas []*x509.Certificate) error {
	if len(chain) == 0 {
		return errors.New("the server sent no certificate")
	}
	roots, err := SystemRoots()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	} else {
		roots = roots.Clone() // never add cas to a shared pool
	}
	for _, c := range cas {
		roots.AddCert(c)
	}
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	_, err = chain[0].Verify(x509.VerifyOptions{DNSName: host, Roots: roots, Intermediates: inter})
	return err
}

// Trust kinds, decided by DecideTrust.
const (
	TrustSystem = "system" // the chains verify against the system roots: no ca_file, no pin
	TrustCA     = "ca"     // the leaves verify against the CA certificates the servers sent: ca_file
	TrustPin    = "pin"    // neither (self-signed leaf, a name the certificate doesn't list, ...): tls_fingerprint
)

// Trust is how Dolly verifies the servers of one config side.
type Trust struct {
	Kind   string
	CAs    []*x509.Certificate // TrustCA: the CA certificates for ca_file, no duplicates
	Pins   []string            // the leaf fingerprints, one per server (tls_fingerprint for TrustPin)
	Reason string              // TrustPin: why neither CA check works
}

// DecideTrust decides how to verify the servers of one side from the
// chains they sent (hosts[i] sent chains[i], leaf first). If every chain
// verifies against the system roots, nothing is needed. Else, if every
// leaf verifies (with the hostname) against the system roots plus the
// non-leaf certificates the servers sent, those go to ca_file, so a renewed
// server certificate from the same CA needs no change. Else only a leaf pin
// works.
func DecideTrust(hosts []string, chains [][]*x509.Certificate) (Trust, error) {
	t := Trust{Kind: TrustSystem}
	var failing []int
	for i, chain := range chains {
		if len(chain) == 0 {
			return Trust{}, fmt.Errorf("%s sent no certificate", hosts[i])
		}
		t.Pins = append(t.Pins, Fingerprint(chain[0]))
		if VerifyChain(hosts[i], chain, nil) != nil {
			failing = append(failing, i)
		}
	}
	if len(failing) == 0 {
		return t, nil
	}
	seen := map[string]bool{}
	for _, i := range failing {
		for _, c := range chains[i][1:] {
			if fp := Fingerprint(c); !seen[fp] {
				seen[fp] = true
				t.CAs = append(t.CAs, c)
			}
		}
	}
	for _, i := range failing {
		err := VerifyChain(hosts[i], chains[i], t.CAs)
		if err == nil {
			continue
		}
		t.Kind, t.CAs = TrustPin, nil
		leaf := chains[i][0]
		switch {
		case len(chains[i]) == 1 && bytes.Equal(leaf.RawIssuer, leaf.RawSubject):
			t.Reason = fmt.Sprintf("the certificate of %s is self-signed (%v)", hosts[i], err)
		case len(chains[i]) == 1:
			t.Reason = fmt.Sprintf("%s sent only its own certificate, not the CA that issued it (%v)", hosts[i], err)
		default:
			t.Reason = fmt.Sprintf("%s: %v", hosts[i], err)
		}
		return t, nil
	}
	t.Kind = TrustCA
	return t, nil
}

// pinnedConfig accepts a server only if its leaf certificate's SHA-256
// matches one of pins, or, if it matches none (a renewed certificate), if
// the chain verifies against the system roots with the hostname check; then
// changed (if not nil) is told the new fingerprint. caSent (if not nil) is
// called for a matching leaf that verifies against the CA certificates the
// server sent but not against the system roots (see PinnedCASent).
//
// spec: the pin authenticates the server, so the CA chain, expiry, and
// hostname are not checked for a matching leaf. This is the only place
// Dolly sets InsecureSkipVerify, and only together with VerifyConnection
// (which Go runs on every handshake, resumed ones included), which accepts
// only a pinned leaf or a full x509 verification against the system roots.
func pinnedConfig(host string, pins []string, changed func(string), caSent func()) (*tls.Config, error) {
	want := map[string]bool{}
	for _, p := range pins {
		fp, err := ParseFingerprint(p)
		if err != nil {
			return nil, fmt.Errorf("tls_fingerprint: %w", err)
		}
		want[fp] = true
	}
	return &tls.Config{
		ServerName:         host,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the server sent no certificate")
			}
			fp := Fingerprint(cs.PeerCertificates[0])
			if want[fp] {
				if caSent != nil && len(cs.PeerCertificates) > 1 && VerifyChain(host, cs.PeerCertificates, nil) != nil &&
					VerifyChain(host, cs.PeerCertificates, cs.PeerCertificates[1:]) == nil {
					caSent()
				}
				return nil
			}
			if err := VerifyChain(host, cs.PeerCertificates, nil); err != nil {
				return fmt.Errorf("server certificate %s %w, and it does not verify against the system CAs (%v)", fp, errPinMismatch, err)
			}
			if changed != nil {
				changed(fp)
			}
			return nil
		},
	}, nil
}

// FetchPinnedChain connects to an ldaps:// or ldap:// URL (StartTLS for
// ldap://) without credentials and returns the chain of a completed TLS
// handshake that pins (see pinnedConfig) accepted. Unlike FetchChain, the
// server has then proved that it holds the leaf's private key, so the
// certificates it sent with a pinned leaf are authenticated by that key.
func FetchPinnedChain(ctx context.Context, rawURL string, pins []string, timeout time.Duration) ([]*x509.Certificate, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	addr, err := hostPort(u)
	if err != nil {
		return nil, err
	}
	cfg, err := pinnedConfig(u.Hostname(), pins, nil, nil)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	deadline, _ := ctx.Deadline()
	if err := raw.SetDeadline(deadline); err != nil {
		return nil, err
	}
	c, err := secure(ctx, raw, addr, strings.ToLower(u.Scheme), true, cfg)
	if err != nil {
		return nil, timeoutHint(err, timeout)
	}
	return c.(*tls.Conn).ConnectionState().PeerCertificates, nil
}

// FetchChain connects to an ldaps:// or ldap:// URL (StartTLS for ldap://),
// runs the TLS handshake, and returns the certificate chain the server
// sent, leaf first. It sends no credentials and no bind. The chain is
// returned whether or not it verifies against the system roots (it is taken
// from the verification error), so this needs no InsecureSkipVerify.
func FetchChain(ctx context.Context, rawURL string, timeout time.Duration) ([]*x509.Certificate, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("%s: host is missing", rawURL)
	}
	addr, err := hostPort(u)
	if err != nil {
		return nil, err
	}
	cfg, err := TLSConfig(u.Hostname(), "", nil)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	deadline, _ := ctx.Deadline()
	if err := raw.SetDeadline(deadline); err != nil {
		return nil, err
	}
	c, err := secure(ctx, raw, addr, strings.ToLower(u.Scheme), true, cfg)
	var cve *tls.CertificateVerificationError
	switch {
	case errors.As(err, &cve):
		return cve.UnverifiedCertificates, nil
	case err != nil:
		return nil, timeoutHint(err, timeout)
	}
	return c.(*tls.Conn).ConnectionState().PeerCertificates, nil
}
