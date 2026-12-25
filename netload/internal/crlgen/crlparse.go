package main

import (
	"bytes"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Bounded ASN.1 DER parser for X.509 Certificate Revocation Lists
// (RFC 5280 section 5). Parses only what crlgen needs (TBSCertList raw
// bytes for signature verification, signature algorithm and bit string,
// raw issuer, thisUpdate/nextUpdate, CRL extensions for delta/indirect
// detection, and a streaming walk over revokedCertificates for serial,
// revocationDate, reasonCode and certificateIssuer) without allocating
// Go structs for every entry in a large CRL.

const (
	maxCRLBytes        = 64 << 20  // 64 MiB per CRL download/parse
	maxCRLEntries      = 2_000_000 // bound on entries walked per CRL
	maxCRLExtensions   = 64
	maxEntryExtensions = 32
	maxRevSerialLen    = 32 // RFC 5280 caps positive serials at 20 octets
)

var (
	oidReasonCode       = asn1.ObjectIdentifier{2, 5, 29, 21}
	oidDeltaCRL         = asn1.ObjectIdentifier{2, 5, 29, 27}
	oidIssuingDistPoint = asn1.ObjectIdentifier{2, 5, 29, 28}
	oidCertIssuer       = asn1.ObjectIdentifier{2, 5, 29, 29}

	oidSHA256 = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}
	oidSHA384 = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 2}
	oidSHA512 = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 3}
	oidRSAPSS = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 10}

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

const (
	crlReasonAbsent        = -1
	crlReasonKeyCompromise = 1
	crlReasonRemoveFromCRL = 8
)

// CRLHeader holds the parsed outer structure of a CRL prior to walking
// its revokedCertificates list.
type CRLHeader struct {
	Version      int
	TBSFullBytes []byte
	SigAlg       x509.SignatureAlgorithm
	Signature    []byte
	RawIssuer    []byte
	ThisUpdate   time.Time
	NextUpdate   time.Time
	IsDelta      bool
	IsIndirect   bool
	revokedRaw   []byte // contents of the revokedCertificates SEQUENCE
}

// CRLEntry is one revoked certificate entry yielded by WalkEntries.
type CRLEntry struct {
	// Serial is the canonical big-endian unsigned serial (no leading
	// zero bytes except a single 0x00 for zero; 1..maxRevSerialLen bytes).
	// The slice aliases the underlying CRL buffer and must be copied if retained.
	Serial         []byte
	RevocationDate time.Time
	Reason         int // crlReasonAbsent (-1) if no reasonCode extension
	HasCertIssuer  bool
}

var (
	errCRLMalformed = errors.New("malformed CRL")
	errCRLTooLarge  = errors.New("CRL too large")
)

// ParseCRLHeader parses the outer CertificateList and TBSCertList header
// of raw (DER or PEM). Call VerifySignature before WalkEntries.
func ParseCRLHeader(raw []byte) (*CRLHeader, error) {
	if len(raw) == 0 {
		return nil, errCRLMalformed
	}
	if len(raw) > maxCRLBytes {
		return nil, errCRLTooLarge
	}
	der := raw
	trimmed := bytes.TrimSpace(raw)
	if bytes.HasPrefix(trimmed, []byte("-----BEGIN ")) {
		blk, _ := pem.Decode(trimmed)
		if blk == nil || (blk.Type != "X509 CRL" && blk.Type != "CRL") {
			return nil, errCRLMalformed
		}
		if len(blk.Bytes) > maxCRLBytes {
			return nil, errCRLTooLarge
		}
		der = blk.Bytes
	}

	top, rest, err := readTLV(der, 0x30)
	if err != nil || len(rest) != 0 {
		return nil, errCRLMalformed
	}

	// CertificateList ::= SEQUENCE { tbsCertList, signatureAlgorithm, signatureValue }
	tbsFull, tbsVal, rem, err := readTLVFull(top, 0x30)
	if err != nil {
		return nil, errCRLMalformed
	}
	sigAlgFull, _, rem, err := readTLVFull(rem, 0x30)
	if err != nil {
		return nil, errCRLMalformed
	}
	sigBits, rem, err := readTLV(rem, 0x03)
	if err != nil || len(rem) != 0 {
		return nil, errCRLMalformed
	}
	// BIT STRING: first byte is unused-bits count (must be 0 for signatures).
	if len(sigBits) < 1 || sigBits[0] != 0 {
		return nil, errCRLMalformed
	}
	sigBytes := sigBits[1:]

	var outerAlg pkix.AlgorithmIdentifier
	if tail, err := asn1.Unmarshal(sigAlgFull, &outerAlg); err != nil || len(tail) != 0 {
		return nil, errCRLMalformed
	}
	alg := crlSigAlgorithm(outerAlg)
	if alg == x509.UnknownSignatureAlgorithm {
		return nil, fmt.Errorf("unsupported CRL signature algorithm %v", outerAlg.Algorithm)
	}

	hdr := &CRLHeader{
		Version:      1,
		TBSFullBytes: tbsFull,
		SigAlg:       alg,
		Signature:    sigBytes,
	}

	// TBSCertList
	cur := tbsVal

	// Optional version INTEGER (v2 == 1).
	if len(cur) > 0 && cur[0] == 0x02 {
		verBytes, next, err := readTLV(cur, 0x02)
		if err != nil || len(verBytes) != 1 || verBytes[0] != 1 {
			return nil, errCRLMalformed
		}
		hdr.Version = 2
		cur = next
	}

	// signature AlgorithmIdentifier (inside TBS)
	tbsAlgFull, _, cur, err := readTLVFull(cur, 0x30)
	if err != nil {
		return nil, errCRLMalformed
	}
	var innerAlg pkix.AlgorithmIdentifier
	if tail, err := asn1.Unmarshal(tbsAlgFull, &innerAlg); err != nil || len(tail) != 0 {
		return nil, errCRLMalformed
	}
	if crlSigAlgorithm(innerAlg) != alg {
		return nil, errCRLMalformed
	}

	// issuer Name (SEQUENCE)
	issuerFull, _, cur, err := readTLVFull(cur, 0x30)
	if err != nil {
		return nil, errCRLMalformed
	}
	hdr.RawIssuer = issuerFull

	// thisUpdate Time
	hdr.ThisUpdate, cur, err = readTime(cur)
	if err != nil {
		return nil, errCRLMalformed
	}

	// nextUpdate Time OPTIONAL
	if len(cur) > 0 && (cur[0] == 0x17 || cur[0] == 0x18) {
		hdr.NextUpdate, cur, err = readTime(cur)
		if err != nil {
			return nil, errCRLMalformed
		}
	}

	// revokedCertificates SEQUENCE OF SEQUENCE OPTIONAL
	if len(cur) > 0 && cur[0] == 0x30 {
		revVal, next, err := readTLV(cur, 0x30)
		if err != nil {
			return nil, errCRLMalformed
		}
		hdr.revokedRaw = revVal
		cur = next
	}

	// crlExtensions [0] EXPLICIT Extensions OPTIONAL
	if len(cur) > 0 && cur[0] == 0xa0 {
		extWrap, next, err := readTLV(cur, 0xa0)
		if err != nil {
			return nil, errCRLMalformed
		}
		cur = next
		if err := parseCRLExtensions(extWrap, hdr); err != nil {
			return nil, err
		}
	}

	if len(cur) != 0 {
		return nil, errCRLMalformed
	}
	return hdr, nil
}

// VerifySignature checks that the CRL's issuer DN matches issuer's subject
// and that issuer's public key signed the TBSCertList.
func (h *CRLHeader) VerifySignature(issuer *x509.Certificate) error {
	if issuer == nil || !bytes.Equal(h.RawIssuer, issuer.RawSubject) {
		return errors.New("CRL issuer does not match certificate subject")
	}
	return issuer.CheckSignature(h.SigAlg, h.TBSFullBytes, h.Signature)
}

// WalkEntries iterates through every revokedCertificate entry in the CRL,
// calling fn for each syntactically valid entry with a canonical serial
// (negative or >32-byte serials are skipped). Stops early if fn returns
// a non-nil error.
func (h *CRLHeader) WalkEntries(fn func(CRLEntry) error) error {
	cur := h.revokedRaw
	for count := 0; len(cur) > 0; count++ {
		if count >= maxCRLEntries {
			return fmt.Errorf("CRL exceeds %d entries", maxCRLEntries)
		}
		entryVal, next, err := readTLV(cur, 0x30)
		if err != nil {
			return errCRLMalformed
		}
		cur = next

		serialRaw, rem, err := readTLV(entryVal, 0x02)
		if err != nil || len(serialRaw) == 0 {
			return errCRLMalformed
		}
		revDate, rem, err := readTime(rem)
		if err != nil {
			return errCRLMalformed
		}

		reason := crlReasonAbsent
		hasCertIssuer := false
		if len(rem) > 0 {
			extSeq, tail, err := readTLV(rem, 0x30)
			if err != nil || len(tail) != 0 {
				return errCRLMalformed
			}
			reason, hasCertIssuer, err = parseEntryExtensions(extSeq)
			if err != nil {
				return err
			}
		}

		serial, ok := normalizeDERSerial(serialRaw)
		if !ok {
			continue // skip negative or >32-byte non-conforming serial
		}
		if err := fn(CRLEntry{
			Serial:         serial,
			RevocationDate: revDate,
			Reason:         reason,
			HasCertIssuer:  hasCertIssuer,
		}); err != nil {
			return err
		}
	}
	return nil
}

// normalizeDERSerial converts raw ASN.1 INTEGER value bytes into canonical
// minimal big-endian unsigned bytes (no leading 0x00 except a single 0x00
// for zero). Returns false for empty, negative, or oversized (>maxRevSerialLen)
// serials.
func normalizeDERSerial(raw []byte) ([]byte, bool) {
	if len(raw) == 0 || raw[0]&0x80 != 0 {
		return nil, false
	}
	for len(raw) > 1 && raw[0] == 0 {
		raw = raw[1:]
	}
	if len(raw) > maxRevSerialLen {
		return nil, false
	}
	return raw, true
}

func parseCRLExtensions(extWrap []byte, hdr *CRLHeader) error {
	extSeq, rest, err := readTLV(extWrap, 0x30)
	if err != nil || len(rest) != 0 {
		return errCRLMalformed
	}
	for n := 0; len(extSeq) > 0; n++ {
		if n >= maxCRLExtensions {
			return errCRLMalformed
		}
		extVal, next, err := readTLV(extSeq, 0x30)
		if err != nil {
			return errCRLMalformed
		}
		extSeq = next

		oid, val, err := parseExtensionFields(extVal)
		if err != nil {
			return err
		}
		switch {
		case oid.Equal(oidDeltaCRL):
			hdr.IsDelta = true
		case oid.Equal(oidIssuingDistPoint):
			ind, err := parseIDPIndirect(val)
			if err != nil {
				return errCRLMalformed
			}
			if ind {
				hdr.IsIndirect = true
			}
		}
	}
	return nil
}

func parseEntryExtensions(extSeq []byte) (reason int, hasCertIssuer bool, err error) {
	reason = crlReasonAbsent
	for n := 0; len(extSeq) > 0; n++ {
		if n >= maxEntryExtensions {
			return 0, false, errCRLMalformed
		}
		extVal, next, err := readTLV(extSeq, 0x30)
		if err != nil {
			return 0, false, errCRLMalformed
		}
		extSeq = next

		oid, val, err := parseExtensionFields(extVal)
		if err != nil {
			return 0, false, err
		}
		switch {
		case oid.Equal(oidReasonCode):
			enumBytes, tail, err := readTLV(val, 0x0a)
			if err != nil || len(tail) != 0 || len(enumBytes) != 1 {
				return 0, false, errCRLMalformed
			}
			reason = int(enumBytes[0])
		case oid.Equal(oidCertIssuer):
			hasCertIssuer = true
		}
	}
	return reason, hasCertIssuer, nil
}

// parseExtensionFields parses Extension ::= SEQUENCE { extnID OID, critical BOOLEAN OPTIONAL, extnValue OCTET STRING }.
func parseExtensionFields(extVal []byte) (asn1.ObjectIdentifier, []byte, error) {
	oidFull, _, rem, err := readTLVFull(extVal, 0x06)
	if err != nil {
		return nil, nil, errCRLMalformed
	}
	var oid asn1.ObjectIdentifier
	if tail, err := asn1.Unmarshal(oidFull, &oid); err != nil || len(tail) != 0 {
		return nil, nil, errCRLMalformed
	}
	if len(rem) > 0 && rem[0] == 0x01 { // critical BOOLEAN OPTIONAL
		bval, next, err := readTLV(rem, 0x01)
		if err != nil || len(bval) != 1 {
			return nil, nil, errCRLMalformed
		}
		rem = next
	}
	val, tail, err := readTLV(rem, 0x04) // extnValue OCTET STRING
	if err != nil || len(tail) != 0 {
		return nil, nil, errCRLMalformed
	}
	return oid, val, nil
}

// parseIDPIndirect checks IssuingDistributionPoint.indirectCRL ([4] IMPLICIT BOOLEAN).
func parseIDPIndirect(der []byte) (bool, error) {
	seq, rest, err := readTLV(der, 0x30)
	if err != nil || len(rest) != 0 {
		return false, errCRLMalformed
	}
	for n := 0; len(seq) > 0; n++ {
		if n >= 16 {
			return false, errCRLMalformed
		}
		tag := seq[0]
		val, next, err := readAnyTLV(seq)
		if err != nil {
			return false, errCRLMalformed
		}
		seq = next
		if tag == 0x84 { // [4] IMPLICIT BOOLEAN
			if len(val) != 1 {
				return false, errCRLMalformed
			}
			return val[0] != 0, nil
		}
	}
	return false, nil
}

// readTLV reads one DER TLV with expected single-byte tag and returns its value and trailing bytes.
func readTLV(b []byte, wantTag byte) (val, rest []byte, err error) {
	_, val, rest, err = readTLVFull(b, wantTag)
	return val, rest, err
}

// readTLVFull reads one DER TLV with expected single-byte tag and returns
// the full TLV bytes, the value bytes, and the remaining bytes.
func readTLVFull(b []byte, wantTag byte) (full, val, rest []byte, err error) {
	if len(b) < 2 || b[0] != wantTag {
		return nil, nil, nil, errCRLMalformed
	}
	return readAnyTLVFull(b)
}

func readAnyTLV(b []byte) (val, rest []byte, err error) {
	_, val, rest, err = readAnyTLVFull(b)
	return val, rest, err
}

func readAnyTLVFull(b []byte) (full, val, rest []byte, err error) {
	if len(b) < 2 {
		return nil, nil, nil, errCRLMalformed
	}
	// Reject high-tag-number form (>30), unused in RFC 5280 CRLs.
	if b[0]&0x1f == 0x1f {
		return nil, nil, nil, errCRLMalformed
	}
	lb := b[1]
	var hdrLen, length int
	if lb < 0x80 {
		hdrLen = 2
		length = int(lb)
	} else {
		nBytes := int(lb & 0x7f)
		if nBytes == 0 || nBytes > 4 || len(b) < 2+nBytes {
			return nil, nil, nil, errCRLMalformed
		}
		if b[2] == 0 {
			return nil, nil, nil, errCRLMalformed // non-minimal DER length
		}
		var v uint64
		for i := 0; i < nBytes; i++ {
			v = (v << 8) | uint64(b[2+i])
		}
		if v < 0x80 || v > uint64(len(b)-(2+nBytes)) {
			return nil, nil, nil, errCRLMalformed
		}
		hdrLen = 2 + nBytes
		length = int(v)
	}
	end := hdrLen + length
	if end > len(b) || end < hdrLen {
		return nil, nil, nil, errCRLMalformed
	}
	return b[:end], b[hdrLen:end], b[end:], nil
}

// readTime reads a DER UTCTime (0x17) or GeneralizedTime (0x18).
func readTime(b []byte) (time.Time, []byte, error) {
	if len(b) < 2 {
		return time.Time{}, nil, errCRLMalformed
	}
	tag := b[0]
	if tag != 0x17 && tag != 0x18 {
		return time.Time{}, nil, errCRLMalformed
	}
	val, rest, err := readTLV(b, tag)
	if err != nil || len(val) > 32 {
		return time.Time{}, nil, errCRLMalformed
	}
	s := string(val)
	if tag == 0x17 {
		// UTCTime: YYMMDDHHMMSSZ (RFC 5280: YY >= 50 => 19xx, else 20xx)
		if len(s) != 13 || s[12] != 'Z' {
			return time.Time{}, nil, errCRLMalformed
		}
		yy, err := parse2(s[0:2])
		if err != nil {
			return time.Time{}, nil, errCRLMalformed
		}
		year := 2000 + yy
		if yy >= 50 {
			year = 1900 + yy
		}
		t, err := parseDateTimeFields(year, s[2:12])
		if err != nil {
			return time.Time{}, nil, errCRLMalformed
		}
		return t, rest, nil
	}
	// GeneralizedTime: YYYYMMDDHHMMSSZ (tolerates fractional seconds if present)
	if len(s) < 15 || s[len(s)-1] != 'Z' {
		return time.Time{}, nil, errCRLMalformed
	}
	year, err := strconv.Atoi(s[0:4])
	if err != nil || year < 0 {
		return time.Time{}, nil, errCRLMalformed
	}
	// Verify all 4 year chars are ASCII digits (reject "+202", "-001").
	for i := 0; i < 4; i++ {
		if s[i] < '0' || s[i] > '9' {
			return time.Time{}, nil, errCRLMalformed
		}
	}
	t, err := parseDateTimeFields(year, s[4:14])
	if err != nil {
		return time.Time{}, nil, errCRLMalformed
	}
	if len(s) > 15 {
		if s[14] != '.' {
			return time.Time{}, nil, errCRLMalformed
		}
		frac := s[15 : len(s)-1]
		if len(frac) == 0 || len(frac) > 9 {
			return time.Time{}, nil, errCRLMalformed
		}
		for i := 0; i < len(frac); i++ {
			if frac[i] < '0' || frac[i] > '9' {
				return time.Time{}, nil, errCRLMalformed
			}
		}
	}
	return t, rest, nil
}

func parse2(s string) (int, error) {
	if len(s) != 2 || s[0] < '0' || s[0] > '9' || s[1] < '0' || s[1] > '9' {
		return 0, errCRLMalformed
	}
	return int(s[0]-'0')*10 + int(s[1]-'0'), nil
}

func parseDateTimeFields(year int, mmddhhmmss string) (time.Time, error) {
	if len(mmddhhmmss) != 10 {
		return time.Time{}, errCRLMalformed
	}
	mon, err := parse2(mmddhhmmss[0:2])
	if err != nil || mon < 1 || mon > 12 {
		return time.Time{}, errCRLMalformed
	}
	day, err := parse2(mmddhhmmss[2:4])
	if err != nil || day < 1 || day > 31 {
		return time.Time{}, errCRLMalformed
	}
	hour, err := parse2(mmddhhmmss[4:6])
	if err != nil || hour > 23 {
		return time.Time{}, errCRLMalformed
	}
	min, err := parse2(mmddhhmmss[6:8])
	if err != nil || min > 59 {
		return time.Time{}, errCRLMalformed
	}
	sec, err := parse2(mmddhhmmss[8:10])
	if err != nil || sec > 60 {
		return time.Time{}, errCRLMalformed
	}
	if sec == 60 {
		sec = 59
	}
	t := time.Date(year, time.Month(mon), day, hour, min, sec, 0, time.UTC)
	if t.Year() != year || int(t.Month()) != mon || t.Day() != day {
		return time.Time{}, errCRLMalformed
	}
	return t, nil
}

func crlSigAlgorithm(ai pkix.AlgorithmIdentifier) x509.SignatureAlgorithm {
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
