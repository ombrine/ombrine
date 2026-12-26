package flac

import (
	"bytes"
	"io"
	"testing"
	"time"

	"browser/media"
	flacdec "browser/media/codec/audio/flac"
)

func TestRawFLACStream(t *testing.T) {
	full := testdata(t, "flac16_ms.flac")
	ref, err := Open(newSrc(full))
	if err != nil {
		t.Fatal(err)
	}
	raw := full[ref.firstFrame:]
	if len(raw) < 4 || raw[0] != 0xFF || raw[1]&0xFE != 0xF8 {
		t.Fatalf("unexpected raw frame prefix %x", raw[:min(4, len(raw))])
	}
	// Sniff remains strict (requires "fLaC") so raw frames are not mis-sniffed.
	if Sniff(raw) {
		t.Errorf("Sniff(raw) = true, want false")
	}

	d, err := Open(newSrc(raw))
	if err != nil {
		t.Fatalf("Open(raw FLAC): %v", err)
	}
	tr := d.Tracks()[0]
	if tr.Codec != media.CodecFLAC || tr.SampleRate != 44100 || tr.Channels != 2 || tr.BitsPerSample != 16 || len(tr.Config) != 34 {
		t.Fatalf("raw track = %+v", tr)
	}
	smp := readAll(t, d)
	checkSamples(t, smp, raw)

	// Duration is estimated from the last frame header.
	wantDur := time.Duration(5000) * time.Second / 44100
	if got := d.Duration(); got != wantDur {
		t.Errorf("raw Duration() = %v, want %v", got, wantDur)
	}

	// Seeking works on raw streams too.
	for _, s := range smp {
		if err := d.Seek(s.PTS + s.Duration/2); err != nil {
			t.Fatalf("Seek(%v): %v", s.PTS, err)
		}
		got, err := d.ReadSample()
		if err != nil {
			t.Fatalf("ReadSample after Seek: %v", err)
		}
		if got.PTS != s.PTS {
			t.Errorf("Seek(%v) landed at %v, want %v", s.PTS, got.PTS, s.PTS)
		}
	}

	// Raw FLAC behind an ID3v2 tag also opens.
	withID3 := append(id3(100), raw...)
	d2, err := Open(newSrc(withID3))
	if err != nil {
		t.Fatalf("Open(ID3 + raw FLAC): %v", err)
	}
	checkSamples(t, readAll(t, d2), withID3)

	// Progressive download returns ErrNeedMore until the first frame arrives.
	psrc := &memSource{data: raw, avail: 20}
	var pd *Demuxer
	needMore := 0
	for {
		pd, err = Open(psrc)
		if err != media.ErrNeedMore {
			break
		}
		needMore++
		psrc.avail = min(len(raw), psrc.avail+200)
	}
	if err != nil {
		t.Fatalf("progressive Open(raw): %v", err)
	}
	if needMore == 0 {
		t.Errorf("progressive Open(raw) never returned ErrNeedMore")
	}
	psrc.avail = len(raw)
	checkSamples(t, readAll(t, pd), raw)
}

func TestRawFLACRejectsCorruptFirstFrame(t *testing.T) {
	full := testdata(t, "flac16_ms.flac")
	ref, err := Open(newSrc(full))
	if err != nil {
		t.Fatal(err)
	}
	raw := append([]byte(nil), full[ref.firstFrame:]...)
	// Corrupt a byte in the middle of the first frame so CRC-16 fails.
	f0, err := ref.ReadSample()
	if err != nil {
		t.Fatal(err)
	}
	corrupt := append([]byte(nil), f0.Data...)
	corrupt[len(corrupt)/2] ^= 0xFF
	if _, err := Open(newSrc(corrupt)); err == nil {
		t.Errorf("Open accepted raw frame with bad CRC-16")
	}
	// Truncated raw frame header alone must be rejected on a complete source.
	if _, err := Open(newSrc(raw[:16])); err == nil {
		t.Errorf("Open accepted truncated raw frame")
	}
	// Frame header whose sample rate is 0 ("get from STREAMINFO") cannot open raw.
	noRate := append([]byte(nil), f0.Data...)
	noRate[2] &^= 0x0F // sample rate code 0 = from STREAMINFO
	h, err := flacdec.ParseFrameHeader(noRate)
	if err == nil {
		noRate[h.Size-1] = flacdec.CRC8(noRate[:h.Size-1])
		crc := flacdec.CRC16(noRate[:len(noRate)-2])
		noRate[len(noRate)-2], noRate[len(noRate)-1] = byte(crc>>8), byte(crc)
		if _, err := Open(newSrc(noRate)); err == nil {
			t.Errorf("Open accepted raw frame with sample rate 0")
		}
	}
	// Non-FLAC data starting with random bytes still fails.
	if _, err := Open(newSrc(bytes.Repeat([]byte{0x12}, 1024))); err == nil || err == io.EOF {
		t.Errorf("Open random bytes = %v, want invalid error", err)
	}
}
