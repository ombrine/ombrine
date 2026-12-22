package vp8l

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

// vp8lChunks extracts "VP8L" payloads (also inside ANMF) from a WebP file.
func vp8lChunks(b []byte) [][]byte {
	var out [][]byte
	var walk func(b []byte)
	walk = func(b []byte) {
		for len(b) >= 8 {
			id := string(b[:4])
			sz := int(binary.LittleEndian.Uint32(b[4:8]))
			if sz > len(b)-8 {
				return
			}
			p := b[8 : 8+sz]
			switch id {
			case "VP8L":
				out = append(out, p)
			case "ANMF":
				if len(p) > 16 {
					walk(p[16:])
				}
			}
			b = b[8+sz+sz&1:]
		}
	}
	if len(b) > 12 {
		walk(b[12:])
	}
	return out
}

func corpus(t testing.TB) [][]byte {
	files, _ := filepath.Glob("../../../testdata/webp/*.webp")
	var out [][]byte
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err == nil {
			out = append(out, vp8lChunks(b)...)
		}
	}
	if len(out) == 0 {
		t.Skip("no corpus")
	}
	return out
}

func TestCoverage(t *testing.T) {
	st := &stats{}
	for _, c := range corpus(t) {
		w, h, _, err := DecodeHeader(c)
		if err != nil {
			t.Fatal(err)
		}
		d := newDecoder(c[5:], w, h)
		d.st = st
		if _, _, err := d.decodeMain(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%+v", *st)
	for i, n := range st.transforms {
		if n == 0 {
			t.Errorf("transform %d not covered", i)
		}
	}
	for b := 0; b <= 3; b++ {
		if st.bundleBits[b] == 0 {
			t.Errorf("pixel bundling with %d bits not covered", b)
		}
	}
	if st.cache == 0 || st.metaGroups == 0 || st.simpleCodes == 0 || st.shortDist == 0 || st.longDist == 0 {
		t.Errorf("feature not covered: %+v", *st)
	}
	for m := 0; m < 14; m++ {
		if st.predModes[m] == 0 {
			t.Errorf("predictor mode %d not covered", m)
		}
	}
}

func TestHuffmanValidation(t *testing.T) {
	// Over-subscribed: three codes of length 1.
	if _, err := buildTree([]uint8{1, 1, 1}, nil); err == nil {
		t.Error("over-subscribed tree accepted")
	}
	// Incomplete: a single length-2 code plus one length-1 code.
	if _, err := buildTree([]uint8{1, 2, 0}, nil); err == nil {
		t.Error("incomplete tree accepted")
	}
	// Single symbol: zero-length code.
	tr, err := buildTree([]uint8{0, 0, 5, 0}, nil)
	if err != nil || len(tr.t) != 1 || tr.t[0].val != 2 {
		t.Errorf("single-symbol tree: %v %+v", err, tr)
	}
	if _, err := buildTree([]uint8{0, 0}, nil); err == nil {
		t.Error("empty tree accepted")
	}
	// Long codes exercise second-level tables: lengths 1,2,...,14,15,15.
	lens := make([]uint8, 16)
	for i := 0; i < 15; i++ {
		lens[i] = uint8(i + 1)
	}
	lens[15] = 15
	tr, err = buildTree(lens, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Encode each symbol's canonical code LSB-first and decode it back.
	code := 0
	for s := 0; s < 16; s++ {
		l := int(lens[s])
		if s > 0 && lens[s] != lens[s-1] {
			code <<= 1
		}
		rev := reverse(code, l)
		var buf [8]byte
		for i := 0; i < l; i++ {
			if rev>>uint(i)&1 == 1 {
				buf[i/8] |= 1 << uint(i%8)
			}
		}
		br := bitReader{data: buf[:]}
		if got := br.readSym(&tr); got != s {
			t.Errorf("symbol %d decoded as %d", s, got)
		}
		code++
	}
	budget := 10
	if _, err := buildTree(lens, &budget); !errors.Is(err, common.ErrLimit) {
		t.Errorf("budget not enforced: %v", err)
	}
}

func TestTruncatedStreams(t *testing.T) {
	l := common.DefaultLimits()
	for _, c := range corpus(t) {
		for n := 0; n < len(c); n += len(c)/29 + 1 {
			m, err := Decode(c[:n], l)
			if err == nil {
				t.Errorf("truncated stream (%d/%d) decoded without error", n, len(c))
			}
			if m != nil && !errors.Is(err, common.ErrTruncated) {
				t.Errorf("partial image with error %v", err)
			}
		}
	}
}

func FuzzVP8L(f *testing.F) {
	for _, c := range corpus(f) {
		if len(c) < 4096 {
			f.Add(c)
		}
	}
	l := common.Limits{MaxPixels: 1 << 22, MaxWidth: 4096, MaxHeight: 4096}.Normalize()
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			m, err := Decode(data, l)
			if m != nil {
				w, h, _, _ := DecodeHeader(data)
				if m.Bounds().Dx() != w || m.Bounds().Dy() != h {
					t.Fatalf("bounds %v vs header %dx%d", m.Bounds(), w, h)
				}
			}
			if m == nil && err == nil {
				t.Fatal("nil image without error")
			}
			if len(data) > 5 {
				DecodeAlpha(data[5:], 37, 11, l)
			}
		}, data)
	})
}
