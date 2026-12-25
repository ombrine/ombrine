package engine

import (
	"image"
	"math"
	"slices"
	"time"

	"browser/anim"
	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout"
)

// Compositor-side CSS transform animations.
//
// When the page event loop is blocked in a long synchronous JavaScript task
// (for example, a verification widget running heavy script while displaying
// a CSS-animated loading spinner), main-loop rendering steps cannot run
// until the task returns. Like Chromium's compositor-thread transform
// animations, the page's compositor goroutine keeps eligible CSS transform
// animations moving at ~60 Hz during stalls:
//
//   - After a main-loop frame is presented, syncCompAnims collects active
//     transform-only CSS animations across the top-level document and its
//     visible nested frames (including Shadow DOM subtrees).
//   - Each animated element's untransformed sprite and the small backdrop
//     patch behind it are captured once per stable layout/backdrop signature
//     (zero per-frame re-capture while the animation ticks normally).
//   - While the main loop is unblocked and presenting frames within
//     compAnimTakeover, the compositor does nothing. Once the main loop has
//     not presented for compAnimTakeover, the compositor composites the
//     rotated/transformed sprite(s) onto the cached backdrop every
//     compAnimInterval and delivers only the small dirty rectangle.
//   - When no eligible animations are running, the page is hidden, a scroll
//     occurs, or all finite animations finish, the compositor clears its
//     state and stops its timer so idle CPU stays at 0 and stale frames are
//     never composited.

const (
	compAnimTakeover     = 32 * time.Millisecond
	compAnimInterval     = 16 * time.Millisecond
	maxCompAnimLayers    = 16
	maxCompAnimSide      = 512     // max device-pixel width/height of one patch or sprite
	maxCompAnimPixels    = 4 << 20 // total device pixels across all patches and sprites
	maxCompAnimMatrixAbs = 1e6     // max finite matrix entry accepted for compositor animation
)

// compAnimState is an immutable snapshot of active transform animations
// published from the event-loop goroutine to the compositor goroutine.
type compAnimState struct {
	frameRect image.Rectangle
	groups    []*compAnimGroup
	done      bool // guarded by cp.mu: all finite animations finished
}

// compAnimGroup holds one or more overlapping animated sprites that share
// a single backdrop patch in top-level device coordinates.
type compAnimGroup struct {
	rect    image.Rectangle // device rect in the top-level frame
	under   *image.RGBA     // rect.Dx()×rect.Dy() backdrop without the animated sprites
	sprites []compAnimSprite
	scratch *image.RGBA // compositor-goroutine-only work buffer
}

// compAnimSprite is one animated element inside a compAnimGroup. It holds
// no DOM, ComputedStyle, animation or layout pointers so it is safe on
// the compositor goroutine.
type compAnimSprite struct {
	track     anim.TransformAnim
	startWall time.Time
	boxW      float64
	boxH      float64
	originX   float64
	originY   float64
	inkRect   geom.Rect
	baseDev   geom.Matrix
	clipDev   image.Rectangle
	sprite    *image.RGBA
}

// compAnimSpriteKey identifies the non-animated inputs of one sprite so
// consecutive animation frames reuse the captured backdrop and sprite.
type compAnimSpriteKey struct {
	doc        *docState
	docGen     uint64
	node       *dom.Node
	animKey    any
	base       *css.ComputedStyle
	docVer     uint64
	sheetGen   uint64
	loadGen    uint64
	nonAnimRes uint64
	styleL     uint64
	escGen     uint64
	paintGen   uint64
	scriptGen  uint64
	ancHash    uint64 // hash of intermediate ancestor frame states between doc and top
	volHash    uint64 // hash of non-animated volatile items intersecting groupRect
	scrollX    float64
	scrollY    float64
	boxW, boxH float64
	ox, oy     float64
	ink        geom.Rect
	baseDev    geom.Matrix
	clipDev    image.Rectangle
	groupRect  image.Rectangle
}

func (a compAnimSpriteKey) equal(b compAnimSpriteKey) bool {
	ab, bb := a.base, b.base
	a.base, b.base = nil, nil
	if a != b {
		return false
	}
	return ab == bb || (ab != nil && bb != nil && css.DiffStyles(ab, bb) == 0)
}

// compAnimCache avoids re-capturing backdrops and sprites on consecutive
// main-loop frames of the same running animation. Event-loop goroutine only.
type compAnimCache struct {
	frameRect image.Rectangle
	dpr       float64
	cacheable bool
	topGen    uint64
	topVer    uint64
	topSheet  uint64
	topLoad   uint64
	topNonA   uint64
	topStyleL uint64
	topPaint  uint64
	topScript uint64
	topSX     float64
	topSY     float64
	topEsc    uint64
	keys      []compAnimSpriteKey // all validGroups keys (including dropped groups)
	kept      []bool              // true for each key whose group succeeded capture
	starts    []time.Time         // startWall per kept sprite (in group/sprite order)
	pending   []bool              // pending per kept sprite
	state     *compAnimState
}

// compAnimCand is one eligible animated element gathered on the loop.
type compAnimCand struct {
	doc       *docState
	ta        anim.TransformAnim
	layer     layout.TransformLayer
	docToDev  geom.Matrix
	baseDev   geom.Matrix
	sweepDev  image.Rectangle
	clipDev   image.Rectangle
	ancHash   uint64
	paintPath []int
	start     time.Time
}

type rawCompAnimGroup struct {
	rect    image.Rectangle
	cands   []compAnimCand
	volHash uint64
}

// syncCompAnims updates the compositor's transform-animation snapshot after
// a main-loop frame presentation.
func (p *Page) syncCompAnims(ds *docState, tree *layout.Tree, frameGen uint64) {
	if p.cfg.OnFrame == nil || p.hidden || p.cfg.NoThreadedScroll || tree == nil || p.frame == nil || ds.overlaysActive() {
		if p.compAnim.state != nil {
			p.clearCompAnims()
		}
		return
	}
	// Fast path for static pages with no frames: zero allocations, zero locks.
	if ds.parent == nil && len(ds.frames) == 0 && !ds.animationsRunning() {
		if p.compAnim.state != nil {
			p.clearCompAnims()
		}
		return
	}
	docs := p.allDocs()
	anyRunning := false
	for _, d := range docs {
		if !d.unloaded && !d.renderThrottled && !d.renderBlocked() && d.animationsRunning() {
			anyRunning = true
			break
		}
	}
	if !anyRunning {
		if p.compAnim.state != nil {
			p.clearCompAnims()
		}
		return
	}
	frameRect := p.frame.Rect
	if frameRect.Empty() {
		p.clearCompAnims()
		return
	}

	now := time.Now()
	var cands []compAnimCand
	for _, d := range docs {
		if d.unloaded || d.renderThrottled || d.renderBlocked() || d.tree == nil || d.overlaysActive() || !d.animationsRunning() {
			continue
		}
		docToDev, docClip, docRounded, hasDocRounded, ancHash, framePath, ok := p.docToDevice(ds, d, frameRect)
		if !ok || docClip.Empty() {
			continue
		}
		for _, ta := range d.anim.TransformAnims() {
			if len(cands) >= maxCompAnimLayers {
				break
			}
			layer, ok := d.tree.TransformLayerInfo(ta.Node)
			if !ok {
				continue
			}
			baseDev := docToDev.Mul(layer.ParentWorld)
			clipDev := docClip
			if layer.HasClip {
				cr := devRectFromCSS(docToDev.TransformRect(layer.Clip), 0)
				clipDev = clipDev.Intersect(cr)
			}
			if clipDev.Empty() {
				continue
			}
			sweepDev, ok := sweepDeviceRect(&ta, layer, baseDev, clipDev)
			if !ok || sweepDev.Empty() || sweepDev.Dx() > maxCompAnimSide || sweepDev.Dy() > maxCompAnimSide {
				continue
			}
			// Verify the full rotated/translated sweep stays inside any
			// rounded ancestor or iframe clip so corners never leak.
			if hasDocRounded && !sweepDev.In(docRounded) {
				continue
			}
			if layer.HasRoundedClip {
				innerDev := devRectInsideCSS(docToDev.TransformRect(layer.RoundedInner))
				if innerDev.Empty() || !sweepDev.In(innerDev) {
					continue
				}
			}
			var startWall time.Time
			if ta.Pending {
				startWall = now
			} else {
				startWall = d.start.Add(ta.Start)
			}
			pp := make([]int, len(framePath)+1)
			copy(pp, framePath)
			pp[len(framePath)] = layer.PaintIndex
			cands = append(cands, compAnimCand{
				doc:       d,
				ta:        ta,
				layer:     layer,
				docToDev:  docToDev,
				baseDev:   baseDev,
				sweepDev:  sweepDev,
				clipDev:   clipDev,
				ancHash:   ancHash,
				paintPath: pp,
				start:     startWall,
			})
		}
	}
	// Drop any candidate that is an ancestor of another candidate in the same
	// document so nested transform animations do not double-draw or freeze inner
	// motion inside the outer sprite.
	if len(cands) > 1 {
		nodeSet := map[*docState]map[*dom.Node]bool{}
		for _, c := range cands {
			m := nodeSet[c.doc]
			if m == nil {
				m = map[*dom.Node]bool{}
				nodeSet[c.doc] = m
			}
			m[c.ta.Node] = true
		}
		outer := map[*dom.Node]bool{}
		for _, c := range cands {
			m := nodeSet[c.doc]
			if len(m) < 2 {
				continue
			}
			for anc, depth := c.ta.Node.StyleParent(), 0; anc != nil && depth < 1024; anc, depth = anc.StyleParent(), depth+1 {
				if m[anc] {
					outer[anc] = true
				}
			}
		}
		if len(outer) > 0 {
			kept := cands[:0]
			for _, c := range cands {
				if !outer[c.ta.Node] {
					kept = append(kept, c)
				}
			}
			cands = kept
		}
	}
	if len(cands) == 0 {
		p.clearCompAnims()
		return
	}

	// Transitively merge candidates whose sweep rectangles overlap so no two
	// groups overlap and each group composites its sprites in paint order.
	rawGroups := make([]rawCompAnimGroup, len(cands))
	for i, c := range cands {
		rawGroups[i] = rawCompAnimGroup{rect: c.sweepDev, cands: []compAnimCand{c}}
	}
	for changed := true; changed; {
		changed = false
		for i := 0; i < len(rawGroups); i++ {
			if len(rawGroups[i].cands) == 0 {
				continue
			}
			for j := i + 1; j < len(rawGroups); j++ {
				if len(rawGroups[j].cands) == 0 {
					continue
				}
				if rawGroups[i].rect.Overlaps(rawGroups[j].rect) {
					rawGroups[i].rect = rawGroups[i].rect.Union(rawGroups[j].rect)
					rawGroups[i].cands = append(rawGroups[i].cands, rawGroups[j].cands...)
					rawGroups[j] = rawCompAnimGroup{}
					changed = true
				}
			}
		}
	}

	// Filter groups: enforce size/pixel budgets, sort sprites in paint order,
	// and verify no non-animated item paints on top of any animated element or
	// its enclosing iframes.
	var validGroups []rawCompAnimGroup
	totalPixels := 0
	for _, g := range rawGroups {
		if len(g.cands) == 0 || g.rect.Empty() {
			continue
		}
		if g.rect.Dx() > maxCompAnimSide || g.rect.Dy() > maxCompAnimSide {
			continue
		}
		slices.SortFunc(g.cands, func(a, b compAnimCand) int {
			return slices.Compare(a.paintPath, b.paintPath)
		})
		if p.groupOverlappedAfter(ds, frameRect, g.rect, g.cands) {
			continue
		}
		px := g.rect.Dx() * g.rect.Dy()
		if totalPixels+px > maxCompAnimPixels {
			continue
		}
		totalPixels += px
		validGroups = append(validGroups, g)
	}
	if len(validGroups) == 0 {
		p.clearCompAnims()
		return
	}

	// Check for non-eligible animations/transitions/script effects and volatile
	// backdrop items (<canvas>, <video>, form controls, sibling frames) so
	// compAnimCache never reuses stale backdrop or sprite pixels.
	eligibleByDoc := map[*docState]map[*dom.Node]bool{}
	for _, g := range validGroups {
		for _, c := range g.cands {
			m := eligibleByDoc[c.doc]
			if m == nil {
				m = map[*dom.Node]bool{}
				eligibleByDoc[c.doc] = m
			}
			m[c.ta.Node] = true
		}
	}
	cacheable := !ds.anim.HasOtherActivity(eligibleByDoc[ds])
	for i := range validGroups {
		vh, ok := p.groupVolatileHash(ds, frameRect, validGroups[i].rect, validGroups[i].cands, eligibleByDoc)
		if !ok {
			cacheable = false
		}
		validGroups[i].volHash = vh
	}

	// Build cache keys covering every non-animation input. When unchanged,
	// reuse the existing backdrop and sprite bitmaps without repainting.
	keys, starts, pending := buildCompAnimKeys(validGroups)
	if cacheable && p.compAnim.matches(frameRect, p.dpr, ds, keys) {
		keptStarts, keptPending := filterKeptStarts(starts, pending, p.compAnim.kept)
		if compAnimStartsChanged(p.compAnim.starts, p.compAnim.pending, keptStarts, keptPending) {
			st := cloneCompAnimWithStarts(p.compAnim.state, keptStarts)
			p.compAnim.state = st
			p.compAnim.starts = keptStarts
			p.compAnim.pending = keptPending
			p.comp.setCompAnims(st, frameGen)
		} else {
			p.comp.setCompAnims(p.compAnim.state, frameGen)
		}
		return
	}

	// Capture backdrops and untransformed sprites for each valid group.
	groups := make([]*compAnimGroup, 0, len(validGroups))
	keptMask := make([]bool, len(keys))
	var keptStarts []time.Time
	var keptPending []bool
	kidx := 0
	for _, g := range validGroups {
		nCands := len(g.cands)
		under := p.captureCompAnimUnder(ds, tree, g.rect, g.cands)
		if under == nil {
			kidx += nCands
			continue
		}
		sprites := make([]compAnimSprite, 0, nCands)
		okGroup := true
		for _, c := range g.cands {
			spImg, px := p.captureCompAnimSprite(c)
			if spImg == nil || totalPixels+px > maxCompAnimPixels {
				okGroup = false
				break
			}
			totalPixels += px
			tr := c.ta
			tr.Key = nil
			tr.Node = nil
			tr.Base = nil
			sprites = append(sprites, compAnimSprite{
				track:     tr,
				startWall: c.start,
				boxW:      c.layer.BoxW,
				boxH:      c.layer.BoxH,
				originX:   c.layer.OriginX,
				originY:   c.layer.OriginY,
				inkRect:   c.layer.InkRect,
				baseDev:   c.baseDev,
				clipDev:   c.clipDev,
				sprite:    spImg,
			})
		}
		if !okGroup || len(sprites) == 0 {
			kidx += nCands
			continue
		}
		groups = append(groups, &compAnimGroup{
			rect:    g.rect,
			under:   under,
			sprites: sprites,
		})
		for j := 0; j < nCands; j++ {
			keptMask[kidx+j] = true
		}
		keptStarts = append(keptStarts, starts[kidx:kidx+nCands]...)
		keptPending = append(keptPending, pending[kidx:kidx+nCands]...)
		kidx += nCands
	}
	if len(groups) == 0 {
		p.clearCompAnims()
		return
	}
	st := &compAnimState{frameRect: frameRect, groups: groups}
	p.compAnim = compAnimCache{
		frameRect: frameRect,
		dpr:       p.dpr,
		cacheable: cacheable,
		topGen:    ds.gen,
		topVer:    ds.renderVer(),
		topSheet:  ds.sheetGen,
		topLoad:   ds.loadGen,
		topNonA:   ds.resGen - ds.animGen,
		topStyleL: ds.treeStyleL,
		topPaint:  ds.paintGen,
		topScript: ds.anim.ScriptGen(),
		topSX:     ds.scrollX,
		topSY:     ds.scrollY,
		topEsc:    ds.elemScrollGen,
		keys:      keys,
		kept:      keptMask,
		starts:    keptStarts,
		pending:   keptPending,
		state:     st,
	}
	p.comp.setCompAnims(st, frameGen)
}

func (p *Page) clearCompAnims() {
	if p.compAnim.state != nil {
		p.compAnim = compAnimCache{}
	}
	p.comp.setCompAnims(nil, 0)
}

func buildCompAnimKeys(groups []rawCompAnimGroup) ([]compAnimSpriteKey, []time.Time, []bool) {
	n := 0
	for _, g := range groups {
		n += len(g.cands)
	}
	keys := make([]compAnimSpriteKey, 0, n)
	starts := make([]time.Time, 0, n)
	pending := make([]bool, 0, n)
	for _, g := range groups {
		for _, c := range g.cands {
			d := c.doc
			keys = append(keys, compAnimSpriteKey{
				doc:        d,
				docGen:     d.gen,
				node:       c.ta.Node,
				animKey:    c.ta.Key,
				base:       c.ta.Base,
				docVer:     d.renderVer(),
				sheetGen:   d.sheetGen,
				loadGen:    d.loadGen,
				nonAnimRes: d.resGen - d.animGen,
				styleL:     d.treeStyleL,
				escGen:     d.elemScrollGen,
				paintGen:   d.paintGen,
				scriptGen:  d.anim.ScriptGen(),
				ancHash:    c.ancHash,
				volHash:    g.volHash,
				scrollX:    d.scrollX,
				scrollY:    d.scrollY,
				boxW:       c.layer.BoxW,
				boxH:       c.layer.BoxH,
				ox:         c.layer.OriginX,
				oy:         c.layer.OriginY,
				ink:        c.layer.InkRect,
				baseDev:    c.baseDev,
				clipDev:    c.clipDev,
				groupRect:  g.rect,
			})
			starts = append(starts, c.start)
			pending = append(pending, c.ta.Pending)
		}
	}
	return keys, starts, pending
}

func (c *compAnimCache) matches(frameRect image.Rectangle, dpr float64, ds *docState, keys []compAnimSpriteKey) bool {
	if c.state == nil || !c.cacheable || c.frameRect != frameRect || c.dpr != dpr ||
		c.topGen != ds.gen || c.topVer != ds.renderVer() || c.topSheet != ds.sheetGen ||
		c.topLoad != ds.loadGen || c.topNonA != ds.resGen-ds.animGen ||
		c.topStyleL != ds.treeStyleL || c.topPaint != ds.paintGen ||
		c.topScript != ds.anim.ScriptGen() ||
		c.topSX != ds.scrollX || c.topSY != ds.scrollY || c.topEsc != ds.elemScrollGen ||
		len(c.keys) != len(keys) || len(c.kept) != len(keys) {
		return false
	}
	for i := range keys {
		if !c.keys[i].equal(keys[i]) {
			return false
		}
	}
	return true
}

func filterKeptStarts(starts []time.Time, pending, kept []bool) ([]time.Time, []bool) {
	var ks []time.Time
	var kp []bool
	for i, ok := range kept {
		if ok {
			ks = append(ks, starts[i])
			kp = append(kp, pending[i])
		}
	}
	return ks, kp
}

// groupVolatileHash checks non-eligible animations and hashes volatile
// display items intersecting rect across top and every document in the
// ancestor chains of cands. It returns ok=false when any document has other
// active animations or any intersecting volatile item has unknown signature.
func (p *Page) groupVolatileHash(top *docState, frameRect, rect image.Rectangle, cands []compAnimCand, eligibleByDoc map[*docState]map[*dom.Node]bool) (uint64, bool) {
	exclByDoc := map[*docState]map[*dom.Node]bool{}
	docMat := map[*docState]geom.Matrix{}
	addExcl := func(d *docState, n *dom.Node) {
		m := exclByDoc[d]
		if m == nil {
			m = map[*dom.Node]bool{}
			exclByDoc[d] = m
		}
		if n != nil {
			m[n] = true
		}
	}
	// Always include top even if all candidates live in nested iframes.
	exclByDoc[top] = map[*dom.Node]bool{}
	docMat[top] = geom.Scale(p.dpr, p.dpr).Mul(geom.Translate(-top.scrollX, -top.scrollY))
	for _, c := range cands {
		addExcl(c.doc, c.ta.Node)
		docMat[c.doc] = c.docToDev
		for cur := c.doc; cur != nil && cur != top && cur.parent != nil; cur = cur.parent {
			par := cur.parent
			addExcl(par, cur.frameEl)
			if _, has := docMat[par]; !has {
				pm, _, _, _, _, _, ok := p.docToDevice(top, par, frameRect)
				if !ok {
					return 0, false
				}
				docMat[par] = pm
			}
		}
	}
	devR := geom.RectXYWH(float64(rect.Min.X), float64(rect.Min.Y), float64(rect.Dx()), float64(rect.Dy()))
	// Order documents deterministically by chain depth/pointer-independent sum
	// (XOR/addition over per-doc hashes is order-independent).
	var combined uint64 = 14695981039346656037
	for d, excl := range exclByDoc {
		if d.anim.HasOtherActivity(eligibleByDoc[d]) {
			return 0, false
		}
		if d.tree == nil {
			return 0, false
		}
		inv, ok := docMat[d].Invert()
		if !ok {
			return 0, false
		}
		vh, ok := d.tree.VolatileHashExcluding(inv.TransformRect(devR), excl)
		if !ok {
			return 0, false
		}
		combined ^= vh*1099511628211 + d.gen
	}
	return combined, true
}

func compAnimStartsChanged(oldS []time.Time, oldP []bool, newS []time.Time, newP []bool) bool {
	if len(oldS) != len(newS) || len(oldP) != len(newP) {
		return true
	}
	for i := range newS {
		if oldP[i] != newP[i] {
			return true
		}
		if !newP[i] && !oldS[i].Equal(newS[i]) {
			return true
		}
	}
	return false
}

// cloneCompAnimWithStarts returns a fresh compAnimState reusing the
// immutable under and sprite images with updated startWall timestamps.
func cloneCompAnimWithStarts(old *compAnimState, starts []time.Time) *compAnimState {
	groups := make([]*compAnimGroup, len(old.groups))
	idx := 0
	for gi, og := range old.groups {
		sps := make([]compAnimSprite, len(og.sprites))
		for si, sp := range og.sprites {
			sp.startWall = starts[idx]
			idx++
			sps[si] = sp
		}
		groups[gi] = &compAnimGroup{
			rect:    og.rect,
			under:   og.under,
			sprites: sps,
		}
	}
	return &compAnimState{frameRect: old.frameRect, groups: groups}
}

func hashDocState(h uint64, d *docState) uint64 {
	const prime = 1099511628211
	mix := func(v uint64) {
		h ^= v
		h *= prime
	}
	mix(d.gen)
	if d.doc != nil {
		mix(d.renderVer())
	}
	mix(d.sheetGen)
	mix(d.loadGen)
	mix(d.resGen - d.animGen)
	mix(d.treeStyleL)
	mix(d.elemScrollGen)
	mix(d.paintGen)
	mix(d.anim.ScriptGen())
	mix(math.Float64bits(d.scrollX))
	mix(math.Float64bits(d.scrollY))
	return h
}

func axisAlignedMatrix(m geom.Matrix) bool {
	return (math.Abs(m.B) < 1e-6 && math.Abs(m.C) < 1e-6) ||
		(math.Abs(m.A) < 1e-6 && math.Abs(m.D) < 1e-6)
}

// docToDevice returns the transform from document d's layout coordinates to
// top-level device coordinates, the intersection of viewport and ancestor
// frame clip rectangles in device coordinates, any rounded-clip inner rect
// in device coordinates, a state hash of intermediate ancestor frames, and
// the paint-order path of ancestor iframe display-list indices.
func (p *Page) docToDevice(top, d *docState, frameRect image.Rectangle) (geom.Matrix, image.Rectangle, image.Rectangle, bool, uint64, []int, bool) {
	var chain []*docState
	for cur := d; cur != nil && len(chain) <= maxFrameDepth+1; cur = cur.parent {
		chain = append(chain, cur)
		if cur == top {
			break
		}
	}
	if len(chain) == 0 || chain[len(chain)-1] != top {
		return geom.Identity, image.Rectangle{}, image.Rectangle{}, false, 0, nil, false
	}
	m := geom.Scale(p.dpr, p.dpr).Mul(geom.Translate(-top.scrollX, -top.scrollY))
	clip := frameRect
	var roundedInner image.Rectangle
	hasRounded := false
	ancHash := uint64(14695981039346656037)
	var framePath []int
	for i := len(chain) - 2; i >= 0; i-- {
		child := chain[i]
		par := chain[i+1]
		if par != top {
			ancHash = hashDocState(ancHash, par)
		}
		if par.unloaded || par.renderBlocked() || par.overlaysActive() || par.tree == nil || child.frameEl == nil || child.unloaded || child.renderBlocked() {
			return geom.Identity, image.Rectangle{}, image.Rectangle{}, false, 0, nil, false
		}
		ft, ok := par.tree.FrameContentTransform(child.frameEl)
		if !ok || !axisAlignedMatrix(m) {
			return geom.Identity, image.Rectangle{}, image.Rectangle{}, false, 0, nil, false
		}
		framePath = append(framePath, ft.PaintIndex)
		if ft.HasClip {
			clip = clip.Intersect(devRectFromCSS(m.TransformRect(ft.Clip), 0))
		}
		if ft.HasRoundedClip {
			ri := devRectInsideCSS(m.TransformRect(ft.RoundedInner))
			if ri.Empty() {
				return geom.Identity, image.Rectangle{}, image.Rectangle{}, false, 0, nil, false
			}
			if !hasRounded {
				roundedInner, hasRounded = ri, true
			} else {
				roundedInner = roundedInner.Intersect(ri)
				if roundedInner.Empty() {
					return geom.Identity, image.Rectangle{}, image.Rectangle{}, false, 0, nil, false
				}
			}
		}
		frameDev := m.Mul(ft.World)
		if !axisAlignedMatrix(frameDev) {
			return geom.Identity, image.Rectangle{}, image.Rectangle{}, false, 0, nil, false
		}
		clip = clip.Intersect(devRectFromCSS(frameDev.TransformRect(ft.Content), 0))
		if clip.Empty() {
			return geom.Identity, image.Rectangle{}, image.Rectangle{}, false, 0, nil, false
		}
		m = frameDev.Mul(geom.Translate(ft.Content.Min.X-child.scrollX, ft.Content.Min.Y-child.scrollY))
	}
	return m, clip, roundedInner, hasRounded, ancHash, framePath, true
}

func validCompAnimMatrix(m geom.Matrix) bool {
	return finiteIn(m.A, maxCompAnimMatrixAbs) && finiteIn(m.B, maxCompAnimMatrixAbs) &&
		finiteIn(m.C, maxCompAnimMatrixAbs) && finiteIn(m.D, maxCompAnimMatrixAbs) &&
		finiteIn(m.E, maxCompAnimMatrixAbs) && finiteIn(m.F, maxCompAnimMatrixAbs)
}

// maxLinearScale returns the largest singular value (spectral norm) of the
// 2x2 linear part of m, bounding how much m can stretch any radius.
func maxLinearScale(m geom.Matrix) float64 {
	s1 := m.A*m.A + m.B*m.B + m.C*m.C + m.D*m.D
	det := m.A*m.D - m.B*m.C
	disc := math.Max(0, s1*s1-4*det*det)
	return math.Sqrt(0.5 * (s1 + math.Sqrt(disc)))
}

func cubicBezierY(y1, y2, u float64) float64 {
	v := 1 - u
	return 3*v*v*u*y1 + 3*v*u*u*y2 + u*u*u
}

// cubicBezierExtremaY appends up to two interior extremum y-values of
// B_y(u) for u in (0, 1) into dst.
func cubicBezierExtremaY(y1, y2 float64, dst []float64) []float64 {
	// B_y'(u)/3 = (3*y1 - 3*y2 + 1)*u^2 + (2*y2 - 4*y1)*u + y1 = 0
	a := 3*y1 - 3*y2 + 1
	b := 2*y2 - 4*y1
	c := y1
	if math.Abs(a) < 1e-12 {
		if math.Abs(b) > 1e-12 {
			u := -c / b
			if u > 0 && u < 1 {
				dst = append(dst, cubicBezierY(y1, y2, u))
			}
		}
		return dst
	}
	disc := b*b - 4*a*c
	if disc < 0 {
		return dst
	}
	sq := math.Sqrt(disc)
	for _, u := range [2]float64{(-b - sq) / (2 * a), (-b + sq) / (2 * a)} {
		if u > 0 && u < 1 {
			dst = append(dst, cubicBezierY(y1, y2, u))
		}
	}
	return dst
}

// sweepDeviceRect returns a conservative device-pixel bounding box covering
// the element's ink rect throughout its transform animation, intersected
// with clipDev.
func sweepDeviceRect(ta *anim.TransformAnim, layer layout.TransformLayer, baseDev geom.Matrix, clipDev image.Rectangle) (image.Rectangle, bool) {
	ink := layer.InkRect
	ox, oy := layer.OriginX, layer.OriginY
	hasRot := false
	rotBeforeTrans := false
	checkList := func(l css.TransformList) {
		seenRot := false
		for _, f := range l {
			switch f.Kind {
			case css.TfRotate, css.TfRotateZ:
				hasRot = true
				seenRot = true
			case css.TfMatrix, css.TfInterp:
				hasRot = true
				rotBeforeTrans = true
			case css.TfTranslate, css.TfTranslateX, css.TfTranslateY:
				if seenRot {
					rotBeforeTrans = true
				}
			}
		}
	}
	checkList(ta.BaseList)
	for _, s := range ta.Stops {
		checkList(s.Transform)
	}
	baseRad := 0.0
	if hasRot {
		maxR2 := 0.0
		for _, pt := range [4]geom.Point{
			{X: ink.Min.X, Y: ink.Min.Y},
			{X: ink.Max.X, Y: ink.Min.Y},
			{X: ink.Min.X, Y: ink.Max.Y},
			{X: ink.Max.X, Y: ink.Max.Y},
		} {
			dx, dy := pt.X-ox, pt.Y-oy
			if d2 := dx*dx + dy*dy; d2 > maxR2 {
				maxR2 = d2
			}
		}
		baseRad = math.Sqrt(maxR2)
	}

	var bounds geom.Rect
	hasBounds := false
	bad := false
	addRect := func(r geom.Rect) {
		if !finiteRectE(r) {
			bad = true
			return
		}
		if !hasBounds {
			bounds, hasBounds = r, true
		} else {
			bounds = bounds.Union(r)
		}
	}
	addMatrix := func(m geom.Matrix) {
		if !validCompAnimMatrix(m) {
			bad = true
			return
		}
		local := geom.Translate(ox, oy).Mul(m).Mul(geom.Translate(-ox, -oy))
		devM := baseDev.Mul(local)
		if !validCompAnimMatrix(devM) {
			bad = true
			return
		}
		addRect(devM.TransformRect(ink))
		if hasRot && !bad {
			// Include the rotation-invariant disk around the transformed origin
			// scaled by m's spectral norm so multi-revolution + scale peaks fit.
			rad := maxLinearScale(m) * baseRad
			if !finiteIn(rad, maxCompAnimMatrixAbs) {
				bad = true
				return
			}
			cx, cy := ox+m.E, oy+m.F
			addRect(baseDev.TransformRect(geom.Rect{
				Min: geom.Pt(cx-rad, cy-rad),
				Max: geom.Pt(cx+rad, cy+rad),
			}))
			if rotBeforeTrans {
				orbit := math.Hypot(m.E, m.F) + rad
				if !finiteIn(orbit, maxCompAnimMatrixAbs) {
					bad = true
					return
				}
				addRect(baseDev.TransformRect(geom.Rect{
					Min: geom.Pt(ox-orbit, oy-orbit),
					Max: geom.Pt(ox+orbit, oy+orbit),
				}))
			}
		}
	}

	addMatrix(ta.BaseList.Matrix(layer.BoxW, layer.BoxH))
	for _, s := range ta.Stops {
		addMatrix(s.Transform.Matrix(layer.BoxW, layer.BoxH))
		if bad {
			return image.Rectangle{}, false
		}
	}

	// Sample every stop-to-stop segment, including linear() stops and
	// analytical cubic-bezier extrema so narrow keyframes and overshooting
	// easings are never missed between uniform grid samples.
	steps := 8
	if len(ta.Stops) > 64 {
		steps = 2
	} else if len(ta.Stops) > 16 {
		steps = 4
	}
	var extBuf [2]float64
	for i := 0; i+1 < len(ta.Stops); i++ {
		s0, s1 := ta.Stops[i], ta.Stops[i+1]
		tf := ta.Timing
		if s0.HasTiming {
			tf = s0.Timing
		}
		addEased := func(y float64) {
			if !finiteIn(y, maxCompAnimMatrixAbs) {
				bad = true
				return
			}
			l, ok := css.InterpolateTransformList(s0.Transform, s1.Transform, y)
			if !ok {
				bad = true
				return
			}
			addMatrix(l.Matrix(layer.BoxW, layer.BoxH))
		}
		for k := 1; k < steps; k++ {
			addEased(tf.Eval(float64(k) / float64(steps)))
			if bad {
				return image.Rectangle{}, false
			}
		}
		switch tf.Kind {
		case css.TimingLinear:
			for _, pt := range tf.Points {
				addEased(pt.Output)
				if bad {
					return image.Rectangle{}, false
				}
			}
		case css.TimingCubicBezier:
			for _, y := range cubicBezierExtremaY(tf.Y1, tf.Y2, extBuf[:0]) {
				addEased(y)
				if bad {
					return image.Rectangle{}, false
				}
			}
		}
	}
	if bad || !hasBounds || !finiteRectE(bounds) {
		return image.Rectangle{}, false
	}
	return devRectFromCSS(bounds, 2).Intersect(clipDev), true
}

func devRectFromCSS(r geom.Rect, pad int) image.Rectangle {
	if r.Empty() || !finiteRectE(r) {
		return image.Rectangle{}
	}
	return image.Rect(
		int(math.Floor(math.Max(r.Min.X, -1e7)))-pad,
		int(math.Floor(math.Max(r.Min.Y, -1e7)))-pad,
		int(math.Ceil(math.Min(r.Max.X, 1e7)))+pad,
		int(math.Ceil(math.Min(r.Max.Y, 1e7)))+pad,
	)
}

// devRectInsideCSS returns the largest integer device rectangle contained
// inside r (rounded inward).
func devRectInsideCSS(r geom.Rect) image.Rectangle {
	if r.Empty() || !finiteRectE(r) {
		return image.Rectangle{}
	}
	x0 := int(math.Ceil(math.Max(r.Min.X, -1e7)))
	y0 := int(math.Ceil(math.Max(r.Min.Y, -1e7)))
	x1 := int(math.Floor(math.Min(r.Max.X, 1e7)))
	y1 := int(math.Floor(math.Min(r.Max.Y, 1e7)))
	if x0 >= x1 || y0 >= y1 {
		return image.Rectangle{}
	}
	return image.Rect(x0, y0, x1, y1)
}

// groupOverlappedAfter reports whether any non-animated display item paints
// after the animated elements (or after their enclosing iframe elements)
// inside rect.
func (p *Page) groupOverlappedAfter(top *docState, frameRect, rect image.Rectangle, cands []compAnimCand) bool {
	byDoc := map[*docState]map[*dom.Node]bool{}
	docMat := map[*docState]geom.Matrix{}
	for _, c := range cands {
		m := byDoc[c.doc]
		if m == nil {
			m = map[*dom.Node]bool{}
			byDoc[c.doc] = m
			docMat[c.doc] = c.docToDev
		}
		m[c.ta.Node] = true
	}
	devR := geom.RectXYWH(float64(rect.Min.X), float64(rect.Min.Y), float64(rect.Dx()), float64(rect.Dy()))
	for d, nodes := range byDoc {
		inv, ok := docMat[d].Invert()
		if !ok {
			return true
		}
		dirty := inv.TransformRect(devR)
		if d.tree.HasPaintedItemsAfter(nodes, dirty) {
			return true
		}
		for cur := d; cur != nil && cur != top && cur.parent != nil; cur = cur.parent {
			par := cur.parent
			pm, _, _, _, _, _, ok := p.docToDevice(top, par, frameRect)
			if !ok {
				return true
			}
			pinv, ok := pm.Invert()
			if !ok {
				return true
			}
			if par.tree.HasPaintedItemsAfter(map[*dom.Node]bool{cur.frameEl: true}, pinv.TransformRect(devR)) {
				return true
			}
		}
	}
	return false
}

// captureCompAnimUnder paints the top-level document into a rect-sized
// backdrop buffer while excluding all animated elements in cands.
func (p *Page) captureCompAnimUnder(ds *docState, tree *layout.Tree, rect image.Rectangle, cands []compAnimCand) *image.RGBA {
	if rect.Empty() || rect.Dx() > maxCompAnimSide || rect.Dy() > maxCompAnimSide {
		return nil
	}
	excl := map[*docState]map[*dom.Node]bool{}
	for _, c := range cands {
		m := excl[c.doc]
		if m == nil {
			m = map[*dom.Node]bool{}
			excl[c.doc] = m
		}
		m[c.ta.Node] = true
	}
	for d, m := range excl {
		d.paintExclude = m
	}
	defer func() {
		for d := range excl {
			d.paintExclude = nil
		}
	}()

	under := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	fillWhite(under)
	ds.syncAnimBuffers()
	dpr := p.dpr
	sx, sy := ds.scrollX, ds.scrollY
	docR := geom.Rect{
		Min: geom.Pt(float64(rect.Min.X)/dpr+sx-2, float64(rect.Min.Y)/dpr+sy-2),
		Max: geom.Pt(float64(rect.Max.X)/dpr+sx+2, float64(rect.Max.Y)/dpr+sy+2),
	}
	ds.prepareImages(docR)
	c := gfx.NewCanvas(under)
	c.SetMipCache(ds.mipCache())
	c.SetTransform(geom.Translate(-float64(rect.Min.X), -float64(rect.Min.Y)).Mul(geom.Scale(dpr, dpr)).Mul(geom.Translate(-sx, -sy)))
	ds.framesPainted = map[*dom.Node]bool{}
	ds.syncSelection(tree)
	c.Save()
	if len(ds.paintExclude) > 0 {
		tree.PaintExcluding(c, docR, ds.paintExclude)
	} else {
		tree.Paint(c, docR)
	}
	c.Restore()
	return under
}

// captureCompAnimSprite paints candidate c's subtree untransformed onto a
// supersampled transparent RGBA sprite.
func (p *Page) captureCompAnimSprite(c compAnimCand) (*image.RGBA, int) {
	ink := c.layer.InkRect
	if ink.Empty() || !finiteRectE(ink) {
		return nil, 0
	}
	sx := math.Hypot(c.baseDev.A, c.baseDev.B)
	sy := math.Hypot(c.baseDev.C, c.baseDev.D)
	scale := math.Max(sx, sy) * 2
	if !(scale > 0) || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return nil, 0
	}
	if scale < 2 {
		scale = 2
	}
	if scale > 4 {
		scale = 4
	}
	maxSide := math.Max(ink.W(), ink.H())
	if maxSide*scale > maxCompAnimSide {
		scale = float64(maxCompAnimSide) / maxSide
	}
	w := int(math.Ceil(ink.W() * scale))
	h := int(math.Ceil(ink.H() * scale))
	if w <= 0 || h <= 0 || w > maxCompAnimSide || h > maxCompAnimSide {
		return nil, 0
	}
	if c.doc.mem.evicted > 0 && !c.doc.prepareSubtreeImages(c.ta.Node) {
		return nil, 0
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	cv := gfx.NewCanvas(img)
	cv.SetMipCache(c.doc.mipCache())
	cv.SetTransform(geom.Scale(float64(w)/ink.W(), float64(h)/ink.H()).Mul(geom.Translate(-ink.Min.X, -ink.Min.Y)))
	if !c.doc.tree.PaintSubtreeSprite(cv, c.ta.Node, ink) {
		return nil, 0
	}
	return img, w * h
}

// ---------------------------------------------------------------------------
// Compositor goroutine side

// setHidden records page visibility immediately from any goroutine (Page.SetVisible).
// When hidden, active compositor animations are cleared and the compositor
// goroutine wakes to stop its timer immediately even if the event loop is blocked.
func (cp *compositor) setHidden(hidden bool) {
	cp.mu.Lock()
	cp.hidden = hidden
	wake := false
	if hidden && cp.compAnims != nil {
		cp.compAnims, cp.compAnimsGen = nil, 0
		wake = cp.started
	}
	cp.mu.Unlock()
	if wake {
		select {
		case cp.wake <- struct{}{}:
		default:
		}
	}
}

// wakeCompAnimLocked wakes compositor.run() if transform animations are
// active but its timer is currently disarmed (cp.mu held).
func (cp *compositor) wakeCompAnimLocked() {
	if cp.compAnims != nil && !cp.compAnimArmed && cp.started {
		select {
		case cp.wake <- struct{}{}:
		default:
		}
	}
}

// setCompAnims publishes the latest transform-animation snapshot to the
// compositor (called on the event-loop goroutine).
func (cp *compositor) setCompAnims(st *compAnimState, frameGen uint64) {
	cp.mu.Lock()
	if st == nil {
		wake := cp.compAnims != nil && cp.started
		cp.compAnims, cp.compAnimsGen = nil, 0
		cp.mu.Unlock()
		if wake {
			select {
			case cp.wake <- struct{}{}:
			default:
			}
		}
		return
	}
	// Do not publish a snapshot if the tab became hidden or a compositor
	// scroll/frame superseded the loop frame it was captured for.
	if cp.hidden || cp.prevGen != frameGen || cp.pend != 0 || cp.infl != 0 || cp.anim.on || cp.want || cp.drag != nil {
		wake := cp.compAnims != nil && cp.started
		cp.compAnims, cp.compAnimsGen = nil, 0
		cp.mu.Unlock()
		if wake {
			select {
			case cp.wake <- struct{}{}:
			default:
			}
		}
		return
	}
	if cp.compAnims == st {
		cp.compAnimsGen = frameGen
		wake := !cp.compAnimArmed
		cp.startLocked()
		cp.mu.Unlock()
		if wake {
			select {
			case cp.wake <- struct{}{}:
			default:
			}
		}
		return
	}
	wasNil := cp.compAnims == nil
	wake := wasNil || !cp.compAnimArmed
	cp.compAnims = st
	cp.compAnimsGen = frameGen
	cp.startLocked()
	cp.mu.Unlock()
	if wake {
		select {
		case cp.wake <- struct{}{}:
		default:
		}
	}
}

// stepCompAnimLocked reports when the compositor should next wake for CSS
// transform animations and whether a frame should be composited now
// (cp.mu held).
func (cp *compositor) stepCompAnimLocked(now time.Time) (wait time.Duration, draw bool) {
	st := cp.compAnims
	if st == nil || st.done || cp.hidden || cp.prev == nil || cp.p.cfg.OnFrame == nil {
		return 0, false
	}
	if cp.pend != 0 || cp.infl != 0 || cp.anim.on || cp.want || cp.drag != nil {
		return 0, false
	}
	if cp.prev.Rect != st.frameRect || cp.prevGen != cp.compAnimsGen {
		return 0, false
	}
	sinceLoop := now.Sub(cp.lastLoopAt)
	if sinceLoop < compAnimTakeover {
		return compAnimTakeover - sinceLoop, false
	}
	if !cp.lastAnimAt.IsZero() {
		if sinceAnim := now.Sub(cp.lastAnimAt); sinceAnim < compAnimInterval {
			return compAnimInterval - sinceAnim, false
		}
	}
	return compAnimInterval, true
}

// presentCompAnim composites all active transform-animation groups onto
// their cached backdrops and updates cp.prev in place inside each group's
// dirty rectangle. It reports true when no further compositor animation
// wakeups are needed (finished, hidden, scrolled, or cleared).
func (cp *compositor) presentCompAnim(now time.Time) (done bool) {
	defer func() {
		if r := recover(); r != nil {
			cp.mu.Lock()
			cp.compAnims, cp.compAnimsGen = nil, 0
			cp.mu.Unlock()
			done = true
		}
	}()
	cp.mu.Lock()
	st := cp.compAnims
	gen := cp.compAnimsGen
	if st == nil || st.done || cp.hidden || cp.prev == nil || cp.prev.Rect != st.frameRect ||
		cp.prevGen != gen || cp.pend != 0 || cp.infl != 0 || cp.anim.on || cp.want || cp.drag != nil ||
		now.Sub(cp.lastLoopAt) < compAnimTakeover {
		stop := st == nil || st.done || cp.hidden || cp.prev == nil || cp.prevGen != gen
		cp.mu.Unlock()
		return stop
	}
	cp.mu.Unlock()

	anyRunning := false
	for _, g := range st.groups {
		w, h := g.rect.Dx(), g.rect.Dy()
		if g.scratch == nil || g.scratch.Rect.Dx() != w || g.scratch.Rect.Dy() != h {
			g.scratch = image.NewRGBA(image.Rect(0, 0, w, h))
		}
		copy(g.scratch.Pix, g.under.Pix)
		c := gfx.NewCanvas(g.scratch)
		shift := geom.Translate(-float64(g.rect.Min.X), -float64(g.rect.Min.Y))
		for i := range g.sprites {
			sp := &g.sprites[i]
			elapsed := now.Sub(sp.startWall).Seconds()
			list, running, ok := sp.track.EvalTransform(elapsed)
			if running {
				anyRunning = true
			}
			if !ok {
				continue
			}
			m := list.Matrix(sp.boxW, sp.boxH)
			if !validCompAnimMatrix(m) {
				continue
			}
			local := geom.Translate(sp.originX, sp.originY).Mul(m).Mul(geom.Translate(-sp.originX, -sp.originY))
			devM := shift.Mul(sp.baseDev).Mul(local)
			if !validCompAnimMatrix(devM) {
				continue
			}
			det := math.Abs(devM.A*devM.D - devM.B*devM.C)
			if !finiteIn(det, 1e12) || det < 1e-12 {
				continue
			}
			clip := sp.clipDev.Intersect(g.rect).Sub(g.rect.Min)
			if clip.Empty() {
				continue
			}
			c.Save()
			c.ClipRect(geom.Rect{
				Min: geom.Pt(float64(clip.Min.X), float64(clip.Min.Y)),
				Max: geom.Pt(float64(clip.Max.X), float64(clip.Max.Y)),
			})
			c.SetTransform(devM)
			srcR := geom.RectXYWH(0, 0, float64(sp.sprite.Rect.Dx()), float64(sp.sprite.Rect.Dy()))
			c.DrawImage(sp.sprite, srcR, sp.inkRect, true)
			c.Restore()
		}
	}

	cp.mu.Lock()
	if cp.compAnims != st || cp.hidden || cp.prev == nil || cp.prev.Rect != st.frameRect ||
		cp.prevGen != gen || cp.pend != 0 || cp.infl != 0 || cp.anim.on || cp.want || cp.drag != nil ||
		time.Since(cp.lastLoopAt) < compAnimTakeover {
		stop := cp.compAnims != st || cp.hidden || cp.prev == nil || cp.prevGen != gen
		cp.mu.Unlock()
		return stop
	}
	var dirty image.Rectangle
	for _, g := range st.groups {
		r := blitPatchDiff(cp.prev, g.scratch, g.rect)
		if !r.Empty() {
			dirty = dirty.Union(r)
		}
	}
	cp.lastAnimAt = now
	if !anyRunning {
		st.done = true
	}
	if !dirty.Empty() {
		cp.readDirty = cp.readDirty.Union(dirty)
		cp.prevLoop = false
		cp.compShown = false
		if cp.p.cfg.OnFrame != nil {
			cp.p.cfg.OnFrame(cp.prev, dirty)
		}
	}
	cp.mu.Unlock()
	return !anyRunning
}

// blitPatchDiff copies patch (origin 0,0) into dst at dstRect, returning
// the bounding box in dst coordinates of pixels that changed.
func blitPatchDiff(dst, patch *image.RGBA, dstRect image.Rectangle) image.Rectangle {
	r := dstRect.Intersect(dst.Rect)
	if r.Empty() {
		return image.Rectangle{}
	}
	minX, minY := r.Max.X, r.Max.Y
	maxX, maxY := r.Min.X, r.Min.Y
	w := r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		py := y - dstRect.Min.Y
		px0 := r.Min.X - dstRect.Min.X
		do := dst.PixOffset(r.Min.X, y)
		po := patch.PixOffset(px0, py)
		drow := dst.Pix[do : do+4*w]
		prow := patch.Pix[po : po+4*w]
		rowMin, rowMax := -1, -1
		for i := 0; i < w; i++ {
			off := 4 * i
			if drow[off] != prow[off] || drow[off+1] != prow[off+1] || drow[off+2] != prow[off+2] || drow[off+3] != prow[off+3] {
				if rowMin < 0 {
					rowMin = i
				}
				rowMax = i + 1
			}
		}
		if rowMin >= 0 {
			copy(drow[4*rowMin:4*rowMax], prow[4*rowMin:4*rowMax])
			if r.Min.X+rowMin < minX {
				minX = r.Min.X + rowMin
			}
			if r.Min.X+rowMax > maxX {
				maxX = r.Min.X + rowMax
			}
			if y < minY {
				minY = y
			}
			if y+1 > maxY {
				maxY = y + 1
			}
		}
	}
	if minX >= maxX || minY >= maxY {
		return image.Rectangle{}
	}
	return image.Rect(minX, minY, maxX, maxY)
}
