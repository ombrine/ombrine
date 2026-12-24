package engine

import (
	"context"
	"strings"
	"time"

	"browser/a11y"
	"browser/a11y/axtree"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
	"browser/platform"
)

// Accessibility (see package a11y): while a page has a mirror, its tree
// is computed by a11y/axtree on the loop goroutine after rendering steps
// and published to the mirror; bridges read the mirror from their own
// goroutines and send actions back through Do, which posts to the loop.

// a11yMinInterval spaces tree updates (events are batched in between).
const a11yMinInterval = 40 * time.Millisecond

// a11yBoundsInterval spaces bounds-only refreshes (continuous relayout
// such as animations).
const a11yBoundsInterval = 250 * time.Millisecond

type a11yState struct {
	m        *a11y.Mirror
	tree     *axtree.Tree
	top      *docState
	docs     map[*docState]*a11yDoc
	last     time.Time
	lastLay  time.Time
	timerSet bool
	gen      uint64 // bumped by SetAccessibility: stale timers and actions are dropped
	focusKey *dom.Node
}

type a11yDoc struct {
	d        *axtree.Doc
	unobs    func()
	unstate  func()
	lastTree *layout.Tree
	lastVer  uint64
	lastRes  uint64
	lastVP   layout.Viewport
	lastSX   float64
	lastSY   float64
	gen      uint64
}

// SetAccessibility starts building the page's accessibility tree into m
// (a tree of an a11y.Hub, one per page: it is reset on every navigation)
// or, with nil, stops and frees it. While on, the tree is updated
// incrementally after rendering steps (at most every 40 ms) and actions
// from m's bridges run on the page's loop. Goroutine-safe.
func (p *Page) SetAccessibility(m *a11y.Mirror) {
	p.post("accessibility", func() { p.setAccessibility(m) })
}

func (p *Page) setAccessibility(m *a11y.Mirror) {
	st := &p.ax
	if st.m == m {
		return
	}
	p.a11yDetachAll()
	st.gen++
	st.m = m
	st.tree = nil
	st.top = nil
	if m == nil {
		return
	}
	m.SetHandler(&a11yHandler{p: p, m: m, gen: st.gen}, &a11yQuerier{p: p, gen: st.gen})
	p.a11yStep()
}

func (p *Page) a11yDetachAll() {
	st := &p.ax
	for _, d := range st.docs {
		if d.unobs != nil {
			d.unobs()
		}
		if d.unstate != nil {
			d.unstate()
		}
	}
	st.docs = nil
}

// a11yStep brings the tree up to date (rate limited). Loop goroutine.
func (p *Page) a11yStep() {
	st := &p.ax
	if st.m == nil {
		return
	}
	if p.layoutHeld() {
		// a hidden page that gave its layout back (hiddenlayout.go):
		// the tree is brought up to date when the page is shown;
		// actions and queries from the bridges still lay out
		return
	}
	ds := p.cur
	if ds == nil || ds.doc == nil {
		return
	}
	if since := time.Since(st.last); since < a11yMinInterval {
		p.a11ySchedule(a11yMinInterval - since)
		return
	}
	if ds.renderBlocked() {
		p.a11ySchedule(a11yMinInterval)
		return
	}
	st.last = time.Now()
	if st.top != ds || st.tree == nil {
		p.a11yDetachAll()
		st.tree = axtree.New(axtree.Options{})
		st.top = ds
	}
	if st.docs == nil {
		st.docs = map[*docState]*a11yDoc{}
	}
	tree := st.tree
	// documents of the page: observe new ones, forget unloaded ones
	live := map[*docState]bool{}
	for _, d := range p.allDocs() {
		if d.unloaded || d.doc == nil {
			continue
		}
		live[d] = true
		ad := st.docs[d]
		if ad == nil {
			ad = &a11yDoc{d: &axtree.Doc{}}
			ad.unobs = d.doc.AddObserver(func(r dom.MutationRecord) { tree.NoteMutation(r) })
			ad.unstate = d.doc.AddStateObserver(func(n *dom.Node, c dom.ElementState) { tree.NoteState(n, c) })
			st.docs[d] = ad
			if d != ds {
				tree.Invalidate() // a new frame document
			}
		}
		lt := d.layoutTree()
		vp := d.viewport()
		if lt != ad.lastTree || d.doc.Version != ad.lastVer || d.resGen != ad.lastRes || vp != ad.lastVP ||
			d.scrollX != ad.lastSX || d.scrollY != ad.lastSY {
			if time.Since(st.lastLay) >= a11yBoundsInterval || lt != ad.lastTree || vp != ad.lastVP {
				ad.lastTree, ad.lastVer, ad.lastRes, ad.lastVP, ad.lastSX, ad.lastSY = lt, d.doc.Version, d.resGen, vp, d.scrollX, d.scrollY
				ad.gen++
				st.lastLay = time.Now()
			} else {
				p.a11ySchedule(a11yBoundsInterval)
			}
		}
		ad.d.Doc, ad.d.Res, ad.d.Layout, ad.d.LayoutGen = d.doc, d.res, lt, ad.gen
	}
	for d, ad := range st.docs {
		if !live[d] {
			if ad.unobs != nil {
				ad.unobs()
			}
			if ad.unstate != nil {
				ad.unstate()
			}
			delete(st.docs, d)
			tree.Invalidate()
		}
	}
	// frame offsets in top-level document coordinates
	for d, ad := range st.docs {
		ad.d.Offset = geom.Point{}
		if d.parent != nil {
			if pad := st.docs[d.parent]; pad != nil {
				if r, ok := d.parent.frameContentRect(d.frameEl); ok {
					ad.d.Offset = geom.Pt(pad.d.Offset.X+r.Min.X-d.scrollX, pad.d.Offset.Y+r.Min.Y-d.scrollY)
				}
			}
		}
		dd := d
		ad.d.Frame = func(el *dom.Node) *axtree.Doc {
			c := dd.frames[el]
			if c == nil || c.unloaded {
				return nil
			}
			if cad := st.docs[c]; cad != nil {
				return cad.d
			}
			return nil
		}
	}
	if ds.doc.UnrecordedVersion() != 0 {
		// form values / checkedness: cheap to re-read every step
		tree.NoteValues()
	}
	env := p.a11yEnv(ds, st.docs[ds].d)
	u := tree.Update(env)
	st.m.Apply(u)
	if tree.Pending() {
		p.a11ySchedule(a11yMinInterval)
	}
}

// a11yEnv collects focus, caret and document state.
func (p *Page) a11yEnv(ds *docState, top *axtree.Doc) *axtree.Env {
	env := &axtree.Env{Top: top, Scale: p.dpr, URL: ds.urlString(), Title: p.title, Loading: p.loadingNow(),
		ScrollX: ds.scrollX, ScrollY: ds.scrollY, PageFocused: true}
	vp := ds.viewport()
	env.ViewW, env.ViewH = vp.W, vp.H
	// deepest focused element across frames
	d := ds
	for i := 0; d != nil && i < 32; i++ {
		f := d.doc.Focused()
		if f == nil {
			break
		}
		env.Focus = f
		c := d.frames[f]
		if c == nil || c.unloaded {
			break
		}
		d = c
	}
	if d != nil {
		if f := d.doc.Focused(); f != nil && f == d.in.editNode && isTextControl(f) {
			env.Caret, env.CaretOf = f, d.in.caret
			a, b := d.in.anchor, d.in.caret
			if a > b {
				a, b = b, a
			}
			env.FieldSelStart, env.FieldSelEnd = a, b
		} else {
			sel := d.doc.Selection()
			if sel.RangeCount() > 0 {
				fn, fo := sel.Focus()
				an, ao := sel.Anchor()
				if fn != nil && fn.Type == dom.TextNode {
					env.Caret, env.CaretOf = fn, fo
				}
				if !sel.IsCollapsed() && an != nil && fn != nil {
					env.SelAnchor, env.SelAnchorOf = an, ao
					env.SelFocus, env.SelFocusOf = fn, fo
				}
			}
			// caret browsing (F7): its caret is the selection focus,
			// normalized to a text position (caretbrowse.go)
			if n, off, ok := d.caretBrowsePos(); ok && n != nil && n.Type == dom.TextNode {
				env.Caret, env.CaretOf = n, off
			}
		}
	}
	return env
}

// loadingNow reports whether the top-level document is still loading.
func (p *Page) loadingNow() bool {
	ds := p.cur
	return ds != nil && !ds.loadFired
}

// a11ySchedule runs a11yStep after d (one pending timer at a time).
func (p *Page) a11ySchedule(d time.Duration) {
	st := &p.ax
	if st.timerSet {
		return
	}
	st.timerSet = true
	gen := st.gen
	time.AfterFunc(d, func() {
		p.post("accessibility", func() {
			st.timerSet = false
			if st.gen == gen {
				p.a11yStep()
			}
		})
	})
}

// a11yHandler performs actions of assistive technologies on the loop.
type a11yHandler struct {
	p   *Page
	m   *a11y.Mirror
	gen uint64
}

func (h *a11yHandler) Do(a a11y.Action) bool {
	switch a.Kind {
	case a11y.DoDefault, a11y.DoFocus, a11y.DoBlur, a11y.DoSetValue, a11y.DoSetSelection, a11y.DoSetCaret,
		a11y.DoScrollIntoView, a11y.DoScrollToPoint, a11y.DoExpand, a11y.DoCollapse, a11y.DoIncrement,
		a11y.DoDecrement, a11y.DoSelect, a11y.DoReplaceText, a11y.DoShowContextMenu:
	default:
		return false
	}
	if len(a.Str) > 1<<20 {
		return false
	}
	if h.m != nil && !h.m.Has(a.Node) {
		return false // unknown node (checked again on the loop)
	}
	p := h.p
	return p.post("accessibility", func() {
		if p.ax.gen != h.gen || p.ax.tree == nil {
			return
		}
		p.a11yAction(a)
	})
}

// a11yDocOf returns the document state owning n.
func (p *Page) a11yDocOf(n *dom.Node) *docState {
	for _, d := range p.allDocs() {
		if d.doc == n.OwnerDocument || &d.doc.Node == n {
			return d
		}
	}
	return nil
}

func (p *Page) a11yAction(a a11y.Action) {
	n := p.ax.tree.DOMNode(a.Node)
	if n == nil || !n.IsConnected() {
		return
	}
	ds := p.a11yDocOf(n)
	if ds == nil || ds.unloaded {
		return
	}
	el := n
	if el.Type != dom.ElementNode {
		el = n.Parent
		if el == nil || el.Type != dom.ElementNode {
			if a.Kind == a11y.DoScrollIntoView && n.Type == dom.DocumentNode {
				return
			}
			return
		}
	}
	switch a.Kind {
	case a11y.DoDefault, a11y.DoSelect, a11y.DoExpand, a11y.DoCollapse:
		if el.IsHTMLElement("option") {
			if sel := el.OwnerSelect(); sel != nil && !sel.IsDisabled() && !el.IsDisabled() {
				if sel.IsMultipleSelect() {
					el.SetSelected(!el.Selected())
					ds.dispatch(sel, dom.NewEvent("input", true, false))
					ds.dispatch(sel, dom.NewEvent("change", true, false))
				} else {
					for i, o := range sel.Options() {
						if o == el {
							ds.setSelectIndex(sel, i)
							break
						}
					}
				}
				p.dirty = true
			}
			return
		}
		if (a.Kind == a11y.DoExpand || a.Kind == a11y.DoCollapse) && el.IsHTMLElement("details") {
			el.SetBoolAttr("open", a.Kind == a11y.DoExpand)
			return
		}
		if a.Kind == a11y.DoExpand && el.HasAttribute("aria-expanded") && el.GetAttr("aria-expanded") == "true" ||
			a.Kind == a11y.DoCollapse && el.GetAttr("aria-expanded") != "true" && el.HasAttribute("aria-expanded") {
			return
		}
		if isFocusableForA11y(el) {
			ds.focus(el, true)
		}
		if !ds.current() {
			return
		}
		ds.notifyActivation() // an assistive technology's press is a user gesture (as Blink's AX click action)
		ds.click(el, &MouseDetail{})
	case a11y.DoFocus:
		ds.focus(el, true)
	case a11y.DoBlur:
		if ds.doc.Focused() == el {
			ds.focus(nil, false)
		}
	case a11y.DoSetValue, a11y.DoReplaceText:
		if isTextControl(el) {
			if ds.doc.Focused() != el {
				ds.focus(el, true)
			}
			if !ds.current() || ds.doc.Focused() != el {
				return
			}
			r := ds.syncEdit(el)
			s, e := 0, len(r)
			if a.Kind == a11y.DoReplaceText {
				s, e = clampRange(a.Start, a.End, len(r))
			}
			ds.edit(el, r, a.Str, "insertReplacementText", s, e)
			return
		}
		if el.IsHTMLElement("input") && el.InputType() == "range" {
			el.SetValue(a.Str)
			ds.dispatch(el, dom.NewEvent("input", true, false))
			ds.dispatch(el, dom.NewEvent("change", true, false))
			p.dirty = true
			return
		}
		if ds.pdf != nil && ds.pdf.a11ySetValue(el, a.Str) {
			return
		}
	case a11y.DoSetSelection, a11y.DoSetCaret:
		end := a.End
		if a.Kind == a11y.DoSetCaret {
			end = a.Start
		}
		if isTextControl(el) {
			if ds.doc.Focused() != el {
				ds.focus(el, true)
			}
			if ds.doc.Focused() != el || ds.in.editNode != el {
				return
			}
			r := ds.syncEdit(el)
			s, e := clampRange(a.Start, end, len(r))
			ds.in.anchor, ds.in.caret = s, e
			ds.in.blinkStart = time.Now()
			p.dirty = true
			return
		}
		if n.Type == dom.TextNode {
			// rune offsets in the rendered text ~ offsets in the data
			s, e := runeToUTF16Off(n.Data, a.Start), runeToUTF16Off(n.Data, end)
			_ = ds.doc.Selection().SetBaseAndExtent(n, s, n, e)
			p.dirty = true
		}
	case a11y.DoScrollIntoView:
		ds.scrollIntoViewIfNeeded(el)
	case a11y.DoIncrement, a11y.DoDecrement:
		if ds.pdf != nil && ds.pdf.a11yStep(el, a.Kind == a11y.DoIncrement) {
			return
		}
		if el.IsHTMLElement("input") && (el.InputType() == "range" || el.InputType() == "number") {
			key := "ArrowUp"
			if a.Kind == a11y.DoDecrement {
				key = "ArrowDown"
			}
			if ds.doc.Focused() != el {
				ds.focus(el, true)
			}
			ds.a11yKey(key)
		}
	case a11y.DoShowContextMenu:
		ev := mouseEvent("contextmenu", true, true, &MouseDetail{}, "PointerEvent")
		ds.dispatch(el, ev)
	}
}

// a11yKey sends a synthetic key press to the focused element.
func (ds *docState) a11yKey(key string) {
	ds.p.handleInput(platform.KeyEvent{Key: key, Code: key, Down: true})
	ds.p.handleInput(platform.KeyEvent{Key: key, Code: key, Down: false})
}

func clampRange(s, e, n int) (int, int) {
	s = max(0, min(s, n))
	e = max(0, min(e, n))
	if e < s {
		s, e = e, s
	}
	return s, e
}

func runeToUTF16Off(s string, r int) int {
	u := 0
	i := 0
	for _, c := range s {
		if i >= r {
			break
		}
		if c >= 0x10000 {
			u += 2
		} else {
			u++
		}
		i++
	}
	return u
}

func isFocusableForA11y(n *dom.Node) bool {
	if n.HasAttribute("tabindex") {
		return true
	}
	if n.IsHTML() {
		switch n.LocalName {
		case "a", "area":
			return n.HasAttribute("href")
		case "button", "input", "select", "textarea":
			return !n.IsDisabled()
		}
	}
	return false
}

// a11yQuerier answers text geometry queries synchronously (bounded wait).
type a11yQuerier struct {
	p   *Page
	gen uint64
}

const a11yQueryWait = 300 * time.Millisecond

func (q *a11yQuerier) CharRects(id a11y.NodeID, start, end int) []geom.Rect {
	if end-start > 4096 || start < 0 || end < start {
		return nil
	}
	var out []geom.Rect
	ctx, cancel := context.WithTimeout(context.Background(), a11yQueryWait)
	defer cancel()
	q.p.Do(ctx, func(_ *Doc) {
		p := q.p
		if p.ax.gen != q.gen || p.ax.tree == nil {
			return
		}
		n := p.ax.tree.DOMNode(id)
		if n == nil || !n.IsConnected() {
			return
		}
		ds := p.a11yDocOf(n)
		if ds == nil {
			return
		}
		off := geom.Point{}
		if ad := p.ax.docs[ds]; ad != nil {
			off = ad.d.Offset
		}
		t := ds.layoutTree()
		if t == nil {
			return
		}
		if n.Type == dom.TextNode {
			for i := start; i < end; i++ {
				a, b := runeToUTF16Off(n.Data, i), runeToUTF16Off(n.Data, i+1)
				rs := t.RangeRects(n, a, n, b)
				var r geom.Rect
				if len(rs) > 0 {
					r = rs[0]
				} else {
					r = t.CaretRect(n, a)
				}
				out = append(out, r.Translate(off.X, off.Y))
			}
			return
		}
		if isTextControl(n) {
			g, ok := ds.fieldGeometry(n)
			if !ok {
				return
			}
			r := []rune(n.Value())
			for i := start; i < end && i <= len(r); i++ {
				a := ds.caretRect(n, g, r, i)
				b := ds.caretRect(n, g, r, min(i+1, len(r)))
				cr := geom.Rect{Min: a.Min, Max: geom.Pt(max(b.Min.X, a.Min.X+1), a.Max.Y)}
				out = append(out, cr.Translate(off.X, off.Y))
			}
		}
	})
	return out
}

func (q *a11yQuerier) OffsetAt(id a11y.NodeID, x, y float64) int {
	res := -1
	ctx, cancel := context.WithTimeout(context.Background(), a11yQueryWait)
	defer cancel()
	q.p.Do(ctx, func(_ *Doc) {
		p := q.p
		if p.ax.gen != q.gen || p.ax.tree == nil {
			return
		}
		n := p.ax.tree.DOMNode(id)
		if n == nil || !n.IsConnected() {
			return
		}
		ds := p.a11yDocOf(n)
		if ds == nil {
			return
		}
		if ad := p.ax.docs[ds]; ad != nil {
			x -= ad.d.Offset.X
			y -= ad.d.Offset.Y
		}
		t := ds.layoutTree()
		if t == nil {
			return
		}
		tn, off, ok := t.TextPositionAt(x, y)
		if !ok || tn != n {
			return
		}
		res = len([]rune(utf16Prefix(n.Data, off)))
	})
	return res
}

func utf16Prefix(s string, u int) string {
	n := 0
	for i, c := range s {
		if n >= u {
			return s[:i]
		}
		if c >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return s
}

// A11yTree returns the page's current accessibility tree (nil when off);
// loop goroutine only (Page.Do), for tests and the oracle.
func (d *Doc) A11yTree() *axtree.Tree {
	if d.ds == nil {
		return nil
	}
	return d.ds.p.ax.tree
}

var _ = strings.TrimSpace

// BuildA11yTree computes a fresh accessibility tree of the page's
// documents (frames included) synchronously, independent of
// SetAccessibility; loop goroutine only (Page.Do). For tests and the
// oracle.
func (d *Doc) BuildA11yTree() *axtree.Tree {
	if d.ds == nil {
		return nil
	}
	p := d.ds.p
	ds := p.cur
	if ds == nil {
		return nil
	}
	docs := map[*docState]*axtree.Doc{}
	for _, x := range p.allDocs() {
		if x.unloaded || x.doc == nil {
			continue
		}
		docs[x] = &axtree.Doc{Doc: x.doc, Res: x.res, Layout: x.layoutTree(), LayoutGen: 1}
	}
	for x, ad := range docs {
		if x.parent != nil {
			if pad := docs[x.parent]; pad != nil {
				if r, ok := x.parent.frameContentRect(x.frameEl); ok {
					ad.Offset = geom.Pt(pad.Offset.X+r.Min.X-x.scrollX, pad.Offset.Y+r.Min.Y-x.scrollY)
				}
			}
		}
		xx := x
		ad.Frame = func(el *dom.Node) *axtree.Doc {
			if c := xx.frames[el]; c != nil {
				return docs[c]
			}
			return nil
		}
	}
	top := docs[ds]
	if top == nil {
		return nil
	}
	t := axtree.New(axtree.Options{})
	t.Update(p.a11yEnv(ds, top))
	return t
}
