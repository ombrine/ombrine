package engine

import (
	"image"
	"math"
	"slices"
	"sync"
	"sync/atomic"

	"browser/dom"
	"browser/layout"
	"browser/platform"
)

// MaxVideoLayers is the maximum number of active hardware video layers
// allowed per tab (bounds SurfaceView count and codec resources).
const MaxVideoLayers = platform.MaxVideoLayers

// VideoLayer describes one hardware-composited <video> element in
// page-viewport device pixels.
type VideoLayer = platform.VideoLayer

// compVideoLayer is a VideoLayer snapshot held by a compositor commit
// so compositor-threaded scrolling moves scrolling video layers in step
// with the page and punches fixed/sticky video holes before compositing
// the viewport layer.
type compVideoLayer struct {
	layer      VideoLayer
	inViewport bool // fixed/sticky: stays put during root scroll
	clipFixed  bool // ancestor clip stays put during root scroll
	active     bool // hardware frame active: punch hole in dst before viewport layer
	hole       image.Rectangle
}

type hwMediaWindow interface {
	VideoHardwareEligible(n *dom.Node) (eligible, playing bool, reason string)
	SetVideoHardwareLayer(n *dom.Node, layerID uint32)
	VideoHardwareLayerActive(n *dom.Node) (uint32, bool)
}

var nextVideoLayerID atomic.Uint32

func allocVideoLayerID() uint32 {
	for {
		if id := nextVideoLayerID.Add(1); id != 0 {
			return id
		}
	}
}

type pageVideoLayers struct {
	// loop goroutine only
	doc     *docState
	nodeIDs map[*dom.Node]uint32
	active  map[*dom.Node]bool
	comm    []compVideoLayer

	// guarded by mu (loop and compositor goroutines)
	mu   sync.Mutex
	last []VideoLayer
}

func (ds *docState) hwMediaWin() hwMediaWindow {
	if ds == nil || ds.unloaded || ds.parent != nil {
		return nil
	}
	hw, _ := ds.win.(hwMediaWindow)
	return hw
}

// updateVideoLayers reconciles eligible <video> elements of the top-level
// document against hardware video layers (up to MaxVideoLayers) and
// notifies Config.OnVideoLayers when geometry or membership changes.
func (p *Page) updateVideoLayers(ds *docState, tree *layout.Tree) {
	if p.cfg.OnVideoLayers == nil {
		return
	}
	vl := &p.vlayers
	if p.hidden || ds == nil || ds.unloaded || tree == nil {
		p.clearVideoLayers()
		return
	}
	if p.tabCaptured() {
		// getDisplayMedia of this tab captures the page's own frames
		// (tabcapture.go): hardware video would be a hole there, so the
		// videos paint in software while the capture runs.
		p.clearVideoLayers()
		return
	}
	if vl.doc != ds {
		p.clearVideoLayers()
		vl.doc = ds
	}
	hw := ds.hwMediaWin()
	if hw == nil {
		p.clearVideoLayers()
		return
	}
	cands := tree.VideoLayerCandidates(p.dpr, ds.scrollX, ds.scrollY, p.devW, p.devH)
	if len(cands) == 0 && len(vl.nodeIDs) == 0 {
		return
	}

	type picked struct {
		c       layout.VideoLayerCandidate
		playing bool
		order   int
	}
	var eligible []picked
	for i, c := range cands {
		if !c.Eligible {
			continue
		}
		ok, playing, _ := hw.VideoHardwareEligible(c.Node)
		if !ok {
			continue
		}
		eligible = append(eligible, picked{c: c, playing: playing, order: i})
	}

	// Prioritize visible playing videos, then visible paused, then offscreen
	// playing (keeps decoder alive during temporary scroll-away), capping at
	// MaxVideoLayers per tab.
	score := func(pk picked) int {
		s := 0
		if pk.c.Visible {
			s += 4
		}
		if pk.playing {
			s += 2
		}
		if vl.nodeIDs[pk.c.Node] != 0 {
			s += 1
		}
		return s
	}
	slices.SortStableFunc(eligible, func(a, b picked) int {
		if sa, sb := score(a), score(b); sa != sb {
			if sa > sb {
				return -1
			}
			return 1
		}
		return a.order - b.order
	})
	if len(eligible) > MaxVideoLayers {
		eligible = eligible[:MaxVideoLayers]
	}
	// Restore DOM/paint z-order among the selected layers.
	slices.SortFunc(eligible, func(a, b picked) int { return a.order - b.order })

	keep := make(map[*dom.Node]bool, len(eligible))
	for _, pk := range eligible {
		keep[pk.c.Node] = true
	}
	for n := range vl.nodeIDs {
		if !keep[n] {
			hw.SetVideoHardwareLayer(n, 0)
			delete(vl.nodeIDs, n)
		}
	}
	if vl.nodeIDs == nil && len(eligible) > 0 {
		vl.nodeIDs = map[*dom.Node]uint32{}
	}
	nextActive := map[*dom.Node]bool{}
	layers := make([]VideoLayer, 0, len(eligible))
	comm := make([]compVideoLayer, 0, len(eligible))
	for z, pk := range eligible {
		id := vl.nodeIDs[pk.c.Node]
		if id == 0 {
			id = allocVideoLayerID()
			vl.nodeIDs[pk.c.Node] = id
		}
		hw.SetVideoHardwareLayer(pk.c.Node, id)
		_, active := hw.VideoHardwareLayerActive(pk.c.Node)
		if active {
			nextActive[pk.c.Node] = true
		}
		layer := VideoLayer{
			ID:      id,
			Dst:     pk.c.Dst,
			Clip:    pk.c.Clip,
			Visible: pk.c.Visible,
			Z:       z,
		}
		layers = append(layers, layer)
		comm = append(comm, compVideoLayer{
			layer:      layer,
			inViewport: pk.c.InViewport,
			clipFixed:  pk.c.ClipFixed,
			active:     active,
			hole:       pk.c.Dst.Intersect(pk.c.Clip),
		})
	}
	vl.active = nextActive
	vl.comm = comm
	p.emitVideoLayers(layers)
}

func (p *Page) clearVideoLayers() {
	vl := &p.vlayers
	if hw := vl.doc.hwMediaWin(); hw != nil {
		for n := range vl.nodeIDs {
			hw.SetVideoHardwareLayer(n, 0)
		}
	}
	vl.doc = nil
	vl.nodeIDs = nil
	vl.active = nil
	vl.comm = nil
	p.emitVideoLayers(nil)
}

func (p *Page) emitVideoLayers(layers []VideoLayer) {
	fn := p.cfg.OnVideoLayers
	if fn == nil {
		return
	}
	vl := &p.vlayers
	vl.mu.Lock()
	if slices.Equal(vl.last, layers) {
		vl.mu.Unlock()
		return
	}
	cp := append([]VideoLayer(nil), layers...)
	vl.last = cp
	vl.mu.Unlock()
	fn(cp)
}

// shiftCompVideoLayers translates commit c's video layers to compositor
// scroll offset y (CSS px).
func (c *compCommit) shiftedVideoLayers(y float64) []VideoLayer {
	if len(c.vlayers) == 0 {
		return nil
	}
	dy := -int(math.Round((y - c.sy) * c.dpr))
	vp := image.Rect(0, 0, c.w, c.h)
	out := make([]VideoLayer, len(c.vlayers))
	for i, cv := range c.vlayers {
		l := cv.layer
		if !cv.inViewport {
			l.Dst = l.Dst.Add(image.Pt(0, dy))
			if !cv.clipFixed {
				l.Clip = l.Clip.Add(image.Pt(0, dy))
			}
			l.Clip = l.Clip.Intersect(vp)
			l.Visible = !l.Clip.Empty() && !l.Dst.Empty()
		}
		out[i] = l
	}
	return out
}

// clearRectRGBA zeroes alpha and RGB (premultiplied transparent black) in r.
func clearRectRGBA(dst *image.RGBA, r image.Rectangle) {
	r = r.Intersect(dst.Rect)
	if r.Empty() {
		return
	}
	w := 4 * r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		off := dst.PixOffset(r.Min.X, y)
		clear(dst.Pix[off : off+w])
	}
}

// tabCaptured reports whether a getDisplayMedia capture of this tab runs
// (goroutine-safe).
func (p *Page) tabCaptured() bool {
	c := &p.capt
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.sessions {
		if s.surface != "browser" {
			continue
		}
		for i, e := range s.ended {
			if !e && s.kinds[i] == featDisplayCapture {
				return true
			}
		}
	}
	return false
}
