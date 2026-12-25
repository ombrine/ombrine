package netload

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// buildTestRevList builds a valid OMBRREV1 gzipped table for tests.
type testRevEntry struct {
	issuer *x509.Certificate
	serial *big.Int
}

func buildTestRevTable(t testing.TB, buildDate string, entries []testRevEntry) (*revTable, []byte) {
	t.Helper()
	type bk struct {
		spki [32]byte
		slen byte
	}
	grouped := map[bk][]string{}
	var sbuf [maxRevSerialLen]byte
	for _, e := range entries {
		s := canonicalSerial(e.serial, sbuf[:])
		if len(s) == 0 {
			t.Fatalf("bad test serial %v", e.serial)
		}
		k := bk{spki: sha256.Sum256(e.issuer.RawSubjectPublicKeyInfo), slen: byte(len(s))}
		grouped[k] = append(grouped[k], string(s))
	}
	keys := make([]bk, 0, len(grouped))
	for k := range grouped {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if c := bytes.Compare(keys[i].spki[:], keys[j].spki[:]); c != 0 {
			return c < 0
		}
		return keys[i].slen < keys[j].slen
	})
	totalEntries := 0
	serialBytes := 0
	for _, k := range keys {
		sort.Strings(grouped[k])
		out := grouped[k][:0]
		for _, s := range grouped[k] {
			if len(out) == 0 || out[len(out)-1] != s {
				out = append(out, s)
			}
		}
		grouped[k] = out
		totalEntries += len(out)
		serialBytes += len(out) * int(k.slen)
	}
	dirSize := len(keys) * revListBucketSize
	raw := make([]byte, revListHeaderSize+dirSize+serialBytes)
	copy(raw[0:8], revListMagic)
	copy(raw[8:18], buildDate)
	binary.LittleEndian.PutUint32(raw[20:24], uint32(len(keys)))
	binary.LittleEndian.PutUint32(raw[24:28], uint32(totalEntries))
	binary.LittleEndian.PutUint32(raw[28:32], uint32(totalEntries))
	binary.LittleEndian.PutUint32(raw[36:40], 1)
	binary.LittleEndian.PutUint32(raw[40:44], 1)

	off := uint32(revListHeaderSize + dirSize)
	for i, k := range keys {
		doff := revListHeaderSize + i*revListBucketSize
		copy(raw[doff:doff+32], k.spki[:])
		raw[doff+32] = k.slen
		binary.LittleEndian.PutUint32(raw[doff+36:doff+40], off)
		binary.LittleEndian.PutUint32(raw[doff+40:doff+44], uint32(len(grouped[k])))
		for _, s := range grouped[k] {
			copy(raw[off:off+uint32(k.slen)], s)
			off += uint32(k.slen)
		}
	}
	var gbuf bytes.Buffer
	zw := gzip.NewWriter(&gbuf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	tbl, err := inflateRevList(gbuf.Bytes())
	if err != nil {
		t.Fatalf("inflateRevList: %v", err)
	}
	return tbl, raw
}

func issueIntermediate(t testing.TB, parent *ocspTestCA, serial int64, name string) *ocspTestCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent.cert, &key.PublicKey, parent.key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &ocspTestCA{cert: c, key: key}
}

func withRevTable(t *testing.T, tbl *revTable) {
	t.Helper()
	prev := revListOverride.Swap(tbl)
	t.Cleanup(func() { revListOverride.Store(prev) })
}

func TestEmbeddedRevocationList(t *testing.T) {
	tbl, err := inflateRevList(revListGz)
	if err != nil {
		t.Fatalf("embedded revlist.gz failed to load: %v", err)
	}
	meta := tbl.meta
	if !validBuildDate([]byte(meta.BuildDate)) {
		t.Fatalf("invalid build date %q", meta.BuildDate)
	}
	if meta.SourceCAs == 0 || meta.SourceCRLs == 0 || meta.TotalEntries == 0 {
		t.Fatalf("unexpectedly empty embedded list: %+v", meta)
	}
	if meta.IntermediateEntries == 0 {
		t.Errorf("expected revoked intermediates in embedded list: %+v", meta)
	}
	got := RevocationListInfo()
	if got != meta {
		t.Errorf("RevocationListInfo() = %+v, want %+v", got, meta)
	}
	t.Logf("embedded revlist: date=%s total=%d intermediates=%d leaves=%d (maxAgeDays=%d) cas=%d crls=%d failed=%d gz=%dB raw=%dB",
		meta.BuildDate, meta.TotalEntries, meta.IntermediateEntries, meta.LeafEntries, meta.LeafMaxAgeDays,
		meta.SourceCAs, meta.SourceCRLs, meta.FailedCRLs, len(revListGz), len(tbl.data))
}

func TestRevocationListHierarchy(t *testing.T) {
	root := newOCSPTestCA(t, "Test Root CA")
	otherRoot := newOCSPTestCA(t, "Unrelated Root CA")
	goodInt := issueIntermediate(t, root, 10, "Good Intermediate CA")
	revInt := issueIntermediate(t, root, 20, "Revoked Intermediate CA")
	revInt2 := issueIntermediate(t, otherRoot, 21, "Revoked Intermediate CA 2")
	// Cross-sign goodInt's key under otherRoot so two verified chains share
	// the same leaf issuer SPKI.
	crossDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber:          big.NewInt(11),
		Subject:               goodInt.cert.Subject,
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}, otherRoot.cert, &goodInt.key.PublicKey, otherRoot.key)
	if err != nil {
		t.Fatal(err)
	}
	crossGoodInt, err := x509.ParseCertificate(crossDER)
	if err != nil {
		t.Fatal(err)
	}

	goodLeaf, _ := goodInt.issue(t, 100, false, nil, "good.test")
	revLeaf, _ := goodInt.issue(t, 0x80, false, nil, "compromised.test") // high bit set in DER
	underRevIntLeaf, _ := revInt.issue(t, 300, false, nil, "sub.test")
	// Same serial as revLeaf, but issued by an unrelated CA.
	sameSerialOtherCA, _ := otherRoot.issue(t, 0x80, false, nil, "other.test")

	// Edge-case serials: 0 and 32-byte max serial.
	zeroSerialLeaf, _ := goodInt.issue(t, 0, false, nil, "zero.test")
	bigSerial := new(big.Int).SetBytes(bytes.Repeat([]byte{0xab}, maxRevSerialLen))
	bigKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	bigDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: bigSerial,
		Subject:      pkix.Name{CommonName: "big.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"big.test"},
	}, goodInt.cert, &bigKey.PublicKey, goodInt.key)
	if err != nil {
		t.Fatal(err)
	}
	bigLeaf, _ := x509.ParseCertificate(bigDER)

	tbl, _ := buildTestRevTable(t, "2026-12-24", []testRevEntry{
		{issuer: root.cert, serial: revInt.cert.SerialNumber},
		{issuer: otherRoot.cert, serial: revInt2.cert.SerialNumber},
		{issuer: goodInt.cert, serial: revLeaf.SerialNumber},
		{issuer: goodInt.cert, serial: big.NewInt(0)},
		{issuer: goodInt.cert, serial: bigSerial},
	})
	withRevTable(t, tbl)

	const wantMsg = "The site's certificate (or its issuer) has been revoked"

	cases := []struct {
		name     string
		chains   [][]*x509.Certificate
		wantErr  bool
		wantIsCA bool
	}{
		{"good chain", [][]*x509.Certificate{{goodLeaf, goodInt.cert, root.cert}}, false, false},
		{"revoked key-compromise leaf", [][]*x509.Certificate{{revLeaf, goodInt.cert, root.cert}}, true, false},
		{"leaf under revoked intermediate", [][]*x509.Certificate{{underRevIntLeaf, revInt.cert, root.cert}}, true, true},
		{"same serial different issuer", [][]*x509.Certificate{{sameSerialOtherCA, otherRoot.cert}}, false, false},
		{"revoked zero serial", [][]*x509.Certificate{{zeroSerialLeaf, goodInt.cert, root.cert}}, true, false},
		{"revoked 32-byte serial", [][]*x509.Certificate{{bigLeaf, goodInt.cert, root.cert}}, true, false},
		{"one clean chain and one revoked cross-sign chain (allowed)", [][]*x509.Certificate{
			{goodLeaf, revInt.cert, root.cert},
			{goodLeaf, goodInt.cert, root.cert},
		}, false, false},
		{"all verified chains have revoked intermediates", [][]*x509.Certificate{
			{goodLeaf, revInt.cert, root.cert},
			{goodLeaf, revInt2.cert, otherRoot.cert},
		}, true, true},
		{"revoked leaf across cross-signed intermediates", [][]*x509.Certificate{
			{revLeaf, goodInt.cert, root.cert},
			{revLeaf, crossGoodInt, otherRoot.cert},
		}, true, false},
		{"empty chain does not mask revoked chain", [][]*x509.Certificate{
			nil,
			{revLeaf, goodInt.cert, root.cert},
		}, true, false},
		{"no verified chains", nil, false, false},
		{"self-signed anchor only", [][]*x509.Certificate{{revLeaf}}, false, false},
	}

	for _, tc := range cases {
		err := VerifyRevocationList(tls.ConnectionState{VerifiedChains: tc.chains})
		if !tc.wantErr {
			if err != nil {
				t.Errorf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: expected revocation error, got nil", tc.name)
			continue
		}
		var rle *RevocationListError
		if !errors.As(err, &rle) {
			t.Errorf("%s: got %T (%v), want *RevocationListError", tc.name, err, err)
			continue
		}
		if rle.IsCA != tc.wantIsCA {
			t.Errorf("%s: IsCA=%v, want %v", tc.name, rle.IsCA, tc.wantIsCA)
		}
		if err.Error() != wantMsg {
			t.Errorf("%s: Error() = %q, want %q", tc.name, err.Error(), wantMsg)
		}
		if !IsTLSError(err) {
			t.Errorf("%s: IsTLSError(%v) = false", tc.name, err)
		}
	}
}

func revTestServer(t *testing.T, chain [][]byte, key *ecdsa.PrivateKey, maxV uint16) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}},
		MaxVersion:   maxV,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	return port
}

func TestRevocationListLoopback(t *testing.T) {
	root := newOCSPTestCA(t, "Loopback Root CA")
	goodInt := issueIntermediate(t, root, 11, "Loopback Good Int")
	revInt := issueIntermediate(t, root, 22, "Loopback Revoked Int")

	goodLeaf, goodKey := goodInt.issue(t, 101, false, nil, "site.test")
	revLeaf, revKey := goodInt.issue(t, 102, false, nil, "site.test")
	subLeaf, subKey := revInt.issue(t, 103, false, nil, "site.test")

	tbl, _ := buildTestRevTable(t, "2026-12-24", []testRevEntry{
		{issuer: root.cert, serial: revInt.cert.SerialNumber},
		{issuer: goodInt.cert, serial: revLeaf.SerialNumber},
	})
	withRevTable(t, tbl)

	const wantMsg = "The site's certificate (or its issuer) has been revoked"

	for _, tc := range []struct {
		name     string
		chain    [][]byte
		key      *ecdsa.PrivateKey
		wantFail bool
		wantIsCA bool
	}{
		{"good leaf", [][]byte{goodLeaf.Raw, goodInt.cert.Raw}, goodKey, false, false},
		{"revoked leaf", [][]byte{revLeaf.Raw, goodInt.cert.Raw}, revKey, true, false},
		{"revoked intermediate", [][]byte{subLeaf.Raw, revInt.cert.Raw}, subKey, true, true},
	} {
		for _, maxV := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
			port := revTestServer(t, tc.chain, tc.key, maxV)
			u, _ := url.Parse("https://site.test:" + port + "/")
			st := NewNetworkState(false)
			st.SetExtraRoots([]*x509.Certificate{root.cert})
			l := trustLoader(st)
			resp, err := l.Fetch(context.Background(), Request{URL: u})
			if !tc.wantFail {
				if err != nil || string(resp.Body) != "ok" {
					t.Errorf("%s (max %x): got err=%v", tc.name, maxV, err)
				}
				continue
			}
			if err == nil {
				t.Errorf("%s (max %x): revoked connection was allowed", tc.name, maxV)
				continue
			}
			var rle *RevocationListError
			if !errors.As(err, &rle) {
				t.Errorf("%s (max %x): expected *RevocationListError, got %T: %v", tc.name, maxV, err, err)
				continue
			}
			if rle.IsCA != tc.wantIsCA {
				t.Errorf("%s (max %x): IsCA=%v, want %v", tc.name, maxV, rle.IsCA, tc.wantIsCA)
			}
			if !IsTLSError(err) {
				t.Errorf("%s (max %x): IsTLSError=false", tc.name, maxV)
			}
			if !strings.Contains(err.Error(), wantMsg) {
				t.Errorf("%s (max %x): error %q lacks %q", tc.name, maxV, err.Error(), wantMsg)
			}
		}
	}

	// Verify wiring across WebSocket, Transport, and useAnchors.
	cs := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{revLeaf, goodInt.cert, root.cert}}}
	var rle *RevocationListError
	l := NewLoader()
	if c := l.wsTLSConfig("site.test"); c.VerifyConnection == nil || !errors.As(c.VerifyConnection(cs), &rle) {
		t.Error("WebSocket TLS config does not check built-in revocation list")
	}
	if c := NewTransport().TLSClientConfig; c.VerifyConnection == nil || !errors.As(c.VerifyConnection(cs), &rle) {
		t.Error("Transport TLS config does not check built-in revocation list")
	}
	st := NewNetworkState(false)
	st.SetExtraRoots([]*x509.Certificate{root.cert})
	cfg := NewTransport().TLSClientConfig
	st.useAnchors(cfg, st.anchors())
	if !errors.As(cfg.VerifyConnection(cs), &rle) {
		t.Error("useAnchors dropped built-in revocation list check")
	}
	// Verify pooled transport keeps revocation check and still fails with
	// ErrNetworkChanged when roots change mid-flight.
	pl := &Loader{Net: st}
	pl.init()
	p := pl.pool("https://site.test", classPublic, false)
	if !errors.As(p.tr.TLSClientConfig.VerifyConnection(cs), &rle) {
		t.Error("pooled transport TLS config does not check built-in revocation list")
	}
	st.SetExtraRoots(nil)
	if err := p.tr.TLSClientConfig.VerifyConnection(cs); !errors.Is(err, ErrNetworkChanged) {
		t.Errorf("stale pooled transport VerifyConnection = %v, want ErrNetworkChanged", err)
	}
}

func TestRevocationLookupZeroAlloc(t *testing.T) {
	root := newOCSPTestCA(t, "Alloc Root CA")
	inter := issueIntermediate(t, root, 1, "Alloc Int CA")
	leaf, _ := inter.issue(t, 42, false, nil, "alloc.test")

	// Ensure embedded list is already inflated before measuring lookups.
	_ = RevocationListInfo()

	cs := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf, inter.cert, root.cert}}}
	allocs := testing.AllocsPerRun(1000, func() {
		if err := VerifyRevocationList(cs); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("VerifyRevocationList allocated %.2f times per call, want 0", allocs)
	}

	// Also test zero allocs against a synthetic table with a hit-miss search.
	tbl, _ := buildTestRevTable(t, "2026-12-24", []testRevEntry{
		{issuer: inter.cert, serial: big.NewInt(1)},
		{issuer: inter.cert, serial: big.NewInt(999)},
	})
	spki := sha256.Sum256(inter.cert.RawSubjectPublicKeyInfo)
	var sbuf [maxRevSerialLen]byte
	ser := canonicalSerial(leaf.SerialNumber, sbuf[:])
	allocsContains := testing.AllocsPerRun(1000, func() {
		if tbl.contains(spki, ser) {
			t.Fatal("unexpected match")
		}
	})
	if allocsContains != 0 {
		t.Fatalf("revTable.contains allocated %.2f times per call, want 0", allocsContains)
	}
}

func BenchmarkVerifyRevocationList(b *testing.B) {
	root := newOCSPTestCA(b, "Bench Root CA")
	inter := issueIntermediate(b, root, 1, "Bench Int CA")
	leaf, _ := inter.issue(b, 42, false, nil, "bench.test")
	_ = RevocationListInfo()
	cs := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf, inter.cert, root.cert}}}
	b.ReportAllocs()
	for b.Loop() {
		if err := VerifyRevocationList(cs); err != nil {
			b.Fatal(err)
		}
	}
}

func TestParseRevListCorrupt(t *testing.T) {
	root := newOCSPTestCA(t, "Corrupt Root CA")
	_, validRaw := buildTestRevTable(t, "2026-12-24", []testRevEntry{
		{issuer: root.cert, serial: big.NewInt(1)},
		{issuer: root.cert, serial: big.NewInt(2)},
	})

	if _, err := parseRevList(validRaw); err != nil {
		t.Fatalf("valid raw rejected: %v", err)
	}

	// Bad magic.
	bad := append([]byte(nil), validRaw...)
	bad[0] = 'X'
	if _, err := parseRevList(bad); err == nil {
		t.Error("bad magic accepted")
	}

	// Bad date.
	bad = append([]byte(nil), validRaw...)
	copy(bad[8:18], "not-a-date")
	if _, err := parseRevList(bad); err == nil {
		t.Error("bad date accepted")
	}

	// Non-zero reserved byte.
	bad = append([]byte(nil), validRaw...)
	bad[55] = 1
	if _, err := parseRevList(bad); err == nil {
		t.Error("non-zero reserved accepted")
	}

	// Unsorted serials in bucket (swap serial 1 and serial 2).
	bad = append([]byte(nil), validRaw...)
	bad[len(bad)-2], bad[len(bad)-1] = bad[len(bad)-1], bad[len(bad)-2]
	if _, err := parseRevList(bad); err == nil {
		t.Error("unsorted serials accepted")
	}

	// Duplicate serials in bucket.
	bad = append([]byte(nil), validRaw...)
	bad[len(bad)-1] = bad[len(bad)-2]
	if _, err := parseRevList(bad); err == nil {
		t.Error("duplicate serials accepted")
	}

	// Wrong totalEntries count.
	bad = append([]byte(nil), validRaw...)
	binary.LittleEndian.PutUint32(bad[24:28], 99)
	if _, err := parseRevList(bad); err == nil {
		t.Error("mismatched totalEntries accepted")
	}

	// Mismatched intermediateEntries + leafEntries vs totalEntries.
	bad = append([]byte(nil), validRaw...)
	binary.LittleEndian.PutUint32(bad[32:36], 1) // leafEntries=1 while intermediateEntries=2, total=2
	if _, err := parseRevList(bad); err == nil {
		t.Error("mismatched intermediate+leaf count accepted")
	}

	// Overflowing bucket count (0xffffffff).
	bad = append([]byte(nil), validRaw...)
	binary.LittleEndian.PutUint32(bad[20:24], 0xffffffff)
	if _, err := parseRevList(bad); err == nil {
		t.Error("overflowing bucket count accepted")
	}

	// Non-zero bucket padding byte.
	bad = append([]byte(nil), validRaw...)
	bad[revListHeaderSize+33] = 1
	if _, err := parseRevList(bad); err == nil {
		t.Error("non-zero bucket pad byte accepted")
	}

	// Invalid serial length (0 and > maxRevSerialLen).
	for _, slen := range []byte{0, maxRevSerialLen + 1} {
		bad = append([]byte(nil), validRaw...)
		bad[revListHeaderSize+32] = slen
		if _, err := parseRevList(bad); err == nil {
			t.Errorf("invalid serial length %d accepted", slen)
		}
	}

	// Unsorted and duplicate buckets.
	_, twoBuckets := buildTestRevTable(t, "2026-12-24", []testRevEntry{
		{issuer: root.cert, serial: big.NewInt(1)},
		{issuer: root.cert, serial: big.NewInt(0x0102)},
	})
	bad = append([]byte(nil), twoBuckets...)
	// Swap the two 33-byte bucket keys (leaving offsets invalid or key order descending).
	b0 := revListHeaderSize
	b1 := revListHeaderSize + revListBucketSize
	var tmp [33]byte
	copy(tmp[:], bad[b0:b0+33])
	copy(bad[b0:b0+33], bad[b1:b1+33])
	copy(bad[b1:b1+33], tmp[:])
	if _, err := parseRevList(bad); err == nil {
		t.Error("unsorted buckets accepted")
	}

	// Truncated payload.
	for i := 0; i < len(validRaw); i++ {
		if _, err := parseRevList(validRaw[:i]); err == nil {
			t.Fatalf("truncated raw (%d/%d) accepted", i, len(validRaw))
		}
	}

	// Corrupt gzip.
	if _, err := inflateRevList([]byte("not gzip")); err == nil {
		t.Error("corrupt gzip accepted")
	}

	// Oversized gzip payload (> maxRevListBytes) must be rejected cleanly.
	var bomb bytes.Buffer
	zw := gzip.NewWriter(&bomb)
	chunk := make([]byte, 1<<20)
	for written := 0; written <= maxRevListBytes; written += len(chunk) {
		if _, err := zw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := inflateRevList(bomb.Bytes()); err == nil {
		t.Error("oversized gzip payload accepted")
	}
}

func TestRevocationListConcurrent(t *testing.T) {
	root := newOCSPTestCA(t, "Race Root CA")
	inter := issueIntermediate(t, root, 7, "Race Int CA")
	goodLeaf, _ := inter.issue(t, 100, false, nil, "good.race.test")
	revLeaf, _ := inter.issue(t, 101, false, nil, "rev.race.test")

	// Exercise concurrent lookups against the embedded list (including first-use OnceValue).
	var wg sync.WaitGroup
	goodCS := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{goodLeaf, inter.cert, root.cert}}}
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if err := VerifyRevocationList(goodCS); err != nil {
					t.Errorf("embedded lookup failed: %v", err)
					return
				}
				if meta := RevocationListInfo(); meta.TotalEntries == 0 {
					t.Errorf("empty metadata: %+v", meta)
					return
				}
			}
		}()
	}
	wg.Wait()

	// Exercise concurrent hits and misses against a synthetic table.
	tbl, _ := buildTestRevTable(t, "2026-12-24", []testRevEntry{
		{issuer: inter.cert, serial: revLeaf.SerialNumber},
	})
	revCS := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{revLeaf, inter.cert, root.cert}}}
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if (id+i)%2 == 0 {
					if err := tbl.verifyChains(goodCS.VerifiedChains); err != nil {
						t.Errorf("good chain rejected: %v", err)
						return
					}
				} else {
					var rle *RevocationListError
					if err := tbl.verifyChains(revCS.VerifiedChains); !errors.As(err, &rle) {
						t.Errorf("revoked chain error = %v, want *RevocationListError", err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func FuzzParseRevList(f *testing.F) {
	root := newOCSPTestCA(f, "Fuzz RevList CA")
	_, validRaw := buildTestRevTable(f, "2026-12-24", []testRevEntry{
		{issuer: root.cert, serial: big.NewInt(1)},
		{issuer: root.cert, serial: big.NewInt(0x0102)},
	})
	f.Add(validRaw)
	f.Add([]byte("OMBRREV1"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		tbl, err := parseRevList(data)
		if err != nil {
			return
		}
		var spki [32]byte
		_ = tbl.contains(spki, []byte{1})
	})
}

// TestRevocationListLongChains: a revoked certificate deep in a long chain
// is found, and chains beyond the check's bounds never allow a connection
// (they used to be accepted when only their first 16 certificates were
// clean).
func TestRevocationListLongChains(t *testing.T) {
	root := newOCSPTestCA(t, "Long Chain Root CA")
	goodInt := issueIntermediate(t, root, 10, "Long Chain Good CA")
	revInt := issueIntermediate(t, root, 20, "Long Chain Revoked CA")
	leaf, _ := goodInt.issue(t, 100, false, nil, "long.test")
	tbl, _ := buildTestRevTable(t, "2026-12-26", []testRevEntry{
		{issuer: root.cert, serial: revInt.cert.SerialNumber},
	})
	withRevTable(t, tbl)

	// chain builds leaf, n copies of goodInt, then tail.
	chain := func(n int, tail ...*x509.Certificate) []*x509.Certificate {
		c := []*x509.Certificate{leaf}
		for i := 0; i < n; i++ {
			c = append(c, goodInt.cert)
		}
		return append(c, tail...)
	}
	good := chain(1, root.cert)

	deepRevoked := chain(18, revInt.cert, root.cert) // revoked link at index 19
	if err := tbl.verifyChains([][]*x509.Certificate{deepRevoked}); err == nil {
		t.Error("revoked intermediate at depth 19 was not found")
	}
	tooLong := chain(maxRevChainLen+4, root.cert)
	if err := tbl.verifyChains([][]*x509.Certificate{tooLong}); err == nil {
		t.Errorf("a clean chain of %d certificates (over the %d bound) allowed the connection", len(tooLong), maxRevChainLen)
	}
	if err := tbl.verifyChains([][]*x509.Certificate{tooLong, good}); err != nil {
		t.Errorf("a complete clean chain next to an overlong one was rejected: %v", err)
	}
	many := make([][]*x509.Certificate, 0, maxRevChains+1)
	for i := 0; i < maxRevChains; i++ {
		many = append(many, tooLong)
	}
	many = append(many, good) // past the chain-count bound: not checked
	if err := tbl.verifyChains(many); err == nil {
		t.Error("connection allowed although no chain within the bounds was checked completely")
	}
	if err := tbl.verifyChains([][]*x509.Certificate{good}); err != nil {
		t.Errorf("good chain rejected: %v", err)
	}
}
