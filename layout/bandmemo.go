package layout

import (
	"math"

	"browser/internal/geom"
)

// Band scan memo.
//
// A page whose display list is patched in place frame after frame (a CSS
// animation of paint-only properties: amazon.fr's skeleton shimmer,
// RestylePaint) has its visible bands hashed again every frame
// (BandItemsFor), and a band scan used to transform, clip and hash every
// item of the page anew. The memo keeps, per display item, what a scan
// derives from the item alone: the bands its ink touches and, once the
// item fell in a scanned band, the hash of the item alone and its ink.
// A scan of the same display list, geometry and scroll state recomputes
// only the items patched since (displayList.patchLog, as viewMemo); the
// hashes of the open effect groups are mixed into the item hashes on
// every scan (a patched group changes the hashes of its items).
//
// Validity: the memo holds for one display list (a new tree or a rebuilt
// list starts again) at one geometry generation (GeometryGen: transform
// and clip changes start again), one viewport scroll offset, no element
// scroll since (SetScroll drops it) and one band height; it is built
// only by the second scan in a row in one such state. Items whose
// hash is not stable (filters past the hashing budget get a nonce) are
// hashed on every scan, as before.
type bandMemo struct {
	dl     *displayList // the list ents describe (nil: no entries)
	gen    int          // dl.gen the entries describe
	logLen int          // len(dl.patchLog) at gen
	sx, sy float64
	bh     float64
	ents   []bandEnt // by display item index
	// the state of the last scan that kept no entries: entries are
	// built by the second scan in a row of the same list, geometry,
	// viewport scroll offset and band height, so that a page scrolling
	// or laid out again every frame (loading) pays no memo upkeep
	lastDL         *displayList
	lastGeo        int
	lastSX, lastSY float64
	lastBH         float64
}

// bandEnt is what the memo knows of one display item.
type bandEnt struct {
	ih     uint64    // hash of the item alone (bmHash)
	ink    geom.Rect // document ink, bounded by the clip chain (bmHash)
	lo, hi int32     // bands touched (bmRange; clamped to ±maxMemoBand)
	flags  uint8
}

const (
	bmRange   = 1 << iota // lo, hi, bmSkip, bmAll and bmClipped are known
	bmHash                // ih and ink are known
	bmSkip                // clipped out: paints in no band
	bmAll                 // no finite extent: every band
	bmClipped             // the clip chain bounds the ink
)

// maxMemoBand bounds the band indexes kept (far beyond any document a
// tile cache bands: tileCache keys hold 24 bits of band index).
const maxMemoBand = 1 << 30

// bandMemoFor returns the band scan memo entries of the current
// display list for band height bh, brought up to date with the items
// patched since they were last used; nil when none are kept (scan
// without).
func (t *Tree) bandMemoFor(bh float64) []bandEnt {
	dl := t.dl
	m := t.bmemo
	if m == nil {
		m = &bandMemo{}
		t.bmemo = m
	}
	n := len(dl.items)
	if m.dl == dl && len(m.ents) == n && m.gen >= dl.logBase && m.gen <= dl.gen && dl.geoGen <= m.gen &&
		m.logLen <= len(dl.patchLog) && m.sx == t.scrollX && m.sy == t.scrollY && m.bh == bh {
		if m.gen != dl.gen {
			log := dl.patchLog[m.logLen:]
			if len(log) > n/2 {
				clear(m.ents)
			} else {
				for _, i := range log {
					if i >= 0 && int(i) < n {
						m.ents[i].flags = 0
					}
				}
			}
			m.gen, m.logLen = dl.gen, len(dl.patchLog)
		}
		return m.ents
	}
	same := m.lastDL == dl && m.lastGeo == dl.geoGen && m.lastSX == t.scrollX && m.lastSY == t.scrollY && m.lastBH == bh
	m.lastDL, m.lastGeo, m.lastSX, m.lastSY, m.lastBH = dl, dl.geoGen, t.scrollX, t.scrollY, bh
	if !same {
		m.dl = nil
		return nil
	}
	if cap(m.ents) >= n && cap(m.ents) <= 2*n+64 {
		m.ents = m.ents[:n]
		clear(m.ents)
	} else {
		m.ents = make([]bandEnt, n)
	}
	m.dl, m.gen, m.logLen = dl, dl.gen, len(dl.patchLog)
	m.sx, m.sy, m.bh = t.scrollX, t.scrollY, bh
	return m.ents
}

// dropBandMemo forgets the band scan memo (an element scroll moved what
// items paint where).
func (t *Tree) dropBandMemo() {
	if t != nil && t.bmemo != nil {
		t.bmemo.dl, t.bmemo.lastDL = nil, nil
	}
}

// DropPaintMemos releases the memos the paint summaries keep between
// frames (band scans, view item passes): a page that stops painting (a
// background tab) gives their memory back; the next paint starts them
// again.
func (t *Tree) DropPaintMemos() {
	if t == nil {
		return
	}
	t.bmemo = nil
	t.vmemo = [2]*viewMemo{}
}

// memoRange fills the band range of item it (not a hit or group
// boundary) into its memo entry e, as a band scan derives it:
// the item's box grown by its ink margin and BandMargin, transformed,
// bounded by its clip chain.
func (t *Tree) memoRange(e *bandEnt, it *ditem, gen int, clipMemo map[*clipNode]clipBound, bh float64) {
	e.flags = e.flags&^(bmSkip|bmAll|bmClipped) | bmRange
	if it.kind == dCanvas {
		e.flags |= bmAll
		return
	}
	r := it.rect
	m := inkMargin(it) + BandMargin
	wm := it.sp.worldMatrix(gen)
	r = geom.Rect{Min: geom.Pt(r.Min.X-m, r.Min.Y-m), Max: geom.Pt(r.Max.X+m, r.Max.Y+m)}
	d := xformRect(wm, r)
	cb, clipped := clipDocBounds(it.clip, gen, clipMemo)
	clipped = clipped && finiteRect(d)
	if clipped {
		// an item clipped out of a band paints nothing there (a
		// running animation in a hidden carousel slide must not
		// invalidate the bands its unclipped box spans)
		if !rectsIntersect(d, cb) {
			e.flags |= bmSkip
			return
		}
		d = d.Intersect(cb)
		e.flags |= bmClipped
	}
	if !finiteRect(d) {
		e.flags |= bmAll
		return
	}
	e.lo, e.hi = memoBand(d.Min.Y/bh), memoBand(d.Max.Y/bh)
}

// memoBand returns the band of document offset v (in bands), clamped to
// ±maxMemoBand.
func memoBand(v float64) int32 {
	return int32(math.Min(math.Max(math.Floor(v), -maxMemoBand), maxMemoBand))
}

// memoItem returns the hash of item it alone and its document ink
// (bounded by the clip chain when memoRange finds it clipped), from its
// memo entry e when known.
func (t *Tree) memoItem(e *bandEnt, it *ditem, gen int, clipMemo map[*clipNode]clipBound, bh float64) (uint64, geom.Rect) {
	if e.flags&bmHash != 0 {
		return e.ih, e.ink
	}
	drawn := it.kind != dCanvas && it.kind != dPush && it.kind != dPop && it.kind != dHit
	if drawn && e.flags&bmRange == 0 {
		t.memoRange(e, it, gen, clipMemo, bh) // (bmClipped)
	}
	var h hasher
	h.reset()
	t.hashItem(&h, it, gen)
	v := h.Sum64()
	ink := everything
	if drawn {
		ink = docInk(it, it.sp.worldMatrix(gen))
		if e.flags&bmClipped != 0 {
			cb, _ := clipDocBounds(it.clip, gen, clipMemo)
			if ink = ink.Intersect(cb); ink.Empty() {
				ink = geom.Rect{Min: ink.Min, Max: ink.Min}
			}
		}
	}
	if len(it.filters) == 0 {
		// (a filter list past the hashing budget hashes to a nonce: not
		// kept, so that every scan sees it change, as before)
		e.ih, e.ink = v, ink
		e.flags |= bmHash
	}
	return v, ink
}

// bandComb mixes the hash of the open effect groups a into the hash of
// an item alone b (a band scan's item hash). b is a seeded hash already:
// a cheap 64-bit mix of a (splitmix64's finalizer) keeps the scan at one
// hash per item, as when the groups were hashed with the item.
func bandComb(a, b uint64) uint64 {
	a += 0x9e3779b97f4a7c15
	a = (a ^ a>>30) * 0xbf58476d1ce4e5b9
	a = (a ^ a>>27) * 0x94d049bb133111eb
	return a ^ a>>31 ^ b
}
