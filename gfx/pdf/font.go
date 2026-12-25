package pdf

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/gfx"
	"browser/gfx/text"
	"browser/gfx/text/sfnt"
	"browser/internal/geom"
)

// Fonts: faces whose program we can subset become Type 0 fonts with a
// CIDFontType2 (TrueType) or CIDFontType0 (CFF) descendant, Identity-H
// encoding and CID = glyph ID; others (variable instances, fonts whose
// license forbids embedding, color and unknown faces) become Type 3 fonts
// drawn from the face's outlines. Every font gets a ToUnicode CMap.

type fontKind uint8

const (
	kindTrueType fontKind = iota + 1
	kindCFF
	kindType3
)

type fontKey struct {
	key  uint64
	inst bool
}

type glyphInfo struct {
	w    int    // advance, 1/1000 em
	uni  string // text for ToUnicode ("" unknown)
	code int    // Type 3: code in its sub-font
	sub  int    // Type 3: sub-font index
}

type font struct {
	kind  fontKind
	ref   ref // Type0 dict (or first Type 3 font)
	face  text.Face
	prog  text.FontProgram
	used  map[uint16]*glyphInfo
	order []uint16 // Type 3: glyphs in code order
	t3    []ref    // Type 3 sub-fonts (256 codes each)
	cff   []byte   // CFF table (kindCFF)
	noEmb map[uint16]bool
	// seacInfo: parsed charstrings for the seac check (kindCFF)
	seacInfo *seacInfo
}

const maxGlyphsPerFont = 65535

// fontFor returns the PDF font of glyph face f, creating it on first use.
func (d *Document) fontFor(f text.Face) *font {
	base := text.BaseFace(f)
	prog, ok := text.FontProgramOf(f)
	k := fontKey{key: prog.Key, inst: prog.Instance}
	if !ok {
		// faces without an sfnt program: one Type 3 font per face ID
		k = fontKey{key: base.ID(), inst: true}
	}
	if ft, ok := d.fonts[k]; ok {
		return ft
	}
	if len(d.fontList) >= maxFonts {
		return nil
	}
	ft := &font{face: base, prog: prog, used: map[uint16]*glyphInfo{}}
	ft.kind = kindType3
	if ok && !prog.Instance && !prog.Color && embeddable(prog.Font) {
		switch prog.Font.OutlineFormat() {
		case sfnt.OutlineGlyf:
			if _, err := SubsetTrueType(prog.Font, map[uint16]bool{}); err == nil {
				ft.kind = kindTrueType
			}
		case sfnt.OutlineCFF:
			if c := cffOf(prog.Font); c != nil {
				if _, err := SubsetCFF(c, map[uint16]bool{}); err == nil {
					ft.kind, ft.cff = kindCFF, c
				}
			}
		}
	}
	ft.ref = d.alloc()
	if ft.ref == 0 {
		return nil
	}
	if ft.kind == kindType3 {
		ft.t3 = []ref{ft.ref}
	}
	d.fonts[k] = ft
	d.fontList = append(d.fontList, ft)
	return ft
}

// embeddable reports whether the font's license allows embedding
// (OS/2 fsType: restricted license and bitmap-only embedding are not).
func embeddable(f *sfnt.Font) bool {
	if os2 := f.OS2(); os2 != nil {
		t := os2.FsType
		if t&0x000f == 0x0002 || t&0x0200 != 0 {
			return false
		}
	}
	return true
}

// glyph registers glyph g (with its text) and returns its info, or nil
// when the font is full.
func (ft *font) glyph(d *Document, g uint16, uni string) *glyphInfo {
	gi := ft.used[g]
	if gi == nil {
		if len(ft.used) >= maxGlyphsPerFont {
			return nil
		}
		adv := ft.face.Advance(text.GlyphID(g))
		if !finite(adv) || math.Abs(adv) > 100 {
			adv = 0
		}
		gi = &glyphInfo{w: int(math.Round(adv * 1000))}
		if ft.kind == kindType3 {
			n := len(ft.order)
			gi.sub, gi.code = n/256, n%256
			if gi.sub >= len(ft.t3) {
				r := d.alloc()
				if r == 0 {
					return nil
				}
				ft.t3 = append(ft.t3, r)
			}
			ft.order = append(ft.order, g)
		}
		if ft.kind == kindCFF && g != 0 {
			// seac glyphs cannot be converted: drawn as outlines
			if ft.seac(g) {
				if ft.noEmb == nil {
					ft.noEmb = map[uint16]bool{}
				}
				ft.noEmb[g] = true
			}
		}
		ft.used[g] = gi
	}
	if gi.uni == "" && uni != "" && g != 0 { // .notdef stands for many characters
		gi.uni = uni
	}
	return gi
}

func (ft *font) seac(g uint16) bool {
	if ft.seacInfo == nil {
		ft.seacInfo = parseSeacInfo(ft.cff)
	}
	si := ft.seacInfo
	if si.cid || int(g) >= len(si.cs) {
		return false
	}
	return usesSeac(si.cs[g], si.gsubrs, si.lsubrs)
}

// resName returns the resource name of the font (Type 3: of sub-font i).
func (ft *font) resName(i int) (string, ref) {
	r := ft.ref
	if ft.kind == kindType3 && i < len(ft.t3) {
		r = ft.t3[i]
	}
	return fmt.Sprintf("F%d", r), r
}

// ---- drawing ----

// DrawGlyphs implements text.GlyphSink.
func (p *Page) DrawGlyphs(run text.ShapedRun, src string, origin geom.Point, paint gfx.Paint, stroke *gfx.StrokeStyle, st *gfx.VectorState) bool {
	if len(run) == 0 {
		return true
	}
	if stroke != nil && !(stroke.Width > 0 && finite(stroke.Width)) {
		return true
	}
	ok := true
	p.op(st, func(s *stream) {
		if shadowActive(st.Shadow) {
			var tb geom.Rect
			if len(run) > 0 {
				minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
				for _, g := range run {
					sz := g.Size
					if !(sz > 0) {
						continue
					}
					x0 := origin.X + g.X - sz
					x1 := origin.X + g.X + math.Max(g.Advance, sz) + sz
					y0 := origin.Y + g.Y - 2*sz
					y1 := origin.Y + g.Y + sz
					minX, minY = math.Min(minX, x0), math.Min(minY, y0)
					maxX, maxY = math.Max(maxX, x1), math.Max(maxY, y1)
				}
				if finite(minX) && finite(maxX) {
					if stroke != nil {
						pad := stroke.Width * math.Max(1, stroke.MiterLimit)
						minX, minY, maxX, maxY = minX-pad, minY-pad, maxX+pad, maxY+pad
					}
					tb = st.CTM.TransformRect(geom.Rect{Min: geom.Pt(minX, minY), Max: geom.Pt(maxX, maxY)})
				}
			}
			p.shadow(s, st, tb, func(c *gfx.Canvas) {
				if stroke != nil {
					text.StrokeText(c, run, origin, *stroke, paint)
				} else {
					text.DrawText(c, run, origin, paint)
				}
			})
		}
		ok = p.drawText(s, run, src, origin, paint, stroke, st)
	})
	return ok
}

// texts assigns the source text of each glyph (by cluster) for ToUnicode.
func texts(run text.ShapedRun, src string) []string {
	out := make([]string, len(run))
	if src == "" || len(src) > 1<<20 {
		return out
	}
	cl := make([]int, 0, len(run))
	for _, g := range run {
		if g.Cluster >= 0 && g.Cluster < len(src) {
			cl = append(cl, g.Cluster)
		}
	}
	sort.Ints(cl)
	seen := map[int]bool{}
	for i, g := range run {
		c := g.Cluster
		if c < 0 || c >= len(src) || seen[c] {
			continue
		}
		seen[c] = true
		j := sort.SearchInts(cl, c+1)
		end := len(src)
		bounded := j < len(cl)
		if bounded {
			end = cl[j]
		}
		t := src[c:end]
		if !bounded {
			// last cluster: one character and its combining marks
			r, n := utf8.DecodeRuneInString(t)
			k := n
			for k < len(t) {
				r2, n2 := utf8.DecodeRuneInString(t[k:])
				if !unicode.Is(unicode.Mn, r2) && r2 != 0x200d && !(r2 >= 0xfe00 && r2 <= 0xfe0f) {
					break
				}
				k += n2
			}
			_ = r
			t = t[:k]
		}
		if utf8.RuneCountInString(t) > 8 || !utf8.ValidString(t) {
			continue
		}
		out[i] = t
	}
	return out
}

type textSeg struct {
	ft    *font
	sub   int
	size  float64
	y     float64
	bold  bool
	obl   bool
	invis bool // invisible text (Tr 3) over glyphs drawn as outlines
}

func (p *Page) drawText(s *stream, run text.ShapedRun, src string, origin geom.Point, paint gfx.Paint, stroke *gfx.StrokeStyle, st *gfx.VectorState) bool {
	d := p.d
	if !finite(origin.X) || !finite(origin.Y) {
		return true
	}
	col, solid := solidColor(paint)
	if solid && col.A == 0 {
		return true
	}
	uni := texts(run, src)
	// glyphs drawn as outlines (not embeddable in their font)
	var outline text.ShapedRun
	type item struct {
		seg  textSeg
		x    float64
		gi   *glyphInfo
		gid  uint16
		face text.Face
	}
	items := make([]item, 0, len(run))
	minX, maxX := math.Inf(1), math.Inf(-1)
	maxSize := 0.0
	minY, maxY := math.Inf(1), math.Inf(-1)
	for i, g := range run {
		if g.Face == nil || !finite(g.Size) || g.Size <= 0 || g.Size > 1e5 || !finite(g.X+g.XOffset+g.Y+g.YOffset) {
			continue
		}
		prog, _ := text.FontProgramOf(g.Face)
		if prog.Invisible {
			continue
		}
		ft := d.fontFor(g.Face)
		if ft == nil || g.ID > 0xffff {
			outline = append(outline, g)
			continue
		}
		gi := ft.glyph(d, uint16(g.ID), uni[i])
		if gi == nil {
			outline = append(outline, g)
			continue
		}
		invis := false
		if ft.noEmb[uint16(g.ID)] {
			// drawn as outlines, plus invisible text for extraction
			outline = append(outline, g)
			invis = true
		}
		x := origin.X + g.X + g.XOffset
		y := origin.Y + g.Y + g.YOffset
		items = append(items, item{seg: textSeg{ft: ft, sub: gi.sub, size: g.Size, y: y, bold: prog.Bold, obl: prog.Oblique, invis: invis}, x: x, gi: gi, gid: uint16(g.ID), face: g.Face})
		minX, maxX = math.Min(minX, x), math.Max(maxX, x+g.Size*float64(gi.w)/1000)
		minY, maxY = math.Min(minY, y-g.Size*1.5), math.Max(maxY, y+g.Size*0.6)
		maxSize = math.Max(maxSize, g.Size)
	}
	if len(items) > 0 {
		s.buf = append(s.buf, "q\n"...)
		mode := 0
		switch {
		case !solid:
			mode = 7 // clip, then paint the area
			if stroke != nil {
				mode = 7
			}
		case stroke != nil:
			mode = 1
			s.gstate(d, 1, st.Alpha*float64(col.A)/255, blendMode(st.Op), 0)
			s.strokeColor(col)
		default:
			s.gstate(d, st.Alpha*float64(col.A)/255, st.Alpha*float64(col.A)/255, blendMode(st.Op), 0)
			s.fillColor(col)
			s.strokeColor(col)
		}
		sc := math.Sqrt(math.Abs(st.CTM.Det()))
		if stroke != nil && solid {
			ss := *stroke
			ss.Width *= sc
			ss.Dash = nil
			if stroke.NonScaling {
				ss.Width = stroke.Width
			}
			s.strokeStyle(ss)
		}
		s.buf = append(s.buf, "BT\n"...)
		var cur textSeg
		curMode := -1
		curBoldSize := -1.0 // size whose emboldening width w is set
		var pen float64     // expected x of the next glyph in the current TJ
		inTJ := false
		closeTJ := func() {
			if inTJ {
				s.buf = append(s.buf, "]TJ\n"...)
				inTJ = false
			}
		}
		for i, it := range items {
			seg := it.seg
			if i == 0 || seg != cur {
				closeTJ()
				if i == 0 || seg.ft != cur.ft || seg.sub != cur.sub || seg.size != cur.size {
					name, r := seg.ft.resName(seg.sub)
					s.res.add('F', name, r)
					s.printf("/%s 1 Tf\n", name)
				}
				m := mode
				if seg.bold && m == 0 {
					m = 2
				}
				if seg.invis {
					m = 3
				}
				if seg.bold && m == 2 && (m != curMode || seg.size != curBoldSize) {
					curBoldSize = seg.size
					w := emboldenWidth(seg.size) * sc
					s.buf = appendNum(s.buf, w)
					s.buf = append(s.buf, "w\n"...)
				}
				if m != curMode {
					s.printf("%d Tr\n", m)
					curMode = m
				}
				gm := geom.Matrix{A: seg.size, D: -seg.size, E: it.x, F: seg.y}
				if seg.obl {
					gm.C = math.Tan(14*math.Pi/180) * seg.size
				}
				s.printf("%s Tm\n", fmatrix(st.CTM.Mul(gm)))
				cur = seg
				pen = it.x
			}
			if !inTJ {
				s.buf = append(s.buf, '[')
				inTJ = true
			} else if adj := (it.x - pen) / seg.size * 1000; math.Abs(adj) > 0.05 {
				s.buf = appendNum(s.buf, -adj)
			}
			if seg.ft.kind == kindType3 {
				s.buf = fmt.Appendf(s.buf, "<%02X>", it.gi.code)
			} else {
				s.buf = fmt.Appendf(s.buf, "<%04X>", it.gid)
			}
			pen = it.x + seg.size*float64(it.gi.w)/1000
			if s.full {
				break
			}
		}
		closeTJ()
		s.buf = append(s.buf, "ET\n"...)
		if !solid {
			bounds := st.CTM.TransformRect(geom.Rect{Min: geom.Pt(minX, minY), Max: geom.Pt(maxX, maxY)})
			if stroke != nil {
				bounds = bounds.Inset(-stroke.Width*sc, -stroke.Width*sc, -stroke.Width*sc, -stroke.Width*sc)
			}
			p.paintArea(s, paint, bounds, st)
		}
		s.buf = append(s.buf, "Q\n"...)
		_ = maxSize
	}
	if len(outline) > 0 {
		path := outline.Path(origin)
		if stroke != nil {
			p.strokeOutline(s, path, *stroke, paint, st)
		} else {
			p.fillPath(s, path, st.CTM, gfx.NonZero, paint, st)
		}
	}
	return true
}

func (p *Page) strokeOutline(s *stream, path *gfx.Path, ss gfx.StrokeStyle, paint gfx.Paint, st *gfx.VectorState) {
	sc := st.CTM.ScaleFactor()
	tol := gfx.DefaultTolerance
	if sc > 0 {
		tol /= sc
	}
	p.fillPath(s, gfx.StrokeToPath(path, ss, tol), st.CTM, gfx.NonZero, paint, st)
}

// emboldenWidth is gfx/text's synthetic bold stroke width for a size.
func emboldenWidth(size float64) float64 {
	r := 1.0 / 24
	if size >= 36 {
		r = 1.0 / 32
	} else if size > 9 {
		t := (size - 9) / 27
		r = 1.0/24 + t*(1.0/32-1.0/24)
	}
	return size * r
}

// ---- writing ----

func (ft *font) write(d *Document) {
	if len(ft.used) == 0 {
		// referenced nowhere (cannot happen: fonts are created on use)
		d.writeObj(ft.ref, "<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>")
		return
	}
	ft.fillUnicode()
	if ft.kind == kindType3 {
		ft.writeType3(d)
		return
	}
	used := map[uint16]bool{}
	for g := range ft.used {
		if !ft.noEmb[g] {
			used[g] = true
		}
	}
	f := ft.prog.Font
	upem := float64(f.UnitsPerEm())
	if !(upem >= 16) {
		upem = 1000
	}
	sc := 1000 / upem
	tag := subsetTag(used)
	psName := sanitizeName(f.Names().PostScript)
	if psName == "" {
		psName = sanitizeName(ft.face.Family())
	}
	if psName == "" {
		psName = "Font"
	}
	baseName := tag + "+" + psName
	var prog []byte
	var err error
	fileKey, subtype := "FontFile2", ""
	cidType := "CIDFontType2"
	if ft.kind == kindTrueType {
		prog, err = SubsetTrueType(f, used)
	} else {
		prog, err = SubsetCFF(ft.cff, used)
		fileKey, subtype, cidType = "FontFile3", "/Subtype/CIDFontType0C", "CIDFontType0"
	}
	var fileRef ref
	if err == nil && len(prog) > 0 {
		extra := subtype
		if ft.kind == kindTrueType {
			extra += fmt.Sprintf("/Length1 %d", len(prog))
		}
		fileRef = d.newStream(extra, prog, "")
	}
	hd := f.Head()
	hh := f.HHea()
	asc, desc := float64(hh.Ascender), float64(hh.Descender)
	capH := asc * 0.7
	if os2 := f.OS2(); os2 != nil {
		if os2.HasTypo && os2.TypoAscender != 0 {
			asc, desc = float64(os2.TypoAscender), float64(os2.TypoDescender)
		}
		if os2.CapHeight > 0 {
			capH = float64(os2.CapHeight)
		}
	}
	flags := 4 // symbolic
	italic := 0.0
	if pt := f.Post(); pt != nil {
		italic = pt.ItalicAngle
		if pt.IsFixedPitch {
			flags |= 1
		}
	}
	if italic != 0 {
		flags |= 64
	}
	var fd strings.Builder
	fmt.Fprintf(&fd, "<</Type/FontDescriptor/FontName/%s/Flags %d/FontBBox[%s %s %s %s]/ItalicAngle %s/Ascent %s/Descent %s/CapHeight %s/StemV 80",
		baseName, flags, fnum(float64(hd.XMin)*sc), fnum(float64(hd.YMin)*sc), fnum(float64(hd.XMax)*sc), fnum(float64(hd.YMax)*sc),
		fnum(italic), fnum(asc*sc), fnum(desc*sc), fnum(capH*sc))
	if fileRef != 0 {
		fmt.Fprintf(&fd, "/%s %s", fileKey, fileRef)
	}
	fd.WriteString(">>")
	fdRef := d.newObj(fd.String())
	cid := fmt.Sprintf("<</Type/Font/Subtype/%s/BaseFont/%s/CIDSystemInfo<</Registry(Adobe)/Ordering(Identity)/Supplement 0>>/FontDescriptor %s/DW 0/W%s",
		cidType, baseName, fdRef, ft.widths())
	if ft.kind == kindTrueType {
		cid += "/CIDToGIDMap/Identity"
	}
	cid += ">>"
	cidRef := d.newObj(cid)
	tu := d.newStream("", ft.toUnicode(2), "")
	d.writeObj(ft.ref, fmt.Sprintf("<</Type/Font/Subtype/Type0/BaseFont/%s/Encoding/Identity-H/DescendantFonts[%s]/ToUnicode %s>>", baseName, cidRef, tu))
}

// widths returns the /W array.
func (ft *font) widths() string {
	gs := make([]int, 0, len(ft.used))
	for g := range ft.used {
		gs = append(gs, int(g))
	}
	sort.Ints(gs)
	var b strings.Builder
	b.WriteString("[")
	for i := 0; i < len(gs); {
		j := i
		for j+1 < len(gs) && gs[j+1] == gs[j]+1 && j-i < 500 {
			j++
		}
		fmt.Fprintf(&b, "%d[", gs[i])
		for k := i; k <= j; k++ {
			fmt.Fprintf(&b, "%d ", ft.used[uint16(gs[k])].w)
		}
		b.WriteString("]")
		i = j + 1
	}
	b.WriteString("]")
	return b.String()
}

// fillUnicode maps glyphs without text through a reverse cmap.
func (ft *font) fillUnicode() {
	missing := 0
	for g, gi := range ft.used {
		if gi.uni == "" && g != 0 {
			missing++
		}
	}
	if missing == 0 {
		return
	}
	for r := rune(0x20); r <= 0xffff && missing > 0; r++ {
		if r >= 0xd800 && r <= 0xdfff {
			continue
		}
		g, ok := ft.face.GlyphIndex(r)
		if !ok || g > 0xffff {
			continue
		}
		if gi := ft.used[uint16(g)]; gi != nil && gi.uni == "" && g != 0 {
			gi.uni = string(r)
			missing--
		}
	}
}

// toUnicode builds the ToUnicode CMap (codeBytes 2: glyph IDs; 1: Type 3
// codes of sub-font sub).
func (ft *font) toUnicode(codeBytes int, sub ...int) []byte {
	type ent struct {
		code int
		uni  string
	}
	var es []ent
	for g, gi := range ft.used {
		if gi.uni == "" {
			continue
		}
		if codeBytes == 1 {
			if len(sub) == 0 || gi.sub != sub[0] {
				continue
			}
			es = append(es, ent{gi.code, gi.uni})
		} else {
			es = append(es, ent{int(g), gi.uni})
		}
	}
	sort.Slice(es, func(i, j int) bool { return es[i].code < es[j].code })
	var b strings.Builder
	b.WriteString("/CIDInit/ProcSet findresource begin\n12 dict begin\nbegincmap\n/CIDSystemInfo<</Registry(Adobe)/Ordering(UCS)/Supplement 0>>def\n/CMapName/Adobe-Identity-UCS def\n/CMapType 2 def\n1 begincodespacerange\n")
	if codeBytes == 1 {
		b.WriteString("<00><FF>\n")
	} else {
		b.WriteString("<0000><FFFF>\n")
	}
	b.WriteString("endcodespacerange\n")
	for i := 0; i < len(es); i += 100 {
		j := min(i+100, len(es))
		fmt.Fprintf(&b, "%d beginbfchar\n", j-i)
		for _, e := range es[i:j] {
			if codeBytes == 1 {
				fmt.Fprintf(&b, "<%02X><", e.code)
			} else {
				fmt.Fprintf(&b, "<%04X><", e.code)
			}
			for _, r := range e.uni {
				if r > 0xffff {
					r -= 0x10000
					fmt.Fprintf(&b, "%04X%04X", 0xd800+(r>>10), 0xdc00+(r&0x3ff))
				} else {
					fmt.Fprintf(&b, "%04X", r)
				}
			}
			b.WriteString(">\n")
		}
		b.WriteString("endbfchar\n")
	}
	b.WriteString("endcmap\nCMapName currentdict/CMap defineresource pop\nend\nend\n")
	return []byte(b.String())
}

// writeType3 writes the Type 3 sub-fonts with glyph procedures from the
// face's outlines (in 1/1000 em, y up).
func (ft *font) writeType3(d *Document) {
	for sub, r := range ft.t3 {
		lo := sub * 256
		hi := min(lo+256, len(ft.order))
		if lo >= hi {
			d.writeObj(r, "<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>")
			continue
		}
		var procs, diffs, widths strings.Builder
		bbox := geom.Rect{}
		for code := 0; code < hi-lo; code++ {
			g := ft.order[lo+code]
			gi := ft.used[g]
			var s stream
			path := ft.face.GlyphPath(text.GlyphID(g))
			pb := geom.Rect{}
			if !path.Empty() {
				m := geom.Scale(1000, -1000)
				pb = m.TransformRect(path.Bounds())
				if !finiteRect(pb) {
					pb = geom.Rect{}
				}
			}
			s.printf("%d 0 %s %s %s %s d1\n", gi.w, fnum(pb.Min.X), fnum(pb.Min.Y), fnum(pb.Max.X), fnum(pb.Max.Y))
			if !path.Empty() && !pb.Empty() {
				s.path(path, geom.Scale(1000, -1000))
				s.buf = append(s.buf, "f\n"...)
			}
			if len(s.buf) > 4<<20 {
				s.buf = []byte(fmt.Sprintf("%d 0 0 0 0 0 d1\n", gi.w))
			}
			pr := d.newStream("", s.buf, "")
			fmt.Fprintf(&procs, "/g%d %s", code, pr)
			fmt.Fprintf(&diffs, "/g%d", code)
			fmt.Fprintf(&widths, "%d ", gi.w)
			if code == 0 {
				bbox = pb
			} else {
				bbox = bbox.Union(pb)
			}
		}
		tu := d.newStream("", ft.toUnicode(1, sub), "")
		cp := d.newObj("<<" + procs.String() + ">>")
		d.writeObj(r, fmt.Sprintf("<</Type/Font/Subtype/Type3/FontBBox[%s %s %s %s]/FontMatrix[0.001 0 0 0.001 0 0]/CharProcs %s/Encoding<</Type/Encoding/Differences[0%s]>>/FirstChar 0/LastChar %d/Widths[%s]/Resources<<>>/ToUnicode %s>>",
			fnum(bbox.Min.X), fnum(bbox.Min.Y), fnum(bbox.Max.X), fnum(bbox.Max.Y), cp, diffs.String(), hi-lo-1, strings.TrimSpace(widths.String()), tu))
	}
}

// subsetTag derives the 6-letter subset tag from the glyph set
// (deterministic).
func subsetTag(used map[uint16]bool) string {
	gs := make([]int, 0, len(used))
	for g := range used {
		gs = append(gs, int(g))
	}
	sort.Ints(gs)
	h := sha256.New()
	var b [2]byte
	for _, g := range gs {
		binary.BigEndian.PutUint16(b[:], uint16(g))
		h.Write(b[:])
	}
	sum := h.Sum(nil)
	t := make([]byte, 6)
	for i := range t {
		t[i] = 'A' + sum[i]%26
	}
	return string(t)
}

// sanitizeName keeps a PostScript-name-safe ASCII subset of s.
func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 60 {
			break
		}
		if r > 0x20 && r < 0x7f && !strings.ContainsRune("[](){}<>/%#", r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
