package woff

// Regression tests for G1 of the 2026-12-24 fuzz-gap static review
// (docs/security-audits/2026-12-24-fuzz-gap-static-review.md): WOFF2
// collections recomputed a table's checksum for every reference, allowed
// repeated table indices within a font, had no aggregate work bound and
// could not be cancelled. WOFF_WRITE_SEEDS=1 writes the matching FuzzDecode
// seeds to testdata/fuzz.

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
)

func writeWorkSeed(t *testing.T, name string, data []byte) {
	t.Helper()
	if os.Getenv("WOFF_WRITE_SEEDS") != "1" {
		return
	}
	dir := filepath.Join("testdata", "fuzz", "FuzzDecode")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := "go test fuzz v1\n[]byte(" + strconv.Quote(string(data)) + ")\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// sharedCollection is a WOFF2 collection of nFonts fonts that all use the
// same plain table of size bytes (zeros: a few bytes in the stream).
func sharedCollection(nFonts, size int) []byte {
	w := newBrotli()
	w.zeros(size)
	var d w2dir
	d.add(5, 0, uint32(size)) // 'name'
	ttc := []byte{0, 1, 0, 0}
	ttc = append255(ttc, uint16(nFonts))
	for i := 0; i < nFonts; i++ {
		ttc = append255(ttc, 1)
		ttc = append(ttc, 0, 1, 0, 0)
		ttc = append255(ttc, 0)
	}
	return woff2File("ttcf", 1, d, ttc, w.finish())
}

// repeatedRefs is a WOFF2 collection whose single font lists table 0 (size
// bytes) refs times; the directory holds refs tables so the count passes
// the nt <= numTables check.
func repeatedRefs(refs, size int) []byte {
	w := newBrotli()
	w.zeros(size)
	w.raw(make([]byte, refs-1))
	var d w2dir
	d.add(5, 0, uint32(size))
	for i := 1; i < refs; i++ {
		d.add(5, 0, 1)
	}
	ttc := []byte{0, 1, 0, 0}
	ttc = append255(ttc, 1)
	ttc = append255(ttc, uint16(refs))
	ttc = append(ttc, 0, 1, 0, 0)
	for i := 0; i < refs; i++ {
		ttc = append255(ttc, 0)
	}
	return woff2File("ttcf", refs, d, ttc, w.finish())
}

// Legitimate sharing: 512 fonts referencing one 4 MiB table checksummed it
// 512 times (2 GiB scanned for a 4 MiB output). Each table is now
// checksummed once and the whole conversion stays proportional to its
// output.
func TestWOFF2SharedTableChecksummedOnce(t *testing.T) {
	const nFonts, size = maxCollectionFonts, 4 << 20
	data := sharedCollection(nFonts, size)
	j := newJob(context.Background())
	out, err := decode(j, data)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d-byte input -> %d bytes: work %d, checksummed %d", len(data), len(out), j.used, j.sumBytes)
	if j.sumBytes > size {
		t.Errorf("checksummed %d bytes for one %d-byte table shared by %d fonts", j.sumBytes, size, nFonts)
	}
	if j.used > 4*int64(len(out)) {
		t.Errorf("work %d for a %d-byte output", j.used, len(out))
	}
	// Every font's directory entry carries the table's checksum.
	want := calcChecksum(out[len(out)-size:])
	for i := 0; i < nFonts; i++ {
		off := binary.BigEndian.Uint32(out[12+4*i:])
		if got := binary.BigEndian.Uint32(out[off+12+4:]); got != want {
			t.Fatalf("font %d: checksum %#x, want %#x", i, got, want)
		}
	}
}

// A font listing one table index many times: R references to a large
// table used to cost R full checksum passes. It is now rejected while the
// directory is parsed, before anything is decompressed.
func TestWOFF2RepeatedTableIndex(t *testing.T) {
	data := repeatedRefs(4096, 8<<20)
	writeWorkSeed(t, "gapfix-g1-repeated-index", repeatedRefs(64, 4096))
	j := newJob(context.Background())
	_, err := decode(j, data)
	if !errors.Is(err, ErrFormat) {
		t.Fatalf("err = %v, want ErrFormat", err)
	}
	if j.used > 1<<16 {
		t.Errorf("work %d before rejecting the directory", j.used)
	}
}

// Two different tables with the same tag in one font, in a collection, a
// single-font WOFF2 and a WOFF 1.0 file.
func TestDuplicateTagsRejected(t *testing.T) {
	// Collection: tables 0 and 1 are both 'name'.
	w := newBrotli()
	w.raw([]byte{1, 2})
	var d w2dir
	d.add(5, 0, 1)
	d.add(5, 0, 1)
	ttc := []byte{0, 1, 0, 0}
	ttc = append255(ttc, 1)
	ttc = append255(ttc, 2)
	ttc = append(ttc, 0, 1, 0, 0)
	ttc = append255(append255(ttc, 0), 1)
	coll := woff2File("ttcf", 2, d, ttc, w.finish())
	writeWorkSeed(t, "gapfix-g1-duplicate-tag", coll)
	if _, err := Decode(coll); !errors.Is(err, ErrFormat) {
		t.Errorf("collection: err = %v, want ErrFormat", err)
	}
	// The same two tables shared by two fonts, one each, are fine.
	ttc = []byte{0, 1, 0, 0}
	ttc = append255(ttc, 2)
	for i := uint16(0); i < 2; i++ {
		ttc = append255(ttc, 1)
		ttc = append(ttc, 0, 1, 0, 0)
		ttc = append255(ttc, i)
	}
	w = newBrotli()
	w.raw([]byte{1, 2})
	if _, err := Decode(woff2File("ttcf", 2, d, ttc, w.finish())); err != nil {
		t.Errorf("one 'name' per font: %v", err)
	}

	// Single-font WOFF2.
	w = newBrotli()
	w.raw([]byte{1, 2})
	if _, err := Decode(woff2File("", 2, d, nil, w.finish())); !errors.Is(err, ErrFormat) {
		t.Errorf("woff2: err = %v, want ErrFormat", err)
	}

	// WOFF 1.0: two uncompressed 4-byte 'name' tables.
	f := make([]byte, 44+40+8)
	copy(f, "wOFF")
	binary.BigEndian.PutUint32(f[4:], 0x00010000)
	binary.BigEndian.PutUint32(f[8:], uint32(len(f)))
	binary.BigEndian.PutUint16(f[12:], 2)
	binary.BigEndian.PutUint32(f[16:], 12+32+8)
	for i := 0; i < 2; i++ {
		e := f[44+20*i:]
		copy(e, "name")
		binary.BigEndian.PutUint32(e[4:], uint32(84+4*i))
		binary.BigEndian.PutUint32(e[8:], 4)
		binary.BigEndian.PutUint32(e[12:], 4)
	}
	if _, err := Decode(f); !errors.Is(err, ErrFormat) {
		t.Errorf("woff1: err = %v, want ErrFormat", err)
	}
	copy(f[64:], "post")
	if _, err := Decode(f); err != nil {
		t.Errorf("woff1 with distinct tags: %v", err)
	}
}

// The aggregate work bound stops a conversion whose output fits
// MaxDecodedSize but whose work does not fit MaxWork.
func TestWorkLimit(t *testing.T) {
	old := MaxWork
	MaxWork = 1 << 20
	t.Cleanup(func() { MaxWork = old })
	if _, err := Decode(sharedCollection(4, 4<<20)); !errors.Is(err, ErrWorkLimit) {
		t.Errorf("err = %v, want ErrWorkLimit", err)
	}
	MaxWork = old
	if _, err := Decode(sharedCollection(4, 4<<20)); err != nil {
		t.Errorf("default MaxWork: %v", err)
	}
}

// countdownCtx is a context whose Err reports Canceled from its n-th call
// on, so a test can cancel a conversion part-way through.
type countdownCtx struct {
	context.Context
	n, calls atomic.Int64
}

func (c *countdownCtx) Err() error {
	if c.calls.Add(1) >= c.n.Load() {
		return context.Canceled
	}
	return nil
}

// A conversion stops with the context's error, both before it starts and
// part-way through (in the Brotli stream, the glyf reconstruction and the
// sfnt writer), so a closed document releases its decode slot promptly.
func TestDecodeContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DecodeContext(ctx, read(t, "goregular.woff2")); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx: err = %v, want context.Canceled", err)
	}
	inputs := map[string][]byte{
		"shared collection": sharedCollection(64, 4<<20),
		"glyf transform":    read(t, "goregular.woff2"),
		"woff1":             read(t, "goregular.woff"),
		"real collection":   read(t, "gocollection.woff2"),
	}
	for name, data := range inputs {
		// Count the polls of a complete conversion, then cancel at every
		// one of them after the first.
		full := &countdownCtx{Context: context.Background()}
		full.n.Store(1 << 62)
		if _, err := DecodeContext(full, data); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		polls := full.calls.Load()
		t.Logf("%s: %d polls", name, polls)
		if polls < 2 {
			t.Errorf("%s: ctx polled %d times; want polls during the conversion", name, polls)
		}
		for k := int64(2); k <= polls; k++ {
			c := &countdownCtx{Context: context.Background()}
			c.n.Store(k)
			j := newJob(c)
			if _, err := decode(j, data); !errors.Is(err, context.Canceled) {
				t.Errorf("%s: cancelled at poll %d: err = %v, want context.Canceled", name, k, err)
			}
		}
	}
}
