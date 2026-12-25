package main

import (
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func makeTestCA(t testing.TB, cn string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c, key
}

func TestParseCRLSynthetic(t *testing.T) {
	ca, key := makeTestCA(t, "Test CRL CA")
	other, _ := makeTestCA(t, "Other CA")

	now := time.Now().UTC().Truncate(time.Second)
	tmpl := &x509.RevocationList{
		Number:     big.NewInt(42),
		ThisUpdate: now.Add(-time.Hour),
		NextUpdate: now.Add(24 * time.Hour),
		RevokedCertificateEntries: []x509.RevocationListEntry{
			{
				SerialNumber:   big.NewInt(0x0102030405),
				RevocationTime: now.Add(-30 * time.Minute),
				ReasonCode:     1, // keyCompromise
			},
			{
				SerialNumber:   big.NewInt(0x80), // high bit set in DER (00 80)
				RevocationTime: now.Add(-20 * time.Minute),
				ReasonCode:     4, // superseded
			},
			{
				SerialNumber:   big.NewInt(999),
				RevocationTime: now.Add(-10 * time.Minute),
				ReasonCode:     0, // unspecified (omitted by stdlib)
			},
			{
				SerialNumber:   big.NewInt(1000),
				RevocationTime: now.Add(-5 * time.Minute),
				ReasonCode:     8, // removeFromCRL
			},
		},
	}
	der, err := x509.CreateRevocationList(rand.Reader, tmpl, ca, key)
	if err != nil {
		t.Fatal(err)
	}

	// Parse both DER and PEM forms.
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der})
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"DER", der},
		{"PEM", pemBytes},
	} {
		hdr, err := ParseCRLHeader(tc.raw)
		if err != nil {
			t.Fatalf("%s: ParseCRLHeader: %v", tc.name, err)
		}
		if hdr.IsDelta || hdr.IsIndirect {
			t.Fatalf("%s: unexpected delta=%v indirect=%v", tc.name, hdr.IsDelta, hdr.IsIndirect)
		}
		if err := hdr.VerifySignature(ca); err != nil {
			t.Fatalf("%s: VerifySignature(ca): %v", tc.name, err)
		}
		if err := hdr.VerifySignature(other); err == nil {
			t.Fatalf("%s: VerifySignature(other) succeeded unexpectedly", tc.name)
		}
		var got []CRLEntry
		err = hdr.WalkEntries(func(e CRLEntry) error {
			cp := e
			cp.Serial = append([]byte(nil), e.Serial...)
			got = append(got, cp)
			return nil
		})
		if err != nil {
			t.Fatalf("%s: WalkEntries: %v", tc.name, err)
		}
		if len(got) != 4 {
			t.Fatalf("%s: got %d entries, want 4", tc.name, len(got))
		}
		if !bytes.Equal(got[0].Serial, []byte{1, 2, 3, 4, 5}) || got[0].Reason != 1 {
			t.Errorf("%s: entry 0 = %x reason=%d", tc.name, got[0].Serial, got[0].Reason)
		}
		if !bytes.Equal(got[1].Serial, []byte{0x80}) || got[1].Reason != 4 {
			t.Errorf("%s: entry 1 = %x reason=%d", tc.name, got[1].Serial, got[1].Reason)
		}
		if got[2].Reason != crlReasonAbsent && got[2].Reason != 0 {
			t.Errorf("%s: entry 2 reason=%d", tc.name, got[2].Reason)
		}
		if got[3].Reason != 8 {
			t.Errorf("%s: entry 3 reason=%d, want 8", tc.name, got[3].Reason)
		}
	}

	// Delta CRL detection.
	deltaNum, _ := asn1.Marshal(big.NewInt(41))
	tmplDelta := *tmpl
	tmplDelta.ExtraExtensions = []pkix.Extension{{Id: oidDeltaCRL, Critical: true, Value: deltaNum}}
	deltaDER, err := x509.CreateRevocationList(rand.Reader, &tmplDelta, ca, key)
	if err != nil {
		t.Fatal(err)
	}
	hdrDelta, err := ParseCRLHeader(deltaDER)
	if err != nil || !hdrDelta.IsDelta {
		t.Fatalf("delta CRL not detected: hdr=%+v err=%v", hdrDelta, err)
	}

	// Indirect CRL detection via IssuingDistributionPoint.indirectCRL = TRUE.
	idpVal, _ := asn1.Marshal(asn1.RawValue{
		Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true,
		Bytes: []byte{0x84, 0x01, 0xff}, // [4] IMPLICIT BOOLEAN TRUE
	})
	tmplInd := *tmpl
	tmplInd.ExtraExtensions = []pkix.Extension{{Id: oidIssuingDistPoint, Critical: true, Value: idpVal}}
	indDER, err := x509.CreateRevocationList(rand.Reader, &tmplInd, ca, key)
	if err != nil {
		t.Fatal(err)
	}
	hdrInd, err := ParseCRLHeader(indDER)
	if err != nil || !hdrInd.IsIndirect {
		t.Fatalf("indirect CRL not detected: hdr=%+v err=%v", hdrInd, err)
	}

	// Truncations and trailing garbage must fail.
	for i := 0; i < len(der); i++ {
		if _, err := ParseCRLHeader(der[:i]); err == nil {
			t.Fatalf("truncated CRL (%d/%d) accepted", i, len(der))
		}
	}
	if _, err := ParseCRLHeader(append(append([]byte(nil), der...), 0x00)); err == nil {
		t.Fatal("CRL with trailing byte accepted")
	}
}

func TestEncodeRevListRoundTrip(t *testing.T) {
	spki1 := sha256.Sum256([]byte("issuer1"))
	spki2 := sha256.Sum256([]byte("issuer2"))
	keys := []revKey{
		{spki: spki2, serial: "\x02"},
		{spki: spki1, serial: "\x10\x20"},
		{spki: spki1, serial: "\x05"},
		{spki: spki1, serial: "\x10\x20"}, // duplicate
		{spki: spki1, serial: "\x01\x02"},
	}
	raw, gz, err := encodeRevList(listMeta{
		BuildDate:           "2026-12-24",
		IntermediateEntries: 2,
		LeafEntries:         2,
		SourceCAs:           10,
		SourceCRLs:          12,
		FailedCRLs:          1,
	}, keys, "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < revHeaderSize || string(raw[:8]) != revMagic || len(gz) == 0 {
		t.Fatalf("unexpected encoded output: raw=%d gz=%d", len(raw), len(gz))
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	inflated, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	if !bytes.Equal(inflated, raw) {
		t.Fatal("inflated gzip bytes differ from raw")
	}
	// Expect 3 buckets: (spki1, len 1: [0x05]), (spki1, len 2: [0x0102, 0x1020]), (spki2, len 1: [0x02])
	// with spki1/spki2 ordered lexicographically.
	buckets := binary.LittleEndian.Uint32(raw[20:24])
	total := binary.LittleEndian.Uint32(raw[24:28])
	if buckets != 3 || total != 4 {
		t.Fatalf("buckets=%d total=%d, want 3 and 4", buckets, total)
	}
	wantSize := revHeaderSize + int(buckets)*revBucketSize + 1 + 4 + 1
	if len(raw) != wantSize {
		t.Fatalf("raw len=%d, want %d", len(raw), wantSize)
	}
	expectedOff := uint32(revHeaderSize + int(buckets)*revBucketSize)
	for i := 0; i < int(buckets); i++ {
		off := revHeaderSize + i*revBucketSize
		slen := uint32(raw[off+32])
		boff := binary.LittleEndian.Uint32(raw[off+36 : off+40])
		cnt := binary.LittleEndian.Uint32(raw[off+40 : off+44])
		if boff != expectedOff {
			t.Fatalf("bucket %d offset=%d, want %d", i, boff, expectedOff)
		}
		for j := uint32(1); j < cnt; j++ {
			p0 := boff + (j-1)*slen
			p1 := boff + j*slen
			if bytes.Compare(raw[p0:p0+slen], raw[p1:p1+slen]) >= 0 {
				t.Fatalf("bucket %d serials not strictly ascending", i)
			}
		}
		expectedOff += cnt * slen
	}
}

func TestParseCRLRejectsSHA1(t *testing.T) {
	ca, key := makeTestCA(t, "SHA1 CRL CA")
	now := time.Now().UTC().Truncate(time.Second)
	oidECDSASHA1 := asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 1}
	sigAlg := pkix.AlgorithmIdentifier{Algorithm: oidECDSASHA1}
	tbs, err := asn1.Marshal(struct {
		Version    int
		SigAlg     pkix.AlgorithmIdentifier
		Issuer     asn1.RawValue
		ThisUpdate time.Time
		NextUpdate time.Time
	}{
		Version:    1,
		SigAlg:     sigAlg,
		Issuer:     asn1.RawValue{FullBytes: ca.RawSubject},
		ThisUpdate: now.Add(-time.Hour),
		NextUpdate: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum(tbs)
	sig, err := key.Sign(rand.Reader, sum[:], crypto.SHA1)
	if err != nil {
		t.Fatal(err)
	}
	der, err := asn1.Marshal(struct {
		TBS       asn1.RawValue
		SigAlg    pkix.AlgorithmIdentifier
		Signature asn1.BitString
	}{
		TBS:       asn1.RawValue{FullBytes: tbs},
		SigAlg:    sigAlg,
		Signature: asn1.BitString{Bytes: sig, BitLength: len(sig) * 8},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCRLHeader(der); err == nil {
		t.Fatal("SHA-1 signed CRL was accepted")
	}
}

func TestBuildCRLTasksRootClassification(t *testing.T) {
	spkiRoot := sha256.Sum256([]byte("root-key"))
	spkiInt := sha256.Sum256([]byte("int-key"))
	sharedURL := "http://crl.example/shared.crl"
	sameKeyURL := "http://crl.example/samekey.crl"

	cas := []*caRecord{
		{Owner: "CA", RecordType: "Intermediate Certificate", SPKIHash: spkiInt, FullCRLs: []string{sharedURL}},
		{Owner: "CA", RecordType: "Root Certificate", SPKIHash: spkiRoot, FullCRLs: []string{sharedURL}},
		// Cross-signed intermediate sharing SPKI with root, listed before root.
		{Owner: "CA", RecordType: "Intermediate Certificate", SPKIHash: spkiRoot, FullCRLs: []string{sameKeyURL}},
		{Owner: "CA", RecordType: "Root Certificate", SPKIHash: spkiRoot, FullCRLs: []string{sameKeyURL}},
	}
	tasks, _, _ := buildCRLTasks(cas)
	byURL := map[string]crlTask{}
	for _, task := range tasks {
		byURL[task.URL] = task
	}
	shared := byURL[sharedURL]
	if len(shared.Issuers) != 2 {
		t.Fatalf("shared URL issuers = %d, want 2", len(shared.Issuers))
	}
	for _, is := range shared.Issuers {
		if is.SPKIHash == spkiInt && is.RecordType != "Intermediate Certificate" {
			t.Errorf("intermediate issuer misclassified as %q", is.RecordType)
		}
		if is.SPKIHash == spkiRoot && is.RecordType != "Root Certificate" {
			t.Errorf("root issuer misclassified as %q", is.RecordType)
		}
	}
	sameKey := byURL[sameKeyURL]
	if len(sameKey.Issuers) != 1 || sameKey.Issuers[0].RecordType != "Root Certificate" {
		t.Fatalf("same-SPKI deduplication kept %+v, want single Root Certificate", sameKey.Issuers)
	}
}

func TestParseRealPublicCRLs(t *testing.T) {
	bases := []string{"root_01", "root_02", "leaf_01", "leaf_02"}
	for _, base := range bases {
		t.Run(base, func(t *testing.T) {
			rawCRL, err := os.ReadFile(filepath.Join("testdata", base+".crl"))
			if err != nil {
				t.Fatal(err)
			}
			pemCert, err := os.ReadFile(filepath.Join("testdata", base+"_issuer.pem"))
			if err != nil {
				t.Fatal(err)
			}
			blk, _ := pem.Decode(pemCert)
			if blk == nil {
				t.Fatal("failed to decode issuer PEM")
			}
			issuer, err := x509.ParseCertificate(blk.Bytes)
			if err != nil {
				t.Fatal(err)
			}

			hdr, err := ParseCRLHeader(rawCRL)
			if err != nil {
				t.Fatalf("ParseCRLHeader: %v", err)
			}
			if hdr.IsDelta || hdr.IsIndirect {
				t.Fatalf("unexpected delta=%v indirect=%v", hdr.IsDelta, hdr.IsIndirect)
			}
			if err := hdr.VerifySignature(issuer); err != nil {
				t.Fatalf("VerifySignature: %v", err)
			}

			var got []CRLEntry
			if err := hdr.WalkEntries(func(e CRLEntry) error {
				cp := e
				cp.Serial = append([]byte(nil), e.Serial...)
				got = append(got, cp)
				return nil
			}); err != nil {
				t.Fatalf("WalkEntries: %v", err)
			}
			if len(got) == 0 {
				t.Fatal("expected at least one revoked entry")
			}

			// Differential check against crypto/x509.ParseRevocationList.
			std, err := x509.ParseRevocationList(rawCRL)
			if err != nil {
				t.Fatalf("x509.ParseRevocationList: %v", err)
			}
			if err := std.CheckSignatureFrom(issuer); err != nil {
				t.Fatalf("stdlib CheckSignatureFrom: %v", err)
			}
			if len(got) != len(std.RevokedCertificateEntries) {
				t.Fatalf("entry count %d != stdlib %d", len(got), len(std.RevokedCertificateEntries))
			}
			hasKeyComp := false
			for i, se := range std.RevokedCertificateEntries {
				wantSerial := canonicalBigSerial(se.SerialNumber)
				if string(got[i].Serial) != wantSerial {
					t.Errorf("entry %d serial %x != stdlib %x", i, got[i].Serial, []byte(wantSerial))
				}
				if !got[i].RevocationDate.Equal(se.RevocationTime) {
					t.Errorf("entry %d date %v != stdlib %v", i, got[i].RevocationDate, se.RevocationTime)
				}
				gotReason := got[i].Reason
				if gotReason == crlReasonAbsent {
					gotReason = 0
				}
				if gotReason != se.ReasonCode {
					t.Errorf("entry %d reason %d != stdlib %d", i, gotReason, se.ReasonCode)
				}
				if got[i].Reason == crlReasonKeyCompromise {
					hasKeyComp = true
				}
			}
			if base[0] == 'l' && !hasKeyComp {
				t.Errorf("%s: expected at least one keyCompromise entry", base)
			}
		})
	}
}

func FuzzParseCRL(f *testing.F) {
	ca, key := makeTestCA(f, "Fuzz CRL CA")
	now := time.Now().UTC().Truncate(time.Second)
	der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number:     big.NewInt(1),
		ThisUpdate: now.Add(-time.Hour),
		NextUpdate: now.Add(time.Hour),
		RevokedCertificateEntries: []x509.RevocationListEntry{
			{SerialNumber: big.NewInt(12345), RevocationTime: now, ReasonCode: 1},
		},
	}, ca, key)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(der)
	f.Add(pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}))
	f.Add([]byte{0x30, 0x80})
	f.Add([]byte{0x30, 0x00})
	for _, base := range []string{"root_01", "root_02", "leaf_01", "leaf_02"} {
		if b, err := os.ReadFile(filepath.Join("testdata", base+".crl")); err == nil {
			f.Add(b)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		hdr, err := ParseCRLHeader(data)
		if err != nil {
			return
		}
		_ = hdr.VerifySignature(ca)
		_ = hdr.WalkEntries(func(e CRLEntry) error {
			if len(e.Serial) == 0 || len(e.Serial) > maxRevSerialLen {
				t.Fatalf("bad serial length %d", len(e.Serial))
			}
			return nil
		})
	})
}
