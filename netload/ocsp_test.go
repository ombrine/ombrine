package netload

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A test PKI: a CA, leaves with and without Must-Staple, delegated OCSP
// responders, and an unrelated CA; responses are built by hand so that
// every field can be wrong.

type ocspTestCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newOCSPTestCA(t testing.TB, name string) *ocspTestCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &ocspTestCA{cert: c, key: key}
}

// issue signs a certificate: a server leaf for names (mustStaple adds the
// TLS Feature extension), or with eku a responder certificate.
func (ca *ocspTestCA) issue(t testing.TB, serial int64, mustStaple bool, eku []x509.ExtKeyUsage, names ...string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "cert " + big.NewInt(serial).String()},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  eku,
		DNSNames:     names,
	}
	if eku == nil {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	if mustStaple {
		v, _ := asn1.Marshal([]int{5})
		tmpl.ExtraExtensions = []pkix.Extension{{Id: oidTLSFeature, Value: v}}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, key
}

type ocspSpec struct {
	status     int // 0 good, 1 revoked, 2 unknown
	reason     int // revocation reason, -1 none
	thisUpdate time.Time
	nextUpdate time.Time // zero: absent
	serial     *big.Int  // nil: the leaf's
	signer     *x509.Certificate
	signerKey  *ecdsa.PrivateKey
	byKey      bool                // ResponderID byKey
	certs      []*x509.Certificate // embedded
	respStatus int                 // OCSPResponseStatus
	badSig     bool
	hashSHA256 bool // CertID hashes
}

func tlv(class, tag int, compound bool, parts ...[]byte) []byte {
	b, err := asn1.Marshal(asn1.RawValue{Class: class, Tag: tag, IsCompound: compound, Bytes: bytes.Join(parts, nil)})
	if err != nil {
		panic(err)
	}
	return b
}

func seqOf(parts ...[]byte) []byte { return tlv(asn1.ClassUniversal, asn1.TagSequence, true, parts...) }

func mustMarshal(v any, params string) []byte {
	b, err := asn1.MarshalWithParams(v, params)
	if err != nil {
		panic(err)
	}
	return b
}

// buildOCSP returns a DER OCSP response about leaf (issued by issuer).
func buildOCSP(t testing.TB, leaf, issuer *x509.Certificate, s ocspSpec) []byte {
	t.Helper()
	now := time.Now()
	if s.thisUpdate.IsZero() {
		s.thisUpdate = now.Add(-time.Hour)
	}
	serial := s.serial
	if serial == nil {
		serial = leaf.SerialNumber
	}
	key, _ := spkiBits(issuer)
	hashOID := oidSHA1
	var nh, kh []byte
	if s.hashSHA256 {
		hashOID = oidSHA256
		a, b := sha256.Sum256(issuer.RawSubject), sha256.Sum256(key)
		nh, kh = a[:], b[:]
	} else {
		a, b := sha1.Sum(issuer.RawSubject), sha1.Sum(key)
		nh, kh = a[:], b[:]
	}
	certID := seqOf(seqOf(mustMarshal(hashOID, ""), []byte{5, 0}), mustMarshal(nh, ""), mustMarshal(kh, ""), mustMarshal(serial, ""))
	var status []byte
	switch s.status {
	case 0:
		status = tlv(asn1.ClassContextSpecific, 0, false)
	case 1:
		parts := [][]byte{mustMarshal(now.Add(-2*time.Hour).UTC(), "generalized")}
		if s.reason >= 0 {
			parts = append(parts, tlv(asn1.ClassContextSpecific, 0, true, mustMarshal(asn1.Enumerated(s.reason), "")))
		}
		status = tlv(asn1.ClassContextSpecific, 1, true, parts...)
	default:
		status = tlv(asn1.ClassContextSpecific, 2, false)
	}
	single := [][]byte{certID, status, mustMarshal(s.thisUpdate.UTC(), "generalized")}
	if !s.nextUpdate.IsZero() {
		single = append(single, tlv(asn1.ClassContextSpecific, 0, true, mustMarshal(s.nextUpdate.UTC(), "generalized")))
	}
	signer, signerKey := s.signer, s.signerKey
	var rid []byte
	if s.byKey {
		k, _ := spkiBits(signer)
		sum := sha1.Sum(k)
		rid = tlv(asn1.ClassContextSpecific, 2, true, mustMarshal(sum[:], ""))
	} else {
		rid = tlv(asn1.ClassContextSpecific, 1, true, signer.RawSubject)
	}
	tbs := seqOf(rid, mustMarshal(now.Add(-time.Minute).UTC(), "generalized"), seqOf(seqOf(single...)))
	digest := sha256.Sum256(tbs)
	sig, err := signerKey.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if s.badSig {
		digest[0] ^= 1
		sig, _ = signerKey.Sign(rand.Reader, digest[:], crypto.SHA256)
	}
	basic := [][]byte{tbs, seqOf(mustMarshal(asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}, "")),
		mustMarshal(asn1.BitString{Bytes: sig, BitLength: 8 * len(sig)}, "")}
	if len(s.certs) > 0 {
		var cs [][]byte
		for _, c := range s.certs {
			cs = append(cs, c.Raw)
		}
		basic = append(basic, tlv(asn1.ClassContextSpecific, 0, true, seqOf(cs...)))
	}
	rb := seqOf(mustMarshal(oidOCSPBasic, ""), mustMarshal(seqOf(basic...), ""))
	return seqOf(mustMarshal(asn1.Enumerated(s.respStatus), ""), tlv(asn1.ClassContextSpecific, 0, true, rb))
}

type ocspFixture struct {
	ca, other         *ocspTestCA
	leaf, mustLeaf    *x509.Certificate
	leafKey, mustKey  *ecdsa.PrivateKey
	resp, noEKU       *x509.Certificate
	respKey, noEKUKey *ecdsa.PrivateKey
	foreign           *x509.Certificate
	foreignKey        *ecdsa.PrivateKey
}

func newOCSPFixture(t testing.TB) *ocspFixture {
	f := &ocspFixture{ca: newOCSPTestCA(t, "Test CA"), other: newOCSPTestCA(t, "Other CA")}
	f.leaf, f.leafKey = f.ca.issue(t, 100, false, nil, "site.test")
	f.mustLeaf, f.mustKey = f.ca.issue(t, 101, true, nil, "site.test")
	f.resp, f.respKey = f.ca.issue(t, 200, false, []x509.ExtKeyUsage{x509.ExtKeyUsageOCSPSigning})
	f.noEKU, f.noEKUKey = f.ca.issue(t, 201, false, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	f.foreign, f.foreignKey = f.other.issue(t, 202, false, []x509.ExtKeyUsage{x509.ExtKeyUsageOCSPSigning})
	return f
}

func (f *ocspFixture) spec(status int) ocspSpec {
	return ocspSpec{status: status, reason: -1, nextUpdate: time.Now().Add(48 * time.Hour), signer: f.ca.cert, signerKey: f.ca.key}
}

func TestOCSPStapleCheck(t *testing.T) {
	f := newOCSPFixture(t)
	now := time.Now()
	type want struct {
		ok     bool // usable
		status ocspStatus
	}
	cases := []struct {
		name string
		mod  func(*ocspSpec)
		want want
	}{
		{"good", func(s *ocspSpec) {}, want{true, ocspGood}},
		{"good sha256 certid", func(s *ocspSpec) { s.hashSHA256 = true }, want{true, ocspGood}},
		{"good byKey", func(s *ocspSpec) { s.byKey = true }, want{true, ocspGood}},
		{"good no nextUpdate", func(s *ocspSpec) { s.nextUpdate = time.Time{} }, want{true, ocspGood}},
		{"revoked", func(s *ocspSpec) { s.status = 1 }, want{true, ocspRevoked}},
		{"revoked with reason", func(s *ocspSpec) { s.status, s.reason = 1, 1 }, want{true, ocspRevoked}},
		{"unknown", func(s *ocspSpec) { s.status = 2 }, want{true, ocspUnknown}},
		{"delegated", func(s *ocspSpec) { s.signer, s.signerKey, s.certs = f.resp, f.respKey, []*x509.Certificate{f.resp} }, want{true, ocspGood}},
		{"delegated byKey revoked", func(s *ocspSpec) {
			s.signer, s.signerKey, s.certs, s.byKey, s.status = f.resp, f.respKey, []*x509.Certificate{f.leaf, f.resp}, true, 1
		}, want{true, ocspRevoked}},
		{"issuer embedded", func(s *ocspSpec) { s.certs = []*x509.Certificate{f.ca.cert} }, want{true, ocspGood}},
		{"expired", func(s *ocspSpec) { s.thisUpdate, s.nextUpdate = now.Add(-72*time.Hour), now.Add(-time.Hour) }, want{}},
		{"expired revoked", func(s *ocspSpec) {
			s.status, s.thisUpdate, s.nextUpdate = 1, now.Add(-72*time.Hour), now.Add(-time.Hour)
		}, want{}},
		{"within skew", func(s *ocspSpec) { s.nextUpdate = now.Add(-time.Minute) }, want{true, ocspGood}},
		{"stale without nextUpdate", func(s *ocspSpec) { s.thisUpdate, s.nextUpdate = now.Add(-8*24*time.Hour), time.Time{} }, want{}},
		{"future", func(s *ocspSpec) { s.thisUpdate = now.Add(time.Hour) }, want{}},
		{"nextUpdate before thisUpdate", func(s *ocspSpec) { s.thisUpdate, s.nextUpdate = now.Add(-time.Minute), now.Add(-time.Hour) }, want{}},
		{"wrong serial", func(s *ocspSpec) { s.serial = big.NewInt(99) }, want{}},
		{"bad signature", func(s *ocspSpec) { s.badSig = true }, want{}},
		{"bad signature revoked", func(s *ocspSpec) { s.badSig, s.status = true, 1 }, want{}},
		{"other CA signs", func(s *ocspSpec) { s.signer, s.signerKey = f.other.cert, f.other.key }, want{}},
		{"other CA embedded", func(s *ocspSpec) {
			s.signer, s.signerKey, s.certs, s.status = f.other.cert, f.other.key, []*x509.Certificate{f.other.cert}, 1
		}, want{}},
		{"responder not embedded", func(s *ocspSpec) { s.signer, s.signerKey = f.resp, f.respKey }, want{}},
		{"responder without EKU", func(s *ocspSpec) {
			s.signer, s.signerKey, s.certs, s.status = f.noEKU, f.noEKUKey, []*x509.Certificate{f.noEKU}, 1
		}, want{}},
		{"responder of another CA", func(s *ocspSpec) {
			s.signer, s.signerKey, s.certs, s.status = f.foreign, f.foreignKey, []*x509.Certificate{f.foreign}, 1
		}, want{}},
		{"leaf signs for itself", func(s *ocspSpec) {
			s.signer, s.signerKey, s.certs, s.status = f.leaf, f.leafKey, []*x509.Certificate{f.leaf}, 1
		}, want{}},
		{"tryLater", func(s *ocspSpec) { s.respStatus = 3 }, want{}},
	}
	for _, c := range cases {
		s := f.spec(0)
		c.mod(&s)
		der := buildOCSP(t, f.leaf, f.ca.cert, s)
		got, err := checkOCSPStaple(der, f.leaf, f.ca.cert, now)
		if (err == nil) != c.want.ok || err == nil && got.status != c.want.status {
			t.Errorf("%s: got %+v, %v; want %+v", c.name, got, err, c.want)
		}
		if c.name == "revoked with reason" && (got.reason != 1 || got.revokedAt.IsZero()) {
			t.Errorf("revocation details %+v", got)
		}
		// the same response is no use for another leaf or issuer
		if _, err := checkOCSPStaple(der, f.mustLeaf, f.ca.cert, now); err == nil {
			t.Errorf("%s: response accepted for another leaf", c.name)
		}
		if _, err := checkOCSPStaple(der, f.leaf, f.other.cert, now); err == nil {
			t.Errorf("%s: response accepted for another issuer", c.name)
		}
	}
	// malformed: truncations, trailing bytes, garbage
	der := buildOCSP(t, f.leaf, f.ca.cert, f.spec(1))
	for i := 0; i < len(der); i++ {
		if _, err := checkOCSPStaple(der[:i], f.leaf, f.ca.cert, now); err == nil {
			t.Fatalf("truncated response (%d of %d bytes) accepted", i, len(der))
		}
	}
	for _, bad := range [][]byte{append(append([]byte(nil), der...), 0), {0x30, 0x80}, bytes.Repeat([]byte{0x30, 0x82, 0xff, 0xff}, 100), make([]byte, maxOCSPResponse+1)} {
		if _, err := checkOCSPStaple(bad, f.leaf, f.ca.cert, now); err == nil {
			t.Errorf("malformed response %x accepted", bad[:min(len(bad), 16)])
		}
	}
	// a delegated responder certificate that has expired
	s := f.spec(1)
	s.signer, s.signerKey, s.certs = f.resp, f.respKey, []*x509.Certificate{f.resp}
	if _, err := checkOCSPStaple(buildOCSP(t, f.leaf, f.ca.cert, s), f.leaf, f.ca.cert, now.Add(48*time.Hour)); err == nil {
		t.Error("expired responder certificate accepted")
	}
}

func TestMustStapleExtension(t *testing.T) {
	f := newOCSPFixture(t)
	if hasMustStaple(f.leaf) || !hasMustStaple(f.mustLeaf) {
		t.Fatal("Must-Staple detection")
	}
	c := *f.leaf
	v, _ := asn1.Marshal([]int{17}) // status_request_v2 only
	c.Extensions = []pkix.Extension{{Id: oidTLSFeature, Value: v}}
	if hasMustStaple(&c) {
		t.Error("status_request_v2 taken for Must-Staple")
	}
	c.Extensions = []pkix.Extension{{Id: oidTLSFeature, Value: []byte{0x30, 0x03, 0x02}}}
	if !hasMustStaple(&c) {
		t.Error("malformed TLS Feature extension ignored")
	}
}

func TestVerifyStapledOCSP(t *testing.T) {
	f := newOCSPFixture(t)
	cs := func(leaf *x509.Certificate, staple []byte) tls.ConnectionState {
		return tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf, f.ca.cert}}, OCSPResponse: staple}
	}
	good := buildOCSP(t, f.leaf, f.ca.cert, f.spec(0))
	revoked := buildOCSP(t, f.leaf, f.ca.cert, f.spec(1))
	unknown := buildOCSP(t, f.leaf, f.ca.cert, f.spec(2))
	mGood := buildOCSP(t, f.mustLeaf, f.ca.cert, f.spec(0))
	mRevoked := buildOCSP(t, f.mustLeaf, f.ca.cert, f.spec(1))
	mUnknown := buildOCSP(t, f.mustLeaf, f.ca.cert, f.spec(2))
	st := f.spec(0)
	st.thisUpdate, st.nextUpdate = time.Now().Add(-72*time.Hour), time.Now().Add(-time.Hour)
	mStale := buildOCSP(t, f.mustLeaf, f.ca.cert, st)

	var rv *CertRevokedError
	var ms *MustStapleError
	for _, c := range []struct {
		name string
		cs   tls.ConnectionState
		want string // "", "revoked", "must"
	}{
		{"no staple", cs(f.leaf, nil), ""},
		{"good", cs(f.leaf, good), ""},
		{"revoked", cs(f.leaf, revoked), "revoked"},
		{"unknown", cs(f.leaf, unknown), ""},
		{"garbage", cs(f.leaf, []byte("garbage")), ""},
		{"other leaf's response", cs(f.leaf, mRevoked), ""},
		{"must: none", cs(f.mustLeaf, nil), "must"},
		{"must: good", cs(f.mustLeaf, mGood), ""},
		{"must: revoked", cs(f.mustLeaf, mRevoked), "revoked"},
		{"must: unknown", cs(f.mustLeaf, mUnknown), "must"},
		{"must: stale", cs(f.mustLeaf, mStale), "must"},
		{"must: garbage", cs(f.mustLeaf, []byte{0x30, 0}), "must"},
		{"must: another leaf's", cs(f.mustLeaf, good), "must"},
		{"must: resumed", tls.ConnectionState{DidResume: true, VerifiedChains: [][]*x509.Certificate{{f.mustLeaf, f.ca.cert}}}, ""},
		{"must: leaf is the anchor", tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{f.mustLeaf}}}, ""},
		{"not verified", tls.ConnectionState{OCSPResponse: revoked}, ""},
		// another verified chain through a second issuer: still found
		{"second chain", tls.ConnectionState{OCSPResponse: revoked,
			VerifiedChains: [][]*x509.Certificate{{f.leaf, f.other.cert}, {f.leaf, f.ca.cert}}}, "revoked"},
	} {
		err := VerifyStapledOCSP(c.cs)
		got := ""
		switch {
		case errors.As(err, &rv):
			got = "revoked"
		case errors.As(err, &ms):
			got = "must"
		case err != nil:
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: got %q (%v), want %q", c.name, got, err, c.want)
		}
		if err != nil && !IsTLSError(err) {
			t.Errorf("%s: %v is not a certificate error", c.name, err)
		}
	}
}

// ocspServer is an https server for site.test presenting leaf (signed by
// the fixture's CA) and stapling staple.
func ocspServer(t *testing.T, leaf *x509.Certificate, key *ecdsa.PrivateKey, staple []byte, maxV uint16) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, OCSPStaple: staple}}, MaxVersion: maxV}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	return port
}

// TestOCSPStapleLoopback runs real handshakes: the loader's own
// connection pools (added root, as for a home-lab CA), over TLS 1.2 and
// 1.3, against a server stapling each kind of response.
func TestOCSPStapleLoopback(t *testing.T) {
	f := newOCSPFixture(t)
	exp := f.spec(0)
	exp.thisUpdate, exp.nextUpdate = time.Now().Add(-72*time.Hour), time.Now().Add(-time.Hour)
	wrong := f.spec(1)
	wrong.signer, wrong.signerKey = f.other.cert, f.other.key
	for _, c := range []struct {
		name   string
		must   bool
		staple func(leaf *x509.Certificate) []byte
		fail   bool
	}{
		{"none", false, func(*x509.Certificate) []byte { return nil }, false},
		{"good", false, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, f.spec(0)) }, false},
		{"revoked", false, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, f.spec(1)) }, true},
		{"unknown", false, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, f.spec(2)) }, false},
		{"expired", false, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, exp) }, false},
		{"wrong signer", false, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, wrong) }, false},
		{"malformed", false, func(*x509.Certificate) []byte { return []byte{0x30, 0x03, 0x0a, 0x01, 0x00} }, false},
		{"must: none", true, func(*x509.Certificate) []byte { return nil }, true},
		{"must: good", true, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, f.spec(0)) }, false},
		{"must: revoked", true, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, f.spec(1)) }, true},
		{"must: unknown", true, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, f.spec(2)) }, true},
		{"must: expired", true, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, exp) }, true},
		{"must: wrong signer", true, func(l *x509.Certificate) []byte { return buildOCSP(t, l, f.ca.cert, wrong) }, true},
	} {
		leaf, key := f.leaf, f.leafKey
		if c.must {
			leaf, key = f.mustLeaf, f.mustKey
		}
		staple := c.staple(leaf)
		for _, maxV := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
			port := ocspServer(t, leaf, key, staple, maxV)
			u, _ := url.Parse("https://site.test:" + port + "/")
			st := NewNetworkState(false)
			st.SetExtraRoots([]*x509.Certificate{f.ca.cert})
			l := trustLoader(st)
			resp, err := l.Fetch(context.Background(), Request{URL: u})
			if c.fail {
				if err == nil {
					t.Errorf("%s (max %x): connection allowed", c.name, maxV)
				} else if !IsTLSError(err) {
					t.Errorf("%s (max %x): %v is not a certificate error", c.name, maxV, err)
				} else if !strings.Contains(err.Error(), "revoked") && !strings.Contains(err.Error(), "Must-Staple") {
					t.Errorf("%s (max %x): unexpected error %v", c.name, maxV, err)
				}
			} else if err != nil || string(resp.Body) != "ok" {
				t.Errorf("%s (max %x): %v", c.name, maxV, err)
			}
		}
	}
}

// TestOCSPWiring: the TLS configurations netload builds outside the
// pools (WebSocket, https proxies) apply the check too.
func TestOCSPWiring(t *testing.T) {
	f := newOCSPFixture(t)
	cs := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{f.leaf, f.ca.cert}},
		OCSPResponse: buildOCSP(t, f.leaf, f.ca.cert, f.spec(1))}
	var rv *CertRevokedError
	l := NewLoader()
	if c := l.wsTLSConfig("site.test"); c.VerifyConnection == nil || !errors.As(c.VerifyConnection(cs), &rv) {
		t.Error("WebSocket TLS configuration does not check revocation")
	}
	if c := NewTransport().TLSClientConfig; c.VerifyConnection == nil || !errors.As(c.VerifyConnection(cs), &rv) {
		t.Error("transport TLS configuration does not check revocation")
	}
	// added roots chain their own check in front
	st := NewNetworkState(false)
	st.SetExtraRoots([]*x509.Certificate{f.ca.cert})
	cfg := NewTransport().TLSClientConfig
	st.useAnchors(cfg, st.anchors())
	if !errors.As(cfg.VerifyConnection(cs), &rv) {
		t.Error("useAnchors dropped the revocation check")
	}
}

func BenchmarkVerifyStapledOCSP(b *testing.B) {
	f := newOCSPFixture(b)
	cs := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{f.leaf, f.ca.cert}},
		OCSPResponse: buildOCSP(b, f.leaf, f.ca.cert, f.spec(0))}
	b.ReportAllocs()
	for b.Loop() {
		if err := VerifyStapledOCSP(cs); err != nil {
			b.Fatal(err)
		}
	}
}

func FuzzOCSPStaple(f *testing.F) {
	fx := newOCSPFixture(f)
	for st := 0; st < 3; st++ {
		f.Add(buildOCSP(f, fx.leaf, fx.ca.cert, fx.spec(st)))
	}
	s := fx.spec(1)
	s.signer, s.signerKey, s.certs, s.byKey = fx.resp, fx.respKey, []*x509.Certificate{fx.resp}, true
	f.Add(buildOCSP(f, fx.leaf, fx.ca.cert, s))
	f.Add([]byte{0x30, 0x03, 0x0a, 0x01, 0x00})
	now := time.Now()
	f.Fuzz(func(t *testing.T, der []byte) {
		res, err := checkOCSPStaple(der, fx.leaf, fx.ca.cert, now)
		if err == nil && res.status == ocspRevoked && res.revokedAt.IsZero() {
			t.Fatal("revoked without a time")
		}
		VerifyStapledOCSP(tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{fx.mustLeaf, fx.ca.cert}}, OCSPResponse: der})
	})
}
