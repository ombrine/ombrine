package pdfrender

import (
	"container/list"
	"errors"
	"math"
	"strings"
	"sync"

	"browser/gfx"
	"browser/gfx/text"
	"browser/gfx/text/sfnt"
	"browser/internal/geom"
	"browser/pdffont"
	"browser/pdfread"
)

// PDF fonts (PDF 32000-1 9.5-9.10): simple fonts (Type 1, MMType1,
// TrueType, Type 3) with encodings and Differences, composite (Type 0)
// fonts with CID-keyed CFF or TrueType descendants, CMaps and
// ToUnicode. Font programs are parsed by browser/pdffont; fonts that
// are not embedded (or fail to parse) are replaced by a system or
// built-in face of the same style from the text.FontDB.

type fontKind uint8

const (
	fontType1 fontKind = iota
	fontTrueType
	fontType3
	fontType0
)

// glyph is a cached glyph: its outline in text space for a font size of
// 1 (FontMatrix applied, y up) and its text.
type glyph struct {
	path    *gfx.Path // nil: no outline (space)
	width   float64   // horizontal advance in text space units (w0/1000)
	vy      float64   // vertical advance (w1, vertical writing)
	vx, vyO float64   // vertical origin displacement
	uni     string
}

type pdfFont struct {
	kind     fontKind
	name     string
	flags    int
	vertical bool

	// simple fonts
	enc       [256]string
	hasEnc    [256]bool
	widths    [256]float64 // in thousandths; NaN = not given
	missingW  float64
	firstChar int

	// composite fonts
	cmap       *cmap
	cidWidths  []cidW
	dw         float64
	w2         []cidW2
	dw2        [2]float64
	cidToGID   []uint16 // nil: identity
	cidToGIDId bool

	toUnicode *cmap
	ascent    float64 // fraction of em (positive)
	descent   float64 // fraction of em (negative)

	// programs
	t1     *pdffont.Type1
	cff    *pdffont.CFF
	tt     *pdffont.TrueType
	subst  text.Face
	fmat   geom.Matrix // glyph space -> text space
	symbol bool        // symbolic flag
	diffs  bool        // the encoding has Differences
	t3     *type3Font
	prog   *fontProgram // keeps a shared program alive

	// font cache (fontcache.go; Renderer.mu)
	elem       *list.Element // in Renderer.fontLRU; nil when not cached
	key        pdfread.Object
	cost       int64 // charged for the font itself
	glyphBytes int64 // charged for cached glyphs
	noCache    bool  // refused by cacheFontLocked; do not cache glyphs uncharged

	mu     sync.Mutex
	glyphs map[uint32]*glyph
}

type cidW struct {
	lo, hi uint32
	w      []float64 // len 1: constant over the range
}

type cidW2 struct {
	lo, hi     uint32
	w1, vx, vy float64
}

type type3Font struct {
	procs pdfread.Dict
	res   pdfread.Dict
	names [256]string
}

const maxGlyphCache = 1 << 16

// loadFont loads (or returns the cached) font object o.
func (r *Renderer) loadFont(o pdfread.Object, b *pdfread.Budget) *pdfFont {
	key, isRef := o.(pdfread.Ref)
	if isRef {
		r.mu.Lock()
		f, ok := r.fonts[key]
		if ok && f.elem != nil {
			r.fontLRU.MoveToFront(f.elem)
		}
		r.mu.Unlock()
		if ok {
			return f
		}
	}
	if err := b.ChargeFont(); err != nil {
		return nil
	}
	f := r.parseFont(r.doc.Dict(o), b)
	if isRef {
		r.mu.Lock()
		if len(r.fonts) > 4096 && r.fontLRU.Len() > 0 {
			r.evictFontLocked(r.fontLRU.Back().Value.(*pdfFont))
		}
		r.cacheFontLocked(key, f)
		r.mu.Unlock()
	}
	return f
}

func (in *interp) setFont(name pdfread.Name, size float64) {
	d := in.r.doc
	fd := d.Dict(in.res["Font"])
	o := fd[name]
	in.gs.fontSize = size
	if o == nil {
		in.gs.font = nil
		return
	}
	in.gs.font = in.r.loadFont(o, in.b)
}

func (r *Renderer) parseFont(dict pdfread.Dict, b *pdfread.Budget) *pdfFont {
	d := r.doc
	f := &pdfFont{glyphs: map[uint32]*glyph{}, fmat: geom.Scale(0.001, 0.001), ascent: 0.8, descent: -0.2, dw: 1000,
		dw2: [2]float64{880, -1000}}
	for i := range f.widths {
		f.widths[i] = math.NaN()
	}
	if dict == nil {
		f.subst = r.substituteFace("Helvetica", 0)
		return f
	}
	f.name = stripSubset(string(d.Name(dict["BaseFont"])))
	subtype := d.Name(dict["Subtype"])
	if tu := d.Stream(dict["ToUnicode"]); tu != nil {
		if data, err := d.Decode(tu, b); err == nil || len(data) > 0 {
			f.toUnicode = r.parseCMap(data, 0)
		}
	} else if n, ok := d.Resolve(dict["ToUnicode"]).(pdfread.Name); ok {
		if pc := predefinedCMap(string(n)); pc != nil && pc.unicode {
			f.toUnicode = pc
		}
	}
	switch subtype {
	case "Type0":
		f.kind = fontType0
		r.parseType0(f, dict, b)
		return f
	case "Type3":
		f.kind = fontType3
		r.parseType3(f, dict, b)
		return f
	case "TrueType":
		f.kind = fontTrueType
	default:
		f.kind = fontType1
	}
	desc := d.Dict(dict["FontDescriptor"])
	r.parseDescriptor(f, desc)
	// widths
	f.firstChar, _ = d.Int(dict["FirstChar"])
	ws := d.Array(dict["Widths"])
	if ws != nil {
		for i, w := range ws {
			c := f.firstChar + i
			if c < 0 || c > 255 {
				continue
			}
			if v, ok := d.Num(w); ok {
				f.widths[c] = v
			}
		}
	}
	// font program
	r.loadProgram(f, desc, b)
	if f.t1 == nil && f.cff == nil && f.tt == nil {
		f.subst = r.substituteFace(f.name, f.flags)
		if f.kind == fontType1 && f.fmat == geom.Scale(0.001, 0.001) {
			// nothing to do: substitutes are drawn in em units
		}
	}
	r.buildEncoding(f, dict)
	if len(ws) == 0 && f.subst != nil {
		f.applyStandardWidths() // the standard 14 may omit /Widths (stdwidths.go)
	}
	return f
}

func stripSubset(n string) string {
	if len(n) > 7 && n[6] == '+' {
		up := true
		for i := 0; i < 6; i++ {
			if n[i] < 'A' || n[i] > 'Z' {
				up = false
			}
		}
		if up {
			return n[7:]
		}
	}
	return n
}

func (r *Renderer) parseDescriptor(f *pdfFont, desc pdfread.Dict) {
	d := r.doc
	if desc == nil {
		return
	}
	f.flags, _ = d.Int(desc["Flags"])
	f.symbol = f.flags&4 != 0
	if w, ok := d.Num(desc["MissingWidth"]); ok {
		f.missingW = w
	}
	if a, ok := d.Num(desc["Ascent"]); ok && a > 0 && a < 3000 {
		f.ascent = a / 1000
	}
	if de, ok := d.Num(desc["Descent"]); ok && de < 0 && de > -3000 {
		f.descent = de / 1000
	}
}

// loadProgram parses the embedded font program, if any. The format is
// sniffed from the data (PDFs often embed CFF under FontFile3 /OpenType,
// OpenType under FontFile2, PFB under FontFile, ...); the FontFile key
// only breaks ties.
func (r *Renderer) loadProgram(f *pdfFont, desc pdfread.Dict, b *pdfread.Budget) {
	d := r.doc
	if desc == nil {
		return
	}
	for _, key := range []pdfread.Name{"FontFile", "FontFile2", "FontFile3"} {
		s := d.Stream(desc[key])
		if s == nil {
			continue
		}
		// font objects sharing one program stream share its parse
		pk, shared := progKey{key: key}, false
		if ref, ok := desc[key].(pdfread.Ref); ok {
			pk.ref, shared = ref, true
			if p := r.sharedProgram(pk); p != nil {
				f.setProgram(p)
				return
			}
		}
		data, _ := d.Decode(s, b)
		if len(data) == 0 {
			continue
		}
		formats := []pdffont.Format{pdffont.Sniff(data)}
		switch key {
		case "FontFile":
			formats = append(formats, pdffont.FormatType1, pdffont.FormatCFF)
		case "FontFile2":
			formats = append(formats, pdffont.FormatTrueType)
		default:
			formats = append(formats, pdffont.FormatCFF, pdffont.FormatOpenTypeCFF)
		}
		for _, fm := range formats {
			if p := parseProgram(fm, data); p != nil {
				f.setProgram(p)
				if shared {
					r.shareProgram(pk, p)
				}
				return
			}
		}
	}
}

func (f *pdfFont) setProgram(p *fontProgram) {
	f.prog = p
	f.t1, f.cff, f.tt, f.fmat = p.t1, p.cff, p.tt, p.fmat
}

func parseProgram(fm pdffont.Format, data []byte) *fontProgram {
	switch fm {
	case pdffont.FormatType1:
		if t1, err := pdffont.ParseType1(data); err == nil {
			return &fontProgram{t1: t1, fmat: matrix6(t1.FontMatrix()), bytes: int64(len(data))}
		}
	case pdffont.FormatCFF:
		if cff, err := pdffont.ParseCFF(data); err == nil {
			return &fontProgram{cff: cff, fmat: matrix6(cff.FontMatrix()), bytes: int64(len(data))}
		}
	case pdffont.FormatTrueType, pdffont.FormatOpenTypeCFF:
		if tt, err := pdffont.ParseTrueType(data); err == nil {
			upem := 1 / float64(max(16, tt.UnitsPerEm()))
			return &fontProgram{tt: tt, fmat: geom.Scale(upem, upem), bytes: int64(tt.DataSize())}
		}
	}
	return nil
}

func matrix6(m [6]float64) geom.Matrix {
	g := geom.Matrix{A: m[0], B: m[1], C: m[2], D: m[3], E: m[4], F: m[5]}
	det := g.Det()
	if det == 0 || math.IsNaN(det) || math.Abs(det) > 1 || math.Abs(det) < 1e-12 {
		return geom.Scale(0.001, 0.001)
	}
	return g
}

// buildEncoding resolves the code -> glyph name table of a simple font.
func (r *Renderer) buildEncoding(f *pdfFont, dict pdfread.Dict) {
	d := r.doc
	var base *[256]string
	encObj := d.Resolve(dict["Encoding"])
	var diffs pdfread.Array
	baseName := pdfread.Name("")
	switch e := encObj.(type) {
	case pdfread.Name:
		baseName = e
	case pdfread.Dict:
		baseName = d.Name(e["BaseEncoding"])
		diffs = d.Array(e["Differences"])
	}
	switch baseName {
	case "WinAnsiEncoding":
		base = &pdffont.WinAnsiEncoding
	case "MacRomanEncoding":
		base = &pdffont.MacRomanEncoding
	case "MacExpertEncoding":
		base = &pdffont.MacExpertEncoding
	case "StandardEncoding":
		base = &pdffont.StandardEncoding
	}
	if base == nil {
		switch {
		case f.t1 != nil:
			be := f.t1.Encoding()
			base = &be
		case f.cff != nil && !f.cff.IsCID():
			be := f.cff.Encoding()
			base = &be
		case isSymbolFont(f.name) == 1:
			base = &pdffont.SymbolEncoding
		case isSymbolFont(f.name) == 2:
			base = &pdffont.ZapfDingbatsEncoding
		case f.kind == fontTrueType && f.symbol:
			base = nil // symbolic TrueType: codes go through the (3,0)/(1,0) cmap
		default:
			base = &pdffont.StandardEncoding
		}
	}
	if base != nil {
		f.enc = *base
		for i := range f.enc {
			f.hasEnc[i] = f.enc[i] != ""
		}
	}
	code := 0
	for _, e := range diffs {
		switch v := d.Resolve(e).(type) {
		case int:
			code = v
		case float64:
			code = int(v)
		case pdfread.Name:
			if code >= 0 && code < 256 {
				f.enc[code] = string(v)
				f.hasEnc[code] = true
			}
			code++
		}
	}
	f.diffs = len(diffs) > 0
}

// isSymbolFont: 1 Symbol, 2 ZapfDingbats, 0 other.
func isSymbolFont(name string) int {
	n := strings.ToLower(name)
	switch {
	case strings.HasPrefix(n, "symbol"):
		return 1
	case strings.Contains(n, "dingbat") || strings.HasPrefix(n, "zapf"):
		return 2
	}
	return 0
}

func (r *Renderer) parseType3(f *pdfFont, dict pdfread.Dict, b *pdfread.Budget) {
	d := r.doc
	t3 := &type3Font{procs: d.Dict(dict["CharProcs"]), res: d.Dict(dict["Resources"])}
	f.t3 = t3
	f.fmat = geom.Scale(0.001, 0.001)
	if m, ok := matrixFromObj(d, dict["FontMatrix"]); ok && m.Det() != 0 && !math.IsNaN(m.Det()) {
		f.fmat = m
	}
	f.firstChar, _ = d.Int(dict["FirstChar"])
	if ws := d.Array(dict["Widths"]); ws != nil {
		for i, w := range ws {
			c := f.firstChar + i
			if c < 0 || c > 255 {
				continue
			}
			if v, ok := d.Num(w); ok {
				// widths are in glyph space: convert to thousandths of
				// text space
				f.widths[c] = v * f.fmat.A * 1000
			}
		}
	}
	r.parseDescriptor(f, d.Dict(dict["FontDescriptor"]))
	r.buildEncoding(f, dict)
	for i := range t3.names {
		t3.names[i] = f.enc[i]
	}
}

func (r *Renderer) parseType0(f *pdfFont, dict pdfread.Dict, b *pdfread.Budget) {
	d := r.doc
	switch e := d.Resolve(dict["Encoding"]).(type) {
	case pdfread.Name:
		f.cmap = predefinedCMap(string(e))
		if f.cmap == nil {
			f.cmap = legacyCMap(string(e))
		}
	case *pdfread.Stream:
		if data, err := d.Decode(e, b); err == nil || len(data) > 0 {
			f.cmap = r.parseCMap(data, 0)
			if u, ok := d.Resolve(e.Dict["UseCMap"]).(pdfread.Name); ok {
				if base := predefinedCMap(string(u)); base != nil {
					for _, sp := range base.spaces {
						if len(f.cmap.spaces) >= maxCodespaces {
							break
						}
						f.cmap.spaces = append(f.cmap.spaces, sp)
					}
					f.cmap.identity = f.cmap.identity || base.identity && len(f.cmap.cids) == 0
				}
			}
		}
	}
	if f.cmap == nil {
		f.cmap = predefinedCMap("Identity-H")
	}
	f.vertical = f.cmap.vertical
	desc := d.Array(dict["DescendantFonts"])
	if len(desc) == 0 {
		f.subst = r.substituteFace(f.name, 0)
		return
	}
	cf := d.Dict(desc[0])
	if cf == nil {
		f.subst = r.substituteFace(f.name, 0)
		return
	}
	fd := d.Dict(cf["FontDescriptor"])
	r.parseDescriptor(f, fd)
	if w, ok := d.Num(cf["DW"]); ok {
		f.dw = w
	}
	// W: [c [w...]] or [c1 c2 w]
	wa := d.Array(cf["W"])
	totalW := 0
	for i := 0; i < len(wa) && len(f.cidWidths) < maxCMapEntries && totalW < maxCMapEntries; {
		if b != nil && i&63 == 0 && b.Err() != nil {
			break
		}
		c1, ok := d.Int(wa[i])
		if !ok || i+1 >= len(wa) {
			break
		}
		if arr := d.Array(wa[i+1]); arr != nil {
			rem := maxCMapEntries - totalW
			n := min(len(arr), min(65536, rem))
			ws := make([]float64, 0, n)
			for k := 0; k < n; k++ {
				v, _ := d.Num(arr[k])
				ws = append(ws, v)
			}
			totalW += len(ws)
			if c1 >= 0 && len(ws) > 0 {
				f.cidWidths = append(f.cidWidths, cidW{lo: uint32(c1), hi: uint32(c1 + len(ws) - 1), w: ws})
			}
			i += 2
			continue
		}
		if i+2 >= len(wa) {
			break
		}
		c2, _ := d.Int(wa[i+1])
		v, _ := d.Num(wa[i+2])
		if c1 >= 0 && c2 >= c1 {
			f.cidWidths = append(f.cidWidths, cidW{lo: uint32(c1), hi: uint32(c2), w: []float64{v}})
			totalW++
		}
		i += 3
	}
	if dw2 := numArray(d, cf["DW2"]); len(dw2) == 2 {
		f.dw2 = [2]float64{dw2[0], dw2[1]}
	}
	w2 := d.Array(cf["W2"])
	for i := 0; i < len(w2) && len(f.w2) < maxCMapEntries; {
		c1, ok := d.Int(w2[i])
		if !ok || i+1 >= len(w2) {
			break
		}
		if arr := numArray(d, w2[i+1]); arr != nil {
			for k := 0; k+2 < len(arr) && len(f.w2) < maxCMapEntries; k += 3 {
				c := uint32(c1 + k/3)
				f.w2 = append(f.w2, cidW2{lo: c, hi: c, w1: arr[k], vx: arr[k+1], vy: arr[k+2]})
			}
			i += 2
			continue
		}
		if i+4 >= len(w2) {
			break
		}
		c2, _ := d.Int(w2[i+1])
		w1, _ := d.Num(w2[i+2])
		vx, _ := d.Num(w2[i+3])
		vy, _ := d.Num(w2[i+4])
		if c1 >= 0 && c2 >= c1 {
			f.w2 = append(f.w2, cidW2{lo: uint32(c1), hi: uint32(c2), w1: w1, vx: vx, vy: vy})
		}
		i += 5
	}
	switch m := d.Resolve(cf["CIDToGIDMap"]).(type) {
	case *pdfread.Stream:
		if data, err := d.Decode(m, b); err == nil || len(data) > 0 {
			n := min(len(data)/2, 1<<16)
			f.cidToGID = make([]uint16, n)
			for i := 0; i < n; i++ {
				f.cidToGID[i] = uint16(data[2*i])<<8 | uint16(data[2*i+1])
			}
		}
	}
	if f.name == "" {
		f.name = stripSubset(string(d.Name(cf["BaseFont"])))
	}
	r.loadProgram(f, fd, b)
	if f.t1 == nil && f.cff == nil && f.tt == nil {
		f.subst = r.substituteFace(f.name, f.flags)
	}
}

// legacyCMap returns a CMap for the predefined CJK encodings we decode
// by byte structure only (2-byte codes for lead bytes >= 0x81).
func legacyCMap(name string) *cmap {
	c := &cmap{name: name, vertical: strings.HasSuffix(name, "-V")}
	c.spaces = []codespace{
		{n: 1, lo: [4]byte{0x00}, hi: [4]byte{0x80}},
		{n: 2, lo: [4]byte{0x81, 0x00}, hi: [4]byte{0xfe, 0xff}},
	}
	return c
}

// ---- code splitting and glyph lookup ----

// nextCode splits the next character code off s.
func (f *pdfFont) nextCode(s []byte) (code uint32, n int) {
	if f.kind == fontType0 && f.cmap != nil {
		return f.cmap.next(s)
	}
	return uint32(s[0]), 1
}

// width returns the horizontal advance of code in thousandths of text
// space.
func (f *pdfFont) width(code uint32, g *glyph) float64 {
	if f.kind == fontType0 {
		cid := f.cmap.cid(code, 2)
		for i := len(f.cidWidths) - 1; i >= 0; i-- {
			w := f.cidWidths[i]
			if cid >= w.lo && cid <= w.hi {
				if len(w.w) == 1 {
					return w.w[0]
				}
				if k := int(cid - w.lo); k < len(w.w) {
					return w.w[k]
				}
			}
		}
		return f.dw
	}
	if code < 256 && !math.IsNaN(f.widths[code]) {
		return f.widths[code]
	}
	if f.missingW != 0 {
		return f.missingW
	}
	if g != nil && g.width > 0 {
		return g.width * 1000
	}
	return 0
}

// unicode returns the text of a code.
func (f *pdfFont) unicode(code uint32, n int) string {
	if f.toUnicode != nil {
		if f.toUnicode.unicode {
			return string(rune(code))
		}
		if s, ok := f.toUnicode.toUnicode(code); ok {
			return s
		}
	}
	if f.kind == fontType0 {
		if f.cmap != nil && f.cmap.unicode {
			return string(rune(code))
		}
		if f.cff != nil && f.cff.IsCID() {
			return ""
		}
		// TrueType CID fonts: a name lookup through the font's cmap is
		// not possible; nothing better than no text
		return ""
	}
	if code < 256 {
		if name := f.enc[code]; name != "" {
			if s, ok := glyphNameUnicode(name); ok {
				return expertText(name, s)
			}
		}
		if f.kind == fontTrueType && f.symbol {
			if code >= 0x20 && code < 0x7f {
				return string(rune(code))
			}
		}
		if !f.hasEnc[code] && code >= 0x20 && code < 0x7f {
			return string(rune(code))
		}
	}
	return ""
}

func glyphNameUnicode(name string) (string, bool) {
	return pdffont.GlyphToUnicode(name)
}

// glyphFor returns the cached glyph of a code.
func (f *pdfFont) glyphFor(r *Renderer, code uint32, n int) *glyph {
	f.mu.Lock()
	g, ok := f.glyphs[code]
	f.mu.Unlock()
	if ok {
		return g
	}
	g = f.loadGlyph(r, code, n)
	if !r.chargeGlyph(f, g) {
		return g
	}
	f.mu.Lock()
	if _, dup := f.glyphs[code]; !dup && len(f.glyphs) < maxGlyphCache {
		f.glyphs[code] = g
	}
	f.mu.Unlock()
	return g
}

func (f *pdfFont) loadGlyph(r *Renderer, code uint32, n int) (g *glyph) {
	g = &glyph{}
	defer func() {
		if rec := recover(); rec != nil {
			g = &glyph{}
		}
		g.uni = f.unicode(code, n)
		w := f.width(code, g)
		g.width = w / 1000
		if f.vertical {
			g.vy = f.dw2[1] / 1000
			g.vx = w / 2000
			g.vyO = f.dw2[0] / 1000
			if f.kind == fontType0 {
				cid := f.cmap.cid(code, n)
				for i := len(f.w2) - 1; i >= 0; i-- {
					e := f.w2[i]
					if cid >= e.lo && cid <= e.hi {
						g.vy, g.vx, g.vyO = e.w1/1000, e.vx/1000, e.vy/1000
						break
					}
				}
			}
		}
	}()
	if f.kind == fontType3 {
		return g // drawn by running the glyph procedure
	}
	var segs []sfnt.Segment
	var err error
	var advGlyph float64
	switch {
	case f.kind == fontType0:
		cid := f.cmap.cid(code, n)
		switch {
		case f.cff != nil:
			gid := int(cid)
			if f.cff.IsCID() {
				var ok bool
				if gid, ok = f.cff.GlyphByCID(int(cid)); !ok {
					gid = 0
				}
			}
			segs, advGlyph, err = f.cff.Glyph(gid)
			if f.cff.IsCID() && err == nil {
				// CID-keyed CFF: the glyph's FD matrix
				m := matrix6(f.cff.GlyphFontMatrix(gid))
				g.width = advGlyph * m.A
				if len(segs) > 0 {
					g.path = segsToPath(segs, m)
				}
				return g
			}
		case f.tt != nil:
			gid := int(cid)
			if f.cidToGID != nil {
				gid = 0
				if int(cid) < len(f.cidToGID) {
					gid = int(f.cidToGID[cid])
				}
			} else if f.cmap != nil && f.cmap.unicode {
				// Unicode CMap with a TrueType descendant: map through
				// the font's Unicode cmap
				if gg, ok := f.tt.CmapLookup(3, 1, code); ok {
					gid = gg
				}
			}
			segs, err = f.tt.Glyph(gid)
			advGlyph = f.tt.Advance(gid)
		case f.t1 != nil:
			segs, advGlyph, err = f.t1.Glyph(f.t1Name(code))
		default:
			return f.substGlyph(g, code, n)
		}
	case f.t1 != nil:
		name := f.t1Name(code)
		segs, advGlyph, err = f.t1.Glyph(name)
	case f.cff != nil:
		gid := 0
		name := f.enc[code&0xff]
		if gg, ok := f.cff.GlyphByName(name); ok {
			gid = gg
		} else if alts := altGlyphNames(name); len(alts) > 0 {
			for _, alt := range alts {
				if gg, ok := f.cff.GlyphByName(alt); ok {
					gid = gg
					break
				}
			}
		} else if f.cff.IsCID() {
			gid, _ = f.cff.GlyphByCID(int(code))
		}
		segs, advGlyph, err = f.cff.Glyph(gid)
	case f.tt != nil:
		gid := f.ttGID(code)
		segs, err = f.tt.Glyph(gid)
		advGlyph = f.tt.Advance(gid)
	default:
		return f.substGlyph(g, code, n)
	}
	if err != nil {
		return g
	}
	g.width = advGlyph * f.fmat.A
	if len(segs) > 0 {
		g.path = segsToPath(segs, f.fmat)
	}
	return g
}

// t1Name returns the glyph name of a code for a Type 1 program.
func (f *pdfFont) t1Name(code uint32) string {
	name := f.enc[code&0xff]
	if name == "" || !f.t1.HasGlyph(name) {
		for _, alt := range altGlyphNames(name) {
			if f.t1.HasGlyph(alt) {
				return alt
			}
		}
		be := f.t1.Encoding()
		if n := be[code&0xff]; n != "" {
			return n
		}
	}
	return name
}

// ttGID maps a simple TrueType font's code to a glyph (9.6.6.4).
func (f *pdfFont) ttGID(code uint32) int {
	tt := f.tt
	name := f.enc[code&0xff]
	if !f.symbol || f.diffs {
		if name != "" {
			// one code point (a ligature name by its ligature: f_f_i
			// is U+FB03, not "f"), then the name, then hyphen/space for
			// a missing soft hyphen/no-break space
			r, single := glyphRune(name)
			if single {
				if g, ok := tt.CmapLookup(3, 1, uint32(r)); ok && g != 0 {
					return g
				}
			}
			if g, ok := tt.GlyphByName(name); ok && g != 0 {
				return g
			}
			if a := glyphAlias(r); single && a != 0 {
				if g, ok := tt.CmapLookup(3, 1, uint32(a)); ok && g != 0 {
					return g
				}
			}
		}
	}
	if g, ok := tt.CmapLookup(3, 0, code); ok && g != 0 {
		return g
	}
	for _, off := range []uint32{0xf000, 0xf100, 0xf200} {
		if g, ok := tt.CmapLookup(3, 0, off+code); ok && g != 0 {
			return g
		}
	}
	if g, ok := tt.CmapLookup(1, 0, code); ok && g != 0 {
		return g
	}
	if g, ok := tt.CmapLookup(3, 1, code); ok && g != 0 {
		return g
	}
	if !tt.HasCmap(3, 1) && !tt.HasCmap(3, 0) && !tt.HasCmap(1, 0) {
		return int(code) // no cmap at all: codes are glyph ids
	}
	return 0
}

// substGlyph draws a code with the substitute face.
func (f *pdfFont) substGlyph(g *glyph, code uint32, n int) *glyph {
	face := f.subst
	if face == nil {
		return g
	}
	u := f.unicode(code, n)
	if u == "" {
		if f.kind == fontType0 {
			return g
		}
		u = string(rune(code))
	}
	runes := []rune(u)
	if len(runes) > 1 {
		// several characters for one code (a ligature's ToUnicode "ffi"):
		// the face's ligature, else all of them side by side
		if lig, ok := ligatures[u]; ok {
			if _, ok := face.GlyphIndex(lig); ok {
				runes = []rune{lig}
			}
		}
		if len(runes) > 1 {
			return f.substRunes(g, code, runes)
		}
	}
	r := runes[0]
	gid, ok := face.GlyphIndex(r)
	if !ok && glyphAlias(r) != 0 {
		gid, ok = face.GlyphIndex(glyphAlias(r))
	}
	if !ok && code < 256 && isSymbolFont(f.name) != 0 {
		// symbol substitutes (URW D050000L, Standard Symbols PS) may map
		// the font's own codes rather than Unicode: ZapfDingbats check
		// marks of form check boxes
		for _, c := range []rune{rune(code), 0xf000 + rune(code)} {
			if gid, ok = face.GlyphIndex(c); ok {
				break
			}
		}
	}
	if !ok {
		return g
	}
	adv := face.Advance(gid)
	p := face.GlyphPath(gid)
	if p == nil || p.Empty() {
		g.width = adv
		return g
	}
	g.path = p.Transformed(geom.Matrix{A: f.substStretch(code, adv), D: -1}) // face paths are y-down em units
	g.width = adv
	return g
}

// substStretch is the horizontal scale that fits a substitute glyph of
// advance adv (em) to the code's width, when they differ by over 5%.
func (f *pdfFont) substStretch(code uint32, adv float64) float64 {
	if w := f.width(code, nil); w > 0 && adv > 0 {
		ratio := w / 1000 / adv
		if ratio < 0.95 || ratio > 1.05 {
			return clamp(ratio, 0.5, 1.5)
		}
	}
	return 1
}

// maxSubstRunes bounds the characters drawn for one code.
const maxSubstRunes = 8

// substRunes draws several characters for one code, side by side and
// stretched together to the code's width.
func (f *pdfFont) substRunes(g *glyph, code uint32, runes []rune) *glyph {
	face := f.subst
	if len(runes) > maxSubstRunes {
		runes = runes[:maxSubstRunes]
	}
	p := gfx.NewPath()
	x := 0.0
	for _, r := range runes {
		gid, ok := face.GlyphIndex(r)
		if !ok {
			continue
		}
		if gp := face.GlyphPath(gid); gp != nil {
			p.Append(gp, geom.Translate(x, 0))
		}
		x += face.Advance(gid)
	}
	g.width = x
	if !p.Empty() {
		g.path = p.Transformed(geom.Matrix{A: f.substStretch(code, x), D: -1})
	}
	return g
}

// ligatures are the presentation forms a substitute face may have for
// the text of a ligature glyph.
var ligatures = map[string]rune{"ff": 0xFB00, "fi": 0xFB01, "fl": 0xFB02, "ffi": 0xFB03, "ffl": 0xFB04, "st": 0xFB06}

// substituteFace picks a system face for a non-embedded font.
func (r *Renderer) substituteFace(name string, flags int) text.Face {
	db := r.fontDB()
	n := strings.ToLower(name)
	weight := 400
	if strings.Contains(n, "bold") || strings.Contains(n, "black") || strings.Contains(n, "heavy") || flags&(1<<18) != 0 {
		weight = 700
	} else if strings.Contains(n, "semibold") || strings.Contains(n, "demi") || strings.Contains(n, "medium") {
		weight = 600
	} else if strings.Contains(n, "light") {
		weight = 300
	}
	style := text.StyleNormal
	if strings.Contains(n, "italic") || strings.Contains(n, "oblique") || flags&64 != 0 {
		style = text.StyleItalic
	}
	var fams []string
	switch {
	case isSymbolFont(name) == 1:
		fams = []string{"Standard Symbols PS", "Symbol", "DejaVu Sans", "sans-serif"}
	case isSymbolFont(name) == 2:
		fams = []string{"D050000L", "Dingbats", "DejaVu Sans", "sans-serif"}
	case strings.Contains(n, "courier") || strings.Contains(n, "mono") && !strings.Contains(n, "monotype") ||
		strings.Contains(n, "consol") || strings.Contains(n, "typewriter") || flags&1 != 0:
		fams = []string{"Courier New", "Liberation Mono", "Nimbus Mono PS", "DejaVu Sans Mono", "monospace"}
	case strings.Contains(n, "times") || strings.Contains(n, "roman") || strings.Contains(n, "serif") && !strings.Contains(n, "sans") ||
		strings.Contains(n, "georgia") || strings.Contains(n, "garamond") || strings.Contains(n, "minion") ||
		strings.Contains(n, "palatino") || strings.Contains(n, "bookman") || strings.Contains(n, "schoolbook") ||
		strings.Contains(n, "cambria") || strings.Contains(n, "antiqua") || strings.Contains(n, "charter") ||
		strings.Contains(n, "utopia") || strings.Contains(n, "baskerville") || strings.Contains(n, "caslon") ||
		(flags&2 != 0 && !strings.Contains(n, "sans") && !strings.Contains(n, "arial") && !strings.Contains(n, "helv")):
		fams = []string{"Times New Roman", "Liberation Serif", "Nimbus Roman", "DejaVu Serif", "serif"}
	default:
		fams = []string{"Arial", "Helvetica", "Liberation Sans", "Nimbus Sans", "DejaVu Sans", "sans-serif"}
	}
	return db.Match(fams, weight, style, 100)
}

// segsToPath converts glyph outlines to a gfx path through m.
func segsToPath(segs []sfnt.Segment, m geom.Matrix) *gfx.Path {
	p := gfx.NewPath()
	pt := func(q sfnt.Point) geom.Point { return m.Apply(geom.Pt(q.X, q.Y)) }
	open := false
	for _, s := range segs {
		switch s.Op {
		case sfnt.SegMoveTo:
			if open {
				p.Close()
			}
			a := pt(s.Args[0])
			p.MoveTo(a.X, a.Y)
			open = true
		case sfnt.SegLineTo:
			a := pt(s.Args[0])
			p.LineTo(a.X, a.Y)
		case sfnt.SegQuadTo:
			a, b := pt(s.Args[0]), pt(s.Args[1])
			p.QuadTo(a.X, a.Y, b.X, b.Y)
		case sfnt.SegCubeTo:
			a, b, c := pt(s.Args[0]), pt(s.Args[1]), pt(s.Args[2])
			p.CubicTo(a.X, a.Y, b.X, b.Y, c.X, c.Y)
		}
	}
	if open {
		p.Close()
	}
	return p
}

var errNoFont = errors.New("pdf: no font")
