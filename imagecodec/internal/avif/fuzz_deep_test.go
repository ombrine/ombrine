package avif

import (
	"strings"
	"testing"
	"time"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

type avifBitW struct {
	buf  []byte
	nbit int
}

func (w *avifBitW) put(v uint32, n int) {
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

func (w *avifBitW) trailing() {
	w.put(1, 1)
	for w.nbit%8 != 0 {
		w.put(0, 1)
	}
}

func avifLeb128(v int) []byte {
	var out []byte
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, c|0x80)
		} else {
			return append(out, c)
		}
	}
}

func avifOBU(typ int, payload []byte) []byte {
	out := []byte{byte(typ<<3 | 2)}
	out = append(out, avifLeb128(len(payload))...)
	return append(out, payload...)
}

// buildRealAV1Payload emits a compact valid AV1 still-image bitstream
// (sequence header + frame OBU) matching the declared format and dimensions,
// with fuzzed tile bytes, so the AVIF container fuzzer reaches the real AV1
// decoder, YUV->RGB conversion, alpha blending, grids, and transforms.
func buildRealAV1Payload(w, h, depth int, mono bool, subX, subY int, flags byte, tileData []byte) (seqOBU, frameOBU []byte) {
	profile := 0
	if !mono && subX == 0 && subY == 0 {
		profile = 1
	}
	if depth == 12 || (subX == 1 && subY == 0) {
		profile = 2
	}
	var sb avifBitW
	sb.put(uint32(profile), 3)
	sb.put(1, 1)  // still_picture
	sb.put(1, 1)  // reduced_still_picture_header
	sb.put(31, 5) // seq_level_idx[0]
	sb.put(15, 4) // frame_width_bits_minus_1
	sb.put(15, 4) // frame_height_bits_minus_1
	sb.put(uint32(w-1), 16)
	sb.put(uint32(h-1), 16)
	sb.put(uint32(flags&1), 1)      // use_128x128_superblock
	sb.put(uint32((flags>>1)&1), 1) // enable_filter_intra
	sb.put(uint32((flags>>2)&1), 1) // enable_intra_edge_filter
	useSuperres := (flags>>3)&1 != 0
	enableCdef := (flags>>4)&1 != 0
	enableLR := (flags>>5)&1 != 0
	filmGrain := (flags>>6)&1 != 0
	sb.put(uint32((flags>>3)&1), 1) // enable_superres
	sb.put(uint32((flags>>4)&1), 1) // enable_cdef
	sb.put(uint32((flags>>5)&1), 1) // enable_restoration

	// color_config()
	hiBD := depth > 8
	if hiBD {
		sb.put(1, 1)
	} else {
		sb.put(0, 1)
	}
	if profile == 2 && hiBD {
		if depth == 12 {
			sb.put(1, 1)
		} else {
			sb.put(0, 1)
		}
	}
	if profile != 1 {
		if mono {
			sb.put(1, 1)
		} else {
			sb.put(0, 1)
		}
	}
	sb.put(0, 1)                    // color_description_present_flag
	sb.put(uint32((flags>>7)&1), 1) // color_range
	if !mono {
		if profile == 2 && depth == 12 {
			sb.put(uint32(subX), 1)
			if subX != 0 {
				sb.put(uint32(subY), 1)
			}
		}
		if subX != 0 && subY != 0 {
			sb.put(0, 2) // chroma_sample_position
		}
		sb.put(0, 1) // separate_uv_delta_q
	}
	sb.put(uint32((flags>>6)&1), 1) // film_grain_params_present
	sb.trailing()
	seqOBU = avifOBU(1, sb.buf)

	// Frame header (reduced_still_picture_header = 1):
	// Spec 5.9.2 order: disable_cdf_update, allow_screen_content_tools,
	// frame_size (superres_params), render_size, [allow_intrabc], tile_info...
	var fb avifBitW
	fb.put(0, 1) // disable_cdf_update
	fb.put(0, 1) // allow_screen_content_tools
	if useSuperres {
		fb.put(1, 1) // use_superres
		fb.put(4, 3) // denom = 13
	}
	fb.put(0, 1) // render_and_frame_size_different
	// tile_info: uniform, 1x1 tile
	fb.put(1, 1) // uniform_tile_spacing_flag
	sbShift := 4
	if flags&1 != 0 {
		sbShift = 5
	}
	fw := w
	if useSuperres {
		fw = (w*8 + 13/2) / 13
	}
	miCols := 2 * ((fw + 7) >> 3)
	miRows := 2 * ((h + 7) >> 3)
	sbCols := (miCols + (1 << uint(sbShift)) - 1) >> uint(sbShift)
	sbRows := (miRows + (1 << uint(sbShift)) - 1) >> uint(sbShift)
	if sbCols > 1 {
		fb.put(0, 1) // stop increasing tile_cols_log2
	}
	if sbRows > 1 {
		fb.put(0, 1) // stop increasing tile_rows_log2
	}
	// quantization_params: base_q_idx = 0 (lossless) if len(tileData) is odd, else 20
	lossless := len(tileData)&1 == 1
	if lossless {
		fb.put(0, 8)
	} else {
		fb.put(20, 8)
	}
	fb.put(0, 1) // DeltaQYDc
	if !mono {
		fb.put(0, 1) // DeltaQUDc
		fb.put(0, 1) // DeltaQUAc
	}
	fb.put(0, 1) // using_qmatrix
	fb.put(0, 1) // segmentation_enabled
	if !lossless {
		fb.put(0, 1) // delta_q_present
		// loop_filter_params
		fb.put(4, 6)
		fb.put(4, 6)
		if !mono {
			fb.put(4, 6)
			fb.put(4, 6)
		}
		fb.put(0, 3) // sharpness
		fb.put(0, 1) // delta_enabled
		if enableCdef {
			fb.put(1, 2) // damping
			fb.put(0, 2) // cdef_bits = 0 (1 entry)
			fb.put(3, 4) // y pri
			fb.put(1, 2) // y sec
			if !mono {
				fb.put(2, 4)
				fb.put(1, 2)
			}
		}
		if enableLR {
			np := 3
			if mono {
				np = 1
			}
			for i := 0; i < np; i++ {
				fb.put(1, 2) // WIENER
			}
			fb.put(0, 1) // lr_unit_shift
			if !mono && subX != 0 && subY != 0 {
				fb.put(0, 1) // lr_uv_shift
			}
		}
		fb.put(0, 1) // tx_mode = LARGEST
	}
	fb.put(0, 1) // reduced_tx_set
	if filmGrain {
		fb.put(1, 1)       // apply_grain
		fb.put(0x1234, 16) // grain_seed
		fb.put(2, 4)       // num_y_points = 2
		fb.put(16, 8)
		fb.put(40, 8)
		fb.put(200, 8)
		fb.put(80, 8)
		if !mono {
			fb.put(1, 1) // chroma_scaling_from_luma
		}
		fb.put(0, 2) // grain_scaling_minus_8
		fb.put(0, 2) // ar_coeff_lag = 0
		if !mono {
			fb.put(128, 8) // cb luma coeff
			fb.put(128, 8) // cr luma coeff
		}
		fb.put(0, 2) // ar_coeff_shift_minus_6
		fb.put(0, 2) // grain_scale_shift
		fb.put(1, 1) // overlap_flag
		fb.put(0, 1) // clip_to_restricted_range
	}
	for fb.nbit%8 != 0 {
		fb.put(0, 1)
	}
	payload := append([]byte(nil), fb.buf...)
	if len(tileData) == 0 {
		tileData = []byte{0, 0, 0, 0}
	}
	payload = append(payload, tileData...)
	frameOBU = avifOBU(6, payload)
	return seqOBU, frameOBU
}

type avifCursor struct {
	b []byte
	p int
}

func (c *avifCursor) u8() byte {
	if c.p >= len(c.b) {
		return 0
	}
	v := c.b[c.p]
	c.p++
	return v
}

func (c *avifCursor) rest() []byte {
	if c.p >= len(c.b) {
		return nil
	}
	out := c.b[c.p:]
	c.p = len(c.b)
	return out
}

var avifEdgeDims = [][2]int{
	{1, 1}, {1, 2}, {2, 1}, {1, 17}, {17, 1}, {3, 5}, {7, 9}, {8, 8},
	{15, 17}, {32, 32}, {64, 64}, {65, 33}, {66, 66}, {126, 64}, {128, 64},
}

// FuzzAVIFStructured builds valid AVIF containers (single item, grid, alpha,
// premultiplied alpha, irot/imir/clap, nclx matrices, idat/multi-extent iloc,
// and avis sequence tracks) carrying REAL AV1 OBU bitstreams, checking Sniff,
// DecodeConfig, WorkingSet, Decode, and NoFancyUpsampling invariants.
func FuzzAVIFStructured(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{1, 4, 0x55, 0xaa, 0x10, 0x20, 0x30, 0x40, 0x50, 0x60})
	f.Add([]byte{2, 10, 0xff, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07})
	f.Add([]byte{3, 7, 0x42, 0x13, 0x37, 0x00, 0xff, 0x80, 0x7f})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 6 || len(data) > 64<<10 {
			return
		}
		c := &avifCursor{b: data}
		layout := c.u8() % 4 // 0=single, 1=single+alpha, 2=grid(+alpha), 3=avis track(+alpha)
		fmtByte := c.u8()
		av1Flags := c.u8()
		xform := c.u8()
		dimSel := c.u8()
		colrSel := c.u8()
		tileData := c.rest()

		depths := [3]int{8, 10, 12}
		depth := depths[int(fmtByte)%3]
		mono := (fmtByte>>2)&1 != 0
		subX, subY := 1, 1
		if !mono {
			switch (fmtByte >> 3) & 3 {
			case 0:
				subX, subY = 1, 1 // 4:2:0
			case 1:
				subX, subY = 0, 0 // 4:4:4
			case 2:
				subX, subY = 1, 0 // 4:2:2
			default:
				subX, subY = 1, 1
			}
		}
		d := avifEdgeDims[int(dimSel)%len(avifEdgeDims)]
		w, h := d[0], d[1]

		matrices := []int{0, 1, 2, 4, 5, 6, 7, 8, 9, 10}
		mc := matrices[int(colrSel)%len(matrices)]
		fullRange := colrSel&0x80 != 0
		configInAv1C := fmtByte&0x80 != 0

		makeAV1 := func(pw, ph, pdepth int, pmono bool, psx, psy int, f byte, td []byte) (av1c []byte, payload []byte) {
			seq, fr := buildRealAV1Payload(pw, ph, pdepth, pmono, psx, psy, f, td)
			if configInAv1C {
				return pAv1C(pdepth, pmono, psx, psy, seq), fr
			}
			return pAv1C(pdepth, pmono, psx, psy, nil), append(seq, fr...)
		}

		var props []tProp
		if xform&1 != 0 {
			props = append(props, ess(pIrot(int((xform>>1)&3))))
		}
		if xform&8 != 0 {
			props = append(props, ess(pImir(int((xform>>4)&1))))
		}
		if xform&32 != 0 && w >= 2 && h >= 2 {
			props = append(props, ess(pClap(w-1, 1, h-1, 1, 0, 1, 0, 1)))
		}
		if colrSel&0x40 != 0 {
			props = append(props, opt(pNclx(1, 13, mc, fullRange)))
		}

		var fileBytes []byte
		switch layout {
		case 0: // single av01 item
			av1c, pay := makeAV1(w, h, depth, mono, subX, subY, av1Flags, tileData)
			ip := append([]tProp{opt(pIspe(w, h)), ess(av1c)}, props...)
			tf := tFile{
				primary: 1,
				items: []tItem{{
					id: 1, typ: "av01", data: pay,
					idat:  fmtByte&0x20 != 0,
					split: 1 + int((fmtByte>>6)&1),
					props: ip,
				}},
			}
			fileBytes = tf.build()
		case 1: // single av01 + alpha auxl
			half := len(tileData) / 2
			av1c, pay := makeAV1(w, h, depth, mono, subX, subY, av1Flags, tileData[:half])
			aDepth := depths[int(xform>>6)%3]
			aAv1c, aPay := makeAV1(w, h, aDepth, true, 1, 1, av1Flags&0x3f, tileData[half:])
			ip := append([]tProp{opt(pIspe(w, h)), ess(av1c)}, props...)
			ap := []tProp{opt(pIspe(w, h)), ess(aAv1c), opt(pAuxC("urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"))}
			refs := []tRef{{"auxl", 2, []int{1}}}
			if xform&64 != 0 {
				refs = append(refs, tRef{"prem", 1, []int{2}})
			}
			tf := tFile{
				primary: 1,
				items: []tItem{
					{id: 1, typ: "av01", data: pay, props: ip},
					{id: 2, typ: "av01", data: aPay, props: ap},
				},
				refs: refs,
			}
			fileBytes = tf.build()
		case 2: // 1x2 grid (64x64 tiles) + optional per-tile alpha
			gw, gh := 126, 64
			if !mono && (subX == 1 || subY == 1) {
				gw, gh = 126, 64 // even
			}
			av1c, pay := makeAV1(64, 64, depth, mono, subX, subY, av1Flags, tileData)
			gp := append([]tProp{opt(pIspe(gw, gh))}, props...)
			items := []tItem{
				{id: 1, typ: "grid", data: gridData(1, 2, gw, gh), idat: true, props: gp},
				{id: 2, typ: "av01", data: pay, props: []tProp{opt(pIspe(64, 64)), ess(av1c)}},
				{id: 3, typ: "av01", data: pay, props: []tProp{opt(pIspe(64, 64)), ess(av1c)}},
			}
			refs := []tRef{{"dimg", 1, []int{2, 3}}}
			if xform&64 != 0 {
				aAv1c, aPay := makeAV1(64, 64, 8, true, 1, 1, 0, tileData)
				ap := []tProp{opt(pIspe(64, 64)), ess(aAv1c), opt(pAuxC("urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"))}
				items = append(items,
					tItem{id: 4, typ: "av01", data: aPay, props: ap},
					tItem{id: 5, typ: "av01", data: aPay, props: ap},
				)
				refs = append(refs, tRef{"auxl", 4, []int{2}}, tRef{"auxl", 5, []int{3}})
			}
			fileBytes = tFile{primary: 1, items: items, refs: refs}.build()
		default: // avis sequence track with real AV1 payload
			av1c, pay := makeAV1(w, h, depth, mono, subX, subY, av1Flags, tileData)
			entry := mkbox("av01", make([]byte, 6), be16(1), make([]byte, 16), be16(w), be16(h),
				make([]byte, 4+4+4+2+32+2+2), cat(av1c, pNclx(1, 13, mc, fullRange)))
			buildMoov := func(off int) []byte {
				stbl := mkbox("stbl",
					mkfull("stsd", 0, 0, be32(1), entry),
					mkfull("stsc", 0, 0, be32(1), be32(1), be32(1), be32(1)),
					mkfull("stsz", 0, 0, be32(0), be32(1), be32(len(pay))),
					mkfull("stco", 0, 0, be32(1), be32(off)))
				tkhd := mkfull("tkhd", 0, 0, be32(0), be32(0), be32(1), be32(0), be32(0), make([]byte, 8+8+36), be32(w<<16), be32(h<<16))
				hdlr := mkfull("hdlr", 0, 0, be32(0), []byte("pict"), make([]byte, 12), []byte{0})
				trak := mkbox("trak", tkhd, mkbox("mdia", mkfull("mdhd", 0, 0, make([]byte, 20)), hdlr, mkbox("minf", stbl)))
				return mkbox("moov", mkfull("mvhd", 0, 0, make([]byte, 96)), trak)
			}
			ftyp := mkbox("ftyp", []byte("avis"), be32(0), []byte("avismsf1miaf"))
			moov0 := buildMoov(0)
			off := len(ftyp) + len(moov0) + 8
			fileBytes = cat(ftyp, buildMoov(off), mkbox("mdat", pay))
		}

		o := common.Options{
			Limits: common.Limits{MaxWidth: 512, MaxHeight: 512, MaxPixels: 1 << 16},
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  2 * time.Second,
			Alloc: 64 << 20,
			Hang:  15 * time.Second,
		}, func() {
			if !Sniff(fileBytes) {
				t.Fatalf("Sniff returned false on structured AVIF (layout=%d)", layout)
			}
			_, werr := WorkingSet(fileBytes, o)
			if werr != nil && strings.Contains(werr.Error(), "internal error") {
				t.Fatalf("WorkingSet internal error: %v", werr)
			}
			checkResult(t, fileBytes, o)
			// Also check NoFancyUpsampling path.
			o2 := o
			o2.NoFancyUpsampling = true
			checkResult(t, fileBytes, o2)
		}, data)
	})
}
