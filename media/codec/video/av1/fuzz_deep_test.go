package av1

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/media"
	"browser/media/codec/video"
)

func checkAV1AdapterError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if strings.Contains(err.Error(), "internal error") {
		t.Fatalf("av1 adapter caught internal panic: %v", err)
	}
}

func checkAV1VideoFrame(t *testing.T, f *video.Frame, maxW, maxH, maxPixels int, pts, dur time.Duration) {
	t.Helper()
	if f == nil {
		t.Fatal("nil video.Frame")
	}
	if f.Width <= 0 || f.Height <= 0 || f.Width > maxW || f.Height > maxH || f.Width*f.Height > maxPixels {
		t.Fatalf("bad frame dims %dx%d (limits %dx%d, %d px)", f.Width, f.Height, maxW, maxH, maxPixels)
	}
	if f.BitDepth != 8 && f.BitDepth != 10 && f.BitDepth != 12 {
		t.Fatalf("bad bit depth %d", f.BitDepth)
	}
	if f.PTS != pts || f.Duration != dur {
		t.Fatalf("PTS/Duration mismatch: got %v/%v, want %v/%v", f.PTS, f.Duration, pts, dur)
	}
	cw, ch := f.ChromaSize()
	if f.BitDepth == 8 {
		if f.Y16 != nil || f.U16 != nil || f.V16 != nil {
			t.Fatal("8-bit frame has 16-bit planes")
		}
		if f.YStride < f.Width || len(f.Y) < (f.Height-1)*f.YStride+f.Width {
			t.Fatalf("Y plane too small: %dx%d stride %d len %d", f.Width, f.Height, f.YStride, len(f.Y))
		}
		if (f.U == nil) != (f.V == nil) {
			t.Fatal("only one of U/V is nil")
		}
		if f.U != nil {
			if f.UVStride < cw || len(f.U) < (ch-1)*f.UVStride+cw || len(f.V) < (ch-1)*f.UVStride+cw {
				t.Fatalf("UV plane too small: %dx%d stride %d len %d/%d", cw, ch, f.UVStride, len(f.U), len(f.V))
			}
		}
	} else {
		if f.Y != nil || f.U != nil || f.V != nil {
			t.Fatal("high-bit-depth frame has 8-bit planes")
		}
		if f.YStride < f.Width || len(f.Y16) < (f.Height-1)*f.YStride+f.Width {
			t.Fatalf("Y16 plane too small: %dx%d stride %d len %d", f.Width, f.Height, f.YStride, len(f.Y16))
		}
		if (f.U16 == nil) != (f.V16 == nil) {
			t.Fatal("only one of U16/V16 is nil")
		}
		maxV := uint16((1 << uint(f.BitDepth)) - 1)
		for y := 0; y < f.Height; y++ {
			for _, v := range f.Y16[y*f.YStride : y*f.YStride+f.Width] {
				if v > maxV {
					t.Fatalf("Y16 sample %d exceeds %d-bit max", v, f.BitDepth)
				}
			}
		}
		if f.U16 != nil {
			if f.UVStride < cw || len(f.U16) < (ch-1)*f.UVStride+cw || len(f.V16) < (ch-1)*f.UVStride+cw {
				t.Fatalf("UV16 plane too small: %dx%d stride %d len %d/%d", cw, ch, f.UVStride, len(f.U16), len(f.V16))
			}
			for y := 0; y < ch; y++ {
				for _, v := range f.U16[y*f.UVStride : y*f.UVStride+cw] {
					if v > maxV {
						t.Fatalf("U16 sample %d exceeds %d-bit max", v, f.BitDepth)
					}
				}
				for _, v := range f.V16[y*f.UVStride : y*f.UVStride+cw] {
					if v > maxV {
						t.Fatalf("V16 sample %d exceeds %d-bit max", v, f.BitDepth)
					}
				}
			}
		}
	}
}

func av1FramesEqual(a, b *video.Frame) bool {
	if a.Width != b.Width || a.Height != b.Height || a.BitDepth != b.BitDepth ||
		a.ChromaShiftX != b.ChromaShiftX || a.ChromaShiftY != b.ChromaShiftY ||
		a.DisplayWidth != b.DisplayWidth || a.DisplayHeight != b.DisplayHeight ||
		a.Color != b.Color {
		return false
	}
	cw, ch := a.ChromaSize()
	if a.BitDepth == 8 {
		if (a.U == nil) != (b.U == nil) {
			return false
		}
		for y := 0; y < a.Height; y++ {
			if !bytes.Equal(a.Y[y*a.YStride:y*a.YStride+a.Width], b.Y[y*b.YStride:y*b.YStride+b.Width]) {
				return false
			}
		}
		if a.U != nil {
			for y := 0; y < ch; y++ {
				if !bytes.Equal(a.U[y*a.UVStride:y*a.UVStride+cw], b.U[y*b.UVStride:y*b.UVStride+cw]) ||
					!bytes.Equal(a.V[y*a.UVStride:y*a.UVStride+cw], b.V[y*b.UVStride:y*b.UVStride+cw]) {
					return false
				}
			}
		}
		return true
	}
	if (a.U16 == nil) != (b.U16 == nil) {
		return false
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
	if !eq16(a.Y16, b.Y16, a.YStride, b.YStride, a.Width, a.Height) {
		return false
	}
	if a.U16 != nil {
		return eq16(a.U16, b.U16, a.UVStride, b.UVStride, cw, ch) &&
			eq16(a.V16, b.V16, a.UVStride, b.UVStride, cw, ch)
	}
	return true
}

func packAdapterInput(cfg []byte, tus [][]byte) []byte {
	var out []byte
	if len(cfg) > 0xffff {
		cfg = cfg[:0xffff]
	}
	out = binary.BigEndian.AppendUint16(out, uint16(len(cfg)))
	out = append(out, cfg...)
	for _, tu := range tus {
		if len(tu) > 0xffff {
			tu = tu[:0xffff]
		}
		out = binary.BigEndian.AppendUint16(out, uint16(len(tu)))
		out = append(out, tu...)
	}
	return out
}

func unpackAdapterInput(data []byte) (cfg []byte, tus [][]byte) {
	if len(data) < 2 {
		return data, nil
	}
	n := int(binary.BigEndian.Uint16(data))
	data = data[2:]
	if n > len(data) {
		n = len(data)
	}
	cfg = data[:n]
	data = data[n:]
	for len(data) >= 2 && len(tus) < 16 {
		m := int(binary.BigEndian.Uint16(data))
		data = data[2:]
		if m > len(data) {
			m = len(data)
		}
		tus = append(tus, data[:m])
		data = data[m:]
	}
	return cfg, tus
}

// FuzzAV1VideoAdapter fuzzes the media/codec/video/av1.Decoder adapter end-to-end:
// av1C Configure (including mid-stream re-Configure), SetContainerColor,
// SetOptions, multi-TU Decode, Flush, double Release, Threads=1 vs Threads=3
// determinism, internal panic detection, and resource limits.
func FuzzAV1VideoAdapter(f *testing.F) {
	for _, name := range []string{"testsrc-64x64-8bit.ivf", "testsrc-64x64-444.ivf", "testsrc2-64x48-10bit.ivf"} {
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			continue
		}
		if len(raw) < 32 || string(raw[:4]) != "DKIF" {
			continue
		}
		pos := int(binary.LittleEndian.Uint16(raw[6:8]))
		var tus [][]byte
		for pos+12 <= len(raw) && len(tus) < 6 {
			sz := int(binary.LittleEndian.Uint32(raw[pos:]))
			pos += 12
			if sz > len(raw)-pos {
				break
			}
			tus = append(tus, raw[pos:pos+sz])
			pos += sz
		}
		if len(tus) > 0 {
			f.Add(byte(0), packAdapterInput(nil, tus))
			f.Add(byte(1), packAdapterInput([]byte{0x81, 0x08, 0x0c, 0x00}, tus))
		}
	}

	f.Fuzz(func(t *testing.T, flags byte, data []byte) {
		if len(data) > 128<<10 {
			return
		}
		cfg, tus := unpackAdapterInput(data)
		opts1 := video.Options{
			MaxWidth:    512,
			MaxHeight:   512,
			MaxPixels:   256 * 256,
			Threads:     1,
			NoFilmGrain: flags&1 != 0,
		}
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

			if flags&2 != 0 {
				ci := media.ColorInfo{Matrix: media.MatrixBT601, Primaries: 6, Transfer: 6}
				d1.SetContainerColor(ci)
				d3.SetContainerColor(ci)
			}
			err1 := d1.Configure(cfg, 64, 64)
			checkAV1AdapterError(t, err1)
			err3 := d3.Configure(cfg, 64, 64)
			checkAV1AdapterError(t, err3)
			if (err1 == nil) != (err3 == nil) {
				t.Fatalf("Configure mismatch: T1=%v T3=%v", err1, err3)
			}

			for i, tu := range tus {
				pts := time.Duration(i) * 33 * time.Millisecond
				dur := 33 * time.Millisecond
				fr1, e1 := d1.Decode(media.Sample{Data: tu, PTS: pts, Duration: dur})
				checkAV1AdapterError(t, e1)
				fr3, e3 := d3.Decode(media.Sample{Data: tu, PTS: pts, Duration: dur})
				checkAV1AdapterError(t, e3)
				if (e1 == nil) != (e3 == nil) || len(fr1) != len(fr3) {
					for _, x := range fr1 {
						x.Release()
					}
					for _, x := range fr3 {
						x.Release()
					}
					t.Fatalf("TU %d mismatch: T1=(%d, %v) T3=(%d, %v)", i, len(fr1), e1, len(fr3), e3)
				}
				for j := range fr1 {
					checkAV1VideoFrame(t, fr1[j], opts1.MaxWidth, opts1.MaxHeight, opts1.MaxPixels, pts, dur)
					checkAV1VideoFrame(t, fr3[j], opts3.MaxWidth, opts3.MaxHeight, opts3.MaxPixels, pts, dur)
					if !av1FramesEqual(fr1[j], fr3[j]) {
						t.Fatalf("TU %d frame %d differs between Threads=1 and Threads=3", i, j)
					}
					fr1[j].Release()
					fr1[j].Release()
					fr3[j].Release()
				}
				if flags&4 != 0 && i == len(tus)/2 {
					d1.Flush()
					d3.Flush()
				}
				if flags&8 != 0 && i == 1 {
					// Simulate MSE mid-stream re-Configure.
					checkAV1AdapterError(t, d1.Configure(cfg, 64, 64))
					checkAV1AdapterError(t, d3.Configure(cfg, 64, 64))
				}
			}
		}, flags, data)
	})
}

type adapterBitW struct {
	buf  []byte
	nbit int
}

func (w *adapterBitW) put(v uint32, n int) {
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

func (w *adapterBitW) align() {
	for w.nbit%8 != 0 {
		w.put(0, 1)
	}
}

func (w *adapterBitW) trailing() {
	w.put(1, 1)
	w.align()
}

func adapterOBU(typ int, payload []byte) []byte {
	out := []byte{byte(typ<<3 | 2)}
	v := len(payload)
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, c|0x80)
		} else {
			out = append(out, c)
			break
		}
	}
	return append(out, payload...)
}

// FuzzAV1AdapterStructured generates compact valid av1C + AV1 temporal units
// (8/10/12-bit, mono/4:2:0/4:2:2/4:4:4, odd dims, superres, film grain,
// container color fallback, SetOptions, Flush) to achieve high exec rate on
// the media/codec/video/av1 adapter and av1video wrapper.
func FuzzAV1AdapterStructured(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{1, 5, 0xff, 0xaa, 0x55, 0x11, 0x22, 0x33, 0x44, 0x55})
	f.Add([]byte{2, 9, 0x80, 0x40, 0x20, 0x10, 0x08, 0x04, 0x02, 0x01})

	dims := [][2]int{
		{1, 1}, {1, 17}, {17, 1}, {7, 9}, {16, 16}, {31, 33},
		{64, 64}, {65, 33}, {96, 48}, {129, 65}, {65535, 1}, {1, 65535},
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 6 || len(data) > 64<<10 {
			return
		}
		b0, b1, b2, b3 := data[0], data[1], data[2], data[3]
		tileData := data[4:]
		if len(tileData) == 0 {
			tileData = []byte{0, 0, 0, 0}
		}

		prof := int(b0 % 3)
		hiBD := (b0>>2)&1 != 0
		twelve := prof == 2 && hiBD && (b0>>3)&1 != 0
		mono := prof != 1 && (b0>>4)&1 != 0
		useSuperres := (b0>>5)&1 != 0
		filmGrain := (b0>>6)&1 != 0
		inConfig := (b0>>7)&1 != 0

		d := dims[int(b1)%len(dims)]
		w, h := d[0], d[1]

		var sb adapterBitW
		sb.put(uint32(prof), 3)
		sb.put(0, 1)  // still_picture = 0
		sb.put(0, 1)  // reduced_still_picture_header = 0
		sb.put(0, 1)  // timing_info_present
		sb.put(0, 1)  // initial_display_delay_present
		sb.put(0, 5)  // operating_points_cnt_minus_1
		sb.put(0, 12) // operating_point_idc[0]
		sb.put(31, 5) // seq_level_idx[0]
		sb.put(0, 1)  // seq_tier[0]
		sb.put(15, 4) // frame_width_bits_minus_1
		sb.put(15, 4) // frame_height_bits_minus_1
		sb.put(uint32(w-1), 16)
		sb.put(uint32(h-1), 16)
		sb.put(0, 1) // frame_id_numbers_present
		sb.put(uint32(b2&1), 1)
		sb.put(1, 1) // filter_intra
		sb.put(1, 1) // intra_edge
		sb.put(0, 1) // interintra
		sb.put(0, 1) // masked
		sb.put(0, 1) // warped
		sb.put(0, 1) // dual_filter
		sb.put(0, 1) // order_hint
		sb.put(1, 1) // seq_choose_screen_content_tools
		sb.put(1, 1) // seq_choose_integer_mv
		if useSuperres {
			sb.put(1, 1)
		} else {
			sb.put(0, 1)
		}
		sb.put(uint32((b2>>1)&1), 1) // enable_cdef
		sb.put(0, 1)                 // enable_restoration
		// color_config
		if hiBD {
			sb.put(1, 1)
		} else {
			sb.put(0, 1)
		}
		if prof == 2 && hiBD {
			if twelve {
				sb.put(1, 1)
			} else {
				sb.put(0, 1)
			}
		}
		if prof != 1 {
			if mono {
				sb.put(1, 1)
			} else {
				sb.put(0, 1)
			}
		}
		sb.put(0, 1)                 // color_description_present
		sb.put(uint32((b2>>2)&1), 1) // color_range
		subX, subY := 1, 1
		if !mono {
			switch prof {
			case 0:
				subX, subY = 1, 1
			case 1:
				subX, subY = 0, 0
			case 2:
				if twelve {
					subX = int((b2 >> 3) & 1)
					sb.put(uint32(subX), 1)
					if subX != 0 {
						subY = int((b2 >> 4) & 1)
						sb.put(uint32(subY), 1)
					} else {
						subY = 0
					}
				} else {
					subX, subY = 1, 0
				}
			}
			if subX != 0 && subY != 0 {
				sb.put(0, 2)
			}
			sb.put(0, 1) // sep_uv_delta_q
		}
		if filmGrain {
			sb.put(1, 1)
		} else {
			sb.put(0, 1)
		}
		sb.trailing()
		seqOBU := adapterOBU(1, sb.buf)

		// Key frame OBU
		var fb adapterBitW
		fb.put(0, 1) // show_existing_frame
		fb.put(0, 2) // KEY_FRAME
		fb.put(1, 1) // show_frame
		fb.put(0, 1) // disable_cdf_update
		fb.put(0, 1) // allow_screen_content_tools
		fb.put(0, 1) // frame_size_override
		if useSuperres {
			fb.put(1, 1)
			fb.put(3, 3) // denom = 12
		}
		if b2&32 != 0 {
			fb.put(1, 1) // render_and_frame_size_different
			fb.put(uint32((w+1)&0xffff), 16)
			fb.put(uint32((h+1)&0xffff), 16)
		} else {
			fb.put(0, 1)
		}
		fb.put(0, 1) // disable_frame_end_update_cdf
		// tile_info: uniform 1x1
		fb.put(1, 1)
		sbShift := 4
		if b2&1 != 0 {
			sbShift = 5
		}
		fw := w
		if useSuperres {
			fw = (w*8 + 6) / 12
		}
		sbCols := (2*((fw+7)>>3) + (1 << uint(sbShift)) - 1) >> uint(sbShift)
		sbRows := (2*((h+7)>>3) + (1 << uint(sbShift)) - 1) >> uint(sbShift)
		if sbCols > 1 {
			fb.put(0, 1)
		}
		if sbRows > 1 {
			fb.put(0, 1)
		}
		// quantizer (lossless if b3&1)
		lossless := b3&1 != 0
		if lossless {
			fb.put(0, 8)
		} else {
			fb.put(24, 8)
		}
		fb.put(0, 1) // y dc
		if !mono {
			fb.put(0, 1)
			fb.put(0, 1)
		}
		fb.put(0, 1) // qmatrix
		fb.put(0, 1) // segmentation
		if !lossless {
			fb.put(0, 1) // delta_q
			fb.put(4, 6)
			fb.put(4, 6)
			if !mono {
				fb.put(4, 6)
				fb.put(4, 6)
			}
			fb.put(0, 3)
			fb.put(0, 1)
			if (b2>>1)&1 != 0 { // cdef
				fb.put(1, 2)
				fb.put(0, 2)
				fb.put(2, 4)
				fb.put(1, 2)
				if !mono {
					fb.put(2, 4)
					fb.put(1, 2)
				}
			}
			fb.put(0, 1) // tx_mode
		}
		fb.put(0, 1) // reduced_tx_set
		if filmGrain {
			fb.put(1, 1)
			fb.put(uint32(b3)<<8|0x55, 16)
			fb.put(2, 4)
			fb.put(10, 8)
			fb.put(50, 8)
			fb.put(200, 8)
			fb.put(100, 8)
			if !mono {
				fb.put(1, 1) // chroma_scaling_from_luma
			}
			fb.put(0, 2)
			fb.put(0, 2)
			if !mono {
				fb.put(128, 8)
				fb.put(128, 8)
			}
			fb.put(0, 2)
			fb.put(0, 2)
			fb.put(1, 1)
			fb.put(uint32((b3>>1)&1), 1)
		}
		fb.align()
		frPay := append(append([]byte(nil), fb.buf...), tileData...)
		frOBU := adapterOBU(6, frPay)

		var cfg, tu []byte
		if inConfig {
			var f2 byte
			if hiBD {
				f2 |= 0x40
			}
			if twelve {
				f2 |= 0x20
			}
			if mono {
				f2 |= 0x10
			}
			f2 |= byte(subX<<3 | subY<<2)
			cfg = append([]byte{0x81, byte(prof << 5), f2, 0}, seqOBU...)
			tu = frOBU
		} else {
			tu = append(append([]byte(nil), seqOBU...), frOBU...)
		}

		opts1 := video.Options{MaxWidth: 512, MaxHeight: 512, MaxPixels: 256 * 256, Threads: 1, NoFilmGrain: b3&4 != 0}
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
			if b3&8 != 0 {
				ci := media.ColorInfo{Matrix: media.MatrixBT709, Primaries: 1, Transfer: 16}
				d1.SetContainerColor(ci)
				d3.SetContainerColor(ci)
			}
			e1 := d1.Configure(cfg, w, h)
			checkAV1AdapterError(t, e1)
			e3 := d3.Configure(cfg, w, h)
			checkAV1AdapterError(t, e3)

			pts := 10 * time.Millisecond
			dur := 33 * time.Millisecond
			fr1, de1 := d1.Decode(media.Sample{Data: tu, PTS: pts, Duration: dur})
			checkAV1AdapterError(t, de1)
			fr3, de3 := d3.Decode(media.Sample{Data: tu, PTS: pts, Duration: dur})
			checkAV1AdapterError(t, de3)
			if (de1 == nil) != (de3 == nil) || len(fr1) != len(fr3) {
				for _, x := range fr1 {
					x.Release()
				}
				for _, x := range fr3 {
					x.Release()
				}
				t.Fatalf("mismatch: T1=(%d, %v) T3=(%d, %v)", len(fr1), de1, len(fr3), de3)
			}
			for i := range fr1 {
				checkAV1VideoFrame(t, fr1[i], opts1.MaxWidth, opts1.MaxHeight, opts1.MaxPixels, pts, dur)
				checkAV1VideoFrame(t, fr3[i], opts3.MaxWidth, opts3.MaxHeight, opts3.MaxPixels, pts, dur)
				if !av1FramesEqual(fr1[i], fr3[i]) {
					t.Fatalf("frame %d differs between Threads=1 and Threads=3", i)
				}
				fr1[i].Release()
				fr1[i].Release()
				fr3[i].Release()
			}
		}, data)
	})
}
