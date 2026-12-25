package text

// Minimal GSUB support: ligature substitution (lookup type 4, also inside
// extension lookups, type 7) for the standard ligature features ("liga",
// "rlig", "clig"). That is enough for icon fonts (Material Icons map
// words such as "home" to a single glyph) and common Latin ligatures.
// Script and language systems are not distinguished: every lookup of a
// ligature feature applies. Parsing is bounded and recovers from panics.

import (
	"encoding/binary"
	"sort"
)

// Ligature replaces a glyph sequence (first glyph + Comps) with Glyph.
type Ligature struct {
	Comps []GlyphID // components after the first glyph
	Glyph GlyphID
}

// ligatureTable maps a first glyph to its candidate ligatures in lookup
// order (the first match applies).
type ligatureTable map[GlyphID][]Ligature

const (
	maxGSUBLookups = 2048
	maxLigatures   = 32768
	maxLigComps    = 32
)

// ligaturer is implemented by faces with GSUB ligatures.
type ligaturer interface {
	ligatures(g GlyphID) []Ligature
}

type rd []byte

func (b rd) u16(off int) (int, bool) {
	if off < 0 || off+2 > len(b) {
		return 0, false
	}
	return int(binary.BigEndian.Uint16(b[off:])), true
}

func (b rd) u32(off int) (int, bool) {
	if off < 0 || off+4 > len(b) {
		return 0, false
	}
	v := binary.BigEndian.Uint32(b[off:])
	if v > 1<<30 {
		return 0, false
	}
	return int(v), true
}

func (b rd) sub(off int) rd {
	if off < 0 || off >= len(b) {
		return nil
	}
	return b[off:]
}

// parseGSUBLigatures collects the ligature substitutions of the liga,
// rlig and clig features.
func parseGSUBLigatures(gsub []byte) ligatureTable {
	b := rd(gsub)
	major, _ := b.u16(0)
	if major != 1 {
		return nil
	}
	featOff, ok1 := b.u16(6)
	lookOff, ok2 := b.u16(8)
	if !ok1 || !ok2 {
		return nil
	}
	feats := b.sub(featOff)
	looks := b.sub(lookOff)
	nf, _ := feats.u16(0)
	want := map[int]bool{}
	for i := 0; i < nf && i < 4096; i++ {
		rec := 2 + 6*i
		if rec+6 > len(feats) {
			break
		}
		tag := string(feats[rec : rec+4])
		if tag != "liga" && tag != "rlig" && tag != "clig" {
			continue
		}
		fo, _ := feats.u16(rec + 4)
		ft := feats.sub(fo)
		n, _ := ft.u16(2)
		for k := 0; k < n && k < maxGSUBLookups; k++ {
			if li, ok := ft.u16(4 + 2*k); ok {
				want[li] = true
			}
		}
	}
	if len(want) == 0 {
		return nil
	}
	idxs := make([]int, 0, len(want))
	for li := range want {
		idxs = append(idxs, li)
	}
	sort.Ints(idxs)
	nl, _ := looks.u16(0)
	t := ligatureTable{}
	total := 0
	for _, li := range idxs {
		if li >= nl {
			continue
		}
		lo, ok := looks.u16(2 + 2*li)
		if !ok {
			continue
		}
		lk := looks.sub(lo)
		typ, _ := lk.u16(0)
		ns, _ := lk.u16(4)
		for s := 0; s < ns && s < 1024; s++ {
			so, ok := lk.u16(6 + 2*s)
			if !ok {
				break
			}
			st := lk.sub(so)
			styp := typ
			if typ == 7 { // extension
				et, _ := st.u16(2)
				eo, ok := st.u32(4)
				if !ok {
					continue
				}
				styp = et
				st = st.sub(eo)
			}
			if styp != 4 {
				continue
			}
			total = parseLigatureSubst(st, t, total)
			if total >= maxLigatures {
				return t
			}
		}
	}
	if len(t) == 0 {
		return nil
	}
	return t
}

// parseLigatureSubst parses a LigatureSubstFormat1 subtable into t.
func parseLigatureSubst(st rd, t ligatureTable, total int) int {
	if f, _ := st.u16(0); f != 1 {
		return total
	}
	covOff, _ := st.u16(2)
	cov := coverageGlyphs(st.sub(covOff))
	nsets, _ := st.u16(4)
	for i := 0; i < nsets && i < len(cov); i++ {
		so, ok := st.u16(6 + 2*i)
		if !ok {
			break
		}
		set := st.sub(so)
		nl, _ := set.u16(0)
		for k := 0; k < nl; k++ {
			lo, ok := set.u16(2 + 2*k)
			if !ok {
				break
			}
			lig := set.sub(lo)
			g, ok1 := lig.u16(0)
			nc, ok2 := lig.u16(2)
			if !ok1 || !ok2 || nc < 1 || nc > maxLigComps {
				continue
			}
			comps := make([]GlyphID, 0, nc-1)
			good := true
			for c := 1; c < nc; c++ {
				v, ok := lig.u16(4 + 2*(c-1))
				if !ok {
					good = false
					break
				}
				comps = append(comps, GlyphID(v))
			}
			if !good {
				continue
			}
			first := cov[i]
			t[first] = append(t[first], Ligature{Comps: comps, Glyph: GlyphID(g)})
			total += nc
			if total >= maxLigatures {
				return total
			}
		}
	}
	return total
}

// coverageGlyphs lists the glyphs of a coverage table in coverage index
// order.
func coverageGlyphs(c rd) []GlyphID {
	f, _ := c.u16(0)
	n, _ := c.u16(2)
	var out []GlyphID
	switch f {
	case 1:
		for i := 0; i < n; i++ {
			g, ok := c.u16(4 + 2*i)
			if !ok {
				break
			}
			out = append(out, GlyphID(g))
		}
	case 2:
		for i := 0; i < n; i++ {
			r := 4 + 6*i
			s, ok1 := c.u16(r)
			e, ok2 := c.u16(r + 2)
			ci, ok3 := c.u16(r + 4)
			if !ok1 || !ok2 || !ok3 || e < s || e-s > 65535 {
				break
			}
			for len(out) < ci {
				out = append(out, 0) // malformed gap
			}
			for g := s; g <= e && len(out) < 70000; g++ {
				out = append(out, GlyphID(g))
			}
		}
	}
	return out
}

// applyLigatures substitutes ligatures in a shaped run (logical order).
// Glyphs combine only when they come from the same face; the ligature
// keeps the first glyph's cluster.
func applyLigatures(out Glyphs, size float64) Glyphs {
	w := 0
	for i := 0; i < len(out); {
		g := out[i]
		lf, ok := baseFace(g.Face).(ligaturer)
		if ok {
			if cands := lf.ligatures(g.ID); len(cands) > 0 {
				matched := false
				for _, l := range cands {
					if i+len(l.Comps) >= len(out) {
						continue
					}
					m := true
					for k, c := range l.Comps {
						n := out[i+1+k]
						if n.ID != c || baseFace(n.Face) != baseFace(g.Face) {
							m = false
							break
						}
					}
					if !m {
						continue
					}
					g.ID = l.Glyph
					g.Advance = g.Face.Advance(l.Glyph) * size
					out[w] = g
					w++
					i += 1 + len(l.Comps)
					matched = true
					break
				}
				if matched {
					continue
				}
			}
		}
		out[w] = out[i]
		w++
		i++
	}
	out = out[:w]
	x := 0.0
	for k := range out {
		out[k].X = x
		x += out[k].Advance
	}
	return out
}
