package mp4

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"browser/media"
)

// fragInit is an initialization segment with one AVC track whose trex
// declares the given default sample size.
func fragInit(defSize uint32) []byte {
	be := binary.BigEndian
	var out bytes.Buffer
	out.Write(mkBox("ftyp", []byte("isom\x00\x00\x00\x00isomiso5")))
	mvhd := make([]byte, 16)
	be.PutUint32(mvhd[8:], 1000)
	tkhd := make([]byte, 84)
	be.PutUint32(tkhd[8:], 1)
	mdhd := make([]byte, 20)
	be.PutUint32(mdhd[8:], 1000)
	hdlr := append(make([]byte, 4), "vide\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"...)
	var vhdr [78]byte
	be.PutUint16(vhdr[24:], 16)
	be.PutUint16(vhdr[26:], 16)
	avc1 := mkBox("avc1", append(vhdr[:], mkBox("avcC", []byte{1, 0x4d, 0x40, 0x1e, 0xff})...))
	stsd := append([]byte{0, 0, 0, 1}, avc1...)
	stbl := mkBox("stbl", bytes.Join([][]byte{
		mkFullBox("stsd", 0, 0, stsd), mkFullBox("stts", 0, 0, make([]byte, 4)),
		mkFullBox("stsc", 0, 0, make([]byte, 4)), mkFullBox("stsz", 0, 0, make([]byte, 8)),
		mkFullBox("stco", 0, 0, make([]byte, 4)),
	}, nil))
	mdia := mkBox("mdia", bytes.Join([][]byte{
		mkFullBox("mdhd", 0, 0, mdhd), mkFullBox("hdlr", 0, 0, hdlr), mkBox("minf", stbl),
	}, nil))
	trak := mkBox("trak", append(mkFullBox("tkhd", 0, 1, tkhd), mdia...))
	trex := make([]byte, 20)
	be.PutUint32(trex[0:], 1)
	be.PutUint32(trex[4:], 1)
	be.PutUint32(trex[8:], 100)
	be.PutUint32(trex[12:], defSize)
	out.Write(mkBox("moov", bytes.Join([][]byte{
		mkFullBox("mvhd", 0, 0, mvhd), trak, mkBox("mvex", mkFullBox("trex", 0, 0, trex)),
	}, nil)))
	return out.Bytes()
}

// defaultsFragment is a moof whose trun declares n samples using only
// the trex defaults, followed by an mdat with one payload byte.
func defaultsFragment(n uint32) []byte {
	trun := make([]byte, 8)
	binary.BigEndian.PutUint32(trun, n)
	traf := mkBox("traf", append(
		mkFullBox("tfhd", 0, tfhdDefaultBaseIsMoof, []byte{0, 0, 0, 1}),
		mkFullBox("trun", 0, trunDataOffset, trun)...))
	moof := mkBox("moof", traf)
	i := bytes.Index(moof, []byte("trun"))
	binary.BigEndian.PutUint32(moof[i+12:], uint32(len(moof)+8))
	return append(moof, mkBox("mdat", []byte{0})...)
}

type countSink struct{ inits, samples, bytes int }

func (s *countSink) InitSegment([]media.Track, time.Duration) error { s.inits++; return nil }
func (s *countSink) Samples(x []media.Sample) error {
	s.samples += len(x)
	for _, v := range x {
		s.bytes += len(v.Data)
	}
	return nil
}

// Samples that use only trex defaults with a default size of 0 consume
// no mdat bytes: each ~100-byte fragment yielded 131072 samples, all
// held until the end of the Append (13 MB of media.Sample per fragment:
// a 1 MB appendBuffer would need over 100 GB).
func TestZeroSizeDefaultSamplesBounded(t *testing.T) {
	frag := defaultsFragment(1 << 17)
	stream := fragInit(0)
	for range 64 {
		stream = append(stream, frag...)
	}
	s := &countSink{}
	err := NewSegmentParser().Append(stream, s)
	if s.inits != 1 {
		t.Fatalf("init segment not parsed: %v", err)
	}
	if s.samples > 4*len(stream) {
		t.Fatalf("%d samples from %d bytes (err %v)", s.samples, len(stream), err)
	}
	// Default-only samples that carry data are bounded by the mdat bytes
	// and still parse.
	data := make([]byte, 1000)
	trun := make([]byte, 8)
	binary.BigEndian.PutUint32(trun, 1000)
	traf := mkBox("traf", append(
		mkFullBox("tfhd", 0, tfhdDefaultBaseIsMoof, []byte{0, 0, 0, 1}),
		mkFullBox("trun", 0, trunDataOffset, trun)...))
	moof := mkBox("moof", traf)
	i := bytes.Index(moof, []byte("trun"))
	binary.BigEndian.PutUint32(moof[i+12:], uint32(len(moof)+8))
	ok := append(append(fragInit(1), moof...), mkBox("mdat", data)...)
	s = &countSink{}
	if err := NewSegmentParser().Append(ok, s); err != nil || s.samples != 1000 || s.bytes != 1000 {
		t.Fatalf("1-byte default samples: err %v, %d samples, %d bytes", err, s.samples, s.bytes)
	}
}
