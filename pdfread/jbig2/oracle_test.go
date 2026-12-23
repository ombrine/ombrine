package jbig2

// Development check against independent JBIG2 decoders: with
// JBIG2_ORACLE_DIR set, TestExportOracleCorpus writes one PDF per case
// (the stream wrapped in a JBIG2Decode image XObject, rendered 1:1 at
// 72 dpi) plus the expected bitmap as PBM, for comparison with e.g.
//
//	pdftoppm -r 72 -mono case.pdf out && cmp ...
//	gs -q -dNOPAUSE -dBATCH -sDEVICE=pbmraw -r72 -o out.pbm case.pdf
//
// It is skipped in normal test runs.

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type oracleCase struct {
	name          string
	data, globals []byte
	want          *bitmap
}

func oracleCorpus() []oracleCase {
	r := rand.New(rand.NewSource(99))
	var cs []oracleCase
	add := func(name string, data, globals []byte, want *bitmap) {
		cs = append(cs, oracleCase{name, data, globals, want})
	}
	// Generic regions.
	for tmpl := 0; tmpl < 4; tmpl++ {
		for _, tp := range []bool{false, true} {
			for ati, at := range [][4]atPixel{nominalAT[tmpl], customAT[tmpl]} {
				src := textLikeBM(r, 203, 101)
				noise := randomBM(r, 203, 40, 0.5)
				refCompose(src, noise, 0, 61, opOR)
				data := pageSegs(203, 101, 0, segW{num: 1, typ: segImmediateLLGeneric, page: 1,
					data: genericRegionData(src, 0, 0, opOR, tmpl, tp, at)})
				add(fmt.Sprintf("generic_t%d_tp%v_at%d", tmpl, tp, ati), data, nil, src)
			}
		}
	}
	// Composition operators and default pixel.
	for op := 0; op <= opREPLACE; op++ {
		pw, ph := 90, 60
		want := newBM(pw, ph)
		want.fill(op & 1)
		var regs []segW
		for i := 0; i < 4; i++ {
			src := textLikeBM(r, r.Intn(50)+10, r.Intn(30)+10)
			x, y := r.Intn(pw-10), r.Intn(ph-10)
			refCompose(want, src, x, y, op)
			regs = append(regs, segW{num: uint32(1 + i), typ: segImmediateGeneric, page: 1,
				data: genericRegionData(src, x, y, byte(op), i%4, i%2 == 0, nominalAT[i%4])})
		}
		add(fmt.Sprintf("compose_op%d", op), pageSegs(pw, ph, byte(op&1)<<2|0x40, regs...), nil, want)
	}
	// Striped page of unknown height with an unknown-length region.
	{
		pw := 77
		want := newBM(pw, 50)
		segs := []segW{{num: 0, typ: segPageInfo, page: 1, data: pageInfo(uint32(pw), 0xffffffff, 0, 0x8000|16)}}
		for i := 0; i < 3; i++ {
			src := textLikeBM(r, pw, 16)
			refCompose(want, src, 0, i*16, opOR)
			segs = append(segs, segW{num: uint32(1 + 2*i), typ: segImmediateGeneric, page: 1, unknownLen: i == 1,
				data: append(genericRegionData(src, 0, i*16, opOR, 0, true, nominalAT[0]), put32(nil, 16)...)})
			segs = append(segs, segW{num: uint32(2 + 2*i), typ: segEndOfStripe, page: 1, data: put32(nil, uint32(i*16+15))})
		}
		segs = append(segs, segW{num: 20, typ: segEndOfStripe, page: 1, data: put32(nil, 49)},
			segW{num: 21, typ: segEndOfPage, page: 1})
		add("striped", buildSegments(segs), nil, want)
	}
	// Symbol dictionaries and text regions.
	for trial := 0; trial < 16; trial++ {
		huff := trial%2 == 1
		g := glyphs(r, r.Intn(40)+5)
		sortGlyphs(g)
		tmpl := trial / 2 % 4
		o := textOpts{huff: huff, corner: trial / 2 % 4, transposed: trial/8 == 1, logStrips: trial % 3,
			dsOffset: trial%7 - 3, combOp: trial % 4, defPixel: trial / 4 % 2}
		pw, ph := 200, 120
		var insts []inst
		for i := 0; i < 150; i++ {
			insts = append(insts, inst{id: r.Intn(len(g)), x: r.Intn(pw+20) - 10, y: r.Intn(ph+20) - 10})
		}
		want := renderInstances(pw, ph, g, insts, o)
		dict := symbolDictData(g, 0, allTrue(len(g)), huff, tmpl, nominalAT[tmpl])
		text := textRegionData(pw, ph, 0, 0, opREPLACE, g, insts, o)
		globals := buildSegments([]segW{{num: 1, typ: segSymbolDict, data: dict}})
		data := pageSegs(pw, ph, 0, segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text})
		add(fmt.Sprintf("text_%02d_huff%v_c%d_tr%v_s%d", trial, huff, o.corner, o.transposed, o.logStrips), data, globals, want)
	}
	// Text regions with refined instances.
	for trial := 0; trial < 4; trial++ {
		huff := trial%2 == 1
		g := glyphs(r, 20)
		sortGlyphs(g)
		o := textOpts{huff: huff, refine: true, rtemplate: trial / 2, corner: cornerTopLeft,
			rat: [2]atPixel{{-1, -1}, {-1, -1}}}
		pw, ph := 150, 100
		var insts []inst
		for i := 0; i < 80; i++ {
			in := inst{id: r.Intn(len(g)), x: r.Intn(pw), y: r.Intn(ph)}
			if r.Intn(2) == 0 {
				in.refined = perturb(r, g[in.id])
				in.rdx, in.rdy = r.Intn(3)-1, r.Intn(3)-1
			}
			insts = append(insts, in)
		}
		want := renderInstances(pw, ph, g, insts, o)
		dict := symbolDictData(g, 0, allTrue(len(g)), false, 0, nominalAT[0])
		text := textRegionData(pw, ph, 0, 0, opOR, g, insts, o)
		data := pageSegs(pw, ph, 0,
			segW{num: 1, typ: segSymbolDict, page: 1, data: dict},
			segW{num: 2, typ: segImmediateText, page: 1, refs: []uint32{1}, data: text})
		add(fmt.Sprintf("textrefine_%d_huff%v_rt%d", trial, huff, o.rtemplate), data, nil, want)
	}
	// Refinement/aggregate symbol dictionaries.
	for rt := 0; rt < 2; rt++ {
		g := glyphs(r, 6)
		sortGlyphs(g)
		var items []refaggItem
		for i := 0; i < 3; i++ {
			items = append(items, refaggItem{ref: i, bm: perturb(r, g[i]), rdx: r.Intn(3) - 1})
		}
		a, b := g[3], g[4]
		w, h := a.w+b.w+1, a.h
		if b.h > h {
			h = b.h
		}
		agg := []inst{{id: 3, x: 0, y: 0}, {id: 4, x: a.w + 1, y: 0}, {id: 6, x: 1, y: 1, refined: perturb(r, g[0])}}
		bm := renderInstances(w, h, append(append([]*bitmap(nil), g...), items[0].bm), agg, textOpts{})
		items = append(items, refaggItem{bm: bm, insts: agg}, refaggItem{ref: 9, bm: perturb(r, bm)})
		dictA := symbolDictData(g, 0, allTrue(len(g)), false, 0, nominalAT[0])
		dictB, newSyms := refaggDictData(len(g), g, items, rt)
		pw, ph := 120, 60
		var insts []inst
		for i := 0; i < 40; i++ {
			insts = append(insts, inst{id: r.Intn(len(newSyms)), x: r.Intn(pw), y: r.Intn(ph)})
		}
		want := renderInstances(pw, ph, newSyms, insts, textOpts{})
		text := textRegionData(pw, ph, 0, 0, opOR, newSyms, insts, textOpts{})
		data := pageSegs(pw, ph, 0,
			segW{num: 1, typ: segSymbolDict, page: 1, data: dictA},
			segW{num: 2, typ: segSymbolDict, page: 1, refs: []uint32{1}, data: dictB},
			segW{num: 3, typ: segImmediateText, page: 1, refs: []uint32{2}, data: text})
		add(fmt.Sprintf("refagg_rt%d", rt), data, nil, want)
	}
	// Generic refinement regions.
	for rt := 0; rt < 2; rt++ {
		for _, tpgron := range []bool{false, true} {
			pw, ph := 70, 50
			base := textLikeBM(r, 60, 40)
			refined := newBM(60, 40)
			refCompose(refined, perturb(r, base), 0, 0, opREPLACE)
			p := refineParams{w: 60, h: 40, template: rt, ref: base, tpgron: tpgron, at: [2]atPixel{{-1, -1}, {-1, -1}}}
			e := newMQEnc()
			encodeRefine(e, make([]byte, refineContextSize[rt]), refined, &p)
			rdata := regionInfoBytes(60, 40, 5, 3, opREPLACE)
			flags := byte(rt)
			if tpgron {
				flags |= 2
			}
			rdata = append(rdata, flags)
			if rt == 0 {
				rdata = append(rdata, 0xff, 0xff, 0xff, 0xff)
			}
			rdata = append(rdata, e.finish()...)
			want := newBM(pw, ph)
			refCompose(want, refined, 5, 3, opREPLACE)
			data := pageSegs(pw, ph, 0x40,
				segW{num: 1, typ: segIntermediateGeneric, page: 1, data: genericRegionData(base, 5, 3, opOR, 0, false, nominalAT[0])},
				segW{num: 2, typ: segImmediateRefine, page: 1, refs: []uint32{1}, data: rdata})
			add(fmt.Sprintf("refine_rt%d_tp%v_inter", rt, tpgron), data, nil, want)
			data = pageSegs(pw, ph, 0x40,
				segW{num: 1, typ: segImmediateGeneric, page: 1, data: genericRegionData(base, 5, 3, opOR, 0, false, nominalAT[0])},
				segW{num: 2, typ: segImmediateLLRefine, page: 1, data: rdata})
			add(fmt.Sprintf("refine_rt%d_tp%v_page", rt, tpgron), data, nil, want)
		}
	}
	cs = append(cs, userTableCase(r))
	// Halftones.
	hcases := []struct {
		pw, ph, npats, gw, gh int
		gx, gy                int32
		rx, ry                int
		skip                  bool
		op, def               int
	}{
		{4, 4, 16, 20, 15, 0, 0, 4 << 8, 0, false, opOR, 0},
		{3, 5, 7, 30, 20, -300, 200, 3 << 8, 1 << 8, true, opXOR, 1},
		{2, 2, 2, 50, 40, 100, -50, 362, 362, true, opOR, 0},
		{8, 8, 33, 12, 9, 512, 512, 7 << 8, 2 << 8, false, opAND, 1},
	}
	for i, c := range hcases {
		rw, rh := 80, 60
		dict, region, _, want := halftoneData(r, c.pw, c.ph, c.npats, c.gw, c.gh, c.gx, c.gy, c.rx, c.ry, i%4, c.skip, c.op, c.def, rw, rh)
		data := pageSegs(rw, rh, 0,
			segW{num: 1, typ: segPatternDict, page: 1, data: dict},
			segW{num: 2, typ: segImmediateHalf, page: 1, refs: []uint32{1}, data: region})
		add(fmt.Sprintf("halftone_%d", i), data, nil, want)
	}
	if os.Getenv("JBIG2_ORACLE_DIAG") != "" {
		cs = append(cs, diagCorpus(r)...)
	}
	return cs
}

// diagCorpus holds cases used to investigate disagreements.
func diagCorpus(r *rand.Rand) []oracleCase {
	var cs []oracleCase
	full := os.Getenv("JBIG2_SLTP_FULL") // "0" or "1": try every context of that template
	for rt := 0; rt < 2; rt++ {
		save := refineSLTP[rt]
		n := 13 - 3*rt
		if full != "" {
			if full != fmt.Sprint(rt) {
				continue
			}
			n = refineContextSize[rt]
		}
		for bit := 0; bit < n; bit++ {
			refineSLTP[rt] = 1 << uint(bit)
			if full != "" {
				refineSLTP[rt] = bit
			}
			base := textLikeBM(r, 60, 40)
			refined := newBM(60, 40)
			refCompose(refined, perturb(r, base), 0, 0, opREPLACE)
			p := refineParams{w: 60, h: 40, template: rt, ref: base, tpgron: true, at: [2]atPixel{{-1, -1}, {-1, -1}}}
			e := newMQEnc()
			encodeRefine(e, make([]byte, refineContextSize[rt]), refined, &p)
			rdata := regionInfoBytes(60, 40, 0, 0, opREPLACE)
			rdata = append(rdata, byte(rt)|2)
			if rt == 0 {
				rdata = append(rdata, 0xff, 0xff, 0xff, 0xff)
			}
			rdata = append(rdata, e.finish()...)
			data := pageSegs(60, 40, 0x40,
				segW{num: 1, typ: segIntermediateGeneric, page: 1, data: genericRegionData(base, 0, 0, opOR, 0, false, nominalAT[0])},
				segW{num: 2, typ: segImmediateRefine, page: 1, refs: []uint32{1}, data: rdata})
			cs = append(cs, oracleCase{fmt.Sprintf("sltp_rt%d_b%04d", rt, bit), data, nil, refined})
		}
		refineSLTP[rt] = save
	}
	// Page refinement at the origin, with and without TPGRON.
	for rt := 0; rt < 2; rt++ {
		for _, tp := range []bool{false, true} {
			base := textLikeBM(r, 60, 40)
			refined := newBM(60, 40)
			refCompose(refined, perturb(r, base), 0, 0, opREPLACE)
			p := refineParams{w: 60, h: 40, template: rt, ref: base, tpgron: tp, at: [2]atPixel{{-1, -1}, {-1, -1}}}
			e := newMQEnc()
			encodeRefine(e, make([]byte, refineContextSize[rt]), refined, &p)
			rdata := regionInfoBytes(60, 40, 0, 0, opREPLACE)
			flags := byte(rt)
			if tp {
				flags |= 2
			}
			rdata = append(rdata, flags)
			if rt == 0 {
				rdata = append(rdata, 0xff, 0xff, 0xff, 0xff)
			}
			rdata = append(rdata, e.finish()...)
			data := pageSegs(60, 40, 0x40,
				segW{num: 1, typ: segImmediateGeneric, page: 1, data: genericRegionData(base, 0, 0, opOR, 0, false, nominalAT[0])},
				segW{num: 2, typ: segImmediateLLRefine, page: 1, data: rdata})
			cs = append(cs, oracleCase{fmt.Sprintf("refpage00_rt%d_tp%v", rt, tp), data, nil, refined})
		}
	}
	// Halftone variants.
	for i, c := range []struct{ tmpl, op, def, npats int }{
		{1, opOR, 0, 16}, {3, opOR, 0, 16}, {0, opXOR, 0, 16}, {0, opOR, 1, 16}, {0, opAND, 1, 16},
		{0, opOR, 0, 7}, {0, opOR, 0, 33}, {2, opOR, 0, 16},
	} {
		rw, rh := 80, 60
		dict, region, _, want := halftoneData(r, 4, 4, c.npats, 20, 15, 0, 0, 4<<8, 0, c.tmpl, false, c.op, c.def, rw, rh)
		data := pageSegs(rw, rh, 0,
			segW{num: 1, typ: segPatternDict, page: 1, data: dict},
			segW{num: 2, typ: segImmediateHalf, page: 1, refs: []uint32{1}, data: region})
		cs = append(cs, oracleCase{fmt.Sprintf("diaght_%d_t%d_op%d_d%d_n%d", i, c.tmpl, c.op, c.def, c.npats), data, nil, want})
	}
	return cs
}

// pdfWrap embeds a JBIG2 stream as a full-page image.
func pdfWrap(w, h int, data, globals []byte) []byte {
	var b bytes.Buffer
	var offs []int
	obj := func(body string, stream []byte) {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s", len(offs), body)
		if stream != nil {
			b.WriteString("\nstream\n")
			b.Write(stream)
			b.WriteString("\nendstream")
		}
		b.WriteString("\nendobj\n")
	}
	b.WriteString("%PDF-1.5\n%\xe2\xe3\xcf\xd3\n")
	content := fmt.Sprintf("q %d 0 0 %d 0 0 cm /Im0 Do Q", w, h)
	parms := ""
	if globals != nil {
		parms = "/DecodeParms << /JBIG2Globals 6 0 R >> "
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>", nil)
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>", nil)
	obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Resources << /XObject << /Im0 4 0 R >> >> /Contents 5 0 R >>", w, h), nil)
	obj(fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /JBIG2Decode %s/Length %d >>", w, h, parms, len(data)), data)
	obj(fmt.Sprintf("<< /Length %d >>", len(content)), []byte(content))
	if globals != nil {
		obj(fmt.Sprintf("<< /Length %d >>", len(globals)), globals)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return b.Bytes()
}

func pbm(b *bitmap) []byte {
	c := *b
	c.data = append([]byte(nil), b.data...)
	c.clearPadding()
	return append([]byte(fmt.Sprintf("P4\n%d %d\n", b.w, b.h)), c.data...)
}

func TestExportOracleCorpus(t *testing.T) {
	dir := os.Getenv("JBIG2_ORACLE_DIR")
	if dir == "" {
		t.Skip("JBIG2_ORACLE_DIR not set")
	}
	for _, c := range append(oracleCorpus(), mmrCorpus(t)...) {
		// Our own decoder must agree first.
		w, h, bits, err := Decode(c.data, c.globals, Options{})
		if (err != nil || !bmEqual(c.want, w, h, bits)) && !strings.HasPrefix(c.name, "sltp") {
			t.Errorf("%s: self-check failed: %v", c.name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, c.name+".pdf"), pdfWrap(c.want.w, c.want.h, c.data, c.globals), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, c.name+".want.pbm"), pbm(c.want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestExportFiles converts stand-alone JBIG2 files in JBIG2_FILES_DIR
// (sequential organisation) to PDFs embedding their first page, next to
// this decoder's rendering (*.want.pbm), for comparison with other decoders.
func TestExportFiles(t *testing.T) {
	dir := os.Getenv("JBIG2_FILES_DIR")
	if dir == "" {
		t.Skip("JBIG2_FILES_DIR not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jb2"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		w, h, bits, err := Decode(data, nil, Options{})
		t.Logf("%s: %dx%d err=%v in %v", filepath.Base(f), w, h, err, time.Since(start))
		if bits == nil || len(data) < 9 || data[8]&1 == 0 {
			continue
		}
		pos := 9
		if data[8]&2 == 0 {
			pos += 4
		}
		// Keep the global segments and those of the first page.
		var out []byte
		page := uint32(0)
		for pos < len(data) {
			s, n, length, err := parseHeader(data[pos:])
			if err != nil || length == 0xffffffff || int64(pos+n)+int64(length) > int64(len(data)) {
				break
			}
			if page == 0 {
				page = s.page
			}
			if s.page == 0 || s.page == page {
				out = append(out, data[pos:pos+n+int(length)]...)
			}
			pos += n + int(length)
			if s.typ == segEndOfPage && s.page == page {
				break
			}
		}
		base := strings.TrimSuffix(f, ".jb2")
		b := &bitmap{w: w, h: h, stride: (w + 7) / 8, data: bits}
		os.WriteFile(base+".want.pbm", pbm(b), 0o644)
		os.WriteFile(base+".pdf", pdfWrap(w, h, out, nil), 0o644)
	}
}
