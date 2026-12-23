package mse

// Regression tests for security review 3, M2: one append of many tiny
// frames must cost linear time, and the quota must charge the memory a
// frame really retains.

import (
	"encoding/binary"
	"os"
	"runtime"
	"testing"
	"time"

	"browser/media"
	_ "browser/media/all"
)

func sec3Box(typ string, payload ...[]byte) []byte {
	n := 8
	for _, p := range payload {
		n += len(p)
	}
	b := make([]byte, 8, n)
	binary.BigEndian.PutUint32(b, uint32(n))
	copy(b[4:], typ)
	for _, p := range payload {
		b = append(b, p...)
	}
	return b
}

func sec3U32(v ...uint32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint32(b[4*i:], x)
	}
	return b
}

// sec3Segment is a moof+mdat of n samples using the tfhd defaults
// (duration 1, size 1, key), starting at decode time base.
func sec3Segment(track, seq uint32, base uint64, n uint32) []byte {
	mk := func(dataOff uint32) []byte {
		tfhd := sec3Box("tfhd", sec3U32(0x020000|0x08|0x10|0x20, track, 1, 1, 0))
		tfdt := sec3Box("tfdt", sec3U32(0x01000000, uint32(base>>32), uint32(base)))
		trun := sec3Box("trun", sec3U32(0x000001, n, dataOff))
		return sec3Box("moof", sec3Box("mfhd", sec3U32(0, seq)), sec3Box("traf", tfhd, tfdt, trun))
	}
	moof := mk(0)
	moof = mk(uint32(len(moof) + 8))
	return append(moof, sec3Box("mdat", make([]byte, n))...)
}

func sec3NewSB(t *testing.T) (*SourceBuffer, uint32) {
	file, err := os.ReadFile("../container/mp4/testdata/dash_v.mp4")
	if err != nil {
		t.Skip(err)
	}
	off := 0
	for off+8 <= len(file) {
		sz := int(binary.BigEndian.Uint32(file[off:]))
		if string(file[off+4:off+8]) == "moof" || sz < 8 {
			break
		}
		off += sz
	}
	f := media.ContainerForMIME("video/mp4")
	if f == nil {
		t.Fatal("no mp4 container")
	}
	sb := New("video/mp4", []string{"vp9"}, f)
	if err := sb.Append(file[:off]); err != nil {
		t.Fatalf("init: %v", err)
	}
	if len(sb.Tracks()) == 0 {
		t.Fatal("no tracks after init")
	}
	return sb, uint32(sb.Tracks()[0].ID)
}

func TestSec3MSEAppendLinearAndQuotaCharged(t *testing.T) {
	var prev time.Duration
	for _, n := range []uint32{16384, 65536} {
		sb, track := sec3NewSB(t)
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		seg := sec3Segment(track, 1, 0, n)
		if err := sb.PrepareAppend(len(seg)); err != nil {
			t.Fatalf("PrepareAppend: %v", err)
		}
		t0 := time.Now()
		if err := sb.Append(seg); err != nil {
			t.Fatalf("append: %v", err)
		}
		el := time.Since(t0)
		seg = nil
		runtime.GC()
		runtime.ReadMemStats(&m1)
		frames := 0
		for _, tb := range sb.TrackBuffers() {
			frames += len(tb.frames)
		}
		if frames != int(n) {
			t.Fatalf("%d frames stored, want %d", frames, n)
		}
		heap := int64(m1.HeapAlloc) - int64(m0.HeapAlloc)
		t.Logf("%d frames: append %v, charged %d bytes, live heap +%d", n, el, sb.Bytes(), heap)
		if el > 2*time.Second {
			t.Errorf("append of %d one-byte frames took %v", n, el)
		}
		if n == 65536 && prev > 0 && el > 12*prev+100*time.Millisecond {
			t.Errorf("4x the frames took %v vs %v: not linear", el, prev)
		}
		prev = el
		if int64(sb.Bytes()) < heap*3/4 {
			t.Errorf("quota charged %d bytes for %d live heap bytes", sb.Bytes(), heap)
		}
		runtime.KeepAlive(sb)
	}
}

// A single append cannot store frames charged far beyond the quota.
func TestSec3MSEAppendChargeBounded(t *testing.T) {
	sb, track := sec3NewSB(t)
	sb.Quota = 64 << 10
	var segs []byte
	for i := uint32(0); i < 2; i++ {
		segs = append(segs, sec3Segment(track, i+1, uint64(i)*8192, 8192)...)
	}
	if err := sb.PrepareAppend(len(segs)); err != nil {
		t.Fatalf("PrepareAppend(%d) into an empty %d quota: %v", len(segs), sb.Quota, err)
	}
	err := sb.Append(segs)
	if err != ErrQuota {
		t.Errorf("append err %v, want ErrQuota", err)
	}
	if b := sb.Bytes(); b > sb.Quota+len(segs)+(1<<20)+512 {
		t.Errorf("charged %d bytes after one append of %d into a %d quota", b, len(segs), sb.Quota)
	}
}

// Overlapping re-appends still remove the frames they replace.
func TestSec3MSEOverlapRemoval(t *testing.T) {
	sb, track := sec3NewSB(t)
	if err := sb.Append(sec3Segment(track, 1, 0, 4096)); err != nil {
		t.Fatal(err)
	}
	sb.ResetParserState()
	if err := sb.Append(sec3Segment(track, 2, 1000, 1000)); err != nil {
		t.Fatal(err)
	}
	tb := sb.TrackBuffers()[0]
	if got := len(tb.frames); got != 4096 {
		t.Fatalf("%d frames after overwriting 1000 of 4096, want 4096", got)
	}
	for i := 1; i < len(tb.frames); i++ {
		if tb.frames[i].DTS <= tb.frames[i-1].DTS {
			t.Fatalf("frame %d out of order or duplicated (DTS %v after %v)", i, tb.frames[i].DTS, tb.frames[i-1].DTS)
		}
	}
}
