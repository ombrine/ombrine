package vp9

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/media"
	"browser/media/codec/video"
)

// vp9BitWriter builds valid-looking VP9 uncompressed headers bit by bit.
type vp9BitWriter struct {
	buf  []byte
	nbit int
}

func (w *vp9BitWriter) put(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.nbit%8 == 0 {
			w.buf = append(w.buf, 0)
		}
		if (v>>uint(i))&1 != 0 {
			w.buf[len(w.buf)-1] |= 0x80 >> uint(w.nbit%8)
		}
		w.nbit++
	}
}

func (w *vp9BitWriter) putSigned(v int, n int) {
	if v < 0 {
		w.put(uint32(-v), n)
		w.put(1, 1)
	} else {
		w.put(uint32(v), n)
		w.put(0, 1)
	}
}

func (w *vp9BitWriter) align() {
	for w.nbit%8 != 0 {
		w.put(0, 1)
	}
}

// fuzzCursor consumes bytes from fuzz input deterministically, returning 0
// when exhausted so generators always terminate cleanly.
type fuzzCursor struct {
	b []byte
	p int
}

func (c *fuzzCursor) u8() byte {
	if c.p >= len(c.b) {
		return 0
	}
	v := c.b[c.p]
	c.p++
	return v
}

func (c *fuzzCursor) bit() uint32 { return uint32(c.u8() & 1) }

func (c *fuzzCursor) u16() uint16 {
	return uint16(c.u8()) | uint16(c.u8())<<8
}

func (c *fuzzCursor) take(n int) []byte {
	if n <= 0 || c.p >= len(c.b) {
		return nil
	}
	if n > len(c.b)-c.p {
		n = len(c.b) - c.p
	}
	out := c.b[c.p : c.p+n]
	c.p += n
	return out
}

func (c *fuzzCursor) rest() []byte {
	if c.p >= len(c.b) {
		return nil
	}
	out := c.b[c.p:]
	c.p = len(c.b)
	return out
}

// vp9EdgeDims holds odd, boundary, and extreme dimensions to exercise edge
// cases in prediction, transforms, loop filter, scaling, and limits.
var vp9EdgeDims = [][2]int{
	{1, 1}, {1, 2}, {2, 1}, {1, 7}, {7, 1}, {1, 64}, {64, 1}, {1, 65}, {65, 1},
	{1, 129}, {129, 1}, {3, 5}, {7, 9}, {8, 8}, {9, 7}, {15, 17}, {16, 16},
	{17, 15}, {31, 33}, {32, 32}, {33, 31}, {63, 65}, {64, 64}, {65, 63},
	{65, 65}, {96, 48}, {127, 65}, {128, 128}, {129, 129}, {160, 96},
	{255, 129}, {256, 256}, {512, 1}, {1, 512},
	// Hostile / limit-testing sizes:
	{65535, 1}, {1, 65535}, {65535, 65535}, {65536, 65536},
}

func pickVP9Dim(c *fuzzCursor, allowHuge bool) (int, int) {
	sel := int(c.u8())
	if sel < 200 {
		n := len(vp9EdgeDims)
		if !allowHuge {
			n -= 4
		}
		d := vp9EdgeDims[sel%n]
		return d[0], d[1]
	}
	w := 1 + int(c.u8())
	h := 1 + int(c.u8())
	if allowHuge && sel >= 250 {
		w = 1 + int(c.u16())
		h = 1 + int(c.u16())
	}
	return w, h
}

type vp9FrameSpec struct {
	profile      int
	kind         int // 0=key, 1=intra-only, 2=inter, 3=show_existing
	showFrame    bool
	errorRes     bool
	w, h         int
	sizeFromRef  int // -1 explicit, 0..2 copy from ref i
	refIdx       [3]int
	refreshFlags int
	allowHuge    bool
}

// buildVP9Frame builds a syntactically valid VP9 frame (uncompressed header +
// compressed header with 0 marker bit + tile data with 0 marker bits and valid
// tile size prefixes). Returns the frame bytes and expected (w, h) if explicit.
func buildVP9Frame(c *fuzzCursor, sp vp9FrameSpec) []byte {
	var bw vp9BitWriter
	bw.put(2, 2) // frame_marker
	// profile: bit0 | bit1<<1; if 3, extra bit 0 for profile 3
	bw.put(uint32(sp.profile&1), 1)
	bw.put(uint32((sp.profile>>1)&1), 1)
	if sp.profile == 3 {
		bw.put(0, 1)
	}
	if sp.kind == 3 {
		bw.put(1, 1) // show_existing_frame
		bw.put(uint32(c.u8()&7), 3)
		bw.align()
		return bw.buf
	}
	bw.put(0, 1) // show_existing_frame = 0

	isKey := sp.kind == 0
	isIntraOnly := sp.kind == 1
	if isKey {
		bw.put(0, 1) // frame_type = KEY_FRAME
	} else {
		bw.put(1, 1) // frame_type = INTER_FRAME
	}
	if isIntraOnly {
		sp.showFrame = false // intra_only is only coded when show_frame == 0
	}
	if sp.showFrame {
		bw.put(1, 1)
	} else {
		bw.put(0, 1)
	}
	if sp.errorRes {
		bw.put(1, 1)
	} else {
		bw.put(0, 1)
	}

	writeSync := func() {
		bw.put(0x49, 8)
		bw.put(0x83, 8)
		bw.put(0x42, 8)
	}
	writeColorConfig := func() {
		if sp.profile >= 2 {
			bw.put(c.bit(), 1) // ten_or_twelve_bit
		}
		cs := int(c.u8() & 7)
		if cs == csSRGB && (sp.profile == 0 || sp.profile == 2) {
			cs = csBT709
		}
		bw.put(uint32(cs), 3)
		if cs != csSRGB {
			bw.put(c.bit(), 1) // color_range
			if sp.profile == 1 || sp.profile == 3 {
				ss := c.u8() % 3 // 0=(0,0) 4:4:4, 1=(1,0) 4:2:2, 2=(0,1) 4:4:0
				switch ss {
				case 0:
					bw.put(0, 1)
					bw.put(0, 1)
				case 1:
					bw.put(1, 1)
					bw.put(0, 1)
				default:
					bw.put(0, 1)
					bw.put(1, 1)
				}
				bw.put(0, 1) // reserved_zero
			}
		} else if sp.profile == 1 || sp.profile == 3 {
			bw.put(0, 1) // reserved_zero
		}
	}
	writeRenderSize := func() {
		if c.u8()&7 == 0 {
			bw.put(1, 1)
			rw, rh := pickVP9Dim(c, false)
			bw.put(uint32(rw-1), 16)
			bw.put(uint32(rh-1), 16)
		} else {
			bw.put(0, 1)
		}
	}

	w, h := sp.w, sp.h
	if w <= 0 || h <= 0 {
		w, h = pickVP9Dim(c, sp.allowHuge)
	}

	if isKey {
		writeSync()
		writeColorConfig()
		bw.put(uint32(w-1), 16)
		bw.put(uint32(h-1), 16)
		writeRenderSize()
	} else {
		if !sp.showFrame {
			if isIntraOnly {
				bw.put(1, 1)
			} else {
				bw.put(0, 1)
			}
		}
		if !sp.errorRes {
			bw.put(uint32(c.u8()&3), 2) // reset_frame_context
		}
		if isIntraOnly {
			writeSync()
			if sp.profile > 0 {
				writeColorConfig()
			}
			bw.put(uint32(sp.refreshFlags&0xff), 8)
			bw.put(uint32(w-1), 16)
			bw.put(uint32(h-1), 16)
			writeRenderSize()
		} else {
			bw.put(uint32(sp.refreshFlags&0xff), 8)
			for i := 0; i < 3; i++ {
				bw.put(uint32(sp.refIdx[i]&7), 3)
				bw.put(c.bit(), 1) // ref_frame_sign_bias
			}
			// frame_size_with_refs
			found := false
			for i := 0; i < 3; i++ {
				if sp.sizeFromRef == i {
					bw.put(1, 1)
					found = true
					break
				}
				bw.put(0, 1)
			}
			if !found {
				bw.put(uint32(w-1), 16)
				bw.put(uint32(h-1), 16)
			}
			writeRenderSize()
			bw.put(c.bit(), 1) // allow_high_precision_mv
			if c.bit() != 0 {
				bw.put(1, 1) // is_filter_switchable
			} else {
				bw.put(0, 1)
				bw.put(uint32(c.u8()&3), 2)
			}
		}
	}

	if !sp.errorRes {
		bw.put(c.bit(), 1) // refresh_frame_context
		bw.put(c.bit(), 1) // frame_parallel_decoding_mode
	}
	bw.put(uint32(c.u8()&3), 2) // frame_context_idx

	// Loop filter params.
	lfLevel := c.u8() & 63
	bw.put(uint32(lfLevel), 6)
	bw.put(uint32(c.u8()&7), 3) // sharpness
	if c.bit() != 0 {           // delta_enabled
		bw.put(1, 1)
		if c.bit() != 0 { // delta_update
			bw.put(1, 1)
			for i := 0; i < 4; i++ {
				if c.bit() != 0 {
					bw.put(1, 1)
					bw.putSigned(int(int8(c.u8()))%64, 6)
				} else {
					bw.put(0, 1)
				}
			}
			for i := 0; i < 2; i++ {
				if c.bit() != 0 {
					bw.put(1, 1)
					bw.putSigned(int(int8(c.u8()))%64, 6)
				} else {
					bw.put(0, 1)
				}
			}
		} else {
			bw.put(0, 1)
		}
	} else {
		bw.put(0, 1)
	}

	// Quantization params.
	baseQ := c.u8()
	if baseQ&15 == 0 {
		baseQ = 0 // hit lossless path often
	}
	bw.put(uint32(baseQ), 8)
	for i := 0; i < 3; i++ {
		if baseQ != 0 && c.u8()&3 == 0 {
			bw.put(1, 1)
			bw.putSigned(int(int8(c.u8()))%16, 4)
		} else {
			bw.put(0, 1)
		}
	}

	// Segmentation params.
	if c.u8()&3 == 0 {
		bw.put(1, 1) // segmentation_enabled
		if c.bit() != 0 {
			bw.put(1, 1) // update_map
			for i := 0; i < 7; i++ {
				if c.bit() != 0 {
					bw.put(1, 1)
					p := c.u8()
					if p == 0 {
						p = 1
					}
					bw.put(uint32(p), 8)
				} else {
					bw.put(0, 1)
				}
			}
			if c.bit() != 0 {
				bw.put(1, 1) // temporal_update
				for i := 0; i < 3; i++ {
					if c.bit() != 0 {
						bw.put(1, 1)
						p := c.u8()
						if p == 0 {
							p = 1
						}
						bw.put(uint32(p), 8)
					} else {
						bw.put(0, 1)
					}
				}
			} else {
				bw.put(0, 1)
			}
		} else {
			bw.put(0, 1)
		}
		if c.bit() != 0 {
			bw.put(1, 1)       // update_data
			bw.put(c.bit(), 1) // abs_or_delta
			for i := 0; i < 8; i++ {
				for j := 0; j < 4; j++ {
					if c.u8()&7 == 0 {
						bw.put(1, 1)
						mx := segFeatureDataMax[j]
						nb := 0
						for (1 << uint(nb)) <= mx {
							nb++
						}
						if nb > 0 {
							bw.put(uint32(c.u8())&uint32((1<<uint(nb))-1), nb)
						}
						if segFeatureSigned[j] {
							bw.put(c.bit(), 1)
						}
					} else {
						bw.put(0, 1)
					}
				}
			}
		} else {
			bw.put(0, 1)
		}
	} else {
		bw.put(0, 1)
	}

	// Tile info.
	miCols := (w + 7) >> 3
	sb64Cols := (miCols + 7) >> 3
	minLog2 := 0
	for (64 << uint(minLog2)) < sb64Cols {
		minLog2++
	}
	maxLog2 := 1
	for (sb64Cols >> uint(maxLog2)) >= 4 {
		maxLog2++
	}
	maxLog2--
	log2Cols := minLog2
	if maxLog2 > minLog2 {
		want := minLog2 + int(c.u8())%(maxLog2-minLog2+1)
		for log2Cols < want {
			bw.put(1, 1)
			log2Cols++
		}
		if log2Cols < maxLog2 {
			bw.put(0, 1)
		}
	}
	log2Rows := int(c.u8() % 3)
	if log2Rows == 0 {
		bw.put(0, 1)
	} else {
		bw.put(1, 1)
		bw.put(uint32(log2Rows-1), 1)
	}

	// Compressed header payload: ensure byte 0 has MSB == 0 (marker bit = 0)
	// so boolDecoder.init succeeds and enters probability updates.
	chLen := 1 + int(c.u8()&31)
	chPayload := make([]byte, chLen)
	copy(chPayload, c.take(chLen))
	chPayload[0] &^= 0x80 // marker bit 0

	bw.put(uint32(len(chPayload)), 16)
	bw.align()

	out := append([]byte(nil), bw.buf...)
	out = append(out, chPayload...)

	// Tile data: split remaining bytes across tileRows * tileCols tiles,
	// clearing MSB of byte 0 of each tile so every tile passes marker bit.
	tCols := 1 << uint(log2Cols)
	tRows := 1 << uint(log2Rows)
	nTiles := tCols * tRows
	tileSrc := c.rest()
	if len(tileSrc) < nTiles {
		padded := make([]byte, nTiles)
		copy(padded, tileSrc)
		tileSrc = padded
	}
	per := len(tileSrc) / nTiles
	if per < 1 {
		per = 1
	}
	pos := 0
	for i := 0; i < nTiles; i++ {
		end := pos + per
		if i == nTiles-1 || end > len(tileSrc) {
			end = len(tileSrc)
		}
		var chunk []byte
		if pos < end {
			chunk = append([]byte(nil), tileSrc[pos:end]...)
		} else {
			chunk = []byte{0}
		}
		pos = end
		chunk[0] &^= 0x80 // boolDecoder marker bit = 0
		if i < nTiles-1 {
			out = binary.BigEndian.AppendUint32(out, uint32(len(chunk)))
		}
		out = append(out, chunk...)
	}
	return out
}

// packVP9Superframe wraps 1..8 frames with a valid VP9 superframe index.
func packVP9Superframe(frames [][]byte, mag int) []byte {
	if len(frames) == 0 || len(frames) > 8 {
		return nil
	}
	if mag < 1 {
		mag = 1
	}
	if mag > 4 {
		mag = 4
	}
	var out []byte
	for _, fr := range frames {
		out = append(out, fr...)
	}
	marker := byte(0xc0 | ((mag - 1) << 3) | (len(frames) - 1))
	out = append(out, marker)
	for _, fr := range frames {
		sz := uint32(len(fr))
		for j := 0; j < mag; j++ {
			out = append(out, byte(sz>>(8*uint(j))))
		}
	}
	out = append(out, marker)
	return out
}

// checkVP9Error fails the test if a panic was caught and converted into an
// "internal error" by video.Guard or scheduler.runJob.
func checkVP9Error(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if strings.Contains(err.Error(), "internal error") || strings.Contains(err.Error(), "scheduler stalled") {
		t.Fatalf("vp9 caught internal panic/stall: %v", err)
	}
}

// checkVP9Frame validates every documented invariant of a decoded video.Frame.
func checkVP9Frame(t *testing.T, f *video.Frame, maxW, maxH, maxPixels int) {
	t.Helper()
	if f == nil {
		t.Fatal("nil video.Frame in output slice")
	}
	if f.Width <= 0 || f.Height <= 0 {
		t.Fatalf("invalid frame dims %dx%d", f.Width, f.Height)
	}
	if f.Width > maxW || f.Height > maxH || f.Width*f.Height > maxPixels {
		t.Fatalf("frame dims %dx%d exceed limits %dx%d (%d px)", f.Width, f.Height, maxW, maxH, maxPixels)
	}
	if f.BitDepth != 8 && f.BitDepth != 10 && f.BitDepth != 12 {
		t.Fatalf("bad bit depth %d", f.BitDepth)
	}
	if f.ChromaShiftX < 0 || f.ChromaShiftX > 1 || f.ChromaShiftY < 0 || f.ChromaShiftY > 1 {
		t.Fatalf("bad chroma shifts %d,%d", f.ChromaShiftX, f.ChromaShiftY)
	}
	cw, ch := f.ChromaSize()
	if f.BitDepth == 8 {
		if f.Y16 != nil || f.U16 != nil || f.V16 != nil {
			t.Fatal("8-bit frame has non-nil 16-bit planes")
		}
		if f.YStride < f.Width || len(f.Y) < (f.Height-1)*f.YStride+f.Width {
			t.Fatalf("Y plane too small: %dx%d stride %d len %d", f.Width, f.Height, f.YStride, len(f.Y))
		}
		if f.UVStride < cw || len(f.U) < (ch-1)*f.UVStride+cw || len(f.V) < (ch-1)*f.UVStride+cw {
			t.Fatalf("UV plane too small: %dx%d stride %d len %d/%d", cw, ch, f.UVStride, len(f.U), len(f.V))
		}
	} else {
		if f.Y != nil || f.U != nil || f.V != nil {
			t.Fatal("high-bit-depth frame has non-nil 8-bit planes")
		}
		if f.YStride < f.Width || len(f.Y16) < (f.Height-1)*f.YStride+f.Width {
			t.Fatalf("Y16 plane too small: %dx%d stride %d len %d", f.Width, f.Height, f.YStride, len(f.Y16))
		}
		if f.UVStride < cw || len(f.U16) < (ch-1)*f.UVStride+cw || len(f.V16) < (ch-1)*f.UVStride+cw {
			t.Fatalf("UV16 plane too small: %dx%d stride %d len %d/%d", cw, ch, f.UVStride, len(f.U16), len(f.V16))
		}
		maxV := uint16((1 << uint(f.BitDepth)) - 1)
		for y := 0; y < f.Height; y++ {
			for _, v := range f.Y16[y*f.YStride : y*f.YStride+f.Width] {
				if v > maxV {
					t.Fatalf("Y16 sample %d exceeds %d-bit max %d", v, f.BitDepth, maxV)
				}
			}
		}
		for y := 0; y < ch; y++ {
			for _, v := range f.U16[y*f.UVStride : y*f.UVStride+cw] {
				if v > maxV {
					t.Fatalf("U16 sample %d exceeds %d-bit max %d", v, f.BitDepth, maxV)
				}
			}
			for _, v := range f.V16[y*f.UVStride : y*f.UVStride+cw] {
				if v > maxV {
					t.Fatalf("V16 sample %d exceeds %d-bit max %d", v, f.BitDepth, maxV)
				}
			}
		}
	}
}

func vp9FramesEqual(a, b *video.Frame) bool {
	if a.Width != b.Width || a.Height != b.Height || a.BitDepth != b.BitDepth ||
		a.ChromaShiftX != b.ChromaShiftX || a.ChromaShiftY != b.ChromaShiftY ||
		a.DisplayWidth != b.DisplayWidth || a.DisplayHeight != b.DisplayHeight {
		return false
	}
	cw, ch := a.ChromaSize()
	if a.BitDepth == 8 {
		for y := 0; y < a.Height; y++ {
			if !bytes.Equal(a.Y[y*a.YStride:y*a.YStride+a.Width], b.Y[y*b.YStride:y*b.YStride+b.Width]) {
				return false
			}
		}
		for y := 0; y < ch; y++ {
			if !bytes.Equal(a.U[y*a.UVStride:y*a.UVStride+cw], b.U[y*b.UVStride:y*b.UVStride+cw]) ||
				!bytes.Equal(a.V[y*a.UVStride:y*a.UVStride+cw], b.V[y*b.UVStride:y*b.UVStride+cw]) {
				return false
			}
		}
		return true
	}
	eq16 := func(x, y []uint16, sx, sy, w, h int) bool {
		for r := 0; r < h; r++ {
			xr := x[r*sx : r*sx+w]
			yr := y[r*sy : r*sy+w]
			for c := 0; c < w; c++ {
				if xr[c] != yr[c] {
					return false
				}
			}
		}
		return true
	}
	return eq16(a.Y16, b.Y16, a.YStride, b.YStride, a.Width, a.Height) &&
		eq16(a.U16, b.U16, a.UVStride, b.UVStride, cw, ch) &&
		eq16(a.V16, b.V16, a.UVStride, b.UVStride, cw, ch)
}

// FuzzVP9StructuredFrame generates valid VP9 headers (all profiles, bit depths,
// odd/extreme dimensions, lossless/lossy, loopfilter, segmentation, tiles,
// superframes) with fuzzed compressed header and tile bytes, checking invariants,
// multi-thread determinism, absence of recovered panics, and resource bounds.
func FuzzVP9StructuredFrame(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{1, 3, 1, 7, 0xff, 0x55, 0xaa, 0x12, 0x34, 0x56, 0x78, 0x9a})
	f.Add([]byte{2, 2, 10, 0x80, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
	f.Add([]byte{3, 3, 34, 0x00, 0xff, 0xfe, 0xfd, 0xfc, 0xfb, 0xfa}) // 65535x1
	f.Add([]byte{3, 3, 36, 0x00, 0xff, 0xfe, 0xfd, 0xfc})             // 65535x65535

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 64<<10 {
			return
		}
		c := &fuzzCursor{b: data}
		mode := c.u8()
		prof := int(c.u8() & 3)
		w, h := pickVP9Dim(c, true)
		sp := vp9FrameSpec{
			profile:   prof,
			kind:      0,
			showFrame: true,
			errorRes:  mode&1 != 0,
			w:         w,
			h:         h,
			allowHuge: true,
		}
		if mode&2 != 0 {
			sp.kind = 1 // intra-only as first frame
			sp.refreshFlags = int(c.u8())
		}
		sample := buildVP9Frame(c, sp)
		if mode&4 != 0 {
			// Wrap in a superframe (single or with show_existing_frame).
			frames := [][]byte{sample}
			if mode&8 != 0 {
				frames = append(frames, buildVP9Frame(&fuzzCursor{b: []byte{byte(mode >> 4)}}, vp9FrameSpec{profile: prof, kind: 3}))
			}
			sample = packVP9Superframe(frames, 1+int((mode>>5)&3))
		}

		opts1 := video.Options{MaxWidth: 512, MaxHeight: 512, MaxPixels: 256 * 256, Threads: 1}
		opts3 := opts1
		opts3.Threads = 3

		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  2 * time.Second,
			Alloc: 64 << 20,
			Hang:  15 * time.Second,
		}, func() {
			d1 := New(opts1)
			defer d1.Close()
			d3 := New(opts3)
			defer d3.Close()

			fr1, err1 := d1.Decode(media.Sample{Data: sample})
			checkVP9Error(t, err1)
			defer func() {
				for _, x := range fr1 {
					x.Release()
				}
			}()
			fr3, err3 := d3.Decode(media.Sample{Data: sample})
			checkVP9Error(t, err3)
			defer func() {
				for _, x := range fr3 {
					x.Release()
				}
			}()

			if (err1 == nil) != (err3 == nil) {
				t.Fatalf("Threads=1 err=%v != Threads=3 err=%v", err1, err3)
			}
			if len(fr1) != len(fr3) {
				t.Fatalf("Threads=1 produced %d frames, Threads=3 produced %d", len(fr1), len(fr3))
			}
			for i := range fr1 {
				checkVP9Frame(t, fr1[i], opts1.MaxWidth, opts1.MaxHeight, opts1.MaxPixels)
				checkVP9Frame(t, fr3[i], opts3.MaxWidth, opts3.MaxHeight, opts3.MaxPixels)
				if !vp9FramesEqual(fr1[i], fr3[i]) {
					t.Fatalf("frame %d differs between Threads=1 and Threads=3 (%dx%d bd=%d)",
						i, fr1[i].Width, fr1[i].Height, fr1[i].BitDepth)
				}
				if sp.kind == 0 && (fr1[i].Width != w || fr1[i].Height != h) {
					t.Fatalf("output dims %dx%d != declared %dx%d", fr1[i].Width, fr1[i].Height, w, h)
				}
			}
		}, data)
	})
}

// FuzzVP9StructuredSequence generates multi-frame VP9 streams exercising
// mid-stream size changes, reference frame scaling, intra-only frames,
// show_existing_frame, superframes, segmentation temporal updates, and Flush.
func FuzzVP9StructuredSequence(f *testing.F) {
	f.Add([]byte{0, 0, 5, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20})
	f.Add([]byte{3, 1, 12, 0xff, 0x10, 0x20, 0x30, 0x40, 0x50, 0x60, 0x70, 0x80, 0x90, 0xa0})
	f.Add([]byte{2, 2, 0, 0, 1, 0, 2, 0, 3, 0, 4, 0, 5, 0, 6, 0, 7, 0, 8, 0})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 || len(data) > 64<<10 {
			return
		}
		c := &fuzzCursor{b: data}
		baseProf := int(c.u8() & 3)
		nFrames := 2 + int(c.u8()%6) // 2..7 frames
		flushAt := int(c.u8() % 16)
		superMask := c.u8()

		// Partition remaining fuzz bytes across frames.
		rem := c.rest()
		per := len(rem) / nFrames
		if per < 8 {
			per = 8
		}
		var samples [][]byte
		var refW, refH [8]int
		for i := 0; i < nFrames; i++ {
			start := i * per
			end := start + per
			if i == nFrames-1 || end > len(rem) {
				end = len(rem)
			}
			var slice []byte
			if start < len(rem) {
				slice = rem[start:end]
			}
			fc := &fuzzCursor{b: slice}
			flags := fc.u8()
			prof := baseProf
			if flags&1 != 0 {
				prof = int((flags >> 1) & 3) // mid-stream profile change
			}
			kind := 2 // inter
			if i == 0 {
				if flags&4 != 0 {
					kind = 1 // intra-only as very first frame
				} else {
					kind = 0 // key frame
				}
			} else {
				switch (flags >> 2) & 7 {
				case 0:
					kind = 0 // key frame
				case 1:
					kind = 1 // intra-only
				case 2:
					kind = 3 // show_existing_frame
				default:
					kind = 2 // inter frame
				}
			}
			w, h := pickVP9Dim(fc, false)
			// Keep sequence dimensions small for fast fuzzing (<= 160x160).
			if w > 160 {
				w = 1 + (w % 160)
			}
			if h > 160 {
				h = 1 + (h % 160)
			}
			ridx := [3]int{int(fc.u8() & 7), int(fc.u8() & 7), int(fc.u8() & 7)}
			sizeFromRef := -1
			if kind == 2 && flags&0x20 != 0 {
				sfr := int((flags >> 6) % 3)
				if refW[ridx[sfr]] > 0 && refH[ridx[sfr]] > 0 {
					sizeFromRef = sfr
					w, h = refW[ridx[sfr]], refH[ridx[sfr]]
				}
			}
			refresh := int(fc.u8())
			if kind == 0 {
				refresh = 0xff
			}
			sp := vp9FrameSpec{
				profile:      prof,
				kind:         kind,
				showFrame:    flags&0x80 == 0,
				errorRes:     fc.bit() != 0,
				w:            w,
				h:            h,
				sizeFromRef:  sizeFromRef,
				refIdx:       ridx,
				refreshFlags: refresh,
			}
			fr := buildVP9Frame(fc, sp)
			if kind != 3 {
				for slot := 0; slot < 8; slot++ {
					if refresh&(1<<uint(slot)) != 0 {
						refW[slot], refH[slot] = w, h
					}
				}
			}
			if (superMask>>uint(i))&1 != 0 && len(samples) > 0 {
				// Combine previous sample and this frame into one superframe.
				prev := samples[len(samples)-1]
				samples[len(samples)-1] = packVP9Superframe([][]byte{prev, fr}, 2)
			} else {
				samples = append(samples, fr)
			}
		}

		opts1 := video.Options{MaxWidth: 256, MaxHeight: 256, MaxPixels: 256 * 256, Threads: 1}
		opts3 := opts1
		opts3.Threads = 3

		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  2 * time.Second,
			Alloc: 64 << 20,
			Hang:  15 * time.Second,
		}, func() {
			d1 := New(opts1)
			defer d1.Close()
			d3 := New(opts3)
			defer d3.Close()
			d1.SetContainerColor(media.ColorInfo{Matrix: media.MatrixBT709, Primaries: 1, Transfer: 16})
			d3.SetContainerColor(media.ColorInfo{Matrix: media.MatrixBT709, Primaries: 1, Transfer: 16})

			for i, s := range samples {
				fr1, err1 := d1.Decode(media.Sample{Data: s, PTS: time.Duration(i) * time.Millisecond})
				checkVP9Error(t, err1)
				fr3, err3 := d3.Decode(media.Sample{Data: s, PTS: time.Duration(i) * time.Millisecond})
				checkVP9Error(t, err3)
				if (err1 == nil) != (err3 == nil) || len(fr1) != len(fr3) {
					for _, x := range fr1 {
						x.Release()
					}
					for _, x := range fr3 {
						x.Release()
					}
					t.Fatalf("sample %d: Threads=1 (%d frames, err=%v) != Threads=3 (%d frames, err=%v)",
						i, len(fr1), err1, len(fr3), err3)
				}
				for j := range fr1 {
					checkVP9Frame(t, fr1[j], opts1.MaxWidth, opts1.MaxHeight, opts1.MaxPixels)
					checkVP9Frame(t, fr3[j], opts3.MaxWidth, opts3.MaxHeight, opts3.MaxPixels)
					if !vp9FramesEqual(fr1[j], fr3[j]) {
						t.Fatalf("sample %d frame %d differs between Threads=1 and Threads=3", i, j)
					}
					fr1[j].Release()
					fr1[j].Release() // idempotent release
					fr3[j].Release()
				}
				if i == flushAt {
					d1.Flush()
					d3.Flush()
				}
			}
		}, data)
	})
}

// FuzzVP9RawInvariants fuzzes raw clip sequences with full invariant, internal
// panic detection, multi-thread determinism, and resource checks.
func FuzzVP9RawInvariants(f *testing.F) {
	for _, name := range testClips {
		s, err := readSamples(filepath.Join("testdata", name+".ivf"))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(joinSeq(s, 8))
		for i, x := range s {
			if i < 4 {
				f.Add(joinSeq([]media.Sample{x}, 1))
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 128<<10 {
			return
		}
		opts1 := video.Options{MaxWidth: 512, MaxHeight: 512, MaxPixels: 256 * 256, Threads: 1}
		opts3 := opts1
		opts3.Threads = 3
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  2 * time.Second,
			Alloc: 64 << 20,
			Hang:  15 * time.Second,
		}, func() {
			d1 := New(opts1)
			defer d1.Close()
			d3 := New(opts3)
			defer d3.Close()
			for i, s := range splitSeq(data) {
				fr1, err1 := d1.Decode(media.Sample{Data: s})
				checkVP9Error(t, err1)
				fr3, err3 := d3.Decode(media.Sample{Data: s})
				checkVP9Error(t, err3)
				if (err1 == nil) != (err3 == nil) || len(fr1) != len(fr3) {
					for _, x := range fr1 {
						x.Release()
					}
					for _, x := range fr3 {
						x.Release()
					}
					t.Fatalf("sample %d: Threads=1 (%d, %v) != Threads=3 (%d, %v)", i, len(fr1), err1, len(fr3), err3)
				}
				for j := range fr1 {
					checkVP9Frame(t, fr1[j], opts1.MaxWidth, opts1.MaxHeight, opts1.MaxPixels)
					if !vp9FramesEqual(fr1[j], fr3[j]) {
						t.Fatalf("sample %d frame %d differs between Threads=1 and Threads=3", i, j)
					}
					fr1[j].Release()
					fr3[j].Release()
				}
			}
		}, data)
	})
}
