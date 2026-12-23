package webm

import (
	"bytes"
	"compress/zlib"
	"errors"
	"testing"
	"time"

	"browser/media"
)

func zlibBytes(b []byte) []byte {
	var buf bytes.Buffer
	w, _ := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

// zlibEncodingList is the body of a ContentEncodings element with n
// zlib encodings of the given scope (1 frames, 2 CodecPrivate).
func zlibEncodingList(n int, scope uint64) []byte {
	var encs [][]byte
	for i := range n {
		encs = append(encs, M(idContentEncoding, U(idContentEncodingOrder, uint64(i)),
			U(idContentEncodingScope, scope), M(idContentCompression, U(idContentCompAlgo, 0))))
	}
	return cat(encs...)
}

func zlibEncodings(n int, scope uint64) []byte {
	return M(idContentEncodings, zlibEncodingList(n, scope))
}

// A Tracks element of many tiny TrackEntries whose zlib-compressed
// CodecPrivate inflates to 1 MiB each: entries that end up dropped (an
// unmodelled TrackType, duplicate numbers) did not count against
// media.MaxTracks, so every entry was decompressed (minutes of inflate
// from a few MiB of Tracks).
func TestTrackEntryPrivateBombBounded(t *testing.T) {
	private := zlibBytes(zlibBytes(make([]byte, maxZlibPrivate)))
	entry := M(idTrackEntry, U(idTrackNumber, 1), U(idTrackType, 0x99), Str(idCodecID, "V_VP8"),
		M(idCodecPrivate, private), zlibEncodings(2, 2))
	var body []byte
	for range 2000 {
		body = append(body, entry...)
	}
	start := time.Now()
	err := parseTracks(body, &header{})
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("parseTracks took %v for %d bytes", el, len(body))
	}
	if !errors.Is(err, media.ErrTooLarge) {
		t.Fatalf("parseTracks over 2000 entries: err %v, want ErrTooLarge", err)
	}
	// Below the entry cap, the CodecPrivate inflate budget is shared by
	// the whole Tracks element (4 MiB, not 1 MiB per entry).
	start = time.Now()
	if err := parseTracks(body[:250*len(entry)], &header{}); err != nil {
		t.Fatalf("250 dropped entries: %v", err)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("parseTracks of 250 entries took %v", el)
	}
	// A normal file is unaffected.
	ok := cat(videoTrack(1, "V_VP8", 320, 240), opusTrack(2))
	h := &header{}
	if err := parseTracks(ok, h); err != nil || len(h.tracks) != 2 {
		t.Fatalf("normal tracks: err %v, %d tracks", err, len(h.tracks))
	}
}

// Chained zlib CodecPrivate encodings share one output budget.
func TestPrivateZlibChainBudget(t *testing.T) {
	build := func(private []byte) *trackInfo {
		e := &entry{number: 1, typ: 0x11, codecID: "D_WEBVTT/SUBTITLES", private: private}
		parseEncodings(zlibEncodingList(2, 2), e)
		if len(e.encodings) != 2 {
			t.Fatalf("encodings not parsed: %+v", e.encodings)
		}
		return buildKnown(e)
	}
	// the usual shape: a small outer layer, about 1 MiB inside
	if build(zlibBytes(zlibBytes(make([]byte, maxZlibPrivate-64<<10)))) == nil {
		t.Fatal("two-layer zlib CodecPrivate within budget was rejected")
	}
	// two layers of 600 KiB each (stored deflate blocks inside)
	data := make([]byte, 600<<10)
	for i := range data {
		data[i] = byte(i*7 + i>>9)
	}
	var stored bytes.Buffer
	w, _ := zlib.NewWriterLevel(&stored, zlib.NoCompression)
	w.Write(data)
	w.Close()
	if build(zlibBytes(stored.Bytes())) != nil {
		t.Fatal("chained CodecPrivate layers totalling 1.2 MiB were accepted")
	}
}

// A laced block of zlib-compressed text frames is bounded as a whole,
// not only per frame (256 frames of 256 KiB each was 64 MiB per block).
func TestLacedZlibBlockBounded(t *testing.T) {
	frame := zlibBytes(make([]byte, maxZlibFrame))
	n := 64
	// Xiph lacing: count-1, then sizes of all but the last frame
	lace := []byte{byte(n - 1)}
	for range n - 1 {
		sz := len(frame)
		for sz >= 255 {
			lace = append(lace, 255)
			sz -= 255
		}
		lace = append(lace, byte(sz))
	}
	data := lace
	for range n {
		data = append(data, frame...)
	}
	h := &header{tsScale: defaultTSScale}
	ti := &trackInfo{number: 1, scale: 1, encodings: []encoding{{frames: true, zlib: true}}}
	ti.t.ID, ti.t.Kind, ti.t.Codec = 1, media.KindText, media.CodecWebVTT
	h.tracks = []*trackInfo{ti}
	blk := cat(encSize(1), []byte{0, 0, 0x02}, data) // flags: Xiph lacing
	out, err := h.parseBlock(blk, nil, 0, nil)
	total := 0
	for _, s := range out {
		total += len(s.Data)
	}
	if err == nil || total > len(blk)+maxZlibFrame {
		t.Fatalf("laced zlib block: err %v, %d decoded bytes from %d", err, total, len(blk))
	}
	// one compressed frame per block (the real use) still decodes
	one := cat(encSize(1), []byte{0, 0, 0}, frame)
	out, err = h.parseBlock(one, nil, 0, nil)
	if err != nil || len(out) != 1 || len(out[0].Data) != maxZlibFrame {
		t.Fatalf("single zlib frame: err %v, %d samples", err, len(out))
	}
}
