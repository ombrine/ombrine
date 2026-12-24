// Package woff converts WOFF 1.0 and WOFF 2.0 web fonts into plain sfnt
// (TrueType / OpenType / TrueType Collection) bytes. All sizes declared by
// the (untrusted) input are validated before any allocation or
// decompression, and output is capped at MaxDecodedSize.
package woff

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
)

// MaxDecodedSize caps the size of the decoded sfnt in bytes.
var MaxDecodedSize = 64 << 20

// MaxWork caps the work of one conversion, in units of about one byte
// touched (decompressed, rebuilt, copied or checksummed): roughly eight
// passes over a font of MaxDecodedSize. Each table is checksummed once
// however many collection fonts reference it, so a legitimate font of
// any size within MaxDecodedSize stays well under it.
var MaxWork = int64(8) * (64 << 20)

// maxTables bounds the number of tables accepted in a font directory.
const maxTables = 4096

// maxCollectionFonts bounds the fonts of a WOFF2 collection (the value of
// sfnt.MaxCollectionFonts, which rejects larger collections anyway).
const maxCollectionFonts = 512

var (
	// ErrFormat reports malformed input.
	ErrFormat = errors.New("woff: malformed font data")
	// ErrTooLarge reports input whose decoded size exceeds MaxDecodedSize.
	ErrTooLarge = errors.New("woff: decoded font exceeds size limit")
	// ErrWorkLimit reports input whose conversion exceeds MaxWork.
	ErrWorkLimit = errors.New("woff: conversion exceeds work limit")
)

// job carries the cancellation context and the remaining work allowance
// of one conversion. A nil *job never cancels and has no allowance (the
// helpers called directly by tests and fuzzers).
type job struct {
	ctx       context.Context
	left      int64 // remaining work units
	used      int64 // work charged so far
	sumBytes  int64 // bytes checksummed (tests)
	sincePoll int64 // work since ctx was last polled
}

func newJob(ctx context.Context) *job {
	if ctx == nil {
		ctx = context.Background()
	}
	return &job{ctx: ctx, left: MaxWork}
}

// jobPollEvery is how much work may pass between two polls of ctx.
const jobPollEvery = 1 << 16

// charge accounts n units of work about to be (or just) done and returns
// ErrWorkLimit once the allowance is spent, or ctx's error once ctx is
// done (polled every jobPollEvery units).
func (j *job) charge(n int64) error {
	if j == nil {
		return nil
	}
	j.used += n
	j.left -= n
	if j.left < 0 {
		return ErrWorkLimit
	}
	j.sincePoll += n
	if j.sincePoll >= jobPollEvery {
		return j.poll()
	}
	return nil
}

// poll returns ctx's error, if any.
func (j *job) poll() error {
	if j == nil {
		return nil
	}
	j.sincePoll = 0
	return j.ctx.Err()
}

// checkUniqueTags rejects a font directory naming a table tag twice
// (which also covers a collection font listing one table index twice):
// sfnt forbids it, and each repeat would cost a directory entry and,
// before checksums were computed once per table, a full checksum pass.
func checkUniqueTags(tags []uint32) error {
	s := slices.Clone(tags)
	slices.Sort(s)
	for i := 1; i < len(s); i++ {
		if s[i] == s[i-1] {
			return fmt.Errorf("%w: duplicate table", ErrFormat)
		}
	}
	return nil
}

const (
	tagWOFF  = 0x774F4646 // 'wOFF'
	tagWOFF2 = 0x774F4632 // 'wOF2'
	tagTTCF  = 0x74746366 // 'ttcf'
	tagHead  = 0x68656164
	tagGlyf  = 0x676C7966
	tagLoca  = 0x6C6F6361
	tagHmtx  = 0x686D7478
	tagHhea  = 0x68686561
	tagMaxp  = 0x6D617870
)

func be32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }
func be16(b []byte) uint16 { return binary.BigEndian.Uint16(b) }

// IsWOFF reports whether data starts with the WOFF 1.0 signature.
func IsWOFF(data []byte) bool { return len(data) >= 4 && be32(data) == tagWOFF }

// IsWOFF2 reports whether data starts with the WOFF 2.0 signature.
func IsWOFF2(data []byte) bool { return len(data) >= 4 && be32(data) == tagWOFF2 }

func isSFNT(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	switch be32(data) {
	case 0x00010000, 0x4F54544F /* OTTO */, 0x74727565 /* true */, tagTTCF:
		return true
	}
	return false
}

// Decode converts WOFF 1.0 or WOFF 2.0 data into sfnt bytes suitable for
// browser/gfx/text/sfnt. Plain sfnt input is returned unchanged.
func Decode(data []byte) ([]byte, error) {
	return DecodeContext(context.Background(), data)
}

// DecodeContext is Decode bounded by MaxWork that stops with ctx's error
// once ctx is done, so the owner of a closed document does not keep a
// decode worker (and its slot) busy.
func DecodeContext(ctx context.Context, data []byte) ([]byte, error) {
	return decode(newJob(ctx), data)
}

func decode(j *job, data []byte) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("%w (internal: %v)", ErrFormat, r)
		}
	}()
	if err := j.poll(); err != nil {
		return nil, err
	}
	switch {
	case IsWOFF(data):
		return decodeWOFF1(j, data)
	case IsWOFF2(data):
		return decodeWOFF2(j, data)
	case isSFNT(data):
		return data, nil
	}
	return nil, fmt.Errorf("%w: unknown signature", ErrFormat)
}

// ---------------------------------------------------------------------------
// WOFF 1.0

func decodeWOFF1(j *job, data []byte) ([]byte, error) {
	if len(data) < 44 {
		return nil, ErrFormat
	}
	flavor := be32(data[4:])
	if int64(be32(data[8:])) != int64(len(data)) {
		return nil, fmt.Errorf("%w: length field mismatch", ErrFormat)
	}
	numTables := int(be16(data[12:]))
	totalSfnt := int64(be32(data[16:]))
	if numTables == 0 || numTables > maxTables {
		return nil, fmt.Errorf("%w: bad table count", ErrFormat)
	}
	if totalSfnt > int64(MaxDecodedSize) {
		return nil, ErrTooLarge
	}
	if 44+20*numTables > len(data) {
		return nil, ErrFormat
	}
	// Validate every entry before decompressing anything.
	var total int64
	type entry struct {
		tag, off, comp, orig uint32
	}
	ents := make([]entry, numTables)
	tags := make([]uint32, numTables)
	for i := range ents {
		e := data[44+20*i:]
		ents[i] = entry{be32(e), be32(e[4:]), be32(e[8:]), be32(e[12:])}
		en := ents[i]
		tags[i] = en.tag
		if int64(en.off)+int64(en.comp) > int64(len(data)) || en.comp > en.orig {
			return nil, fmt.Errorf("%w: bad table entry", ErrFormat)
		}
		total += int64(en.orig) + 3
		if total > int64(MaxDecodedSize) {
			return nil, ErrTooLarge
		}
	}
	if err := checkUniqueTags(tags); err != nil {
		return nil, err
	}
	tables := make([]table, 0, numTables)
	for _, en := range ents {
		src := data[en.off : en.off+en.comp]
		var tb []byte
		if en.comp == en.orig {
			tb = src
		} else {
			var err error
			if tb, err = inflateTableJob(j, src, int(en.orig)); err != nil {
				return nil, err
			}
		}
		tables = append(tables, table{tag: en.tag, data: tb})
	}
	return buildFonts(j, []fontDef{{flavor: flavor, tables: seq(len(tables))}}, tables, false)
}

// inflateChunk is the most inflateTableJob decompresses between two
// charges (and polls) of its job.
const inflateChunk = 1 << 20

// maxDeflateRatio is the largest expansion deflate can encode (a 258-byte
// match in 2 bits).
const maxDeflateRatio = 1032

// inflateTable decompresses one zlib-compressed WOFF 1.0 table that must
// inflate to exactly orig bytes. The output buffer grows with the data
// actually decompressed instead of being allocated from the declared size,
// so a tiny corrupt stream cannot force a large allocation, and the
// Adler-32 trailer is verified.
func inflateTable(src []byte, orig int) ([]byte, error) {
	return inflateTableJob(nil, src, orig)
}

// inflateTableJob is inflateTable charging j for every chunk inflated.
func inflateTableJob(j *job, src []byte, orig int) ([]byte, error) {
	if int64(orig) > maxDeflateRatio*int64(len(src)) {
		return nil, fmt.Errorf("%w: table larger than its compressed data allows", ErrFormat)
	}
	zr, err := zlib.NewReader(bytes.NewReader(src))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	buf := make([]byte, 0, min(orig, 4*len(src)+4096))
	for len(buf) < orig {
		if len(buf) == cap(buf) {
			buf = slices.Grow(buf, min(cap(buf), orig-len(buf)))
		}
		n, err := io.ReadFull(zr, buf[len(buf):min(cap(buf), orig, len(buf)+inflateChunk)])
		buf = buf[:len(buf)+n]
		if err != nil {
			return nil, fmt.Errorf("%w: zlib: %v", ErrFormat, err)
		}
		if err := j.charge(int64(n)); err != nil {
			return nil, err
		}
	}
	// The stream must end exactly at orig; reading to EOF also makes the
	// zlib reader verify the Adler-32 trailer.
	var one [1]byte
	if n, err := io.ReadFull(zr, one[:]); n != 0 {
		return nil, fmt.Errorf("%w: table larger than declared", ErrFormat)
	} else if err != io.EOF {
		return nil, fmt.Errorf("%w: zlib: %v", ErrFormat, err)
	}
	return buf, nil
}

func seq(n int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = i
	}
	return s
}

// ---------------------------------------------------------------------------
// sfnt writer

type table struct {
	tag  uint32
	data []byte
}

type fontDef struct {
	flavor uint32
	tables []int // indices into the shared table list
}

func calcChecksum(b []byte) uint32 {
	var sum uint32
	n := len(b) &^ 3
	for i := 0; i < n; i += 4 {
		sum += be32(b[i:])
	}
	if r := len(b) - n; r > 0 {
		var t [4]byte
		copy(t[:], b[n:])
		sum += be32(t[:])
	}
	return sum
}

// buildFonts writes a single sfnt (collection=false, exactly one font) or a
// TrueType Collection. Every table is copied and checksummed once, however
// many fonts reference it; the fonts' directories reuse the checksums.
func buildFonts(j *job, fonts []fontDef, tables []table, collection bool) ([]byte, error) {
	if err := j.poll(); err != nil {
		return nil, err
	}
	// Zero head.checkSumAdjustment so table checksums are canonical.
	for i := range tables {
		if tables[i].tag == tagHead && len(tables[i].data) >= 12 {
			d := append([]byte(nil), tables[i].data...)
			binary.BigEndian.PutUint32(d[8:], 0)
			tables[i].data = d
		}
	}
	// Each font names each tag at most once (decodeWOFF1/2 check it
	// before any decompression); re-check here so no caller can make
	// the directory loop below repeat a table.
	for _, f := range fonts {
		tags := make([]uint32, len(f.tables))
		for k, ti := range f.tables {
			tags[k] = tables[ti].tag
		}
		if err := checkUniqueTags(tags); err != nil {
			return nil, err
		}
	}
	hdr := 0
	if collection {
		hdr = 12 + 4*len(fonts)
	}
	dirOff := make([]int, len(fonts))
	for i, f := range fonts {
		dirOff[i] = hdr
		hdr += 12 + 16*len(f.tables)
	}
	size := int64(hdr)
	offs := make([]int, len(tables))
	for i, t := range tables {
		size = (size + 3) &^ 3
		offs[i] = int(size)
		size += int64(len(t.data))
		if size > int64(MaxDecodedSize) {
			return nil, ErrTooLarge
		}
	}
	size = (size + 3) &^ 3
	out := make([]byte, size)
	if collection {
		binary.BigEndian.PutUint32(out[0:], tagTTCF)
		binary.BigEndian.PutUint32(out[4:], 0x00010000)
		binary.BigEndian.PutUint32(out[8:], uint32(len(fonts)))
		for i := range fonts {
			binary.BigEndian.PutUint32(out[12+4*i:], uint32(dirOff[i]))
		}
	}
	sums := make([]uint32, len(tables))
	for i, t := range tables {
		if err := j.charge(2 * int64(len(t.data))); err != nil {
			return nil, err
		}
		copy(out[offs[i]:], t.data)
		sums[i] = calcChecksum(t.data)
		if j != nil {
			j.sumBytes += int64(len(t.data))
		}
	}
	for fi, f := range fonts {
		if err := j.charge(16 * int64(len(f.tables)+1)); err != nil {
			return nil, err
		}
		idx := append([]int(nil), f.tables...)
		sort.SliceStable(idx, func(a, b int) bool { return tables[idx[a]].tag < tables[idx[b]].tag })
		d := out[dirOff[fi]:]
		n := len(idx)
		es, sr := 0, 1
		for sr*2 <= n {
			sr *= 2
			es++
		}
		binary.BigEndian.PutUint32(d[0:], f.flavor)
		binary.BigEndian.PutUint16(d[4:], uint16(n))
		binary.BigEndian.PutUint16(d[6:], uint16(sr*16))
		binary.BigEndian.PutUint16(d[8:], uint16(es))
		binary.BigEndian.PutUint16(d[10:], uint16(n*16-sr*16))
		for k, ti := range idx {
			r := d[12+16*k:]
			t := tables[ti]
			binary.BigEndian.PutUint32(r[0:], t.tag)
			binary.BigEndian.PutUint32(r[4:], sums[ti])
			binary.BigEndian.PutUint32(r[8:], uint32(offs[ti]))
			binary.BigEndian.PutUint32(r[12:], uint32(len(t.data)))
		}
	}
	if !collection {
		for i, t := range tables {
			if t.tag == tagHead && len(t.data) >= 12 {
				if err := j.charge(int64(len(out))); err != nil {
					return nil, err
				}
				if j != nil {
					j.sumBytes += int64(len(out))
				}
				adj := 0xB1B0AFBA - calcChecksum(out)
				binary.BigEndian.PutUint32(out[offs[i]+8:], adj)
			}
		}
	}
	return out, nil
}
