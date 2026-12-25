package ogg

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"browser/media"
)

type secMemSrc []byte

func (m secMemSrc) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m)) {
		return 0, media.ErrInvalid
	}
	n := copy(p, m[off:])
	return n, nil
}
func (m secMemSrc) Size() (int64, bool) { return int64(len(m)), true }

func buildOggPage(serial uint32, seq uint32, flags byte, granule int64, segs [][]byte) []byte {
	var body bytes.Buffer
	var lace []byte
	for _, s := range segs {
		rem := len(s)
		for rem >= 255 {
			lace = append(lace, 255)
			rem -= 255
		}
		lace = append(lace, byte(rem))
		body.Write(s)
	}
	hdr := make([]byte, 27+len(lace))
	copy(hdr[0:4], "OggS")
	hdr[4] = 0
	hdr[5] = flags
	binary.LittleEndian.PutUint64(hdr[6:14], uint64(granule))
	binary.LittleEndian.PutUint32(hdr[14:18], serial)
	binary.LittleEndian.PutUint32(hdr[18:22], seq)
	hdr[26] = byte(len(lace))
	copy(hdr[27:], lace)
	page := append(hdr, body.Bytes()...)
	crc := pageCRC(page)
	binary.LittleEndian.PutUint32(page[22:26], crc)
	return page
}

// TestSecOggQuadraticCRCDoS verifies that repeated false "OggS\x00" capture
// patterns do not trigger quadratic CRC-32 CPU work in nextPage/Duration.
func TestSecOggQuadraticCRCDoS(t *testing.T) {
	// Valid Opus BOS + OpusTags pages so Open() succeeds and runs Duration() tail scan.
	opusHead := make([]byte, 19)
	copy(opusHead, "OpusHead")
	opusHead[8] = 1
	opusHead[9] = 2
	binary.LittleEndian.PutUint32(opusHead[12:], 48000)
	opusTags := append([]byte("OpusTags"), make([]byte, 8)...)

	var buf bytes.Buffer
	buf.Write(buildOggPage(1, 0, flagBOS, 0, [][]byte{opusHead}))
	buf.Write(buildOggPage(1, 1, 0, 0, [][]byte{opusTags}))
	// Append 512 KiB of repeated "OggS\x00" (5-byte period).
	// Without a CRC work budget, Duration() scans 512 KiB and runs ~100,000
	// CRCs of ~7.6 KiB each (~760 MB of byte-by-byte CRC-32 -> seconds of CPU).
	pat := bytes.Repeat([]byte("OggS\x00"), 102400)
	buf.Write(pat)

	start := time.Now()
	_, err := Open(secMemSrc(buf.Bytes()))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Logf("Open(512 KiB false OggS) took %v", elapsed)
	if elapsed > time.Second {
		t.Fatalf("Ogg quadratic CRC DoS: 512 KiB took %v (> 1s)", elapsed)
	}
}

// TestSecOggFLACEmptyHeaderPacketsAmplification verifies that empty 0-byte
// header packets in an Ogg FLAC stream cannot grow st.headers unboundedly.
func TestSecOggFLACEmptyHeaderPacketsAmplification(t *testing.T) {
	// Ogg FLAC BOS packet: 0x7f "FLAC" 1 0 0x0000 "fLaC" <4-byte meta header with last=0> <34-byte STREAMINFO>
	bos := make([]byte, 9+4+4+34)
	bos[0] = 0x7f
	copy(bos[1:5], "FLAC")
	bos[5] = 1
	bos[6] = 0
	// bos[7:9] = 0 (unknown header count -> needHdr = -1)
	copy(bos[9:13], "fLaC")
	bos[13] = 0x00 // STREAMINFO, NOT last metadata block
	bos[16] = 34
	// Valid STREAMINFO sample rate (44100 Hz) & channels (2) & bps (16) at bos[17:]
	// bytes 10..13 of STREAMINFO: 20-bit rate (44100=0x0ac44), 3-bit ch-1 (1), 5-bit bps-1 (15)
	si := bos[17:]
	si[10] = 0x0a
	si[11] = 0xc4
	si[12] = 0x42
	si[13] = 0xf0

	d := &Demuxer{streams: map[uint32]*stream{}}
	st := &stream{serial: 1, first: true}
	d.headerPacket(st, bos)
	// Feed 10,000 empty 0-byte header packets.
	for i := 0; i < 10000; i++ {
		d.headerPacket(st, nil)
	}
	if len(st.headers) > 256 {
		t.Fatalf("Ogg FLAC st.headers grew to %d entries from empty header packets", len(st.headers))
	}
}

// TestSecOggLowSampleRateToTimeOverflow verifies stream.toTime does not
// overflow int64 for low sample rates (e.g. 1 Hz) and large granules.
func TestSecOggLowSampleRateToTimeOverflow(t *testing.T) {
	st := &stream{rate: 1}
	got := st.toTime(1 << 39)
	if got < 0 {
		t.Fatalf("stream.toTime(1<<39) at 1 Hz overflowed int64 to %v", got)
	}
}
