package engine

import (
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"browser/css"
	"browser/dom"
	"browser/platform"
)

// Soft keyboard text of contenteditable (textinput.go).
//
// A focused editing host is described to soft keyboards like a text
// field: a linear text of its content (text nodes as they are, a <br>
// and each block boundary as "\n", atomic inline content such as images
// as U+FFFC), the selection and the composition in UTF-16 offsets of
// that text. Collapsible whitespace-only text nodes (source formatting
// between blocks) are left out; other text keeps its characters one for
// one (a collapsible tab or newline reads as a space), so every offset
// maps back to a DOM position (setSelection, setComposingRegion).
//
// The preedit of a contenteditable composition is not in the document
// until it is committed (ime.go), so it is spliced into the text at the
// selection, with its range as the composition. setComposingRegion
// (TextEditComposeRegion) makes existing text the composition: it stays
// in the document, and the caret stays, until the composition shows
// other text; that text then replaces the region (deleted with
// deleteCompositionText, the preedit following at the caret). A commit
// of the region's own text changes nothing.
//
// Hostile pages: the walk visits at most ceWalkLimit nodes,
// ceDepthLimit levels deep, and keeps at most ceTIMaxUnits of text; the
// model is rebuilt only when the document changed.

// ceTIMaxUnits bounds the model text (UTF-16 units).
const ceTIMaxUnits = 1 << 18

// ceTISeg is one run of the model text.
type ceTISeg struct {
	n     *dom.Node // a text node, a <br>, an atomic element; nil: a block break
	start int       // offset in the model text
	len   int       // a text node's length, else 1
}

// ceTIModel is the linear text of an editing host.
type ceTIModel struct {
	ds   *docState
	host *dom.Node
	ver  uint64
	text []uint16
	segs []ceTISeg
	seg  map[*dom.Node]int    // text nodes, <br>s and atomic elements: index in segs
	span map[*dom.Node][3]int // other nodes: offset before, offset at the start inside, offset after
}

// ceTIRegion is a setComposingRegion waiting for the composition's text.
type ceTIRegion struct {
	seq    int // the composition (imeState.seq) it belongs to
	ds     *docState
	host   *dom.Node
	ver    uint64 // the document version the positions belong to
	a, b   cePos
	ca, cb int // model offsets (the report's composition)
	placed string
}

// ceTIModelFor returns the model of host, rebuilt when the document
// changed since the last one.
func (ds *docState) ceTIModelFor(host *dom.Node) *ceTIModel {
	st := &ds.p.plat.ti
	if m := st.ceModel; m != nil && m.ds == ds && m.host == host && m.ver == ds.doc.Version {
		return m
	}
	m := ds.ceTIBuild(host)
	st.ceModel = m
	return m
}

// ceTIBuild walks host into a model.
func (ds *docState) ceTIBuild(host *dom.Node) *ceTIModel {
	m := &ceTIModel{ds: ds, host: host, ver: ds.doc.Version,
		seg: map[*dom.Node]int{}, span: map[*dom.Node][3]int{}}
	visited := 0
	pendingBreak := false
	full := func() bool { return visited > ceWalkLimit || len(m.text) >= ceTIMaxUnits }
	breakIfNeeded := func() {
		if len(m.text) > 0 && m.text[len(m.text)-1] != '\n' {
			m.segs = append(m.segs, ceTISeg{start: len(m.text), len: 1})
			m.text = append(m.text, '\n')
		}
	}
	emit := func(n *dom.Node, u []uint16) {
		if pendingBreak {
			breakIfNeeded()
			pendingBreak = false
		}
		m.seg[n] = len(m.segs)
		m.segs = append(m.segs, ceTISeg{n: n, start: len(m.text), len: len(u)})
		m.text = append(m.text, u...)
	}
	var walk func(n *dom.Node, depth int)
	walk = func(n *dom.Node, depth int) {
		for c := n.FirstChild; c != nil && !full(); c = c.NextSibling {
			visited++
			at := len(m.text)
			switch c.Type {
			case dom.TextNode:
				pre := ds.ceTIPreserves(c)
				if !pre && strings.Trim(c.Data, " \t\n\r\f") == "" {
					m.span[c] = [3]int{at, at, at}
					continue
				}
				u := utf16.Encode([]rune(c.Data))
				if !pre {
					for i, x := range u {
						if x == '\n' || x == '\t' || x == '\r' || x == '\f' {
							u[i] = ' '
						}
					}
				}
				emit(c, u)
			case dom.ElementNode:
				switch {
				case ceInvisibleElement(c):
					m.span[c] = [3]int{at, at, at}
				case c.IsHTMLElement("br"):
					emit(c, []uint16{'\n'})
				case ceAtomic(c):
					emit(c, []uint16{0xFFFC})
				case depth >= ceDepthLimit:
					m.span[c] = [3]int{at, at, at}
				case ds.ceIsBlock(c):
					pendingBreak = false
					breakIfNeeded()
					in := len(m.text)
					walk(c, depth+1)
					m.span[c] = [3]int{at, in, len(m.text)}
					pendingBreak = true
				default:
					walk(c, depth+1)
					m.span[c] = [3]int{at, at, len(m.text)}
				}
			default:
				m.span[c] = [3]int{at, at, at}
			}
		}
	}
	walk(host, 0)
	m.span[host] = [3]int{0, 0, len(m.text)}
	return m
}

// ceTIPreserves reports whether text node t keeps its newlines and tabs
// (white-space pre and the like).
func (ds *docState) ceTIPreserves(t *dom.Node) bool {
	if p := t.Parent; p != nil {
		if cs := ds.res.Style(p); cs != nil {
			return cs.WhiteSpaceCollapse != css.WhiteSpaceCollapseCollapse
		}
	}
	return false
}

// offset maps a DOM position to a model offset; false when it is not in
// the model's host.
func (m *ceTIModel) offset(n *dom.Node, o int) (int, bool) {
	if n == nil {
		return 0, false
	}
	if i, ok := m.seg[n]; ok {
		s := m.segs[i]
		if n.Type == dom.TextNode {
			return s.start + min(max(o, 0), s.len), true
		}
		return s.start, true // inside an atomic element: before it
	}
	sp, ok := m.span[n]
	if !ok {
		return 0, false
	}
	if n.Type != dom.ElementNode || o <= 0 {
		if n.Type != dom.ElementNode {
			return sp[0], true
		}
		if c := n.FirstChild; c != nil {
			return m.before(c, sp[1]), true
		}
		return sp[1], true
	}
	if c := n.ChildAt(o); c != nil {
		return m.before(c, sp[2]), true
	}
	return sp[2], true
}

// before is the model offset just before child c (def when c is not in
// the model: beyond the walk's bounds).
func (m *ceTIModel) before(c *dom.Node, def int) int {
	if i, ok := m.seg[c]; ok {
		return m.segs[i].start
	}
	if sp, ok := m.span[c]; ok {
		return sp[0]
	}
	return def
}

// pos maps a model offset to a DOM position in the host.
func (m *ceTIModel) pos(u int) cePos {
	if len(m.segs) == 0 || u <= 0 {
		return ceFirstPos(m.host)
	}
	if u >= len(m.text) {
		return ceLastPos(m.host)
	}
	// the last run starting at or before u
	i := sort.Search(len(m.segs), func(i int) bool { return m.segs[i].start > u }) - 1
	if i < 0 {
		return ceFirstPos(m.host)
	}
	s := m.segs[i]
	switch {
	case s.n != nil && s.n.Type == dom.TextNode:
		return cePos{s.n, min(u-s.start, s.len)}
	case u > s.start: // after a <br>, an atomic element or a break
		return m.startOf(i + 1)
	default: // before one
		if s.n == nil {
			return m.endOf(i - 1)
		}
		if p := s.n.Parent; p != nil {
			return cePos{p, s.n.Index()}
		}
		return ceFirstPos(m.host)
	}
}

// startOf is the position at the start of run i (the host's end past
// the last).
func (m *ceTIModel) startOf(i int) cePos {
	if i >= len(m.segs) {
		return ceLastPos(m.host)
	}
	s := m.segs[i]
	switch {
	case s.n == nil:
		return m.startOf(i + 1)
	case s.n.Type == dom.TextNode:
		return cePos{s.n, 0}
	case s.n.Parent != nil:
		return cePos{s.n.Parent, s.n.Index()}
	}
	return ceLastPos(m.host)
}

// endOf is the position at the end of run i (the host's start before
// the first).
func (m *ceTIModel) endOf(i int) cePos {
	for ; i >= 0 && m.segs[i].n == nil; i-- {
	}
	if i < 0 {
		return ceFirstPos(m.host)
	}
	s := m.segs[i]
	if s.n.Type == dom.TextNode {
		return cePos{s.n, s.len}
	}
	if p := s.n.Parent; p != nil {
		return cePos{p, s.n.Index() + 1}
	}
	return ceFirstPos(m.host)
}

// ceTIHost returns the editing host of focused element f whose
// selection is inside it, nil if none.
func (ds *docState) ceTIHost(f *dom.Node) *dom.Node {
	if f == nil || isTextControl(f) || !f.IsConnected() {
		return nil
	}
	h := f
	if !isEditingHost(h) {
		h = editingHost(f)
	}
	if h == nil || !ds.ceSelectionIn(h) {
		return nil
	}
	return h
}

// ceFillTextInput describes the editing host of focused element f into
// s (text window, selection, composition); false when it has none.
func (ds *docState) ceFillTextInput(s *platform.TextInputState, f *dom.Node) bool {
	h := ds.ceTIHost(f)
	if h == nil {
		return false
	}
	m := ds.ceTIModelFor(h)
	sel := ds.doc.Selection()
	an, ao := sel.Anchor()
	fn, fo := sel.Focus()
	a, ok1 := m.offset(an, ao)
	b, ok2 := m.offset(fn, fo)
	if !ok1 || !ok2 {
		return false
	}
	s0, s1 := min(a, b), max(a, b)
	text := m.text
	cs, ce := -1, -1
	im := &ds.p.plat.ime
	if r := ds.p.ceTIRegionLive(ds, h); r != nil {
		cs, ce = r.ca, r.cb
	} else if im.active && !im.inValue && im.ds == ds && im.target == f && im.text != "" {
		// the preedit replaces the selection when committed (ime.go)
		p := utf16.Encode([]rune(im.text))
		text = append(append(append(make([]uint16, 0, len(m.text)-(s1-s0)+len(p)), m.text[:s0]...), p...), m.text[s1:]...)
		cs, ce = s0, s0+len(p)
		c := s0 + len(utf16.Encode([]rune(im.text[:min(max(im.cursor, 0), len(im.text))])))
		s0, s1 = c, c
	}
	// a window of the text around the caret (fillTextInput's bound)
	w0, w1 := 0, len(text)
	if lim := 2 * tiWindowRunes; len(text) > lim {
		w0 = max(0, min(s0-tiWindowRunes, len(text)-lim))
		w1 = min(len(text), w0+lim)
		if w0 > 0 && utf16.IsSurrogate(rune(text[w0])) && text[w0] >= 0xDC00 {
			w0++ // never start inside a surrogate pair
		}
		if w1 < len(text) && w1 > w0 && text[w1-1] >= 0xD800 && text[w1-1] < 0xDC00 {
			w1--
		}
	}
	s.Text = string(utf16.Decode(text[w0:w1]))
	s.TextStart = w0
	s.SelStart, s.SelEnd = s0, s1
	s.CompStart, s.CompEnd = cs, ce
	return true
}

// ceTextEdit applies a soft keyboard's edit to the editing host of
// focused element f (handleTextEdit; Delete is handled there).
func (p *Page) ceTextEdit(kd *docState, f *dom.Node, e platform.TextEditEvent) {
	h := kd.ceTIHost(f)
	if h == nil {
		return
	}
	p.imeSettle(kd, f)
	if !kd.current() || kd.doc.Focused() != f || !kd.ceValid(h) {
		return
	}
	m := kd.ceTIModelFor(h)
	a, b := max(0, e.Start), max(0, e.End)
	switch e.Kind {
	case platform.TextEditSelect:
		pa, pb := m.pos(a), m.pos(b)
		_ = kd.doc.Selection().SetBaseAndExtent(pa.n, pa.o, pb.n, pb.o)
		kd.in.blinkStart = time.Now()
		p.dirty = true
	case platform.TextEditComposeRegion:
		if b < a {
			a, b = b, a
		}
		b = min(b, len(m.text))
		if a >= b {
			return
		}
		placed := string(utf16.Decode(m.text[a:b]))
		im := &p.plat.ime
		*im = imeState{ds: kd, target: f, active: true, seq: im.seq + 1}
		p.plat.ti.ceRegion = ceTIRegion{seq: im.seq, ds: kd, host: h, ver: kd.doc.Version,
			a: m.pos(a), b: m.pos(b), ca: a, cb: b, placed: placed}
		p.dirty = true
		kd.fireComposition(f, "compositionstart", placed)
	}
}

// ceTIRegionLive returns the pending setComposingRegion of host, nil if
// none: it belongs to the current composition (active, or ended and
// waiting for its commit: CompositionEnd takes the next seq) and the
// document has not changed since.
func (p *Page) ceTIRegionLive(ds *docState, host *dom.Node) *ceTIRegion {
	r := &p.plat.ti.ceRegion
	im := &p.plat.ime
	if r.ds == nil || r.ds != ds || r.host != host || im.ds != ds || im.inValue ||
		!(im.active && im.seq == r.seq || im.endPending && im.seq == r.seq+1) {
		return nil
	}
	if r.ver != ds.doc.Version || !host.IsConnected() {
		*r = ceTIRegion{}
		return nil
	}
	return r
}

// ceRegionBefore is called before a contenteditable composition shows or
// commits text t (ime.go). With a pending setComposingRegion: when t is
// the region's own text, skip reports that nothing changes (no preedit
// to show, nothing to insert); otherwise the region is deleted (the
// caret takes its place) and t follows as usual.
func (p *Page) ceRegionBefore(ds *docState, t string) (skip bool) {
	f := ds.doc.Focused()
	h := ds.ceTIHost(f)
	if h == nil {
		return false
	}
	r := p.ceTIRegionLive(ds, h)
	if r == nil {
		return false
	}
	if t == r.placed {
		return true
	}
	a, b := r.a, r.b
	*r = ceTIRegion{}
	if err := ds.doc.Selection().SetBaseAndExtent(a.n, a.o, b.n, b.o); err != nil {
		return false
	}
	ds.ceEdit(h, "deleteCompositionText", "", false, func() bool {
		changed, _ := ds.ceDeleteSelection(h)
		return changed
	})
	return false
}
