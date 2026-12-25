package cachestore

import (
	"bytes"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/profile/idb/kv"
)

// STG-02: Vary matching must not allocate gigabytes or take quadratic time on
// repeated headers + repeated Vary tokens, and must detect Vary: * past 1000 tokens.
func TestSRVaryMatchingBoundedAndStarNotBypassed(t *testing.T) {
	// 1) Vary: * past MaxHeaders dummy tokens must still be detected as star.
	varyStar := strings.Repeat("a,", MaxHeaders+5) + "*"
	if _, star := VaryNames([]Header{{Name: "Vary", Value: varyStar}}); !star {
		t.Errorf("VaryNames missed '*' past MaxHeaders dummy tokens")
	}

	// 2) Duplicate request headers + repeated Vary tokens must not blow up memory/CPU.
	s := New(Options{})
	defer s.Close()
	id, err := s.Open("c")
	if err != nil {
		t.Fatal(err)
	}
	reqHeaders := make([]Header, 500)
	for i := range reqHeaders {
		reqHeaders[i] = Header{Name: "x", Value: strings.Repeat("v", 200)}
	}
	e := Entry{
		Request: Request{
			URL:    "https://a.test/1",
			Method: "GET",
			Header: reqHeaders,
		},
		Response: Response{
			Type:       "basic",
			URLList:    []string{"https://a.test/1"},
			Status:     200,
			StatusText: "OK",
			Header:     []Header{{Name: "Vary", Value: strings.Repeat("x,", 900) + "x"}},
			Body:       []byte("ok"),
		},
	}
	if err := s.Put(id, []Entry{e}, false); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	t0 := time.Now()
	got, err := s.Match(id, &e.Request, QueryOptions{}, 1, true)
	elapsed := time.Since(t0)
	runtime.ReadMemStats(&m1)
	if err != nil || len(got) != 1 {
		t.Fatalf("Match: len=%d err=%v", len(got), err)
	}
	allocMiB := (m1.TotalAlloc - m0.TotalAlloc) >> 20
	if allocMiB > 20 || elapsed > 500*time.Millisecond {
		t.Fatalf("varyMatches blew up: allocated %d MiB in %v for 1 entry", allocMiB, elapsed)
	}
}

// STG-03: Put must validate per-field limits before encoding so entries written
// by Put are always decodable by decodeMeta (and oversized fields don't allocate
// huge buffers before MaxMetaSize rejection).
func TestSRPutValidatesMatchesDecode(t *testing.T) {
	s := New(Options{})
	defer s.Close()
	id, err := s.Open("c")
	if err != nil {
		t.Fatal(err)
	}
	// StatusText > MaxURLLen (32 KiB) fits within MaxMetaSize (256 KiB) but
	// fails decodeMeta, silently hiding the entry while consuming quota!
	e := ent("https://a.test/badstatus", "body")
	e.Response.StatusText = strings.Repeat("S", MaxURLLen+10)
	if err := s.Put(id, []Entry{e}, false); err == nil {
		// Check whether it became a ghost entry invisible to Match!
		got, _ := s.Match(id, get("https://a.test/badstatus"), QueryOptions{}, 1, true)
		t.Fatalf("Put accepted >MaxURLLen StatusText (usage=%d, Match len=%d)", s.Usage(), len(got))
	}
	// Out-of-range Status (e.g. 2000) also fails decodeMeta.
	e2 := ent("https://a.test/badcode", "body")
	e2.Response.Status = 2000
	if err := s.Put(id, []Entry{e2}, false); err == nil {
		t.Fatal("Put accepted invalid Status=2000")
	}
}

// STG-09: Repeatedly storing the same opaque response must produce identical
// padding so an attacker cannot average/min-max out the padding to leak exact
// cross-origin response size.
func TestSROpaquePaddingDeterministicPerResponse(t *testing.T) {
	s := New(Options{})
	defer s.Close()
	id, err := s.Open("c")
	if err != nil {
		t.Fatal(err)
	}
	op := Entry{
		Request: *get("https://victim.test/secret"),
		Response: Response{
			Type:     "opaque",
			URLList:  []string{"https://victim.test/secret"},
			NullBody: true,
		},
	}
	if err := s.Put(id, []Entry{op}, false); err != nil {
		t.Fatal(err)
	}
	u0 := s.Usage()
	for i := range 20 {
		if err := s.Put(id, []Entry{op}, false); err != nil {
			t.Fatal(err)
		}
		if u := s.Usage(); u != u0 {
			t.Fatalf("iteration %d: opaque padding changed on identical response (%d != %d), enabling XS-Leak", i, u, u0)
		}
	}
}

// STG-30: DeleteEntries must not fail with QuotaExceededError when matched
// entries' combined metadata exceeds MaxResultBytes (or buffer all metadata).
func TestSRDeleteEntriesLargeMetadata(t *testing.T) {
	s := New(Options{})
	defer s.Close()
	id, err := s.Open("c")
	if err != nil {
		t.Fatal(err)
	}
	// 1100 entries x 240 KiB exceeds MaxResultBytes (256 MiB) in metadata alone.
	if testing.Short() {
		t.Skip("allocates ~264 MiB")
	}
	bigVal := strings.Repeat("h", 240<<10)
	// Put in batches of 100 (each batch ~24 MiB < MaxBatchBytes 256 MiB).
	for b := 0; b < 11; b++ {
		batch := make([]Entry, 100)
		for i := range batch {
			n := b*100 + i
			batch[i] = ent("https://a.test/p?"+strings.Repeat("x", 1)+string(rune('a'+n%26))+string(rune('a'+(n/26)%26))+string(rune('a'+(n/676)%26)), "", Header{Name: "x-pad", Value: bigVal})
		}
		if err := s.Put(id, batch, false); err != nil {
			t.Fatalf("Put batch %d: %v", b, err)
		}
	}
	ok, err := s.DeleteEntries(id, get("https://a.test/p"), QueryOptions{IgnoreSearch: true})
	if err != nil || !ok {
		t.Fatalf("DeleteEntries failed on >MaxResultBytes metadata: ok=%v err=%v", ok, err)
	}
	if es, _ := s.Match(id, nil, QueryOptions{}, 1, false); len(es) != 0 {
		t.Fatalf("entries survived DeleteEntries: %d", len(es))
	}
}

// Vary headers with > MaxHeaders distinct field names must be treated as
// non-matchable (star=true) instead of silently dropping trailing headers.
func TestSRVaryOverflowRejectedAndNonMatchable(t *testing.T) {
	var b strings.Builder
	for i := range MaxHeaders {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("h")
		b.WriteString(strconv.Itoa(i))
	}
	b.WriteString(",authorization")
	varyHdr := []Header{{Name: "Vary", Value: b.String()}}

	if _, star := VaryNames(varyHdr); !star {
		t.Fatal("VaryNames silently dropped Vary tokens beyond MaxHeaders instead of marking star=true")
	}
	if varyMatches([]Header{{Name: "authorization", Value: "Bearer B"}}, []Header{{Name: "authorization", Value: "Bearer A"}}, varyHdr) {
		t.Fatal("varyMatches matched despite overflowing Vary header containing authorization")
	}

	s := New(Options{})
	defer s.Close()
	id, err := s.Open("c")
	if err != nil {
		t.Fatal(err)
	}
	e := ent("https://a.test/auth", "secret", varyHdr...)
	e.Request.Header = []Header{{Name: "authorization", Value: "Bearer A"}}
	if err := s.Put(id, []Entry{e}, false); err == nil {
		t.Fatal("Put accepted response with > MaxHeaders distinct Vary tokens")
	}
}

// Opaque response padding key must persist across store restarts (so an attacker
// cannot re-store across restarts to average out padding) and rotate on DeleteAll.
func TestSROpaquePaddingPersistsAcrossRestartAndRotatesOnWipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	op := Entry{
		Request: *get("https://victim.test/secret"),
		Response: Response{
			Type:     "opaque",
			URLList:  []string{"https://victim.test/secret"},
			NullBody: true,
		},
	}

	s1 := New(Options{Path: path, KV: kv.Options{NoSync: true}})
	id1, err := s1.Open("c")
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Put(id1, []Entry{op}, false); err != nil {
		t.Fatal(err)
	}
	u1 := s1.Usage()
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen and re-store the identical opaque response: padding must match u1.
	s2 := New(Options{Path: path, KV: kv.Options{NoSync: true}})
	defer s2.Close()
	id2, err := s2.Open("c")
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Put(id2, []Entry{op}, false); err != nil {
		t.Fatal(err)
	}
	if u2 := s2.Usage(); u2 != u1 {
		t.Fatalf("opaque padding changed across restart (%d != %d): padKey was not persisted", u2, u1)
	}

	// DeleteAll must rotate the padding key.
	rotated := false
	for range 5 {
		s2.DeleteAll()
		id3, err := s2.Open("c")
		if err != nil {
			t.Fatal(err)
		}
		if err := s2.Put(id3, []Entry{op}, false); err != nil {
			t.Fatal(err)
		}
		if s2.Usage() != u1 {
			rotated = true
			break
		}
	}
	if !rotated {
		t.Fatal("opaque padding key did not rotate after DeleteAll")
	}

	// Verify v2 header round-trip, legacy v1 compatibility, and corrupt v2 rejection.
	var key [32]byte
	for i := range key {
		key[i] = byte(i + 1)
	}
	enc := encodeHeaderWithKey(7, 13, key)
	id, seq, gotKey, hasKey, err := decodeHeaderWithKey(enc)
	if err != nil || !hasKey || id != 7 || seq != 13 || gotKey != key || !bytes.Equal(encodeHeaderWithKey(id, seq, gotKey), enc) {
		t.Fatalf("v2 header round-trip failed: id=%d seq=%d hasKey=%v err=%v", id, seq, hasKey, err)
	}
	if _, _, _, _, err := decodeHeaderWithKey(enc[:len(enc)-1]); err == nil {
		t.Fatal("truncated v2 header accepted")
	}
	if _, _, _, _, err := decodeHeaderWithKey(append(bytes.Clone(enc), 0)); err == nil {
		t.Fatal("v2 header with trailing byte accepted")
	}
	v1 := encodeHeader(3, 5)
	id, seq, _, hasKey, err = decodeHeaderWithKey(v1)
	if err != nil || hasKey || id != 3 || seq != 5 {
		t.Fatalf("v1 header compatibility failed: id=%d seq=%d hasKey=%v err=%v", id, seq, hasKey, err)
	}
}
