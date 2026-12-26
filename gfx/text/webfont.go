package text

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"golang.org/x/image/font/gofont/goregular"

	"browser/gfx"
	"browser/gfx/text/ot"
	"browser/gfx/text/woff"
)

// Document font databases and lazily loaded web fonts.
//
// A document database (FontDB.NewDocumentDB) sees the embedded and system
// faces of its parent and holds the document's own @font-face / FontFace
// faces. Those are registered before their data is known
// (AddPendingWebFont) and take part in font matching right away, as CSS
// Fonts 4 §5 requires:
//
//   - the faces of a family that tie after the stretch/style/weight
//     narrowing form one segmented (composite) face; each character uses
//     the most recently defined face whose unicode-range includes it and
//     that has a glyph for it;
//   - when that face is not loaded yet, its load is requested (the need
//     callback) and the character falls back to the next family. During
//     the face's block period (font-display) the fallback is rendered
//     invisibly: shaping reserves its advances, drawing skips it;
//   - failed faces are ignored.
//
// State changes made by the owner (SetData, SetFailed, EndBlock, Remove,
// MarkLoading) bump the database generation, so callers caching Match
// results (layout) match and lay out again.

// webState is the load state of a lazily loaded web face.
type webState struct {
	status  WebFaceStatus
	block   bool      // font-display has a block period
	until   time.Time // no block period for a load starting after this (zero: none)
	hidden  bool      // in the block period: fallback text is invisible
	need    func()    // called (once) when rendering first needs the face
	removed bool
	adj     *faceAdjust
	// pre is the face parsed from data the owner already holds (Preload):
	// the first use installs it at once instead of requesting a load
	pre     *sfntFace
	preData []byte
}

// WebFaceStatus is the rendering state of a web face.
type WebFaceStatus int

const (
	WebFaceUnloaded WebFaceStatus = iota // not requested yet
	WebFaceLoading                       // requested, data not available yet
	WebFaceLoaded                        // usable
	WebFaceFailed                        // failed (or given up: font-display failure period)
)

func (s WebFaceStatus) String() string {
	switch s {
	case WebFaceLoading:
		return "loading"
	case WebFaceLoaded:
		return "loaded"
	case WebFaceFailed:
		return "error"
	}
	return "unloaded"
}

// MetricOverride is an ascent/descent/line-gap override descriptor: when
// Set, the metric is Value times the (size-adjusted) font size.
type MetricOverride struct {
	Set   bool
	Value float64
}

// faceAdjust holds the @font-face descriptors that change how a face
// renders: size-adjust, metric overrides, font-feature-settings and
// font-variation-settings.
type faceAdjust struct {
	size                     float64 // size-adjust multiplier (1 = none)
	ascent, descent, lineGap MetricOverride
	feats                    []ot.FeatureSetting
	vars                     []Variation
	raw                      Metrics // metrics before adjustment
}

func newFaceAdjust(desc WebFontDescriptor) *faceAdjust {
	a := &faceAdjust{size: desc.SizeAdjust, ascent: desc.AscentOverride, descent: desc.DescentOverride, lineGap: desc.LineGapOverride}
	if !(a.size > 0) || math.IsInf(a.size, 0) {
		a.size = 1
	}
	if a.size > 100 {
		a.size = 100
	}
	for i, f := range desc.Features {
		if i >= 64 {
			break
		}
		if len(f.Tag) == 4 {
			a.feats = append(a.feats, ot.FeatureSetting{Tag: f.Tag, Value: f.Value})
		}
	}
	for i, v := range desc.Variations {
		if i >= 64 {
			break
		}
		if len(v.Tag) == 4 && finite(v.Value) {
			a.vars = append(a.vars, v)
		}
	}
	for _, o := range []*MetricOverride{&a.ascent, &a.descent, &a.lineGap} {
		if o.Set && (!(o.Value >= 0) || math.IsInf(o.Value, 0)) {
			*o = MetricOverride{}
		}
		if o.Value > 100 {
			o.Value = 100
		}
	}
	if a.size == 1 && !a.ascent.Set && !a.descent.Set && !a.lineGap.Set && a.feats == nil && a.vars == nil {
		return nil
	}
	return a
}

// apply returns m with size-adjust and the overrides applied.
func (a *faceAdjust) apply(m Metrics) Metrics {
	if a == nil {
		return m
	}
	s := a.size
	upem := m.UnitsPerEm
	m.Ascent *= s
	m.Descent *= s
	m.LineGap *= s
	m.XHeight *= s
	m.CapHeight *= s
	m.UnderlinePosition *= s
	m.UnderlineThickness *= s
	m.StrikeoutPosition *= s
	m.StrikeoutThickness *= s
	if a.ascent.Set {
		m.Ascent = a.ascent.Value * s
	}
	if a.descent.Set {
		m.Descent = a.descent.Value * s
	}
	if a.lineGap.Set {
		m.LineGap = a.lineGap.Value * s
	}
	m.UnitsPerEm = upem
	return m
}

// setAdjust installs the descriptor adjustments on a freshly parsed face.
func (f *sfntFace) setAdjust(a *faceAdjust) {
	if a == nil {
		return
	}
	cp := *a
	cp.raw = f.metrics
	f.adj = &cp
	f.metrics = cp.apply(cp.raw)
}

// sizeAdjust returns the size-adjust multiplier of f (1 when none).
func (f *sfntFace) sizeAdjust() float64 {
	if f == nil || f.adj == nil {
		return 1
	}
	return f.adj.size
}

// SizeAdjust returns the @font-face size-adjust multiplier of the face
// that renders glyphs of face (1 when none).
func SizeAdjust(face Face) float64 {
	if sf, ok := baseFace(face).(*sfntFace); ok {
		return sf.sizeAdjust()
	}
	return 1
}

// normRanges sorts and merges code point ranges.
func normRanges(in [][2]rune) runeRanges {
	var rr runeRanges
	for _, r := range in {
		if r[0] > r[1] || r[1] < 0 {
			continue
		}
		if r[0] < 0 {
			r[0] = 0
		}
		rr = append(rr, r)
		if len(rr) >= 4096 {
			break
		}
	}
	if len(rr) == 0 {
		return nil
	}
	sort.Slice(rr, func(i, j int) bool { return rr[i][0] < rr[j][0] })
	out := rr[:1]
	for _, r := range rr[1:] {
		last := &out[len(out)-1]
		if r[0] <= last[1]+1 {
			if r[1] > last[1] {
				last[1] = r[1]
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// NewDocumentDB returns a font database for one document. It matches the
// embedded and system faces of db and holds web fonts of its own (added
// with AddWebFont or AddPendingWebFont), which never leak into db or into
// other documents. Per-character system fallback never uses web fonts.
func (db *FontDB) NewDocumentDB() *FontDB {
	root := db
	for root.parent != nil {
		root = root.parent
	}
	return &FontDB{byKey: map[string][]*faceEntry{}, scanned: true, fallback: map[fallbackKey]*faceEntry{},
		plat: root.plat, DefaultFamily: root.DefaultFamily, parent: root}
}

// MaxDocumentWebFaces caps the faces registered in one document database.
const MaxDocumentWebFaces = 2000

// WebFace is a web font face registered with AddPendingWebFont. Its
// methods are safe for concurrent use.
type WebFace struct {
	db *FontDB
	e  *faceEntry
}

// AddPendingWebFont registers an @font-face face whose data is not loaded
// yet under the CSS family name. need is called, at most once, the first
// time rendering needs the face (text of the family whose characters are
// in its unicode-range). It is called while the database is locked: it
// must not block or call back into the database (queue work instead).
func (db *FontDB) AddPendingWebFont(family string, desc WebFontDescriptor, need func()) (*WebFace, error) {
	fam := strings.Trim(strings.TrimSpace(family), `"'`)
	if normKey(fam) == "" {
		return nil, errors.New("text: empty font family")
	}
	e := &faceEntry{family: fam, origin: 2}
	desc.applyTo(e)
	e.web = &webState{block: desc.Block, until: desc.BlockUntil, need: need, adj: newFaceAdjust(desc)}
	db.mu.Lock()
	defer db.mu.Unlock()
	if len(db.entries) >= MaxDocumentWebFaces {
		return nil, fmt.Errorf("text: too many web fonts (%d)", len(db.entries))
	}
	db.addEntry(e)
	db.gen++
	return &WebFace{db: db, e: e}, nil
}

// applyTo sets the matching descriptors of a web face entry.
func (desc WebFontDescriptor) applyTo(e *faceEntry) {
	e.style = desc.Style
	e.weight, e.wmax = desc.Weight[0], desc.Weight[1]
	if e.weight == 0 && e.wmax == 0 {
		e.weight, e.wmax = 400, 400
	}
	if e.wmax < e.weight {
		e.wmax = e.weight
	}
	e.stretch, e.smax = desc.Stretch[0], desc.Stretch[1]
	if e.stretch == 0 && e.smax == 0 {
		e.stretch, e.smax = 100, 100
	}
	if e.smax < e.stretch {
		e.smax = e.stretch
	}
	if len(desc.UnicodeRanges) > 0 {
		e.unicode = normRanges(desc.UnicodeRanges)
	}
}

// Status returns the face's rendering state.
func (w *WebFace) Status() WebFaceStatus {
	w.db.mu.Lock()
	defer w.db.mu.Unlock()
	return w.e.web.status
}

// Hidden reports whether text waiting for the face is rendered invisibly
// (block period).
func (w *WebFace) Hidden() bool {
	w.db.mu.Lock()
	defer w.db.mu.Unlock()
	return w.e.web.hidden
}

// Covers reports whether the face's unicode-range includes r.
func (w *WebFace) Covers(r rune) bool {
	return w.e.unicode == nil || w.e.unicode.contains(r)
}

// MarkLoading moves an unloaded face to the loading state (its block
// period starts) without calling need: the owner started the load itself
// (FontFace.load()). It reports whether the state changed.
func (w *WebFace) MarkLoading() bool {
	db := w.db
	db.mu.Lock()
	defer db.mu.Unlock()
	ws := w.e.web
	if ws.removed || ws.status != WebFaceUnloaded {
		return false
	}
	ws.status = WebFaceLoading
	ws.hidden = ws.blocks()
	db.gen++
	return true
}

// blocks reports whether a load starting now has a block period.
func (ws *webState) blocks() bool {
	return ws.block && (ws.until.IsZero() || time.Now().Before(ws.until))
}

// requestLoad is called (db.mu held) when rendering needs an unloaded face.
func (db *FontDB) requestLoad(e *faceEntry) {
	ws := e.web
	if ws.status != WebFaceUnloaded || ws.removed {
		return
	}
	if ws.pre != nil {
		// the data is at hand (a font already fetched for another face):
		// loaded synchronously, as Chromium does for a memory cache hit
		db.installLocked(e, ws.pre, ws.preData, 0)
	} else {
		ws.status = WebFaceLoading
		ws.hidden = ws.blocks()
	}
	if ws.need != nil {
		func() {
			defer func() { recover() }()
			ws.need()
		}()
	}
}

// DecodeWebFont converts web font data (TTF, OTF, TTC, WOFF, WOFF2) to
// sfnt bytes, enforcing the size limits. The result may be shared between
// faces (SetData does not modify it).
func DecodeWebFont(data []byte) ([]byte, error) {
	return DecodeWebFontContext(context.Background(), data)
}

// DecodeWebFontContext is DecodeWebFont that stops with ctx's error once
// ctx is done (the requesting document closed). The WOFF/WOFF2
// conversion polls ctx and is bounded by woff.MaxWork.
func DecodeWebFontContext(ctx context.Context, data []byte) ([]byte, error) {
	if len(data) > MaxWebFontBytes {
		return nil, fmt.Errorf("text: web font too large (%d bytes)", len(data))
	}
	raw, err := woff.DecodeContext(ctx, data)
	if err != nil {
		return nil, err
	}
	if len(raw) > maxFontBytes {
		return nil, errors.New("text: decoded font too large")
	}
	return raw, nil
}

// SetData supplies the face's font data (any format DecodeWebFont
// accepts). On success the face becomes usable; on error its state is
// unchanged (the owner may try the next source, then SetFailed).
func (w *WebFace) SetData(data []byte) error {
	raw, err := DecodeWebFont(data)
	if err != nil {
		return err
	}
	face, err := newSFNTFace(raw, 0, nil)
	if err != nil {
		return err
	}
	return w.install(face, raw, 0)
}

// SetLocal uses the installed system font whose full name or PostScript
// name is name (CSS local()). It fails when there is none.
func (w *WebFace) SetLocal(name string) error {
	root := w.db
	for root.parent != nil {
		root = root.parent
	}
	data, idx, meta, ok := root.localFont(name)
	if !ok {
		return fmt.Errorf("text: local font %q not found", name)
	}
	face, err := newSFNTFace(data, idx, &meta)
	if err != nil {
		return err
	}
	return w.install(face, data, idx)
}

// Preload gives an unloaded face the font data (any format DecodeWebFont
// accepts) its first source would load, when the owner already holds it
// (the URL was fetched for another face): the first use then makes the
// face loaded synchronously instead of requesting a load and rendering
// the fallback (invisibly during a block period) until it arrives. The
// need callback is still called. A face that is no longer unloaded is
// left alone.
func (w *WebFace) Preload(data []byte) error {
	if w.Status() != WebFaceUnloaded {
		return nil
	}
	raw, err := DecodeWebFont(data)
	if err != nil {
		return err
	}
	face, err := newSFNTFace(raw, 0, nil)
	if err != nil {
		return err
	}
	db := w.db
	db.mu.Lock()
	defer db.mu.Unlock()
	if ws := w.e.web; !ws.removed && ws.status == WebFaceUnloaded {
		ws.pre, ws.preData = face, raw
	}
	return nil
}

func (w *WebFace) install(face *sfntFace, data []byte, idx int) error {
	db := w.db
	db.mu.Lock()
	defer db.mu.Unlock()
	e := w.e
	ws := e.web
	if ws.removed {
		return errors.New("text: web face removed")
	}
	if ws.status == WebFaceLoaded {
		return nil
	}
	db.installLocked(e, face, data, idx)
	return nil
}

// installLocked makes e loaded with face (db.mu held).
func (db *FontDB) installLocked(e *faceEntry, face *sfntFace, data []byte, idx int) {
	ws := e.web
	face.setAdjust(ws.adj)
	face.family, face.weight, face.style, face.stretch = e.family, e.weight, e.style, e.stretch
	if e.unicode != nil {
		face.cover = e.unicode
	}
	e.data, e.index = data, idx
	e.face = face
	e.vax = face.entryAxes()
	ws.status = WebFaceLoaded
	ws.hidden = false
	ws.pre, ws.preData = nil, nil
	db.gen++
}

// SetFailed marks the face failed (all sources failed, or its
// font-display failure period started): it is ignored by matching.
func (w *WebFace) SetFailed() {
	db := w.db
	db.mu.Lock()
	defer db.mu.Unlock()
	ws := w.e.web
	if ws.status == WebFaceFailed || ws.status == WebFaceLoaded {
		return
	}
	ws.status = WebFaceFailed
	ws.hidden = false
	db.gen++
}

// EndBlock ends the face's block period: text waiting for it is drawn
// with the fallback font from now on.
func (w *WebFace) EndBlock() {
	db := w.db
	db.mu.Lock()
	defer db.mu.Unlock()
	ws := w.e.web
	if !ws.hidden {
		return
	}
	ws.hidden = false
	db.gen++
}

// Remove unregisters the face (its rule or FontFace left the document).
func (w *WebFace) Remove() {
	db := w.db
	db.mu.Lock()
	defer db.mu.Unlock()
	e := w.e
	if e.web.removed {
		return
	}
	e.web.removed = true
	db.entries = removeEntry(db.entries, e)
	if l := removeEntry(db.byKey[e.key], e); len(l) > 0 {
		db.byKey[e.key] = l
	} else {
		delete(db.byKey, e.key)
	}
	e.face, e.data = nil, nil
	e.web.pre, e.web.preData = nil, nil
	db.gen++
}

func removeEntry(l []*faceEntry, e *faceEntry) []*faceEntry {
	for i, x := range l {
		if x == e {
			return append(l[:i:i], l[i+1:]...)
		}
	}
	return l
}

// entryMatchesLocal reports whether system face e matches normalized
// CSS local() key against its English or localized Full/PostScript names.
func entryMatchesLocal(e *faceEntry, key string) bool {
	if normKey(e.metaInfo.FullName) == key || normKey(e.metaInfo.PostScript) == key {
		return true
	}
	for _, n := range e.localNames {
		if n == key {
			return true
		}
	}
	return false
}

// localFont finds an installed face by full or PostScript name (case
// insensitive) and returns its sfnt data. db is a root database.
func (db *FontDB) localFont(name string) (data []byte, idx int, meta fontMeta, ok bool) {
	key := normKey(name)
	if key == "" {
		return nil, 0, fontMeta{}, false
	}
	db.mu.Lock()
	db.ensureScanned()
	var found *faceEntry
	for _, e := range db.entries {
		if e.origin != 1 {
			continue
		}
		if entryMatchesLocal(e, key) {
			found = e
			break
		}
	}
	var f *sfntFace
	if found != nil {
		f = db.load(found)
		meta = found.metaInfo
	}
	db.mu.Unlock()
	if f == nil || f.data == nil {
		return nil, 0, fontMeta{}, false
	}
	return f.data, f.index, meta, true
}

// ---- matching in document databases ----

// liveWeb returns the faces of a web family that can be used (not failed
// or removed). Caller holds db.mu.
func liveWeb(faces []*faceEntry) []*faceEntry {
	var out []*faceEntry
	for _, e := range faces {
		if e.origin != 2 {
			continue
		}
		if e.web != nil && (e.web.removed || e.web.status == WebFaceFailed) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// webFamily returns the segmented face of a document web family, or nil
// when the document defines no usable face for it.
func (db *FontDB) webFamily(fam string, weight int, style Style, stretch int, loadedOnly bool) *segFace {
	db.mu.Lock()
	defer db.mu.Unlock()
	faces := liveWeb(db.byKey[normKey(fam)])
	if len(faces) == 0 {
		return nil
	}
	cands := narrowFamily(faces, weight, style, stretch)
	// most recently defined first (CSS Fonts 4 §5.2: composite faces)
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].seq > cands[j].seq })
	return &segFace{db: db, members: cands, weight: weight, style: style, stretch: stretch, loadedOnly: loadedOnly, id: faceIDs.Add(1)}
}

// matchFamily matches one family of a root database.
func (db *FontDB) matchFamily(fam string, weight int, style Style, stretch int) Face {
	db.mu.Lock()
	defer db.mu.Unlock()
	faces := db.lookupFamily(fam)
	if len(faces) == 0 {
		return nil
	}
	return db.faceFor(matchInFamily(faces, weight, style, stretch), weight, style, stretch)
}

// MatchLoaded performs CSS font matching like Match, except unloaded or
// loading web fonts are skipped without requesting loads or producing
// invisible block-period text (HTML Canvas 2D / Chromium semantics).
func (db *FontDB) MatchLoaded(families []string, weight int, style Style, stretch int) Face {
	if weight <= 0 {
		weight = 400
	}
	if stretch <= 0 {
		stretch = 100
	}
	if f := db.cellFace(weight, style); f != nil {
		return f
	}
	if db.parent != nil {
		return db.matchDocument(families, weight, style, stretch, true)
	}
	return db.Match(families, weight, style, stretch)
}

// matchDocument is Match for a document database.
func (db *FontDB) matchDocument(families []string, weight int, style Style, stretch int, loadedOnly bool) Face {
	root := db.parent
	mf := &MatchedFace{db: root, doc: db, weight: weight, style: style, stretch: stretch}
	for _, fam := range families {
		if sf := db.webFamily(fam, weight, style, stretch, loadedOnly); sf != nil {
			mf.list = append(mf.list, sf)
			continue
		}
		if f := root.matchFamily(fam, weight, style, stretch); f != nil {
			mf.list = append(mf.list, f)
		}
	}
	for _, fam := range []string{db.DefaultFamily, "Go"} {
		if f := root.matchFamily(fam, weight, style, stretch); f != nil {
			mf.list = append(mf.list, f)
		}
	}
	// the first available font (CSS Fonts 4 §5.4): the first family
	// whose face for U+0020 is loaded; web faces still loading are
	// skipped (their fallback provides the metrics until they arrive)
	for _, f := range mf.list {
		if sf, ok := f.(*segFace); ok {
			if p := sf.primaryFace(); p != nil {
				mf.primary = p
				break
			}
			continue
		}
		mf.primary = f
		break
	}
	if mf.primary == nil {
		// only web families still loading: the UA default provides the
		// metrics meanwhile
		for _, fam := range []string{db.DefaultFamily, "Go"} {
			if f := root.matchFamily(fam, weight, style, stretch); f != nil {
				mf.primary = f
				break
			}
		}
	}
	if mf.primary == nil {
		f, _ := newSFNTFace(goregular.TTF, 0, nil)
		mf.list = append(mf.list, f)
		mf.primary = f
	}
	return mf
}

// segFace is the segmented face of a web family in a matched list: the
// faces that tie after narrowing, most recently defined first.
type segFace struct {
	db         *FontDB
	members    []*faceEntry
	weight     int
	style      Style
	stretch    int
	loadedOnly bool // skip unloaded/loading web faces without starting loads
	id         uint64
}

// memberFace returns the usable face of a loaded member (db.mu held).
func (sf *segFace) memberFace(e *faceEntry) Face {
	return sf.db.faceFor(e, sf.weight, sf.style, sf.stretch)
}

// resolve returns the face that renders cluster cl, or nil when no
// member does. blocked reports that the member responsible for cl is
// loading in its block period (the fallback must be invisible). Loads of
// needed members are requested.
func (sf *segFace) resolve(cl []rune) (f Face, blocked bool) {
	base := cl[0]
	for _, r := range cl {
		if !ot.IsDefaultIgnorable(r) {
			base = r
			break
		}
	}
	db := sf.db
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, e := range sf.members {
		if e.unicode != nil && !e.unicode.contains(base) {
			continue
		}
		ws := e.web
		if ws != nil {
			if ws.removed || ws.status == WebFaceFailed {
				continue
			}
			if sf.loadedOnly {
				if ws.status != WebFaceLoaded {
					continue
				}
			} else {
				if ws.status == WebFaceUnloaded {
					db.requestLoad(e)
				}
				if ws.status == WebFaceLoading {
					if ws.hidden {
						return nil, true
					}
					// swap period: the older faces of the family, then
					// the next family (Chromium's FontFallbackIterator
					// skips a loading face)
					continue
				}
			}
		}
		if mf := sf.memberFace(e); mf != nil && faceCovers(mf, cl) {
			return mf, false
		}
	}
	return nil, false
}

// primaryFace returns the loaded face of the first member covering
// U+0020, requesting its load if needed; nil while it is not available.
func (sf *segFace) primaryFace() Face {
	db := sf.db
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, e := range sf.members {
		if e.unicode != nil && !e.unicode.contains(' ') {
			continue
		}
		ws := e.web
		if ws != nil {
			if ws.removed || ws.status == WebFaceFailed {
				continue
			}
			if sf.loadedOnly {
				if ws.status != WebFaceLoaded {
					continue
				}
			} else {
				if ws.status == WebFaceUnloaded {
					db.requestLoad(e)
				}
				if ws.status != WebFaceLoaded {
					return nil
				}
			}
		}
		if mf := sf.memberFace(e); mf != nil {
			if _, ok := mf.GlyphIndex(' '); ok {
				return mf
			}
		}
	}
	return nil
}

// anyFace returns some loaded member face (for the plain Face methods).
func (sf *segFace) anyFace() Face {
	db := sf.db
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, e := range sf.members {
		if e.web == nil || e.web.status == WebFaceLoaded && !e.web.removed {
			if f := sf.memberFace(e); f != nil {
				return f
			}
		}
	}
	return nil
}

func (sf *segFace) Metrics() Metrics {
	if f := sf.anyFace(); f != nil {
		return f.Metrics()
	}
	return Metrics{Ascent: 0.8, Descent: 0.2, UnitsPerEm: 1000}
}
func (sf *segFace) Family() string {
	if len(sf.members) > 0 {
		return sf.members[0].family
	}
	return ""
}
func (sf *segFace) Weight() int  { return sf.weight }
func (sf *segFace) Style() Style { return sf.style }
func (sf *segFace) Stretch() int { return sf.stretch }
func (sf *segFace) ID() uint64   { return sf.id }
func (sf *segFace) GlyphIndex(r rune) (GlyphID, bool) {
	if f, _ := sf.resolve([]rune{r}); f != nil {
		return f.GlyphIndex(r)
	}
	return 0, false
}
func (sf *segFace) Advance(g GlyphID) float64 {
	if f := sf.anyFace(); f != nil {
		return f.Advance(g)
	}
	return 0
}
func (sf *segFace) Kern(a, b GlyphID) float64 { return 0 }
func (sf *segFace) GlyphPath(g GlyphID) *gfx.Path {
	if f := sf.anyFace(); f != nil {
		return f.GlyphPath(g)
	}
	return &gfx.Path{}
}

// coverFace returns the face of list entry f that renders cluster cl
// (nil if none) and whether a web face in its block period is
// responsible for cl.
func coverFace(f Face, cl []rune) (Face, bool) {
	if sf, ok := f.(*segFace); ok {
		return sf.resolve(cl)
	}
	if faceCovers(f, cl) {
		return f, false
	}
	return nil, false
}

// ---- invisible fallback text (font-display block period) ----

// invisibleFace renders like its face for shaping and metrics but draws
// nothing: text waiting for a web font in its block period.
type invisibleFace struct {
	Face
}

func (f *invisibleFace) GlyphPath(GlyphID) *gfx.Path { return &gfx.Path{} }
func (f *invisibleFace) HasColorGlyph(GlyphID) bool  { return false }
func (f *invisibleFace) Synthetic() (bool, bool)     { return syntheticFlags(f.Face) }
func (f *invisibleFace) ID() uint64                  { return f.Face.ID() ^ 1<<63 }
func (f *invisibleFace) FaceForRune(r rune) Face     { return f }
func (f *invisibleFace) unwrap() Face                { return f.Face }

func invisible(f Face) Face {
	if f == nil || isInvisible(f) {
		return f
	}
	return &invisibleFace{Face: f}
}

// isInvisible reports whether glyphs of f are not drawn (text waiting for
// a web font during its font-display block period).
func isInvisible(f Face) bool {
	_, ok := f.(*invisibleFace)
	return ok
}

// IsInvisible reports whether glyphs of face are hidden because the web
// font they wait for is in its font-display block period.
func IsInvisible(face Face) bool { return isInvisible(face) }

// SelectFaces applies CSS font matching (stretch, style, weight) to the
// descriptors of one family's faces and returns the indices of the faces
// that tie, as the CSS Font Loading API's "find the matching font faces"
// does. Faces whose unicode-range is disjoint from text are dropped (text
// "" keeps all).
func SelectFaces(descs []WebFontDescriptor, text string, weight int, style Style, stretch int) []int {
	if weight <= 0 {
		weight = 400
	}
	if stretch <= 0 {
		stretch = 100
	}
	entries := make([]*faceEntry, 0, len(descs))
	idx := map[*faceEntry]int{}
	for i, d := range descs {
		e := &faceEntry{origin: 2, seq: i + 1}
		d.applyTo(e)
		entries = append(entries, e)
		idx[e] = i
	}
	var out []int
	for _, e := range narrowFamily(entries, weight, style, stretch) {
		if e.unicode != nil && text != "" {
			hit := false
			for _, r := range text {
				if e.unicode.contains(r) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
		}
		out = append(out, idx[e])
	}
	sort.Ints(out)
	return out
}

// ValidateWebFont reports whether data is a usable web font (it decodes
// and parses).
func ValidateWebFont(data []byte) error {
	raw, err := DecodeWebFont(data)
	if err != nil {
		return err
	}
	_, err = newSFNTFace(raw, 0, nil)
	return err
}

// HasLocalFont reports whether an installed face has the full or
// PostScript name name (CSS local()).
func (db *FontDB) HasLocalFont(name string) bool {
	root := db
	for root.parent != nil {
		root = root.parent
	}
	key := normKey(name)
	if key == "" {
		return false
	}
	root.mu.Lock()
	defer root.mu.Unlock()
	root.ensureScanned()
	for _, e := range root.entries {
		if e.origin == 1 && entryMatchesLocal(e, key) {
			return true
		}
	}
	return false
}
