package imagecodec_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	stdpng "image/png"
	"runtime"
	"testing"

	"browser/imagecodec"
)

func encodeFlatPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	if err := stdpng.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeICO(entries ...struct {
	w, h    byte
	payload []byte
	size    uint32 // 0 = len(payload)
}) []byte {
	hdrSize := 6 + 16*len(entries)
	var out bytes.Buffer
	out.Write([]byte{0, 0, 1, 0})
	binary.Write(&out, binary.LittleEndian, uint16(len(entries)))
	off := uint32(hdrSize)
	for _, e := range entries {
		sz := e.size
		if sz == 0 {
			sz = uint32(len(e.payload))
		}
		out.Write([]byte{e.w, e.h, 0, 0})
		binary.Write(&out, binary.LittleEndian, uint16(1))
		binary.Write(&out, binary.LittleEndian, uint16(32))
		binary.Write(&out, binary.LittleEndian, sz)
		binary.Write(&out, binary.LittleEndian, off)
		off += uint32(len(e.payload))
	}
	for _, e := range entries {
		out.Write(e.payload)
	}
	return out.Bytes()
}

// TestSecICOConfigFallbackBudgetBypass verifies that ICO DecodeInfo does not
// report tiny dimensions/working memory from an undecodable preferred entry
// while DecodeBytes falls back to a much larger entry.
func TestSecICOConfigFallbackBudgetBypass(t *testing.T) {
	// Entry 0: 1x1 PNG header-only (IHDR + IEND, no IDAT) with directory claiming 256x256.
	// DecodeConfig sees IHDR (1x1) and succeeds; Decode fails (no IDAT) and falls back to Entry 1.
	tinyPNG := encodeFlatPNG(t, 1, 1)
	// Strip IDAT chunk from tinyPNG (keep signature + IHDR + IEND).
	noIDAT := append([]byte(nil), tinyPNG[:8+4+4+13+4]...)
	noIDAT = append(noIDAT, tinyPNG[len(tinyPNG)-12:]...)

	bigPNG := encodeFlatPNG(t, 2048, 2048)

	ico := makeICO(
		struct {
			w, h    byte
			payload []byte
			size    uint32
		}{w: 0, h: 0, payload: noIDAT}, // 0 == 256 in ICO directory, sorted first
		struct {
			w, h    byte
			payload []byte
			size    uint32
		}{w: 1, h: 1, payload: bigPNG},
	)

	info, err := imagecodec.DecodeInfo(ico, imagecodec.Options{})
	if err != nil {
		t.Fatalf("DecodeInfo failed unexpectedly: %v", err)
	}
	m, _, derr := imagecodec.DecodeBytes(ico, imagecodec.Options{})
	if derr == nil && m != nil {
		b := m.Bounds()
		actualPixels := int64(b.Dx()) * int64(b.Dy())
		reportedPixels := int64(info.Width) * int64(info.Height)
		if actualPixels > reportedPixels {
			t.Fatalf("ICO DecodeInfo reported %dx%d (WorkingBytes=%d) but DecodeBytes decoded %dx%d",
				info.Width, info.Height, info.WorkingBytes, b.Dx(), b.Dy())
		}
	}
}

func makeRIFFWebP(chunks ...struct {
	tag  string
	body []byte
}) []byte {
	var body bytes.Buffer
	body.WriteString("WEBP")
	for _, c := range chunks {
		body.WriteString(c.tag)
		binary.Write(&body, binary.LittleEndian, uint32(len(c.body)))
		body.Write(c.body)
		if len(c.body)&1 != 0 {
			body.WriteByte(0)
		}
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

type lsBitWriter struct {
	buf   []byte
	acc   uint64
	nbits uint
}

func (w *lsBitWriter) write(v uint32, n uint) {
	w.acc |= uint64(v&((1<<n)-1)) << w.nbits
	w.nbits += n
	for w.nbits >= 8 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc >>= 8
		w.nbits -= 8
	}
}

func (w *lsBitWriter) bytes() []byte {
	if w.nbits > 0 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc, w.nbits = 0, 0
	}
	return w.buf
}

// buildSimpleVP8L builds a valid lossless VP8L bitstream of size w x h filled with solid pixels.
func buildSimpleVP8L(w, h int) []byte {
	var bw lsBitWriter
	bw.write(0x2f, 8) // signature
	bw.write(uint32(w-1), 14)
	bw.write(uint32(h-1), 14)
	bw.write(0, 1) // alpha
	bw.write(0, 3) // version
	bw.write(0, 1) // no transforms
	bw.write(0, 1) // no color cache
	bw.write(0, 1) // no meta prefix codes
	// 5 simple 1-symbol codes (symbol 0): 1 (simple), 0 (nsym=1), 0 (first8=0), 0 (sym=0)
	for i := 0; i < 5; i++ {
		bw.write(1, 1)
		bw.write(0, 1)
		bw.write(0, 1)
		bw.write(0, 1)
	}
	return bw.bytes()
}

// TestSecWebPVP8XDimensionMismatchNoAlloc verifies that VP8X stills reject a
// mismatched embedded VP8L bitstream header before allocating the pixel buffer.
func TestSecWebPVP8XDimensionMismatchNoAlloc(t *testing.T) {
	// VP8X declares 1x1 canvas, embedded VP8L declares 4096x2048 (8 Mpx = 32 MiB).
	vp8x := make([]byte, 10)
	// flags=0, width-1=0, height-1=0
	vp8l := buildSimpleVP8L(4096, 2048)
	webp := makeRIFFWebP(
		struct {
			tag  string
			body []byte
		}{"VP8X", vp8x},
		struct {
			tag  string
			body []byte
		}{"VP8L", vp8l},
	)

	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, _, err := imagecodec.DecodeBytes(webp, imagecodec.Options{})
	runtime.ReadMemStats(&m1)
	if !errors.Is(err, imagecodec.ErrFormat) {
		t.Fatalf("expected ErrFormat for VP8X/VP8L dimension mismatch, got %v", err)
	}
	alloc := m1.TotalAlloc - m0.TotalAlloc
	if alloc > 4<<20 {
		t.Fatalf("VP8X dimension mismatch allocated %d bytes before rejecting", alloc)
	}
}

// buildVP8LUnreferencedGroups builds a 1x1 VP8L with numGroups-1 unreferenced
// meta-Huffman groups where each group's green tree has 15-bit codes hitting
// all 8-bit root buckets.
func buildVP8LUnreferencedGroups(numGroups int) []byte {
	var bw lsBitWriter
	bw.write(0x2f, 8) // signature
	bw.write(0, 14)   // w = 1
	bw.write(0, 14)   // h = 1
	bw.write(0, 1)    // alpha
	bw.write(0, 3)    // version
	bw.write(0, 1)    // no transforms
	bw.write(1, 1)    // use color cache
	bw.write(11, 4)   // cacheBits = 11 (green alphabet = 2328)
	bw.write(1, 1)    // use meta prefix codes
	bw.write(0, 3)    // metaBits = 2 -> 1x1 meta image

	// Meta image (1x1, level0=false): no color cache
	bw.write(0, 1)
	// Pixel value encodes group ID g = numGroups-1 in R (high byte) and G (low byte):
	// v = a<<24 | r<<16 | g<<8 | b, and group = (v >> 8) & 0xffff = r<<8 | g.
	gID := numGroups - 1
	gLo := uint32(gID & 0xff)
	gHi := uint32((gID >> 8) & 0xff)
	writeSimple1 := func(sym uint32) {
		bw.write(1, 1) // simple
		bw.write(0, 1) // nsym = 1
		bw.write(1, 1) // 8-bit
		bw.write(sym, 8)
	}
	writeSimple1(gLo) // green
	writeSimple1(gHi) // red
	writeSimple1(0)   // blue
	writeSimple1(255) // alpha
	writeSimple1(0)   // dist

	// Write a normal Huffman tree with 15 symbols of length 4 + 2048 symbols
	// of length 15 using max_symbol so Kraft sum = 15/16 + 2048/32768 = 1.
	writeDeep15TreeExact := func() {
		bw.write(0, 1)  // normal code
		bw.write(15, 4) // n = 19
		clLen := [19]uint32{}
		clLen[4] = 2
		clLen[15] = 2
		clLen[16] = 1
		order := [19]int{17, 18, 0, 1, 2, 3, 4, 5, 16, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
		for _, idx := range order {
			bw.write(clLen[idx], 3)
		}
		bw.write(1, 1)    // use max_symbol
		bw.write(4, 3)    // nbits = 2 + 2*4 = 10
		bw.write(345, 10) // max_symbol = 2 + 345 = 347 commands
		bw.write(1, 2)    // sym 4 (1)
		bw.write(0, 1)
		bw.write(3, 2) // +6 = 7
		bw.write(0, 1)
		bw.write(1, 2) // +4 = 11
		bw.write(0, 1)
		bw.write(1, 2) // +4 = 15
		bw.write(3, 2) // sym 15 (1)
		for i := 0; i < 340; i++ {
			bw.write(0, 1)
			bw.write(3, 2) // +6
		}
		bw.write(0, 1)
		bw.write(1, 2) // +4
		bw.write(0, 1)
		bw.write(0, 2) // +3 -> total 2048 of len 15
	}

	for gi := 0; gi < numGroups; gi++ {
		if gi < numGroups-1 {
			writeDeep15TreeExact() // green (unreferenced!)
			for j := 1; j < 5; j++ {
				writeSimple1(0)
			}
		} else {
			for j := 0; j < 5; j++ {
				writeSimple1(0)
			}
		}
	}
	return bw.bytes()
}

// TestSecVP8LUnreferencedHuffmanBudget verifies that unreferenced VP8L
// meta-Huffman groups do not bypass the budget or allocate full lookup tables.
func TestSecVP8LUnreferencedHuffmanBudget(t *testing.T) {
	vp8l := buildVP8LUnreferencedGroups(1001) // 1000 unreferenced 15-bit groups
	webp := makeRIFFWebP(struct {
		tag  string
		body []byte
	}{"VP8L", vp8l})

	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, _, err := imagecodec.DecodeBytes(webp, imagecodec.Options{})
	runtime.ReadMemStats(&m1)
	if err != nil {
		t.Logf("VP8L decode err: %v", err)
	}
	alloc := m1.TotalAlloc - m0.TotalAlloc
	t.Logf("VP8L input=%d bytes, allocated=%d bytes", len(webp), alloc)
	if alloc > 2<<20 {
		t.Fatalf("1x1 VP8L with 1000 unreferenced Huffman groups allocated %d bytes (> 2 MiB)", alloc)
	}
}

// TestSecDecodeAllMaxTotalFramePixelsBeforeDecode verifies that DecodeAllBytes
// enforces MaxTotalFramePixels before decoding/allocating a large still image.
func TestSecDecodeAllMaxTotalFramePixelsBeforeDecode(t *testing.T) {
	bigPNG := encodeFlatPNG(t, 2048, 2048) // 4 Mpx -> 16 MiB RGBA
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, _, err := imagecodec.DecodeAllBytes(bigPNG, imagecodec.Options{
		Limits: imagecodec.Limits{
			MaxPixels:           16 << 20,
			MaxTotalFramePixels: 1024,
		},
	})
	runtime.ReadMemStats(&m1)
	if !errors.Is(err, imagecodec.ErrLimit) {
		t.Fatalf("expected ErrLimit, got %v", err)
	}
	alloc := m1.TotalAlloc - m0.TotalAlloc
	if alloc > 2<<20 {
		t.Fatalf("DecodeAllBytes allocated %d bytes before enforcing MaxTotalFramePixels", alloc)
	}
}

// TestSecDecodeInfoMaxInputBytes verifies DecodeInfo enforces Limits.MaxInputBytes
// and DecodeConfigOptions returns ErrLimit when a stream exceeds MaxInputBytes.
func TestSecDecodeInfoMaxInputBytes(t *testing.T) {
	pngData := encodeFlatPNG(t, 16, 16)
	_, err := imagecodec.DecodeInfo(pngData, imagecodec.Options{
		Limits: imagecodec.Limits{MaxInputBytes: 32},
	})
	if !errors.Is(err, imagecodec.ErrLimit) {
		t.Fatalf("DecodeInfo with MaxInputBytes=32: got %v, want ErrLimit", err)
	}

	// Build a JPEG with an APP0 segment larger than MaxInputBytes before SOF.
	var jpeg bytes.Buffer
	jpeg.Write([]byte{0xff, 0xd8, 0xff, 0xe0})
	binary.Write(&jpeg, binary.BigEndian, uint16(8000))
	jpeg.Write(make([]byte, 7998))
	jpeg.Write([]byte{0xff, 0xd9})
	_, _, err = imagecodec.DecodeConfigOptions(bytes.NewReader(jpeg.Bytes()), imagecodec.Options{
		Limits: imagecodec.Limits{MaxInputBytes: 4096},
	})
	if !errors.Is(err, imagecodec.ErrLimit) {
		t.Fatalf("DecodeConfigOptions over MaxInputBytes: got %v, want ErrLimit", err)
	}
}

// TestSecWebPStillDecodeAllPrecheckMaxTotalFramePixels verifies DecodeAllBytes
// rejects a large still WebP from headers before decoding/allocating pixels
// when MaxTotalFramePixels < MaxPixels.
func TestSecWebPStillDecodeAllPrecheckMaxTotalFramePixels(t *testing.T) {
	webpData := makeRIFFWebP(struct {
		tag  string
		body []byte
	}{tag: "VP8L", body: buildSimpleVP8L(2048, 2048)})
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, _, err := imagecodec.DecodeAllBytes(webpData, imagecodec.Options{
		Limits: imagecodec.Limits{
			MaxPixels:           16 << 20,
			MaxTotalFramePixels: 1024,
		},
	})
	runtime.ReadMemStats(&m1)
	if !errors.Is(err, imagecodec.ErrLimit) {
		t.Fatalf("expected ErrLimit, got %v", err)
	}
	alloc := m1.TotalAlloc - m0.TotalAlloc
	if alloc > 2<<20 {
		t.Fatalf("still WebP DecodeAllBytes allocated %d bytes before enforcing MaxTotalFramePixels", alloc)
	}
}

// TestSecICOOversizedEntrySizeTolerated verifies DecodeInfo tolerates a
// single-entry ICO whose directory dwBytesInRes slightly exceeds the file
// length (a common real-world favicon quirk), while still falling back past a
// truncated smaller entry to a complete larger entry.
func TestSecICOOversizedEntrySizeTolerated(t *testing.T) {
	png16 := encodeFlatPNG(t, 16, 16)
	icoPNG := makeICO(struct {
		w, h    byte
		payload []byte
		size    uint32
	}{w: 16, h: 16, payload: png16, size: uint32(len(png16) + 8)})
	info, err := imagecodec.DecodeInfo(icoPNG, imagecodec.Options{})
	if err != nil {
		t.Fatalf("DecodeInfo(PNG ICO with oversized dwBytesInRes) failed: %v", err)
	}
	if info.Width != 16 || info.Height != 16 {
		t.Fatalf("DecodeInfo(PNG ICO) = %dx%d, want 16x16", info.Width, info.Height)
	}

	// Minimal 16x16 32-bit DIB (40-byte BITMAPINFOHEADER + 16x16x4 XOR pixels).
	dib := make([]byte, 40+16*16*4)
	binary.LittleEndian.PutUint32(dib[0:], 40)
	binary.LittleEndian.PutUint32(dib[4:], 16)
	binary.LittleEndian.PutUint32(dib[8:], 32) // doubled height in ICO
	binary.LittleEndian.PutUint16(dib[12:], 1)
	binary.LittleEndian.PutUint16(dib[14:], 32)
	icoBMP := makeICO(struct {
		w, h    byte
		payload []byte
		size    uint32
	}{w: 16, h: 16, payload: dib, size: uint32(len(dib) + 8)})
	info, err = imagecodec.DecodeInfo(icoBMP, imagecodec.Options{})
	if err != nil {
		t.Fatalf("DecodeInfo(BMP ICO with oversized dwBytesInRes) failed: %v", err)
	}
	if info.Width != 16 || info.Height != 16 {
		t.Fatalf("DecodeInfo(BMP ICO) = %dx%d, want 16x16", info.Width, info.Height)
	}

	// Multi-entry ICO: truncated 1x1 preferred entry + complete 64x64 fallback.
	// DecodeICO picks the complete 64x64 entry; DecodeInfo must agree.
	png1 := encodeFlatPNG(t, 1, 1)
	png64 := encodeFlatPNG(t, 64, 64)
	icoFallback := makeICO(
		struct {
			w, h    byte
			payload []byte
			size    uint32
		}{w: 0, h: 0, payload: png1, size: uint32(len(png1) + 10000)},
		struct {
			w, h    byte
			payload []byte
			size    uint32
		}{w: 64, h: 64, payload: png64},
	)
	info, err = imagecodec.DecodeInfo(icoFallback, imagecodec.Options{})
	if err != nil {
		t.Fatalf("DecodeInfo(fallback ICO) failed: %v", err)
	}
	if info.Width != 64 || info.Height != 64 {
		t.Fatalf("DecodeInfo(fallback ICO) = %dx%d, want 64x64", info.Width, info.Height)
	}

	// 3-entry ICO: sorted by directory area -> Entry 0 (256x256, tolerated
	// partial 1x1 PNG), Entry 1 (128x128, truncated PNG header at EOF without
	// IDAT -> ErrTruncated), Entry 2 (64x64, complete 64x64 PNG).
	// DecodeBytes falls through Entry 1 to Entry 2; DecodeInfo must agree
	// and report 64x64 instead of stopping at Entry 0.
	noIDAT := append([]byte(nil), png1[:8+4+4+13+4]...) // signature + IHDR only
	ico3 := makeICO(
		struct {
			w, h    byte
			payload []byte
			size    uint32
		}{w: 64, h: 64, payload: png64},
		struct {
			w, h    byte
			payload []byte
			size    uint32
		}{w: 0, h: 0, payload: png1, size: uint32(len(png1) + 10000)},
		struct {
			w, h    byte
			payload []byte
			size    uint32
		}{w: 128, h: 128, payload: noIDAT, size: uint32(len(noIDAT) + 10000)},
	)
	m3, _, err := imagecodec.DecodeBytes(ico3, imagecodec.Options{})
	if err != nil {
		t.Fatalf("DecodeBytes(3-entry ICO) failed: %v", err)
	}
	if b := m3.Bounds(); b.Dx() != 64 || b.Dy() != 64 {
		t.Fatalf("DecodeBytes(3-entry ICO) = %dx%d, want 64x64", b.Dx(), b.Dy())
	}
	info3, err := imagecodec.DecodeInfo(ico3, imagecodec.Options{})
	if err != nil {
		t.Fatalf("DecodeInfo(3-entry ICO) failed: %v", err)
	}
	if info3.Width != 64 || info3.Height != 64 {
		t.Fatalf("DecodeInfo(3-entry ICO) = %dx%d, want 64x64 (stopped at Entry 0 on Entry 1 ErrTruncated)", info3.Width, info3.Height)
	}
}
