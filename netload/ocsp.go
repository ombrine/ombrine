package netload

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"fmt"
	"hash"
	"math/big"
	"time"
)

// Revocation: stapled OCSP responses (RFC 6960, sent by the server in the
// TLS handshake, RFC 6066 status_request) and OCSP Must-Staple (the TLS
// Feature extension, RFC 7633).
//
// After crypto/x509 has verified the chain, VerifyStapledOCSP looks at
// the response the server stapled, if any. A valid response (signed by
// the leaf's issuer or by a responder certificate the issuer delegated
// with id-kp-OCSPSigning, for this leaf and issuer, current within a
// small clock skew) that says "revoked" fails the connection with a
// certificate error. Anything else (no response, "unknown", malformed,
// badly signed, stale) is ignored: stapled OCSP fails open, as in
// Chrome. The exception is a leaf with Must-Staple: without a valid
// "good" response it fails closed, as in Firefox.
//
// The browser never fetches OCSP responses or CRLs itself: such a fetch
// tells the CA which site the user visits (in plain HTTP, as OCSP and
// CRL URLs usually are), adds a round trip to a third party before the
// page can load, and an attacker who can block the site's traffic can
// block the fetch too, so a soft-failing check proves nothing. What
// remains is a list pushed with releases (docs/security-status.md).

// OCSP limits. Real stapled responses are 0.5 to 4 KB.
const (
	maxOCSPResponse  = 32 << 10
	maxOCSPSingles   = 16 // SingleResponses looked at
	maxOCSPCerts     = 4  // certificates in a response
	maxOCSPIssuers   = 4  // distinct issuers of the leaf across verified chains
	ocspClockSkew    = 5 * time.Minute
	ocspMaxAgeNoNext = 7 * 24 * time.Hour // a response without nextUpdate (Chromium's limit)
)

// ocspNow is the clock of the checks (tests).
var ocspNow = time.Now

// CertRevokedError fails a connection whose certificate the server's
// stapled OCSP response says is revoked.
type CertRevokedError struct {
	Subject   string    // the revoked certificate's subject
	RevokedAt time.Time // revocationTime of the response
	Reason    int       // CRLReason, -1 if absent
}

func (e *CertRevokedError) Error() string {
	s := "x509: certificate for " + e.Subject + " is revoked (stapled OCSP response)"
	if e.Reason >= 0 {
		s += fmt.Sprintf(", reason %d", e.Reason)
	}
	return s
}

// MustStapleError fails a connection whose certificate requires a
// stapled OCSP response (OCSP Must-Staple) when no valid "good" one came.
type MustStapleError struct {
	Subject string
	Problem string // what was wrong with the staple
}

func (e *MustStapleError) Error() string {
	return "x509: certificate for " + e.Subject + " requires a stapled OCSP response (Must-Staple): " + e.Problem
}

// VerifyStapledOCSP is a tls.Config VerifyConnection check: it applies
// the server's stapled OCSP response and the leaf's Must-Staple
// requirement to a verified connection (see above). It does nothing for
// a connection without verified chains.
func VerifyStapledOCSP(cs tls.ConnectionState) error {
	if len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
		return nil
	}
	leaf := cs.VerifiedChains[0][0]
	must := hasMustStaple(leaf)
	if len(cs.OCSPResponse) == 0 && !must {
		return nil
	}
	var issuers []*x509.Certificate
	for _, ch := range cs.VerifiedChains {
		if len(ch) < 2 || !bytes.Equal(ch[0].Raw, leaf.Raw) {
			continue
		}
		dup := false
		for _, is := range issuers {
			dup = dup || bytes.Equal(is.Raw, ch[1].Raw)
		}
		if !dup && len(issuers) < maxOCSPIssuers {
			issuers = append(issuers, ch[1])
		}
	}
	if len(issuers) == 0 {
		return nil // the leaf is itself a trust anchor: nothing can vouch for it
	}
	problem := "none was sent"
	if len(cs.OCSPResponse) > 0 {
		now := ocspNow()
		problem = "invalid response"
		for _, is := range issuers {
			st, err := checkOCSPStaple(cs.OCSPResponse, leaf, is, now)
			switch {
			case err != nil:
				problem = err.Error()
				continue
			case st.status == ocspRevoked:
				return &CertRevokedError{Subject: certName(leaf), RevokedAt: st.revokedAt, Reason: st.reason}
			case st.status == ocspGood:
				return nil
			default:
				problem = "status unknown"
			}
		}
	}
	if must && !cs.DidResume {
		// a resumed session was checked by the handshake that made it
		return &MustStapleError{Subject: certName(leaf), Problem: problem}
	}
	return nil
}

func certName(c *x509.Certificate) string {
	if len(c.DNSNames) > 0 {
		return c.DNSNames[0]
	}
	if c.Subject.CommonName != "" {
		return c.Subject.CommonName
	}
	return "the server"
}

var (
	oidTLSFeature    = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 1, 24}
	oidOCSPBasic     = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 48, 1, 1}
	oidOCSPNoCheck   = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 48, 1, 5}
	oidSHA1          = asn1.ObjectIdentifier{1, 3, 14, 3, 2, 26}
	oidSHA256        = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}
	oidSHA384        = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 2}
	oidSHA512        = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 3}
	oidRSAPSS        = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 10}
	oidSigAlgorithms = []struct {
		oid asn1.ObjectIdentifier
		alg x509.SignatureAlgorithm
	}{
		{asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 11}, x509.SHA256WithRSA},
		{asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 12}, x509.SHA384WithRSA},
		{asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 13}, x509.SHA512WithRSA},
		{asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}, x509.ECDSAWithSHA256},
		{asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 3}, x509.ECDSAWithSHA384},
		{asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 4}, x509.ECDSAWithSHA512},
		{asn1.ObjectIdentifier{1, 3, 101, 112}, x509.PureEd25519},
	}
)

// hasMustStaple reports whether c carries the TLS Feature extension with
// status_request (5). A malformed extension counts as Must-Staple.
func hasMustStaple(c *x509.Certificate) bool {
	for _, e := range c.Extensions {
		if !e.Id.Equal(oidTLSFeature) {
			continue
		}
		if len(e.Value) > 256 {
			return true
		}
		var feats []int
		if rest, err := asn1.Unmarshal(e.Value, &feats); err != nil || len(rest) > 0 {
			return true
		}
		for _, f := range feats {
			if f == 5 {
				return true
			}
		}
	}
	return false
}

// The DER structures of RFC 6960 section 4.2.1. Fields that may repeat
// are kept raw and walked with a bound.
type ocspResponseASN1 struct {
	Status asn1.Enumerated
	Bytes  asn1.RawValue `asn1:"optional,tag:0"` // [0] EXPLICIT ResponseBytes
}

type ocspResponseBytesASN1 struct {
	Type     asn1.ObjectIdentifier
	Response []byte
}

type ocspBasicASN1 struct {
	TBS       asn1.RawValue
	Algorithm pkix.AlgorithmIdentifier
	Signature asn1.BitString
	Certs     asn1.RawValue `asn1:"optional,tag:0"` // [0] EXPLICIT SEQUENCE OF Certificate
}

type ocspResponseDataASN1 struct {
	Version     int `asn1:"optional,default:0,explicit,tag:0"`
	ResponderID asn1.RawValue
	ProducedAt  time.Time     `asn1:"generalized"`
	Responses   asn1.RawValue // SEQUENCE OF SingleResponse
	Extensions  asn1.RawValue `asn1:"optional,tag:1"`
}

type ocspSingleASN1 struct {
	CertID     ocspCertIDASN1
	Status     asn1.RawValue // CertStatus CHOICE
	ThisUpdate time.Time     `asn1:"generalized"`
	NextUpdate time.Time     `asn1:"generalized,optional,explicit,tag:0"`
	Extensions asn1.RawValue `asn1:"optional,tag:1"`
}

type ocspCertIDASN1 struct {
	HashAlgorithm pkix.AlgorithmIdentifier
	NameHash      []byte
	KeyHash       []byte
	Serial        *big.Int
}

type ocspRevokedASN1 struct {
	Time   time.Time       `asn1:"generalized"`
	Reason asn1.Enumerated `asn1:"optional,explicit,tag:0"`
}

type ocspStatus int

const (
	ocspUnknown ocspStatus = iota
	ocspGood
	ocspRevoked
)

type ocspResult struct {
	status    ocspStatus
	revokedAt time.Time
	reason    int
}

var errOCSPMalformed = errors.New("malformed response")

// checkOCSPStaple checks a stapled response for leaf, issued by issuer,
// at now. An error means the response is unusable (to be ignored, unless
// Must-Staple); otherwise the result is the leaf's status.
func checkOCSPStaple(der []byte, leaf, issuer *x509.Certificate, now time.Time) (ocspResult, error) {
	var res ocspResult
	if len(der) > maxOCSPResponse {
		return res, errors.New("response too large")
	}
	var top ocspResponseASN1
	if rest, err := asn1.Unmarshal(der, &top); err != nil || len(rest) > 0 {
		return res, errOCSPMalformed
	}
	if top.Status != 0 {
		return res, fmt.Errorf("responder status %d", top.Status)
	}
	var rb ocspResponseBytesASN1
	if rest, err := asn1.Unmarshal(top.Bytes.Bytes, &rb); err != nil || len(rest) > 0 {
		return res, errOCSPMalformed
	}
	if !rb.Type.Equal(oidOCSPBasic) {
		return res, errors.New("not a basic OCSP response")
	}
	var basic ocspBasicASN1
	if rest, err := asn1.Unmarshal(rb.Response, &basic); err != nil || len(rest) > 0 {
		return res, errOCSPMalformed
	}
	var data ocspResponseDataASN1
	if rest, err := asn1.Unmarshal(basic.TBS.FullBytes, &data); err != nil || len(rest) > 0 {
		return res, errOCSPMalformed
	}
	if data.Version != 0 || data.Responses.Class != asn1.ClassUniversal || data.Responses.Tag != asn1.TagSequence || !data.Responses.IsCompound {
		return res, errOCSPMalformed
	}

	// the leaf's SingleResponse
	var single *ocspSingleASN1
	rest := data.Responses.Bytes
	for i := 0; len(rest) > 0; i++ {
		if i == maxOCSPSingles {
			return res, errors.New("too many responses")
		}
		var s ocspSingleASN1
		var err error
		if rest, err = asn1.Unmarshal(rest, &s); err != nil {
			return res, errOCSPMalformed
		}
		if single == nil && ocspCertIDMatches(&s.CertID, leaf, issuer) {
			single = &s
		}
	}
	if single == nil {
		return res, errors.New("no response for this certificate")
	}

	// signature
	signer, err := ocspSigner(&data, &basic, issuer, now)
	if err != nil {
		return res, err
	}
	alg := ocspSigAlgorithm(basic.Algorithm)
	if alg == x509.UnknownSignatureAlgorithm {
		return res, errors.New("unsupported signature algorithm")
	}
	if err := signer.CheckSignature(alg, basic.TBS.FullBytes, basic.Signature.RightAlign()); err != nil {
		return res, errors.New("bad signature")
	}

	// times
	if data.ProducedAt.After(now.Add(ocspClockSkew)) || single.ThisUpdate.After(now.Add(ocspClockSkew)) {
		return res, errors.New("response from the future")
	}
	if single.NextUpdate.IsZero() {
		if now.After(single.ThisUpdate.Add(ocspMaxAgeNoNext + ocspClockSkew)) {
			return res, errors.New("stale response")
		}
	} else if single.NextUpdate.Before(single.ThisUpdate) || now.After(single.NextUpdate.Add(ocspClockSkew)) {
		return res, errors.New("stale response")
	}

	// status: good [0] IMPLICIT NULL, revoked [1] IMPLICIT RevokedInfo,
	// unknown [2] IMPLICIT NULL
	st := single.Status
	if st.Class != asn1.ClassContextSpecific {
		return res, errOCSPMalformed
	}
	switch {
	case st.Tag == 0 && !st.IsCompound && len(st.Bytes) == 0:
		res.status = ocspGood
	case st.Tag == 1 && st.IsCompound:
		ri := ocspRevokedASN1{Reason: -1}
		if rest, err := asn1.UnmarshalWithParams(st.FullBytes, &ri, "tag:1"); err != nil || len(rest) > 0 {
			return res, errOCSPMalformed
		}
		res.status, res.revokedAt, res.reason = ocspRevoked, ri.Time, int(ri.Reason)
	case st.Tag == 2 && !st.IsCompound && len(st.Bytes) == 0:
		res.status = ocspUnknown
	default:
		return res, errOCSPMalformed
	}
	return res, nil
}

// ocspCertIDMatches reports whether id names leaf as issued by issuer.
func ocspCertIDMatches(id *ocspCertIDASN1, leaf, issuer *x509.Certificate) bool {
	if id.Serial == nil || leaf.SerialNumber == nil || id.Serial.Cmp(leaf.SerialNumber) != 0 {
		return false
	}
	h := ocspHash(id.HashAlgorithm.Algorithm)
	if h == nil {
		return false
	}
	key, ok := spkiBits(issuer)
	if !ok {
		return false
	}
	nh := h()
	nh.Write(issuer.RawSubject)
	if !bytes.Equal(nh.Sum(nil), id.NameHash) {
		return false
	}
	kh := h()
	kh.Write(key)
	return bytes.Equal(kh.Sum(nil), id.KeyHash)
}

func ocspHash(oid asn1.ObjectIdentifier) func() hash.Hash {
	switch {
	case oid.Equal(oidSHA1):
		return sha1.New
	case oid.Equal(oidSHA256):
		return sha256.New
	case oid.Equal(oidSHA384):
		return sha512.New384
	case oid.Equal(oidSHA512):
		return sha512.New
	}
	return nil
}

// spkiBits returns the subjectPublicKey BIT STRING contents of c (what
// OCSP key hashes cover).
func spkiBits(c *x509.Certificate) ([]byte, bool) {
	var spki struct {
		Algorithm pkix.AlgorithmIdentifier
		Key       asn1.BitString
	}
	if rest, err := asn1.Unmarshal(c.RawSubjectPublicKeyInfo, &spki); err != nil || len(rest) > 0 {
		return nil, false
	}
	return spki.Key.RightAlign(), true
}

// ocspSigner returns the certificate whose key must have signed the
// response: the issuer itself, or a responder certificate in the
// response that the issuer signed for OCSP signing, matching the
// ResponderID.
func ocspSigner(data *ocspResponseDataASN1, basic *ocspBasicASN1, issuer *x509.Certificate, now time.Time) (*x509.Certificate, error) {
	rid := data.ResponderID
	if rid.Class != asn1.ClassContextSpecific || !rid.IsCompound {
		return nil, errOCSPMalformed
	}
	var match func(c *x509.Certificate) bool
	switch rid.Tag {
	case 1: // byName [1] EXPLICIT Name
		name := rid.Bytes
		match = func(c *x509.Certificate) bool { return bytes.Equal(name, c.RawSubject) }
	case 2: // byKey [2] EXPLICIT KeyHash (SHA-1 of the subjectPublicKey)
		var kh []byte
		if rest, err := asn1.Unmarshal(rid.Bytes, &kh); err != nil || len(rest) > 0 || len(kh) != sha1.Size {
			return nil, errOCSPMalformed
		}
		match = func(c *x509.Certificate) bool {
			key, ok := spkiBits(c)
			if !ok {
				return false
			}
			sum := sha1.Sum(key)
			return bytes.Equal(sum[:], kh)
		}
	default:
		return nil, errOCSPMalformed
	}
	if match(issuer) {
		return issuer, nil
	}
	if len(basic.Certs.Bytes) == 0 {
		return nil, errors.New("signed by an unknown responder")
	}
	var seq asn1.RawValue
	if rest, err := asn1.Unmarshal(basic.Certs.Bytes, &seq); err != nil || len(rest) > 0 ||
		seq.Class != asn1.ClassUniversal || seq.Tag != asn1.TagSequence {
		return nil, errOCSPMalformed
	}
	rest := seq.Bytes
	for i := 0; len(rest) > 0; i++ {
		if i == maxOCSPCerts {
			return nil, errors.New("too many certificates")
		}
		var raw asn1.RawValue
		var err error
		if rest, err = asn1.Unmarshal(rest, &raw); err != nil {
			return nil, errOCSPMalformed
		}
		c, err := x509.ParseCertificate(raw.FullBytes)
		if err != nil || !match(c) {
			continue
		}
		if bytes.Equal(c.Raw, issuer.Raw) {
			return issuer, nil
		}
		if !bytes.Equal(c.RawIssuer, issuer.RawSubject) || c.CheckSignatureFrom(issuer) != nil {
			return nil, errors.New("responder certificate not issued by the issuer")
		}
		ocspEKU := false
		for _, u := range c.ExtKeyUsage {
			ocspEKU = ocspEKU || u == x509.ExtKeyUsageOCSPSigning
		}
		if !ocspEKU {
			return nil, errors.New("responder certificate not for OCSP signing")
		}
		if c.KeyUsage != 0 && c.KeyUsage&(x509.KeyUsageDigitalSignature|x509.KeyUsageContentCommitment) == 0 {
			return nil, errors.New("responder certificate key usage does not permit signing")
		}
		for _, ext := range c.UnhandledCriticalExtensions {
			if !ext.Equal(oidOCSPNoCheck) {
				return nil, errors.New("responder certificate has unhandled critical extension")
			}
		}
		if now.Add(ocspClockSkew).Before(c.NotBefore) || now.Add(-ocspClockSkew).After(c.NotAfter) {
			return nil, errors.New("responder certificate expired")
		}
		return c, nil
	}
	return nil, errors.New("signed by an unknown responder")
}

// ocspSigAlgorithm maps a signature AlgorithmIdentifier to crypto/x509's
// algorithm (RSA PKCS#1 v1.5, RSA-PSS, ECDSA, Ed25519).
func ocspSigAlgorithm(ai pkix.AlgorithmIdentifier) x509.SignatureAlgorithm {
	for _, a := range oidSigAlgorithms {
		if ai.Algorithm.Equal(a.oid) {
			return a.alg
		}
	}
	if !ai.Algorithm.Equal(oidRSAPSS) {
		return x509.UnknownSignatureAlgorithm
	}
	var params struct {
		Hash pkix.AlgorithmIdentifier `asn1:"explicit,tag:0"`
	}
	if _, err := asn1.Unmarshal(ai.Parameters.FullBytes, &params); err != nil {
		return x509.UnknownSignatureAlgorithm
	}
	switch {
	case params.Hash.Algorithm.Equal(oidSHA256):
		return x509.SHA256WithRSAPSS
	case params.Hash.Algorithm.Equal(oidSHA384):
		return x509.SHA384WithRSAPSS
	case params.Hash.Algorithm.Equal(oidSHA512):
		return x509.SHA512WithRSAPSS
	}
	return x509.UnknownSignatureAlgorithm
}
