package mp4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"browser/media"
)

func secBox(typ string, body []byte) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint32(8+len(body)))
	b.WriteString(typ)
	b.Write(body)
	return b.Bytes()
}

func secFullBox(typ string, ver byte, flags uint32, body []byte) []byte {
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(ver)<<24|flags)
	return secBox(typ, append(h[:], body...))
}

type secPartialSrc struct{ data []byte }

func (s *secPartialSrc) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(s.data)) {
		return 0, media.ErrNeedMore
	}
	n := copy(p, s.data[off:])
	if n < len(p) {
		return n, media.ErrNeedMore
	}
	return n, nil
}
func (s *secPartialSrc) Size() (int64, bool) { return int64(len(s.data)), false }

func buildMinimalTrack(id uint32, timescale uint32, avccPayload []byte, stszCnt uint32, emptyEdit uint64) []byte {
	// tkhd v0
	tkhd := make([]byte, 80)
	binary.BigEndian.PutUint32(tkhd[8:], id)
	binary.BigEndian.PutUint32(tkhd[72:], 64<<16)
	binary.BigEndian.PutUint32(tkhd[76:], 64<<16)

	var edts []byte
	if emptyEdit > 0 {
		// elst v1: 1 entry, duration=emptyEdit, media_time=-1, rate=1.0
		var elst bytes.Buffer
		binary.Write(&elst, binary.BigEndian, uint32(1))
		binary.Write(&elst, binary.BigEndian, emptyEdit)
		binary.Write(&elst, binary.BigEndian, int64(-1))
		binary.Write(&elst, binary.BigEndian, uint32(1<<16))
		edts = secBox("edts", secFullBox("elst", 1, 0, elst.Bytes()))
	}

	// mdhd v0
	mdhd := make([]byte, 20)
	binary.BigEndian.PutUint32(mdhd[8:], timescale)
	if stszCnt > 0 {
		binary.BigEndian.PutUint32(mdhd[12:], timescale)
	}

	// hdlr: vide
	hdlr := make([]byte, 20)
	copy(hdlr[4:8], "vide")

	// stsd -> avc1 -> avcC
	if avccPayload == nil {
		avccPayload = []byte{1, 0x42, 0x00, 0x1e, 0xff, 0xe0, 0}
	}
	avc1Body := make([]byte, 78)
	binary.BigEndian.PutUint16(avc1Body[24:], 64)
	binary.BigEndian.PutUint16(avc1Body[26:], 64)
	avc1Body = append(avc1Body, secBox("avcC", avccPayload)...)
	var stsdBody bytes.Buffer
	binary.Write(&stsdBody, binary.BigEndian, uint32(1))
	stsdBody.Write(secBox("avc1", avc1Body))

	// stts: 1 entry, count=1, delta=1
	stts := make([]byte, 12)
	binary.BigEndian.PutUint32(stts[0:], 1)
	binary.BigEndian.PutUint32(stts[4:], 1)
	binary.BigEndian.PutUint32(stts[8:], 1)

	// stsc: 1 entry, first_chunk=1, spc=1, sdi=1
	stsc := make([]byte, 16)
	binary.BigEndian.PutUint32(stsc[0:], 1)
	binary.BigEndian.PutUint32(stsc[4:], 1)
	binary.BigEndian.PutUint32(stsc[8:], 1)
	binary.BigEndian.PutUint32(stsc[12:], 1)

	// stsz: constSize=1, sample_count=stszCnt
	stsz := make([]byte, 8)
	binary.BigEndian.PutUint32(stsz[0:], 1)
	binary.BigEndian.PutUint32(stsz[4:], stszCnt)

	// stco: 1 chunk at offset 0
	stco := make([]byte, 8)
	binary.BigEndian.PutUint32(stco[0:], 1)
	binary.BigEndian.PutUint32(stco[4:], 0)

	stbl := secBox("stbl", bytes.Join([][]byte{
		secFullBox("stsd", 0, 0, stsdBody.Bytes()),
		secFullBox("stts", 0, 0, stts),
		secFullBox("stsc", 0, 0, stsc),
		secFullBox("stsz", 0, 0, stsz),
		secFullBox("stco", 0, 0, stco),
	}, nil))
	minf := secBox("minf", stbl)
	mdia := secBox("mdia", bytes.Join([][]byte{
		secFullBox("mdhd", 0, 0, mdhd),
		secFullBox("hdlr", 0, 0, hdlr),
		minf,
	}, nil))
	return secBox("trak", bytes.Join([][]byte{
		secFullBox("tkhd", 0, 3, tkhd),
		edts,
		mdia,
	}, nil))
}

func buildMvhd(timescale, duration uint32) []byte {
	b := make([]byte, 96)
	binary.BigEndian.PutUint32(b[8:], timescale)
	binary.BigEndian.PutUint32(b[12:], duration)
	return secFullBox("mvhd", 0, 0, b)
}

// TestSecMP4BuildTableAmplification verifies buildTable does not allocate a
// huge sampleInfo slice from stsz.sample_count when stsc maps only 1 sample.
func TestSecMP4BuildTableAmplification(t *testing.T) {
	ftyp := secBox("ftyp", []byte("isom\x00\x00\x00\x00isom"))
	var traks bytes.Buffer
	for i := uint32(1); i <= 4; i++ {
		traks.Write(buildMinimalTrack(i, 1000, nil, 1<<20, 0)) // 1M declared, 1 mapped!
	}
	moov := secBox("moov", append(buildMvhd(1000, 1000), traks.Bytes()...))
	data := append(ftyp, moov...)

	d, err := Open(&secPartialSrc{data: data})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(d.tabs) != 4 {
		t.Fatalf("want 4 tables, got %d", len(d.tabs))
	}
	if cap(d.tabs[0]) > 1024 {
		t.Fatalf("buildTable allocated cap=%d (%d MiB) for a track with %d mapped samples",
			cap(d.tabs[0]), cap(d.tabs[0])*32>>20, len(d.tabs[0]))
	}
}

// TestSecMP4EmptyEditOverflow verifies that a large emptyEdit*tr.timescale/mv.timescale
// product (>= 1<<63) does not wrap to negative int64 and corrupt tr.editOffset.
func TestSecMP4EmptyEditOverflow(t *testing.T) {
	ftyp := secBox("ftyp", []byte("isom\x00\x00\x00\x00isom"))
	// emptyEdit = 1<<47, tr.timescale = 1<<16, mv.timescale = 1 -> product = 1<<63!
	trak := buildMinimalTrack(1, 1<<16, nil, 1, 1<<47)
	moov := secBox("moov", append(buildMvhd(1, 1000), trak...))
	data := append(ftyp, moov...)

	mv, err := parseMoov(moov[8:], false)
	if err != nil {
		t.Fatalf("parseMoov: %v", err)
	}
	_ = data
	if mv.tracks[0].editOffset == math.MinInt64 || mv.tracks[0].editOffset > 0 {
		t.Fatalf("emptyEdit overflowed int64: editOffset=%d", mv.tracks[0].editOffset)
	}
}

// TestSecMP4OversizeCodecConfig verifies that MP4 caps Track.Config size
// instead of cloning arbitrarily large avcC boxes up to MaxMoovSize (64 MiB).
func TestSecMP4OversizeCodecConfig(t *testing.T) {
	ftyp := secBox("ftyp", []byte("isom\x00\x00\x00\x00isom"))
	bigAvcc := make([]byte, 2<<20) // 2 MiB avcC
	copy(bigAvcc, []byte{1, 0x42, 0x00, 0x1e, 0xff, 0xe0, 0})
	trak := buildMinimalTrack(1, 1000, bigAvcc, 1, 0)
	moov := secBox("moov", append(buildMvhd(1000, 1000), trak...))
	data := append(ftyp, moov...)

	_, err := Open(newMem(data))
	if !errors.Is(err, media.ErrTooLarge) {
		t.Fatalf("Open with 2 MiB avcC: got err=%v, want ErrTooLarge", err)
	}
}

// TestSecMP4ScanDurationAmplification verifies scanDuration bounds cumulative
// virtual samples across moof boxes instead of expanding 131k samples * 4096 moofs.
func TestSecMP4ScanDurationAmplification(t *testing.T) {
	ftyp := secBox("ftyp", []byte("isom\x00\x00\x00\x00isom"))
	trak := buildMinimalTrack(1, 1000, nil, 0, 0)
	// mvex -> trex (track 1, default_sample_duration=1, default_sample_size=1)
	trex := make([]byte, 20)
	binary.BigEndian.PutUint32(trex[0:], 1)  // track_ID
	binary.BigEndian.PutUint32(trex[4:], 1)  // default_sample_description_index
	binary.BigEndian.PutUint32(trex[8:], 1)  // default_sample_duration
	binary.BigEndian.PutUint32(trex[12:], 1) // default_sample_size
	mvex := secBox("mvex", secFullBox("trex", 0, 0, trex))
	moov := secBox("moov", bytes.Join([][]byte{buildMvhd(1000, 0), trak, mvex}, nil))

	// Build one tiny moof declaring sample_count = 1<<17 (131072) with no per-sample entries.
	mfhd := make([]byte, 4)
	tfhd := make([]byte, 4)
	binary.BigEndian.PutUint32(tfhd[0:], 1)
	trun := make([]byte, 4)
	binary.BigEndian.PutUint32(trun[0:], 1<<17)
	traf := secBox("traf", append(secFullBox("tfhd", 0, 0x020000, tfhd), secFullBox("trun", 0, 0, trun)...))
	moof := secBox("moof", append(secFullBox("mfhd", 0, 0, mfhd), traf...))

	var buf bytes.Buffer
	buf.Write(ftyp)
	buf.Write(moov)
	for i := 0; i < 64; i++ {
		buf.Write(moof)
	}
	d, err := Open(newMem(buf.Bytes()))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Total virtual samples across 64 moofs = 64 * 131072 = 8,388,608 > MaxSamples (4,194,304).
	// scanDuration must stop once its cumulative sample budget is exhausted rather
	// than indexing all 64 moofs.
	if len(d.frags) >= 64 {
		t.Fatalf("scanDuration expanded all %d amplified moofs (8.4M virtual samples from %d bytes)", len(d.frags), buf.Len())
	}
}
