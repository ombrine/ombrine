package text

import (
	"encoding/binary"
	"math"
	"sort"
	"sync"
	"sync/atomic"

	"browser/gfx/text/ot"
	"browser/gfx/text/otvar"
)

// OpenType layout integration: each sfntFace lazily builds an ot.Font
// from its GDEF/GSUB/GPOS tables; variable instances share the tables and
// add their normalized coordinates.

const maxLayoutTable = 32 << 20

type otState struct {
	once  sync.Once
	font  *ot.Font
	cmap  *cmap14
	color bool // has COLR, CBDT or sbix
}

// otState returns the layout state of f's variation root. It lives in the
// root face (not in a global map keyed by face, which kept every web font
// of every closed document alive).
func (f *sfntFace) otState() *otState {
	root := f.varRoot()
	st := &root.ots
	st.once.Do(func() {
		defer func() {
			if recover() != nil {
				st.font = ot.New(nil, nil, nil)
			}
		}()
		st.font = ot.New(root.rawTable("GDEF", maxLayoutTable), root.rawTable("GSUB", maxLayoutTable), root.rawTable("GPOS", maxLayoutTable))
		if !st.font.HasGSUB() {
			st.font.SetMorx(root.rawTable("morx", maxLayoutTable)) // Apple fonts: emoji sequences
		}
		st.cmap = parseCmap14(root.rawTable("cmap", maxCmapTable))
		st.color = hasTable(root, "COLR") || hasTable(root, "CBDT") || hasTable(root, "sbix")
	})
	return st
}

func hasTable(f *sfntFace, tag string) bool {
	if f.lazy.has(tag) { // left in the file (lazyfont.go)
		return true
	}
	f.rawTable("head", 0) // ensure dir parsed
	f.dirMu.Lock()
	defer f.dirMu.Unlock()
	if f.dir == nil {
		return false
	}
	_, ok := f.dir.tables[tag]
	return ok
}

// otFont returns the layout engine font for this face (with variation
// coordinates for variable instances).
func (f *sfntFace) otFont() *ot.Font {
	st := f.otState()
	coords := f.normCoords()
	if len(coords) == 0 {
		return st.font
	}
	f.mu.Lock()
	cached := f.otInst
	f.mu.Unlock()
	if cached != nil {
		return cached
	}
	var store func(outer, inner uint16, coords []float64) float64
	if vs := st.font.GDEFVarStore(); vs != nil {
		if ivs, err := otvar.ParseItemVariationStore(vs); err == nil && ivs != nil {
			store = func(outer, inner uint16, c []float64) float64 { return ivs.Delta(outer, inner, c) }
		}
	}
	inst := st.font.WithVariations(coords, store)
	f.mu.Lock()
	f.otInst = inst
	f.mu.Unlock()
	return inst
}

// isColorFace reports whether the face is a color (emoji) font.
func isColorFace(face Face) bool {
	sf, ok := baseFace(face).(*sfntFace)
	if !ok {
		return false
	}
	return sf.otState().color
}

// otFuncs adapts a face to ot.FontFuncs (font units).
type otFuncs struct {
	f    *sfntFace
	upem float64
	cm   *cmap14
}

func (o *otFuncs) NominalGlyph(r rune) (uint16, bool) {
	g, ok := o.f.GlyphIndex(r)
	return uint16(g), ok
}

func (o *otFuncs) Advance(g uint16) float64 { return o.f.Advance(GlyphID(g)) * o.upem }

func (o *otFuncs) LegacyKern(a, b uint16) float64 {
	return o.f.Kern(GlyphID(a), GlyphID(b)) * o.upem
}

func (o *otFuncs) Extents(g uint16) (x0, y0, x1, y1 float64, ok bool) {
	b, ok := o.f.pathBounds(GlyphID(g))
	if !ok {
		return 0, 0, 0, 0, false
	}
	return b.Min.X * o.upem, -b.Max.Y * o.upem, b.Max.X * o.upem, -b.Min.Y * o.upem, true
}

func (o *otFuncs) VariationGlyph(r, vs rune) (uint16, bool) {
	if o.cm == nil {
		return 0, false
	}
	g, def, ok := o.cm.lookup(r, vs)
	if !ok {
		return 0, false
	}
	if def {
		return o.NominalGlyph(r)
	}
	return g, g != 0
}

// ---- cmap format 14 (Unicode variation sequences) ----

type cmap14 struct {
	d []byte
}

func parseCmap14(b []byte) *cmap14 {
	if len(b) < 4 {
		return nil
	}
	n := int(u16(b, 2))
	for i := 0; i < n && 4+8*i+8 <= len(b); i++ {
		pid, eid := u16(b, 4+8*i), u16(b, 6+8*i)
		off := int(u32(b, 8+8*i))
		if pid == 0 && eid == 5 && off+10 <= len(b) && u16(b, off) == 14 {
			l := int(u32(b, off+2))
			if l > len(b)-off || l < 10 {
				l = len(b) - off
			}
			return &cmap14{d: b[off : off+l]}
		}
	}
	return nil
}

func u24(b []byte, i int) uint32 {
	if i+3 > len(b) {
		return 0
	}
	return uint32(b[i])<<16 | uint32(b[i+1])<<8 | uint32(b[i+2])
}

// lookup returns (glyph, isDefault, found) for the sequence r+vs.
func (c *cmap14) lookup(r, vs rune) (uint16, bool, bool) {
	b := c.d
	n := int(u32(b, 6))
	if n > (len(b)-10)/11 {
		n = (len(b) - 10) / 11
	}
	i := sort.Search(n, func(i int) bool { return rune(u24(b, 10+11*i)) >= vs })
	if i >= n || rune(u24(b, 10+11*i)) != vs {
		return 0, false, false
	}
	rec := 10 + 11*i
	if do := int(u32(b, rec+3)); do > 0 && do+4 <= len(b) {
		cnt := int(u32(b, do))
		if cnt > (len(b)-do-4)/4 {
			cnt = (len(b) - do - 4) / 4
		}
		k := sort.Search(cnt, func(k int) bool {
			s := rune(u24(b, do+4+4*k))
			return s+rune(b[do+4+4*k+3]) >= r
		})
		if k < cnt && rune(u24(b, do+4+4*k)) <= r {
			return 0, true, true
		}
	}
	if no := int(u32(b, rec+7)); no > 0 && no+4 <= len(b) {
		cnt := int(u32(b, no))
		if cnt > (len(b)-no-4)/5 {
			cnt = (len(b) - no - 4) / 5
		}
		k := sort.Search(cnt, func(k int) bool { return rune(u24(b, no+4+5*k)) >= r })
		if k < cnt && rune(u24(b, no+4+5*k)) == r {
			return binary.BigEndian.Uint16(b[no+4+5*k+3:]), false, true
		}
	}
	return 0, false, false
}

// fastCache is a lock-free cache of cmap results for U+0000..U+00FF and of
// advances for the first 4096 glyphs (the hot set of most text).
type fastCache struct {
	cmap  [256]atomic.Int32   // glyph+1, -1 = missing, 0 = unknown
	adv   [4096]atomic.Uint64 // float64 bits | 1<<63 marker in a separate bit is impossible; use valid flag array
	advOK [4096]atomic.Bool
}

func (c *fastCache) glyph(r rune) (int32, bool) {
	if r < 0 || r >= 256 {
		return 0, false
	}
	v := c.cmap[r].Load()
	if v == 0 {
		return 0, false
	}
	if v < 0 {
		return -1, true
	}
	return v - 1, true
}

func (c *fastCache) setGlyph(r rune, g int32) {
	if r < 0 || r >= 256 {
		return
	}
	if g <= 0 {
		c.cmap[r].Store(-1)
	} else {
		c.cmap[r].Store(g + 1)
	}
}

func (c *fastCache) advance(g GlyphID) (float64, bool) {
	if int(g) >= len(c.adv) || !c.advOK[g].Load() {
		return 0, false
	}
	return math.Float64frombits(c.adv[g].Load()), true
}

func (c *fastCache) setAdvance(g GlyphID, v float64) {
	if int(g) >= len(c.adv) {
		return
	}
	c.adv[g].Store(math.Float64bits(v))
	c.advOK[g].Store(true)
}
